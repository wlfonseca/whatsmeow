#!/usr/bin/env bash
# Atualização automática do fork do whatsmeow a partir do WhatsApp Web.
#
#  1. compara a revisão no ar (client_revision) com a aplicada na deskwhats e com as branches auto/proto-* publicadas
#  2. baixa o WA Web, extrai os .proto, regenera só os .pb.go que mudaram, atualiza a versão embutida
#  3. monta a branch = deskwhats + merge do upstream/main (sem rebase; conflito fora de proto/ para tudo)
#  4. go build/vet/test do fork; relatório markdown (esquema campo a campo + contrato)
#  5. (sem --fork-only) meowbot aponta para o novo commit; go vet + go test -p 2 com Postgres descartável
#
# Nada vai para produção. Push só das branches auto/* (com --push, e só no modo completo).
# No GitHub Actions roda com --fork-only: publica o job de publicação do workflow, a partir de
# $AUTOUPDATE_OUT/result.env e report.md.
#
# Uso: tools/autoupdate/run.sh [--fork-only] [--push] [--force] [--skip-meowbot] [--old-modules=<dir>]
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
TOOLS_REPO="$(cd "$HERE/../.." && pwd)"
CACHE="${AUTOUPDATE_CACHE:-$HOME/.cache/whatsmeow-autoupdate}"
OUT="${AUTOUPDATE_OUT:-$CACHE/out}"
WORKTREES="${AUTOUPDATE_WORKTREES:-$HOME/repositorios/cw2/worktrees}"
FORK_RUN="$WORKTREES/whatsmeow-auto-run"
MEOW_RUN="$WORKTREES/whatsmeow-autoupdate"
WHATICKET="${WHATICKET_REPO:-$HOME/repositorios/cw2/whaticketgpt}"
BASE_REF="${BASE_REF:-origin/deskwhats}"
UPSTREAM_REF="${UPSTREAM_REF:-upstream/main}"
MEOW_BASE="${MEOW_BASE:-origin/main}"
FORK_MODULE="github.com/wlfonseca/whatsmeow"
NODE="${NODE:-$(ls -d "$HOME"/.nvm/versions/node/v22.*/bin/node 2>/dev/null | tail -1)}"
NODE="${NODE:-node}"
PROTOC_VERSION=34.1
PROTOC_GEN_GO_VERSION=v1.36.11
GOIMPORTS_VERSION=v0.54.0
# Pacotes que não saem do WA Web (Messenger/Instagram) ou que juntam mais de uma fonte: só relatório.
SKIP_PROTOS="waCommon/WACommon.proto"
# Arquivos gerados: em conflito no merge do upstream, vale a versão do upstream (e a geração refaz se o WA Web estiver à frente).
GENERATED_RE='^(proto/|store/clientpayload\.go$)'

ORIG_ARGS=("$@")
PUSH=0; FORCE=0; SKIP_MEOW=0; FORK_ONLY=0; OLD_MODULES=""
for a in "$@"; do
	case "$a" in
	--push) PUSH=1 ;;
	--force) FORCE=1 ;;
	--skip-meowbot) SKIP_MEOW=1 ;;
	--fork-only) FORK_ONLY=1; SKIP_MEOW=1 ;;
	--old-modules=*) OLD_MODULES="${a#--old-modules=}" ;;
	*) echo "opção desconhecida: $a" >&2; exit 2 ;;
	esac
done
[[ $FORK_ONLY == 1 && $PUSH == 1 ]] && { echo "--fork-only não faz push: quem publica é o workflow" >&2; exit 2; }

log() { printf '[autoupdate %s] %s\n' "$(date +%H:%M:%S)" "$*" >&2; }
die() { log "PAROU: $*"; exit 1; }
result() { # RESULT BRANCH REV [FORK_SHA]
	mkdir -p "$OUT"
	printf 'RESULT=%s\nBRANCH=%s\nREV=%s\nFORK_SHA=%s\nBASE_SHA=%s\nGATE=%s\n' "$1" "$2" "$3" "${4:-}" "${BASE_SHA:-}" "${GATE:-manual}" >"$OUT/result.env"
}

