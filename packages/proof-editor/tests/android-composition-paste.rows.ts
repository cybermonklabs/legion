import { describe, expect, test } from "bun:test";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import {
  BLOCKS,
  BY,
  blockOf,
  caretAtEndOf,
  DIRECTIVE,
  DOCUMENT,
  idOf,
  inputOf,
  selectBlock,
  withEditor,
} from "./block-id-paste-fixture";
import { blocks } from "./block-schema-fixture";
import { markedText } from "./mark-text";
import { cutSelection, pasteEvent, withHTMLElementGlobal } from "./paste";

describe("a paste during a composition on Android", () => {
  test("the editor's modules loaded under an Android user agent", () => {
    expect(navigator.userAgent).toMatch(/Android \d/);
  });

  test("a paste of a cut during a composition goes in at once and moves the cut's block with its id and comment", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const { pos } = blockOf(view.state.doc, "Beta gamma.");
      const { id } = comment(view, "Beta gamma.", BY, "", { from: pos + 1, to: pos + 12 });
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      caretAtEndOf(view, "End.");
      inputOf(view).composing = true;
      const event = withHTMLElementGlobal(() => pasteEvent(view, cut));

      expect(event.defaultPrevented).toBe(true);
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
      expect(markedText(view.state.doc, id)).toBe("Beta gamma.");
    });
  });

  test("a Shift paste of both formats during a composition goes in at once as its Markdown, with the id it writes", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      caretAtEndOf(view, "End.");
      inputOf(view).composing = true;
      inputOf(view).shiftKey = true;
      inputOf(view).lastKeyCode = 86;
      const event = withHTMLElementGlobal(() =>
        pasteEvent(view, { html: "<p>HTML words</p>", text: DIRECTIVE })
      );

      expect(event.defaultPrevented).toBe(true);
      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["callout", "Shifted."]]);
      expect(idOf(view.state.doc, "Shifted.")).toBe("k9");
      expect(view.state.doc.textContent).not.toContain("HTML words");
    });
  });
});
