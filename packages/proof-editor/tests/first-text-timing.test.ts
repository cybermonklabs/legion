import { expect, test } from "bun:test";
import { undoDepth } from "@milkdown/kit/prose/history";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { createProofEditor } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { withDomWindow } from "./dom-window";

test("the first text block with words carries the host's Element Timing mark, moved by an edit and absent without one", async () => {
  const { parseMarkdown } = await createHeadlessProof();
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(
    parseMarkdown("---\n\n# Title of the spec\n\nThe first paragraph.\n"),
    ydoc.getXmlFragment("prosemirror")
  );
  await withDomWindow(async (win) => {
    const root = win.document.body.appendChild(win.document.createElement("div"));
    const handle = await createProofEditor(root as unknown as HTMLElement, {
      firstTextTiming: "issue-panel-content",
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      user: { color: "#0369a1", name: "alice" },
      ydoc,
    });
    const { view } = handle;
    try {
      const depth = undoDepth(view.state);
      const marked = () => [...view.dom.querySelectorAll("[elementtiming]")];
      expect(marked().map((element) => [element.tagName, element.textContent])).toEqual([
        ["H1", "Title of the spec"],
      ]);
      expect(marked()[0]?.getAttribute("elementtiming")).toBe("issue-panel-content");
      expect(undoDepth(view.state), "the mark took an undo step").toBe(depth);

      // The heading emptied, the mark moves to the paragraph, the first block that holds words.
      let heading: { from: number; to: number } | undefined;
      view.state.doc.descendants((node, pos) => {
        if (heading === undefined && node.type.name === "heading") {
          heading = { from: pos + 1, to: pos + 1 + node.content.size };
        }
        return heading === undefined;
      });
      if (heading === undefined) throw new Error("the editor holds no heading");
      view.dispatch(view.state.tr.delete(heading.from, heading.to));
      expect(marked().map((element) => element.textContent)).toEqual(["The first paragraph."]);
    } finally {
      await handle.destroy();
    }

    const plain = win.document.body.appendChild(win.document.createElement("div"));
    const unmarked = await createProofEditor(plain as unknown as HTMLElement, {
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      user: { color: "#0369a1", name: "alice" },
      ydoc: new Y.Doc(),
    });
    try {
      unmarked.view.dispatch(unmarked.view.state.tr.insertText("words", 1));
      expect(unmarked.view.dom.querySelector("[elementtiming]")).toBeNull();
    } finally {
      await unmarked.destroy();
    }
  });
});
