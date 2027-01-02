import { readFileSync } from "node:fs";
const [P, ...srcs] = process.argv.slice(2); const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const p = (...c: any[]) => ({ type: "paragraph", attrs: { blockId: "b" }, content: c }); const t = (text: string) => ({ type: "text", text });
for (const s of srcs) {
  const m = await import(`${P}/proof-editor/${s}/lib-headless.ts`); const { documentFromJSON } = await import(`${P}/proof-editor/${s}/document-json.ts`);
  const e = await m.createHeadlessProof({ blockSchema, blockId: () => "b" });
  const html = e.parseMarkdown("<!-- c -->").toJSON().content[0].content[0];
  for (const checked of [null, true]) {
    const d = { type: "doc", content: [{ type: "bullet_list", attrs: { spread: false, blockId: "b" }, content: [{ type: "list_item", attrs: { label: "•", listType: "bullet", spread: false, checked, blockId: "b" }, content: [p(html), p(t("words"))] }] }] };
    const w = e.serializeMarkdown(documentFromJSON(e.schema, d)); console.log(s, checked, JSON.stringify(w), JSON.stringify(e.parseMarkdown(w).toJSON().content[0].content[0].content.map((b: any) => b.content.map((x: any) => x.text ?? x.attrs?.value))));
  }
}
process.exit(0);
