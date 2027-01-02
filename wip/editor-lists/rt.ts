import { readFileSync } from "node:fs";
const P = process.argv[2];
const { createHeadlessProof } = await import(`${P}/proof-editor/src/lib-headless.ts`);
const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const engine = await createHeadlessProof({ blockSchema, blockId: () => "b-1" });
const j = (d: any) => JSON.stringify(d.toJSON());
for (const t of process.argv.slice(3).map((a) => JSON.parse(a))) { const d = engine.parseMarkdown(t); const w = engine.serializeMarkdown(d); console.log(j(engine.parseMarkdown(w)) === j(d) ? "right" : "WRONG", JSON.stringify(t), "->", JSON.stringify(w)); }
process.exit(0);
