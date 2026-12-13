import { expect, spyOn, test } from "bun:test";
import type { Node } from "@milkdown/kit/prose/model";
import {
  AllSelection,
  EditorState,
  NodeSelection,
  Plugin,
  TextSelection,
} from "@milkdown/kit/prose/state";
import type { Decoration, EditorView } from "@milkdown/kit/prose/view";
import type { Window as HappyDomWindow } from "happy-dom";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import {
  prosemirrorToYXmlFragment,
  yDocToProsemirrorJSON,
  ySyncPluginKey,
  yUndoPluginKey,
} from "y-prosemirror";
import * as Y from "yjs";
import { OUTLINE_HIDDEN_ATTR } from "../src/fold-anchor";
import { constructProofEditor } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless";
import { linkAddress } from "../src/link-box";
import { dropAfter } from "../src/outliner-controls";
import {
  coordsOutsideFolds,
  foldAtSelection,
  foldRange,
  outlineFoldsKey,
  toggleFold,
} from "../src/outliner-folds";
import {
  moveOutlineRange,
  moveSelectedOutline,
  type OutlineNode,
  outlineMoveKey,
  selectedOutlineNodes,
} from "../src/outliner-structure";
import { endOfTask } from "../src/progressive-build";
import { dispatchAsOwnUndoStep, EditorUndoManager } from "../src/shared-undo";
import { serverBlockSchema } from "./block-schema-fixture";
import { withDomWindow } from "./dom-window";
import { press, withMarksEditor } from "./marks-editor";
import { pastePlainText, withDomGlobals, withHTMLElementGlobal } from "./paste";
import { everyBlockText, paragraphs } from "./progressive-build-fixture";
import { withTwoEditors } from "./two-editors";

function paragraph(doc: Node, text: string): { node: Node; pos: number } {
  let result: { node: Node; pos: number } | undefined;
  doc.descendants((node, pos) => {
    if (node.isTextblock && node.textContent === text) result = { node, pos };
  });
  if (!result) throw new Error(`Missing text block ${JSON.stringify(text)}`);
  return result;
}

/** The list item whose first paragraph reads `text`. */
function listItem(doc: Node, text: string): OutlineNode {
  const $pos = doc.resolve(paragraph(doc, text).pos);
  if ($pos.parent.type.name !== "list_item" || $pos.index() !== 0)
    throw new Error(`Missing list item ${JSON.stringify(text)}`);
  return { node: $pos.parent, pos: $pos.before() };
}

/** Select from the start of the text block reading `text` to the end of the one reading `last`. */
function select(view: EditorView, text: string, last = text): void {
  const block = paragraph(view.state.doc, text);
  const end = paragraph(view.state.doc, last);
  view.dispatch(
    view.state.tr.setSelection(
      TextSelection.create(view.state.doc, block.pos + 1, end.pos + 1 + last.length)
    )
  );
  view.focus();
}

test("a reversed selection moves every touched paragraph and heading and keeps its offsets and IDs", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  const doc = parseMarkdown("Before\n\n## Heading\n\nMiddle\n\n## After\n");
  const heading = paragraph(doc, "Heading");
  const middle = paragraph(doc, "Middle");
  const state = EditorState.create({
    doc,
    selection: TextSelection.create(doc, middle.pos + 4, heading.pos + 3),
  });
  const tr = moveSelectedOutline(state, 1);
  expect(tr).toBeDefined();
  if (!tr) throw new Error("Move declined");
  const moved = state.apply(tr);
  expect(
    Array.from({ length: moved.doc.childCount }, (_, index) => moved.doc.child(index).textContent)
  ).toEqual(["Before", "After", "Heading", "Middle"]);
  expect(moved.doc.child(2).toJSON()).toEqual(heading.node.toJSON());
  expect(moved.doc.child(3).toJSON()).toEqual(middle.node.toJSON());
  expect(moved.selection.$anchor.parent.textContent).toBe("Middle");
  expect(moved.selection.$anchor.parentOffset).toBe(3);
  expect(moved.selection.$head.parent.textContent).toBe("Heading");
  expect(moved.selection.$head.parentOffset).toBe(2);
  moved.doc.check();
});

test("moving nested sibling items carries their descendants without moving the outer list", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  const doc = parseMarkdown("- Parent\n  - First\n  - Second\n    - Child\n  - Third\n- Outside\n");
  const second = paragraph(doc, "Second");
  const state = EditorState.create({ doc, selection: TextSelection.create(doc, second.pos + 4) });
  const item = selectedOutlineNodes(state)[0];
  expect(item.node.type.name).toBe("list_item");
  expect(item.node.textContent).toBe("SecondChild");
  const tr = moveSelectedOutline(state, -1);
  if (!tr) throw new Error("Move declined");
  const moved = state.apply(tr);
  const children = moved.doc.child(0).child(0).child(1);
  expect(children.child(0).toJSON()).toEqual(item.node.toJSON());
  expect(children.child(1).textContent).toBe("First");
  expect(children.child(2).textContent).toBe("Third");
  expect(moved.doc.child(0).child(1).textContent).toBe("Outside");
  expect(moved.selection.$from.parent.textContent).toBe("Second");
  expect(moved.selection.$from.parentOffset).toBe(3);
  moved.doc.check();
});

test("first and last list-item boundary moves are no-ops", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  const doc = parseMarkdown("4. First\n5. Last\n");
  for (const [text, direction] of [
    ["First", -1],
    ["Last", 1],
  ] as const) {
    const at = paragraph(doc, text).pos + 1;
    const state = EditorState.create({ doc, selection: TextSelection.create(doc, at) });
    expect(moveSelectedOutline(state, direction)).toBeUndefined();
  }
});

test("the shared drop command removes an emptied source list and preserves its moved subtree", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  const doc = parseMarkdown("- Only\n  - Descendant\n\nBetween\n\n1. Target\n2. End\n");
  const source = listItem(doc, "Only");
  const target = listItem(doc, "Target");
  const tr = EditorState.create({ doc }).tr;
  expect(moveOutlineRange(tr, source.pos, source.pos + source.node.nodeSize, target.pos)).toBe(
    true
  );
  expect(tr.doc.childCount).toBe(2);
  expect(tr.doc.child(0).textContent).toBe("Between");
  expect(tr.doc.child(1).type.name).toBe("ordered_list");
  expect(tr.doc.child(1).child(0).toJSON()).toEqual(source.node.toJSON());
  tr.doc.check();
});

test("tables and immutable typed-block contents are not outer paragraphs or move handles", async () => {
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const doc = parseMarkdown(
    "| Cell |\n| --- |\n| Value |\n\n:::ask{#decision}\nQuestion?\n\n- Option\n:::\n"
  );
  for (const text of ["Cell", "Value", "Question?", "Option"]) {
    const at = paragraph(doc, text).pos + 1;
    const state = EditorState.create({ doc, selection: TextSelection.create(doc, at) });
    expect(selectedOutlineNodes(state)).toEqual([]);
    expect(moveSelectedOutline(state, -1)).toBeUndefined();
  }
});

test("a drop refuses a subtree that exceeds the document nesting limit", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  const ancestors = Array.from(
    { length: 50 },
    (_, index) => `${"  ".repeat(index)}- Level ${index}\n`
  ).join("");
  const doc = parseMarkdown(`${ancestors}\n- Source\n  - Child\n`);
  const source = listItem(doc, "Source");
  const target = listItem(doc, "Level 49");
  const tr = EditorState.create({ doc }).tr;
  expect(moveOutlineRange(tr, source.pos, source.pos + source.node.nodeSize, target.pos)).toBe(
    false
  );
  expect(tr.doc).toBe(doc);
});

test("a range move refuses an empty or reversed range and leaves its transaction unchanged", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  const doc = parseMarkdown("First\n\nSecond\n\nThird\n");
  const second = paragraph(doc, "Second");
  const third = paragraph(doc, "Third");
  for (const [from, to] of [
    [second.pos, second.pos],
    [third.pos + third.node.nodeSize, second.pos],
  ]) {
    const tr = EditorState.create({ doc }).tr;
    expect(moveOutlineRange(tr, from, to, 0)).toBe(false);
    expect(tr.steps).toHaveLength(0);
    expect(tr.doc).toBe(doc);
    expect(tr.getMeta(outlineMoveKey)).toBeUndefined();
  }
});

test("folds write no Yjs update or undo step, map across edits, and reveal around a caret", async () => {
  await withMarksEditor(
    "# First\n\nHidden\n\n## Child\n\nChild body\n\n# Last\n\nVisible\n",
    ({ view, ydoc, depths }) => {
      const heading = paragraph(view.state.doc, "First");
      const before = Y.encodeStateAsUpdate(ydoc);
      const history = depths();
      expect(toggleFold(view, heading.pos)).toBe(true);
      expect(Y.encodeStateAsUpdate(ydoc)).toEqual(before);
      expect(depths()).toEqual(history);
      expect(view.dom.querySelectorAll('[hidden="until-found"]')).toHaveLength(3);
      expect(foldRange(view.state.doc, heading.pos)?.to).toBe(
        paragraph(view.state.doc, "Last").pos
      );
      const visible = paragraph(view.state.doc, "Visible");
      view.dispatch(view.state.tr.insertText("!", visible.pos + 1));
      expect(outlineFoldsKey.getState(view.state)?.folds.has(heading.pos)).toBe(true);
      select(view, "Hidden");
      const hidden = paragraph(view.state.doc, "Hidden");
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, hidden.pos + 2))
      );
      expect(outlineFoldsKey.getState(view.state)?.folds.size).toBe(0);
      expect(view.dom.querySelectorAll('[hidden="until-found"]')).toHaveLength(0);
    }
  );
});

// A list item's fold hides only blocks below the top level. With the fold set the document's
// only decorations, its unfold leaves the view an empty set to compare with that fold set, and
// the view draws the item again only where the two compare unequal.
for (const [place, seed] of [
  ["alone in its document", "- Parent\n  - Child\n"],
  ["with a sibling item", "- Parent\n  - Child\n- Sibling\n"],
] as const) {
  test(`unfolding a list item ${place} shows its child list at once, with no other change to draw it`, async () => {
    await withMarksEditor(seed, ({ view }) => {
      const parent = listItem(view.state.doc, "Parent").pos;
      const childList = () => {
        const list = view.dom.querySelector("li ul");
        if (!list) throw new Error("Missing child list");
        return list;
      };
      expect(toggleFold(view, parent)).toBe(true);
      expect(childList().getAttribute("hidden")).toBe("until-found");
      expect(toggleFold(view, parent)).toBe(true);
      expect(outlineFoldsKey.getState(view.state)?.folds.size).toBe(0);
      expect(childList().hasAttribute("hidden")).toBe(false);
    });
  });
}

test("a synthetic beforematch reveals all containing folds without changing document state", async () => {
  await withMarksEditor(
    "# Heading\n\n- Parent\n  - Needle\n\n# End\n",
    ({ view, ydoc, depths }) => {
      toggleFold(view, listItem(view.state.doc, "Parent").pos);
      expect(view.dom.querySelector("ul")?.hasAttribute("hidden")).toBe(false);
      expect(view.dom.querySelector("li")?.hasAttribute("hidden")).toBe(false);
      expect(view.dom.querySelector("li ul")?.getAttribute("hidden")).toBe("until-found");
      toggleFold(view, paragraph(view.state.doc, "Heading").pos);
      expect(outlineFoldsKey.getState(view.state)?.folds.size).toBe(2);
      const before = Y.encodeStateAsUpdate(ydoc);
      const history = depths();
      const target = view.dom.querySelector("li ul");
      if (!target) throw new Error("Missing folded list");
      const event = new window.Event("beforematch", { bubbles: true });
      target.dispatchEvent(event);
      expect(outlineFoldsKey.getState(view.state)?.folds.size).toBe(0);
      expect(Y.encodeStateAsUpdate(ydoc)).toEqual(before);
      expect(depths()).toEqual(history);
    }
  );
});

for (const nested of [false, true]) {
  for (const target of ["mark", "block"] as const) {
    test(`focus${target === "mark" ? "Mark" : "Block"} opens ${nested ? "a section and its folded list item" : "a folded section"} and keeps ${nested ? "them" : "it"} open after its pulse`, async () => {
      await withMarksEditor(
        nested
          ? "# Heading\n\n- Parent\n  - Target words\n\n# Next\n\nVisible\n"
          : "# Heading\n\nTarget words\n\n# Next\n\nVisible\n",
        ({ handle, view, ydoc, depths }) => {
          const block = paragraph(view.state.doc, "Target words");
          const blockId = block.node.attrs.blockId;
          if (typeof blockId !== "string") throw new Error("the target block has no ID");
          const mark = comment(view, "Target words", "bob", "", {
            from: block.pos + 1,
            to: block.pos + 1 + block.node.content.size,
          });
          if (nested) expect(toggleFold(view, listItem(view.state.doc, "Parent").pos)).toBe(true);
          expect(toggleFold(view, paragraph(view.state.doc, "Heading").pos)).toBe(true);
          expect(outlineFoldsKey.getState(view.state)?.folds.size).toBe(nested ? 2 : 1);
          const element =
            target === "mark"
              ? view.dom.querySelector<HTMLElement>(`[data-id="${mark.id}"]`)
              : view.dom.querySelector<HTMLElement>(`[data-block-id="${blockId}"]`);
          if (element === null) throw new Error("the target element is not drawn");
          expect(element.closest(`[${OUTLINE_HIDDEN_ATTR}]`)).not.toBeNull();
          const before = Y.encodeStateAsUpdate(ydoc);
          const history = depths();
          const scroll = spyOn(element, "scrollIntoView").mockImplementation(() => {
            expect(element.closest(`[${OUTLINE_HIDDEN_ATTR}]`) === null).toBe(true);
          });
          const posAtDOM = spyOn(view, "posAtDOM");
          const pulseEnds: (() => void)[] = [];
          const timer = spyOn(window, "setTimeout").mockImplementation(((callback: () => void) => {
            pulseEnds.push(callback);
            return 0;
          }) as typeof window.setTimeout);
          try {
            for (let pulse = 0; pulse < 2; pulse++) {
              if (target === "mark") handle.focusMark(mark.id);
              else handle.focusBlock(blockId);
              expect(scroll).toHaveBeenCalledTimes(pulse + 1);
              expect(outlineFoldsKey.getState(view.state)?.folds.size).toBe(0);
              expect(view.dom.querySelector(`[${OUTLINE_HIDDEN_ATTR}]`)).toBeNull();
              expect(pulseEnds).toHaveLength(pulse + 1);
              pulseEnds[pulse]?.();
            }
            // Neither ending the pulse nor selecting the now-visible card closes its folds.
            expect(outlineFoldsKey.getState(view.state)?.folds.size).toBe(0);
            expect(view.dom.querySelector(`[${OUTLINE_HIDDEN_ATTR}]`)).toBeNull();
            expect(Y.encodeStateAsUpdate(ydoc)).toEqual(before);
            expect(depths()).toEqual(history);
            expect(posAtDOM).toHaveBeenCalledTimes(1);
          } finally {
            timer.mockRestore();
            scroll.mockRestore();
            posAtDOM.mockRestore();
          }
        }
      );
    });
  }
}

