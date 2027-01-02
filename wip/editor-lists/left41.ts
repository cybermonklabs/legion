import { readFileSync, writeFileSync } from "node:fs";
const [P, list, out, ...srcs] = process.argv.slice(2); const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const E: any[] = await Promise.all(srcs.map(async (s) => (await import(`${P}/proof-editor/${s}/lib-headless.ts`)).createHeadlessProof({ blockSchema, blockId: () => "b-1" })));
const c: Record<string, number> = {}; const left: string[] = [];
for (const t of JSON.parse(readFileSync(list, "utf8"))) { const d = E[0].parseMarkdown(t); const k = E.map((e, i) => { let ok = false; try { ok = JSON.stringify(e.parseMarkdown(e.serializeMarkdown(d)).toJSON()) === JSON.stringify(d.toJSON()); } catch {} if (!ok && i === E.length - 1) left.push(t); return ok ? "right" : "wrong"; }).join(" "); c[k] = (c[k] ?? 0) + 1; }
console.log(srcs.join(" "), c); writeFileSync(out, JSON.stringify(left)); process.exit(0);
