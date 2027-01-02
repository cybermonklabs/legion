import { readFileSync } from "node:fs";
const [S, file, src] = process.argv.slice(2);
const e = await (await import(`${src}/lib-headless.ts`)).createHeadlessProof({ blockSchema: JSON.parse(readFileSync(`${S}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8")), blockId: () => "b-1" });
const shape = (n: any): string => n.type === "text" ? n.text : n.type + (n.attrs?.spread !== undefined ? (String(n.attrs.spread) === "true" ? "+" : "-") : "") + (n.content ? "(" + n.content.map(shape).join(",") + ")" : "");
for (const t of JSON.parse(readFileSync(file, "utf8"))) { const d = e.parseMarkdown(t); const w = e.serializeMarkdown(d); console.log(JSON.stringify(t), "\n  ", shape(d.toJSON()), "\n  ", JSON.stringify(w), "\n  ", shape(e.parseMarkdown(w).toJSON())); }
process.exit(0);
