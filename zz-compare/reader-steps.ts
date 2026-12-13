// Plan v159: how often each step of the newline key's empty-marker reading decides, over every
// Enter case of the generated set, at the textarea helpers of a checkout:
//
//   bun reader-steps.ts <root> [<out.json>]
//
// It copies the checkout's helper modules beside them, marks each return of `emptyMarkerEdit` in
// the copy with its step, and presses Enter at each case's place there. Steps: 1, Dispatch's
// readers read the marker as the intended item; 2, they read the blank-line form so; 3, the box's
// reading of a chain of empty items under an item's words decides; 4, no edit where indented code
// is still open; 5, no edit in any other case, which the architect decides, each named. Step 4 is
// read in the copy from the box's reading of the text before the key (`afterIndentedCode`), never
// from the edit the key makes. A return whose source text is not found exactly once stops the run:
// the counts would be another code's.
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
    "  if (intendedItem(written, readerBlocks(written), at, token, original, original.parent)) {\n    return edit;\n  }\n",
    "  if (intendedItem(written, readerBlocks(written), at, token, original, original.parent)) {\n    return step(1, edit);\n  }\n",
  ],
  ["      return {\n        caret: after(edit.caret),\n", "      return step(2, {\n        caret: after(edit.caret),\n"],
  ["        text: joined.replacement,\n      };\n    }\n  }\n", "        text: joined.replacement,\n      });\n    }\n  }\n"],
  ["  if (chainHolds(written, line, chained)) return edit;\n", "  if (chainHolds(written, line, chained)) return step(3, edit);\n"],
  [
    "    blockEnd(written, raw.found.item) === blockEnd(written, found.item)\n  ) {\n    return true;\n  }\n",
    "    blockEnd(written, raw.found.item) === blockEnd(written, found.item)\n  ) {\n    return markReaderStep(1);\n  }\n",
  ],
  [
    "  return chainHolds(written, line, found);\n",
    "  return chainHolds(written, line, found) && markReaderStep(3);\n",
  ],
  [
    "      return found.item.children[0]?.type !== \"list\" || readsLiftedItem(text, edit) ? edit : still;\n",
    "      if (found.item.children[0]?.type !== \"list\") return edit;\n      return readsLiftedItem(text, edit) ? edit : step(afterIndentedCode(text, found) ? 4 : 5, still);\n",
  ],
  [
    "  return { caret, end: caret, start: caret, text: \"\" };\n}\n\n/** What the newline key does",
    "  return step(afterIndentedCode(text, found) ? 4 : 5, { caret, end: caret, start: caret, text: \"\" });\n}\n\n/** What the newline key does",
  ],
];
// Appended to the copy, which already imports `boxBlocks` and the types. Step 4 asks whether the
// block right before the first quote or list that the split item's line opens, among the blocks
// that hold it, is indented code, in the box's reading of the text before the key. `openedAfter`
// finds that block as the helper's `locate` walks the blocks, to the first item that starts on the
// line: before the outermost quote that opens on the line, where one does, else before that
// item's list, where the item is the list's first. Every later item on the line stands inside what
// that item's line opens. Indented code and a fence are both mdast's `code`: micromark starts
// `codeIndented` at its indent and `codeFenced` at its fence, after any indent, so the block's
// first byte tells them apart.
const STEPS = `
const stepped: { step?: number } = {};
function step(at: number, edit: NewlineEdit): NewlineEdit {
  stepped.step = at;
  return edit;
}
function markReaderStep(at: number): true {
  stepped.step = at;
  return true;
}
export function takeStep(): number | undefined {
  const at = stepped.step;
  stepped.step = undefined;
  return at;
}
function openedAfter(
  nodes: readonly Block[],
  line: number,
  quoteOpensAfter?: Block
): { readonly block: Block | undefined } | undefined {
  for (const node of nodes) {
    if (node.type === "blockquote") {
      const opensHere = node.position?.start.line === line;
      const opens = quoteOpensAfter ?? (opensHere ? nodes[nodes.indexOf(node) - 1] : undefined);
      const nested = openedAfter(node.children, line, opens);
      if (nested !== undefined) return nested;
    }
    if (node.type !== "list") continue;
    for (const [index, item] of node.children.entries()) {
      if (item.position?.start.line === line) {
        const before = nodes[nodes.indexOf(node) - 1];
        return { block: quoteOpensAfter ?? (index === 0 ? before : undefined) };
      }
      const nested = openedAfter(item.children, line);
      if (nested !== undefined) return nested;
    }
  }
  return undefined;
}
function afterIndentedCode(text: string, found: Located): boolean {
  const line = found.item.position?.start.line;
  const block = line === undefined ? undefined : openedAfter(boxBlocks(text), line)?.block;
  const at = block?.type === "code" ? block.position?.start.offset : undefined;
  return at !== undefined && (text[at] === " " || text[at] === "\\t");
}
`;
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
  source += STEPS;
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
