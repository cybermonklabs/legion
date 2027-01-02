import { readFileSync } from "node:fs";
import { join } from "node:path";
const [checkout, input] = process.argv.slice(2);
const editor = join(checkout, "packages/proof-editor");
const { createHeadlessProof } = await import(join(editor, "src/lib-headless.ts"));
const blockSchema = JSON.parse(readFileSync(join(checkout, "packages/envoy/internal/dispatch/pmdoc/schema/blocks.json"), "utf8"));
const engine = await createHeadlessProof({ blockSchema });
const rows = readFileSync(input, "utf8").split("\n").filter(Boolean).map((l) => JSON.parse(l)).sort((a, b) => b.md.length - a.md.length).slice(0, 12);
for (const r of rows) {
  let doc; try { doc = engine.parseMarkdown(r.md); } catch (e) { console.log(r.id, r.md.length, "refused"); continue; }
  const times: number[] = [];
  for (let i = 0; i < 5; i++) { const t = performance.now(); engine.serializeMarkdown(doc); times.push(performance.now() - t); }
  console.log(r.id, r.md.length, times.map((t) => t.toFixed(0)).join(" "));
}
process.exit(0);
