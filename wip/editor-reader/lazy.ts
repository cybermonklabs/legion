import { join } from "node:path"; import { readFileSync } from "node:fs";
const c = process.argv[2]; const e = join(c, "packages/proof-editor");
const { createHeadlessProof } = await import(join(e, "src/lib-headless.ts"));
const blockSchema = JSON.parse(readFileSync(join(c, "packages/envoy/internal/dispatch/pmdoc/schema/blocks.json"), "utf8"));
let n = 0; const engine = await createHeadlessProof({ blockSchema, blockId: () => `b-${++n}` });
const draw = (x: any): string => x.type === "text" ? JSON.stringify(x.text) : `${x.type}[${(x.content ?? []).map(draw).join(" ")}]`;
const t = (p: string) => `${p}1. | x | c |\n${p}   | - | - |\n${p}   | y | z |`;
const code = (p: string) => `${p}1. \`\`\`\n${p}   a\n${p}   \`\`\``;
const texts: Record<string, string> = {
  reported: `[^1]: a\n\n    [^2]: b\n\n        c\n\n${t("    ")}`,
  "nested, no second paragraph": `[^1]: a\n\n    [^2]: b\n\n${t("    ")}`,
  "one footnote": `[^1]: a\n\n${t("    ")}`,
  "footnote then top": `[^2]: b\n\n    c\n\n${t("")}`,
  "item in item": `- a\n\n  - b\n\n    c\n\n${t("  ")}`,
  "footnote in item": `- a\n\n  [^2]: b\n\n      c\n\n${t("  ")}`,
  "item in footnote": `[^1]: a\n\n    - b\n\n      c\n\n${t("    ")}`,
  "footnote in quote": `> [^2]: b\n>\n>     c\n>\n${t("> ")}`,
  "nested, code": `[^1]: a\n\n    [^2]: b\n\n        c\n\n${code("    ")}`,
  "nested, table without an item": `[^1]: a\n\n    [^2]: b\n\n        c\n\n    | x | c |\n    | - | - |\n    | y | z |`,
  "nested, no blank": `[^1]: a\n\n    [^2]: b\n${t("    ")}`,
};
for (const [name, text] of Object.entries(texts)) console.log(name.padEnd(30), draw(engine.parseMarkdown(text).toJSON()).slice(0, 330));
