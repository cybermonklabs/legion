import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import { press, withMarksEditor } from "./marks-editor";

const MARKDOWN = "Read [this link](https://example.com/a) today.";

test("middle button press and release on a link are prevented before a browser can paste", async () => {
  await withMarksEditor(
    MARKDOWN,
    ({ view }) => {
      const link = view.dom.querySelector("a");
      if (link === null) throw new Error("the fixture drew no link");
      for (const type of ["mousedown", "mouseup"] as const) {
        const event = new window.MouseEvent(type, { bubbles: true, button: 1, cancelable: true });
        link.dispatchEvent(event);
        expect(event.defaultPrevented, type).toBe(true);
      }
    },
    { openLink: () => {} }
  );
});

test("Alt+Enter opens the caret's link once and leaves the editor text alone", async () => {
  const destinations: string[] = [];
  await withMarksEditor(
    MARKDOWN,
    ({ handle, view }) => {
      const before = handle.getMarkdown();
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 9)));
      expect(press(view, "Enter", { altKey: true })).toBe(true);
      expect(press(view, "Enter", { altKey: true, repeat: true })).toBe(true);
      expect(destinations).toEqual(["https://example.com/a"]);
      expect(handle.getMarkdown()).toBe(before);
    },
    { openLink: (target) => void destinations.push(target) }
  );
});
