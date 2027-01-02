// probe.ts <packages>: for a list structure in a quote, how each count of empty lines reads
import { readFileSync } from "node:fs";
const P = process.argv[2];
const { createHeadlessProof } = await import(`${P}/proof-editor/src/lib-headless.ts`);
const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const engine = await createHeadlessProof({ blockSchema, blockId: () => "b-1" });
const show = (n: any): string => n.type === "text" ? n.text : `${n.type.replace("bullet_list", "ul").replace("ordered_list", "ol").replace("list_item", "li").replace("paragraph", "p").replace("blockquote", "q").replace("footnote_definition","fn").replace("code_block","pre")}${n.attrs?.spread ? "+" : ""}(${(n.content ?? []).map(show).join(" ")})`;
const q = (b: string[]) => b.map((l) => (`> ${l}`).trimEnd()).join("\n");
const heads: Record<string, string[]> = { a: ["- a"], "a<b": ["- a", "  - b"], "a<q": ["- a", "  > q"], "a<b>q": ["- a", "  - b", "    > q"] };
const tails: Record<string, string[]> = { item: ["- z"], emptyItem: ["-"], nestedItem: ["  - z"], end: [] };
const ind = (b: string[], f: string, r: string) => b.map((l, i) => (i ? (l ? r + l : r.trimEnd()) : f + l));
const call = (b: string[]) => [":::callout{}", ...b, ":::"];
const wrap: Record<string, (b: string[]) => string> = { noteCallout: (b) => q(ind(call(b), "[^f]: ", "    ")), noteQuoteCallout: (b) => ind(call(b).map((l) => (l ? `> ${l}` : ">")), "[^f]: ", "    ").join("\n"), noteCalloutQuote: (b) => ind(call(b.map((l) => (l ? `> ${l}` : ">"))), "[^f]: ", "    ").join("\n"), calloutItem: (b) => q(call(ind(b, "* ", "  "))), itemCallout: (b) => q(ind(call(b), "* ", "  ")) };
for (const [wn, w] of Object.entries(wrap)) for (const [hn, h] of Object.entries(heads)) for (const [tn, t] of Object.entries(tails)) {
  const out: string[] = [];
  for (const k of [0, 1, 2, 3]) { let s = "ERR"; try { s = show(engine.parseMarkdown(w([...h, ...Array(k).fill(""), ...t])).toJSON()); } catch (e) { s = "ERR " + String(e).slice(0, 50); } out.push(s); }
  console.log(`${wn} ${hn} ${tn}`); let last = ""; out.forEach((s, k) => { console.log(`   ${k} ${s === last ? "same" : s}`); last = s; });
}
process.exit(0);
