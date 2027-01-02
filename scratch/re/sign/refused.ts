const P = `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
for (const m of ["> > a\n> >\n> > <div>\n\n> <p>\n\n:::callout\nin\n:::\n\n[^a\\_b]: c\n\n    <i>\n\n    d\n\nx[^a_b]\n", "[^a\\_b] x[^c]\n"]) {
  const [r] = text.readPieces([{ markdown: m, place: "inside", source: "stored", footnotes: ["a_b"] }]);
  console.log(r.kind, JSON.stringify(r.refused), r.blocks.map(String), r.source?.map((s: any) => `${s.path} ${s.type} ${s.from}-${s.to}`).join(" | "));
  console.log(JSON.stringify(r.blocks.map((b: any) => b.toJSON())));
}
export {};
