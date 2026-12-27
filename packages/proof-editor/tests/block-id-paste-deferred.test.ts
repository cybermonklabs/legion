import { describe, expect, test } from "bun:test";
import { settled, until } from "@legion/test-fixtures/wait";
import { TextSelection } from "@milkdown/kit/prose/state";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import { afterTheComposition } from "../src/progressive-build";
import {
  BLOCKS,
  BY,
  blockOf,
  caretAtEndOf,
  caretAtTheEnd,
  cellIds,
  closedSlice,
  DIRECTIVE,
  DOCUMENT,
  endTheComposition,
  everyBlock,
  holdersOf,
  idOf,
  inputOf,
  offerToTheDomHandlers,
  paragraph,
  selectBlock,
  withEditor,
} from "./block-id-paste-fixture";
import { blocks } from "./block-schema-fixture";
import { markedText } from "./mark-text";
import {
  cellHolding,
  clipboardPasteEvent,
  cutSelection,
  endOfText,
  pasteEvent,
  placeCaret,
  selectCells,
  serializedSelection,
  withHTMLElementGlobalUntil,
} from "./paste";

describe("a paste the editor puts off", () => {
  test("a paste during a composition is pasted after it ends, with a new id and no copied mark", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      const beta = blockOf(view.state.doc, "Beta gamma.").pos;
      const { id } = comment(view, "Beta gamma.", BY, "", { from: beta + 1, to: beta + 12 });
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, beta + 6, beta + 11))
      );
      const gamma = serializedSelection(view);
      const other = closedSlice(view, [paragraph(view, "Other words.", "other")]);
      caretAtEndOf(view, "End.");
      const before = view.state.doc;
      inputOf(view).composing = true;
      const event = clipboardPasteEvent({ html: other.html + gamma.html, text: "Other words." });
      offerToTheDomHandlers(view, event);
      expect(event.defaultPrevented).toBe(true);
      expect(view.state.doc.eq(before)).toBe(true);
      await endTheComposition(view);

      expect(blockOf(view.state.doc, "Other words.").node.attrs.blockId).not.toBe("other");
      expect(markedText(view.state.doc, id)).toBe("Beta gamma.");
    });
  });

  test("a paste into a code block during a composition is pasted as text after it ends, with no copied mark", async () => {
    await withEditor("Beta gamma.\n\n```\nx\n```\n", async ({ view }) => {
      const { id } = comment(view, "Beta gamma.", BY, "", { from: 1, to: 12 });
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 6, 11)));
      const gamma = serializedSelection(view);
      placeCaret(view, endOfText(view.state.doc, "x"));
      inputOf(view).composing = true;
      offerToTheDomHandlers(view, clipboardPasteEvent({ html: gamma.html, text: "gamma" }));
      await endTheComposition(view);

      const code = blockOf(view.state.doc, "xgamma").node;
      expect(code.type.name).toBe("code_block");
      let marked = false;
      code.descendants((node) => {
        marked ||= node.marks.some((mark) => mark.attrs.id === id);
        return true;
      });
      expect(marked).toBe(false);
      expect(markedText(view.state.doc, id)).toBe("Beta gamma.");
    });
  });

  test("two paragraphs pasted into a code block during a composition are pasted as its text", async () => {
    await withEditor("Alpha.\n\nBeta gamma.\n\n```\nx\n```\n", async ({ view }) => {
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, 1, 13)));
      const copy = serializedSelection(view);
      placeCaret(view, endOfText(view.state.doc, "x"));
      inputOf(view).composing = true;
      offerToTheDomHandlers(view, clipboardPasteEvent({ html: copy.html, text: copy.text }));
      await endTheComposition(view);

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Beta gamma."],
        ["code_block", "xAlpha.\n\nBeta\n"],
      ]);
    });
  });

  test("a paste without Shift during a composition in a code block keeps its HTML where the caret has left the code block when the composition ends", async () => {
    await withEditor(`${DOCUMENT}\n\`\`\`\nx\n\`\`\`\n`, async ({ view }) => {
      placeCaret(view, endOfText(view.state.doc, "x"));
      inputOf(view).composing = true;
      offerToTheDomHandlers(
        view,
        clipboardPasteEvent({ html: "<p>HTML words</p>", text: DIRECTIVE })
      );
      caretAtEndOf(view, "End.");
      await endTheComposition(view);

      expect(view.state.doc.textContent).toContain("HTML words");
      expect(blocks(view.state.doc).map(([type]) => type)).not.toContain("callout");
    });
  });

  test("a Shift paste during a composition of a clipboard that holds HTML alone pastes its HTML", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      caretAtEndOf(view, "End.");
      inputOf(view).composing = true;
      inputOf(view).shiftKey = true;
      inputOf(view).lastKeyCode = 86;
      offerToTheDomHandlers(view, clipboardPasteEvent({ html: "<p>HTML words</p>" }));
      inputOf(view).shiftKey = false;
      await endTheComposition(view);

      expect(view.state.doc.textContent).toContain("HTML words");
    });
  });

  test("a grid paste during a composition writes the same cells as one outside it", async () => {
    await withEditor("| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n", async ({ view }) => {
      const cut = ["A1", "A2"].map((text) => cellIds(view, text).paragraph);
      await withHTMLElementGlobalUntil(async () => {
        const { doc } = view.state;
        selectCells(view, cellHolding(doc, "A1"), cellHolding(doc, "A2"));
        const clipboard = cutSelection(view);
        selectCells(view, cellHolding(view.state.doc, "B1"), cellHolding(view.state.doc, "B2"));
        inputOf(view).composing = true;
        offerToTheDomHandlers(view, clipboardPasteEvent(clipboard));
        await endTheComposition(view);
      });

      const row = view.state.doc.firstChild?.child(2);
      expect(row?.textContent).toBe("A1A2");
      expect([0, 1].map((column) => row?.child(column).firstChild?.attrs.blockId)).toEqual(cut);
    });
  });

  test("composed typing is left to the composition", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      const beta = blockOf(view.state.doc, "Beta gamma.").pos;
      const { id } = comment(view, "Beta gamma.", BY, "", { from: beta + 1, to: beta + 12 });
      const ids = everyBlock(view.state.doc).map((block) => block.id);
      inputOf(view).composing = true;
      view.dispatch(view.state.tr.insertText("x", beta + 5).setMeta("composition", 1));
      // The editor's own wait for the composition ends a task after `compositionend`, after every
      // wait the editor began before it, so the reads below come after any work they put off.
      const waited = afterTheComposition(view);
      view.dispatchEvent(new window.Event("compositionend"));
      inputOf(view).composing = false;
      await settled("the editor's wait for the composition ends", waited);

      expect(everyBlock(view.state.doc).map((block) => block.id)).toEqual(ids);
      expect(markedText(view.state.doc, id)).toBe("Betax gamma.");
    });
  });

  test("a Shift paste during a composition keeps the preference after Shift is released", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      caretAtEndOf(view, "End.");
      inputOf(view).composing = true;
      inputOf(view).shiftKey = true;
      inputOf(view).lastKeyCode = 86;
      offerToTheDomHandlers(
        view,
        clipboardPasteEvent({ html: "<p>HTML words</p>", text: DIRECTIVE })
      );
      inputOf(view).shiftKey = false;
      await endTheComposition(view);

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["callout", "Shifted."]]);
      expect(idOf(view.state.doc, "Shifted.")).toBe("k9");
    });
  });

  test("a paste without Shift during a composition keeps its HTML after Shift is pressed", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      const beta = blockOf(view.state.doc, "Beta gamma.").pos;
      const { id } = comment(view, "Beta gamma.", BY, "", { from: beta + 1, to: beta + 12 });
      selectBlock(view, "Beta gamma.");
      const clipboard = cutSelection(view);
      caretAtEndOf(view, "End.");
      inputOf(view).composing = true;
      inputOf(view).shiftKey = false;
      offerToTheDomHandlers(view, clipboardPasteEvent(clipboard));
      inputOf(view).shiftKey = true;
      inputOf(view).lastKeyCode = 86;
      await endTheComposition(view);

      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(markedText(view.state.doc, id)).toBe("Beta gamma.");
    });
  });

  test("of two pastes of a cut during a composition, the first moves the cut's block and the second copies it", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      const beta = blockOf(view.state.doc, "Beta gamma.").pos;
      const { id } = comment(view, "Beta gamma.", BY, "", { from: beta + 1, to: beta + 12 });
      const moved = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const clipboard = cutSelection(view);
      caretAtEndOf(view, "End.");
      inputOf(view).composing = true;
      offerToTheDomHandlers(view, clipboardPasteEvent(clipboard));
      offerToTheDomHandlers(view, clipboardPasteEvent(clipboard));
      await endTheComposition(view);

      expect(blocks(view.state.doc).slice(-3)).toEqual([
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(idOf(view.state.doc, "Beta gamma."), "the first paste's block").toBe(moved);
      expect(idOf(view.state.doc, "Beta gamma.", 1), "the second paste's block").not.toBe(moved);
      expect(markedText(view.state.doc, id)).toBe("Beta gamma.");
    });
  });

  test("a paste with no clipboard data is captured and keeps the cut's id", async () => {
    await withEditor("Alpha.\n\nBeta *gamma*.\n\nEnd.\n", async ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const clipboard = cutSelection(view);
      caretAtEndOf(view, "End.");
      const before = view.state.doc;
      view.dispatchEvent(new window.Event("paste"));
      const hidden = view.dom.parentNode?.lastElementChild as HTMLElement | null | undefined;
      expect(hidden?.tagName).toBe("DIV");
      if (hidden) hidden.innerHTML = clipboard.html;
      await until("the captured paste lands", () => !view.state.doc.eq(before));

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
      caretAtTheEnd(view);
      pasteEvent(view, clipboard);
      expect(idOf(view.state.doc, "Beta gamma.", 1)).not.toBe(beta);
    });
  });

  test("a paste or drop no person makes spends the cut", async () => {
    await withEditor("Alpha.\n\nBeta *gamma*.\n\nEnd.\n", async ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const clipboard = cutSelection(view);
      caretAtEndOf(view, "End.");
      view.dispatchEvent(new window.Event("paste"));
      const hidden = view.dom.parentNode?.lastElementChild as HTMLElement | null | undefined;
      view.pasteHTML(clipboard.html, new window.ClipboardEvent("paste"));
      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(idOf(view.state.doc, "Beta gamma.")).not.toBe(beta);
      if (hidden) hidden.innerHTML = closedSlice(view, [paragraph(view, "Other.")]).html;
      await until("the captured paste lands", () => view.state.doc.textContent.includes("Other."));
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
    });
    await withEditor("Alpha.\n\nBeta *gamma*.\n\nEnd.\n", ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const clipboard = cutSelection(view);
      caretAtEndOf(view, "End.");
      view.dispatchEvent(new window.Event("drop"));
      view.pasteHTML(clipboard.html, new window.ClipboardEvent("paste"));
      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(idOf(view.state.doc, "Beta gamma.")).not.toBe(beta);
    });
  });

  test("a captured Shift paste parses the Markdown", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      caretAtEndOf(view, "End.");
      inputOf(view).shiftKey = true;
      const before = view.state.doc;
      view.dispatchEvent(new window.Event("paste"));
      const hidden = view.dom.parentNode?.lastElementChild as
        | HTMLTextAreaElement
        | null
        | undefined;
      expect(hidden?.tagName).toBe("TEXTAREA");
      if (hidden) hidden.value = DIRECTIVE;
      await until("the captured paste lands", () => !view.state.doc.eq(before));

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["callout", "Shifted."]]);
      expect(idOf(view.state.doc, "Shifted.")).toBe("k9");
      expect(view.state.doc.textContent).not.toContain("{#k9");
    });
  });
});