// A host focuses its target again each time the drawing around it grows, with `reveal: false`
// (Dispatch's `refocusWhenSettled`). A reader who folds the target again after the first focus
// opened its fold - in a read-only document, where that click moves neither the focus nor the
// selection and so ends no such watch - keeps the fold: the refocus scrolls to it and pulses.
for (const target of ["mark", "block"] as const) {
  test(`focus${target === "mark" ? "Mark" : "Block"} with reveal false keeps a fold the reader closed again after the first focus, and scrolls to that fold`, async () => {
    await withMarksEditor(
      "# Heading\n\n- Parent\n  - Target words\n\n# Next\n\nVisible\n",
      ({ handle, view }) => {
        const block = paragraph(view.state.doc, "Target words");
        const blockId = block.node.attrs.blockId;
        if (typeof blockId !== "string") throw new Error("the target block has no ID");
        const mark = comment(view, "Target words", "bob", "", {
          from: block.pos + 1,
          to: block.pos + 1 + block.node.content.size,
        });
        const focus = (options?: { reveal?: boolean }) =>
          target === "mark"
            ? handle.focusMark(mark.id, options)
            : handle.focusBlock(blockId, options);
        const drawn = () => {
          const element =
            target === "mark"
              ? view.dom.querySelector<HTMLElement>(`[data-id="${mark.id}"]`)
              : view.dom.querySelector<HTMLElement>(`[data-block-id="${blockId}"]`);
          if (element === null) throw new Error("the target element is not drawn");
          return element;
        };
        const pulseEnds: (() => void)[] = [];
        const timer = spyOn(window, "setTimeout").mockImplementation(((callback: () => void) => {
          pulseEnds.push(callback);
          return 0;
        }) as typeof window.setTimeout);
        try {
          expect(toggleFold(view, paragraph(view.state.doc, "Heading").pos)).toBe(true);
          const opened = spyOn(drawn(), "scrollIntoView").mockImplementation(() => {});
          focus();
          expect(opened).toHaveBeenCalledTimes(1);
          opened.mockRestore();
          expect(outlineFoldsKey.getState(view.state)?.folds.size).toBe(0);

          // The reader folds the section again.
          expect(toggleFold(view, paragraph(view.state.doc, "Heading").pos)).toBe(true);
          const element = drawn();
          // The first hidden element in document order is the fold's outermost hidden block.
          const fold = view.dom.querySelector<HTMLElement>(`[${OUTLINE_HIDDEN_ATTR}]`);
          if (fold === null) throw new Error("the section is not folded");
          expect(fold.contains(element)).toBe(true);
          expect(fold.parentElement?.closest(`[${OUTLINE_HIDDEN_ATTR}]`)).toBeNull();
          const atElement = spyOn(element, "scrollIntoView").mockImplementation(() => {});
          const atFold = spyOn(fold, "scrollIntoView").mockImplementation(() => {});
          try {
            focus({ reveal: false });
            expect(outlineFoldsKey.getState(view.state)?.folds.size).toBe(1);
            expect(element.closest(`[${OUTLINE_HIDDEN_ATTR}]`)).not.toBeNull();
            expect(atFold.mock.calls).toEqual([[{ behavior: "auto", block: "center" }]]);
            expect(atElement).not.toHaveBeenCalled();
            expect(pulseEnds).toHaveLength(2);
          } finally {
            atElement.mockRestore();
            atFold.mockRestore();
          }
        } finally {
          timer.mockRestore();
        }
      }
    );
  });
}

// happy-dom lays nothing out, so each box is the one stated.
test("a position a fold hides is measured at its hidden block, without coordsAtPos, and a visible one by coordsAtPos", async () => {
  await withMarksEditor("# First\n\nVisible words\n\n# Last\n\nHidden words\n", ({ view }) => {
    expect(toggleFold(view, paragraph(view.state.doc, "Last").pos)).toBe(true);
    const hiddenBlock = paragraph(view.state.doc, "Hidden words");
    const hidden = view.dom.querySelector(`[data-block-id="${hiddenBlock.node.attrs.blockId}"]`);
    if (hidden === null) throw new Error("the hidden block is not drawn");
    expect(hidden.hasAttribute(OUTLINE_HIDDEN_ATTR)).toBe(true);
    const foldBox = { top: 120, bottom: 120, left: 16, right: 640 };
    const hiddenBox = spyOn(hidden, "getBoundingClientRect").mockReturnValue(foldBox as DOMRect);
    const visibleBox = { top: 40, bottom: 60, left: 48, right: 48 };
    const coordsAtPos = spyOn(view, "coordsAtPos").mockReturnValue(visibleBox);
    try {
      expect(coordsOutsideFolds(view, hiddenBlock.pos + 4)).toEqual(foldBox);
      expect(coordsAtPos).not.toHaveBeenCalled();
      const visible = paragraph(view.state.doc, "Visible words").pos + 4;
      expect(coordsOutsideFolds(view, visible)).toEqual(visibleBox);
      expect(coordsAtPos.mock.calls).toEqual([[visible]]);
      expect(hiddenBox).toHaveBeenCalledTimes(1);
    } finally {
      coordsAtPos.mockRestore();
      hiddenBox.mockRestore();
    }
  });
});

/** Records what a fold must keep unmeasured while `run` runs: each `coordsAtPos` of a position
 *  inside a hidden block, and each box read of an element inside a hidden block. The outermost
 *  hidden block is the fold's anchor, which may be measured, and so may a visible position: the
 *  action bar measures a visible selection end with `coordsAtPos`. Each native scroll is recorded
 *  with its target. happy-dom lays out and scrolls nothing. */
function watchFoldReads(
  view: EditorView,
  run: () => void
): { hiddenReads: string[]; scrolled: Element[] } {
  const hidden = `[${OUTLINE_HIDDEN_ATTR}]`;
  const hiddenReads: string[] = [];
  const scrolled: Element[] = [];
  const prototype = window.Element.prototype;
  const bounds = prototype.getBoundingClientRect;
  const rects = prototype.getClientRects;
  const boundsSpy = spyOn(prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.parentElement?.closest(hidden)) {
      hiddenReads.push(`getBoundingClientRect(${this.textContent})`);
    }
    return bounds.call(this);
  });
  const rectsSpy = spyOn(prototype, "getClientRects").mockImplementation(function (this: Element) {
    if (this.parentElement?.closest(hidden))
      hiddenReads.push(`getClientRects(${this.textContent})`);
    return rects.call(this);
  });
  const scroll = spyOn(prototype, "scrollIntoView").mockImplementation(function (this: Element) {
    scrolled.push(this);
  });
  const coords = spyOn(view, "coordsAtPos").mockImplementation((pos) => {
    const { node } = view.domAtPos(pos);
    const element = node.nodeType === 1 ? (node as Element) : node.parentElement;
    if (element?.closest(hidden)) hiddenReads.push(`coordsAtPos(${pos})`);
    return { top: 0, bottom: 0, left: 0, right: 0 };
  });
  try {
    run();
  } finally {
    coords.mockRestore();
    scroll.mockRestore();
    rectsSpy.mockRestore();
    boundsSpy.mockRestore();
  }
  return { hiddenReads, scrolled };
}

for (const kind of ["range", "node"] as const) {
  test(`ProseMirror scrolls a folded ${kind} selection at its outermost fold without reading hidden content or changing shared state`, async () => {
    await withMarksEditor(
      "# Heading\n\n- Parent\n  - Hidden words\n\n# End\n",
      ({ view, ydoc, depths }) => {
        // This range starts on a visible line and ends inside two folds. Neither fold may
        // collapse it to a caret or open merely because a keymap asks to show the selection.
        select(view, "Heading", "Hidden words");
        toggleFold(view, listItem(view.state.doc, "Parent").pos);
        toggleFold(view, paragraph(view.state.doc, "Heading").pos);
        const anchor = view.dom.querySelector("ul");
        if (anchor === null) throw new Error("Missing outer fold anchor");
        expect(anchor.hasAttribute(OUTLINE_HIDDEN_ATTR)).toBe(true);
        expect(view.state.selection.empty).toBe(false);
        if (kind === "node") {
          view.dispatch(
            view.state.tr.setSelection(
              NodeSelection.create(view.state.doc, listItem(view.state.doc, "Parent").pos)
            )
          );
        }
        view.updateState(
          view.state.reconfigure({
            plugins: [
              ...view.state.plugins,
              new Plugin({
                props: {
                  handleKeyDown(editor, event) {
                    if (event.key !== "F8") return false;
                    editor.dispatch(editor.state.tr.scrollIntoView());
                    return true;
                  },
                },
              }),
            ],
          })
        );
        view.focus();
        const before = Y.encodeStateAsUpdate(ydoc);
        const history = depths();
        const folds = outlineFoldsKey.getState(view.state);
        const selection = view.state.selection.toJSON();
        let pressed: boolean | undefined;
        const { hiddenReads, scrolled } = watchFoldReads(view, () => {
          pressed = press(view, "F8", {});
        });
        expect(pressed).toBe(true);
        expect(hiddenReads).toEqual([]);
        expect(scrolled.length).toBe(1);
        expect(scrolled[0] === anchor).toBe(true);
        expect(view.state.selection.toJSON()).toEqual(selection);
        expect(outlineFoldsKey.getState(view.state)).toBe(folds);
        expect(Y.encodeStateAsUpdate(ydoc)).toEqual(before);
        expect(depths()).toEqual(history);
      }
    );
  });
}

test("Tab keeps a range whose head stays folded and reads no hidden content", async () => {
  await withMarksEditor(
    "- Before\n\n- Parent\n  - Hidden words\n\n- After\n",
    ({ view }) => {
      select(view, "Parent", "Hidden words");
      toggleFold(view, listItem(view.state.doc, "Parent").pos);
      const before = view.state.doc;
      let pressed: boolean | undefined;
      const { hiddenReads, scrolled } = watchFoldReads(view, () => {
        pressed = press(view, "Tab", {});
      });
      expect(pressed).toBe(true);
      expect(view.state.doc.eq(before)).toBe(false);
      expect(view.state.selection.empty).toBe(false);
      expect(view.state.selection.$head.parent.textContent).toBe("Hidden words");
      expect(outlineFoldsKey.getState(view.state)?.folds.size).toBe(1);
      expect(hiddenReads).toEqual([]);
      expect(scrolled.length).toBeGreaterThan(0);
      expect(
        scrolled.every(
          (element) =>
            element.hasAttribute(OUTLINE_HIDDEN_ATTR) &&
            element.parentElement?.closest(`[${OUTLINE_HIDDEN_ATTR}]`) == null
        )
      ).toBe(true);
    },
    { undo: "shared" }
  );
});

for (const access of ["comment", "read"] as const) {
  test(`${access} access refuses every new content action and still permits local folds`, async () => {
    await withMarksEditor(
      "# Heading\n\n- [ ] Task\n  - Child\n\nWords\n",
      ({ view, ydoc, depths }) => {
        select(view, "Task");
        const before = Y.encodeStateAsUpdate(ydoc);
        const history = depths();
        for (const [key, held] of [
          ["Enter", { ctrlKey: true }],
          ["ArrowUp", { altKey: true, shiftKey: true }],
          ["k", { ctrlKey: true }],
          ["z", { ctrlKey: true }],
        ] as const)
          press(view, key, held);
        expect(document.querySelector('[role="dialog"][aria-label="Link address"]')).toBeNull();
        toggleFold(view, paragraph(view.state.doc, "Heading").pos);
        expect(outlineFoldsKey.getState(view.state)?.folds.size).toBe(1);
        expect(Y.encodeStateAsUpdate(ydoc)).toEqual(before);
        expect(depths()).toEqual(history);
      },
      { access, undo: "shared" }
    );
  });
}

test("a move is one Yjs undo item distinct from adjacent typing", async () => {
  await withMarksEditor(
    "Before\n\nMove me\n\nAfter\n",
    ({ view, depths }) => {
      const at = paragraph(view.state.doc, "Before").pos + 1;
      view.dispatch(view.state.tr.insertText("typed ", at));
      select(view, "Move me");
      const before = depths().yjs;
      const tr = moveSelectedOutline(view.state, 1);
      if (!tr) throw new Error("Move declined");
      dispatchAsOwnUndoStep(view, tr);
      expect(depths().yjs).toBe(before + 1);
      expect(press(view, "z", { ctrlKey: true })).toBe(true);
      expect(view.state.doc.child(0).textContent).toBe("typed Before");
      expect(view.state.doc.child(1).textContent).toBe("Move me");
      expect(view.state.doc.child(2).textContent).toBe("After");
      expect(press(view, "z", { ctrlKey: true })).toBe(true);
      expect(view.state.doc.child(0).textContent).toBe("Before");
      expect(press(view, "z", { ctrlKey: true, shiftKey: true })).toBe(true);
      expect(view.state.doc.child(0).textContent).toBe("typed Before");
      expect(press(view, "z", { ctrlKey: true, shiftKey: true })).toBe(true);
      expect(view.state.doc.child(2).textContent).toBe("Move me");
    },
    { undo: "shared" }
  );
});

