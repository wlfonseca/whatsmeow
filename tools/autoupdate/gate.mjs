// Decide se a atualização entra sozinha na deskwhats (merge do PR pelo workflow) ou espera
// revisão humana. Bloqueia só o que é de alto risco para a sessão:
//   - esquema: mudança "manual" que não seja remoção sem uso (renumerado, renomeado, tipo,
//     label, oneof) ou remoção que o código do fork usa;
//   - módulos do WA Web alterados/novos nos grupos Signal/PQ e handshake/noise/versão, na
//     codificação protobuf fora dos .pb, e WASmax da sequência de login;
//   - código escrito à mão (merge do upstream) em prekeys, signal, noise/socket, binary/token
//     (encoder), payload de login, pareamento, migrations do sqlstore, ou troca da libsignal.
// Remoção sem uso no fork passa: o Go guarda o campo como desconhecido e reenvia. Se o meowbot
// usar o campo, o go build do promotor quebra antes de qualquer troca (é essa a proteção).
// Módulo removido do WA Web só bloqueia nos grupos Signal/PQ e handshake/noise/versão.
// Sem revisão anterior no cache não há comparação de módulos: manual. --contract=none: só
// integração do upstream (sem WA Web novo), vale o resto.
//
// Uso: node gate.mjs --schema=<schema.json> --contract=<contract.json> --fork=<dir> --base=<sha> --out=<gate.env>
// Escreve markdown em stdout e GATE=auto|manual em --out.
import fs from "node:fs"
import {execFileSync} from "node:child_process"

const arg = k => process.argv.find(a => a.startsWith(`--${k}=`))?.slice(k.length + 3)
const schemaPath = arg("schema"), contractPath = arg("contract"), fork = arg("fork"), base = arg("base"), outPath = arg("out")
if (!fork || !base || !outPath) {
	console.error("uso: gate.mjs --schema= --contract= --fork= --base= --out=")
	process.exit(2)
}
const reasons = []
const block = r => reasons.push(r)

// Esquema
if (schemaPath && fs.existsSync(schemaPath)) {
	const changes = JSON.parse(fs.readFileSync(schemaPath, "utf8")) || []
	for (const c of changes) {
		if (!String(c.class).startsWith("precisa código manual")) continue
		const removal = /removid/.test(c.kind)
		if (removal && !(c.used_by?.length)) continue
		block(`esquema: ${c.kind} em \`${c.element}\`${c.used_by?.length ? ` (usado: ${c.used_by.join(", ")})` : ""}`)
	}
}

// Módulos do WA Web
const HIGH_GROUPS = new Set(["Signal/PQ", "handshake/noise/versão"])
const LOGIN_SMAX = /(PreKey|Prekey|Passive|Login|Pair|Digest|Encrypt|Ping|Offline|Props|Companion|Device|Noise|Register)/
if (contractPath === "none") {
	// Só integração do upstream, sem WA Web novo: não há módulos a comparar.
} else if (!contractPath || !fs.existsSync(contractPath)) {
	block("contrato: sem relatório de módulos nesta execução")
} else {
	const contract = JSON.parse(fs.readFileSync(contractPath, "utf8"))
	if (!contract.compared) block("contrato: sem revisão anterior no cache para comparar módulos")
	for (const r of contract.rows || []) {
		// Removido só bloqueia em Signal/PQ e handshake/noise (ex.: WAWebCanonicalNoiseAuth* em 1058881863).
		if (r.kind === "removido") {
			if (HIGH_GROUPS.has(r.group)) block(`módulo removido: ${r.module} (${r.group})`)
			continue
		}
		const k = String(r.klass)
		if (k.startsWith("sem impacto") || k.includes("variante do empacotador")) continue
		const smaxLogin = /^WASmax/.test(r.module) && LOGIN_SMAX.test(r.module)
		const encoder = r.group === "codificação protobuf" && !k.includes("gerável")
		if (HIGH_GROUPS.has(r.group) || smaxLogin || encoder) block(`módulo ${r.kind}: ${r.module} (${r.group}, ${k})`)
	}
}

// Código escrito à mão entre a base e a árvore atual (merge do upstream)
const git = (...a) => execFileSync("git", ["-C", fork, ...a], {encoding: "utf8", maxBuffer: 64 << 20})
const files = git("diff", "--name-only", base).split("\n").filter(Boolean)
const RISKY = /^(prekeys\.go|handshake\.go|pair\.go|pair-code\.go|socket\/|binary\/|util\/keys\/|store\/signal\.go|store\/sqlstore\/)/
for (const f of files) if (RISKY.test(f)) block(`código: ${f}`)
if (files.includes("store/clientpayload.go")) {
	const lines = git("diff", "-U0", base, "--", "store/clientpayload.go").split("\n")
		.filter(l => /^[+-]/.test(l) && !/^(\+\+\+|---)/.test(l) && !/var waVersion = WAVersionContainer/.test(l))
	if (lines.length) block("código: store/clientpayload.go além da versão (payload de login)")
}
if (files.includes("go.mod")) {
	const lines = git("diff", "-U0", base, "--", "go.mod").split("\n").filter(l => /^[+-][^+-]/.test(l) && /libsignal/.test(l))
	if (lines.length) block("código: go.mod troca a libsignal")
}

const gate = reasons.length ? "manual" : "auto"
fs.writeFileSync(outPath, `GATE=${gate}\n`)
const md = [`## Gate de merge automático: **${gate}**`, ""]
if (reasons.length) md.push("Itens de alto risco (o PR espera revisão humana):", "", ...reasons.map(r => `- ${r}`))
else md.push("Nenhum item de alto risco: o workflow mescla o PR (merge commit) e o promotor do meowbot testa e troca por canário.")
process.stdout.write(md.join("\n") + "\n")
