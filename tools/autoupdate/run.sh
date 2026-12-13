#!/usr/bin/env bash
# Atualização automática do fork do whatsmeow a partir do WhatsApp Web.
#
#  1. compara a revisão no ar (client_revision) com a última aplicada (state.json / store/clientpayload.go)
#  2. baixa o WA Web, extrai os .proto, regenera só os .pb.go que mudaram, atualiza a versão embutida
#  3. monta auto/proto-<rev> = upstream/main + nossos commits (cherry-pick; para em conflito)
#  4. go build + go test do fork; meowbot aponta para o novo commit; go vet + go test -p 2
#  5. relatório markdown (esquema campo a campo + contrato) e, só se tudo passar, commits nas branches auto/*
#
# Nada vai para produção. Push só das branches auto/* (com --push).
#
# Uso: tools/autoupdate/run.sh [--push] [--force] [--skip-meowbot] [--old-modules=<dir de módulos da revisão anterior>]
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
TOOLS_REPO="$(cd "$HERE/../.." && pwd)"
CACHE="${AUTOUPDATE_CACHE:-$HOME/.cache/whatsmeow-autoupdate}"
WORKTREES="${AUTOUPDATE_WORKTREES:-$HOME/repositorios/cw2/worktrees}"
FORK_RUN="$WORKTREES/whatsmeow-auto-run"
MEOW_RUN="$WORKTREES/whatsmeow-autoupdate"
WHATICKET="${WHATICKET_REPO:-$HOME/repositorios/cw2/whaticketgpt}"
BASE_BRANCH="${BASE_BRANCH:-deskwhats-auto}"
UPSTREAM_REF="${UPSTREAM_REF:-upstream/main}"
MEOW_BASE="${MEOW_BASE:-origin/main}"
FORK_MODULE="github.com/wlfonseca/whatsmeow"
NODE="${NODE:-$(ls -d "$HOME"/.nvm/versions/node/v22.*/bin/node 2>/dev/null | tail -1)}"
NODE="${NODE:-node}"
PROTOC_VERSION=34.1
PROTOC_GEN_GO_VERSION=v1.36.11
# Pacotes que não saem do WA Web (Messenger/Instagram) ou que juntam mais de uma fonte: só relatório.
SKIP_PROTOS="waCommon/WACommon.proto"

PUSH=0; FORCE=0; SKIP_MEOW=0; OLD_MODULES=""
for a in "$@"; do
	case "$a" in
	--push) PUSH=1 ;;
	--force) FORCE=1 ;;
	--skip-meowbot) SKIP_MEOW=1 ;;
	--old-modules=*) OLD_MODULES="${a#--old-modules=}" ;;
	*) echo "opção desconhecida: $a" >&2; exit 2 ;;
	esac
done

log() { printf '[autoupdate %s] %s\n' "$(date +%H:%M:%S)" "$*" >&2; }
die() { log "PAROU: $*"; exit 1; }