TOOLBIN="$CACHE/tools/bin"
PROTOC="$CACHE/tools/protoc-$PROTOC_VERSION/bin/protoc"
ensure_tools() {
	mkdir -p "$TOOLBIN"
	if [[ ! -x "$PROTOC" ]]; then
		local plat sum
		case "$(uname -s)-$(uname -m)" in
		Darwin-arm64) plat=osx-aarch_64; sum=2c7e92b8b578916937df132b3032e2e8e6c170862ecf7a8333094a6f3d03650c ;;
		Darwin-x86_64) plat=osx-x86_64; sum=ab124429c1f49951f03b6c0c0e911fec04e2c7c20de5c935e0cde7353bbd016c ;;
		Linux-x86_64) plat=linux-x86_64; sum=af27ea66cd26938fe48587804ca7d4817457a08350021a1c6e23a27ccc8c6904 ;;
		Linux-aarch64) plat=linux-aarch_64; sum=31c5e9e3c7bf013cf41fb97765ee255c140024a6b175b6cc9b64beddd7c23ba7 ;;
		*) die "plataforma sem protoc" ;;
		esac
		curl -sSLf -o "$CACHE/tools/protoc.zip" "https://github.com/protocolbuffers/protobuf/releases/download/v$PROTOC_VERSION/protoc-$PROTOC_VERSION-$plat.zip"
		echo "$sum  $CACHE/tools/protoc.zip" | shasum -a 256 -c - >/dev/null || die "sha256 do protoc não confere"
		mkdir -p "$CACHE/tools/protoc-$PROTOC_VERSION" && unzip -qo "$CACHE/tools/protoc.zip" -d "$CACHE/tools/protoc-$PROTOC_VERSION"
	fi
	"$PROTOC" --version | grep -q "libprotoc $PROTOC_VERSION" || die "protoc diferente de $PROTOC_VERSION"
	[[ -x "$TOOLBIN/protoc-gen-go" ]] && "$TOOLBIN/protoc-gen-go" --version | grep -q "$PROTOC_GEN_GO_VERSION" ||
		GOBIN="$TOOLBIN" go install "google.golang.org/protobuf/cmd/protoc-gen-go@$PROTOC_GEN_GO_VERSION"
	[[ -x "$TOOLBIN/goimports" ]] && go version -m "$TOOLBIN/goimports" | grep -q "golang.org/x/tools[[:space:]]*$GOIMPORTS_VERSION" ||
		GOBIN="$TOOLBIN" go install "golang.org/x/tools/cmd/goimports@$GOIMPORTS_VERSION"
	(cd "$HERE" && go build -o "$TOOLBIN/protodiff" ./protodiff)
}

applied_revision() {
	local ref="$1" st
	st="$(git -C "$TOOLS_REPO" show "$ref:tools/autoupdate/state.json" 2>/dev/null || true)"
	if [[ -n "$st" ]]; then
		echo "$st" | sed -n 's/.*"revision": *"\{0,1\}\([0-9]*\).*/\1/p' | head -1
		return
	fi
	git -C "$TOOLS_REPO" show "$ref:store/clientpayload.go" | sed -n 's/^var waVersion = WAVersionContainer{2, 3000, \([0-9]*\)}/\1/p'
}