test("link addresses reject executable schemes and keep safe external and Dispatch URLs", () => {
  for (const address of [
    "javascript:alert(1)",
    "java\tscript:alert(1)",
    "data:text/html,test",
    "https://",
  ]) {
    expect(linkAddress(address)).toBeUndefined();
  }
  for (const address of [
    "https://example.com/page",
    "mailto:reader@example.com",
    "dispatch://CORE-1/spec",
  ]) {
    expect(linkAddress(` ${address} `)).toBe(address);
  }
});

test("staged link and list-item creation gates refuse the new mark and task input", async () => {
  const blockSchema = {
    ...structuredClone(serverBlockSchema),
    marks: [
      ...(serverBlockSchema.marks ?? []).filter((mark) => mark.name !== "link"),
      { name: "link", since: 1, creatable_since: serverBlockSchema.version + 1 },
    ],
    nodes: [
      ...(serverBlockSchema.nodes ?? []).filter((node) => node.name !== "list_item"),
      { name: "list_item", since: 1, creatable_since: serverBlockSchema.version + 1 },
    ],
  };
  await withMarksEditor(
    "Words\n\n- Marker\n",
    ({ view, ydoc }) => {
      select(view, "Words");
      const before = Y.encodeStateAsUpdate(ydoc);
      expect(press(view, "k", { ctrlKey: true })).toBe(false);
      expect(Y.encodeStateAsUpdate(ydoc)).toEqual(before);
      const marker = paragraph(view.state.doc, "Marker");
      view.dispatch(
        view.state.tr.insertText("[ ]", marker.pos + 1, marker.pos + 1 + marker.node.content.size)
      );
      const staged = Y.encodeStateAsUpdate(ydoc);
      const at = marker.pos + 4;
      expect(
        view.someProp("handleTextInput", (handler) =>
          handler(view, at, at, " ", () => view.state.tr.insertText(" ", at))
        )
      ).not.toBe(true);
      expect(Y.encodeStateAsUpdate(ydoc)).toEqual(staged);
      // A plain Enter after the box makes no task either: it reads the same gate.
      caretIn(view, "[ ]", 3);
      expect(press(view, "Enter", { keyCode: 13 })).toBe(true);
      expect(listItem(view.state.doc, "[ ]").node.attrs.checked).toBeNull();
    },
    { blockSchema }
  );
});

test("folds follow stable block IDs through a whole-parent replacement", async () => {
  await withMarksEditor("# Section\n\nHidden\n\n# End\n\nVisible\n", ({ view }) => {
    const heading = paragraph(view.state.doc, "Section");
    toggleFold(view, heading.pos);
    const { doc, schema } = view.state;
    const last = doc.lastChild;
    if (!last) throw new Error("Missing final paragraph");
    const replacement = doc.content.replaceChild(
      doc.childCount - 1,
      last.type.create(last.attrs, schema.text("Visible changed"), last.marks)
    );
    view.dispatch(view.state.tr.replaceWith(0, doc.content.size, replacement));
    expect(outlineFoldsKey.getState(view.state)?.folds.has(heading.pos)).toBe(true);
    expect(view.dom.querySelector('[hidden="until-found"]')?.textContent).toBe("Hidden");
    expect(view.state.doc.lastChild?.textContent).toBe("Visible changed");
  });
});

test("a heading inside a list item moves its section and folds without moving the outer item", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  const doc = parseMarkdown(
    "- Parent\n\n  ## Nested heading\n\n  Body\n\n  ## Next\n\n- Outside\n"
  );
  const heading = paragraph(doc, "Nested heading");
  const body = paragraph(doc, "Body");
  const state = EditorState.create({
    doc,
    selection: TextSelection.create(doc, heading.pos + 2),
  });
  expect(selectedOutlineNodes(state).map(({ node }) => node.type.name)).toEqual(["heading"]);
  expect(foldAtSelection(state)).toBe(heading.pos);
  expect(foldRange(doc, heading.pos)).toEqual({
    from: heading.pos + heading.node.nodeSize,
    to: body.pos + body.node.nodeSize,
  });
  const tr = moveSelectedOutline(state, 1);
  if (!tr) throw new Error("Nested heading move declined");
  expect(tr.doc.child(0).child(0).child(0).textContent).toBe("Parent");
  expect(tr.doc.child(0).child(0).child(1).textContent).toBe("Next");
  expect(tr.doc.child(0).child(0).child(2).toJSON()).toEqual(heading.node.toJSON());
  expect(tr.doc.child(0).child(0).child(3).toJSON()).toEqual(body.node.toJSON());
  expect(tr.doc.child(0).child(1).textContent).toBe("Outside");
  tr.doc.check();
});

test("destroy removes outliner chrome and stale gutter controls cannot write", async () => {
  await withMarksEditor("# Heading\n\nBody\n", async ({ handle, view, ydoc }) => {
    select(view, "Heading");
    const button = document.querySelector<HTMLButtonElement>(
      '.proof-outline-controls button[aria-label="Fold block"]'
    );
    expect(button?.getAttribute("aria-expanded")).toBe("true");
    expect(document.querySelectorAll(".proof-outline-drop-line")).toHaveLength(1);
    const before = Y.encodeStateAsUpdate(ydoc);
    await handle.destroy();
    button?.click();
    expect(document.querySelectorAll(".proof-outline-drop-line")).toHaveLength(0);
    expect(document.querySelectorAll(".proof-outline-controls")).toHaveLength(0);
    expect(document.querySelectorAll(".proof-link-box")).toHaveLength(0);
    expect(Y.encodeStateAsUpdate(ydoc)).toEqual(before);
  });
});

test("linking selected text across a hard break preserves the break without putting a mark on it", async () => {
  await withMarksEditor("First  \nSecond\n", ({ view }) => {
    const block = view.state.doc.child(0);
    expect(block.childCount).toBe(3);
    expect(block.child(1).isText).toBe(false);
    view.dispatch(
      view.state.tr.setSelection(TextSelection.create(view.state.doc, 1, block.nodeSize - 1))
    );
    view.focus();
    expect(press(view, "k", { ctrlKey: true })).toBe(true);
    const form = document.querySelector<HTMLFormElement>(".proof-link-box");
    const input = form?.querySelector("input");
    if (!form || !input) throw new Error("Missing link address box");
    input.value = "https://example.com/lines";
    form.dispatchEvent(new window.Event("submit", { bubbles: true, cancelable: true }));
    const linked = view.state.doc.child(0);
    expect(linked.textContent).toBe(block.textContent);
    expect(linked.childCount).toBe(3);
    expect(linked.child(1).toJSON()).toEqual(block.child(1).toJSON());
    expect(linked.child(0).marks.find((mark) => mark.type.name === "link")?.attrs.href).toBe(
      "https://example.com/lines"
    );
    expect(linked.child(1).marks).toHaveLength(0);
    expect(linked.child(2).marks.find((mark) => mark.type.name === "link")?.attrs.href).toBe(
      "https://example.com/lines"
    );
    expect(document.querySelector(".proof-link-box")).toBeNull();
  });
});

for (const action of ["move", "link", "task"] as const) {
  test(`shared ${action} Undo and Redo survive plugin reconfiguration and preserve a peer edit`, async () => {
    await withMarksEditor(
      "Before\n\n## Words\n\n- [ ] Task\n\n## End\n\nPeer\n",
      async ({ handle, view, ydoc }) => {
        const manager = yUndoPluginKey.getState(view.state)?.undoManager;
        if (!(manager instanceof EditorUndoManager)) throw new Error("Missing editor undo manager");
        expect(manager.undoStack).toHaveLength(0);
        for (let index = 0; index < 2; index++) {
          view.updateState(
            view.state.reconfigure({ plugins: [...view.state.plugins, new Plugin({})] })
          );
        }
        const before = view.state.doc;
        select(view, action === "task" ? "Task" : "Words");
        if (action === "move") {
          expect(press(view, "ArrowUp", { altKey: true, shiftKey: true })).toBe(true);
        } else if (action === "link") {
          expect(press(view, "k", { ctrlKey: true })).toBe(true);
          const form = document.querySelector<HTMLFormElement>(".proof-link-box");
          const input = form?.querySelector("input");
          if (!form || !input) throw new Error("Missing link address box");
          input.value = "https://example.com/words";
          form.dispatchEvent(new window.Event("submit", { bubbles: true, cancelable: true }));
        } else {
          expect(press(view, "Enter", { ctrlKey: true })).toBe(true);
        }
        const after = view.state.doc;
        expect(after.eq(before)).toBe(false);
        expect(manager.undoStack).toHaveLength(1);

        const peer = new Y.Doc();
        try {
          Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
          const last = peer.getXmlFragment("prosemirror").toArray().at(-1);
          if (!(last instanceof Y.XmlElement)) throw new Error("Missing peer paragraph");
          const text = last.get(0);
          if (!(text instanceof Y.XmlText)) throw new Error("Missing peer text");
          text.insert(text.length, " remotely");
          Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
          const withPeerEdit = (doc: Node) => {
            const at = paragraph(doc, "Peer").pos + 1 + "Peer".length;
            return EditorState.create({ doc }).tr.insertText(" remotely", at).doc;
          };
          const expectShared = (expected: Node) => {
            Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
            expect(view.state.doc.toJSON()).toEqual(expected.toJSON());
            for (const doc of [ydoc, peer]) {
              expect(view.state.schema.nodeFromJSON(yDocToProsemirrorJSON(doc)).toJSON()).toEqual(
                expected.toJSON()
              );
            }
          };
          expectShared(withPeerEdit(after));
          expect(manager.undoStack).toHaveLength(1);
          expect(press(view, "z", { ctrlKey: true })).toBe(true);
          expectShared(withPeerEdit(before));
          expect(manager.undoStack).toHaveLength(0);
          expect(manager.redoStack).toHaveLength(1);
          // An empty shared stack must not undo through the independent ProseMirror history.
          expect(press(view, "z", { ctrlKey: true })).toBe(true);
          expectShared(withPeerEdit(before));
          expect(press(view, "z", { ctrlKey: true, shiftKey: true })).toBe(true);
          expectShared(withPeerEdit(after));
          expect(manager.undoStack).toHaveLength(1);
          expect(manager.redoStack).toHaveLength(0);

          manager.closeStep();
          const recorded = [...manager.undoStack];
          await handle.destroy();
          const ownLast = ydoc.getXmlFragment("prosemirror").toArray().at(-1);
          if (!(ownLast instanceof Y.XmlElement)) throw new Error("Missing own paragraph");
          const ownText = ownLast.get(0);
          if (!(ownText instanceof Y.XmlText)) throw new Error("Missing own text");
          ydoc.transact(() => ownText.insert(ownText.length, "!"), ySyncPluginKey);
          expect(ownText.toString()).toBe("Peer remotely!");
          expect(manager.undoStack).toEqual(recorded);
        } finally {
          peer.destroy();
        }
      },
      { undo: "shared" }
    );
  });
}

test("shared Undo captures a split together with its appended block ID and Redo restores both IDs", async () => {
  await withMarksEditor(
    "Alpha Bravo\n\nPeer\n",
    ({ view }) => {
      const before = view.state.doc;
      const originalId = before.child(0).attrs.blockId;
      expect(originalId).toBeTruthy();
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 6)));
      view.focus();
      expect(press(view, "Enter", {})).toBe(true);
      expect(view.state.doc.child(0).textContent).toBe("Alpha");
      expect(view.state.doc.child(1).textContent).toBe(" Bravo");
      expect(view.state.doc.child(0).attrs.blockId).toBe(originalId);
      expect(view.state.doc.child(1).attrs.blockId).toBeTruthy();
      expect(view.state.doc.child(1).attrs.blockId).not.toBe(originalId);
      const after = view.state.doc;
      expect(yUndoPluginKey.getState(view.state)?.undoManager.undoStack).toHaveLength(1);
      expect(press(view, "z", { ctrlKey: true })).toBe(true);
      expect(view.state.doc.toJSON()).toEqual(before.toJSON());
      expect(press(view, "z", { ctrlKey: true, shiftKey: true })).toBe(true);
      expect(view.state.doc.toJSON()).toEqual(after.toJSON());
    },
    { undo: "shared" }
  );
});

test("derived heading IDs do not hide or split shared typing and beforeinput uses only shared history", async () => {
  await withMarksEditor(
    "## Heading\n\nPeer\n",
    ({ view }) => {
      const before = view.state.doc;
      for (const letter of "XYZ") {
        view.dispatch(view.state.tr.insertText(letter, 1 + view.state.doc.child(0).content.size));
      }
      expect(view.state.doc.child(0).attrs.id).toBe("headingxyz");
      expect(yUndoPluginKey.getState(view.state)?.undoManager.undoStack).toHaveLength(1);
      const after = view.state.doc;
      for (const [inputType, expected] of [
        ["historyUndo", before],
        ["historyUndo", before],
        ["historyRedo", after],
      ] as const) {
        const event = new window.InputEvent("beforeinput", { cancelable: true, inputType });
        expect(
          view.someProp("handleDOMEvents", (handlers) => handlers.beforeinput?.(view, event))
        ).toBe(true);
        expect(event.defaultPrevented).toBe(true);
        expect(view.state.doc.toJSON()).toEqual(expected.toJSON());
      }
    },
    { undo: "shared" }
  );
});

