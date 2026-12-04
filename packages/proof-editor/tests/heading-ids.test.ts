import { expect, spyOn, test } from "bun:test";
import { Editor, editorViewCtx, rootCtx } from "@milkdown/core";
import { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { EditorState } from "@milkdown/kit/prose/state";
import { EditorView } from "@milkdown/kit/prose/view";
import { commonmark } from "@milkdown/preset-commonmark";
import { withDomWindow } from "./dom-window";
import { withMarksEditor } from "./marks-editor";

function headings(view: EditorView) {
  return [...view.dom.querySelectorAll("h1, h2")].map((heading) => heading.id);
}

test("the live editor assigns the preset's ids to duplicate and nested headings", async () => {
  const source = "# Same Name\n\n> ## SAME NAME\n\n# Other\n\n# Same Name";
  const expected = await withDomWindow(async (window) => {
    const editor = await Editor.make()
      .config((ctx) => ctx.set(rootCtx, window.document.body as unknown as HTMLElement))
      .use(commonmark)
      .create();
    try {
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
    } finally {
      await editor.destroy();
    }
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
    await withMarksEditor("# Same Name", ({ view: live }) => {
      const { schema } = live.state;
      const plugin = live.state.plugins.find((candidate) => {
        const key = candidate.spec.key as { key?: string } | undefined;
        return key?.key?.startsWith("MILKDOWN_HEADING_ID$");
      });
      if (!plugin) throw new Error("the live editor did not install heading id sync");
      const heading = schema.node("heading", null, schema.text("Same Name"));
      const paragraph = schema.node("paragraph", null, schema.text("Words"));
      const original = schema.node("doc", null, [
        heading,
        ...Array(9_998).fill(paragraph),
        heading,
      ]);
      const mount = live.dom.ownerDocument.createElement("div");
      const view = new EditorView(mount, {
        state: EditorState.create({ doc: original, plugins: [plugin] }),
      });
      const nodesBetween = ProseMirrorNode.prototype.nodesBetween;
      let visited = 0;
      const scan = spyOn(ProseMirrorNode.prototype, "nodesBetween").mockImplementation(function (
        this: ProseMirrorNode,
        from,
        to,
        visit,
        startPos
      ) {
        nodesBetween.call(
          this,
          from,
          to,
          (node, pos, parent, index) => {
            visited++;
            return visit(node, pos, parent, index);
          },
          startPos
        );
      });
      try {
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
        expect(visited).toBeLessThanOrEqual(8);
      } finally {
        scan.mockRestore();
        view.destroy();
      }
    });
  },
  90_000
);
