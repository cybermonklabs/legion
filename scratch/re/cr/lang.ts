export {};
const P = `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const { schema } = text.editor;
const typed = ':::callout{#c1 kind="note" title="T"}\n';
for (const markdown of ["```\nx\n```\n", "- ```\n  x\n  ```\n", "- a\n\n  ```\n  x\n  ```\n", "- a\n- [ ] b\n\n  ```\n  x\n  ```\n", "> ```\n> x\n> ```\n", `1. x\n   ${typed}   \`\`\`\n   \n   \`\`\`\n   :::\n`, `${typed}\`\`\`\nx\n\`\`\`\n:::\n`]) {
  const [r] = text.readPieces([{ markdown, place: "whole", source: "stored" }]);
  const langs = (v: any): any[] => [...(v.type === "code_block" ? [JSON.stringify(v.attrs)] : []), ...(v.content ?? []).flatMap(langs)];
  const json = r.blocks[0].toJSON();
  for (const how of ["as read", "absent", "empty"]) {
    const change = (v: any): any => { const attrs = Object.fromEntries(Object.entries(v.attrs ?? {}).filter(([k, x]) => how === "as read" || x !== null || (how === "empty" && k === "language")).map(([k, x]) => [k, how === "empty" && k === "language" ? "" : x])); return { ...v, attrs, ...(v.content && { content: v.content.map(change) }) }; };
    const [w] = text.writeRuns([{ blocks: [schema.nodeFromJSON(change(json))], place: "inside" }]);
    console.log(JSON.stringify(markdown).slice(0, 50), how, langs(json).join(), w.same, (w as any).misread ?? "");
  }
}
