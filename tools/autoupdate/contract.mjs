// Contrato com o servidor do WhatsApp, além do esquema protobuf: compara os módulos do
// WA Web entre duas revisões (ou audita uma só) e cruza com o que o whatsmeow usa.
// Nenhum módulo é descartado pelo nome: o nome só agrupa. "Sem impacto" exige prova
// (assinatura de contrato idêntica: tags, atributos, literais e chamadas a outros módulos).
//
// Uso: node contract.mjs <cache> <rev nova> <rev anterior|-> <raiz do fork> [--old-modules=<dir>]
// Escreve markdown em stdout.
import fs from "node:fs"
import path from "node:path"

const [, , cacheDir, newRev, oldRevArg, forkRoot, ...rest] = process.argv
const oldModulesArg = rest.find(a => a.startsWith("--old-modules="))?.slice("--old-modules=".length)
const normalize = body => body.replace(/[\s()]+/g, "")

const GROUPS = [
	["IQ/stanza (WASmax)", /^WASmax/],
	["codificação protobuf", /^(encodeProtobuf|decodeProtobuf|WAProto|.*\.pb$)/],
	["handshake/noise/versão", /(Noise|Handshake|ClientPayload|Version|Login|Pair)/],
	["Signal/PQ", /(Signal|PQ|Pq|Kyber|Xwing|Hpke|Prekey|PreKey|Identity)/],
	["ack/recibo", /(Ack|Receipt|Retry)/],
	["presença/chat state", /(Presence|ChatState|Composing)/],
	["modo passivo/sessão", /(Passive|Offline|Resume|Socket|Comms|Stanza|Binary|Jid)/],
	["envio/recebimento de mensagem", /(Send|Msg|Message|E2E|Encrypt|Decrypt)/],
]
const groupOf = name => GROUPS.find(([, re]) => re.test(name))?.[0] ?? "outros"

function loadRev(rev) {
	const dir = path.join(cacheDir, rev)
	const manifest = JSON.parse(fs.readFileSync(path.join(dir, "manifest.json"), "utf8"))
	return {dir, manifest}
}
const fileOf = name => `${name.replace(/[^A-Za-z0-9_.$-]/g, "_")}.js`
const readModule = (dir, name) => {
	for (const sub of ["modules", "alternates", ""]) {
		const p = path.join(dir, sub, fileOf(name))
		if (fs.existsSync(p)) return fs.readFileSync(p, "utf8")
	}
	return null
}

