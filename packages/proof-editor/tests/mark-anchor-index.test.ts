import { expect, spyOn, test } from "bun:test";
import { Schema } from "@milkdown/kit/prose/model";
import { EditorState } from "@milkdown/kit/prose/state";
import { type Decoration, DecorationSet } from "@milkdown/kit/prose/view";
import { createMarkAnchorIndex } from "../src/mark-anchor-index";
import { withMarksEditor } from "./marks-editor";

const schema = new Schema({
  nodes: {
    doc: { content: "paragraph+" },
    paragraph: { content: "text*" },
    text: {},
  },
  marks: { proofComment: { attrs: { id: {} } } },
});

function documentOf(size: number) {
  return schema.node(
    "doc",
    null,
    Array.from({ length: size }, (_, index) => {
      const comment = schema.marks.proofComment.create({ id: `comment-${index}` });
      return schema.node(
        "paragraph",
        null,
        schema.text("Word", index % 100 === 0 ? [comment] : [])
      );
    })
  );
}

test.each(["local edit", "remote replacement"] as const)(
  "one character in 10,000 blocks updates only the edited block's mark ranges: %s",
  (origin) => {
    let visited = 0;
    const anchors = createMarkAnchorIndex(() => {
      visited++;
    });
    const before = EditorState.create({ doc: documentOf(10_000) });
    anchors.read(before.doc);
    expect(anchors.read(before.doc)).toHaveLength(100);
    visited = 0;
    const edit = before.tr.insertText("x", 29_995);
    const change =
      origin === "remote replacement"
        ? before.tr.replaceWith(0, before.doc.content.size, edit.doc.content)
        : edit;
    anchors.note(change);
    const after = anchors.read(change.doc);
    expect(after).toHaveLength(100);
    expect(after.find(({ id }) => id === "comment-5000")).toMatchObject({
      from: 30_002,
      to: 30_006,
    });
    expect(visited).toBeGreaterThan(0);
    expect(visited).toBeLessThanOrEqual(4);
  }
);

test("a mark-only transaction removes just the affected run", () => {
  const anchors = createMarkAnchorIndex();
  const before = EditorState.create({ doc: documentOf(1) });
  expect(anchors.read(before.doc)).toHaveLength(1);
  const change = before.tr.removeMark(2, 4, schema.marks.proofComment);
  anchors.note(change);
  expect(anchors.read(change.doc).map(({ from, to }) => [from, to])).toEqual([
    [1, 2],
    [4, 5],
  ]);
});

test("the newest overlapping replacement wins and reflects metadata updates without an edit", async () => {
  await withMarksEditor("The quick fox", ({ handle, view }) => {
    const { state } = view;
    const suggestion = state.schema.marks.proofSuggestion;
    const first = suggestion.create({ id: "first", by: "ai:tester", kind: "replace" });
    const second = suggestion.create({ id: "second", by: "ai:tester", kind: "replace" });
    view.dispatch(state.tr.addMark(5, 10, first).addMark(5, 10, second));
    function setReplacement(content: string) {
      handle.applyRemoteMarks(
        {
          first: {
            kind: "replace",
            by: "ai:tester",
            content: "older",
            createdAt: "2000-01-01T00:00:00Z",
            status: "pending",
          },
          second: {
            kind: "replace",
            by: "ai:tester",
            content,
            createdAt: "2000-01-02T00:00:00Z",
            status: "pending",
          },
        },
        { hydrateAnchors: false }
      );
      return Array.from(
        view.dom.querySelectorAll(".mark-replace-insert"),
        (widget) => widget.textContent
      );
    }
    expect(setReplacement("newer")).toEqual(["newer"]);
    const doc = view.state.doc;
    expect(setReplacement("revised")).toEqual(["revised"]);
    expect(view.state.doc).toBe(doc);
  });
});

test("an unchanged comment's decoration moves without rebuilding the decoration tree of 10,000 blocks", async () => {
  const markdown = Array.from({ length: 10_000 }, (_, index) => `Paragraph ${index}`).join("\n\n");
  await withMarksEditor(markdown, ({ handle, view }) => {
    const { state } = view;
    expect(state.doc.childCount).toBe(10_000);
    const end = state.doc.resolve(0).posAtIndex(9_999) + 1;
    const mark = state.schema.marks.proofComment.create({ by: "human:tester", id: "comment" });
    view.dispatch(state.tr.addMark(end, end + 9, mark));
    handle.applyRemoteMarks(
      {
        comment: {
          kind: "comment",
          by: "human:tester",
          text: "Review this",
          createdAt: "2000-01-01T00:00:00Z",
        },
      },
      { hydrateAnchors: false }
    );
    const read = () => view.dom.querySelector('[data-mark-id="comment"]')?.textContent;
    expect(read()).toBe("Paragraph");
    const built = spyOn(DecorationSet, "create");
    try {
      const pos = view.state.doc.resolve(0).posAtIndex(4_999) + 1;
      view.dispatch(view.state.tr.insertText("x", pos));
      expect(view.state.doc.child(4_999).textContent).toBe("xParagraph 4999");
      expect(read()).toBe("Paragraph");
      const rechecked = built.mock.calls.reduce(
        (count, [doc, decorations]) => count + (decorations.length ? doc.childCount : 0),
        0
      );
      expect(rechecked).toBeLessThanOrEqual(4);
    } finally {
      built.mockRestore();
    }
  });
}, 90_000);

test("a letter typed beside its twin carries every decoration after it, removing and adding none", async () => {
  await withMarksEditor("Hello there", ({ handle, view }) => {
    const { state } = view;
    const mark = state.schema.marks.proofComment.create({ by: "human:tester", id: "comment" });
    view.dispatch(state.tr.addMark(7, 12, mark));
    handle.applyRemoteMarks(
      {
        comment: {
          kind: "comment",
          by: "human:tester",
          text: "Review this",
          createdAt: "2000-01-01T00:00:00Z",
        },
      },
      { hydrateAnchors: false }
    );
    const read = () => view.dom.querySelector('[data-mark-id="comment"]')?.textContent;
    expect(read()).toBe("there");
    // Each set's own calls null out the entries of the array they are handed, so the painted
    // decorations are read at the call.
    const painted = (decorations: readonly Decoration[]) =>
      decorations.flatMap(({ from, to, spec }) =>
        spec.paintKey === undefined ? [] : [`${from}:${to}:${spec.paintKey}`]
      );
    const removedPaint: string[] = [];
    const addedPaint: string[] = [];
    const { add, remove } = DecorationSet.prototype;
    const removed = spyOn(DecorationSet.prototype, "remove").mockImplementation(function (
      this: DecorationSet,
      decorations
    ) {
      removedPaint.push(...painted(decorations));
      return remove.call(this, decorations);
    });
    const added = spyOn(DecorationSet.prototype, "add").mockImplementation(function (
      this: DecorationSet,
      doc,
      decorations
    ) {
      addedPaint.push(...painted(decorations));
      return add.call(this, doc, decorations);
    });
    try {
      // "Hel" + "l" + "lo": the documents' two ends overlap by the repeated letters.
      view.dispatch(view.state.tr.insertText("l", 4));
      expect(view.state.doc.textContent).toBe("Helllo there");
      expect(read()).toBe("there");
      expect(removedPaint).toEqual([]);
      expect(addedPaint).toEqual([]);
    } finally {
      removed.mockRestore();
      added.mockRestore();
    }
  });
});
