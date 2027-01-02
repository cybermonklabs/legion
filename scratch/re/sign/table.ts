export {};
const P = `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const table = (rows: number) => `| a | b | c |\n| - | - | - |\n${"| one two | three four | `five` |\n".repeat(rows)}`;
text.readPieces([{ markdown: table(50), place: "whole", source: "stored" }]);
for (const rows of [200, 400, 800]) {
  const markdown = table(rows);
  const t0 = performance.now(); text.editor.parseMarkdown(markdown); const t1 = performance.now();
  text.readPieces([{ markdown, place: "whole", source: "stored" }]); const t2 = performance.now();
  console.log(rows, markdown.length, "parse", Math.round(t1 - t0), "read", Math.round(t2 - t1));
}
