import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";

import { withMarksEditor } from "./marks-editor";

for (const markdown of [
  "9. Parent\n   1. Child\n10. Target\n",
  "- Parent\n  - Child\n- Target\n",
  "- [ ] Parent\n  - [x] Child\n- [ ] Target\n",
]) {
  test(`one undo restores an imported list after each list key: ${JSON.stringify(markdown)}`, async () => {
    await withMarksEditor(
      "",
      ({ handle, press, view }) => {
        // Priority descriptions import their Markdown into an already constructed empty editor.
        handle.setMarkdown(markdown);
        let caret = 0;
        view.state.doc.descendants((node, pos) => {
          if (node.isText && node.text?.includes("Target"))
            caret = pos + node.text.indexOf("Target") + 3;
        });
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, caret)));
        view.dom.focus();
        const before = view.state.doc.toJSON();
        const Keyboard = view.dom.ownerDocument.defaultView?.KeyboardEvent;
        if (Keyboard === undefined) throw new Error("No editor keyboard event constructor");
        const key = (shiftKey: boolean) => {
          const event = new Keyboard("keydown", { cancelable: true, key: "Tab", shiftKey });
          view.someProp("handleKeyDown", (handler) => handler(view, event));
        };
        key(false);
        const nested = view.state.doc.toJSON();
        expect(nested).not.toEqual(before);
        key(true);
        expect(view.state.doc.toJSON()).toEqual(before);
        press("Mod-z");
        expect(view.state.doc.toJSON()).toEqual(nested);
        press("Mod-z");
        expect(view.state.doc.toJSON()).toEqual(before);
      },
      { proofMarks: false }
    );
  });
}