for (const pending of ["Undo", "Redo"] as const) {
  test(`shared first-batch ${pending} survives adoption without undoing a peer edit`, async () => {
    const { parseMarkdown } = await createHeadlessProof();
    const ydoc = new Y.Doc();
    const peer = new Y.Doc();
    const fragment = ydoc.getXmlFragment("prosemirror");
    prosemirrorToYXmlFragment(
      parseMarkdown(`# Heading\n\nBody\n\nPeer\n\n${paragraphs(16)}`),
      fragment
    );
    const heading = fragment.get(0);
    if (!(heading instanceof Y.XmlElement)) throw new Error("Missing heading");
    heading.setAttribute("id", "heading");
    try {
      await withDomWindow(async () => {
        const root = document.body.appendChild(document.createElement("div"));
        const held = Promise.withResolvers<"held">();
        const released = Promise.withResolvers<void>();
        const construction = await constructProofEditor(root, {
          betweenBatches: (batchesDone) => {
            if (batchesDone !== 1) return endOfTask();
            held.resolve("held");
            return released.promise;
          },
          heatMapMode: "hidden",
          onMarkClick: () => {},
          onMarkHover: () => {},
          undo: "shared",
          user: { color: "#0369a1", name: "alice" },
          ydoc,
        });
        const { view } = construction;
        const building = construction.bind();
        try {
          expect(await Promise.race([held.promise, building.then(() => "ended" as const)])).toBe(
            "held"
          );
          expect(root.dataset.writePath).toBe("live");
          expect(root.style.display).not.toBe("none");
          expect(view.editable).toBe(true);
          expect(view.state.doc.childCount).toBeLessThan(fragment.length);
          const before = view.state.schema.nodeFromJSON(yDocToProsemirrorJSON(ydoc));
          const folded = Y.encodeStateAsUpdate(ydoc);
          expect(toggleFold(view, 0)).toBe(true);
          expect(toggleFold(view, 0)).toBe(true);
          expect(Y.encodeStateAsUpdate(ydoc)).toEqual(folded);
          expect(press(view, "z", { ctrlKey: true })).toBe(true);
          expect(view.state.doc.child(0).textContent).toBe("Heading");
          select(view, "Heading");
          for (const letter of "XYZ") {
            const at = 1 + view.state.doc.child(0).content.size;
            view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at)));
            const insert = () => view.state.tr.insertText(letter, at, at);
            const handled = view.someProp("handleTextInput", (handler) =>
              handler(view, at, at, letter, insert)
            );
            if (!handled) view.dispatch(insert());
          }
          expect(view.state.doc.child(0).textContent).toBe("HeadingXYZ");
          expect(view.state.doc.child(0).attrs.id).toBe("headingxyz");
          const after = view.state.schema.nodeFromJSON(yDocToProsemirrorJSON(ydoc));
          Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
          const peerBlock = peer.getXmlFragment("prosemirror").get(2);
          if (!(peerBlock instanceof Y.XmlElement)) throw new Error("Missing peer paragraph");
          const peerText = peerBlock.get(0);
          if (!(peerText instanceof Y.XmlText)) throw new Error("Missing peer text");
          peerText.insert(peerText.length, " remotely");
          Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
          const withPeerEdit = (doc: Node) => {
            const at = paragraph(doc, "Peer").pos + 1 + "Peer".length;
            return EditorState.create({ doc }).tr.insertText(" remotely", at).doc;
          };
          const withoutLocal = withPeerEdit(before);
          const withLocal = withPeerEdit(after);
          const expectShared = (expected: Node) => {
            Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
            const end = expected.resolve(0).posAtIndex(view.state.doc.childCount);
            const prefix = expected.copy(expected.content.cut(0, end));
            expect(view.state.doc.toJSON()).toEqual(prefix.toJSON());
            for (const doc of [ydoc, peer]) {
              expect(view.state.schema.nodeFromJSON(yDocToProsemirrorJSON(doc)).toJSON()).toEqual(
                expected.toJSON()
              );
            }
          };
          const beforeInput = (inputType: "historyUndo" | "historyRedo") => {
            const event = new window.InputEvent("beforeinput", { cancelable: true, inputType });
            expect(
              view.someProp("handleDOMEvents", (handlers) => handlers.beforeinput?.(view, event))
            ).toBe(true);
            expect(event.defaultPrevented).toBe(true);
          };
          expectShared(withLocal);
          expect(press(view, "z", { ctrlKey: true })).toBe(true);
          expectShared(withoutLocal);
          beforeInput("historyUndo");
          expectShared(withoutLocal);
          beforeInput("historyRedo");
          expectShared(withLocal);
          if (pending === "Redo") {
            beforeInput("historyUndo");
            expectShared(withoutLocal);
          }
          // The next batch removes an unknown block through ySyncPluginKey, not a peer origin.
          // That conversion repair must neither add an undo step nor clear the pending redo.
          const refused = new Y.XmlElement("quokka_block");
          peer.getXmlFragment("prosemirror").insert(view.state.doc.childCount, [refused]);
          Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
          expect(fragment.length).toBe(before.childCount + 1);
          released.resolve();
          await building;
          expect(view.state.doc.childCount).toBe(before.childCount);
          expectShared(pending === "Undo" ? withLocal : withoutLocal);
          const manager = yUndoPluginKey.getState(view.state)?.undoManager;
          expect(manager?.undoStack).toHaveLength(pending === "Undo" ? 1 : 0);
          expect(manager?.redoStack).toHaveLength(pending === "Redo" ? 1 : 0);
          if (pending === "Redo") {
            beforeInput("historyRedo");
            expectShared(withLocal);
          }
          expect(press(view, "z", { ctrlKey: true })).toBe(true);
          expectShared(withoutLocal);
          expect(press(view, "z", { ctrlKey: true })).toBe(true);
          expectShared(withoutLocal);
          expect(press(view, "z", { ctrlKey: true, shiftKey: true })).toBe(true);
          expectShared(withLocal);
          expect(manager?.undoStack).toHaveLength(1);
          expect(manager?.redoStack).toHaveLength(0);
        } finally {
          await construction.destroy();
          released.resolve();
          await building;
        }
      });
    } finally {
      peer.destroy();
      ydoc.destroy();
    }
  });
}

test("shared move Undo recreates an emptied list using current peer text, and Redo keeps another edit", async () => {
  await withMarksEditor(
    "- Only\n\nBetween\n\n1. Target\n2. End\n",
    ({ view, ydoc }) => {
      const before = view.state.doc;
      const source = listItem(before, "Only");
      const target = listItem(before, "Target");
      const tr = view.state.tr;
      expect(moveOutlineRange(tr, source.pos, source.pos + source.node.nodeSize, target.pos)).toBe(
        true
      );
      dispatchAsOwnUndoStep(view, tr);
      const after = view.state.doc;
      const peer = new Y.Doc();
      try {
        const id = paragraph(before, "Only").node.attrs.blockId;
        const appendPeer = (suffix: string) => {
          Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
          const matches = [
            ...peer
              .getXmlFragment("prosemirror")
              .createTreeWalker(
                (node) => node instanceof Y.XmlElement && node.getAttribute("blockId") === id
              ),
          ];
          const element = matches[0];
          if (!(element instanceof Y.XmlElement)) throw new Error("Missing moved peer paragraph");
          const text = element.get(0);
          if (!(text instanceof Y.XmlText)) throw new Error("Missing moved peer text");
          text.insert(text.length, suffix);
          Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
        };
        const expected = (doc: Node, suffix: string) => {
          const block = paragraph(doc, "Only");
          return EditorState.create({ doc }).tr.insertText(suffix, block.pos + 1 + "Only".length)
            .doc;
        };
        const expectShared = (doc: Node) => {
          Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
          expect(view.state.doc.toJSON()).toEqual(doc.toJSON());
          for (const shared of [ydoc, peer])
            expect(view.state.schema.nodeFromJSON(yDocToProsemirrorJSON(shared)).toJSON()).toEqual(
              doc.toJSON()
            );
        };
        appendPeer(" plus peer");
        expectShared(expected(after, " plus peer"));
        expect(press(view, "z", { ctrlKey: true })).toBe(true);
        expectShared(expected(before, " plus peer"));
        appendPeer(" again");
        expect(press(view, "z", { ctrlKey: true, shiftKey: true })).toBe(true);
        expectShared(expected(after, " plus peer again"));
      } finally {
        peer.destroy();
      }
    },
    { undo: "shared" }
  );
});

test("Undo of a move after a peer reversed the moved blocks puts each back once and moves no other", async () => {
  await withMarksEditor(
    "First\n\nOne\n\nTwo\n\nLast\n",
    ({ view, ydoc }) => {
      select(view, "One", "Two");
      expect(press(view, "ArrowDown", { altKey: true, shiftKey: true })).toBe(true);
      expect(blockTexts(view.state.doc)).toEqual(["First", "Last", "One", "Two"]);
      const peer = new Y.Doc();
      try {
        Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
        // A peer moves "Two" above "One": the same block, by its ID, in a new element.
        const fragment = peer.getXmlFragment("prosemirror");
        const two = fragment.get(3);
        if (!(two instanceof Y.XmlElement)) throw new Error("Missing peer block Two");
        const copy = two.clone();
        peer.transact(() => {
          fragment.delete(3);
          fragment.insert(2, [copy]);
        });
        Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
        expect(blockTexts(view.state.doc)).toEqual(["First", "Last", "Two", "One"]);
        expect(press(view, "z", { ctrlKey: true })).toBe(true);
        expect(blockTexts(view.state.doc)).toEqual(["First", "Two", "One", "Last"]);
        Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
        for (const shared of [ydoc, peer]) {
          expect(view.state.schema.nodeFromJSON(yDocToProsemirrorJSON(shared)).toJSON()).toEqual(
            view.state.doc.toJSON()
          );
        }
        expect(press(view, "z", { ctrlKey: true, shiftKey: true })).toBe(true);
        expect(blockTexts(view.state.doc)).toEqual(["First", "Last", "Two", "One"]);
      } finally {
        peer.destroy();
      }
    },
    { undo: "shared" }
  );
});

test("Undo skips a move whose blocks a peer separated and moves no block between them", async () => {
  await withMarksEditor(
    "First\n\nOne\n\nTwo\n\nLast\n",
    ({ view, ydoc }) => {
      view.dispatch(view.state.tr.insertText("typed ", paragraph(view.state.doc, "First").pos + 1));
      select(view, "One", "Two");
      expect(press(view, "ArrowDown", { altKey: true, shiftKey: true })).toBe(true);
      const manager = yUndoPluginKey.getState(view.state)?.undoManager;
      expect(manager?.undoStack).toHaveLength(2);
      const peer = new Y.Doc();
      try {
        Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
        const between = new Y.XmlElement("paragraph");
        between.setAttribute("blockId", "peer-block");
        between.insert(0, [new Y.XmlText("Peer")]);
        peer.getXmlFragment("prosemirror").insert(3, [between]);
        Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
        expect(blockTexts(view.state.doc)).toEqual(["typed First", "Last", "One", "Peer", "Two"]);
        // The stale move entry is dropped, and the same Undo takes back the typing before it.
        expect(press(view, "z", { ctrlKey: true })).toBe(true);
        expect(blockTexts(view.state.doc)).toEqual(["First", "Last", "One", "Peer", "Two"]);
        expect(manager?.undoStack).toHaveLength(0);
        expect(manager?.redoStack).toHaveLength(1);
      } finally {
        peer.destroy();
      }
    },
    { undo: "shared" }
  );
});

/** Refuse each local edit that changes the block with `id`, as the issue page's row hold refuses
 *  each edit outside its row's block; the shared document's own transactions pass. */
function refuseChangesTo(view: EditorView, id: string): void {
  const held = (doc: Node): Node | undefined => {
    let found: Node | undefined;
    doc.descendants((node) => {
      if (node.attrs.blockId === id) found = node;
      return found === undefined;
    });
    return found;
  };
  const hold = new Plugin({
    filterTransaction: (tr, state) => {
      if (tr.getMeta(ySyncPluginKey) !== undefined || !tr.docChanged) return true;
      const before = held(state.doc);
      return before !== undefined && held(tr.doc)?.eq(before) === true;
    },
  });
  view.updateState(view.state.reconfigure({ plugins: [...view.state.plugins, hold] }));
}

for (const refused of ["cut", "paste"] as const) {
  test(`a move whose ${refused} a host filter refuses changes nothing and keeps both undo stacks`, async () => {
    await withMarksEditor(
      "- Held\n  - Child\n\nTyped\n\n- Moved\n",
      ({ view, ydoc }) => {
        const typed = paragraph(view.state.doc, "Typed");
        view.dispatch(view.state.tr.insertText("!", typed.pos + 1 + "Typed".length));
        expect(press(view, "z", { ctrlKey: true })).toBe(true);
        const manager = yUndoPluginKey.getState(view.state)?.undoManager;
        expect(manager?.undoStack).toHaveLength(0);
        expect(manager?.redoStack).toHaveLength(1);
        const moved = listItem(view.state.doc, "Moved");
        const child = listItem(view.state.doc, "Child");
        // The cut removes "Moved"; the paste puts it into "Held"'s own list.
        const frozen = refused === "cut" ? moved : listItem(view.state.doc, "Held");
        refuseChangesTo(view, frozen.node.attrs.blockId);
        const before = view.state.doc;
        const shared = Y.encodeStateAsUpdate(ydoc);
        const tr = view.state.tr;
        expect(
          moveOutlineRange(
            tr,
            moved.pos,
            moved.pos + moved.node.nodeSize,
            child.pos + child.node.nodeSize
          )
        ).toBe(true);
        dispatchAsOwnUndoStep(view, tr);
        expect(view.state.doc.toJSON()).toEqual(before.toJSON());
        expect(Y.encodeStateAsUpdate(ydoc)).toEqual(shared);
        expect(manager?.undoStack).toHaveLength(0);
        expect(manager?.redoStack).toHaveLength(1);
        expect(press(view, "z", { ctrlKey: true, shiftKey: true })).toBe(true);
        expect(blockTexts(view.state.doc)).toEqual(["HeldChild", "Typed!", "Moved"]);
      },
      { undo: "shared" }
    );
  });
}

/** The text of each block a fold draws hidden, in document order. */
function hiddenTexts(view: EditorView): string[] {
  return [...view.dom.querySelectorAll("[data-outline-hidden]")].map(
    (element) => element.textContent ?? ""
  );
}

/** The position of each of the reader's folds. */
function foldedAt(view: EditorView): number[] {
  return [...(outlineFoldsKey.getState(view.state)?.folds.keys() ?? [])];
}

/** Put the caret `offset` characters into the text block reading `text`. */
function caretIn(view: EditorView, text: string, offset: number): void {
  const block = paragraph(view.state.doc, text);
  view.dispatch(
    view.state.tr.setSelection(TextSelection.create(view.state.doc, block.pos + 1 + offset))
  );
  view.focus();
}

/** The drawn text block that holds the caret. */
function caretBlock(view: EditorView): Element {
  const dom = view.nodeDOM(view.state.selection.$from.before());
  if (!(dom instanceof window.Element)) throw new Error("Missing caret block");
  return dom;
}

