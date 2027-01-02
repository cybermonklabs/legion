import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const [checkout, input, output] = process.argv.slice(2);
const { createHeadlessProof } = await import(join(checkout, "packages/proof-editor/src/lib-headless.ts"));
const schemaFile = join(checkout, "packages/envoy/internal/dispatch/pmdoc/schema/blocks.json");
let minted = 0;
const newEngine = () => createHeadlessProof({
  blockSchema: JSON.parse(readFileSync(schemaFile, "utf8")),
  blockId: () => `b-${String(++minted).padStart(6, "0")}`,
});
let engine = await newEngine();
const rows: string[] = [];
for (const line of readFileSync(input, "utf8").split("\n")) {
  if (!line.trim()) continue;
  const row = JSON.parse(line);
  if (typeof row.gw === "string") {
    minted = 0;
    try {
      row.gwback = engine.parseMarkdown(row.gw).toJSON();
    } catch (error) {
      row.gwbackerr = String(error).slice(0, 300);
      engine = await newEngine();
    }
  }
  rows.push(`${JSON.stringify(row)}\n`);
}
writeFileSync(output, rows.join(""));
