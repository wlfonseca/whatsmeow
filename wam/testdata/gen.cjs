// Gera golden.json rodando os módulos reais do WhatsApp Web (WABinary, WAWebWamLibProtocol, WAWebWamLibContext).
// Uso: node gen.cjs <dir dos módulos de uma revisão> > golden.json
// Só lê texto; os módulos rodam num sandbox sem rede.
const fs = require("fs"), path = require("path"), vm = require("vm")
const dir = process.argv[2]
if (!dir) { console.error("uso: node gen.cjs <dir modules>"); process.exit(2) }
const defs = {}, cache = {}
global.__d = (name, deps, fn) => { defs[name] = fn }
const babelHelpers = { taggedTemplateLiteralLoose: () => [], extends: Object.assign, inheritsLoose(a, b) { a.prototype = Object.create(b.prototype); a.prototype.constructor = a; a.__proto__ = b }, assertThisInitialized: (x) => x }
function load(name) {
  if (cache[name]) return cache[name].exports
  if (!defs[name]) {
    const f = path.join(dir, name + ".js")
    vm.runInThisContext(fs.readFileSync(f, "utf8"), { filename: f })
  }
  const mod = { exports: {} }; cache[name] = mod
  const req = (n) => load(n)
  defs[name].call(global, global, req, (n) => { const m = load(n); return m.default !== undefined ? m.default : m }, (n) => load(n), mod, mod.exports, mod.exports)
  return mod.exports
}
global.babelHelpers = babelHelpers
// WAHex e err: dependências de WABinary; só o necessário.
defs["err"] = function (t, n, r, o, a, i, l) { l.exports = undefined; a.exports = (m) => new Error(m) }
const Binary = load("WABinary").Binary
const Proto = load("WAWebWamLibProtocol")
function bytes(b) { return Buffer.from(b.peek((x) => x.readByteArrayView())).toString("hex") }
function header(channel, seq) {
  const b = new Binary(undefined, true)
  b.writeString("WAM"); b.writeUint8(5); b.writeUint8(1); b.writeUint16(seq)
  b.writeUint8({ regular: 0, realtime: 1 }[channel] ?? 2)
  return b
}
const cases = []
function run(name, channel, seq, steps) {
  const b = header(channel, seq)
  for (const s of steps) {
    if (s.g) Proto.writeGlobalAttribute(b, s.g[0], typeof s.g[1] === "boolean" ? (s.g[1] ? 1 : 0) : s.g[1])
    if (s.e) {
      const [id, weight, fields] = [s.e.id, s.e.weight, s.e.fields]
      let last = -1
      fields.forEach((f, i) => { if (f[1] != null) last = i })
      Proto.writeEvent({ buffer: b, hasFieldsToWrite: last >= 0, id, value: -weight })
      for (let i = 0; i <= last; i++) {
        let v = fields[i][1]; if (v == null) continue
        if (typeof v === "boolean") v = v ? 1 : 0
        Proto.writeField(b, fields[i][0], v, i < last)
      }
    }
  }
  cases.push({ name, channel, seq, steps, hex: bytes(b) })
}
run("vazio", "regular", 1, [])
run("globais", "regular", 7, [{ g: [11, 8] }, { g: [17, "2.3000.1059754376"] }, { g: [21, false] }, { g: [10317, 4] }, { g: [18491, 1059754376] }, { g: [13, null] }, { g: [47, 1797567598] }])
run("inteiros", "regular", 65535, [
  { g: [1, 0] }, { g: [2, 1] }, { g: [3, 127] }, { g: [4, -128] }, { g: [5, 128] }, { g: [6, -129] }, { g: [7, 32767] }, { g: [8, 32768] }, { g: [9, -32768] },
  { g: [10, 2147483647] }, { g: [11, -2147483648] }, { g: [12, 2147483648] }, { g: [300, 1.5] }, { g: [400, "é"] }, { g: [500, "x".repeat(300)] }])
run("eventos", "regular", 3, [
  { g: [47, 1797567598] },
  { e: { id: 476, weight: 20, fields: [[1, true], [4, 0], [5, 1], [6, 2], [3, 0], [9, null], [12, true]] } },
  { g: [47, 1797567600] },
  { e: { id: 478, weight: 20, fields: [[1, true], [3, 0]] } },
  { e: { id: 478, weight: 1, fields: [] } },
  { e: { id: 476, weight: 20, fields: [[1, false], [2, 5], [3, null]] } }])
run("id-grande", "regular", 9, [{ g: [6833, "BR"] }, { e: { id: 3433, weight: 1, fields: [[300, 4], [70000 % 65536, 2]] } }])
run("realtime", "realtime", 2, [{ e: { id: 100, weight: 1, fields: [[1, 1]] } }])
process.stdout.write(JSON.stringify({ revision: process.argv[3] || "", cases }, null, 1) + "\n")
