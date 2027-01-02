// bun left8.ts <packages> <out.jsonl of three.py> > rows: the texts that lost spacing in that run, written by these packages
import { readFileSync } from "node:fs";
const [P, F] = process.argv.slice(2);
const { createHeadlessProof } = await import(`${P}/proof-editor/src/lib-headless.ts`);
const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const e = await createHeadlessProof({ blockSchema, blockId: () => "b-1" });
const j = (d: any) => JSON.stringify(d.toJSON());
let right = 0, wrong = 0, go = 0;
for (const l of readFileSync(F, "utf8").split("\n")) {
  if (!l) continue; const r = JSON.parse(l); if (r.after[0] !== "spread") continue;
  let ok = false, w = ""; try { const d = e.parseMarkdown(r.md); w = e.serializeMarkdown(d); ok = j(e.parseMarkdown(w)) === j(d); } catch {}
  if (ok) { right++; continue; } wrong++; if (r.go[0] === "same") go++;
  console.log(JSON.stringify({ id: r.id, md: r.md, w, gw: r.gw, go: r.go[0] }));
}
console.error(`${right} right now, ${wrong} still wrong, ${go} of those right in Go's text`);
process.exit(0);
