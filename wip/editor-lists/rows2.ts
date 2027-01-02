// rows2.ts <packages> <texts.json> <src before> <src now>: two rows for each text, as the page wrote it before and as it writes it now, for the Go program
import { readFileSync } from "node:fs";
const [P, list, ...srcs] = process.argv.slice(2); const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const E: any[] = await Promise.all(srcs.map(async (s) => (await import(`${P}/proof-editor/${s}/lib-headless.ts`)).createHeadlessProof({ blockSchema, blockId: () => "b-1" })));
for (const md of JSON.parse(readFileSync(list, "utf8"))) { const d = E[0].parseMarkdown(md); for (const e of E) { const w = e.serializeMarkdown(d); let right = false; try { right = JSON.stringify(e.parseMarkdown(w).toJSON()) === JSON.stringify(d.toJSON()); } catch {} console.log(JSON.stringify({ md, w, right })); } }
process.exit(0);
