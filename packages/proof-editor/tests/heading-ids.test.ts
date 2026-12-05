import { expect, test } from "bun:test";
import { Editor, editorViewCtx, rootCtx } from "@milkdown/core";
import { EditorState, Plugin } from "@milkdown/kit/prose/state";
import { EditorView } from "@milkdown/kit/prose/view";
import { commonmark, headingIdGenerator } from "@milkdown/preset-commonmark";
import type { Window } from "happy-dom";
import { createIndexedHeadingIds } from "../src/heading-ids";
import { withDomWindow } from "./dom-window";
import { withMarksEditor } from "./marks-editor";

function headings(view: EditorView) {
  return [...view.dom.querySelectorAll("h1, h2")].map((heading) => heading.id);
}

/** Runs `run` with an editor of the CommonMark preset alone, its own heading-id sync included. */
function withCommonmarkEditor<T>(run: (editor: Editor, window: Window) => T): Promise<T> {
  return withDomWindow(async (window) => {
    const editor = await Editor.make()
      .config((ctx) => ctx.set(rootCtx, window.document.body as unknown as HTMLElement))
      .use(commonmark)
      .create();
    try {
      return run(editor, window);
    } finally {
      await editor.destroy();
    }
  });
}

test("the live editor assigns the preset's ids to duplicate and nested headings", async () => {
  const source = "# Same Name\n\n> ## SAME NAME\n\n# Other\n\n# Same Name";
  const expected = await withCommonmarkEditor((editor) => {
    const view = editor.ctx.get(editorViewCtx);
    const { schema } = view.state;
    const heading = (text: string, level = 1) =>
      schema.node("heading", { level }, schema.text(text));
    view.dispatch(
      view.state.tr.replaceWith(0, view.state.doc.content.size, [
        heading("Same Name"),
        schema.node("blockquote", null, heading("SAME NAME", 2)),
        heading("Other"),
        heading("Same Name"),
      ])
    );
    return headings(view);
  });
  expect(expected).toEqual(["same-name", "same-name-#2", "other", "same-name-#3"]);
  await withMarksEditor(source, ({ view }) => {
    expect(headings(view)).toEqual(expected);
    const doc = view.state.doc;
    view.dispatch(view.state.tr.delete(0, doc.child(0).nodeSize));
    expect(headings(view)).toEqual(["same-name", "other", "same-name-#2"]);
    const nested = view.state.doc.firstChild?.firstChild;
    if (nested === undefined || nested === null) throw new Error("missing nested heading");
    view.dispatch(view.state.tr.insertText("New", 2, 2 + nested.textContent.length));
    expect(headings(view)).toEqual(["new", "other", "same-name"]);
  });
});

test.each(["local edit", "remote replacement"] as const)(
  "a character among 10,000 blocks leaves unchanged headings alone: %s",
  async (origin) => {
    await withCommonmarkEditor((editor, window) => {
      const { schema } = editor.ctx.get(editorViewCtx).state;
      let read = 0;
      const plugin = createIndexedHeadingIds(
        schema.nodes.heading,
        editor.ctx.get(headingIdGenerator.key),
        () => {
          read++;
        }
      );
      const heading = schema.node("heading", null, schema.text("Same Name"));
      const paragraph = schema.node("paragraph", null, schema.text("Words"));
      const original = schema.node("doc", null, [
        heading,
        ...Array(9_998).fill(paragraph),
        heading,
      ]);
      const mount = window.document.createElement("div") as unknown as HTMLElement;
      const view = new EditorView(mount, {
        state: EditorState.create({ doc: original, plugins: [plugin] }),
      });
      try {
        // The first draw reads the headings of every block, and the count sees each one.
        expect(read).toBe(10_000);
        read = 0;
        const { state } = view;
        const edit = state.tr.insertText("x", heading.nodeSize + 4_998 * paragraph.nodeSize + 1);
        view.dispatch(
          origin === "local edit"
            ? edit
            : state.tr.replaceWith(0, state.doc.content.size, edit.doc.content)
        );
        expect(view.state.doc.childCount).toBe(10_000);
        expect(view.state.doc.child(4_999).textContent).toBe("xWords");
        expect(headings(view)).toEqual(["same-name", "same-name-#2"]);
        expect(read).toBeGreaterThan(0);
        expect(read).toBeLessThanOrEqual(2);
      } finally {
        view.destroy();
      }
    });
  },
  90_000
);

// Dispatch's row editor refuses every edit of the editor's own while it holds no block
// (`holdEditsToBlock`), the plugin's id write among them; an editor may also undo the write in a
// transaction it appends. Either way the editor updates the plugin's view again with a document
// that reads as the one the write started from.
test.each(["refuses", "undoes"] as const)(
  "an editor that %s the heading id's write is asked for it once per change, and a later change writes it once the editor takes it",
  async (answer) => {
    await withCommonmarkEditor((editor, window) => {
      const { schema } = editor.ctx.get(editorViewCtx).state;
      let holding = true;
      let writes = 0;
      const hold = new Plugin({
        filterTransaction: (transaction) => {
          const write = transaction.docChanged && transaction.getMeta("addToHistory") === false;
          if (write) writes++;
          return !(write && holding && answer === "refuses");
        },
        appendTransaction: (transactions, before, after) =>
          holding &&
          answer === "undoes" &&
          transactions.some((transaction) => transaction.getMeta("addToHistory") === false)
            ? after.tr.replaceWith(0, after.doc.content.size, before.doc.content)
            : null,
      });
      const plugin = createIndexedHeadingIds(
        schema.nodes.heading,
        editor.ctx.get(headingIdGenerator.key)
      );
      const mount = window.document.createElement("div") as unknown as HTMLElement;
      const view = new EditorView(mount, {
        state: EditorState.create({
          doc: schema.node("doc", null, [
            schema.node("heading", null, schema.text("Same Name")),
            schema.node("paragraph", null, schema.text("Words")),
          ]),
          plugins: [plugin, hold],
        }),
      });
      try {
        const id = () => view.state.doc.child(0).attrs.id;
        expect(writes, "the first draw asked for the heading's id more than once").toBe(1);
        expect(id()).toBe("");
        view.dispatch(view.state.tr.insertText("New ", 1));
        expect(writes, "the heading's edit asked for its id more than once").toBe(2);
        expect(id()).toBe("");
        holding = false;
        view.dispatch(view.state.tr.insertText("!", view.state.doc.content.size - 1));
        expect(writes, "the paragraph's edit did not ask again for the id it owes").toBe(3);
        expect(id()).toBe("new-same-name");
      } finally {
        view.destroy();
      }
    });
  }
);