test("a whole-document selection over a closed fold stays one, drawn on the page from the first words to the last", async () => {
  await withMarksEditor(
    "Intro\n\n# Heading\n\nFirst hidden\n\nSecond hidden\n\n# Next\n\nLast words\n",
    ({ view }) => {
      const page = view.dom.ownerDocument.getSelection();
      if (!page) throw new Error("the page has no selection");
      const selectAll = () => {
        view.focus();
        view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
      };
      const ends = () => [page.anchorNode, page.anchorOffset, page.focusNode, page.focusOffset];
      // With nothing folded, ProseMirror draws its ends at the editor's own boundaries.
      selectAll();
      expect(ends()).toEqual([view.dom, 0, view.dom, view.dom.childNodes.length]);
      expect(toggleFold(view, paragraph(view.state.doc, "Heading").pos)).toBe(true);
      selectAll();
      expect(view.state.selection).toBeInstanceOf(AllSelection);
      const first = paragraph(view.state.doc, "Intro");
      const last = paragraph(view.state.doc, "Last words");
      const start = view.domAtPos(first.pos + 1);
      const end = view.domAtPos(last.pos + 1 + "Last words".length);
      expect(ends()).toEqual([start.node, start.offset, end.node, end.offset]);
      // The observer takes that range as the one the view drew: reading the page changes nothing.
      view.dom.ownerDocument.dispatchEvent(new window.Event("selectionchange"));
      (view as unknown as { domObserver: { flush(): void } }).domObserver.flush();
      expect(view.state.selection).toBeInstanceOf(AllSelection);
      expect(hiddenTexts(view)).toEqual(["First hidden", "Second hidden"]);
    }
  );
});

test("another reader's typing leaves a whole-document selection over a closed fold one, in the editor and on the page", async () => {
  await withTwoEditors(
    "Intro\n\n# Heading\n\nFirst hidden\n\nSecond hidden\n\n# Next\n\nLast words\n",
    ({ alice, bob, sync }) => {
      expect(toggleFold(alice, paragraph(alice.state.doc, "Heading").pos)).toBe(true);
      alice.focus();
      alice.dispatch(alice.state.tr.setSelection(new AllSelection(alice.state.doc)));
      const page = alice.dom.ownerDocument.getSelection();
      if (!page) throw new Error("the page has no selection");
      expect(page.anchorNode?.textContent).toBe("Intro");
      // Bob types at the end of the last block, which Alice's selection holds and no fold hides.
      const last = paragraph(bob.state.doc, "Last words");
      const at = last.pos + 1 + "Last words".length;
      bob.dispatch(bob.state.tr.insertText("!", at, at));
      sync();
      expect(blockTexts(alice.state.doc).at(-1)).toBe("Last words!");
      expect(alice.state.selection).toBeInstanceOf(AllSelection);
      expect(hiddenTexts(alice)).toEqual(["First hidden", "Second hidden"]);
      // Delete over it leaves the one empty paragraph a whole-document selection leaves.
      expect(press(alice, "Backspace", {})).toBe(true);
      expect(blockTexts(alice.state.doc)).toEqual([""]);
    }
  );
});

test("a paragraph moved down past a folded heading keeps its caret visible and the fold hides the same blocks", async () => {
  await withMarksEditor(
    "Moved\n\n# Heading\n\nFirst hidden\n\nSecond hidden\n\n# Next\n",
    ({ view }) => {
      expect(toggleFold(view, paragraph(view.state.doc, "Heading").pos)).toBe(true);
      expect(hiddenTexts(view)).toEqual(["First hidden", "Second hidden"]);
      caretIn(view, "Moved", 2);
      expect(press(view, "ArrowDown", { altKey: true, shiftKey: true })).toBe(true);
      expect(blockTexts(view.state.doc)).toEqual([
        "Heading",
        "First hidden",
        "Second hidden",
        "Moved",
        "Next",
      ]);
      expect(hiddenTexts(view)).toEqual(["First hidden", "Second hidden"]);
      expect(foldedAt(view)).toEqual([paragraph(view.state.doc, "Heading").pos]);
      const caret = caretBlock(view);
      expect(caret.textContent).toBe("Moved");
      expect(caret.closest("[hidden]")).toBeNull();
    },
    { undo: "shared" }
  );
});

test("a paragraph moved up from below a folded heading's hidden blocks lands above the heading", async () => {
  await withMarksEditor(
    "Before\n\n# Heading\n\nHidden\n\n# Next\n",
    ({ view }) => {
      expect(toggleFold(view, paragraph(view.state.doc, "Heading").pos)).toBe(true);
      // A block that enters the section after the fold is not one the fold hides.
      const { schema } = view.state;
      view.dispatch(
        view.state.tr.insert(
          paragraph(view.state.doc, "Next").pos,
          schema.nodes.paragraph.create(null, schema.text("Later"))
        )
      );
      expect(hiddenTexts(view)).toEqual(["Hidden"]);
      caretIn(view, "Later", 2);
      expect(press(view, "ArrowUp", { altKey: true, shiftKey: true })).toBe(true);
      expect(blockTexts(view.state.doc)).toEqual(["Before", "Later", "Heading", "Hidden", "Next"]);
      expect(hiddenTexts(view)).toEqual(["Hidden"]);
      expect(foldedAt(view)).toEqual([paragraph(view.state.doc, "Heading").pos]);
      const caret = caretBlock(view);
      expect(caret.textContent).toBe("Later");
      expect(caret.closest("[hidden]")).toBeNull();
    },
    { undo: "shared" }
  );
});

test("the fold restore after a move applies the caret rule and never hides the caret", async () => {
  await withMarksEditor(
    "- Parent\n  - Child\n  - Moved\n- Next\n",
    ({ view }) => {
      caretIn(view, "Moved", 2);
      const moved = listItem(view.state.doc, "Moved");
      const next = listItem(view.state.doc, "Next");
      const tr = view.state.tr;
      expect(
        moveOutlineRange(
          tr,
          moved.pos,
          moved.pos + moved.node.nodeSize,
          next.pos + next.node.nodeSize
        )
      ).toBe(true);
      dispatchAsOwnUndoStep(view, tr);
      expect(toggleFold(view, listItem(view.state.doc, "Parent").pos)).toBe(true);
      expect(hiddenTexts(view)).toEqual(["Child"]);
      // Undo puts the caret's item back into the folded item's list. Its paste opens that fold,
      // and the restore after the paste must not close it again over the caret.
      expect(press(view, "z", { ctrlKey: true })).toBe(true);
      expect(listItem(view.state.doc, "Parent").node.textContent).toBe("ParentChildMoved");
      const caret = caretBlock(view);
      expect(caret.textContent).toBe("Moved");
      expect(caret.closest("[hidden]")).toBeNull();
      expect(outlineFoldsKey.getState(view.state)?.folds.size).toBe(0);
    },
    { undo: "shared" }
  );
});

test("on a touch screen a mouse shows the control of the block under it and touch keeps the caret's", async () => {
  await withMarksEditor("Caret\n\nPointed\n", ({ view }) => {
    // A laptop with a touch screen: any-pointer: coarse matches while its mouse is in use.
    (window as unknown as HappyDomWindow).happyDOM.settings.navigator.maxTouchPoints = 1;
    expect(window.matchMedia("(any-pointer: coarse)").matches).toBe(true);
    const caret = paragraph(view.state.doc, "Caret").node.attrs.blockId;
    const pointed = paragraph(view.state.doc, "Pointed");
    expect(caret).not.toBe(pointed.node.attrs.blockId);
    caretIn(view, "Caret", 2);
    const controls = document.querySelector<HTMLElement>(".proof-outline-controls");
    expect(controls?.dataset.outlineBlockId).toBe(caret);
    const under = view.nodeDOM(pointed.pos);
    if (!(under instanceof window.Element)) throw new Error("Missing pointed block");
    // happy-dom lays nothing out: its hit test names the block the pointer is over.
    document.elementFromPoint = () => under;
    const move = (pointerType: string) =>
      view.dom.dispatchEvent(
        new window.PointerEvent("pointermove", { bubbles: true, pointerType })
      );
    move("touch");
    expect(controls?.dataset.outlineBlockId).toBe(caret);
    move("mouse");
    expect(controls?.dataset.outlineBlockId).toBe(pointed.node.attrs.blockId);
    // Touch is the input in use again: the control serves the caret's block alone.
    move("touch");
    expect(controls?.dataset.outlineBlockId).toBe(caret);
  });
});

// A Tab from the editor moves the focus to the control. The page has no focused element from the
// editor's blur to the control's focus, and the editor's own blur handlers dispatch in that span.
test("the control of the caret's block stays shown while the focus moves to it from the editor, and hides once the focus leaves it or a blur handler sends it elsewhere", async () => {
  await withMarksEditor("# Heading\n\nBody\n", ({ view }) => {
    const outside = document.body.appendChild(document.createElement("button"));
    const frames: FrameRequestCallback[] = [];
    const frame = spyOn(window, "requestAnimationFrame").mockImplementation((callback) =>
      frames.push(callback)
    );
    try {
      // The control's frame and focus handlers read the globals `HTMLElement` and `Node`.
      withDomGlobals(["HTMLElement", "Node"], () => {
        caretIn(view, "Heading", 2);
        for (const callback of frames.splice(0)) callback(0);
        const controls = document.querySelector<HTMLElement>(".proof-outline-controls");
        const control = controls?.querySelector("button");
        if (!controls || !control) throw new Error("Missing outline control");
        expect(controls.hidden).toBe(false);
        expect(control.getAttribute("aria-label")).toBe("Fold block");
        const focusedDuringBlur: unknown[] = [];
        view.dom.addEventListener("blur", () => focusedDuringBlur.push(document.activeElement));
        const before = view.state;
        control.focus();
        expect(focusedDuringBlur).toEqual([document.body]);
        expect(view.state).not.toBe(before);
        expect(document.activeElement).toBe(control);
        expect(controls.hidden).toBe(false);
        outside.focus();
        expect(controls.hidden).toBe(true);
        // A blur handler can send the focus elsewhere while it moves to the control. A browser
        // leaves it there; happy-dom goes on to focus the control after the handler, so the
        // control is read where the handler left the focus.
        caretIn(view, "Heading", 2);
        for (const callback of frames.splice(0)) callback(0);
        expect(controls.hidden).toBe(false);
        let hiddenWhereSent: boolean | undefined;
        view.dom.addEventListener(
          "blur",
          () => {
            outside.focus();
            hiddenWhereSent = controls.hidden;
          },
          { once: true }
        );
        control.focus();
        expect(hiddenWhereSent).toBe(true);
      });
    } finally {
      frame.mockRestore();
    }
  });
});

test("a drop after a folded heading lands after the blocks its fold hides and above a later block", async () => {
  await withMarksEditor(
    "# Heading\n\nHidden\n\n## Child\n\nChild body\n\n# Next\n\nMoved\n",
    ({ view }) => {
      // "Child body" is hidden by both folds.
      expect(toggleFold(view, paragraph(view.state.doc, "Child").pos)).toBe(true);
      expect(toggleFold(view, paragraph(view.state.doc, "Heading").pos)).toBe(true);
      // A block that enters the section after the fold is drawn, and no fold hides it.
      const { schema } = view.state;
      view.dispatch(
        view.state.tr.insert(
          paragraph(view.state.doc, "Next").pos,
          schema.nodes.paragraph.create(null, schema.text("Later"))
        )
      );
      expect(hiddenTexts(view)).toEqual(["Hidden", "Child", "Child body"]);
      const landing = dropAfter(view.state, paragraph(view.state.doc, "Heading"));
      expect(landing).toEqual({
        pos: paragraph(view.state.doc, "Later").pos,
        last: paragraph(view.state.doc, "Child body").pos,
      });
      const moved = paragraph(view.state.doc, "Moved");
      const tr = view.state.tr;
      expect(moveOutlineRange(tr, moved.pos, moved.pos + moved.node.nodeSize, landing.pos)).toBe(
        true
      );
      dispatchAsOwnUndoStep(view, tr);
      expect(blockTexts(view.state.doc)).toEqual([
        "Heading",
        "Hidden",
        "Child",
        "Child body",
        "Moved",
        "Later",
        "Next",
      ]);
      expect(hiddenTexts(view)).toEqual(["Hidden", "Child", "Child body"]);
    },
    { undo: "shared" }
  );
});

/** Fold the heading reading "Heading", then press Enter at the end of its line and type
 *  "Inserted": the new block stands between the heading and the blocks its fold hides, and the
 *  fold, which holds only the blocks it had, does not hide it. */
function insertBelowFoldedHeading(view: EditorView): void {
  expect(toggleFold(view, paragraph(view.state.doc, "Heading").pos)).toBe(true);
  caretIn(view, "Heading", "Heading".length);
  expect(press(view, "Enter", {})).toBe(true);
  view.dispatch(view.state.tr.insertText("Inserted"));
  expect(blockTexts(view.state.doc).slice(0, 4)).toEqual([
    "Heading",
    "Inserted",
    "First hidden",
    "Second hidden",
  ]);
  expect(hiddenTexts(view)).toEqual(["First hidden", "Second hidden"]);
}

test("a block moved down from between a folded heading and its hidden blocks lands after the next visible block", async () => {
  await withMarksEditor(
    "# Heading\n\nFirst hidden\n\nSecond hidden\n\n# Next\n\n# Last\n",
    ({ view }) => {
      insertBelowFoldedHeading(view);
      caretIn(view, "Inserted", 2);
      expect(press(view, "ArrowDown", { altKey: true, shiftKey: true })).toBe(true);
      expect(blockTexts(view.state.doc)).toEqual([
        "Heading",
        "First hidden",
        "Second hidden",
        "Next",
        "Inserted",
        "Last",
      ]);
      expect(hiddenTexts(view)).toEqual(["First hidden", "Second hidden"]);
      expect(foldedAt(view)).toEqual([paragraph(view.state.doc, "Heading").pos]);
      const caret = caretBlock(view);
      expect(caret.textContent).toBe("Inserted");
      expect(caret.closest("[hidden]")).toBeNull();
    },
    { undo: "shared" }
  );
});

