// bun time.ts <schema packages> <n> <src before> <src now>: how long each writer takes for very large documents, in turns
import { readFileSync } from "node:fs";
const [S, N, ...srcs] = process.argv.slice(2);
const blockSchema = JSON.parse(readFileSync(`${S}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const E = await Promise.all(srcs.map(async (d) => (await import(`${d}/lib-headless.ts`)).createHeadlessProof({ blockSchema, blockId: () => "b-1" })));
const n = Number(N), q = (l: string[]) => l.map((x) => (x ? `> ${x}` : ">")).join("\n");
const range = (k: number) => Array.from({ length: k }, (_, i) => i);
const deep = (k: number, inner: string[]): string[] => range(k).reduce((l) => l.map((x, i) => (i ? (x ? `    ${x}` : "") : `[^d${l.length}${x.length}]: ${x}`)), inner);
const texts: Record<string, string> = {
  "spaced items": q(range(n).flatMap((i) => [`- a${i}`, ""])),
  "items that each end in a list": q(range(n / 2).flatMap((i) => [`- a${i}`, "  - b", "", ""])),
  "one item with a long inner list, then an item": q(["- a", ...range(n).map((i) => `  - b${i}`), "", "", "- z"]),
  "one item that holds many lists": q(["- a", ...range(n / 2).flatMap((i) => [`  ${i % 2 ? "-" : "+"} b${i}`]), "", "", "- z"]),
  "one item that holds many footnotes": q(["- a", "", ...range(n / 2).flatMap((i) => [`  [^f${i}]: p`, "", "", "  # h", ""]), "- z"]),
  "lists 60 deep": q(range(n / 60).flatMap(() => [...range(60).map((d) => `${"  ".repeat(d)}- a`), "", ""])),
  "footnotes 12 deep that end in a list": q(range(n / 24).flatMap(() => [...deep(12, ["- a"]), "", ""])),
  "footnotes that each end in a list": q(range(n / 2).flatMap((i) => [`[^f${i}]: - a`, "", "> q", ""])),
  "lists that each stand above a paragraph": q(range(n / 2).flatMap((i) => ["- a", "", "", `p${i}`, ""])),
};
for (const [k, t] of Object.entries(texts)) {
  const D = E.map((e: any) => e.parseMarkdown(t)); const ms: number[][] = E.map(() => []);
  for (let i = 0; i < 6; i++) E.forEach((e: any, j: number) => { const at = performance.now(); e.serializeMarkdown(D[j]); if (i) ms[j].push(performance.now() - at); });
  console.log(`${ms.map((m) => Math.min(...m).toFixed(0).padStart(5)).join(" ->")} ms  ${k} (${t.length} characters)`);
}
process.exit(0);
