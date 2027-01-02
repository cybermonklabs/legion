import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as Y from "yjs";
import { blockIdOf, mintBlockId } from "../src/editor/schema/block-ids";
import { OUTLINE_HIDDEN_ATTR } from "../src/fold-anchor";
import { attachReaderFolds, revealFoldsAt, toggleFold } from "../src/outliner-folds";
import { serverBlockSchema } from "./block-schema-fixture";
import { press, withMarksEditor } from "./marks-editor";
import { withTwoEditors } from "./two-editors";

function savedFolds(...ids: string[]) {
  const held = new Set(ids);
  const writes: { folded: readonly string[]; opened: readonly string[] }[] = [];
  const store = {
    read: () => new Set(held),
    keep(folded: readonly string[], opened: readonly string[]) {
      writes.push({ folded, opened });
      for (const id of folded) held.add(id);
      for (const id of opened) held.delete(id);
    },
  };
  return { store, writes };
}

function idOf(view: EditorView, index: number): string {
  const id = blockIdOf(view.state.doc.child(index));
  if (!id) throw new Error(`Missing block ID at index ${index}`);
  return id;
}

function pressFold(view: EditorView): boolean {
  const mac = navigator.userAgent.includes("Mac");
  view.focus();
  return press(view, "f", { code: "KeyF", altKey: true, ctrlKey: !mac, metaKey: mac });
}

for (const open of ["address reveal", "caret entry", "peer edit"] as const) {
  test(`${open} opens a fold for this visit and keeps the saved fold`, async () => {
    await withTwoEditors("# Orchard\n\nShade\n\n# Shore\n", ({ alice, bob, sync }) => {
      const id = idOf(alice, 0);
      const { store, writes } = savedFolds();
      attachReaderFolds(alice, store, store.read());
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
      expect(writes).toEqual([{ folded: [id], opened: [] }]);
      expect([...store.read()]).toEqual([id]);

      alice.dispatch(alice.state.tr.setSelection(TextSelection.create(alice.state.doc, 1)));
      expect(toggleFold(alice, 0)).toBe(true);
      expect(toggleFold(alice, 0)).toBe(true);
      expect(writes.at(-1)).toEqual({ folded: [], opened: [id] });
      expect([...store.read()]).toEqual([]);
    });
  });
}

test("a split list item does not carry its saved fold to the new parent", async () => {
  const { store } = savedFolds();
  const options = { outlineRows: true, outlineFoldStore: store };
  await withMarksEditor(
    "- Parent words\n  - Child words\n",
    async ({ view, ydoc }) => {
      const id = blockIdOf(view.state.doc.child(0).child(0));
      if (id === null) throw new Error("Missing block ID on the original list item");
      expect(toggleFold(view, 1)).toBe(true);
      expect([...store.read()]).toEqual([id]);
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 3)));
      expect(press(view, "Enter", {})).toBe(true);
      expect(view.state.doc.child(0).childCount).toBe(2);
      expect(view.state.doc.child(0).child(0).textContent).toBe("");
      expect(view.state.doc.child(0).child(1).textContent).toBe("Parent wordsChild words");

      view.dispatch(view.state.tr.insertText("New", 3));
      const next = view.state.doc.child(0).child(0).nodeSize + 3;
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, next)));
      view.focus();
      expect(press(view, "Tab", {})).toBe(true);
      expect(view.state.doc.child(0).childCount).toBe(1);
      expect(view.state.doc.child(0).child(0).textContent).toBe("NewParent wordsChild words");
      await withMarksEditor(
        ydoc,
        ({ view: reopened }) => {
          const parent = reopened.dom.querySelector(`[data-block-id="${id}"]`);
          expect(parent?.hasAttribute("data-outline-folded")).toBe(true);
          expect(parent?.querySelector(`[${OUTLINE_HIDDEN_ATTR}]`)?.textContent).toBe(
            "Child words"
          );
          expect([...store.read()]).toEqual([id]);
        },
        options
      );
    },
    options
  );
});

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