test("a block with only a fold's hidden blocks below it stays put on a move down and records nothing", async () => {
  await withMarksEditor(
    "# Heading\n\nFirst hidden\n\nSecond hidden\n",
    ({ view, ydoc, depths }) => {
      insertBelowFoldedHeading(view);
      caretIn(view, "Inserted", 2);
      const before = view.state.doc;
      const shared = Y.encodeStateAsUpdate(ydoc);
      const history = depths();
      expect(press(view, "ArrowDown", { altKey: true, shiftKey: true })).toBe(true);
      expect(view.state.doc.toJSON()).toEqual(before.toJSON());
      expect(Y.encodeStateAsUpdate(ydoc)).toEqual(shared);
      expect(depths()).toEqual(history);
      expect(hiddenTexts(view)).toEqual(["First hidden", "Second hidden"]);
    },
    { undo: "shared" }
  );
});

test("a drop after a folded heading lands above a block between the heading and its hidden blocks", async () => {
  await withMarksEditor(
    "# Heading\n\nFirst hidden\n\nSecond hidden\n\n# Next\n",
    ({ view }) => {
      insertBelowFoldedHeading(view);
      const heading = paragraph(view.state.doc, "Heading");
      expect(dropAfter(view.state, heading)).toEqual({
        pos: paragraph(view.state.doc, "Inserted").pos,
        last: heading.pos,
      });
    },
    { undo: "shared" }
  );
});

test("a block moved up twice from below the next heading stops above a block between a folded heading and its hidden blocks", async () => {
  await withMarksEditor(
    "# Heading\n\nFirst hidden\n\nSecond hidden\n\n# Next\n\nMoved\n",
    ({ view }) => {
      insertBelowFoldedHeading(view);
      caretIn(view, "Moved", 2);
      expect(press(view, "ArrowUp", { altKey: true, shiftKey: true })).toBe(true);
      expect(blockTexts(view.state.doc)).toEqual([
        "Heading",
        "Inserted",
        "First hidden",
        "Second hidden",
        "Moved",
        "Next",
      ]);
      expect(press(view, "ArrowUp", { altKey: true, shiftKey: true })).toBe(true);
      expect(blockTexts(view.state.doc)).toEqual([
        "Heading",
        "Moved",
        "Inserted",
        "First hidden",
        "Second hidden",
        "Next",
      ]);
      expect(hiddenTexts(view)).toEqual(["First hidden", "Second hidden"]);
      expect(foldedAt(view)).toEqual([paragraph(view.state.doc, "Heading").pos]);
      const caret = caretBlock(view);
      expect(caret.textContent).toBe("Moved");
      expect(caret.closest("[hidden]")).toBeNull();
    },
    { undo: "shared" }
  );
});

test("a heading moved up past a fold's hidden heading of its own level stops above a block between the folded heading and its hidden blocks", async () => {
  await withMarksEditor(
    "# Heading\n\n## First hidden\n\nSecond hidden\n\n# Next\n",
    ({ view }) => {
      insertBelowFoldedHeading(view);
      const { schema } = view.state;
      view.dispatch(
        view.state.tr.insert(
          paragraph(view.state.doc, "Next").pos,
          schema.nodes.heading.create({ level: 2 }, schema.text("Later"))
        )
      );
      expect(hiddenTexts(view)).toEqual(["First hidden", "Second hidden"]);
      caretIn(view, "Later", 2);
      expect(press(view, "ArrowUp", { altKey: true, shiftKey: true })).toBe(true);
      expect(blockTexts(view.state.doc)).toEqual([
        "Heading",
        "Later",
        "Inserted",
        "First hidden",
        "Second hidden",
        "Next",
      ]);
      expect(hiddenTexts(view)).toEqual(["First hidden", "Second hidden"]);
      expect(foldedAt(view)).toEqual([paragraph(view.state.doc, "Heading").pos]);
    },
    { undo: "shared" }
  );
});

test("a block moved down past a heading typed among a fold's hidden blocks lands past the hidden blocks below that heading's section", async () => {
  await withMarksEditor(
    "# Heading\n\nFirst hidden\n\nSecond hidden\n\n## Third hidden\n\nFourth hidden\n\n# Next\n",
    ({ view }) => {
      const heading = paragraph(view.state.doc, "Heading");
      expect(toggleFold(view, heading.pos)).toBe(true);
      const { schema } = view.state;
      // The typed heading's section ends at "Third hidden", which the fold hides.
      view.dispatch(
        view.state.tr.insert(
          paragraph(view.state.doc, "Second hidden").pos,
          schema.nodes.heading.create({ level: 3 }, schema.text("Typed"))
        )
      );
      view.dispatch(
        view.state.tr.insert(
          heading.pos + heading.node.nodeSize,
          schema.nodes.paragraph.create(null, schema.text("Inserted"))
        )
      );
      const hidden = ["First hidden", "Second hidden", "Third hidden", "Fourth hidden"];
      expect(hiddenTexts(view)).toEqual(hidden);
      caretIn(view, "Inserted", 2);
      expect(press(view, "ArrowDown", { altKey: true, shiftKey: true })).toBe(true);
      expect(blockTexts(view.state.doc)).toEqual([
        "Heading",
        "First hidden",
        "Typed",
        "Second hidden",
        "Third hidden",
        "Fourth hidden",
        "Inserted",
        "Next",
      ]);
      expect(hiddenTexts(view)).toEqual(hidden);
      expect(foldedAt(view)).toEqual([heading.pos]);
    },
    { undo: "shared" }
  );
});

/** A peer's new paragraph reading `text`, with a block ID of its own. */
function peerParagraph(text: string): Y.XmlElement {
  const element = new Y.XmlElement("paragraph");
  element.setAttribute("blockId", `peer-${text.replaceAll(" ", "-")}`);
  element.insert(0, [new Y.XmlText(text)]);
  return element;
}

/** Applies `change`, which a peer makes in its own copy of the shared document, to `ydoc` as the
 *  room brings it: one update, which y-prosemirror puts in the editor as another reader's. */
function fromPeer(ydoc: Y.Doc, change: (fragment: Y.XmlFragment, peer: Y.Doc) => void): void {
  const peer = new Y.Doc();
  try {
    Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
    peer.transact(() => change(peer.getXmlFragment("prosemirror"), peer));
    Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
  } finally {
    peer.destroy();
  }
}

test("a block moved up from below a fold's hidden blocks lands above the reader's own block above them, and a peer's block added there opens the fold", async () => {
  await withMarksEditor(
    "# Heading\n\nFirst hidden\n\nSecond hidden\n\n# Next\n\nNext body\n",
    ({ view, ydoc }) => {
      insertBelowFoldedHeading(view);
      // The reader's own block below the blocks the fold hides is drawn, and the fold stays.
      const { schema } = view.state;
      view.dispatch(
        view.state.tr.insert(
          paragraph(view.state.doc, "Next").pos,
          schema.nodes.paragraph.create(null, schema.text("Below new"))
        )
      );
      expect(hiddenTexts(view)).toEqual(["First hidden", "Second hidden"]);
      caretIn(view, "Below new", 2);
      expect(press(view, "ArrowUp", { altKey: true, shiftKey: true })).toBe(true);
      expect(blockTexts(view.state.doc)).toEqual([
        "Heading",
        "Below new",
        "Inserted",
        "First hidden",
        "Second hidden",
        "Next",
        "Next body",
      ]);
      expect(hiddenTexts(view)).toEqual(["First hidden", "Second hidden"]);
      expect(foldedAt(view)).toEqual([paragraph(view.state.doc, "Heading").pos]);
      // A peer's block in the same place opens the fold whole.
      fromPeer(ydoc, (fragment) => fragment.insert(5, [peerParagraph("Peer new")]));
      expect(blockTexts(view.state.doc)).toEqual([
        "Heading",
        "Below new",
        "Inserted",
        "First hidden",
        "Second hidden",
        "Peer new",
        "Next",
        "Next body",
      ]);
      expect(foldedAt(view)).toEqual([]);
      expect(hiddenTexts(view)).toEqual([]);
    },
    { undo: "shared" }
  );
});

const peerFoldDocument =
  "# Folded\n\nHidden one\n\nHidden two\n\nHidden three\n\n# Next\n\nNext body\n";

test("a peer's deletion of a block a fold holds opens that fold whole", async () => {
  await withMarksEditor(
    peerFoldDocument,
    ({ view, ydoc }) => {
      caretIn(view, "Next body", 0);
      expect(toggleFold(view, paragraph(view.state.doc, "Folded").pos)).toBe(true);
      expect(hiddenTexts(view)).toEqual(["Hidden one", "Hidden two", "Hidden three"]);
      const peer = new Y.Doc();
      try {
        Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
        peer.getXmlFragment("prosemirror").delete(2);
        Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
      } finally {
        peer.destroy();
      }
      expect(blockTexts(view.state.doc)).toEqual([
        "Folded",
        "Hidden one",
        "Hidden three",
        "Next",
        "Next body",
      ]);
      expect(foldedAt(view)).toEqual([]);
      expect(hiddenTexts(view)).toEqual([]);
    },
    { undo: "shared" }
  );
});

// Each peer move reaches the room as its cut, then its paste (`dispatchMove`): the blocks from
// `from` to `to` of the shared fragment, put back at `at` of the fragment the cut leaves.
for (const { name, from, to, at, result } of [
  {
    name: "a held block below the next section",
    from: 3,
    to: 4,
    at: 5,
    result: ["Folded", "Hidden one", "Hidden two", "Next", "Next body", "Hidden three"],
  },
  {
    name: "a held block to the top of its section",
    from: 3,
    to: 4,
    at: 1,
    result: ["Folded", "Hidden three", "Hidden one", "Hidden two", "Next", "Next body"],
  },
  {
    name: "the folded heading with its section below the next section",
    from: 0,
    to: 4,
    at: 2,
    result: ["Next", "Next body", "Folded", "Hidden one", "Hidden two", "Hidden three"],
  },
]) {
  test(`a peer's move of ${name} opens the fold whole, after its cut and after its paste`, async () => {
    await withMarksEditor(
      peerFoldDocument,
      ({ view, ydoc }) => {
        caretIn(view, "Next body", 0);
        expect(toggleFold(view, paragraph(view.state.doc, "Folded").pos)).toBe(true);
        expect(hiddenTexts(view)).toEqual(["Hidden one", "Hidden two", "Hidden three"]);
        const peer = new Y.Doc();
        try {
          Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
          const fragment = peer.getXmlFragment("prosemirror");
          const copies = fragment.slice(from, to).map((element) => {
            if (!(element instanceof Y.XmlElement)) throw new Error("Missing peer block");
            return element.clone();
          });
          fragment.delete(from, to - from);
          Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
          expect(foldedAt(view)).toEqual([]);
          expect(hiddenTexts(view)).toEqual([]);
          fragment.insert(at, copies);
          Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
        } finally {
          peer.destroy();
        }
        expect(blockTexts(view.state.doc)).toEqual(result);
        expect(foldedAt(view)).toEqual([]);
        expect(hiddenTexts(view)).toEqual([]);
      },
      { undo: "shared" }
    );
  });
}

/** Fold the heading reading "Folded" in `peerFoldDocument`, with the caret in the next heading. */
function foldPeerSection(view: EditorView): void {
  caretIn(view, "Next", 0);
  expect(toggleFold(view, paragraph(view.state.doc, "Folded").pos)).toBe(true);
  expect(hiddenTexts(view)).toEqual(["Hidden one", "Hidden two", "Hidden three"]);
}

test("a peer's Enter inside a hidden paragraph opens the fold whole", async () => {
  await withMarksEditor(
    peerFoldDocument,
    ({ view, ydoc }) => {
      foldPeerSection(view);
      // The peer splits "Hidden two" after "Hidden ": its second half is a new block.
      fromPeer(ydoc, (fragment, peer) => {
        peerText(peer, 2).delete(7, 3);
        fragment.insert(3, [peerParagraph("two")]);
      });
      expect(blockTexts(view.state.doc)).toEqual([
        "Folded",
        "Hidden one",
        "Hidden ",
        "two",
        "Hidden three",
        "Next",
        "Next body",
      ]);
      expect(foldedAt(view)).toEqual([]);
      expect(hiddenTexts(view)).toEqual([]);
    },
    { undo: "shared" }
  );
});

test("a peer's new block right after a folded heading opens the fold whole", async () => {
  await withMarksEditor(
    peerFoldDocument,
    ({ view, ydoc }) => {
      foldPeerSection(view);
      fromPeer(ydoc, (fragment) => fragment.insert(1, [peerParagraph("Peer new")]));
      expect(blockTexts(view.state.doc)).toEqual([
        "Folded",
        "Peer new",
        "Hidden one",
        "Hidden two",
        "Hidden three",
        "Next",
        "Next body",
      ]);
      expect(foldedAt(view)).toEqual([]);
      expect(hiddenTexts(view)).toEqual([]);
    },
    { undo: "shared" }
  );
});

test("a peer's key move of a block into a folded section opens the fold whole after its paste", async () => {
  await withMarksEditor(
    peerFoldDocument,
    ({ view, ydoc }) => {
      foldPeerSection(view);
      // The peer moves "Next body" up past "Next", to the end of the folded section: the cut
      // takes it from the next section, and the paste puts it in the folded one.
      let moved: Y.XmlElement[] = [];
      fromPeer(ydoc, (fragment) => {
        moved = fragment.slice(5, 6).map((element) => {
          if (!(element instanceof Y.XmlElement)) throw new Error("Missing peer block");
          return element.clone();
        });
        fragment.delete(5, 1);
      });
      expect(hiddenTexts(view)).toEqual(["Hidden one", "Hidden two", "Hidden three"]);
      fromPeer(ydoc, (fragment) => fragment.insert(4, moved));
      expect(blockTexts(view.state.doc)).toEqual([
        "Folded",
        "Hidden one",
        "Hidden two",
        "Hidden three",
        "Next body",
        "Next",
      ]);
      expect(foldedAt(view)).toEqual([]);
      expect(hiddenTexts(view)).toEqual([]);
    },
    { undo: "shared" }
  );
});

test("a peer's typing inside a hidden paragraph keeps the fold closed", async () => {
  await withMarksEditor(
    peerFoldDocument,
    ({ view, ydoc }) => {
      foldPeerSection(view);
      fromPeer(ydoc, (_fragment, peer) => peerText(peer, 2).insert(10, " typed"));
      expect(foldedAt(view)).toEqual([paragraph(view.state.doc, "Folded").pos]);
      expect(hiddenTexts(view)).toEqual(["Hidden one", "Hidden two typed", "Hidden three"]);
    },
    { undo: "shared" }
  );
});

