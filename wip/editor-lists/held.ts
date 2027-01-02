import { readFileSync } from "node:fs";
const P = process.argv[2];
const { createHeadlessProof } = await import(`${P}/proof-editor/src/lib-headless.ts`);
const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const engine = await createHeadlessProof({ blockSchema, blockId: () => "b-1" });
const show = (n: any): string => n.type === "text" ? JSON.stringify(n.text) : `${n.type.replace("bullet_list", "ul").replace("ordered_list", "ol").replace("list_item", "li").replace("paragraph", "p").replace("blockquote", "q")}${n.attrs?.spread ? "+" : ""}(${(n.content ?? []).map(show).join(" ")})`;
for (const t of process.argv.slice(3).map((a) => JSON.parse(a))) {
  const d = engine.parseMarkdown(t); const w = engine.serializeMarkdown(d); const b = engine.parseMarkdown(w);
  console.log(JSON.stringify(t), "->", JSON.stringify(w), `\n   held ${show(d.toJSON())}\n   read ${show(b.toJSON())}`);
}
process.exit(0);
