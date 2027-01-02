// forms.ts <packages> <json list of texts> <src>...: what each writer makes of each text, and how it reads back
import { readFileSync } from "node:fs";
const [P, list, ...srcs] = process.argv.slice(2); const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const E: any[] = await Promise.all(srcs.map(async (s) => (await import(`${P}/proof-editor/${s}/lib-headless.ts`)).createHeadlessProof({ blockSchema, blockId: () => "b-1" })));
const shape = (n: any): string => n.type.name === "text" ? JSON.stringify(n.text) : n.type.name.replace("bullet_list", "ul").replace("ordered_list", "ol").replace("list_item", String(n.attrs.spread) === "true" ? "LI" : "li").replace("paragraph", "p").replace("blockquote", "q") + (n.childCount ? `(${Array.from({ length: n.childCount }, (_, i) => shape(n.child(i))).join(",")})` : "");
for (const t of JSON.parse(list)) { const d = E[0].parseMarkdown(t); console.log(JSON.stringify(t), shape(d)); E.forEach((e, i) => { const w = e.serializeMarkdown(d); let r = "REFUSED"; try { r = shape(e.parseMarkdown(w)); } catch {} console.log("   ", srcs[i].padEnd(10), JSON.stringify(w), r === shape(d) ? "same" : r); }); }
process.exit(0);
