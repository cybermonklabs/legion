// shift-enter.ts <markdown> <first|last> <out>: opens <markdown> in the browser editor as
// proof-editor's headless harness builds it (tests/marks-editor.ts's withMarksEditor: Milkdown's
// presets, the collab binding and every plugin of the stack, over a Y.Doc seeded with the
// markdown), puts the caret at the end of the first or the last textblock, presses Shift-Enter as a
// person does (the harness's press, which offers the keydown to every plugin's handleKeyDown), and
// writes the Y.Doc's state as one update to <out>, never stdout (genResult, update_test.go). The
// collab binding writes each transaction to the Y.Doc as it is dispatched, so the update holds the
// break. It refuses, writing nothing, when the keydown left the textblock without a hard break at
// its end, since then the update would not hold the tree the reader is asked about.
import { writeFileSync } from "node:fs";
import { select, withMarksEditor } from "../../../../../proof-editor/tests/marks-editor";

const [markdown, which, out] = process.argv.slice(2);
if (markdown === undefined || (which !== "first" && which !== "last") || !out) {
  console.error("usage: bun shift-enter.ts <markdown> <first|last> <out>");
  process.exit(2);
}

await withMarksEditor(markdown, (editor) => {
  const { view } = editor;
  const ends: number[] = [];
  view.state.doc.descendants((node, position) => {
    if (node.isTextblock) ends.push(position + node.nodeSize - 1);
    return !node.isTextblock;
  });
  const end = which === "first" ? ends[0] : ends[ends.length - 1];
  if (end === undefined) throw new Error(`no textblock in ${JSON.stringify(markdown)}`);
  select(view, end);
  editor.press("Shift-Enter");
  const block = view.state.doc.resolve(view.state.selection.from).parent;
  if (block.lastChild?.type.name !== "hardbreak") {
    throw new Error(
      `Shift-Enter left ${JSON.stringify(block.toJSON())}, with no hard break at its end`
    );
  }
  writeFileSync(out, editor.update());
});