# ---------------------------------------------------------------- 1. detectar
mkdir -p "$CACHE/waweb" "$CACHE/reports"
rm -f "$OUT/result.env" "$OUT/report.md"
git -C "$TOOLS_REPO" remote get-url upstream >/dev/null 2>&1 || git -C "$TOOLS_REPO" remote add upstream https://github.com/tulir/whatsmeow.git
git -C "$TOOLS_REPO" fetch -q upstream main
git -C "$TOOLS_REPO" fetch -q --prune origin '+refs/heads/*:refs/remotes/origin/*'
REV="$("$NODE" "$HERE/fetch.mjs" "$CACHE/waweb" --revision-only)"
[[ "$REV" =~ ^[0-9]+$ ]] || die "revisão inválida: $REV"
BASE_SHA="$(git -C "$TOOLS_REPO" rev-parse "$BASE_REF")"
LAST="$(applied_revision "$BASE_REF")"
UPSTREAM_SHA="$(git -C "$TOOLS_REPO" rev-parse "$UPSTREAM_REF")"
MERGE_BASE="$(git -C "$TOOLS_REPO" merge-base "$UPSTREAM_REF" "$BASE_REF")"
UPSTREAM_NEW="$(git -C "$TOOLS_REPO" rev-list --count "$MERGE_BASE..$UPSTREAM_REF")"
UPSTREAM_PROTO_REV="$(git -C "$TOOLS_REPO" show "$UPSTREAM_REF:store/clientpayload.go" | sed -n 's/^var waVersion = WAVersionContainer{2, 3000, \([0-9]*\)}/\1/p')"
MAX_AUTO="$(git -C "$TOOLS_REPO" for-each-ref --format='%(refname:lstrip=3)' 'refs/remotes/origin/auto/proto-*' | sed -n 's/^auto\/proto-\([0-9]*\)$/\1/p' | sort -n | tail -1)"
log "WA Web no ar: $REV; aplicada em $BASE_REF: $LAST; maior auto/proto publicada: ${MAX_AUTO:-nenhuma}; upstream: v$UPSTREAM_PROTO_REV, $UPSTREAM_NEW commit(s) novos"
GENERATE=1
# Durante o rollout o servidor alterna duas revisões: só anda para a frente.
if [[ $FORCE == 0 && -n "$MAX_AUTO" && "$REV" -lt "$MAX_AUTO" ]]; then
	log "revisão no ar é anterior à auto/proto-$MAX_AUTO já publicada; nada a fazer"
	result none "" "$REV"; exit 0
fi
if [[ $FORCE == 0 && "$REV" -le "$LAST" ]]; then
	if [[ "$UPSTREAM_NEW" == 0 ]]; then log "nada a fazer"; result none "" "$REV"; exit 0; fi
	REV="$LAST"
	GENERATE=0
	BRANCH="auto/upstream-${UPSTREAM_SHA:0:9}"
	log "revisão no ar não é mais nova; integrando só o upstream sobre v$REV"
else
	BRANCH="auto/proto-$REV"
fi
REPORT="$CACHE/reports/$REV.md"
# Branch já publicada que contém a deskwhats e o upstream atuais: nada a regenerar (o workflow só garante o PR).
if [[ $FORCE == 0 ]] && git -C "$TOOLS_REPO" rev-parse -q --verify "refs/remotes/origin/$BRANCH" >/dev/null; then
	if git -C "$TOOLS_REPO" merge-base --is-ancestor "$BASE_SHA" "origin/$BRANCH" &&
		git -C "$TOOLS_REPO" merge-base --is-ancestor "$UPSTREAM_SHA" "origin/$BRANCH"; then
		log "$BRANCH já publicado e em dia com $BASE_REF e $UPSTREAM_REF"
		result ensure-pr "$BRANCH" "$REV" "$(git -C "$TOOLS_REPO" rev-parse "origin/$BRANCH")"; exit 0
	fi
	[[ $FORK_ONLY == 1 ]] || die "$BRANCH já existe e está defasada; quem a atualiza é o workflow do fork"
	log "$BRANCH já existe, mas não contém $BASE_REF/$UPSTREAM_REF atuais: regenerando"
fi

# ---------------------------------------------------------------- 2. baixar e extrair
ensure_tools
if [[ $GENERATE == 1 ]]; then
	LIVE="$("$NODE" "$HERE/fetch.mjs" "$CACHE/waweb")"
	if [[ "$LIVE" != "$REV" ]]; then
		# Rollout do WA Web: o servidor alterna duas revisões. Recomeça do zero (a decisão por revisão só anda para a frente).
		TRY="${AUTOUPDATE_RETRY:-0}"
		((TRY < 4)) || die "a revisão segue alternando durante o download ($REV -> $LIVE) depois de $TRY novas tentativas"
		log "a revisão mudou durante o download ($REV -> $LIVE); nova tentativa $((TRY + 1))/4 em 60s"
		sleep 60
		AUTOUPDATE_RETRY=$((TRY + 1)) exec "$0" "${ORIG_ARGS[@]}"
	fi
fi
SNAP="$CACHE/waweb/$REV"

