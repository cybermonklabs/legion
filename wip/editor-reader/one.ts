import { join } from "node:path"; import { readFileSync } from "node:fs";
const [c, ...texts] = process.argv.slice(2); const e = join(c, "packages/proof-editor");
const { createHeadlessProof } = await import(join(e, "src/lib-headless.ts"));
const blockSchema = JSON.parse(readFileSync(join(c, "packages/envoy/internal/dispatch/pmdoc/schema/blocks.json"), "utf8"));
let n = 0; const engine = await createHeadlessProof({ blockSchema, blockId: () => `b-${++n}` });
for (const t of texts) { console.log("MD", JSON.stringify(t)); engine.parseMarkdown(t); }
