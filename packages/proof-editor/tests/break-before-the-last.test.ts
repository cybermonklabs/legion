import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import { withMarksEditor } from "./marks-editor";

for (const { name, seed, second, want, caret } of [
  { name: "between two characters", seed: "abc", second: 3, want: ["ab\nc\n"], caret: 4 },
  { name: "at the start", seed: "abc", second: 1, want: ["\nabc\n"], caret: 2 },
  { name: "right before that break", seed: "abc", second: 4, want: ["abc\n\n"], caret: 5 },
  { name: "in a heading", seed: "# abc", second: 3, want: ["ab\nc\n"], caret: 4 },
  { name: "right behind that break", seed: "abc", second: 5, want: ["abc", ""], caret: 6 },
]) {
  test(`Shift+Enter in a block that ends with a line break keeps every character, ${name}`, async () => {
    await withMarksEditor(seed, ({ press, view }) => {
      const pressAt = (at: number) => {
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at)));
        press("Shift-Enter");
      };
      pressAt(4);
      pressAt(second);
      const blocks: string[] = [];
      view.state.doc.forEach((block) => void blocks.push(block.textBetween(0, block.content.size)));
      expect(blocks).toEqual(want);
      expect(view.state.selection.from).toBe(caret);
    });
  });
}