# ---------------------------------------------------------------- 3. deskwhats + merge do upstream
if [[ -d "$FORK_RUN" ]]; then git -C "$TOOLS_REPO" worktree remove --force "$FORK_RUN"; fi
git -C "$TOOLS_REPO" branch -D "$BRANCH" >/dev/null 2>&1 || true
git -C "$TOOLS_REPO" worktree add -q -b "$BRANCH" "$FORK_RUN" "$BASE_SHA"
MERGE_NOTE="upstream já contido na base"
if [[ "$UPSTREAM_NEW" != 0 ]]; then
	log "merge de $UPSTREAM_REF ($UPSTREAM_SHA) sobre $BASE_REF ($BASE_SHA)"
	MSG="Merge upstream/main (${UPSTREAM_SHA:0:9}) em deskwhats"
	if ! git -C "$FORK_RUN" merge -q --no-ff --no-edit -m "$MSG" "$UPSTREAM_SHA" >/dev/null 2>&1; then
		CONFLICTS="$(git -C "$FORK_RUN" diff --name-only --diff-filter=U)"
		OTHERS="$(grep -vE "$GENERATED_RE" <<<"$CONFLICTS" || true)"
		if [[ -z "$CONFLICTS" || -n "$OTHERS" ]]; then
			git -C "$FORK_RUN" merge --abort || true
			die "conflito no merge do upstream fora dos arquivos gerados: ${OTHERS:-erro sem conflito}; resolver à mão"
		fi
		git -C "$FORK_RUN" checkout --theirs -- $CONFLICTS || die "não consegui resolver conflito em gerados: $CONFLICTS"
		git -C "$FORK_RUN" add -- $CONFLICTS
		git -C "$FORK_RUN" commit -q --no-edit -m "$MSG" -m "Conflitos em arquivos gerados resolvidos com a versão do upstream: $(tr '\n' ' ' <<<"$CONFLICTS")"
		MERGE_NOTE="merge com conflito só em gerados, resolvido com a versão do upstream: $(tr '\n' ' ' <<<"$CONFLICTS")"
	else
		MERGE_NOTE="merge limpo"
	fi
fi
BEFORE_SHA="$(git -C "$FORK_RUN" rev-parse HEAD)"

# ---------------------------------------------------------------- 4. gerar
STAGE="$CACHE/stage/$REV"
rm -rf "$STAGE" && mkdir -p "$STAGE"
GEN_PROTOS=()
NOT_INCLUDED=()
COLLISIONS=()
BLOCKED=()
SKIPPED=()
if [[ $GENERATE == 0 ]]; then
	log "sem geração de protos"
elif [[ -n "$UPSTREAM_PROTO_REV" && "$UPSTREAM_PROTO_REV" -ge "$REV" ]]; then
	log "upstream já está em v$UPSTREAM_PROTO_REV >= $REV: sem geração"
