#!/usr/bin/env bash
# Publica o resultado do run.sh --fork-only: push da branch auto/* e PR para a deskwhats.
# Roda no job com permissão de escrita; não executa nada que veio do job de build
# (o bundle e o result.env são dados, validados aqui). Nunca usa --force: se a branch
# remota não é ancestral do resultado novo, cria um commit com os dois pais e a árvore nova.
#
# Uso: tools/autoupdate/publish.sh <dir do artifact>   (precisa de GH_TOKEN e do remote origin com escrita)
set -euo pipefail

IN="${1:?dir do artifact}"
BASE_BRANCH="${BASE_BRANCH:-deskwhats}"
MAX_BODY=60000

log() { printf '[publish] %s\n' "$*" >&2; }
die() { log "PAROU: $*"; exit 1; }
field() { sed -n "s/^$1=//p" "$IN/result.env" | head -1; }

RESULT="$(field RESULT)"; BRANCH="$(field BRANCH)"; REV="$(field REV)"; FORK_SHA="$(field FORK_SHA)"; BASE_SHA="$(field BASE_SHA)"
[[ "$RESULT" =~ ^(publish|ensure-pr)$ ]] || die "resultado inesperado: $RESULT"
[[ "$BRANCH" =~ ^auto/(proto-[0-9]+|upstream-[0-9a-f]{9})$ ]] || die "branch inválida: $BRANCH"
[[ "$REV" =~ ^[0-9]+$ ]] || die "revisão inválida: $REV"
[[ "$FORK_SHA" =~ ^[0-9a-f]{40}$ ]] || die "sha inválido: $FORK_SHA"
[[ "$BASE_SHA" =~ ^[0-9a-f]{40}$ ]] || die "sha da base inválido: $BASE_SHA"

git fetch -q --prune origin "+refs/heads/$BASE_BRANCH:refs/remotes/origin/$BASE_BRANCH"
git merge-base --is-ancestor "$BASE_SHA" "origin/$BASE_BRANCH" || die "base $BASE_SHA não está em $BASE_BRANCH"
REMOTE=""
if git ls-remote --exit-code --heads origin "$BRANCH" >/dev/null; then
	git fetch -q origin "+refs/heads/$BRANCH:refs/remotes/origin/$BRANCH"
	REMOTE="$(git rev-parse "origin/$BRANCH")"
fi

BODY_SRC="$(mktemp)"
if [[ "$RESULT" == publish ]]; then
	git fetch -q "$IN/branch.bundle" "refs/heads/$BRANCH:refs/autoupdate/new"
	NEW="$(git rev-parse refs/autoupdate/new)"
	[[ "$NEW" == "$FORK_SHA" ]] || die "bundle traz $NEW, esperado $FORK_SHA"
	git merge-base --is-ancestor "$BASE_SHA" "$NEW" || die "resultado não descende da base"
	# O GITHUB_TOKEN não pode alterar workflows: um merge do upstream que mexa em .github/ precisa ir à mão.
	if [[ -n "$(git diff --name-only "$BASE_SHA" "$NEW" -- .github)" ]]; then
		die "o resultado altera .github/ ($(git diff --name-only "$BASE_SHA" "$NEW" -- .github | tr '\n' ' ')); o GITHUB_TOKEN não publica isso: integrar à mão"
	fi
	TARGET="$NEW"
	if [[ -n "$REMOTE" ]] && ! git merge-base --is-ancestor "$REMOTE" "$NEW"; then
		if git diff --quiet "$REMOTE" "$NEW"; then
			TARGET="$REMOTE"
			log "$BRANCH já tem exatamente esta árvore"
		else
			TARGET="$(git commit-tree "$NEW^{tree}" -p "$NEW" -p "$REMOTE" \
				-m "autoupdate: atualiza $BRANCH" \
				-m "Conteúdo de ${NEW:0:12} (deskwhats + upstream + geração). A ponta anterior ${REMOTE:0:12} entra como segundo pai para o push seguir sem --force.")"
			log "$BRANCH divergia: commit $TARGET com os dois pais"
		fi
	fi
	if [[ "$TARGET" != "$REMOTE" ]]; then
		git push -q origin "$TARGET:refs/heads/$BRANCH"
		log "push de $BRANCH @ $TARGET"
	fi
	cp "$IN/report.md" "$BODY_SRC"
else
	[[ -n "$REMOTE" ]] || die "ensure-pr sem branch remota $BRANCH"
	git show "$REMOTE:tools/autoupdate/reports/$REV.md" >"$BODY_SRC" 2>/dev/null || echo "Relatório em tools/autoupdate/reports/$REV.md na branch." >"$BODY_SRC"
fi

BODY="$(mktemp)"
if (($(wc -c <"$BODY_SRC") > MAX_BODY)); then
	LC_ALL=C awk -v max="$MAX_BODY" '{ n += length($0) + 1; if (n > max) exit; print }' "$BODY_SRC" >"$BODY"
	printf '\n\n_(relatório truncado; completo em `tools/autoupdate/reports/%s.md` na branch `%s`)_\n' "$REV" "$BRANCH" >>"$BODY"
else
	cp "$BODY_SRC" "$BODY"
fi

if [[ "$BRANCH" == auto/proto-* ]]; then TITLE="whatsmeow: WhatsApp Web 2.3000.$REV"; else TITLE="whatsmeow: integra upstream sobre 2.3000.$REV"; fi
OPEN="$(gh pr list --head "$BRANCH" --base "$BASE_BRANCH" --state open --json number --jq '.[0].number // empty')"
if [[ -n "$OPEN" ]]; then
	gh pr edit "$OPEN" --title "$TITLE" --body-file "$BODY" >/dev/null
	log "PR #$OPEN atualizado"
	PR_URL="$(gh pr view "$OPEN" --json url --jq .url)"
else
	CLOSED="$(gh pr list --head "$BRANCH" --base "$BASE_BRANCH" --state closed --json number --jq '.[0].number // empty')"
	if [[ -n "$CLOSED" && "$RESULT" == ensure-pr ]]; then
		log "PR #$CLOSED de $BRANCH foi fechado sem mudança nova; não reabro"
		exit 0
	fi
	PR_URL="$(gh pr create --base "$BASE_BRANCH" --head "$BRANCH" --title "$TITLE" --body-file "$BODY")"
	log "PR criado: $PR_URL"
fi
[[ -n "${GITHUB_STEP_SUMMARY:-}" ]] && echo "PR: $PR_URL" >>"$GITHUB_STEP_SUMMARY"
echo "$PR_URL"
