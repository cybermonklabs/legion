// forgo.ts <packages> <texts.json> <out.jsonl> <src before> <src now>: rows for Go's probe, for each text whose bytes change
import { readFileSync, writeFileSync } from "node:fs";
const [P, list, out, ...srcs] = process.argv.slice(2); const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const E: any[] = await Promise.all(srcs.map(async (s) => (await import(`${P}/proof-editor/${s}/lib-headless.ts`)).createHeadlessProof({ blockSchema, blockId: () => "b-1" })));
const rows: string[] = [];
for (const t of JSON.parse(readFileSync(list, "utf8"))) { let d: any; try { d = E[0].parseMarkdown(t); } catch { continue; } const [a, b] = E.map((e) => e.serializeMarkdown(d)); if (a === b) continue;
  const right = (e: any, w: string) => { try { return JSON.stringify(e.parseMarkdown(w).toJSON()) === JSON.stringify(d.toJSON()); } catch { return false; } };
  rows.push(JSON.stringify({ md: t, w: a, now: false, right: right(E[0], a) }), JSON.stringify({ md: t, w: b, now: true, right: right(E[1], b) })); }
writeFileSync(out, rows.join("\n") + "\n"); console.log(rows.length / 2, "texts change"); process.exit(0);