else
	"$NODE" "$HERE/extract.cjs" "$SNAP/pbmodules.js" "$STAGE" --old="$FORK_RUN/proto" >&2
	cd "$STAGE"
	# Módulo novo entra só se algum .proto do fork passa a importá-lo.
	imported="$(cat */*.proto | sed -n 's/^import "\(.*\)";/\1/p' | sort -u)"
	for f in */*.proto; do
		if [[ " $SKIP_PROTOS " == *" $f "* ]]; then
			cmp -s "$f" "$FORK_RUN/proto/$f" || SKIPPED+=("$f")
			continue
		fi
		if [[ ! -f "$FORK_RUN/proto/$f" ]] && ! grep -qx "$f" <<<"$imported"; then
			NOT_INCLUDED+=("$f")
			continue
		fi
		# O WA Web pode trazer o mesmo pacote Go sob dois nomes de arquivo (ex.: WACert e WAWebProtobufsCert):
		# copiar o segundo redeclara os tipos. Fica de fora e vai para o relatório.
		if [[ ! -f "$FORK_RUN/proto/$f" ]] && compgen -G "$FORK_RUN/proto/$(dirname "$f")/*.proto" >/dev/null; then
			COLLISIONS+=("$f")
			continue
		fi
		if ! cmp -s "$f" "$FORK_RUN/proto/$f"; then
			mkdir -p "$FORK_RUN/proto/$(dirname "$f")"
			cp "$f" "$FORK_RUN/proto/$f"
			GEN_PROTOS+=("$f")
		fi
	done
	cd - >/dev/null
	# Proto atualizado que importa arquivo que o fork não tem (ex.: o import trocou para a variante colidente):
	# não dá para gerar; volta para a versão da base e vai para o relatório. Repete até estabilizar.
	changed=1
	while ((changed)); do
		changed=0
		KEEP=()
		for f in "${GEN_PROTOS[@]}"; do
			missing=""
			while read -r imp; do
				[[ -f "$FORK_RUN/proto/$imp" ]] || missing="$imp"
			done < <(sed -n 's/^import "\(.*\)";/\1/p' "$FORK_RUN/proto/$f")
			if [[ -n "$missing" ]]; then
				git -C "$FORK_RUN" checkout -q -- "proto/$f" 2>/dev/null || rm -f "$FORK_RUN/proto/$f"
				BLOCKED+=("$f (importa $missing, que o fork não tem)")
				changed=1
			else
				KEEP+=("$f")
			fi
		done
		GEN_PROTOS=("${KEEP[@]}")
	done
	if ((${#GEN_PROTOS[@]} > 0)); then
		log "regenerando ${#GEN_PROTOS[@]} .pb.go"
		(cd "$FORK_RUN/proto" && PATH="$TOOLBIN:$PATH" "$PROTOC" --go_out=. --go_opt=paths=source_relative "${GEN_PROTOS[@]}")
		(cd "$FORK_RUN/proto" && "$TOOLBIN/goimports" -local go.mau.fi/whatsmeow -w $(printf '%s\n' "${GEN_PROTOS[@]}" | sed 's/\.proto$/.pb.go/'))
	fi
	sed -i.bak "s/^var waVersion = WAVersionContainer{2, 3000, [0-9]*}/var waVersion = WAVersionContainer{2, 3000, $REV}/" "$FORK_RUN/store/clientpayload.go"
	rm -f "$FORK_RUN/store/clientpayload.go.bak"
	grep -q "WAVersionContainer{2, 3000, $REV}" "$FORK_RUN/store/clientpayload.go" || die "versão embutida não atualizada"
fi

# ---------------------------------------------------------------- 5. diff de esquema
descset() { # $1 = árvore proto, $2 = saída
	(cd "$1" && "$PROTOC" --include_imports --descriptor_set_out="$2" $(ls */*.proto | grep -v -f <(sed -n 's#^\([A-Za-z].*\)$#^\1/#p' .gitignore)))
}
OLD_TREE="$CACHE/stage/$REV-before"
rm -rf "$OLD_TREE" && mkdir -p "$OLD_TREE"
git -C "$FORK_RUN" archive "$BEFORE_SHA" proto | tar -x -C "$OLD_TREE"
descset "$OLD_TREE/proto" "$CACHE/stage/$REV-old.pb"
descset "$FORK_RUN/proto" "$CACHE/stage/$REV-new.pb"
DIFF_ARGS=(-old "$CACHE/stage/$REV-old.pb" -new "$CACHE/stage/$REV-new.pb" -json "$CACHE/stage/$REV-schema.json")
if [[ $FORK_ONLY == 1 ]]; then
	DIFF_ARGS+=(-src "$FORK_RUN" -fork-only)
else
	MEOW_SRC="$CACHE/stage/$REV-meowbot-src"
	rm -rf "$MEOW_SRC" && mkdir -p "$MEOW_SRC"
	git -C "$WHATICKET" fetch -q origin
	git -C "$WHATICKET" archive "$MEOW_BASE" meowbot | tar -x -C "$MEOW_SRC"
	DIFF_ARGS+=(-src "$FORK_RUN,$MEOW_SRC/meowbot")
fi
SCHEMA_MD="$("$TOOLBIN/protodiff" "${DIFF_ARGS[@]}")"
# Commits do upstream integrados; os que mexem no núcleo da sessão pedem leitura antes de promover.
RISKY='^(prekeys\.go|store/|retry\.go|message\.go|handshake\.go|socket/|receipt\.go|send\.go|keepalive\.go|connectionevents\.go|client\.go)'
UPSTREAM_MD="$(git -C "$TOOLS_REPO" log --reverse --format='%H %s' "$MERGE_BASE..$UPSTREAM_REF" | while read -r sha subject; do
	files="$(git -C "$TOOLS_REPO" diff-tree --no-commit-id --name-only -r "$sha" | tr '\n' ' ')"
	if grep -qE "$RISKY" <<<"$(tr ' ' '\n' <<<"$files")"; then klass="**revisar** (núcleo da sessão)"; else klass="baixo"; fi
	echo "- ${sha:0:9} $subject: $klass; arquivos: $files"