test("a saved first host folds before first paint and later batches resolve pending IDs", async () => {
  const first = headingFirstHost;
  const middle = Array.from({ length: 6 }, (_, index) => `Prefix ${index + 1}`);
  const markdown = [first, ...middle, "# Border", "Border body", "# Later", "Later body"].join(
    "\n\n"
  );
  const options = { blockSchema: serverBlockSchema, outlineRows: true };
  await withMarksEditor(
    markdown,
    async ({ view, ydoc }) => {
      expect(view.state.doc.child(0).firstChild?.type.name).toBe("heading");
      const firstId = idOf(view, 0);
      const borderId = idOf(view, 7);
      const laterId = idOf(view, 9);
      const { store, writes } = savedFolds(firstId, borderId, laterId, "missing");
      let building: EditorView | undefined;
      let sawFirstBatch = false;
      await withMarksEditor(
        ydoc,
        ({ view: reopened }) => {
          expect(sawFirstBatch).toBe(true);
          expect(
            [...reopened.dom.querySelectorAll("[data-outline-folded]")].map((node) =>
              node.getAttribute("data-block-id")
            )
          ).toEqual([firstId, borderId, laterId]);
          expect([...store.read()]).toEqual([firstId, borderId, laterId, "missing"]);
          expect(writes).toEqual([]);
        },
        {
          ...options,
          outlineFoldStore: store,
          beforeBuild(view) {
            building = view;
          },
          async betweenBatches(batchesDone) {
            if (batchesDone !== 1) return;
            if (!building) throw new Error("Missing view during construction");
            expect(building.state.doc.childCount).toBe(8);
            expect(building.dom.querySelector("section")?.hasAttribute("data-outline-folded")).toBe(
              true
            );
            expect(
              building.dom.closest<HTMLElement>(".proof-editor")?.style.getPropertyValue("display")
            ).toBe("");
            expect(building.state.selection).toBeInstanceOf(TextSelection);
            expect(building.state.selection.$from.parent.textContent).toBe("Prefix 1");
            expect([...store.read()]).toEqual([firstId, borderId, laterId, "missing"]);
            sawFirstBatch = true;
          },
        }
      );
    },
    options
  );
});

for (const writer of ["local", "peer"] as const) {
  test(`a ${writer} edit that gives a pending heading a body restores its fold`, async () => {
    const prefix = Array.from({ length: 6 }, (_, index) => `Prefix ${index + 1}`);
    const markdown = [...prefix, "# Saved", "# Boundary", "Last body"].join("\n\n");
    await withMarksEditor(markdown, async ({ view, ydoc }) => {
      const saved = idOf(view, 6);
      const { store, writes } = savedFolds(saved);
      let building: EditorView | undefined;
      let observed = false;
      await withMarksEditor(
        ydoc,
        () => {
          expect(observed).toBe(true);
          expect([...store.read()]).toEqual([saved]);
          expect(writes).toEqual([]);
        },
        {
          outlineRows: true,
          outlineFoldStore: store,
          beforeBuild(view) {
            building = view;
          },
          async betweenBatches(batchesDone) {
            if (batchesDone !== 1) return;
            if (!building) throw new Error("Missing view during construction");
            expect(building.state.doc.childCount).toBe(8);
            const heading = building.dom.querySelector("h1");
            expect(heading?.textContent).toBe("Saved");
            expect(heading?.hasAttribute("data-outline-folded")).toBe(false);
            if (writer === "local") {
              const { doc, schema, tr } = building.state;
              const body = schema.nodes.paragraph.create(null, schema.text("New body"));
              building.dispatch(tr.insert(doc.resolve(0).posAtIndex(7), body));
            } else {
              const peer = new Y.Doc();
              try {
                Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
                const body = new Y.XmlElement("paragraph");
                body.setAttribute("blockId", mintBlockId());
                body.insert(0, [new Y.XmlText("New body")]);
                peer.getXmlFragment("prosemirror").insert(7, [body]);
                Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
              } finally {
                peer.destroy();
              }
            }
            const hidden = building.dom.querySelector(`[${OUTLINE_HIDDEN_ATTR}]`);
            expect(hidden?.textContent).toBe("New body");
            observed = true;
          },
        }
      );
    });
  });
}