/** The blocks of the first batch of a progressive build, its first eight
 *  (`FIRST_BATCH_BLOCKS` in `src/progressive-build.ts`): the section of "Folded" runs to their
 *  end. */
const firstBatchTexts = [
  "Title",
  "Intro",
  "Folded",
  "Hidden one",
  "Hidden two",
  "Hidden three",
  "Hidden four",
  "Hidden five",
];

// A fold the reader makes while the document still loads. Each batch of the build after the
// first (`place` in `src/progressive-build.ts`) is the rest of the document arriving, not another
// reader's change: it opens no fold, and a folded section hides the blocks the batch adds to it.
for (const { name, rest, hidden } of [
  {
    name: "stays folded over the next batch's blocks in its section and shows a block after it",
    rest: "Hidden six\n\nHidden seven\n\n## After\n\nAfter body\n",
    hidden: [...firstBatchTexts.slice(3), "Hidden six", "Hidden seven"],
  },
  {
    name: "keeps its section and shows a next batch that starts with a heading of its level",
    rest: "## Next\n\nNext body\n",
    hidden: firstBatchTexts.slice(3),
  },
]) {
  test(`a heading folded while the document builds ${name}`, async () => {
    const { parseMarkdown } = await createHeadlessProof();
    const full = parseMarkdown(
      `# Title\n\nIntro\n\n## Folded\n\n${firstBatchTexts.slice(3).join("\n\n")}\n\n${rest}`
    );
    const ydoc = new Y.Doc();
    const fragment = ydoc.getXmlFragment("prosemirror");
    prosemirrorToYXmlFragment(full, fragment);
    try {
      await withDomWindow(async () => {
        const root = document.body.appendChild(document.createElement("div"));
        const held = Promise.withResolvers<"held">();
        const released = Promise.withResolvers<void>();
        const construction = await constructProofEditor(root, {
          betweenBatches: (batchesDone) => {
            if (batchesDone !== 1) return endOfTask();
            held.resolve("held");
            return released.promise;
          },
          heatMapMode: "hidden",
          onMarkClick: () => {},
          onMarkHover: () => {},
          user: { color: "#0369a1", name: "alice" },
          ydoc,
        });
        const { view } = construction;
        const building = construction.bind();
        try {
          expect(await Promise.race([held.promise, building.then(() => "ended" as const)])).toBe(
            "held"
          );
          expect(blockTexts(view.state.doc)).toEqual(firstBatchTexts);
          const folded = paragraph(view.state.doc, "Folded").pos;
          caretIn(view, "Intro", 0);
          expect(toggleFold(view, folded)).toBe(true);
          expect(hiddenTexts(view)).toEqual(firstBatchTexts.slice(3));
          released.resolve();
          await building;
          expect(blockTexts(view.state.doc)).toEqual(blockTexts(full));
          expect(everyBlockText(fragment)).toEqual(blockTexts(full));
          expect(view.state.doc.toJSON()).toEqual(
            view.state.schema.nodeFromJSON(yDocToProsemirrorJSON(ydoc)).toJSON()
          );
          expect(foldedAt(view)).toEqual([folded]);
          expect(hiddenTexts(view)).toEqual(hidden);
        } finally {
          await construction.destroy();
          released.resolve();
          await building;
        }
      });
    } finally {
      ydoc.destroy();
    }
  });
}

test("typing above a folded heading, the reader's and a peer's, moves the fold with it and hides the same blocks", async () => {
  await withMarksEditor(
    `Above\n\n${peerFoldDocument}`,
    ({ view, ydoc }) => {
      caretIn(view, "Above", 5);
      expect(toggleFold(view, paragraph(view.state.doc, "Folded").pos)).toBe(true);
      expect(hiddenTexts(view)).toEqual(["Hidden one", "Hidden two", "Hidden three"]);
      view.dispatch(view.state.tr.insertText(" typed"));
      expect(foldedAt(view)).toEqual([paragraph(view.state.doc, "Folded").pos]);
      expect(hiddenTexts(view)).toEqual(["Hidden one", "Hidden two", "Hidden three"]);
      fromPeer(ydoc, (_fragment, peer) => peerText(peer, 0).insert(0, "Peer "));
      expect(blockTexts(view.state.doc)).toEqual([
        "Peer Above typed",
        "Folded",
        "Hidden one",
        "Hidden two",
        "Hidden three",
        "Next",
        "Next body",
      ]);
      expect(foldedAt(view)).toEqual([paragraph(view.state.doc, "Folded").pos]);
      expect(hiddenTexts(view)).toEqual(["Hidden one", "Hidden two", "Hidden three"]);
    },
    { undo: "shared" }
  );
});

/** The texts of the large section `twoFoldsDocument` holds. */
const largeSection = Array.from({ length: 50 }, (_, index) => `Hidden ${index + 1}`);

/** A small section and a large one to fold, with visible blocks between and after them. The
 *  shared fragment holds "Before fold" at index 3, "Folded" at 4 and "Below" at `belowIndex`. */
const twoFoldsDocument = `## Top\n\nTop hidden\n\n## Between\n\nBefore fold\n\n## Folded\n\n${largeSection.join("\n\n")}\n\n## Below\n\nVisible below\n\nLast\n`;
const belowIndex = largeSection.length + 5;

/** The top-level blocks of `twoFoldsDocument`, with `between` in place of "Before fold" and
 *  `after` in place of "Visible below" and "Last". */
function twoFoldsTexts(between: string[], after: string[]): string[] {
  return ["Top", "Top hidden", "Between", ...between, "Folded", ...largeSection, "Below", ...after];
}

/** Fold "Top" and "Folded" in `twoFoldsDocument`, with the caret in "Between". */
function foldTwoSections(view: EditorView): void {
  caretIn(view, "Between", 0);
  expect(toggleFold(view, paragraph(view.state.doc, "Top").pos)).toBe(true);
  expect(toggleFold(view, paragraph(view.state.doc, "Folded").pos)).toBe(true);
  expect(hiddenTexts(view)).toEqual(["Top hidden", ...largeSection]);
}

/** The decorations of the top-level blocks the reader's folds hide, in document order. */
function topHidden(view: EditorView): readonly Decoration[] {
  return outlineFoldsKey.getState(view.state)?.decorations.top ?? [];
}

/** Runs `change`, then holds that both folds of `twoFoldsDocument` stay closed over the same
 *  blocks, and that the fold set was mapped through the change rather than built again: each
 *  decoration of a hidden block that ends before the change is still the same object, where a
 *  set built again makes every decoration anew. */
function keepsFoldsMapped(view: EditorView, change: () => void): void {
  const doc = view.state.doc;
  const drawn = topHidden(view);
  change();
  expect(foldedAt(view)).toEqual([
    paragraph(view.state.doc, "Top").pos,
    paragraph(view.state.doc, "Folded").pos,
  ]);
  expect(hiddenTexts(view)).toEqual(["Top hidden", ...largeSection]);
  const from = doc.content.findDiffStart(view.state.doc.content);
  if (from === null) throw new Error("The change changed nothing");
  const unmoved = drawn.filter((decoration) => decoration.to <= from);
  expect(unmoved.length).toBeGreaterThan(0);
  const now = topHidden(view);
  expect(unmoved.filter((decoration, index) => now[index] !== decoration)).toEqual([]);
}

/** A change outside every fold of `twoFoldsDocument`, as the reader makes it and as another
 *  reader's change brings it, with the top-level blocks it leaves. */
interface OutsideChange {
  change: string;
  texts: string[];
  reader(view: EditorView): void;
  peer(fragment: Y.XmlFragment): void;
}

const outsideChanges: OutsideChange[] = [
  {
    change: "Enter in a paragraph before a large folded section",
    texts: twoFoldsTexts(["Before ", "fold"], ["Visible below", "Last"]),
    reader(view) {
      caretIn(view, "Before fold", 7);
      expect(press(view, "Enter", {})).toBe(true);
    },
    peer(fragment) {
      peerTextAt(fragment, 3).delete(7, 4);
      fragment.insert(4, [peerParagraph("fold")]);
    },
  },
  {
    change: "Enter in a paragraph after a large folded section",
    texts: twoFoldsTexts(["Before fold"], ["Visible ", "below", "Last"]),
    reader(view) {
      caretIn(view, "Visible below", 8);
      expect(press(view, "Enter", {})).toBe(true);
    },
    peer(fragment) {
      peerTextAt(fragment, belowIndex + 1).delete(8, 5);
      fragment.insert(belowIndex + 2, [peerParagraph("below")]);
    },
  },
  {
    change: "deletion of a whole visible block after a large folded section",
    texts: twoFoldsTexts(["Before fold"], ["Last"]),
    reader(view) {
      const block = paragraph(view.state.doc, "Visible below");
      view.dispatch(view.state.tr.delete(block.pos, block.pos + block.node.nodeSize));
    },
    peer(fragment) {
      fragment.delete(belowIndex + 1, 1);
    },
  },
  {
    change: "paste of two blocks between two folded sections",
    // The paste's first block joins the paragraph the caret ends, and its second follows it.
    texts: twoFoldsTexts(["Before foldPasted one", "Pasted two"], ["Visible below", "Last"]),
    reader(view) {
      caretIn(view, "Before fold", "Before fold".length);
      withHTMLElementGlobal(() => pastePlainText(view, "Pasted one\n\nPasted two"));
    },
    peer(fragment) {
      peerTextAt(fragment, 3).insert("Before fold".length, "Pasted one");
      fragment.insert(4, [peerParagraph("Pasted two")]);
    },
  },
];

// A change that lies wholly outside every fold keeps each fold closed, and the fold set is mapped
// through it, not built again with a decoration for each block the folds hide.
for (const { change, texts, reader, peer } of outsideChanges) {
  test(`the reader's ${change} keeps every fold closed and maps the fold set without building it again`, async () => {
    await withMarksEditor(
      twoFoldsDocument,
      ({ view }) => {
        foldTwoSections(view);
        keepsFoldsMapped(view, () => reader(view));
        expect(blockTexts(view.state.doc)).toEqual(texts);
      },
      { undo: "shared" }
    );
  });

  test(`a peer's ${change} keeps every fold closed and maps the fold set without building it again`, async () => {
    await withMarksEditor(
      twoFoldsDocument,
      ({ view, ydoc }) => {
        foldTwoSections(view);
        keepsFoldsMapped(view, () => fromPeer(ydoc, peer));
        expect(blockTexts(view.state.doc)).toEqual(texts);
      },
      { undo: "shared" }
    );
  });
}

test("the reader's retyping of the heading that ends a folded section to a lower level walks the folds again, and the fold holds the blocks it held", async () => {
  await withMarksEditor(
    twoFoldsDocument,
    ({ view, ydoc }) => {
      foldTwoSections(view);
      const drawn = topHidden(view);
      const below = paragraph(view.state.doc, "Below");
      view.dispatch(
        view.state.tr.setNodeMarkup(below.pos, undefined, { ...below.node.attrs, level: 3 })
      );
      // The change starts at the block that ends the section, so the full walk decides, and
      // builds the set again: "Top hidden" is drawn by a new decoration.
      expect(topHidden(view)[0]).not.toBe(drawn[0]);
      // The section now runs to the document's end. The reader's own change keeps the fold
      // closed over the blocks it held, and the blocks the section gained stay drawn.
      expect(foldedAt(view)).toEqual([
        paragraph(view.state.doc, "Top").pos,
        paragraph(view.state.doc, "Folded").pos,
      ]);
      expect(hiddenTexts(view)).toEqual(["Top hidden", ...largeSection]);
      // A peer's Enter in a block the section gained puts a block in the folded section, which
      // opens the fold.
      fromPeer(ydoc, (fragment) => {
        peerTextAt(fragment, belowIndex + 1).delete(8, 5);
        fragment.insert(belowIndex + 2, [peerParagraph("below")]);
      });
      expect(blockTexts(view.state.doc).slice(belowIndex)).toEqual([
        "Below",
        "Visible ",
        "below",
        "Last",
      ]);
      expect(foldedAt(view)).toEqual([paragraph(view.state.doc, "Top").pos]);
      expect(hiddenTexts(view)).toEqual(["Top hidden"]);
    },
    { undo: "shared" }
  );
});

test("a peer's retyping of the heading that ends a folded section to a lower level opens the fold, whose section gained blocks", async () => {
  await withMarksEditor(
    twoFoldsDocument,
    ({ view, ydoc }) => {
      foldTwoSections(view);
      // A number, as the schema's `level` is and as y-prosemirror writes it from a heading node;
      // Yjs types an element's attributes as strings unless told otherwise.
      fromPeer(ydoc, (fragment) =>
        (
          peerElement(fragment, belowIndex) as Y.XmlElement<Record<string, string | number>>
        ).setAttribute("level", 3)
      );
      expect(view.state.doc.child(belowIndex).attrs.level).toBe(3);
      expect(foldedAt(view)).toEqual([paragraph(view.state.doc, "Top").pos]);
      expect(hiddenTexts(view)).toEqual(["Top hidden"]);
    },
    { undo: "shared" }
  );
});

test("a peer's Enter inside a large folded section opens that fold and keeps the other closed", async () => {
  await withMarksEditor(
    twoFoldsDocument,
    ({ view, ydoc }) => {
      foldTwoSections(view);
      // The peer splits "Hidden 25" after "Hidden ": its second half is a new block.
      fromPeer(ydoc, (fragment) => {
        peerTextAt(fragment, 29).delete(7, 2);
        fragment.insert(30, [peerParagraph("25")]);
      });
      expect(blockTexts(view.state.doc).slice(28, 32)).toEqual([
        "Hidden 24",
        "Hidden ",
        "25",
        "Hidden 26",
      ]);
      expect(foldedAt(view)).toEqual([paragraph(view.state.doc, "Top").pos]);
      expect(hiddenTexts(view)).toEqual(["Top hidden"]);
    },
    { undo: "shared" }
  );
});