done)"
# Pacotes do fork que esta fonte (WA Web) não traz: ficam como estão e não são verificados aqui.
UNCOVERED="$(cd "$FORK_RUN/proto" && for f in */*.proto; do [[ -f "$STAGE/$f" ]] || printf '%s ' "$f"; done)"
PREV_REV="$(ls "$CACHE/waweb" | grep -E '^[0-9]+$' | sort -n | awk -v r="$REV" '$1 < r' | tail -1)"
CONTRACT_ARGS=("$CACHE/waweb" "$REV" "${PREV_REV:--}" "$FORK_RUN")
[[ -n "$OLD_MODULES" ]] && CONTRACT_ARGS+=("--old-modules=$OLD_MODULES")
CONTRACT_MD="(sem download nesta execução)"
CONTRACT_JSON="$CACHE/stage/$REV-contract.json"
rm -f "$CONTRACT_JSON"
[[ $GENERATE == 1 ]] && CONTRACT_MD="$("$NODE" "$HERE/contract.mjs" "${CONTRACT_ARGS[@]}" --json="$CONTRACT_JSON")"

# ---------------------------------------------------------------- 6. testes do fork
FORK_TESTS="ok"
log "go build/vet/test do fork"
(cd "$FORK_RUN" && go build ./... && go vet ./... && go test ./... >"$CACHE/stage/$REV-fork-test.log" 2>&1) || FORK_TESTS="falhou"
[[ "$FORK_TESTS" == ok ]] || { tail -40 "$CACHE/stage/$REV-fork-test.log" >&2; die "testes do fork falharam (log em $CACHE/stage/$REV-fork-test.log)"; }

# Gate do merge automático (ver gate.mjs): decide se o workflow mescla o PR sozinho.
GATE_CONTRACT="$CONTRACT_JSON"; [[ $GENERATE == 1 ]] || GATE_CONTRACT=none
GATE_MD="$("$NODE" "$HERE/gate.mjs" --schema="$CACHE/stage/$REV-schema.json" --contract="$GATE_CONTRACT" --fork="$FORK_RUN" --base="$BASE_SHA" --out="$CACHE/stage/$REV-gate.env")"
GATE="$(sed -n 's/^GATE=//p' "$CACHE/stage/$REV-gate.env")"
log "gate: $GATE"

MEOW_DEFAULT="não executado"
[[ $FORK_ONLY == 1 ]] && MEOW_DEFAULT="não executado aqui (repositório privado; etapa à parte)"
write_report() {
	local status="$1" fork_sha="${2:-}" meow_sha="${3:-}"
	{
		echo "# whatsmeow: atualização automática para v$REV"
		echo
		echo "- WA Web: $LAST -> **$REV** (2.3000.$REV); revisão anterior no cache: ${PREV_REV:-nenhuma}"
		echo "- Base: \`$BASE_REF\` @ ${BASE_SHA:0:9}"
		echo "- Upstream: $UPSTREAM_REF @ ${UPSTREAM_SHA:0:9} (proto v$UPSTREAM_PROTO_REV), $UPSTREAM_NEW commit(s) novos desde a base; $MERGE_NOTE"
		echo "- Fork: branch \`$BRANCH\` ${fork_sha:+@ ${fork_sha:0:12}}"
		if [[ -n "$meow_sha" ]]; then echo "- Meowbot: branch \`auto/whatsmeow-$REV\` @ ${meow_sha:0:12}"; else echo "- Meowbot: não alterado"; fi
		echo "- Resultado: **$status**"
		echo
		echo "## .proto regenerados (${#GEN_PROTOS[@]})"
		printf -- '- %s\n' "${GEN_PROTOS[@]:-nenhum}"
		echo
		echo "Fora do fork (módulo novo sem import): ${NOT_INCLUDED[*]:-nenhum}. Não regenerados de propósito (fonte não é só o WA Web): ${SKIPPED[*]:-nenhum}."
		echo
		echo "Colisão de pacote (mesmo diretório Go com outro nome de arquivo; não copiados): ${COLLISIONS[*]:-nenhum}. Atualização bloqueada por import ausente (mantidos na versão da base; revisar à mão): ${BLOCKED[*]:-nenhum}."
		echo
		echo "Não cobertos pelo WA Web nesta execução (Messenger/Instagram ou carregados sob demanda; inalterados e não verificados): ${UNCOVERED:-nenhum}"
		echo
		echo "## Commits do upstream integrados ($UPSTREAM_NEW)"
		echo "${UPSTREAM_MD:-nenhum}"
		echo
		echo "## Esquema protobuf, campo a campo"
		echo
		echo "$SCHEMA_MD"
		echo
		echo "## Contrato além do protobuf"
		echo
		echo "$CONTRACT_MD"
		echo
		echo "${GATE_MD:-}"
		echo
		echo "## Testes"
		echo "- fork: go build ./..., go vet ./..., go test ./...: $FORK_TESTS"
		echo "- meowbot: ${MEOW_TESTS:-$MEOW_DEFAULT}"
	} >"$REPORT"
}

