// probe.ts <packages>: for a list structure in a quote, how each count of empty lines reads
import { readFileSync } from "node:fs";
const P = process.argv[2];
const { createHeadlessProof } = await import(`${P}/proof-editor/src/lib-headless.ts`);
const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const engine = await createHeadlessProof({ blockSchema, blockId: () => "b-1" });
const show = (n: any): string => n.type === "text" ? n.text : `${n.type.replace("bullet_list", "ul").replace("ordered_list", "ol").replace("list_item", "li").replace("paragraph", "p").replace("blockquote", "q").replace("footnote_definition","fn").replace("code_block","pre")}${n.attrs?.spread ? "+" : ""}(${(n.content ?? []).map(show).join(" ")})`;
const q = (b: string[]) => b.map((l) => (`> ${l}`).trimEnd()).join("\n");
const heads: Record<string, string[]> = {
  "a<b": ["- a", "  - b"], "a<-": ["- a", "  -"], "-<b": ["- - b"], "a<b<c": ["- a", "  - b", "    - c"], "a<b(2p)": ["- a", "  - b", "", "    bb"],
  "a<b,c": ["- a", "  - b", "  - c"], "a<b+c": ["- a", "  - b", "", "  - c"], "a<b>q": ["- a", "  - b", "    > q"], "a<q": ["- a", "  > q"], "a<q<l": ["- a", "  > - q"], "a<fn": ["- a", "  [^n]: k"], "a<b<fn": ["- a", "  - b", "    [^n]: k"], "-": ["-"], "a<code": ["- a", "  ```", "  x", "  ```"], "a": ["- a"], "x+a<b": ["- x", "", "- a", "  - b"],
};
const tails: Record<string, string[]> = { item: ["- z"], emptyItem: ["-"], nestedItem: ["  - z"], end: [] };
const wrap: Record<string, (b: string[]) => string> = { q, "q<li": (b) => q(b.map((l, i) => (i ? `  ${l}` : `* ${l}`).trimEnd())), fnq: (b) => q(b.map((l, i) => (i ? `    ${l}` : `[^f]: ${l}`).trimEnd())), callq: (b) => q([":::callout{}", ...b, ":::"]), qfn: (b) => b.map((l, i) => (i ? `    > ${l}` : `[^f]: > ${l}`).trimEnd()).join("\n") };
for (const [wn, w] of Object.entries(wrap)) for (const [hn, h] of Object.entries(heads)) for (const [tn, t] of Object.entries(tails)) {
  const out: string[] = [];
  for (const k of [0, 1, 2, 3]) { let s = "ERR"; try { s = show(engine.parseMarkdown(w([...h, ...Array(k).fill(""), ...t])).toJSON()); } catch (e) { s = "ERR " + String(e).slice(0, 50); } out.push(s); }
  console.log(`${wn} ${hn} ${tn}`); let last = ""; out.forEach((s, k) => { console.log(`   ${k} ${s === last ? "same" : s}`); last = s; });
}
process.exit(0);
