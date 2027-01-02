// bun grid3.ts <base packages> <changed packages> [all] > rows: a list that ends its container, with a block below that container at each level around it
import { readFileSync } from "node:fs";
const [A, B] = process.argv.slice(2);
const make = async (P: string) => {
  const { createHeadlessProof } = await import(`${P}/proof-editor/src/lib-headless.ts`);
  const blockSchema = JSON.parse(readFileSync(`${A}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
  return createHeadlessProof({ blockSchema, blockId: () => "b-1" });
};
const a = await make(A), b = await make(B);
const lists: Record<string, string[]> = { word: ["- a"], two: ["- a", "- b"], spaced: ["- a", "", "- b"], nested: ["- a", "  - b"], twoNested: ["- a", "", "- b", "  - c"], quoteAfter: ["- a", "  > q"], noteAfter: ["- a", "  [^n]: k"], rule: ["- ***"] };
const nexts: Record<string, string[]> = { none: [], para: ["p"], head: ["# h"], quote: ["> q"], list: ["+ c"], note: ["[^m]: k"], code: ["```", "x", "```"], panel: [":::callout{}", "p", ":::"], item: ["* z"] };
const wrap: Record<string, (l: string[], d: number) => string[]> = {
  q: (l) => l.map((x) => `> ${x}`),
  n: (l, d) => l.map((x, i) => `${i ? "    " : `[^f${d}]: `}${x}`),
  p: (l, d) => [`${":".repeat(6 - d)}callout{}`, ...l, ":".repeat(6 - d)],
  i: (l) => l.map((x, i) => `${i ? "  " : "* "}${x}`),
  m: (l, d) => [`[^f${d}]: w`, "", ...l.map((x) => `    ${x}`)],
  j: (l) => ["* w", ...l.map((x) => `  ${x}`)],
};
const chains: string[] = []; let level = [""];
for (let n = 0; n < 3; n++) { level = level.flatMap((c) => [...(process.argv[6] ?? "qnpi")].map((k) => c + k)); chains.push(...level); }
const j = (d: any) => JSON.stringify(d.toJSON());
const seen = new Set<string>(), count: Record<string, number> = {};
const [part, parts] = (process.argv[4] ?? "0/1").split("/").map(Number), only = (process.argv[5] || undefined)?.split(",");
let turn = 0;
for (const chain of chains) {
  if (only ? !only.includes(chain) : turn++ % parts !== part) continue;
  if (!/[qnm]/.test(chain)) continue;
  for (const [ln, l] of Object.entries(lists)) for (const gap of [0, 1, 2, 3]) for (let at = 0; at < chain.length; at++) for (const outer of [0, 1]) for (const [nn, n] of Object.entries(nexts)) {
    let lines = [...l, ...Array(gap).fill("")];
    for (let d = chain.length - 1; d >= 0; d--) { lines = wrap[chain[d]](lines, d); if (d === at) lines = [...lines, ...(n.length ? Array(outer).fill("") : []), ...n]; }
    const t = lines.join("\n");
    if (seen.has(t)) continue; seen.add(t);
    let wa = "", wb = "", oa = false, ob = false, held = "";
    try { const d = a.parseMarkdown(t); held = j(d); wa = a.serializeMarkdown(d); oa = j(a.parseMarkdown(wa)) === held; const e = b.parseMarkdown(t); wb = b.serializeMarkdown(e); ob = j(b.parseMarkdown(wb)) === j(e); } catch { count.refused = (count.refused ?? 0) + 1; continue; }
    const k = `${oa ? "right" : "wrong"} -> ${ob ? "right" : "wrong"}${wa === wb ? "" : ", bytes changed"}`;
    count[k] = (count[k] ?? 0) + 1;
    if (k !== "right -> right") console.log(JSON.stringify({ k, id: `${chain}@${at}/${ln}/${nn}/${gap}/${outer}`, t, wa, wb }));
  }
}
console.error(JSON.stringify(count, null, 1));
process.exit(0);