# ---------------------------------------------------------------- 7. commit do fork
mkdir -p "$FORK_RUN/tools/autoupdate/reports"
cat >"$FORK_RUN/tools/autoupdate/state.json" <<EOF
{
	"revision": "$REV",
	"version": "2.3000.$REV",
	"upstream": "$UPSTREAM_SHA",
	"generated_at": "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
}
EOF
MEOW_TESTS=""
if [[ $FORK_ONLY == 1 ]]; then write_report "fork ok"; else write_report "fork ok; meowbot pendente"; fi
cp "$REPORT" "$FORK_RUN/tools/autoupdate/reports/$REV.md"
git -C "$FORK_RUN" add -A proto store/clientpayload.go tools/autoupdate/state.json tools/autoupdate/reports
if [[ $GENERATE == 1 ]]; then SUBJ="proto: atualiza para v$REV"; else SUBJ="autoupdate: integra upstream ${UPSTREAM_SHA:0:9} sobre v$REV"; fi
git -C "$FORK_RUN" commit -q -m "$SUBJ" -m "Gerado por tools/autoupdate a partir do WhatsApp Web $REV. Relatório em tools/autoupdate/reports/$REV.md."
FORK_SHA="$(git -C "$FORK_RUN" rev-parse HEAD)"
log "fork: $BRANCH @ $FORK_SHA"

# ---------------------------------------------------------------- 8. meowbot
if [[ $SKIP_MEOW == 1 ]]; then
	if [[ $FORK_ONLY == 1 ]]; then write_report "fork ok" "$FORK_SHA"; else write_report "fork ok; meowbot não executado" "$FORK_SHA"; fi
	cp "$REPORT" "$OUT/report.md" 2>/dev/null || { mkdir -p "$OUT" && cp "$REPORT" "$OUT/report.md"; }
	result publish "$BRANCH" "$REV" "$FORK_SHA"
	log "relatório: $REPORT"
	exit 0
fi
if [[ $PUSH == 1 ]]; then
	git -C "$FORK_RUN" push --no-verify -q origin "$BRANCH"
	# Pseudo-versão (o fork não tem tag): v0.0.0-<data UTC do commit>-<12 do sha>.
	REPLACE="$FORK_MODULE@v0.0.0-$(TZ=UTC git -C "$FORK_RUN" log -1 --format=%cd --date=format-local:%Y%m%d%H%M%S "$FORK_SHA")-${FORK_SHA:0:12}"
else
	REPLACE="$FORK_RUN"
fi
git -C "$WHATICKET" fetch -q origin
MBRANCH="auto/whatsmeow-$REV"
if [[ -d "$MEOW_RUN" ]]; then git -C "$WHATICKET" worktree remove --force "$MEOW_RUN"; fi
git -C "$WHATICKET" branch -D "$MBRANCH" >/dev/null 2>&1 || true
git -C "$WHATICKET" worktree add -q -b "$MBRANCH" "$MEOW_RUN" "$MEOW_BASE"
cd "$MEOW_RUN/meowbot"
go mod edit -replace "go.mau.fi/whatsmeow=$REPLACE"
GOPROXY="${GOPROXY_MEOW:-direct}" GONOSUMDB="$FORK_MODULE" GOFLAGS=-mod=mod go mod tidy

