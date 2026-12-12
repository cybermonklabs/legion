// Scratch probe: Enter on an empty item in a sublist that has a sibling after it, in the real editor
// (documents for the server's Go writer) and in the textarea helper of the checkout. Run from
// <root>/packages/proof-editor: bun nested-empty.ts collect <root> <out> | bun nested-empty.ts report <root> <out>
import { readFileSync, writeFileSync } from "node:fs";
const [, , mode, root, out] = process.argv;
const imp = (p: string) => import(`${root}/${p}`);
const texts = [
  "- Parent\n  - Before\n  - \n  - Tail",
  "1. Parent\n   1. Before\n   2. \n   3. Tail",
  "- Parent\n  - Before\n  - ",
  "1. Parent\n   1. Before\n   2. ",
];
const { fromMarkdown } = await imp("packages/dispatch/node_modules/mdast-util-from-markdown/index.js");
const { gfmTaskListItem } = await imp("packages/dispatch/node_modules/micromark-extension-gfm-task-list-item/index.js");
const { gfmTaskListItemFromMarkdown } = await imp("packages/dispatch/node_modules/mdast-util-gfm-task-list-item/index.js");
function tree(md: string): string {
  const show = (n: any): string => {
    if (n.type === "list") return `list${n.ordered ? "(ordered)" : ""}[${n.children.map(show).join(", ")}]`;
    if (n.type === "listItem") return `item(${n.children.map(show).join(", ")})`;
    if (n.type === "paragraph") return `p:${JSON.stringify(n.children.map((c: any) => c.value ?? "").join(""))}`;
    return n.type;
  };
  const root = fromMarkdown(md, { extensions: [gfmTaskListItem()], mdastExtensions: [gfmTaskListItemFromMarkdown()] });
  return root.children.map(show).join(" / ");
}
if (mode === "collect") {
  const { withMarksEditor, pressKey, typeText } = await imp("packages/proof-editor/tests/marks-editor.ts");
  const { TextSelection } = await imp("packages/proof-editor/src/testing.ts");
  const { listNewlineEdit } = await imp("packages/dispatch/web/src/features/conversation/textarea-list-tab.ts");
  const docs: unknown[] = [];
  const rows: unknown[] = [];
  for (const text of texts) {
    await withMarksEditor(text, ({ view }: any) => {
      const items: number[] = [];
      view.state.doc.descendants((node: any, pos: number) => { if (node.type.name === "list_item") items.push(pos); });
      const emptyPos = items[2];
      view.dom.focus();
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, emptyPos + 2)));
      const taken = pressKey(view, "Enter").defaultPrevented;
      docs.push(view.state.doc.toJSON());
      typeText(view, "Zed");
      docs.push(view.state.doc.toJSON());
      const lines = text.split("\n");
      const caret = lines.slice(0, 3).join("\n").length;
      const e = listNewlineEdit(text, caret);
      const after = e ? text.slice(0, e.start) + e.text + text.slice(e.end) : `${text.slice(0, caret)}\n${text.slice(caret)}`;
      const at = e ? e.caret : caret + 1;
      const typed = after.slice(0, at) + "Zed" + after.slice(at);
      rows.push({ text, taken, textareaAfter: after, textareaTyped: typed });
    }, { proofMarks: false });
  }
  writeFileSync(`${out}/nested-docs.json`, JSON.stringify(docs));
  writeFileSync(`${out}/nested-rows.json`, JSON.stringify(rows));
} else {
  const rows = JSON.parse(readFileSync(`${out}/nested-rows.json`, "utf8"));
  const rendered = JSON.parse(readFileSync(`${out}/nested-rendered.json`, "utf8"));
  const lines: string[] = [];
  rows.forEach((r: any, i: number) => {
    const a = rendered[2 * i], b = rendered[2 * i + 1];
    lines.push(`== ${JSON.stringify(r.text)} (editor took Enter: ${r.taken})`);
    lines.push(`editor stores after Enter: ${JSON.stringify(a.markdown ?? a.error)}`);
    lines.push(`  CommonMark reads: ${tree(a.markdown ?? "")}`);
    lines.push(`editor stores after Zed:   ${JSON.stringify(b.markdown ?? b.error)}`);
    lines.push(`  CommonMark reads: ${tree(b.markdown ?? "")}`);
    lines.push(`textarea after the key:    ${JSON.stringify(r.textareaAfter)}`);
    lines.push(`  CommonMark reads: ${tree(r.textareaAfter)}`);
    lines.push(`textarea after Zed:        ${JSON.stringify(r.textareaTyped)}`);
    lines.push(`  CommonMark reads: ${tree(r.textareaTyped)}`);
  });
  writeFileSync(`${out}/nested-report.txt`, `${lines.join("\n")}\n`);
  console.log(lines.join("\n"));
}
