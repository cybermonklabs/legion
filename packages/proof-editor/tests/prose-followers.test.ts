import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { withMarksEditor } from "./marks-editor";

const DOCUMENT = [
  "# One",
  "After one",
  "## Two",
  "After two",
  "### Three",
  "After three",
  "#### Four",
  "After four",
  "##### Five",
  "After five",
  "---",
  "After rule",
  "- ## Nested\n\n  After nested",
  "Last",
].join("\n\n");

function marked(view: EditorView): string[] {
  return Array.from(view.dom.querySelectorAll("[data-prose-follower]"), (block) => {
    expect(block.parentElement).toBe(view.dom);
    return block.textContent ?? "";
  });
}

function blockOf(view: EditorView, text: string): { pos: number; node: ProseMirrorNode } {
  let found: { pos: number; node: ProseMirrorNode } | undefined;
  view.state.doc.forEach((node, pos) => {
    if (node.textContent === text) found = { pos, node };
  });
  if (found === undefined) throw new Error(`no top-level block reads ${text}`);
  return found;
}

function setLevel(view: EditorView, text: string, level: number | string): void {
  const { pos, node } = blockOf(view, text);
  view.dispatch(view.state.tr.setNodeMarkup(pos, undefined, { ...node.attrs, level }));
}

test("the editable says it marks followers, and each top-level block right after a rule or a heading of level 2 to 4 is marked", async () => {
  await withMarksEditor(DOCUMENT, ({ view }) => {
    expect(view.dom.hasAttribute("data-prose-marks-followers")).toBe(true);
    expect(marked(view)).toEqual(["After two", "After three", "After four", "After rule"]);
  });
});

test("the marks follow a heading's new level and a block put between a heading and its follower", async () => {
  const withOne = ["After one", "After two", "After three", "After four", "After rule"];
  await withMarksEditor(DOCUMENT, ({ view }) => {
    setLevel(view, "One", 2);
    expect(marked(view)).toEqual(withOne);

    const two = blockOf(view, "Two");
    view.dispatch(
      view.state.tr.insert(
        two.pos + two.node.nodeSize,
        view.state.schema.nodes.paragraph.create(null, view.state.schema.text("Put in"))
      )
    );
    expect(marked(view)).toEqual([
      "After one",
      "Put in",
      "After three",
      "After four",
      "After rule",
    ]);

    const putIn = blockOf(view, "Put in");
    view.dispatch(view.state.tr.delete(putIn.pos, putIn.pos + putIn.node.nodeSize));
    expect(marked(view)).toEqual(withOne);

    setLevel(view, "Four", 5);
    expect(marked(view)).toEqual(["After one", "After two", "After three", "After rule"]);
  });
});

test("a heading whose level is stored as the text 2 draws as h2 and marks its follower", async () => {
  await withMarksEditor(DOCUMENT, ({ view }) => {
    setLevel(view, "One", "2");
    const drawn = Array.from(view.dom.children).find((block) => block.textContent === "One");
    expect(drawn?.tagName).toBe("H2");
    expect(marked(view)).toEqual([
      "After one",
      "After two",
      "After three",
      "After four",
      "After rule",
    ]);
  });
});

test("moving or retyping a heading changes its follower, and undo restores the mark", async () => {
  await withMarksEditor("## Heading\n\nFirst\n\nSecond", ({ press, view }) => {
    const heading = view.state.doc.child(0);
    const first = view.state.doc.child(1);
    expect(marked(view)).toEqual(["First"]);

    view.dispatch(view.state.tr.delete(0, heading.nodeSize).insert(first.nodeSize, heading));
    expect(marked(view)).toEqual(["Second"]);
    press("Mod-z");
    expect(marked(view)).toEqual(["First"]);

    view.dispatch(view.state.tr.setNodeMarkup(0, view.state.schema.nodes.paragraph, heading.attrs));
    expect(marked(view)).toEqual([]);
    press("Mod-z");
    expect(marked(view)).toEqual(["First"]);
  });
});