PG_CONTAINER="autoupdate-pg-$$"
STARTED_COLIMA=0
cleanup_pg() {
	docker rm -f "$PG_CONTAINER" >/dev/null 2>&1 || true
	if [[ $STARTED_COLIMA == 1 ]]; then colima stop >/dev/null 2>&1 || true; fi
}
trap cleanup_pg EXIT
if ! docker info >/dev/null 2>&1; then
	if command -v colima >/dev/null; then
		log "subindo colima"
		colima start --cpu 2 --memory 2 >/dev/null 2>&1 && STARTED_COLIMA=1
	fi
fi
PG_PASS="autoupdate$$"
docker run -d --rm --name "$PG_CONTAINER" -e POSTGRES_PASSWORD="$PG_PASS" -p 127.0.0.1::5432 postgres:13 >/dev/null
PG_PORT="$(docker port "$PG_CONTAINER" 5432/tcp | head -1 | sed 's/.*://')"
for _ in $(seq 1 60); do docker exec "$PG_CONTAINER" pg_isready -U postgres >/dev/null 2>&1 && break; sleep 1; done
docker exec "$PG_CONTAINER" createdb -U postgres meowbot_test
export MEOWBOT_TEST_PG="postgres://postgres:$PG_PASS@127.0.0.1:$PG_PORT/meowbot_test?sslmode=disable"
export POC_TEST_PG="$MEOWBOT_TEST_PG"
log "go vet + go test -p 2 do meowbot (Postgres descartável na porta $PG_PORT)"
MEOW_TESTS="ok"
(go vet ./... && go test -p 2 -json ./... >"$CACHE/stage/$REV-meowbot-test.json" 2>"$CACHE/stage/$REV-meowbot-test.log") || MEOW_TESTS="falhou"
count_action() { grep -c "\"Action\":\"$1\",\"Package\":\"[^\"]*\",\"Test\"" "$CACHE/stage/$REV-meowbot-test.json" || true; }
MEOW_COUNTS="$(count_action pass) passaram, $(count_action skip) pulados, $(count_action fail) falharam"
grep '"Action":"skip","Package":"[^"]*","Test"' "$CACHE/stage/$REV-meowbot-test.json" | sed 's/.*"Test":"\([^"]*\)".*/\1/' >"$CACHE/stage/$REV-meowbot-skipped.txt" || true
cleanup_pg
trap - EXIT
if [[ "$MEOW_TESTS" != ok ]]; then
	grep '"Action":"fail"' "$CACHE/stage/$REV-meowbot-test.json" | tail -20 >&2 || true
	tail -40 "$CACHE/stage/$REV-meowbot-test.log" >&2
	MEOW_TESTS="falhou ($MEOW_COUNTS)"
	write_report "meowbot falhou" "$FORK_SHA"
	die "testes do meowbot falharam (log em $CACHE/stage/$REV-meowbot-test.json; relatório $REPORT)"
fi
MEOW_TESTS="ok: go vet ./..., go test -p 2 ./... com Postgres 13 descartável ($MEOW_COUNTS; pulados: $(tr '\n' ' ' <"$CACHE/stage/$REV-meowbot-skipped.txt"))"

if [[ $PUSH == 0 ]]; then
	write_report "tudo passou (sem push: meowbot testado com replace local, sem commit)" "$FORK_SHA"
	git -C "$MEOW_RUN" checkout -q -- meowbot/go.mod meowbot/go.sum
	log "relatório: $REPORT"
	exit 0
fi
git -C "$MEOW_RUN" add meowbot/go.mod meowbot/go.sum
git -C "$MEOW_RUN" commit -q -m "chore(meowbot): whatsmeow com o WhatsApp Web $REV" -m "replace para $REPLACE (branch $BRANCH do fork). Gerado por tools/autoupdate do fork."
MEOW_SHA="$(git -C "$MEOW_RUN" rev-parse HEAD)"
write_report "tudo passou" "$FORK_SHA" "$MEOW_SHA"
cp "$REPORT" "$FORK_RUN/tools/autoupdate/reports/$REV.md"
git -C "$FORK_RUN" add tools/autoupdate/reports
git -C "$FORK_RUN" commit -q -m "autoupdate: relatório final de v$REV"
git -C "$FORK_RUN" push --no-verify -q origin "$BRANCH"
git -C "$MEOW_RUN" push --no-verify -q -u origin "$MBRANCH"
log "meowbot: $MBRANCH @ $MEOW_SHA"
log "relatório: $REPORT"
