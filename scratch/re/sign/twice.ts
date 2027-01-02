export {};
const P = `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
for (const markdown of ["1. >     code\n\n    code\n", "- :::callout{#a kind=\"note\" title=\"t\"}\n  b\n  :::\n", "- > x\n\n  y\n", "- ```\n  c\n  ```\n\n  y\n", "- | a |\n  | - |\n\n  y\n"]) {
  const [r] = text.readPieces([{ markdown, place: "whole", source: "stored", writeBack: true }]);
  console.log(JSON.stringify(markdown), "->", JSON.stringify(r.written?.markdown), r.written?.same, r.written?.misread ?? "");
}