TOOLBIN="$CACHE/tools/bin"
PROTOC="$CACHE/tools/protoc-$PROTOC_VERSION/bin/protoc"
ensure_tools() {
	mkdir -p "$TOOLBIN"
	if [[ ! -x "$PROTOC" ]]; then
		local os arch
		case "$(uname -s)-$(uname -m)" in
		Darwin-arm64) os=osx; arch=aarch_64 ;;
		Darwin-x86_64) os=osx; arch=x86_64 ;;
		Linux-x86_64) os=linux; arch=x86_64 ;;
		Linux-aarch64) os=linux; arch=aarch_64 ;;
		*) die "plataforma sem protoc" ;;
		esac
		curl -sSLf -o "$CACHE/tools/protoc.zip" "https://github.com/protocolbuffers/protobuf/releases/download/v$PROTOC_VERSION/protoc-$PROTOC_VERSION-$os-$arch.zip"
		mkdir -p "$CACHE/tools/protoc-$PROTOC_VERSION" && unzip -qo "$CACHE/tools/protoc.zip" -d "$CACHE/tools/protoc-$PROTOC_VERSION"
	fi
	"$PROTOC" --version | grep -q "libprotoc $PROTOC_VERSION" || die "protoc diferente de $PROTOC_VERSION"
	[[ -x "$TOOLBIN/protoc-gen-go" ]] && "$TOOLBIN/protoc-gen-go" --version | grep -q "$PROTOC_GEN_GO_VERSION" ||
		GOBIN="$TOOLBIN" go install "google.golang.org/protobuf/cmd/protoc-gen-go@$PROTOC_GEN_GO_VERSION"
	[[ -x "$TOOLBIN/goimports" ]] || GOBIN="$TOOLBIN" go install golang.org/x/tools/cmd/goimports@latest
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
git -C "$TOOLS_REPO" remote get-url upstream >/dev/null 2>&1 || git -C "$TOOLS_REPO" remote add upstream https://github.com/tulir/whatsmeow.git
git -C "$TOOLS_REPO" fetch -q upstream main
git -C "$TOOLS_REPO" fetch -q origin
REV="$("$NODE" "$HERE/fetch.mjs" "$CACHE/waweb" --revision-only)"
LAST="$(applied_revision "$BASE_BRANCH")"
UPSTREAM_SHA="$(git -C "$TOOLS_REPO" rev-parse "$UPSTREAM_REF")"
MERGE_BASE="$(git -C "$TOOLS_REPO" merge-base "$UPSTREAM_REF" "$BASE_BRANCH")"
UPSTREAM_NEW="$(git -C "$TOOLS_REPO" rev-list --count "$MERGE_BASE..$UPSTREAM_REF")"
UPSTREAM_PROTO_REV="$(git -C "$TOOLS_REPO" show "$UPSTREAM_REF:store/clientpayload.go" | sed -n 's/^var waVersion = WAVersionContainer{2, 3000, \([0-9]*\)}/\1/p')"
log "WA Web no ar: $REV; aplicada em $BASE_BRANCH: $LAST; upstream: v$UPSTREAM_PROTO_REV, $UPSTREAM_NEW commit(s) novos"
GENERATE=1
# Durante o rollout o servidor alterna duas revisões: só anda para a frente.
if [[ $FORCE == 0 && "$REV" -le "$LAST" ]]; then
	if [[ "$UPSTREAM_NEW" == 0 ]]; then log "nada a fazer"; exit 0; fi
	REV="$LAST"
	GENERATE=0
	log "revisão no ar não é mais nova; integrando só o upstream sobre v$REV"
fi
BRANCH="auto/proto-$REV"
REPORT="$CACHE/reports/$REV.md"
if [[ $FORCE == 0 ]] && git -C "$TOOLS_REPO" ls-remote --exit-code --heads origin "$BRANCH" >/dev/null 2>&1; then
	log "$BRANCH já publicado, aguardando promoção; nada a fazer"
	exit 0
fi

# ---------------------------------------------------------------- 2. baixar e extrair
ensure_tools
if [[ $GENERATE == 1 ]]; then
	LIVE="$("$NODE" "$HERE/fetch.mjs" "$CACHE/waweb")"
	[[ "$LIVE" == "$REV" ]] || die "a revisão mudou durante o download ($REV -> $LIVE); rodar de novo"
fi
SNAP="$CACHE/waweb/$REV"

# ---------------------------------------------------------------- 3. upstream + nossos commits
OURS=($(git -C "$TOOLS_REPO" rev-list --reverse --no-merges "$MERGE_BASE..$BASE_BRANCH"))
if [[ -d "$FORK_RUN" ]]; then git -C "$TOOLS_REPO" worktree remove --force "$FORK_RUN"; fi
git -C "$TOOLS_REPO" branch -D "$BRANCH" >/dev/null 2>&1 || true
git -C "$TOOLS_REPO" worktree add -q -b "$BRANCH" "$FORK_RUN" "$UPSTREAM_REF"
log "aplicando ${#OURS[@]} commit(s) nossos sobre $UPSTREAM_REF ($UPSTREAM_SHA)"
for c in "${OURS[@]}"; do
	if ! git -C "$FORK_RUN" cherry-pick --allow-empty -x "$c" >/dev/null 2>&1; then
		git -C "$FORK_RUN" cherry-pick --abort || true
		die "conflito ao aplicar $(git -C "$TOOLS_REPO" log -1 --format='%h %s' "$c") sobre o upstream; resolver à mão"
	fi
done
BEFORE_SHA="$(git -C "$FORK_RUN" rev-parse HEAD)"

