import { readFileSync } from "node:fs";
import { join } from "node:path";
const [checkout] = process.argv.slice(2);
const editor = join(checkout, "packages", "proof-editor");
const { createHeadlessProof } = await import(join(editor, "src", "lib-headless.ts"));
const blockSchema = JSON.parse(readFileSync(join(checkout, "packages/envoy/internal/dispatch/pmdoc/schema/blocks.json"), "utf8"));
let n = 0;
const engine = await createHeadlessProof({ blockSchema, blockId: () => `b-${++n}` });
const words = "the quick brown fox jumps over the lazy dog and then some more words to fill the line ";
const shapes: Record<string, string> = {
  "many short lists": Array.from({ length: 400 }, (_, i) => `## Part ${i}\n\n${words}\n\n- a ${words}\n- b ${words}\n  - c ${words}\n- d ${words}`).join("\n\n"),
  "one long list": Array.from({ length: 1600 }, (_, i) => `- item ${i} ${words}`).join("\n"),
  "a deep list": Array.from({ length: 1600 }, (_, i) => `${"  ".repeat(i % 12)}- item ${i} ${words}`).join("\n"),
};
const time = (text: string) => {
  const runs: number[] = [];
  for (let i = 0; i < 5; i += 1) {
    const start = performance.now();
    engine.parseMarkdown(text);
    runs.push(performance.now() - start);
  }
  return Math.round(runs.sort((a, b) => a - b)[2]);
};
for (const [name, text] of Object.entries(shapes)) {
  console.log(name, text.length, "without", time(`${text}\n\nend`), "with", time(`${text}\n\n[x]: /u`));
}
