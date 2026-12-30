// Prints a trace as its changes: node itf.cjs FILE [WIDTH]
const t = JSON.parse(require('fs').readFileSync(process.argv[2], 'utf8')), width = +(process.argv[3] || 260)
const show = v => {
  if (v === null || typeof v !== 'object') return JSON.stringify(v)
  if ('#bigint' in v) return v['#bigint']
  if ('#set' in v) return 'Set(' + v['#set'].map(show).sort().join(', ') + ')'
  if ('#tup' in v) return '(' + v['#tup'].map(show).join(', ') + ')'
  if ('#map' in v) return 'Map(' + v['#map'].map(([k, x]) => show(k) + ' -> ' + show(x)).sort().join(', ') + ')'
  if (Array.isArray(v)) return '[' + v.map(show).join(', ') + ']'
  if ('tag' in v && 'value' in v && Object.keys(v).length === 2) return v.tag + '(' + show(v.value) + ')'
  return '{' + Object.keys(v).filter(k => k !== '#meta').map(k => k + ': ' + show(v[k])).join(', ') + '}'
}
const flat = (v, at, out) => {
  if (v !== null && typeof v === 'object') {
    if ('#map' in v) { if (!v['#map'].length) out[at] = 'Map()'; for (const [k, x] of v['#map']) flat(x, at + '[' + show(k) + ']', out); return out }
    if (!('#set' in v || '#tup' in v || '#bigint' in v || Array.isArray(v))) { for (const k of Object.keys(v)) if (k !== '#meta') flat(v[k], at ? at + '.' + k : k, out); return out }
  }
  out[at] = v !== null && typeof v === 'object' && '#set' in v ? v['#set'].map(show).sort() : show(v)
  return out
}
const cut = s => s.length > width ? s.slice(0, width) + ' ...' : s
let old = {}
t.states.forEach((s, i) => {
  const now = flat(s, '', {})
  console.log('--- ' + i)
  for (const k of [...new Set([...Object.keys(old), ...Object.keys(now)])]) {
    const a = old[k], b = now[k]
    if (JSON.stringify(a) === JSON.stringify(b) || k.startsWith('mbt::nondetPicks')) continue
    if (i === 0 && !/^(env\.profile|mbt::)/.test(k)) continue
    if (Array.isArray(a) && Array.isArray(b)) {
      for (const x of b.filter(x => !a.includes(x))) console.log(cut('  ' + k + ' + ' + x))
      for (const x of a.filter(x => !b.includes(x))) console.log(cut('  ' + k + ' - ' + x))
    } else console.log(cut('  ' + k + ': ' + (b === undefined ? 'gone' : Array.isArray(b) ? 'Set(' + b.join(', ') + ')' : b)))
  }
  old = now
})