# ---------------------------------------------------------------- 4. gerar
STAGE="$CACHE/stage/$REV"
rm -rf "$STAGE" && mkdir -p "$STAGE"
GEN_PROTOS=()
NOT_INCLUDED=()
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
		if ! cmp -s "$f" "$FORK_RUN/proto/$f"; then
			mkdir -p "$FORK_RUN/proto/$(dirname "$f")"
			cp "$f" "$FORK_RUN/proto/$f"
			GEN_PROTOS+=("$f")
		fi
	done
	cd - >/dev/null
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
MEOW_SRC="$CACHE/stage/$REV-meowbot-src"
rm -rf "$MEOW_SRC" && mkdir -p "$MEOW_SRC"
git -C "$WHATICKET" fetch -q origin
git -C "$WHATICKET" archive "$MEOW_BASE" meowbot | tar -x -C "$MEOW_SRC"
SCHEMA_MD="$("$TOOLBIN/protodiff" -old "$CACHE/stage/$REV-old.pb" -new "$CACHE/stage/$REV-new.pb" -src "$FORK_RUN,$MEOW_SRC/meowbot" -json "$CACHE/stage/$REV-schema.json")"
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
[[ $GENERATE == 1 ]] && CONTRACT_MD="$("$NODE" "$HERE/contract.mjs" "${CONTRACT_ARGS[@]}")"

# ---------------------------------------------------------------- 6. testes do fork
FORK_TESTS="ok"
log "go build/vet/test do fork"
(cd "$FORK_RUN" && go build ./... && go vet ./... && go test ./... >"$CACHE/stage/$REV-fork-test.log" 2>&1) || FORK_TESTS="falhou"
[[ "$FORK_TESTS" == ok ]] || { tail -40 "$CACHE/stage/$REV-fork-test.log" >&2; die "testes do fork falharam (log em $CACHE/stage/$REV-fork-test.log)"; }

write_report() {
	local status="$1" fork_sha="${2:-}" meow_sha="${3:-}"
	{
		echo "# whatsmeow: atualização automática para v$REV"
		echo
		echo "- WA Web: $LAST -> **$REV** (2.3000.$REV); revisão anterior no cache: ${PREV_REV:-nenhuma}"
		echo "- Upstream: $UPSTREAM_REF @ ${UPSTREAM_SHA:0:9} (proto v$UPSTREAM_PROTO_REV), $UPSTREAM_NEW commit(s) novos desde a base"
		echo "- Nossos commits reaplicados: ${#OURS[@]}"
		echo "- Fork: branch \`$BRANCH\` ${fork_sha:+@ ${fork_sha:0:12}}"
		if [[ -n "$meow_sha" ]]; then echo "- Meowbot: branch \`auto/whatsmeow-$REV\` @ ${meow_sha:0:12}"; else echo "- Meowbot: não alterado"; fi
		echo "- Resultado: **$status**"
		echo
		echo "## .proto regenerados (${#GEN_PROTOS[@]})"
		printf -- '- %s\n' "${GEN_PROTOS[@]:-nenhum}"
		echo
		echo "Fora do fork (módulo novo sem import): ${NOT_INCLUDED[*]:-nenhum}. Não regenerados de propósito (fonte não é só o WA Web): ${SKIPPED[*]:-nenhum}."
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
		echo "## Testes"
		echo "- fork: go build ./..., go vet ./..., go test ./...: $FORK_TESTS"
		echo "- meowbot: ${MEOW_TESTS:-não executado}"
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
write_report "fork ok; meowbot pendente"
cp "$REPORT" "$FORK_RUN/tools/autoupdate/reports/$REV.md"
git -C "$FORK_RUN" add -A proto store/clientpayload.go tools/autoupdate/state.json tools/autoupdate/reports
git -C "$FORK_RUN" commit -q -m "proto: atualiza para v$REV" -m "Gerado por tools/autoupdate a partir do WhatsApp Web $REV. Relatório em tools/autoupdate/reports/$REV.md."
FORK_SHA="$(git -C "$FORK_RUN" rev-parse HEAD)"
log "fork: $BRANCH @ $FORK_SHA"

# ---------------------------------------------------------------- 8. meowbot
if [[ $SKIP_MEOW == 1 ]]; then
	write_report "fork ok; meowbot não executado" "$FORK_SHA"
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
