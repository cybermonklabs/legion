import { describe, expect, test } from "bun:test";
import { join } from "node:path";
import { settled, until } from "@legion/test-fixtures/wait";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import { saveInputBeforeTeardown } from "../src/flush-input";
import { afterTheComposition, endOfTask } from "../src/progressive-build";
import {
  BLOCKS,
  BY,
  blockOf,
  caretAtEndOf,
  caretAtTheEnd,
  cellIds,
  closedSlice,
  commentOn,
  DIRECTIVE,
  DOCUMENT,
  dragByHandle,
  endTheComposition,
  everyBlock,
  holdersOf,
  idOf,
  inputOf,
  offerToTheDomHandlers,
  paragraph,
  selectBlock,
  selectWords,
  withEditor,
} from "./block-id-paste-fixture";
import { blocks, serverBlockSchema } from "./block-schema-fixture";
import { markedText } from "./mark-text";
import { withMarksEditor } from "./marks-editor";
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
import { type StoredBlock, storedBlocks } from "./progressive-build-fixture";

const VSCODE_COPY = {
  "text/plain": DIRECTIVE,
  "text/html": "<div><div><span>Shifted.</span></div></div>",
  "vscode-editor-data": JSON.stringify({
    version: 1,
    isFromEmptySelection: false,
    mode: "markdown",
  }),
};

const URIS = "https://example.com/a\r\nhttps://example.com/b";

async function endTheCompositionAndItsWait(view: EditorView): Promise<void> {
  const waited = afterTheComposition(view);
  view.dispatchEvent(new window.Event("compositionend"));
  inputOf(view).composing = false;
  await settled("the editor's wait for the composition ends", waited);
  await endOfTask();
}

function theCatch(view: EditorView): HTMLElement {
  const hidden = view.dom.parentNode?.lastElementChild;
  if (!(hidden instanceof window.HTMLElement)) throw new Error("the editor caught no paste");
  return hidden as unknown as HTMLElement;
}

function shapeOf(view: EditorView): unknown[][] {
  const shape: unknown[][] = [];
  view.state.doc.forEach((block) => {
    shape.push([block.type.name, block.textContent, block.attrs.language ?? null]);
  });
  return shape;
}

async function pastedShape(
  formats: Readonly<Record<string, string>>,
  during: "a composition" | "no composition",
  select: (view: EditorView) => void = (view) => caretAtEndOf(view, "End.")
): Promise<unknown[][]> {
  let shape: unknown[][] = [];
  await withEditor(DOCUMENT, async ({ view }) => {
    select(view);
    const event = clipboardPasteEvent({}, formats);
    if (during === "a composition") {
      inputOf(view).composing = true;
      offerToTheDomHandlers(view, event);
      expect(event.defaultPrevented, "the paste was put off").toBe(true);
      await endTheComposition(view);
    } else {
      view.dispatchEvent(event);
    }
    shape = shapeOf(view);
  });
  return shape;
}