test("a peer's deletion that collapses the reader's selection inside a hidden paragraph opens the fold", async () => {
  await withMarksEditor(
    peerFoldDocument,
    ({ view, ydoc }) => {
      foldPeerSection(view);
      // A selection over "two" in a hidden paragraph: the caret rule leaves a range alone.
      const hidden = paragraph(view.state.doc, "Hidden two");
      view.dispatch(
        view.state.tr.setSelection(
          TextSelection.create(view.state.doc, hidden.pos + 8, hidden.pos + 11)
        )
      );
      expect(foldedAt(view)).toEqual([paragraph(view.state.doc, "Folded").pos]);
      // The peer deletes "two", and the reader's selection collapses to a caret inside it.
      fromPeer(ydoc, (_fragment, peer) => peerText(peer, 2).delete(7, 3));
      expect(view.state.selection.empty).toBe(true);
      expect(foldedAt(view)).toEqual([]);
      expect(hiddenTexts(view)).toEqual([]);
    },
    { undo: "shared" }
  );
});

const peerItemDocument = "- Parent\n\n  First child\n\n  Second child\n\n- Next item\n";

/** Fold the list item reading "Parent" in `peerItemDocument`, with the caret in the next item. */
function foldPeerItem(view: EditorView): void {
  caretIn(view, "Next item", 0);
  expect(toggleFold(view, listItem(view.state.doc, "Parent").pos)).toBe(true);
  expect(hiddenTexts(view)).toEqual(["First child", "Second child"]);
}

/** The element at `path`, a list of child indices, in a peer's copy of the shared fragment. */
function peerElement(fragment: Y.XmlFragment, ...path: number[]): Y.XmlElement {
  let element: Y.XmlFragment | Y.XmlElement = fragment;
  for (const index of path) {
    const child: Y.XmlElement | Y.XmlText = element.get(index);
    if (!(child instanceof Y.XmlElement)) throw new Error(`Missing peer element ${path}`);
    element = child;
  }
  if (!(element instanceof Y.XmlElement)) throw new Error("Missing peer element path");
  return element;
}

/** The text of the paragraph at `path` in a peer's copy of the shared fragment. */
function peerTextAt(fragment: Y.XmlFragment, ...path: number[]): Y.XmlText {
  const text = peerElement(fragment, ...path).get(0);
  if (!(text instanceof Y.XmlText)) throw new Error(`Missing peer text ${path}`);
  return text;
}

test("a peer's new child inside a folded list item opens the fold whole", async () => {
  await withMarksEditor(
    peerItemDocument,
    ({ view, ydoc }) => {
      foldPeerItem(view);
      fromPeer(ydoc, (fragment) =>
        peerElement(fragment, 0, 0).insert(3, [peerParagraph("Third child")])
      );
      expect(listItem(view.state.doc, "Parent").node.textContent).toBe(
        "ParentFirst childSecond childThird child"
      );
      expect(foldedAt(view)).toEqual([]);
      expect(hiddenTexts(view)).toEqual([]);
    },
    { undo: "shared" }
  );
});

test("a peer's deletion of a hidden child of a folded list item opens the fold whole", async () => {
  await withMarksEditor(
    peerItemDocument,
    ({ view, ydoc }) => {
      foldPeerItem(view);
      fromPeer(ydoc, (fragment) => peerElement(fragment, 0, 0).delete(1));
      expect(listItem(view.state.doc, "Parent").node.textContent).toBe("ParentSecond child");
      expect(foldedAt(view)).toEqual([]);
      expect(hiddenTexts(view)).toEqual([]);
    },
    { undo: "shared" }
  );
});

test("a peer's typing inside a hidden child of a folded list item keeps the fold closed", async () => {
  await withMarksEditor(
    peerItemDocument,
    ({ view, ydoc }) => {
      foldPeerItem(view);
      fromPeer(ydoc, (fragment) => peerTextAt(fragment, 0, 0, 1).insert(11, " typed"));
      expect(foldedAt(view)).toEqual([listItem(view.state.doc, "Parent").pos]);
      expect(hiddenTexts(view)).toEqual(["First child typed", "Second child"]);
    },
    { undo: "shared" }
  );
});

/** A peer's new list item reading `text`, with the attributes of the list item `like` and block
 *  IDs of its own: the item a peer's Enter at the end of `like` makes, with their typing. */
function peerListItem(like: Y.XmlElement, text: string): Y.XmlElement {
  const item = new Y.XmlElement("list_item");
  for (const [name, value] of Object.entries(like.getAttributes())) {
    if (value !== undefined) item.setAttribute(name, value);
  }
  item.setAttribute("blockId", `peer-item-${text.replaceAll(" ", "-")}`);
  item.insert(0, [peerParagraph(text)]);
  return item;
}

test("a peer's Enter inside a hidden child of a folded list item opens the fold whole", async () => {
  await withMarksEditor(
    "- Parent\n  - Child one\n  - Child two\n\nAfter\n",
    ({ view, ydoc }) => {
      caretIn(view, "After", 0);
      expect(toggleFold(view, listItem(view.state.doc, "Parent").pos)).toBe(true);
      expect(hiddenTexts(view)).toEqual(["Child oneChild two"]);
      // The peer's Enter after "Child two" makes an item in the nested list the fold hides.
      fromPeer(ydoc, (fragment) => {
        const nested = peerElement(fragment, 0, 0, 1);
        nested.insert(2, [peerListItem(peerElement(nested, 1), "Child new")]);
      });
      expect(listItem(view.state.doc, "Parent").node.textContent).toBe(
        "ParentChild oneChild twoChild new"
      );
      expect(foldedAt(view)).toEqual([]);
      expect(hiddenTexts(view)).toEqual([]);
    },
    { undo: "shared" }
  );
});

const peerNestedDocument = "# Folded\n\nIntro\n\n- One\n  - Nested one\n  - Nested two\n\n# Next\n";

/** Fold the heading reading "Folded" in `peerNestedDocument`, with the caret in the next
 *  heading. The shared fragment holds the list at index 2, and its nested list at 2, 0, 1. */
function foldNestedSection(view: EditorView): void {
  caretIn(view, "Next", 0);
  expect(toggleFold(view, paragraph(view.state.doc, "Folded").pos)).toBe(true);
  expect(hiddenTexts(view)).toEqual(["Intro", "OneNested oneNested two"]);
}

test("a peer's Enter inside a hidden nested list item of a folded section opens the fold whole", async () => {
  await withMarksEditor(
    peerNestedDocument,
    ({ view, ydoc }) => {
      foldNestedSection(view);
      fromPeer(ydoc, (fragment) => {
        const nested = peerElement(fragment, 2, 0, 1);
        nested.insert(2, [peerListItem(peerElement(nested, 1), "Nested new")]);
      });
      expect(blockTexts(view.state.doc)).toEqual([
        "Folded",
        "Intro",
        "OneNested oneNested twoNested new",
        "Next",
      ]);
      expect(foldedAt(view)).toEqual([]);
      expect(hiddenTexts(view)).toEqual([]);
    },
    { undo: "shared" }
  );
});

test("a peer's deletion of a nested hidden block opens the fold whole", async () => {
  await withMarksEditor(
    peerNestedDocument,
    ({ view, ydoc }) => {
      foldNestedSection(view);
      fromPeer(ydoc, (fragment) => peerElement(fragment, 2, 0, 1).delete(0));
      expect(blockTexts(view.state.doc)).toEqual(["Folded", "Intro", "OneNested two", "Next"]);
      expect(foldedAt(view)).toEqual([]);
      expect(hiddenTexts(view)).toEqual([]);
    },
    { undo: "shared" }
  );
});

test("a peer's typing inside a hidden nested list item keeps the fold closed", async () => {
  await withMarksEditor(
    peerNestedDocument,
    ({ view, ydoc }) => {
      foldNestedSection(view);
      fromPeer(ydoc, (fragment) => peerTextAt(fragment, 2, 0, 1, 1, 0).insert(10, " typed"));
      expect(foldedAt(view)).toEqual([paragraph(view.state.doc, "Folded").pos]);
      expect(hiddenTexts(view)).toEqual(["Intro", "OneNested oneNested two typed"]);
    },
    { undo: "shared" }
  );
});

test("typing above a folded section that holds a folded list item, the reader's and a peer's, keeps every hidden block's drawn element untouched", async () => {
  await withMarksEditor(
    `Above\n\n${peerNestedDocument}`,
    ({ view, ydoc }) => {
      caretIn(view, "Above", 5);
      expect(toggleFold(view, listItem(view.state.doc, "One").pos)).toBe(true);
      expect(toggleFold(view, paragraph(view.state.doc, "Folded").pos)).toBe(true);
      // The section's blocks are on the top level, and the item's nested list is below it.
      const texts = ["Intro", "OneNested oneNested two", "Nested oneNested two"];
      expect(hiddenTexts(view)).toEqual(texts);
      const drawn = [...view.dom.querySelectorAll("[data-outline-hidden]")];
      const writes = new window.MutationObserver(() => {});
      writes.observe(view.dom, { attributes: true, subtree: true });
      const untouched = () => {
        expect(foldedAt(view)).toEqual([
          listItem(view.state.doc, "One").pos,
          paragraph(view.state.doc, "Folded").pos,
        ]);
        expect(hiddenTexts(view)).toEqual(texts);
        const now = [...view.dom.querySelectorAll("[data-outline-hidden]")];
        expect(now.every((element, index) => element === drawn[index])).toBe(true);
        const rewritten = writes
          .takeRecords()
          .filter((record) => drawn.some((element) => element === record.target));
        expect(rewritten).toEqual([]);
      };
      view.dispatch(view.state.tr.insertText(" typed"));
      untouched();
      fromPeer(ydoc, (_fragment, peer) => peerText(peer, 0).insert(0, "Peer "));
      expect(view.state.doc.firstChild?.textContent).toBe("Peer Above typed");
      untouched();
      writes.disconnect();
    },
    { undo: "shared" }
  );
});

test("the reader's own Enter at the end of a folded heading's line keeps the fold closed with the new block visible", async () => {
  await withMarksEditor(
    "# Heading\n\nFirst hidden\n\nSecond hidden\n\n# Next\n",
    ({ view }) => {
      insertBelowFoldedHeading(view);
      expect(foldedAt(view)).toEqual([paragraph(view.state.doc, "Heading").pos]);
      const inserted = view.nodeDOM(paragraph(view.state.doc, "Inserted").pos);
      if (!(inserted instanceof window.Element)) throw new Error("Missing inserted block");
      expect(inserted.closest("[hidden]")).toBeNull();
    },
    { undo: "shared" }
  );
});

/** The text of each top-level block, in order. */
function blockTexts(doc: Node): string[] {
  return doc.children.map((node) => node.textContent);
}

/** A peer's paragraph text at `index` of the shared fragment. */
function peerText(peer: Y.Doc, index: number): Y.XmlText {
  const element = peer.getXmlFragment("prosemirror").get(index);
  if (!(element instanceof Y.XmlElement)) throw new Error(`Missing peer block ${index}`);
  const text = element.get(0);
  if (!(text instanceof Y.XmlText)) throw new Error(`Missing peer text ${index}`);
  return text;
}

test("a peer's concurrent edit to the block a move passes stays in that block", async () => {
  await withMarksEditor(
    "First\n\nMove me\n\nLast\n",
    ({ view, ydoc }) => {
      const peer = new Y.Doc();
      try {
        Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
        // The peer types in "Last" before it has seen the move: the two edits are concurrent.
        const last = peerText(peer, 2);
        expect(last.toString()).toBe("Last");
        last.insert(last.length, " typed by peer");
        select(view, "Move me");
        expect(press(view, "ArrowDown", { altKey: true, shiftKey: true })).toBe(true);
        expect(blockTexts(view.state.doc)).toEqual(["First", "Last", "Move me"]);
        Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
        Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
        expect(blockTexts(view.state.doc)).toEqual(["First", "Last typed by peer", "Move me"]);
      } finally {
        peer.destroy();
      }
    },
    { undo: "shared" }
  );
});

test("Undo of a move keeps a peer's later edit in the block the peer typed it in", async () => {
  await withMarksEditor(
    "First\n\nMove me\n\nLast\n",
    ({ view, ydoc }) => {
      const peer = new Y.Doc();
      try {
        select(view, "Move me");
        expect(press(view, "ArrowDown", { altKey: true, shiftKey: true })).toBe(true);
        Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
        const moved = peerText(peer, 2);
        expect(moved.toString()).toBe("Move me");
        moved.insert(moved.length, " plus peer");
        Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer));
        expect(blockTexts(view.state.doc)).toEqual(["First", "Last", "Move me plus peer"]);
        expect(press(view, "z", { ctrlKey: true })).toBe(true);
        expect(blockTexts(view.state.doc)).toEqual(["First", "Move me plus peer", "Last"]);
      } finally {
        peer.destroy();
      }
    },
    { undo: "shared" }
  );
});

test("a folded heading moved by key carries the section it hides and stays folded", async () => {
  await withMarksEditor(
    "# Alpha\n\nAlpha body\n\n# Beta\n\nBeta body\n\n# Gamma\n\nGamma body\n",
    ({ view }) => {
      expect(toggleFold(view, paragraph(view.state.doc, "Beta").pos)).toBe(true);
      select(view, "Beta");
      expect(press(view, "ArrowUp", { altKey: true, shiftKey: true })).toBe(true);
      expect(blockTexts(view.state.doc)).toEqual([
        "Beta",
        "Beta body",
        "Alpha",
        "Alpha body",
        "Gamma",
        "Gamma body",
      ]);
      const hidden = [...view.dom.querySelectorAll("[data-outline-hidden]")].map(
        (element) => element.textContent
      );
      expect(hidden).toEqual(["Beta body"]);
    },
    { undo: "shared" }
  );
});

test("Mod-K over an existing link shows its address in the box", async () => {
  await withMarksEditor(
    "Read [the docs](https://example.com/old) now.\n",
    ({ view }) => {
      const block = paragraph(view.state.doc, "Read the docs now.");
      const from = block.pos + 1 + "Read ".length;
      view.dispatch(
        view.state.tr.setSelection(
          TextSelection.create(view.state.doc, from, from + "the docs".length)
        )
      );
      view.focus();
      expect(press(view, "k", { ctrlKey: true })).toBe(true);
      const input = document.querySelector<HTMLInputElement>(".proof-link-box input");
      expect(input?.value).toBe("https://example.com/old");
    },
    { undo: "shared" }
  );
});
