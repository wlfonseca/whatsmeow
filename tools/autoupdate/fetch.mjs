// Baixa o WhatsApp Web da revisão no ar e separa os módulos.
// Nunca executa o que baixa: só lê texto. Cobertura: todo script citado na página
// (inclusive as URLs escapadas do mapa de recursos) mais o importScripts do sw.js.
//
// Uso: node fetch.mjs <cache> [--revision-only]
// Saída (stdout): a revisão. Em <cache>/<rev>/: manifest.json (módulo -> sha256),
// pbmodules.js (só *.pb e WAProtoConst), modules/<nome>.js (todos os módulos).
import fs from "node:fs"
import path from "node:path"
import crypto from "node:crypto"

const UA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
const PAGE_HEADERS = {
	"User-Agent": UA,
	Accept: "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
	"Accept-Language": "en-US,en;q=0.5",
	"Sec-Fetch-Mode": "navigate",
	"Sec-Fetch-Dest": "document",
	"Sec-Fetch-Site": "none",
	"Upgrade-Insecure-Requests": "1",
}
const SW_HEADERS = {"User-Agent": UA, "Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "serviceworker", "Sec-Fetch-Site": "same-origin"}
const MAX_TOTAL = 300 * 1024 * 1024
const CONCURRENCY = 12

const [, , cacheDir, flag] = process.argv
if (!cacheDir) {
	console.error("uso: node fetch.mjs <cache> [--revision-only]")
	process.exit(2)
}

let total = 0
async function get(url, headers = {"User-Agent": UA}) {
	for (let attempt = 1; ; attempt++) {
		try {
			const res = await fetch(url, {headers, signal: AbortSignal.timeout(60000)})
			if (!res.ok) throw new Error(`${url} -> HTTP ${res.status}`)
			const text = await res.text()
			total += text.length
			if (total > MAX_TOTAL) throw new Error("limite de download excedido")
			return text
		} catch (err) {
			if (attempt >= 3 || String(err.message).includes("limite")) throw err
			await new Promise(r => setTimeout(r, 2000 * attempt))
		}
	}
}

const revisionOf = html => html.match(/"client_revision"\s*:\s*(\d+)/)?.[1]
const unescapeUrl = u => u.replace(/\\\//g, "/")
const scriptUrls = text => [...new Set(
	[...text.matchAll(/https:(?:\\?\/){2}static\.whatsapp\.net(?:\\?\/)rsrc\.php[^"'\s)]*?\.js/g)].map(m => unescapeUrl(m[0])),
)]

export function splitModules(bundle) {
	const starts = [...bundle.matchAll(/__d\("([^"]+)",/g)].map(m => ({name: m[1], index: m.index}))
	const out = new Map()
	starts.forEach((s, i) => {
		const end = i + 1 < starts.length ? starts[i + 1].index : bundle.length
		let body = bundle.slice(s.index, end)
		// Fecha no último `}),<n>);`: o último módulo do arquivo vem seguido de código do carregador.
		const closes = [...body.matchAll(/\}\)?,\s*(?:\d+|null)\);/g)]
		if (closes.length > 0) {
			const last = closes[closes.length - 1]
			body = body.slice(0, last.index + last[0].length)
		}
		out.set(s.name, body)
	})
	return out
}

// Mesma normalização do waweb-watch: o empacotador alterna `(function…})` e `function…}` entre variantes.
export const normalize = body => body.replace(/[\s()]+/g, "")
const transpiled = body => /asyncToGeneratorRuntime|babelHelpers\.asyncToGenerator/.test(body)
const sha = body => crypto.createHash("sha256").update(normalize(body)).digest("hex")
// Sem async transpilado primeiro; empate pelo hash.
const preferVariant = (a, b) => (transpiled(a) - transpiled(b)) || (sha(a) < sha(b) ? -1 : sha(a) > sha(b) ? 1 : 0)

const html = await get("https://web.whatsapp.com/", PAGE_HEADERS)
const revision = revisionOf(html)
if (!revision) throw new Error("client_revision não encontrado")
if (flag === "--revision-only") {
	console.log(revision)
	process.exit(0)
}

const dir = path.join(cacheDir, revision)
if (fs.existsSync(path.join(dir, "manifest.json"))) {
	console.log(revision)
	process.exit(0)
}
const tmp = `${dir}.partial`
fs.rmSync(tmp, {recursive: true, force: true})
fs.mkdirSync(path.join(tmp, "modules"), {recursive: true})

// O servidor varia o conjunto de scripts entre respostas: a união de várias leituras dá a cobertura.
const PAGE_READS = Number(process.env.WAWEB_PAGE_READS || 4)
const pages = [html]
for (let i = 1; i < PAGE_READS; i++) {
	const extra = await get("https://web.whatsapp.com/", PAGE_HEADERS)
	if (revisionOf(extra) === revision) pages.push(extra)
}
const sw = await get("https://web.whatsapp.com/sw.js", SW_HEADERS)
const urls = [...new Set([...pages.flatMap(scriptUrls), ...scriptUrls(sw)])]

const modules = new Map()
const conflicts = []
const alternates = new Map()
const addModules = text => {
	for (const [name, body] of splitModules(text)) {
		if (!modules.has(name)) modules.set(name, body)
		else if (normalize(modules.get(name)) !== normalize(body)) {
			conflicts.push(name)
			// A escolha da variante principal depende do conteúdo, não da ordem do download.
			const [primary, other] = [modules.get(name), body].sort(preferVariant)
			modules.set(name, primary)
			if (!alternates.has(name) || preferVariant(other, alternates.get(name)) < 0) alternates.set(name, other)
		}
	}
}
for (const page of pages) addModules(page)
let next = 0
const failures = []
await Promise.all(Array.from({length: CONCURRENCY}, async () => {
	while (next < urls.length) {
		const url = urls[next++]
		try {
			addModules(await get(url))
		} catch (err) {
			failures.push(`${url}: ${err.message}`)
		}
	}
}))
if (failures.length > 0) throw new Error(`falha ao baixar ${failures.length} arquivo(s):\n${failures.slice(0, 5).join("\n")}`)

const pbConflicts = [...new Set(conflicts)].filter(n => n.endsWith(".pb") || n === "WAProtoConst")
if (pbConflicts.length > 0) throw new Error(`esquema com duas variantes diferentes na mesma revisão: ${pbConflicts.join(", ")}`)
const manifest = {revision, fetchedAt: new Date().toISOString(), pageReads: pages.length, urls: urls.length, conflicts: [...new Set(conflicts)].sort(), modules: {}}
const pb = []
for (const name of [...modules.keys()].sort()) {
	const body = modules.get(name)
	manifest.modules[name] = crypto.createHash("sha256").update(normalize(body)).digest("hex").slice(0, 16)
	fs.writeFileSync(path.join(tmp, "modules", `${name.replace(/[^A-Za-z0-9_.$-]/g, "_")}.js`), body)
	if (name.endsWith(".pb") || name === "WAProtoConst") pb.push(body + "\n")
}
fs.writeFileSync(path.join(tmp, "pbmodules.js"), pb.join(""))
fs.mkdirSync(path.join(tmp, "alternates"), {recursive: true})
manifest.alternates = {}
for (const [name, body] of alternates) {
	manifest.alternates[name] = crypto.createHash("sha256").update(normalize(body)).digest("hex").slice(0, 16)
	fs.writeFileSync(path.join(tmp, "alternates", `${name.replace(/[^A-Za-z0-9_.$-]/g, "_")}.js`), body)
}
fs.writeFileSync(path.join(tmp, "manifest.json"), JSON.stringify(manifest, null, 1))
fs.rmSync(dir, {recursive: true, force: true})
fs.renameSync(tmp, dir)
console.log(revision)
