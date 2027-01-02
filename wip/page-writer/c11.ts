import { readFileSync } from "node:fs";
const P = process.argv[2];
const { createHeadlessProof } = await import(`${P}/proof-editor/src/lib-headless.ts`);
const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const engine = await createHeadlessProof({ blockSchema, blockId: () => "b-1" });
const show = (n: any): string => n.type === "text" ? JSON.stringify(n.text) : `${n.type}${n.attrs?.spread ? "+spread" : ""}${n.attrs?.order > 1 ? `@${n.attrs.order}` : ""}(${(n.content ?? []).map(show).join(" ")})`;
for (const t of [">-\n>+", ">-\n>> ", ">:::callout{}\n>*\n>~~", "> ---\n> 3) a\n> - b", "- a\n- b\n\n\n> q", "> - a\n>\n> - b\n>\n> c"]) {
  const d = engine.parseMarkdown(t); const w = engine.serializeMarkdown(d); const b = engine.parseMarkdown(w);
  console.log(JSON.stringify(t), "->", JSON.stringify(w), JSON.stringify(d.toJSON()) === JSON.stringify(b.toJSON()) ? "same" : `\n   held ${show(d.toJSON())}\n   read ${show(b.toJSON())}`);
}
process.exit(0);
