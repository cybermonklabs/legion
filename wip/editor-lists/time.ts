// bun time.ts <packages>: how long the writer takes for very large lists in quotes
import { readFileSync } from "node:fs";
const P = process.argv[2];
const { createHeadlessProof } = await import(`${P}/proof-editor/src/lib-headless.ts`);
const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const e = await createHeadlessProof({ blockSchema, blockId: () => "b-1" });
const n = Number(process.argv[3] ?? 8000), q = (l: string[]) => l.map((x) => `> ${x}`).join("\n");
const range = (k: number) => Array.from({ length: k }, (_, i) => i);
const texts: Record<string, string> = {
  "spaced items": q(range(n).flatMap((i) => [`- a${i}`, ""])),
  "items that each end in a list": q(range(n / 2).flatMap((i) => [`- a${i}`, "  - b", "", ""])),
  "one item with a long inner list, then an item": q(["- a", ...range(n).map((i) => `  - b${i}`), "", "", "- z"]),
  "lists 60 deep": q(range(n / 60).flatMap(() => [...range(60).map((d) => `${"  ".repeat(d)}- a`), "", ""])),
  "footnotes that each end in a list": q(range(n / 2).flatMap((i) => [`[^f${i}]: - a`, "", "> q", ""])),
  "lists that each stand above a paragraph": q(range(n / 2).flatMap((i) => ["- a", "", "", `p${i}`, ""])),
};
for (const [k, t] of Object.entries(texts)) {
  const d = e.parseMarkdown(t); e.serializeMarkdown(d); const ms: number[] = [];
  for (let i = 0; i < 3; i++) { const at = performance.now(); e.serializeMarkdown(d); ms.push(performance.now() - at); }
  console.log(`${Math.min(...ms).toFixed(0)} ms  ${k} (${t.length} characters)`);
}
process.exit(0);