// Assinatura de contrato de um módulo: o que ele põe ou espera no fio.
function signature(code) {
	const sig = new Set()
	const add = (kind, re) => {
		for (const m of code.matchAll(re)) sig.add(`${kind}:${m[1]}`)
	}
	add("tag", /(?:assertTag|ChildWithTag|childrenWithTag|optionalChildWithTag|flattenedChildWithTag|smax|tagIs)\([^,()]*,?\s*"([^"]+)"/g)
	add("tag", /\bsmax\("([^"]+)"/g)
	add("attr", /attr\w*\([^,()]*,\s*"([^"]+)"/g)
	add("attr", /\b([A-Za-z_][\w-]*):(?:o\("WASmax|"[^"]*"|![01]|\d)/g)
	add("lit", /"([a-z][\w:.-]{1,40})"/g)
	add("dep", /\bo\("([^"]+)"\)\.(\w+)/g)
	return sig
}

function xmlnsList(code) {
	return [...new Set([...code.matchAll(/xmlns\s*:\s*"([^"]+)"/g)].map(m => m[1]))]
}

function grepFork(needle) {
	const hits = []
	const walk = dir => {
		for (const ent of fs.readdirSync(dir, {withFileTypes: true})) {
			if ([".git", "proto", "tools"].includes(ent.name)) continue
			const p = path.join(dir, ent.name)
			if (ent.isDirectory()) walk(p)
			else if (ent.name.endsWith(".go") && !ent.name.endsWith("_test.go")) {
				if (fs.readFileSync(p, "utf8").includes(`"${needle}"`)) hits.push(path.relative(forkRoot, p))
			}
		}
	}
	walk(forkRoot)
	return hits
}

const cur = loadRev(newRev)
const out = []
const say = s => out.push(s)

let prev = null
if (oldModulesArg) prev = {dir: oldModulesArg, manifest: null}
else if (oldRevArg && oldRevArg !== "-" && fs.existsSync(path.join(cacheDir, oldRevArg, "manifest.json"))) prev = loadRev(oldRevArg)

const hashesOf = (manifest, name) => new Set([manifest.modules[name], manifest.alternates?.[name]].filter(Boolean))

if (prev) {
	say(`### Módulos do WA Web: ${oldRevArg} -> ${newRev}\n`)
	const names = Object.keys(cur.manifest.modules)
	let changed = []
	const added = []
	const removed = []
	if (prev.manifest) {
		for (const n of names) {
			if (!(n in prev.manifest.modules)) added.push(n)
			else {
				const a = hashesOf(prev.manifest, n)
				const b = hashesOf(cur.manifest, n)
				if (![...a].some(h => b.has(h))) changed.push(n)
			}
		}
		for (const n of Object.keys(prev.manifest.modules)) if (!(n in cur.manifest.modules)) removed.push(n)
	} else {
		for (const f of fs.readdirSync(prev.dir)) {
			const n = f.replace(/\.js$/, "")
			const now = readModule(cur.dir, n)
			if (now !== null && normalize(now) !== normalize(fs.readFileSync(path.join(prev.dir, f), "utf8"))) changed.push(n)
		}
	}
	say(`Módulos: ${names.length}. Alterados: ${changed.length}, novos: ${added.length}, removidos: ${removed.length}.`)
	say(`Novos/removidos contam só com cobertura completa nas duas revisões (página + mapa de recursos + sw.js).\n`)
	say("| Grupo | Módulo | Assinatura de contrato | Classe | Evidência |")
	say("|---|---|---|---|---|")
	for (const n of changed.sort()) {
		const before = prev.manifest ? readModule(prev.dir, n) : fs.readFileSync(path.join(prev.dir, fileOf(n)), "utf8")
		const after = readModule(cur.dir, n)
		if (before === null || after === null) {
			say(`| ${groupOf(n)} | ${n} | código indisponível | revisar | - |`)
			continue
		}
		const sa = signature(before)
		const sb = signature(after)
		const plus = [...sb].filter(x => !sa.has(x))
		const minus = [...sa].filter(x => !sb.has(x))
		const g = groupOf(n)
		let klass
		let evidence
		if (plus.length === 0 && minus.length === 0) {
			klass = "sem impacto (assinatura idêntica)"
			evidence = "mesmas tags, atributos, literais e dependências; mudou só código interno"
			if (["codificação protobuf", "Signal/PQ", "handshake/noise/versão"].includes(g)) {
				klass = "revisar (núcleo do protocolo)"
				evidence += "; grupo crítico exige leitura do diff"
			}
		} else {
			klass = g === "codificação protobuf" && n.endsWith(".pb") ? "precisa acompanhar (gerável)" : "revisar / possível código manual"
			evidence = [...plus.slice(0, 12).map(x => `+${x}`), ...minus.slice(0, 12).map(x => `-${x}`)].join(" ")
		}
		say(`| ${g} | ${n} | ${plus.length}+ / ${minus.length}- | ${klass} | ${evidence.replace(/\|/g, "\\|")} |`)
	}
	if (added.length) say(`\nNovos (${added.length}): ${added.slice(0, 80).join(", ")}${added.length > 80 ? " …" : ""}`)
	if (removed.length) say(`\nRemovidos (${removed.length}): ${removed.slice(0, 80).join(", ")}${removed.length > 80 ? " …" : ""}`)
} else {
	say(`### Módulos do WA Web: ${newRev} (sem revisão anterior no cache; auditoria da revisão atual)\n`)
}

// Auditoria de IQ: xmlns que o WA Web usa nos módulos WASmax e se o whatsmeow fala o mesmo.
const smaxNames = Object.keys(cur.manifest.modules).filter(n => n.startsWith("WASmaxOut"))
const byXmlns = new Map()
for (const n of smaxNames) {
	const code = readModule(cur.dir, n)
	if (!code) continue
	for (const x of xmlnsList(code)) {
		if (!byXmlns.has(x)) byXmlns.set(x, [])
		byXmlns.get(x).push(n)
	}
}
say(`\n### IQ (WASmaxOut*): xmlns do WA Web x whatsmeow\n`)
say("| xmlns | módulos WA Web | uso no whatsmeow |")
say("|---|---|---|")
for (const [x, mods] of [...byXmlns.entries()].sort()) {
	const hits = grepFork(x)
	say(`| \`${x}\` | ${mods.length} (${mods.slice(0, 3).join(", ")}${mods.length > 3 ? "…" : ""}) | ${hits.length ? hits.slice(0, 4).join(", ") : "-"} |`)
}

// Valores padrão que o WA Web escreve no fio e o .proto do whatsmeow não declara.
const pb = fs.readFileSync(path.join(cur.dir, "pbmodules.js"), "utf8")
const defaults = [...pb.matchAll(/\.internalDefaults=\{([^}]*)\}/g)].map(m => m[1])
say(`\n### Valores padrão do WA Web (internalDefaults)\n`)
say(`O encodeProtobuf do WA Web escreve no fio o valor de internalDefaults quando o campo está vazio; o extrator (como o do upstream e o do Baileys) não gera \`[default=…]\`. ${defaults.length} mensagens declaram padrão: ${defaults.slice(0, 25).map(d => "`{" + d + "}`").join(", ")}${defaults.length > 25 ? " …" : ""}`)
say(`Classe: revisar (não gerado de propósito: declarar \`default\` muda o valor que os getters Go devolvem).`)

process.stdout.write(out.join("\n") + "\n")
