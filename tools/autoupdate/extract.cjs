// Extrai os esquemas protobuf dos módulos `*.pb` do WhatsApp Web e escreve
// os .proto no layout do whatsmeow (proto/<pacote>/<Modulo>.proto).
//
// Base: proto/parse-proto.js do whatsmeow (Tulir Asokan, MPL-2.0), removido do
// upstream em 3d63c6fc (2024-08-21). Diferença principal: o código baixado roda
// dentro de um contexto `vm` sem require/process/rede, com tempo limite, e só
// os corpos dos módulos `*.pb` e `WAProtoConst` entram nele.
//
// Uso: node extract.cjs <pbmodules.js> <saida> [--old=<proto atual>]
"use strict"

const fs = require("fs")
const path = require("path")
const vm = require("vm")

const [, , input, outDir, ...rest] = process.argv
if (!input || !outDir) {
	console.error("uso: node extract.cjs <pbmodules.js> <saida>")
	process.exit(2)
}
const source = fs.readFileSync(input, "utf8")

// Nome do módulo no WA Web -> nome do .proto no whatsmeow.
const RENAMES = {
	"WAWebProtobufsAdv.pb": "WAAdv.pb",
	"WAWebProtobufsMmsRetry.pb": "WAMmsRetry.pb",
	"WAWebProtobufsFingerprintV3.pb": "WAFingerprint.pb",
	"WAWebProtobufsCompanionReg.pb": "WACompanionReg.pb",
	"WAWebProtobufsAICommonDeprecated.pb": "WAAICommonDeprecated.pb",
	"WAWebProtobufsStatusAttributions.pb": "WAStatusAttributions.pb",
	"WAWebProtobufsProtocol.pb": "WACommon.pb",
	"WAProtocol.pb": "WACommon.pb",
}

