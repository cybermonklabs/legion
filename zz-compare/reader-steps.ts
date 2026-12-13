// Plan v159: how often each step of the newline key's empty-marker reading decides, over every
// Enter case of the generated set, at the textarea helpers of a checkout:
//
//   bun reader-steps.ts <root> [<out.json>]
//
// It copies the checkout's helper modules beside them, marks each return of `emptyMarkerEdit` in
// the copy with its step, and presses Enter at each case's place there. Steps: 1, Dispatch's
// readers read the marker as the intended item; 2, they read the blank-line form so; 3, the box's
// reading of a chain of empty items under an item's words decides; 4, no edit where indented code
// is still open; 5, no edit in any other case, which the architect decides, each named. A return
// whose source text is not found exactly once stops the run: the counts would be another code's.
import { cpSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { offsetOf, planSet, itemPlaces } from "./cases.ts";

const [rootArg, outArg] = process.argv.slice(2);
if (rootArg === undefined) throw new Error("usage: bun reader-steps.ts <root> [<out.json>]");
const root = resolve(rootArg);
const features = `${root}/packages/dispatch/web/src/features`;
const tests = `${root}/packages/dispatch/web/src/__tests__`;
const parserPath = Bun.resolveSync("mdast-util-from-markdown", tests);
const { fromMarkdown } = await import(parserPath);
const { gfm } = await import(Bun.resolveSync("micromark-extension-gfm", tests));
const { gfmFromMarkdown } = await import(Bun.resolveSync("mdast-util-gfm", tests));
const { decodeNamedCharacterReference } = await import(Bun.resolveSync("decode-named-character-reference", dirname(parserPath)));
const parse = (text: string) => fromMarkdown(text, { extensions: [gfm()], mdastExtensions: [gfmFromMarkdown()] });

const MARKS: [string, string][] = [
  [
    "  if (intendedItem(written, readerBlocks(written), at, token, found, parent)) return edit;\n",
    "  if (intendedItem(written, readerBlocks(written), at, token, found, parent)) return step(1, edit);\n",
  ],
  ["      return {\n        caret: after(edit.caret),\n", "      return step(2, {\n        caret: after(edit.caret),\n"],
  ["        text: joined.replacement,\n      };\n    }\n  }\n", "        text: joined.replacement,\n      });\n    }\n  }\n"],
  ["  ) {\n    return edit;\n  }\n", "  ) {\n    return step(3, edit);\n  }\n"],
  [
    "  return { caret, end: caret, start: caret, text: \"\" };\n}\n\n/** What the newline key does",
    "  return step(found.lineOpensAfter !== undefined && isIndentedCode(text, found.lineOpensAfter) ? 4 : 5, { caret, end: caret, start: caret, text: \"\" });\n}\n\n/** What the newline key does",
  ],
  ["import {\n  type Block,\n", "import {\n  isIndentedCode,\n  type Block,\n"],
];
const copy = mkdtempSync(join(features, "reader-steps-"));
let counts: Record<string, number> = {};
const fifth: { textId: string; caret: number; text: string }[] = [];
try {
  cpSync(`${features}/conversation`, copy, { recursive: true });
  let source = readFileSync(`${copy}/textarea-list-newline.ts`, "utf8");
  for (const [from, to] of MARKS) {
    const found = source.split(from).length - 1;
    if (found !== 1) throw new Error(`a step's source is found ${found} times: ${JSON.stringify(from.slice(0, 80))}`);
    source = source.replace(from, to);
  }
  source += "\nconst stepped: { step?: number } = {};\nfunction step(at: number, edit: NewlineEdit): NewlineEdit {\n  stepped.step = at;\n  return edit;\n}\nexport function takeStep(): number | undefined {\n  const at = stepped.step;\n  stepped.step = undefined;\n  return at;\n}\n";
  writeFileSync(`${copy}/textarea-list-newline.ts`, source);
  const helper = await import(`${copy}/textarea-list-newline.ts`);
  const set = planSet((text: string) => itemPlaces(text, parse(text), (name: string) => decodeNamedCharacterReference(name) !== false));
  let enter = 0;
  for (const plan of set.plans) {
    for (const spec of plan.cases) {
      if (spec.key !== "Enter") continue;
      enter++;
      const caret = offsetOf(plan.items, spec.from);
      helper.takeStep();
      helper.listNewlineEdit(plan.spec.text, caret);
      const at = helper.takeStep();
      const name = at === undefined ? "none" : String(at);
      counts[name] = (counts[name] ?? 0) + 1;
      if (at === 5) fifth.push({ caret, text: plan.spec.text, textId: plan.spec.id });
    }
  }
  counts = { enter, ...counts };
} finally {
  rmSync(copy, { force: true, recursive: true });
}
const result = { counts, fifth };
if (outArg !== undefined) writeFileSync(outArg, `${JSON.stringify(result, null, 1)}\n`);
console.log(`READER_STEPS ${JSON.stringify(counts)}`);
for (const each of fifth) console.log(`READER_STEP_5 ${JSON.stringify(each)}`);
