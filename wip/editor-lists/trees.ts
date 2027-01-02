import { readFileSync } from "node:fs";
const P = process.argv[2];
const { createHeadlessProof } = await import(`${P}/proof-editor/src/lib-headless.ts`);
const { markdownWriterSettings } = await import(`${P}/proof-editor/src/markdown-writer.ts`);
const { engineReader } = await import(`${P}/proof-editor/src/engine-reader.ts`);
const blockSchema = JSON.parse(readFileSync(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`, "utf8"));
const engine = await createHeadlessProof({ blockSchema, blockId: () => "b-1" });
const bare = (n: any): any => Array.isArray(n) ? n.map(bare) : n && typeof n === "object" ? Object.fromEntries(Object.entries(n).filter(([k]) => k !== "position").map(([k, v]) => [k, bare(v)])) : n;
const seen: any[] = []; const h = markdownWriterSettings.handlers as any; const p = h.paragraph;
h.paragraph = Object.assign((node: any, parent: any, state: any, info: any) => { seen.push({ parent: parent?.type, node: bare(node) }); return p(node, parent, state, info); }, p);
const e2 = await createHeadlessProof({ blockSchema, blockId: () => "b-1" });
for (const t of ["a **b** `c` [d](e \"t\") ![x](y) <b>h</b>\\\ni\nj ~~k~~ <https://x.test>", "x[^a&b]\n\n[^a&b]: n", "| a **b** |\n| - |", "- [x] a", "a &#x1F600; *b _c_*", "[![x](y)](z)", "a \\[b]"]) {
  seen.length = 0; const w = e2.serializeMarkdown(e2.parseMarkdown(t)); console.log(JSON.stringify(t)); console.log("  held ", JSON.stringify(seen[0])); console.log("  wrote", JSON.stringify(w));
  console.log("  read ", JSON.stringify(bare(engineReader.runSync(engineReader.parse(w), w))));
}
process.exit(0);