// Roda no contexto isolado. Recebe o texto dos módulos e devolve {arquivo: conteúdo}.
const SANDBOX_PROGRAM = String.raw`
(function () {
const RENAMES = __renames
const modules = {
	"$InternalEnum": {exports: {exports: function (data) { data.__enum__ = true; return data }}},
}
const lazyModules = {}
const warnings = []
const ignored = []

function requireModule(name) {
	name = RENAMES[name] ?? name
	if (!modules[name]) {
		throw new Error("dependência desconhecida " + name)
	}
	return modules[name].exports
}
function requireDefault(name) {
	return requireModule(name).exports
}
function ignoreModule(name) {
	if (name === "WAProtoConst") return false
	if (!name.endsWith(".pb")) return true
	if (name.startsWith("WAWebProtobufsMdStorage")) return true
	if (name.startsWith("MAWArmadillo") && /Tables?Schema\.pb$/.test(name)) return true
	if (name === "WASignalLocalStorageProtocol.pb" || name === "WASignalWhisperTextProtocol.pb") return true
	return false
}
function defineModule(name, dependencies, callback) {
	if (ignoreModule(name)) { ignored.push(name); return }
	const target = RENAMES[name] ?? name
	if (lazyModules[target]) {
		// Nome antigo e nome WAWebProtobufs* para o mesmo .proto: fica o que tem mais campos.
		if (callback.toString().length <= lazyModules[target].size) return
	}
	dependencies = dependencies.map(dep => RENAMES[dep] ?? dep)
	lazyModules[target] = {
		dependencies,
		size: callback.toString().length,
		load: () => {
			const exports = {}
			if (dependencies.length > 0) {
				callback(null, requireDefault, null, requireModule, null, null, exports)
			} else {
				callback(null, requireDefault, null, requireModule, exports, exports)
			}
			modules[target] = {exports, dependencies}
		},
	}
}
function loadLazyModule(name) {
	if (modules[name]) return
	const mod = lazyModules[name]
	if (!mod) throw new Error("módulo ausente " + name)
	for (const dep of mod.dependencies) loadLazyModule(dep)
	mod.load()
}

__define = defineModule
__run()
for (const name of Object.keys(lazyModules)) loadLazyModule(name)

function dereference(obj, module, currentPath, next, ...remainder) {
	if (!next) return obj
	if (!obj.messages[next]) {
		obj.messages[next] = {messages: {}, enums: {}, __module__: module, __path__: currentPath, __name__: next}
	}
	return dereference(obj.messages[next], module, currentPath.concat([next]), ...remainder)
}
function dereferenceSnake(obj, currentPath, path) {
	let next = path[0]
	path = path.slice(1)
	while (!obj.messages[next]) {
		if (path.length === 0) return [obj, currentPath, next]
		next += path[0]
		path = path.slice(1)
	}
	return dereferenceSnake(obj.messages[next], currentPath.concat([next]), path)
}
const renameModule = name => name.replace(".pb", "")
const renameDependencies = deps => deps.filter(n => n.endsWith(".pb")).map(renameModule)
function renameType(protoName, fieldName) {
	fieldName = fieldName.replace(/Spec$/, "")
	if (protoName === "WAWebProtobufsE2E" && fieldName.startsWith("Message$")) {
		fieldName = fieldName.replace(/^Message\$/, "")
	} else if ((protoName === "WASyncAction" || protoName === "WAWebProtobufSyncAction") && fieldName.startsWith("SyncActionValue$")) {
		fieldName = fieldName.replace(/^SyncActionValue\$/, "")
	}
	return fieldName
}

const protos = []
for (const [name, module] of Object.entries(modules)) {
	if (!name.endsWith(".pb")) continue
	const proto = {
		messages: {}, enums: {},
		__name__: renameModule(name),
		dependencies: renameDependencies(module.dependencies),
	}
	const upperSnakeEnums = []
	for (const [exportName, field] of Object.entries(module.exports)) {
		const namePath = renameType(proto.__name__, exportName).split("$")
		field.__name__ = namePath[namePath.length - 1]
		field.__path__ = namePath.slice(0, -1)
		field.__module__ = proto.__name__
		if (field.internalSpec) {
			dereference(proto, proto.__name__, [], ...namePath).message = field.internalSpec
		} else if (namePath.length === 1 && exportName.toUpperCase() === exportName) {
			upperSnakeEnums.push(field)
		} else {
			dereference(proto, proto.__name__, [], ...namePath.slice(0, -1)).enums[field.__name__] = field
		}
	}
	for (const field of upperSnakeEnums) {
		field.__enum__ = true
		const [obj, p, n] = dereferenceSnake(proto, [], field.__name__.split("_").map(part => part[0] + part.slice(1).toLowerCase()))
		field.__path__ = p
		field.__name__ = n
		field.__module__ = proto.__name__
		obj.enums[n] = field
	}
	protos.push(proto)
}

function indent(lines, ind = "\t") { return lines.map(line => line ? ind + line : "") }
function flattenWithBlankLines(...items) {
	return items.flatMap(item => item.length > 0 ? [item, [""]] : []).slice(0, -1).flatMap(item => item)
}
// Enum com valor string (ex.: MutationName) não existe no fio: vai comentado, como no upstream.
function isNonWireEnum(enumDef) {
	const values = Object.entries(enumDef).filter(([n]) => !(n.startsWith("__") && n.endsWith("__"))).map(([, v]) => v)
	return values.length === 0 || values.some(v => typeof v !== "number")
}
function protoifyEnumOrComment(enumDef) {
	const lines = protoifyEnum(enumDef)
	return isNonWireEnum(enumDef) ? ["/*", ...lines, "*/"] : lines
}
function isEnumNamespaceOnly(msg) {
	const enums = Object.values(msg.enums)
	return !msg.message && Object.keys(msg.messages).length === 0 && enums.length > 0 && enums.every(isNonWireEnum)
}
function protoifyChildren(container, proto3) {
	return flattenWithBlankLines(
		...Object.values(container.enums).map(protoifyEnumOrComment),
		...Object.values(container.messages).flatMap(msg => isEnumNamespaceOnly(msg)
			? Object.values(msg.enums).map(protoifyEnumOrComment)
			: [protoifyMessage(msg, proto3)]),
	)
}
function protoifyEnum(enumDef) {
	const values = []
	const names = Object.fromEntries(Object.entries(enumDef).map(([n, v]) => [v, n]))
	if (!names["0"] && names["-1"]) enumDef[names["-1"]] = 0
	for (const [n, v] of Object.entries(enumDef)) {
		if (n.startsWith("__") && n.endsWith("__")) continue
		values.push(n + " = " + v + ";")
	}
	return ["enum " + enumDef.__name__ + " {", ...indent(values), "}"]
}
const {TYPES, TYPE_MASK, FLAGS} = requireModule("WAProtoConst")
function mapFieldTypeName(ref, parentModule, parentPath) {
	if (typeof ref === "object") return fieldTypeName(TYPES.MESSAGE, ref, parentModule, parentPath)
	return fieldTypeName(ref, undefined, parentModule, parentPath)
}
function fieldTypeName(typeID, typeRef, parentModule, parentPath) {
	switch (typeID) {
	case TYPES.INT32: return "int32"
	case TYPES.INT64: return "int64"
	case TYPES.UINT32: return "uint32"
	case TYPES.UINT64: return "uint64"
	case TYPES.SINT32: return "sint32"
	case TYPES.SINT64: return "sint64"
	case TYPES.BOOL: return "bool"
	case TYPES.ENUM:
	case TYPES.MESSAGE: {
		let start = 0
		for (let i = 0; i < parentPath.length && i < typeRef.__path__.length; i++) {
			if (typeRef.__path__[i] === parentPath[i]) start++
			else break
		}
		const namePath = []
		if (typeRef.__module__ !== parentModule) {
			namePath.push(typeRef.__module__)
			start = 0
		}
		namePath.push(...typeRef.__path__.slice(start))
		namePath.push(typeRef.__name__)
		return namePath.join(".")
	}
	case TYPES.MAP:
		return "map<" + mapFieldTypeName(typeRef[0], parentModule, parentPath) + ", " + mapFieldTypeName(typeRef[1], parentModule, parentPath) + ">"
	case TYPES.FIXED64: return "fixed64"
	case TYPES.SFIXED64: return "sfixed64"
	case TYPES.DOUBLE: return "double"
	case TYPES.STRING: return "string"
	case TYPES.BYTES: return "bytes"
	case TYPES.FIXED32: return "fixed32"
	case TYPES.SFIXED32: return "sfixed32"
	case TYPES.FLOAT: return "float"
	}
	throw new Error("tipo desconhecido " + typeID)
}
const staticRenames = {
	id: "ID", jid: "JID", encIv: "encIV", iv: "IV", ptt: "PTT", hmac: "HMAC",
	url: "URL", fbid: "FBID", jpegThumbnail: "JPEGThumbnail", dsm: "DSM",
}
function fixFieldName(name) {
	return staticRenames[name] ?? name
		.replace(/Id([A-Zs]|$)/, "ID$1")
		.replace("Jid", "JID")
		.replace(/Ms([A-Z]|$)/, "MS$1")
		.replace(/Ts([A-Z]|$)/, "TS$1")
		.replace(/Mac([A-Z]|$)/, "MAC$1")
		.replace("Url", "URL")
		.replace("Cdn", "CDN")
		.replace("Json", "JSON")
		.replace("Jpeg", "JPEG")
		.replace("Sha256", "SHA256")
}
function protoifyField(name, [index, flags, typeRef], parentModule, parentPath, isOneOf, proto3) {
	const pre = []
	const post = [""]
	if (!isOneOf) {
		if ((flags & FLAGS.REPEATED) !== 0) pre.push("repeated")
		else if (!proto3) pre.push((flags & FLAGS.REQUIRED) === 0 ? "optional" : "required")
	}
	pre.push(fieldTypeName(flags & TYPE_MASK, typeRef, parentModule, parentPath))
	if ((flags & FLAGS.PACKED) !== 0) post.push("[packed=true]")
	if (!proto3 && (flags & TYPE_MASK) === TYPES.MAP) {
		// map não é aceito com label em proto2; o upstream deixa comentado.
		const snake = name.replace(/([A-Z])/g, "_$1").toLowerCase()
		return ["// TODO switch to proto3 and enable this", "//" + pre.join(" ") + " " + snake + " = " + index + post.join(" ") + ";"]
	}
	return pre.join(" ") + " " + fixFieldName(name) + " = " + index + post.join(" ") + ";"
}
function protoifyFields(fields, parentModule, parentPath, isOneOf, proto3) {
	return Object.entries(fields).flatMap(([n, d]) => protoifyField(n, d, parentModule, parentPath, isOneOf, proto3))
}
function protoifyMessage(message, proto3) {
	const sections = [protoifyChildren(message, proto3)]
	const spec = Object.assign({}, message.message)
	const fullPath = message.__path__.concat([message.__name__])
	for (const [name, fieldNames] of Object.entries(spec.__oneofs__ ?? {})) {
		const fields = Object.fromEntries(fieldNames.map(f => { const d = spec[f]; delete spec[f]; return [f, d] }))
		sections.push(["oneof " + name + " {", ...indent(protoifyFields(fields, message.__module__, fullPath, true, proto3)), "}"])
	}
	if (spec.__reserved__) warnings.push("reserved em " + message.__name__ + ": " + JSON.stringify(spec.__reserved__))
	delete spec.__oneofs__
	delete spec.__reserved__
	sections.push(protoifyFields(spec, message.__module__, fullPath, false, proto3))
	return ["message " + message.__name__ + " {", ...indent(flattenWithBlankLines(...sections)), "}"]
}
const goPackageName = name => name.replace(/^WA/, "wa").replace("WebProtobufs", "").replace("WebProtobuf", "").replace("Protobufs", "")
const needsProto3 = {WAWebProtobufsReporting: true}
function protoifyModule(module) {
	const proto3 = needsProto3[module.__name__]
	const out = [proto3 ? 'syntax = "proto3";' : 'syntax = "proto2";']
	out.push("package " + module.__name__ + ";")
	out.push('option go_package = "go.mau.fi/whatsmeow/proto/' + goPackageName(module.__name__) + '";')
	out.push("")
	if (module.dependencies.length > 0) {
		for (const dep of module.dependencies) out.push('import "' + goPackageName(dep) + "/" + dep + '.proto";')
		out.push("")
	}
	const children = protoifyChildren(module, proto3)
	children.push("")
	return out.concat(children)
}
const files = {}
for (const proto of protos) {
	files[goPackageName(proto.__name__) + "/" + proto.__name__ + ".proto"] = protoifyModule(proto).join("\n")
}
__result = JSON.stringify({files, warnings, ignored})
})()
`

