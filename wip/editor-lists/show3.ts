import { readFileSync } from "node:fs";
const [S, file, ...srcs] = process.argv.slice(2);
const blockSchema = JSON.parse(readFileSync(`${S}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const E = await Promise.all(srcs.map(async (d) => (await import(d.endsWith(".ts") ? d : `${d}/lib-headless.ts`)).createHeadlessProof({ blockSchema, blockId: () => "b-1" })));
const J = (d: any) => JSON.stringify(d.toJSON());
for (const t of JSON.parse(readFileSync(file, "utf8"))) { const d = E[0].parseMarkdown(t); console.log(JSON.stringify(t)); for (const e of E) { const w = e.serializeMarkdown(d); let ok = false; try { ok = J(E[0].parseMarkdown(w)) === J(d); } catch {} console.log("   ", ok ? "right" : "WRONG", JSON.stringify(w)); } }
process.exit(0);
