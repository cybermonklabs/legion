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

test("Shift+Tab restarts an adopted ordered list and one undo restores the document", async () => {
  const markdown = "- First item\n\n  7. Before\n  8. Lift me\n  9. Stay nested\n\n- Last item\n";
  await withMarksEditor(
    "",
    ({ handle, press, view }) => {
      handle.setMarkdown(markdown);
      let caret = 0;
      view.state.doc.descendants((node, pos) => {
        if (node.isText && node.text?.includes("Lift me"))
          caret = pos + node.text.indexOf("Lift me") + 3;
      });
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, caret)));
      view.dom.focus();
      const before = view.state.doc.toJSON();
      const Keyboard = view.dom.ownerDocument.defaultView?.KeyboardEvent;
      if (Keyboard === undefined) throw new Error("No editor keyboard event constructor");
      const event = new Keyboard("keydown", { cancelable: true, key: "Tab", shiftKey: true });
      view.someProp("handleKeyDown", (handler) => handler(view, event));

      const list = view.state.doc.firstChild;
      expect(list?.type.name).toBe("bullet_list");
      expect(list?.childCount).toBe(3);
      expect(list?.firstChild?.firstChild?.textContent).toBe("First item");
      const original = list?.firstChild?.lastChild;
      expect(original?.type.name).toBe("ordered_list");
      expect(original?.attrs.order).toBe(7);
      expect(original?.textContent).toBe("Before");
      const lifted = list?.child(1);
      expect(lifted?.firstChild?.textContent).toBe("Lift me");
      const adopted = lifted?.lastChild;
      expect(adopted?.type.name).toBe("ordered_list");
      expect(adopted?.attrs.order).toBe(1);
      expect(adopted?.textContent).toBe("Stay nested");
      expect(list?.lastChild?.textContent).toBe("Last item");
      expect(view.state.selection.$anchor.parent.textContent).toBe("Lift me");
      expect(view.state.selection.$anchor.parentOffset).toBe(3);
      expect(view.state.selection.empty).toBe(true);

      press("Mod-z");
      expect(view.state.doc.toJSON()).toEqual(before);
      expect(view.state.selection.from).toBe(caret);
      expect(view.state.selection.empty).toBe(true);
    },
    { proofMarks: false }
  );
});
