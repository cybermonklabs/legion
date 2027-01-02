const P = process.env.PKGS ?? `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const deep = `${"**".repeat(101)}a${"**".repeat(101)}\n`;
for (const [m, place] of [[`${deep}\n\`\`\`\nb`, "inside"], [`---\n${deep}`, "opening"], ["<div>\n\n```\nb", "inside"], ["```\nb", "inside"], ["x[^a\\_b]\n", "inside"], ["x[^a_b]\n", "inside"]]) {
  const [r] = text.readPieces([{ markdown: m, place, source: "stored", footnotes: ["a_b"] }]);
  console.log(JSON.stringify(m.slice(-20)), r.kind, r.refused?.kind, r.blocks.map(String).join(" ").slice(0, 80), Object.keys(r).join());
}
export {};