const context = vm.createContext({__renames: RENAMES, __result: null, __define: null})
vm.runInContext(
	`var __d = function () { return __define.apply(null, arguments) }; var self = this; var window = {};` +
	`function __run() {\n${source}\n}`,
	context,
	{timeout: 30000, filename: "pbmodules.js"},
)
vm.runInContext(SANDBOX_PROGRAM, context, {timeout: 60000, filename: "extract-sandbox.js"})
const {files, warnings, ignored} = JSON.parse(context.__result)
const oldDir = rest.find(a => a.startsWith("--old="))?.slice("--old=".length)
const {reconcile} = require("./reconcile.cjs")
for (let [rel, text] of Object.entries(files)) {
	const dest = path.join(outDir, rel)
	const previous = oldDir && path.join(oldDir, rel)
	if (previous && fs.existsSync(previous)) text = reconcile(text, fs.readFileSync(previous, "utf8"))
	fs.mkdirSync(path.dirname(dest), {recursive: true})
	fs.writeFileSync(dest, text)
}
fs.writeFileSync(path.join(outDir, "extract-summary.json"), JSON.stringify({
	files: Object.keys(files).sort(), warnings, ignored: [...new Set(ignored)].sort(),
}, null, 2))
console.log(`extraídos ${Object.keys(files).length} .proto; avisos: ${warnings.length}`)
