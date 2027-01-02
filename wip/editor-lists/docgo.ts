// docgo.ts <packages> <docs.jsonl> <out.jsonl> <src before> <src now>: as forgo.ts, for documents given as JSON
import { readFileSync, writeFileSync } from "node:fs";
const [P, list, out, ...srcs] = process.argv.slice(2); const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const E: any[] = await Promise.all(srcs.map(async (s) => ({ e: await (await import(`${P}/proof-editor/${s}/lib-headless.ts`)).createHeadlessProof({ blockSchema, blockId: () => "b-1" }), from: (await import(`${P}/proof-editor/${s}/document-json.ts`)).documentFromJSON })));
const rows: string[] = []; let n = 0; const plain = (x: any) => JSON.stringify(x, (k, v) => (k === "blockId" ? undefined : v));
for (const l of readFileSync(list, "utf8").split("\n")) { if (!l) continue; n++; const { id, doc } = JSON.parse(l);
  const W = E.map(({ e, from }) => { const d = from(e.schema, doc); const w = e.serializeMarkdown(d); let right = false; try { right = plain(e.parseMarkdown(w).toJSON()) === plain(d.toJSON()); } catch {} return { md: id, w, right }; });
  if (W[0].w === W[1].w) continue; rows.push(JSON.stringify({ ...W[0], now: false }), JSON.stringify({ ...W[1], now: true })); }
writeFileSync(out, rows.join("\n") + "\n"); console.log(n, "documents,", rows.length / 2, "written otherwise"); process.exit(0);
