import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";

import { createHeadlessProof } from "../src/lib-headless";
import { withMarksEditor } from "./marks-editor";

for (const [markdown, emptyMarker] of [
  ["- Before\n- Target\n", /Target\n[-*+][ \t]*\n?$/],
  ["9. Before\n10. Target\n", /Target\n\d+\.[ \t]*\n?$/],
  // Native Enter creates a plain empty list item after a task.
  ["- [ ] Before\n- [ ] Target\n", /Target\n[-*+][ \t]*\n?$/],
] as const) {
  test(`an empty item survives serialization: ${JSON.stringify(markdown)}`, async () => {
    await withMarksEditor(
      markdown,
      async ({ handle, press, view }) => {
        let caret = 0;
        view.state.doc.descendants((node, pos) => {
          if (node.isText && node.text?.includes("Target"))
            caret = pos + node.text.indexOf("Target") + "Target".length;
        });
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, caret)));
        view.dom.focus();
        press("Enter");
        const saved = handle.getMarkdown();
        expect(saved).toMatch(emptyMarker);
        expect(saved).not.toContain("<br");
        const engine = await createHeadlessProof();
        const reopened = engine.parseMarkdown(saved);
        const list = reopened.firstChild;
        expect(list?.type.name).toMatch(/^(bullet|ordered)_list$/);
        expect(list?.lastChild?.firstChild?.content.size).toBe(0);
        expect(list?.lastChild?.textContent).toBe("");
        expect(engine.serializeMarkdown(reopened)).not.toContain("<br");
      },
      { proofMarks: false }
    );
  });
}

// A tight list writes an item's words and its sublist on consecutive lines. CommonMark lets no empty
// item interrupt a paragraph, so a nested empty item's bare marker there would read back as more of
// the parent's words, or under `-` as a setext underline that makes them a heading.
// A task's empty item writes no box, so it is a bare marker too.
for (const markdown of ["- Parent\n", "* Parent\n", "1. Parent\n", "- [ ] Parent\n"]) {
  test(`a nested empty item survives serialization: ${JSON.stringify(markdown)}`, async () => {
    const engine = await createHeadlessProof();
    const expectNestedEmptyItem = (saved: string) => {
      expect(saved).not.toContain("<br");
      const reopened = engine.parseMarkdown(saved);
      expect(reopened.childCount).toBe(1);
      expect(reopened.firstChild?.type.name).toMatch(/^(bullet|ordered)_list$/);
      expect(reopened.firstChild?.childCount).toBe(1);
      const parent = reopened.firstChild?.firstChild;
      expect(parent?.childCount).toBe(2);
      expect(parent?.firstChild?.type.name).toBe("paragraph");
      expect(parent?.firstChild?.textContent).toBe("Parent");
      const sublist = parent?.lastChild;
      expect(sublist?.type.name).toMatch(/^(bullet|ordered)_list$/);
      expect(sublist?.childCount).toBe(1);
      expect(sublist?.firstChild?.textContent).toBe("");
    };
    await withMarksEditor(
      markdown,
      ({ handle, press, view }) => {
        let caret = 0;
        view.state.doc.descendants((node, pos) => {
          if (node.isText && node.text === "Parent") caret = pos + node.text.length;
        });
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, caret)));
        view.dom.focus();
        press("Enter");
        const Keyboard = view.dom.ownerDocument.defaultView?.KeyboardEvent;
        if (Keyboard === undefined) throw new Error("No editor keyboard event constructor");
        const tab = new Keyboard("keydown", { cancelable: true, key: "Tab" });
        view.someProp("handleKeyDown", (handler) => handler(view, tab));
        // The live editor's writer, then the headless engine's.
        expectNestedEmptyItem(handle.getMarkdown());
        const doc = engine.schema.nodeFromJSON(view.state.doc.toJSON());
        expectNestedEmptyItem(engine.serializeMarkdown(doc));
      },
      { proofMarks: false }
    );
  });
}

test("a sublist that opens with words stays on the line after its parent's words", async () => {
  const engine = await createHeadlessProof();
  const saved = engine.serializeMarkdown(engine.parseMarkdown("- Parent\n  - Child\n"));
  expect(saved).toMatch(/^[-*+] Parent\n[ \t]+[-*+] Child\n$/);
});

test("authored HTML inside a list is not stripped by the empty-item serializer", async () => {
  await withMarksEditor("- Authored <br /> text\n- Target\n", ({ handle }) => {
    expect(handle.getMarkdown()).toContain("Authored <br /> text");
  });
});

test("an intentional empty paragraph outside a list keeps the preset's preserved line", async () => {
  await withMarksEditor("After\n", ({ handle, view }) => {
    view.dispatch(view.state.tr.insert(0, view.state.schema.nodes.paragraph.create()));
    expect(handle.getMarkdown()).toMatch(/^<br \/>/);
  });
});
