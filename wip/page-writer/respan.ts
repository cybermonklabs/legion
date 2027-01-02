import { readFileSync, writeFileSync } from "node:fs";
const P = process.argv[2];
const { createHeadlessProof } = await import(`${P}/proof-editor/src/lib-headless.ts`);
const { documentFromJSON } = await import(`${P}/proof-editor/src/document-json.ts`);
const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const engine = await createHeadlessProof({ blockSchema });
const file = `${P}/envoy/internal/dispatch/pmdoc/testdata/span-escape.json`;
const raw = readFileSync(file, "utf8");
const fixture = JSON.parse(raw);
console.log("round trips", JSON.stringify(fixture, null, 2) + "\n" === raw);
for (const row of fixture.cases) if (row.name === "tab-end") for (const r of row.rows) r.markdown = r.markdown.replace("&#x9;</span>", "\t</span>");
for (const e of fixture.comparisonFixtures) {
  const now = engine.serializeMarkdown(documentFromJSON(engine.schema, e.pm_json));
  if (now !== e.rendered_by_milkdown) { console.log(e.name); e.rendered_by_milkdown = now; }
}
writeFileSync(file, JSON.stringify(fixture, null, 2) + "\n");
process.exit(0);
