const P = process.env.PKGS ?? `${process.env.TMPDIR}/re/pe/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
import { readFileSync } from "node:fs";
const schema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const oracle = JSON.parse(readFileSync(Bun.argv[2] ?? `${P}/envoy/internal/dispatch/doctext/testdata/server-text.json`, "utf8"));
const text = await createServerText(schema);
const show = Number(process.env.SHOW ?? 3); const only = process.env.ONLY;
const found = new Map<string, { n: number; eg: [number, string][] }>();
const note = (k: string, markdown: string, ...rest: unknown[]) => { const f = found.get(k) ?? { n: 0, eg: [] }; f.n++; f.eg.push([markdown.length, `${JSON.stringify(markdown).slice(0, 400)}${rest.map((r) => `\n        ${(typeof r === "string" ? r : JSON.stringify(r))?.slice(0, 420)}`).join("")}`]); found.set(k, f); };
const canon = (v: any): any => v && v.attrs ? canon0({ ...v, attrs: (() => { const { blockId, ...a } = v.attrs; const b = Object.fromEntries(Object.entries({ ...a, ...(blockId ? { blockId } : {}) }).filter(([k, x]) => x !== null && !(k === 'spread' && x === false))); return Object.keys(b).length ? b : undefined; })() }) : canon0(v);
const canon0 = (v: any): any => Array.isArray(v) ? v.map(canon) : v && typeof v === "object" ? Object.fromEntries(Object.entries(v).sort(([a], [b]) => (a < b ? -1 : 1)).map(([k, x]) => [k, canon(x)])) : v;
const same = (a: unknown, b: unknown) => JSON.stringify(canon(a)) === JSON.stringify(canon(b));
const words = (r: string) => r.replace(/^outside Proof schema: /, "").replace(/^document too large to store: /, "");
const kindOf = (r: string) => words(r).replace(/line \d+/g, "line N").replace(/"(?:[^"\\]|\\.)*"/g, '"…"').slice(0, 90);
let total = 0, refusedBoth = 0;
const one = (name: string, piece: any, want: any) => {
  total++;
  let got: any; const k = piece.source;
  try { [got] = text.readPieces([piece]); } catch (e) { note(`THROW ${k}`, piece.markdown, name, String((e as Error).stack).slice(0, 400)); return; }
  const mine = got.refused?.reason;
  if (!!mine !== !!want.refused) { note(`${k} ${want.refused ? "GO REFUSES: " + kindOf(want.refused) : "ONLY WE REFUSE: " + kindOf(mine)}`, piece.markdown, name); return; }
  if ((got.kind === "open") !== !!want.open) note(`${k} open`, piece.markdown, name, !!want.open, got.kind);
  if (want.refused) {
    refusedBoth++;
    if (kindOf(mine) !== kindOf(want.refused)) note(`${k} OTHER REASON: ${kindOf(mine)} <> ${kindOf(want.refused)}`, piece.markdown, name);
    else if (mine !== words(want.refused)) note(`${k} other words: ${kindOf(mine)}`, piece.markdown, name, mine, words(want.refused));
  }
  const blocks = got.blocks.map((b: any) => b.toJSON());
  const r = want.refused ? " of refused" : "";
  if ((want.blocks || want.refused) && !same(blocks, want.blocks ?? [])) { const i = blocks.findIndex((b: any, j: number) => !same(b, want.blocks?.[j])); note(`${k} blocks${r}`, piece.markdown, name, i, blocks.slice(i < 0 ? -1 : i, (i < 0 ? blocks.length : i + 1)), want.blocks?.slice(i < 0 ? blocks.length : i, (i < 0 ? blocks.length : i) + 1)); }
  if (want.starts !== undefined && want.starts !== null || want.refused) if (!same(got.starts, want.starts ?? [])) note(`${k} starts${r}`, piece.markdown, name, got.starts, want.starts);
  if (want.refused) return;
  if (got.links !== !!want.links) note(`${k} links`, piece.markdown, name, !!want.links, got.links);
  if (got.counts.cells !== (want.cells ?? 0)) note(`${k} cells`, piece.markdown, name, got.counts.cells, want.cells);
  const gs = got.source.map((s: any) => [s.path, s.type, s.id]);
  const ws = (want.source ?? []).map((s: any) => [s[0], s[1], s[2] || null]);
  if (want.source && !same(gs, ws)) { const i = gs.findIndex((g: any, j: number) => !same(g, ws[j])); note(`${k} source`, piece.markdown, name, i, gs.slice(Math.max(0, i - 1), i + 3), ws.slice(Math.max(0, i - 1), i + 3)); }
};
const [part, parts] = (process.env.SLICE ?? "0/1").split("/").map(Number);
for (const t of oracle.texts.filter((_: unknown, i: number) => i % parts === part)) {
  one(t.name, { markdown: t.markdown, place: "whole", source: "stored" }, t.stored);
  one(t.name, { markdown: t.markdown, place: "whole", source: "sent" }, t.sent ?? t.stored);
}
for (const p of oracle.pieces ?? []) one(p.name, { markdown: p.markdown, place: p.place, source: p.source, footnotes: p.footnotes ?? [] }, p.reading);
for (const [k, { n, eg }] of [...found].sort((a, b) => b[1].n - a[1].n)) {
  if (only && !k.includes(only)) { console.log(n, k); continue; }
  console.log(`\n${n}  ${k}`);
  for (const [, e] of eg.sort((a, b) => a[0] - b[0]).slice(0, show)) console.log("    ", e);
}
console.log({ total, refusedBoth });
