// Aproxima o .proto recém-extraído do que já está no repositório, sem mudar o esquema:
// quando o campo (mesma mensagem, mesmo número, mesmo tipo e label) ou o valor de enum
// (mesmo enum, mesmo número) já existe, fica o nome/linha antiga. Isso preserva os
// ajustes manuais do upstream (ex.: UNKNOWN_POLL_CONTENT_TYPE, aIRichResponseContentItem)
// e evita trocar identificadores Go à toa. Mudança real (tipo, label, número) passa.
"use strict"

const SCOPE = /^\s*(message|enum|oneof) (\w+) \{$/
const FIELD = /^(\s*)((?:optional |required |repeated )?)(map<[^>]+>|[\w.]+) (\w+) = (-?\d+)((?: \[[^\]]*\])?);$/
const ENUM_VALUE = /^(\s*)(\w+) = (-?\d+);$/

function walk(text, visit) {
	const stack = []
	let inComment = false
	const lines = text.split("\n")
	lines.forEach((line, i) => {
		if (inComment) {
			if (line.trim() === "*/") inComment = false
			return
		}
		if (line.trim() === "/*") {
			inComment = true
			return
		}
		const scope = line.match(SCOPE)
		if (scope) {
			visit({kind: "scope", line, i, stack: stack.slice(), scopeKind: scope[1], name: scope[2]})
			stack.push({kind: scope[1], name: scope[2]})
			return
		}
		if (line.trim() === "}") {
			stack.pop()
			return
		}
		visit({kind: "line", line, i, stack: stack.slice()})
	})
	return lines
}

// Caminho da mensagem/enum dono do item (oneof não conta: o campo pertence à mensagem).
const ownerPath = stack => stack.filter(s => s.kind !== "oneof").map(s => s.name).join(".")
const ownerKind = stack => [...stack].reverse().find(s => s.kind !== "oneof")?.kind

function index(text) {
	const fields = new Map()
	const values = new Map()
	const oneofs = new Map()
	const commentedMaps = new Map()
	walk(text, ({kind, line, stack, scopeKind, name}) => {
		if (kind === "scope") {
			if (scopeKind === "oneof") oneofs.set(`${ownerPath(stack)}#${name.toLowerCase()}`, name)
			return
		}
		const commented = line.match(/^(\s*)\/\/((?:optional |repeated )?map<[^>]+> \w+ = (\d+);)$/)
		if (commented) {
			commentedMaps.set(`${ownerPath(stack)}#${commented[3]}`, line)
			return
		}
		if (ownerKind(stack) === "enum") {
			const m = line.match(ENUM_VALUE)
			if (m) values.set(`${ownerPath(stack)}#${m[3]}`, m[2])
			return
		}
		const f = line.match(FIELD)
		if (f) fields.set(`${ownerPath(stack)}#${f[5]}`, {line, label: f[2], type: f[3], name: f[4]})
	})
	return {fields, values, oneofs, commentedMaps}
}

function reconcile(newText, oldText) {
	const old = index(oldText)
	const out = walk(newText, () => {})
	walk(newText, ({kind, line, i, stack, scopeKind, name}) => {
		if (kind === "scope") {
			if (scopeKind === "oneof") {
				const prev = old.oneofs.get(`${ownerPath(stack)}#${name.toLowerCase()}`)
				if (prev && prev !== name) out[i] = line.replace(`oneof ${name} {`, `oneof ${prev} {`)
			}
			return
		}
		const key = n => `${ownerPath(stack)}#${n}`
		const commented = line.match(/^(\s*)\/\/((?:optional |repeated )?map<[^>]+> \w+ = (\d+);)$/)
		if (commented) {
			const prev = old.commentedMaps.get(key(commented[3]))
			if (prev) out[i] = prev
			return
		}
		if (ownerKind(stack) === "enum") {
			const m = line.match(ENUM_VALUE)
			if (m) {
				const prev = old.values.get(key(m[3]))
				if (prev && prev !== m[2] && prev.toLowerCase().includes(m[2].toLowerCase())) {
					out[i] = `${m[1]}${prev} = ${m[3]};`
				}
			}
			return
		}
		const f = line.match(FIELD)
		if (!f) return
		const prev = old.fields.get(key(f[5]))
		if (prev && prev.label === f[2] && prev.type.toLowerCase() === f[3].toLowerCase() && prev.name.toLowerCase() === f[4].toLowerCase()) {
			out[i] = prev.line
		}
	})
	return out.join("\n")
}

module.exports = {reconcile}