describe("a paste the editor puts off, pasted later", () => {
  test("a paste put off past a composition writes nothing once edit access ends before the composition does", async () => {
    await withEditor(DOCUMENT, async ({ handle, view }) => {
      caretAtEndOf(view, "End.");
      const before = view.state.doc;
      inputOf(view).composing = true;
      const event = clipboardPasteEvent({ html: "<p>Late words.</p>", text: "Late words." });
      offerToTheDomHandlers(view, event);
      expect(event.defaultPrevented).toBe(true);
      handle.setAccess("comment");
      await endTheCompositionAndItsWait(view);

      expect(view.state.doc.textContent).not.toContain("Late words.");
      expect(view.state.doc.eq(before)).toBe(true);
    });
  });

  test("a paste caught with no clipboard data writes nothing once edit access ends before the catch is read", async () => {
    await withEditor(DOCUMENT, async ({ handle, view }) => {
      caretAtEndOf(view, "End.");
      const before = view.state.doc;
      view.dispatchEvent(new window.Event("paste"));
      const hidden = theCatch(view);
      expect(hidden.tagName).toBe("DIV");
      hidden.innerHTML = "<p>Late words.</p>";
      handle.setAccess("read");
      await until("the editor reads its catch", () => !hidden.isConnected);

      expect(view.state.doc.textContent).not.toContain("Late words.");
      expect(view.state.doc.eq(before)).toBe(true);
    });
  });

  test("a paste of source code copied from VS Code during a composition makes the code block a paste outside one makes", async () => {
    const outside = await pastedShape(VSCODE_COPY, "no composition");
    expect(outside.map(([type, , language]) => [type, language])).toContainEqual([
      "code_block",
      "markdown",
    ]);
    expect(outside.map(([type]) => type)).not.toContain("callout");

    expect(await pastedShape(VSCODE_COPY, "a composition")).toEqual(outside);
  });

  test("a paste of a clipboard holding a URI list alone during a composition puts in the text a paste outside one puts in", async () => {
    const overGamma = (view: EditorView) => selectWords(view, "gamma");
    const outside = await pastedShape({ "text/uri-list": URIS }, "no composition", overGamma);
    expect(outside[1]).toEqual([
      "paragraph",
      "Beta https://example.com/a https://example.com/b.",
      null,
    ]);

    expect(await pastedShape({ "text/uri-list": URIS }, "a composition", overGamma)).toEqual(
      outside
    );
  });

  test("a teardown pastes a paste caught with no clipboard data before its catch is read, and the catch then pastes nothing", async () => {
    await withEditor("Alpha.\n\nBeta *gamma*.\n\nEnd.\n", async ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const clipboard = cutSelection(view);
      caretAtEndOf(view, "End.");
      view.dispatchEvent(new window.Event("paste"));
      theCatch(view).innerHTML = clipboard.html;
      let saved: [string, string][] = [];
      await saveInputBeforeTeardown(view, async () => {
        saved = blocks(view.state.doc);
      });

      const pasted: [string, string][] = [
        ["paragraph", "Alpha."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
      ];
      expect(saved).toEqual(pasted);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);

      caretAtEndOf(view, "Alpha.");
      view.dispatchEvent(new window.Event("paste"));
      theCatch(view).innerHTML = "<p>Later.</p>";
      await until("a later caught paste lands", () =>
        view.state.doc.textContent.includes("Later.")
      );
      expect(blocks(view.state.doc)).toEqual([["paragraph", "Alpha.Later."], ...pasted.slice(1)]);
    });
  });

  test("a paste into commented code text during a composition, in an editor without proof marks, carries no mark of the comment", async () => {
    await withMarksEditor(
      "Words.\n\n```\nabc def\n```\n",
      async ({ view }) => {
        const { pos } = blockOf(view.state.doc, "abc def");
        const { id } = comment(view, "abc def", BY, "", { from: pos + 1, to: pos + 8 });
        expect(markedText(view.state.doc, id)).toBe("abc def");
        placeCaret(view, pos + 4);
        inputOf(view).composing = true;
        offerToTheDomHandlers(view, clipboardPasteEvent({ html: "<p>XYZ</p>", text: "XYZ" }));
        await endTheComposition(view);

        expect(blockOf(view.state.doc, "abcXYZ def").node.type.name).toBe("code_block");
        expect(markedText(view.state.doc, id)).toBe("abc def");
      },
      { blockSchema: serverBlockSchema, proofMarks: false }
    );
  });

  test("a paste of a cut during a composition, after a drag by a block's handle spent the cut, takes a new id and no mark", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const mark = commentOn(view, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      dragByHandle(view, "Delta.", "End.");
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "End."],
        ["paragraph", "Delta."],
      ]);
      caretAtTheEnd(view);
      inputOf(view).composing = true;
      offerToTheDomHandlers(view, clipboardPasteEvent(cut));
      await endTheComposition(view);

      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
      expect(markedText(view.state.doc, mark)).toBe("");
    });
  });

  test("a cut pasted during a composition goes in at a teardown with its id and comment, in the editor and the Yjs document, and the composition's end then pastes nothing", async () => {
    await withEditor(DOCUMENT, async ({ view, ydoc }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const mark = commentOn(view, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const clipboard = cutSelection(view);
      caretAtEndOf(view, "End.");
      inputOf(view).composing = true;
      offerToTheDomHandlers(view, clipboardPasteEvent(clipboard));
      let saved: [string, string][] = [];
      let savedMark = "";
      let stored: StoredBlock[] = [];
      await saveInputBeforeTeardown(view, async () => {
        saved = blocks(view.state.doc);
        savedMark = markedText(view.state.doc, mark);
        stored = storedBlocks(ydoc.getXmlFragment("prosemirror"));
      });

      const pasted: [string, string][] = [
        ["paragraph", "Alpha."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
      ];
      expect(saved).toEqual(pasted);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
      expect(savedMark).toBe("Beta gamma.");
      expect(stored.at(-1)).toEqual({ comments: [mark], id: beta, text: "Beta gamma." });

      await endTheCompositionAndItsWait(view);
      expect(blocks(view.state.doc)).toEqual(pasted);
    });
  });

  test("a Shift paste of a cut's HTML alone during a composition goes in by HTML's rules, the cut's block keeping its id and comment", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const mark = commentOn(view, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const clipboard = cutSelection(view);
      caretAtEndOf(view, "End.");
      inputOf(view).composing = true;
      inputOf(view).shiftKey = true;
      inputOf(view).lastKeyCode = 86;
      offerToTheDomHandlers(view, clipboardPasteEvent({ html: clipboard.html }));
      inputOf(view).shiftKey = false;
      await endTheComposition(view);

      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
      expect(markedText(view.state.doc, mark)).toBe("Beta gamma.");
    });
  });
});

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
      const at = endOfText(view.state.doc, "A1");
      const mark = comment(view, "A1", BY, "", { from: at - 2, to: at }).id as string;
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
      expect([0, 1].map((column) => (row ? markedText(row.child(column), mark) : null))).toEqual([
        "A1",
        "",
      ]);
    });
  });

  test("composed typing is left to the composition", async () => {
    await withEditor(DOCUMENT, async ({ view }) => {
      const beta = blockOf(view.state.doc, "Beta gamma.").pos;
      const { id } = comment(view, "Beta gamma.", BY, "", { from: beta + 1, to: beta + 12 });
      const ids = everyBlock(view.state.doc).map((block) => block.id);
      inputOf(view).composing = true;
      view.dispatch(view.state.tr.insertText("x", beta + 5).setMeta("composition", 1));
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
      const moved = idOf(view.state.doc, "Beta gamma.");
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
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(moved);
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
      const mark = commentOn(view, "Beta gamma.");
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
      expect(markedText(view.state.doc, mark)).toBe("Beta gamma.");
      caretAtTheEnd(view);
      pasteEvent(view, clipboard);
      expect(idOf(view.state.doc, "Beta gamma.", 1)).not.toBe(beta);
      expect(markedText(blockOf(view.state.doc, "Beta gamma.", 1).node, mark)).toBe("");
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

describe("a paste during a composition on Android", () => {
  test("its rows pass where the editor's modules load under an Android user agent, in a child run of bun test", async () => {
    const child = Bun.spawn(
      [
        process.execPath,
        "test",
        "--timeout",
        "47000",
        "--preload",
        "@legion/test-fixtures/row-deadline",
        "--preload",
        "./tests/android-user-agent.ts",
        "./tests/android-composition-paste.rows.ts",
      ],
      { cwd: join(import.meta.dir, ".."), stderr: "pipe", stdout: "pipe" }
    );
    const [out, err, exit] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    const report = `${out}${err}`;

    expect(exit, report).toBe(0);
    expect(report).toMatch(/\b2 pass\b/);
  });
});
