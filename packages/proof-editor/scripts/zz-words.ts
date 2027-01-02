import { readFileSync } from "node:fs";
const root = process.argv[2];
const src = readFileSync(root + "/packages/proof-editor/tests/server-outline.test.ts", "utf8");
const { createServerText } = await import(root + "/packages/proof-editor/src/server-text.ts");
const { pick, random } = await import(root + "/packages/proof-editor/scripts/markdown-texts.ts");
const schema = JSON.parse(readFileSync(root + "/packages/envoy/internal/dispatch/pmdoc/schema/blocks.json", "utf8"));
const text = await createServerText(schema);
const wordsOf = (w: string) => w.match(/w\d+/g) ?? [];
const blocks = eval(/const numberedBlocks = (\[[\s\S]*?\n\]) as const;/.exec(src)![1]);
function doc(seed: number) { const next = random(seed); const b = Array.from({ length: 1 + Math.floor(next() * 5) }, () => pick(next, blocks)); let w = 0; const m = b.join(next() < 0.8 ? "\n\n" : "\n").replace(/W/g, () => `w${w++}`); return next() < 0.2 ? `\ufeff${m.replaceAll("\n", "\r\n")}` : m; }
const tr = (n: any, c = false): string[] => { const k = c || n.type === "code_block"; if (n.type === "text") return k || n.marks?.some((m: any) => m.type === "inlineCode") ? wordsOf(n.text) : []; return n.content?.flatMap((x: any) => tr(x, k)) ?? []; };
const M = ["latest", "version", "body", "answer"]; let n = 0, a = 0, b = 0; const shown: string[] = [];
for (let seed = 1; seed <= 2000; seed++) {
  const markdown = doc(seed), mode = M[seed % 4];
  const t = tr(JSON.parse(text.displayTrees([{ markdown, mode }])[0]));
  const code = text.displayOutlines([{ markdown, mode }])[0].code; const by = Buffer.from(markdown);
  const c = code.flatMap(({ start, end }: any) => wordsOf(by.toString("utf8", start, end)));
  n++;
  if (!Bun.deepEquals(t, c)) { a++; if (shown.length < 8) shown.push(`TREE/CODE ${seed} ${mode} ${JSON.stringify(markdown)}\n  tree ${t} code ${c}`); }
  if (seed % 4 < 2) { const [s] = text.readPieces([{ markdown, place: "whole", source: "stored" }]); if (s.kind === "answered") { const w = s.blocks.flatMap((x: any) => tr(x.toJSON())); if (!Bun.deepEquals(w, t)) { b++; if (!/\| w\d+ \|\r?\n\| - \|/.test(markdown) && !/\[r\]/.test(markdown)) shown.push(`STRICT ${seed} ${mode} ${JSON.stringify(markdown)}\n  tree ${t} strict ${w}`); } } }
}
console.log({ n, a, b }); console.log(shown.slice(0, 14).join("\n"));
