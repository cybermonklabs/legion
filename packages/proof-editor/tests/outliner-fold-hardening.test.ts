import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { OUTLINE_HIDDEN_ATTR } from "../src/fold-anchor";
import { revealFoldsAt, toggleFold } from "../src/outliner-folds";
import { serverBlockSchema } from "./block-schema-fixture";
import { press, withMarksEditor } from "./marks-editor";
import { withTwoEditors } from "./two-editors";

function pressFold(view: EditorView): boolean {
  const mac = navigator.userAgent.includes("Mac");
  view.focus();
  return press(view, "f", { code: "KeyF", altKey: true, ctrlKey: !mac, metaKey: mac });
}

for (const open of ["address reveal", "caret entry", "peer edit"] as const) {
  test(`${open} reveals the folded section during the visit`, async () => {
    await withTwoEditors("# Orchard\n\nShade\n\n# Shore\n", ({ alice, bob, sync }) => {
      expect(toggleFold(alice, 0)).toBe(true);
      const shade = alice.dom.querySelector("p");
      if (!shade) throw new Error("Missing Shade paragraph");
      expect(shade.hasAttribute(OUTLINE_HIDDEN_ATTR)).toBe(true);

      if (open === "address reveal") revealFoldsAt(alice, shade);
      if (open === "caret entry") {
        const inside = alice.state.doc.child(0).nodeSize + 2;
        alice.dispatch(alice.state.tr.setSelection(TextSelection.create(alice.state.doc, inside)));
      }
      if (open === "peer edit") {
        const { schema, doc } = bob.state;
        const added = schema.nodes.paragraph.create(null, schema.text("New shade"));
        bob.dispatch(bob.state.tr.insert(doc.child(0).nodeSize, added));
        sync();
        expect(alice.state.doc.child(1).textContent).toBe("New shade");
      }

      expect(alice.dom.querySelector(`[${OUTLINE_HIDDEN_ATTR}]`)).toBeNull();
    });
  });
}

test("the fold key on a list continuation folds the containing item", async () => {
  await withMarksEditor("- Parent\n\n  Continuation\n\n  - Child\n\nEnd\n", ({ view }) => {
    const continuation = view.state.doc.child(0).child(0).child(1);
    expect(continuation.textContent).toBe("Continuation");
    const parent = view.state.doc.child(0).child(0).child(0);
    const caret = 3 + parent.nodeSize;
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, caret)));
    expect(view.state.selection.$from.parent.textContent).toBe("Continuation");
    expect(pressFold(view)).toBe(true);
    expect(
      [...view.dom.querySelectorAll(`[${OUTLINE_HIDDEN_ATTR}]`)].map((node) => node.textContent)
    ).toEqual(["Continuation", "Child"]);
  });
});

test("the outline fold key treats a quote as a single row", async () => {
  const markdown = "> # Quoted heading\n>\n> Quoted body\n\nOutside";
  for (const outlineRows of [true, false]) {
    await withMarksEditor(
      markdown,
      ({ view }) => {
        view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 3)));
        expect(view.state.selection.$from.parent.textContent).toBe("Quoted heading");
        expect(pressFold(view)).toBe(!outlineRows);
        expect(
          view.dom.querySelector(`blockquote [${OUTLINE_HIDDEN_ATTR}]`)?.textContent ?? null
        ).toBe(outlineRows ? null : "Quoted body");
      },
      { outlineRows }
    );
  }
});

const headingFirstHost = ":::callout\n# First child\n\nHidden by host\n:::";

test("folding the only host from its heading leaves a caret outside it", async () => {
  await withMarksEditor(
    headingFirstHost,
    ({ view }) => {
      const { doc } = view.state;
      view.dispatch(view.state.tr.setSelection(TextSelection.create(doc, 3)));
      expect(view.state.selection.$from.parent.textContent).toBe("First child");
      expect(toggleFold(view, 0, { endOfRow: true })).toBe(true);
      expect(view.dom.querySelector("section")?.hasAttribute("data-outline-folded")).toBe(true);
      expect(view.state.selection.empty).toBe(true);
      expect(view.state.selection.from).toBe(doc.content.size);
      view.focus();
      press(view, "Delete", {});
      expect(view.state.doc.eq(doc)).toBe(true);
    },
    { blockSchema: serverBlockSchema, outlineRows: true }
  );
});
