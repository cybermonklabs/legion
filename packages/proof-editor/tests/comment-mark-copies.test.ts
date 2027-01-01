import { describe, expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { NodeSelection } from "@milkdown/kit/prose/state";
import { moveTableColumn, moveTableRow } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import {
  comment,
  suggestDelete,
  suggestReplace,
} from "proof-sdk-upstream/src/editor/plugins/marks";
import * as Y from "yjs";
import { retypeMark } from "../src/record-mark-retype";
import { blockOf, childElement, peerUpdate, selectRange } from "./block-id-paste-fixture";
import { serverBlockSchema } from "./block-schema-fixture";
import { markedText } from "./mark-text";
import { type MarksEditor, pressKey, typeText, withMarksEditor } from "./marks-editor";
import {
  type Clipboard,
  cellHolding,
  cellPositions,
  clipboardPasteEvent,
  copySelection,
  cutSelection,
  drag,
  endOfText,
  endTheComposition,
  inputOf,
  offerToTheDomHandlers,
  pasteClipboard,
  pasteEvent,
  pasteHtml,
  placeCaret,
  pointerBelow,
  replayDrag,
  selectCells,
  withHTMLElementGlobal,
} from "./paste";
import { BLOCKS, buildInBatches, paragraphs } from "./progressive-build-fixture";
import { SHARED_UNDO, withTwoEditors } from "./two-editors";

const BY = "alice";
const DOCUMENT = "Alpha beta gamma.\n\nOther text.\n";
const BETA_GAMMA = { from: 7, to: 17 };
const TABLE = "| Left | Right words |\n| --- | --- |\n| a | b |\n";
const ASK = "Intro\n\n:::ask{#a1}\nWhich one?\n\n- Option A\n- After\n:::\n";

interface AfterACut {
  act: (view: EditorView, press: MarksEditor["press"]) => void;
  cut: { from: number; to: number };
  marked: string;
  name: string;
  paste: number;
  text: string;
}

function withEditor(
  markdown: string,
  run: (editor: MarksEditor) => void | Promise<void>,
  blockSchema = false
) {
  return withMarksEditor(markdown, run, blockSchema ? { blockSchema: serverBlockSchema } : {});
}

function spansOf(doc: ProseMirrorNode, id: string): string[] {
  const spans: { to: number; text: string }[] = [];
  doc.descendants((node, pos) => {
    if (!node.isText || !node.marks.some((mark) => mark.attrs.id === id)) return true;
    const last = spans[spans.length - 1];
    if (last !== undefined && last.to === pos) {
      last.text += node.text ?? "";
      last.to = pos + node.nodeSize;
    } else {
      spans.push({ to: pos + node.nodeSize, text: node.text ?? "" });
    }
    return true;
  });
  return spans.map((span) => span.text);
}

function markedIn(doc: ProseMirrorNode, text: string, id: string): string {
  let found = "";
  doc.forEach((block) => {
    if (block.textContent === text) found += markedText(block, id);
  });
  return found;
}

function selectText(view: EditorView, text: string, within?: string): void {
  let found: number | undefined;
  view.state.doc.descendants((node, pos) => {
    if (found !== undefined || !node.isText) return found === undefined;
    const at = (node.text ?? "").indexOf(text);
    if (at >= 0 && (within === undefined || node.text === within)) found = pos + at;
    return false;
  });
  if (found === undefined) throw new Error(`no text node holds ${JSON.stringify(text)}`);
  selectRange(view, found, found + text.length);
}

function copy(view: EditorView): Required<Clipboard> {
  return copySelection(view);
}

function selectBlockAt(view: EditorView, pos: number): void {
  view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, pos)));
}

function afterBlock(view: EditorView, text: string): { after: number } {
  let after = -1;
  view.state.doc.forEach((block, pos) => {
    if (block.textContent === text) after = pos;
  });
  if (after < 0) throw new Error(`no top-level block reads ${JSON.stringify(text)}`);
  return { after };
}

function commentOn(view: EditorView, range: { from: number; to: number }): string {
  const quote = view.state.doc.textBetween(range.from, range.to);
  return comment(view, quote, BY, "", range).id as string;
}

const KINDS = {
  comment: (view: EditorView, range: { from: number; to: number }) => commentOn(view, range),
  suggestion: (view: EditorView, range: { from: number; to: number }) => {
    const quote = view.state.doc.textBetween(range.from, range.to);
    const mark = suggestReplace(view, quote, BY, "", range);
    if (mark === null) throw new Error("the suggestion was not written");
    return mark.id as string;
  },
  ask: (view: EditorView, range: { from: number; to: number }) => {
    const retyped = retypeMark(view, commentOn(view, range), "ask", BY);
    if ("refused" in retyped) throw new Error(`the ask retype was refused: ${retyped.refused}`);
    return retyped.markId;
  },
} as const;

const NAMED = { ask: "an ask", comment: "a comment", suggestion: "a suggestion" } as const;

const RECORDS = ["comment", "suggestion", "ask"] as const;

function deleteBlockAt(view: EditorView, pos: number): void {
  selectBlockAt(view, pos);
  view.dispatch(view.state.tr.deleteSelection());
}

function pasteAfter(view: EditorView, text: string, clipboard: Clipboard): void {
  placeCaret(view, endOfText(view.state.doc, text));
  withHTMLElementGlobal(() => pasteEvent(view, clipboard));
}

describe("a copy of marked words", () => {
  test("copy: the pasted words carry no mark of the comment", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
      const copied = copy(view);
      placeCaret(view, endOfText(view.state.doc, "Other text."));
      pasteHtml(view, copied.html, copied.text);

      expect(view.state.doc.child(1).textContent).toBe("Other text.beta gamma");
      expect(markedIn(view.state.doc, "Other text.beta gamma", id)).toBe("");
      expect(markedIn(view.state.doc, "Alpha beta gamma.", id)).toBe("beta gamma");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
    });
  });

  for (const kind of ["suggestion", "ask"] as const) {
    test(`copy of ${kind === "ask" ? "an ask" : "a suggestion"}: the pasted words carry no mark of it`, async () => {
      await withEditor(DOCUMENT, ({ view }) => {
        const id = KINDS[kind](view, BETA_GAMMA);
        selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
        const copied = copy(view);
        placeCaret(view, endOfText(view.state.doc, "Other text."));
        pasteHtml(view, copied.html, copied.text);

        expect(view.state.doc.child(1).textContent).toBe("Other text.beta gamma");
        expect(markedIn(view.state.doc, "Other text.beta gamma", id)).toBe("");
        expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
      });
    });
  }

  test("drag of a copy: the inserted words carry no mark", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
      replayDrag(view, false, () => afterBlock(view, "Other text."));

      expect(view.state.doc.child(2).textContent).toBe("beta gamma");
      expect(markedIn(view.state.doc, "beta gamma", id)).toBe("");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
    });
  });

  test("a drag begun without the copy modifier and dropped with it copies: the source keeps the mark, and the copy carries none", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
      replayDrag(view, true, () => afterBlock(view, "Other text."), undefined, false);

      expect(view.state.doc.child(0).textContent).toBe("Alpha beta gamma.");
      expect(view.state.doc.child(2).textContent).toBe("beta gamma");
      expect(markedIn(view.state.doc, "Alpha beta gamma.", id)).toBe("beta gamma");
      expect(markedIn(view.state.doc, "beta gamma", id)).toBe("");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
    });
  });

  test("copy into the next paragraph's start: the pasted words carry no mark of the comment", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const id = commentOn(view, { from: 7, to: 18 });
      selectRange(view, 12, 18);
      const copied = copy(view);
      placeCaret(view, 20);
      pasteHtml(view, copied.html, copied.text);

      expect(view.state.doc.child(1).textContent).toBe("gamma.Other text.");
      expect(markedIn(view.state.doc, "gamma.Other text.", id)).toBe("");
      expect(markedIn(view.state.doc, "Alpha beta gamma.", id)).toBe("beta gamma.");
    });
  });

  test("paste beside the marked words, then the original deleted: no text holds the mark", async () => {
    await withEditor(DOCUMENT, ({ view, press }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectRange(view, 12, 17);
      const copied = copy(view);
      placeCaret(view, 17);
      pasteHtml(view, copied.html, copied.text);

      expect(view.state.doc.firstChild?.textContent).toBe("Alpha beta gammagamma.");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
      selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
      press("Backspace");
      expect(view.state.doc.firstChild?.textContent).toBe("Alpha gamma.");
      expect(markedText(view.state.doc, id)).toBe("");
    });
  });

  test("a paste over words that share a first letter: no character of the pasted word carries the mark", async () => {
    await withEditor("A red rose.\n", ({ view }) => {
      const id = commentOn(view, { from: 3, to: 11 });
      selectRange(view, 7, 11);
      const copied = copy(view);
      selectRange(view, 3, 6);
      pasteHtml(view, copied.html, copied.text);

      expect(view.state.doc.firstChild?.textContent).toBe("A rose rose.");
      expect(markedText(view.state.doc, id)).toBe(" rose");
      expect(spansOf(view.state.doc, id)).toEqual([" rose"]);
    });
  });

  test("a copy of a picture that alone carries a comment, pasted beside it: the pasted picture carries no mark", async () => {
    await withEditor("Lead ![x](a.png) tail.\n\nOther text.\n", ({ view, press }) => {
      const id = commentOn(view, { from: 1, to: 7 });
      selectRange(view, 1, 6);
      press("Backspace");
      selectRange(view, 1, 2);
      const copied = copy(view);
      pasteAfter(view, "Other text.", copied);

      const marked: boolean[] = [];
      view.state.doc.descendants((node) => {
        if (node.type.name === "image")
          marked.push(node.marks.some((mark) => mark.attrs.id === id));
        return true;
      });
      expect(marked).toEqual([true, false]);
    });
  });

  test("a drag of a copy into an ask holding two option lists: the dropped words carry no mark", async () => {
    await withEditor(
      ASK,
      ({ view, ydoc }) => {
        peerUpdate(ydoc, (fragment) => {
          const ask = childElement(fragment, 1);
          ask.insert(ask.length, [childElement(ask, 1).clone()]);
        });
        const id = commentOn(view, { from: 1, to: 6 });
        selectRange(view, 1, 6);
        replayDrag(view, false, () => ({ after: view.state.doc.child(0).nodeSize }));

        expect(view.state.doc.lastChild?.textContent).toBe("Intro");
        expect(markedText(view.state.doc.lastChild ?? view.state.doc, id)).toBe("");
        expect(markedText(view.state.doc.child(0), id)).toBe("Intro");
        expect(spansOf(view.state.doc, id)).toEqual(["Intro"]);
      },
      true
    );
  });

  test("undo of a copy: the paste goes whole, in one history event", async () => {
    await withEditor(DOCUMENT, ({ view, depths, press }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
      const copied = copy(view);
      placeCaret(view, endOfText(view.state.doc, "Other text."));
      pasteHtml(view, copied.html, copied.text);
      const afterPaste = depths().history;
      press("Mod-z");

      expect(view.state.doc.child(1).textContent).toBe("Other text.");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
      expect(depths().history).toBe(afterPaste - 1);
    });
  });

  test("a peer's copy: the editor leaves both spans", async () => {
    await withEditor(DOCUMENT, ({ view, ydoc }) => {
      const id = commentOn(view, BETA_GAMMA);
      peerUpdate(ydoc, (fragment) => {
        const source = childElement(fragment, 0).get(0);
        const target = childElement(fragment, 1).get(0);
        if (!(source instanceof Y.XmlText) || !(target instanceof Y.XmlText)) {
          throw new Error("the paragraphs hold no text");
        }
        const marked = (source.toDelta() as { insert: string; attributes?: object }[]).find(
          (run) => run.insert === "beta gamma"
        );
        target.insert(target.length, "beta gamma", marked?.attributes as Record<string, unknown>);
      });

      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma", "beta gamma"]);
    });
  });
});

describe("marked words put back", () => {
  test("cut and paste: the pasted words carry the mark", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
      const cut = cutSelection(view);
      placeCaret(view, endOfText(view.state.doc, "Other text."));
      pasteEvent(view, cut);

      expect(view.state.doc.child(1).textContent).toBe("Other text.beta gamma");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
    });
  });

  test("drop of a cut: the dropped words carry the mark, and a later paste of them none", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
      const cut = cutSelection(view);
      const dataTransfer = new window.DataTransfer();
      dataTransfer.setData("text/html", cut.html);
      dataTransfer.setData("text/plain", cut.text);
      const { clientY } = pointerBelow(view, afterBlock(view, "Other text.").after);
      drag(
        view,
        "drop",
        dataTransfer,
        { inside: -1, pos: endOfText(view.state.doc, "Other text.") },
        clientY
      );
      expect(view.state.doc.child(2).textContent).toBe("beta gamma");
      expect(markedIn(view.state.doc, "beta gamma", id)).toBe("beta gamma");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);

      placeCaret(view, view.state.doc.content.size - 1);
      pasteEvent(view, cut);
      expect(view.state.doc.child(2).textContent).toBe("beta gammabeta gamma");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
    });
  });

  test("drag that moves: the moved words carry the mark", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
      replayDrag(view, true, () => afterBlock(view, "Other text."));

      expect(view.state.doc.child(0).textContent).toBe("Alpha .");
      expect(view.state.doc.child(2).textContent).toBe("beta gamma");
      expect(markedIn(view.state.doc, "beta gamma", id)).toBe("beta gamma");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
    });
  });

  test("a drag begun with the copy modifier and dropped without it moves: the moved words carry the mark", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
      replayDrag(view, false, () => afterBlock(view, "Other text."), undefined, true);

      expect(view.state.doc.child(0).textContent).toBe("Alpha .");
      expect(view.state.doc.child(2).textContent).toBe("beta gamma");
      expect(markedIn(view.state.doc, "beta gamma", id)).toBe("beta gamma");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
    });
  });

  test("drag that moves part: the moved part carries no mark, and the rest keeps it", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectRange(view, 12, 17);
      replayDrag(view, true, () => afterBlock(view, "Other text."));

      expect(view.state.doc.child(2).textContent).toBe("gamma");
      expect(markedIn(view.state.doc, "gamma", id)).toBe("");
      expect(spansOf(view.state.doc, id)).toEqual(["beta "]);
    });
  });

  test("paste over the original: the pasted words carry the mark", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
      const copied = copy(view);
      selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
      pasteHtml(view, copied.html, copied.text);

      expect(view.state.doc.firstChild?.textContent).toBe("Alpha beta gamma.");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
    });
  });

  test("cut and paste across paragraphs: both pasted parts carry the mark", async () => {
    const first = "The quick brown fox jumps over the lazy dog.";
    const second = "The vet looks at the lazy dog again.";
    await withEditor(`${first}\n\n${second}\n\nOther text.\n`, ({ view }) => {
      const range = {
        from: 1 + first.indexOf("lazy dog."),
        to: first.length + 3 + "The vet looks".length,
      };
      const id = commentOn(view, range);
      expect(markedText(view.state.doc, id)).toBe("lazy dog.The vet looks");
      selectRange(view, range.from, range.to);
      const cut = cutSelection(view);
      placeCaret(view, endOfText(view.state.doc, "Other text."));
      pasteEvent(view, cut);

      expect(markedText(view.state.doc, id)).toBe("lazy dog.The vet looks");
      expect(spansOf(view.state.doc, id)).toEqual(["lazy dog.", "The vet looks"]);
    });
  });

  for (const kind of RECORDS) {
    test(`a copy of the words of ${NAMED[kind]}, pasted once their paragraph is deleted: the pasted words carry the mark, and a second paste none`, async () => {
      await withEditor(`${DOCUMENT}\nLast words.\n`, ({ view }) => {
        const id = KINDS[kind](view, BETA_GAMMA);
        selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
        const copied = copy(view);
        deleteBlockAt(view, 0);
        expect(markedText(view.state.doc, id)).toBe("");
        pasteAfter(view, "Other text.", copied);
        expect(view.state.doc.firstChild?.textContent).toBe("Other text.beta gamma");
        expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);

        pasteAfter(view, "Last words.", copied);
        expect(view.state.doc.child(1).textContent).toBe("Last words.beta gamma");
        expect(markedIn(view.state.doc, "Other text.beta gamma", id)).toBe("beta gamma");
        expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
      });
    });

    test(`a cut of the words of ${NAMED[kind]}, pasted, the paste undone, and pasted again: the pasted words carry the mark`, async () => {
      await withEditor(DOCUMENT, ({ view, press }) => {
        const id = KINDS[kind](view, BETA_GAMMA);
        selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
        const cut = cutSelection(view);
        pasteAfter(view, "Other text.", cut);
        expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
        press("Mod-z");
        expect(view.state.doc.textContent).toBe("Alpha .Other text.");
        pasteAfter(view, "Other text.", cut);

        expect(view.state.doc.child(1).textContent).toBe("Other text.beta gamma");
        expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
      });
    });

    test(`a copy of the words of ${NAMED[kind]} across two paragraphs, pasted once both are deleted: both pasted parts carry the mark`, async () => {
      await withEditor("One two.\n\nThree four.\n\nOther text.\n", ({ view }) => {
        const range = { from: 5, to: 16 };
        const quote = view.state.doc.textBetween(range.from, range.to, "\n", "\n");
        const id =
          kind === "suggestion"
            ? (suggestDelete(view, quote, BY, range)?.id as string)
            : KINDS[kind](view, range);
        expect(spansOf(view.state.doc, id)).toEqual(["two.", "Three"]);
        selectRange(view, 5, 16);
        const copied = copy(view);
        deleteBlockAt(view, 0);
        deleteBlockAt(view, 0);
        expect(markedText(view.state.doc, id)).toBe("");
        pasteAfter(view, "Other text.", copied);

        expect(view.state.doc.textContent).toBe("Other text.two.Three");
        expect(spansOf(view.state.doc, id)).toEqual(["two.", "Three"]);
      });
    });

    test(`a copy of the words of ${NAMED[kind]} in a table cell, pasted in another cell once they are deleted: the pasted words carry the mark`, async () => {
      await withEditor(TABLE, ({ view, press }) => {
        const right = endOfText(view.state.doc, "Right words");
        const id = KINDS[kind](view, { from: right - 11, to: right });
        selectRange(view, right - 11, right);
        const copied = copy(view);
        press("Backspace");
        expect(markedText(view.state.doc, id)).toBe("");
        pasteAfter(view, "a", copied);

        expect(cellPositions(view).map(({ text }) => text)).toEqual([
          "Left",
          "",
          "aRight words",
          "b",
        ]);
        expect(markedCells(view, id)).toEqual(["", "", "Right words", ""]);
      });
    });
  }

  test("undo and redo of a pasted copy whose original is deleted: the mark goes and comes with the words", async () => {
    await withEditor(DOCUMENT, ({ view, press }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
      const copied = copy(view);
      deleteBlockAt(view, 0);
      pasteAfter(view, "Other text.", copied);
      press("Mod-z");
      expect(view.state.doc.textContent).toBe("Other text.");
      expect(markedText(view.state.doc, id)).toBe("");
      press("Mod-Shift-z");

      expect(view.state.doc.textContent).toBe("Other text.beta gamma");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
    });
  });

  test("a cut pasted after a paste of words from elsewhere: the pasted words carry the mark", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
      const cut = cutSelection(view);
      pasteAfter(view, "Other text.", { html: "<p>Elsewhere.</p>", text: "Elsewhere." });
      pasteAfter(view, "Other text.Elsewhere.", cut);

      expect(view.state.doc.child(1).textContent).toBe("Other text.Elsewhere.beta gamma");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
    });
  });

  test("a cut pasted after a copy of other words: the pasted words carry the mark until a paste spends the cut", async () => {
    await withEditor(DOCUMENT, ({ view, press }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
      const cut = cutSelection(view);
      selectText(view, "Other");
      copy(view);
      pasteAfter(view, "Other text.", cut);
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
      press("Mod-z");
      pasteAfter(view, "Other text.", cut);

      expect(view.state.doc.child(1).textContent).toBe("Other text.beta gamma");
      expect(markedText(view.state.doc, id)).toBe("");
    });
  });

  const GAMMA = { from: 12, to: 17 };

  test.each(
    (
      [
        {
          act: (_view, press) => press("Mod-z"),
          cut: BETA_GAMMA,
          marked: "beta gamma",
          name: "the words cut, the cut undone, and pasted directly behind them: the pasted words carry no mark",
          paste: 17,
          text: "Alpha beta gammabeta gamma.",
        },
        {
          act: (_view, press) => press("Mod-z"),
          cut: GAMMA,
          marked: "beta gamma",
          name: "a part cut, the cut undone, and pasted directly behind the words: the pasted part carries no mark",
          paste: 17,
          text: "Alpha beta gammagamma.",
        },
        {
          act: (view, press) => {
            press("Mod-z");
            view.dispatch(view.state.tr.delete(BETA_GAMMA.from, BETA_GAMMA.from + 1));
          },
          cut: BETA_GAMMA,
          marked: "eta gamma",
          name: "the words cut, the cut undone, one marked letter deleted, and pasted directly behind them: the pasted words carry no mark",
          paste: 16,
          text: "Alpha eta gammabeta gamma.",
        },
        {
          act: (view, press) => {
            press("Mod-z");
            view.dispatch(view.state.tr.delete(BETA_GAMMA.from, BETA_GAMMA.from + 1));
          },
          cut: GAMMA,
          marked: "eta gamma",
          name: "a part cut, the cut undone, one marked letter deleted, and pasted directly behind the words: the pasted part carries no mark",
          paste: 16,
          text: "Alpha eta gammagamma.",
        },
        {
          act: (_view, press) => {
            press("Mod-z");
            press("Mod-Shift-z");
          },
          cut: GAMMA,
          marked: "beta gamma",
          name: "a part cut, the cut undone and redone, and pasted back in place: the pasted part carries the mark",
          paste: 12,
          text: "Alpha beta gamma.",
        },
        {
          act: (view, press) => {
            placeCaret(view, endOfText(view.state.doc, "Other text."));
            typeText(view, "!");
            press("Mod-z");
          },
          cut: GAMMA,
          marked: "beta gamma",
          name: "a part cut, another edit undone, and pasted back in place: the pasted part carries the mark",
          paste: 12,
          text: "Alpha beta gamma.",
        },
      ] satisfies AfterACut[]
    ).flatMap((row) => RECORDS.map((kind) => ({ ...row, kind, record: NAMED[kind] })))
  )("$record: $name", async ({ act, cut, kind, marked, paste, text }) => {
    await withEditor(DOCUMENT, ({ press, view }) => {
      const id = KINDS[kind](view, BETA_GAMMA);
      selectRange(view, cut.from, cut.to);
      const clipboard = cutSelection(view);
      act(view, press);
      placeCaret(view, paste);
      pasteEvent(view, clipboard);

      expect(view.state.doc.child(0).textContent).toBe(text);
      expect(view.state.doc.child(1).textContent).toBe("Other text.");
      expect(spansOf(view.state.doc, id)).toEqual([marked]);
    });
  });

  test("a part of the words cut and the cut undone while a long document still loads, and pasted directly behind them: the pasted part carries no mark", async () => {
    let id = "";
    await buildInBatches(
      `${DOCUMENT}\n${paragraphs(BLOCKS)}`,
      {
        heldAfterTheFirstBatch: ({ view }) => {
          id = commentOn(view, BETA_GAMMA);
          selectRange(view, GAMMA.from, GAMMA.to);
          const clipboard = cutSelection(view);
          expect(view.state.doc.child(0).textContent).toBe("Alpha beta .");
          pressKey(view, "Mod-z");
          expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
          placeCaret(view, GAMMA.to);
          pasteEvent(view, clipboard);
        },
        undo: "shared",
      },
      ({ view }) => {
        expect(view.state.doc.child(0).textContent).toBe("Alpha beta gammagamma.");
        expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
      }
    );
  });

  test("a part of the words cut while a long document still loads, the same words written with the mark into a part that is not drawn yet, and pasted back: the mark stands in one place", async () => {
    let id = "";
    await buildInBatches(
      `${DOCUMENT}\n${paragraphs(BLOCKS)}`,
      {
        heldAfterTheFirstBatch: ({ fragment, view, ydoc }) => {
          id = commentOn(view, BETA_GAMMA);
          selectRange(view, GAMMA.from, GAMMA.to);
          const clipboard = cutSelection(view);
          const written = childElement(fragment, 0).get(0) as Y.XmlText;
          const marked = (written.toDelta() as { insert: string; attributes?: object }[]).find(
            ({ insert }) => insert === "beta "
          );
          if (marked?.attributes === undefined) throw new Error("the rest carries no mark");
          peerUpdate(ydoc, (peer) => {
            const last = childElement(peer, peer.length - 1).get(0) as Y.XmlText;
            last.insert(last.length, "gamma", marked.attributes);
          });
          placeCaret(view, GAMMA.from);
          pasteEvent(view, clipboard);
          expect(view.state.doc.child(0).textContent).toBe("Alpha beta gamma.");
          expect(spansOf(view.state.doc, id)).toEqual(["beta "]);
        },
        undo: "shared",
      },
      ({ view }) => {
        expect(spansOf(view.state.doc, id)).toEqual(["beta ", "gamma"]);
      }
    );
  });

  test.each([
    { behind: "Other text.", name: "the words", words: BETA_GAMMA },
    { behind: "beta ", name: "a part of the words", words: GAMMA },
  ])(
    "two people cut $name, one pastes them, and the other pastes directly behind that paste: the second paste carries no mark",
    async ({ behind, words }) => {
      await withTwoEditors(
        DOCUMENT,
        ({ alice, bob, sync }) => {
          const id = commentOn(alice, BETA_GAMMA);
          sync();
          const cuts = [alice, bob].map((view) => {
            selectRange(view, words.from, words.to);
            return cutSelection(view);
          });
          sync();
          selectText(alice, behind);
          placeCaret(alice, alice.state.selection.to);
          pasteEvent(alice, cuts[0]);
          sync();
          expect(spansOf(bob.state.doc, id)).toEqual(["beta gamma"]);
          selectText(bob, "gamma");
          placeCaret(bob, bob.state.selection.to);
          pasteEvent(bob, cuts[1]);
          sync();

          expect(bob.state.doc.textContent).toContain(
            words === GAMMA ? "gammagamma" : "gammabeta gamma"
          );
          for (const { state } of [alice, bob]) {
            expect(spansOf(state.doc, id)).toEqual(["beta gamma"]);
          }
        },
        SHARED_UNDO
      );
    }
  );

  test("a copy, then a drag that begins on other words: the copy pasted once its original is deleted carries the mark", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
      const copied = copy(view);
      selectText(view, "Other");
      const dragged = new window.DataTransfer();
      withHTMLElementGlobal(() =>
        drag(view, "dragstart", dragged, { inside: -1, pos: view.state.selection.from })
      );
      expect(dragged.getData("text/html")).toContain("Other");
      view.dragging = null;
      deleteBlockAt(view, 0);
      pasteAfter(view, "Other text.", copied);

      expect(view.state.doc.textContent).toBe("Other text.beta gamma");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
    });
  });

  test.each([
    {
      html: '<span data-proof="comment" data-id="c1" data-by="user:alice"><a href="https://u.com"><img alt="x" src="i.png"><span id="alttext-container"><br class="Apple-interchange-newline"><img id="alttext-image" width="16" height="16" align="left"><span id="alttext">x</span></span></a></span>',
      link: "https://u.com",
      name: "a linked picture inside a comment",
      text: "",
    },
    {
      html: '<p>Before <img src="i.png" title="Go now"><span id="alttext-container" data-proof="comment" data-id="c1" data-by="user:alice">Go <span id="alttext">now</span></span> after</p>',
      link: null,
      name: "a picture beside words inside a comment",
      text: "Before Go now after",
    },
  ])(
    "HTML that this editor did not copy, $name, pasted into an empty document: the picture and the words stay, and no mark comes in",
    async ({ html, link, text }) => {
      await withEditor("", ({ view }) => {
        withHTMLElementGlobal(() => pasteHtml(view, html));

        const links: unknown[] = [];
        const marked: unknown[] = [];
        view.state.doc.descendants((node) => {
          if (node.type.name === "image") links.push(node.attrs.link || null);
          marked.push(...node.marks.filter((mark) => mark.attrs.id === "c1"));
          return true;
        });
        expect(view.state.doc.textContent).toBe(text);
        expect(links).toEqual([link]);
        expect(marked).toEqual([]);
      });
    }
  );

  test("a copy pasted together with another editor's copy once its original is deleted: its own words alone carry their mark", async () => {
    let foreign: Required<Clipboard> = { html: "", text: "" };
    let foreignId = "";
    await withEditor("Foreign words.\n", ({ view }) => {
      foreignId = commentOn(view, { from: 1, to: 14 });
      selectBlockAt(view, 0);
      foreign = copy(view);
      expect(foreign.html).toContain(foreignId);
    });
    await withEditor(DOCUMENT, ({ view }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectBlockAt(view, 0);
      const copied = copy(view);
      deleteBlockAt(view, 0);
      pasteAfter(view, "Other text.", { html: foreign.html + copied.html, text: "" });

      expect(view.state.doc.textContent).toBe("Other text.Foreign words.Alpha beta gamma.");
      expect(markedText(view.state.doc, foreignId)).toBe("");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
    });
  });

  test("a part of the words cut in one document and pasted in another beside a mark with the same id: the pasted part carries no mark", async () => {
    const other = new Y.Doc();
    let id = "";
    let cut: Required<Clipboard> = { html: "", text: "" };
    await withEditor(DOCUMENT, ({ view, ydoc }) => {
      id = commentOn(view, BETA_GAMMA);
      Y.applyUpdate(other, Y.encodeStateAsUpdate(ydoc));
      selectRange(view, 12, 17);
      cut = cutSelection(view);
    });
    expect(cut.html).toContain(id);
    await withMarksEditor(other, ({ view }) => {
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
      placeCaret(view, BETA_GAMMA.to);
      pasteEvent(view, cut);

      expect(view.state.doc.child(0).textContent).toBe("Alpha beta gammagamma.");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
    });
  });

  test("undo of a whole delete: the mark stands on its words again", async () => {
    await withEditor(DOCUMENT, ({ view, press }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectBlockAt(view, 0);
      press("Backspace");
      expect(markedText(view.state.doc, id)).toBe("");
      press("Mod-z");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
    });
  });

  test("undo of a part: the mark stands on its words, one span", async () => {
    await withEditor(DOCUMENT, ({ view, press }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectRange(view, 9, 14);
      press("Backspace");
      expect(markedText(view.state.doc, id)).toBe("bemma");
      press("Mod-z");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
    });
  });

  test("undo of a delete inside a cross-paragraph mark: the mark stands on every part again", async () => {
    await withEditor("Alpha beta gamma.\n\nOther text.\n\nLast words.\n", ({ view, press }) => {
      const id = commentOn(view, { from: 12, to: 37 });
      expect(markedText(view.state.doc, id)).toBe("gamma.Other text.Last");
      selectText(view, "Other text.");
      press("Backspace");
      press("Mod-z");
      expect(markedText(view.state.doc, id)).toBe("gamma.Other text.Last");
    });
  });

  test("typing inside: the typed letter takes the mark, one span", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const id = commentOn(view, BETA_GAMMA);
      placeCaret(view, 10);
      typeText(view, "x");
      expect(spansOf(view.state.doc, id)).toEqual(["betxa gamma"]);
    });
  });
});

describe("a Shift paste into commented code text", () => {
  for (const proofMarks of [true, false]) {
    test(`a Shift paste of a word into commented code text, ${proofMarks ? "with" : "without"} proof marks, carries no mark of the comment`, async () => {
      await withMarksEditor(
        "Words.\n\n```\nabc def\n```\n",
        ({ view }) => {
          const { pos } = blockOf(view.state.doc, "abc def");
          const { id } = comment(view, "abc def", BY, "", { from: pos + 1, to: pos + 8 });
          placeCaret(view, pos + 4);
          inputOf(view).shiftKey = true;
          inputOf(view).lastKeyCode = 86;
          pasteEvent(view, { html: "<p>XYZ</p>", text: "XYZ" });

          expect(blockOf(view.state.doc, "abcXYZ def").node.type.name).toBe("code_block");
          expect(markedText(view.state.doc, id)).toBe("abc def");
        },
        { blockSchema: serverBlockSchema, proofMarks }
      );
    });
  }

  test("a Shift paste of a word into commented code text during a composition, Shift released before the composition ends, without proof marks, carries no mark of the comment", async () => {
    await withMarksEditor(
      "Words.\n\n```\nabc def\n```\n",
      async ({ view }) => {
        const { pos } = blockOf(view.state.doc, "abc def");
        const { id } = comment(view, "abc def", BY, "", { from: pos + 1, to: pos + 8 });
        placeCaret(view, pos + 4);
        inputOf(view).shiftKey = true;
        inputOf(view).lastKeyCode = 86;
        inputOf(view).composing = true;
        offerToTheDomHandlers(view, clipboardPasteEvent({ html: "<p>XYZ</p>", text: "XYZ" }));
        inputOf(view).shiftKey = false;
        await endTheComposition(view);

        expect(blockOf(view.state.doc, "abcXYZ def").node.type.name).toBe("code_block");
        expect(markedText(view.state.doc, id)).toBe("abc def");
      },
      { blockSchema: serverBlockSchema, proofMarks: false }
    );
  });
});

describe("a paste of the editor's plain text", () => {
  for (const kind of ["comment", "suggestion", "ask"] as const) {
    const span = {
      ask: 'data-dispatch="ask"',
      comment: 'data-proof="comment"',
      suggestion: 'data-proof="suggestion"',
    }[kind];
    test(`a plain-text paste of the editor's copy of ${kind === "comment" ? "commented" : kind === "ask" ? "asked" : "suggested"} text brings back no mark`, async () => {
      await withEditor(DOCUMENT, ({ view }) => {
        const id = KINDS[kind](view, BETA_GAMMA);
        selectRange(
          view,
          BETA_GAMMA.from,
          endOfText(view.state.doc, "Other text.") - " text.".length
        );
        const { text } = copy(view);
        expect(text).toContain("beta gamma");
        expect(text).not.toContain(span);
        selectBlockAt(view, 0);
        view.dispatch(view.state.tr.deleteSelection());
        expect(markedText(view.state.doc, id)).toBe("");
        placeCaret(view, endOfText(view.state.doc, "Other text."));
        pasteClipboard(view, { text });

        expect(view.state.doc.textContent).toContain("beta gamma");
        expect(markedText(view.state.doc, id)).toBe("");
      });
    });
  }

  test("a plain-text paste that writes a mark: the written mark stands", async () => {
    await withEditor(
      "",
      ({ view }) => {
        pasteClipboard(view, {
          text: ':::ask{#a1}\n<span data-dispatch="ask" data-id="x">\n\nQ?\n\n</span>\n:::\n',
        });
        expect(markedText(view.state.doc, "x")).toBe("Q?");
      },
      true
    );
  });
});

const GRID = "| Aa | Bb | Cc |\n| --- | --- | --- |\n| Dd | Ee | Ff |\n| Gg | Hh | Ii |\n";

function selectCellsFrom(view: EditorView, first: string, last: string): void {
  selectCells(view, cellHolding(view.state.doc, first), cellHolding(view.state.doc, last));
}

function markedCells(view: EditorView, id: string): string[] {
  return cellPositions(view).map(({ pos }) => {
    const cell = view.state.doc.nodeAt(pos);
    return cell === null ? "" : markedText(cell, id);
  });
}

describe("a paste over cells that the comment on the copied words covers too", () => {
  test.each<{
    name: string;
    commented?: string;
    copied: (view: EditorView) => void;
    over: (view: EditorView) => void;
    original: readonly number[];
    pasted: readonly string[];
    left: readonly string[];
  }>([
    {
      name: "a cell over a cell",
      copied: (view) => selectCellsFrom(view, "Bb", "Bb"),
      over: (view) => selectCellsFrom(view, "Aa", "Aa"),
      original: [1],
      pasted: ["", "Bb", "Cc", "Dd", "Ee", "Ff"],
      left: ["", "", "Cc", "Dd", "Ee", "Ff"],
    },
    {
      name: "a cell's text over a cell",
      copied: (view) => selectText(view, "Bb"),
      over: (view) => selectCellsFrom(view, "Aa", "Aa"),
      original: [1],
      pasted: ["", "Bb", "Cc", "Dd", "Ee", "Ff"],
      left: ["", "", "Cc", "Dd", "Ee", "Ff"],
    },
    {
      name: "a cell over part of a cell's text",
      copied: (view) => selectCellsFrom(view, "Bb", "Bb"),
      over: (view) => selectText(view, "a"),
      original: [1],
      pasted: ["", "Bb", "Cc", "Dd", "Ee", "Ff"],
      left: ["", "", "Cc", "Dd", "Ee", "Ff"],
    },
    {
      name: "part of a cell's text over part of another's",
      copied: (view) => selectText(view, "b"),
      over: (view) => selectText(view, "a"),
      original: [1],
      pasted: ["A", "Bb", "Cc", "Dd", "Ee", "Ff"],
      left: ["A", "", "Cc", "Dd", "Ee", "Ff"],
    },
    {
      name: "a cell over itself and the one before it",
      copied: (view) => selectCellsFrom(view, "Bb", "Bb"),
      over: (view) => selectCellsFrom(view, "Aa", "Bb"),
      original: [1],
      pasted: ["", "Bb", "Cc", "Dd", "Ee", "Ff"],
      left: ["", "", "Cc", "Dd", "Ee", "Ff"],
    },
    {
      name: "two cells over two others",
      copied: (view) => selectCellsFrom(view, "Bb", "Cc"),
      over: (view) => selectCellsFrom(view, "Dd", "Ee"),
      original: [1, 2],
      pasted: ["Aa", "Bb", "Cc", "", "", "Ff"],
      left: ["Aa", "", "", "", "", "Ff"],
    },
    {
      name: "two cells over the same two, one place on",
      copied: (view) => selectCellsFrom(view, "Aa", "Bb"),
      over: (view) => selectCellsFrom(view, "Bb", "Cc"),
      original: [0],
      pasted: ["Aa", "", "", "Dd", "Ee", "Ff"],
      left: ["", "", "", "Dd", "Ee", "Ff"],
    },
    {
      name: "a row over a row",
      copied: (view) => selectCellsFrom(view, "Dd", "Ff"),
      over: (view) => selectCellsFrom(view, "Aa", "Cc"),
      original: [3, 4, 5],
      pasted: ["", "", "", "Dd", "Ee", "Ff"],
      left: ["", "", "", "", "", ""],
    },
    {
      name: "a column over a column",
      copied: (view) => selectCellsFrom(view, "Bb", "Hh"),
      over: (view) => selectCellsFrom(view, "Aa", "Gg"),
      original: [1, 4],
      pasted: ["", "Bb", "Cc", "", "Ee", "Ff"],
      left: ["", "", "Cc", "", "", "Ff"],
    },
    {
      name: "a cell over both cells that the comment covers",
      commented: "Bb",
      copied: (view) => selectCellsFrom(view, "Bb", "Bb"),
      over: (view) => selectCellsFrom(view, "Aa", "Bb"),
      original: [1],
      pasted: ["", "Bb", "", "", "", ""],
      left: ["", "", "", "", "", ""],
    },
    {
      name: "a cell and its neighbour one place back, over all that the comment covers",
      commented: "Bb",
      copied: (view) => selectCellsFrom(view, "Bb", "Cc"),
      over: (view) => selectCellsFrom(view, "Aa", "Bb"),
      original: [2],
      pasted: ["Bb", "", "", "", "", ""],
      left: ["Bb", "", "", "", "", ""],
    },
    {
      name: "a grid over itself",
      copied: (view) => selectCellsFrom(view, "Aa", "Ff"),
      over: (view) => selectCellsFrom(view, "Aa", "Ff"),
      original: [0],
      pasted: ["Aa", "Bb", "Cc", "Dd", "Ee", "Ff"],
      left: ["", "Bb", "Cc", "Dd", "Ee", "Ff"],
    },
  ])(
    "$name: the comment stays on the words that it stood on, before and after the original goes",
    async (row) => {
      await withEditor(GRID, ({ view, press }) => {
        const id = commentOn(view, {
          from: endOfText(view.state.doc, "Aa") - 2,
          to: endOfText(view.state.doc, row.commented ?? "Ff"),
        });
        row.copied(view);
        const copied = copy(view);
        row.over(view);
        withHTMLElementGlobal(() => pasteClipboard(view, copied));
        expect(markedCells(view, id)).toEqual([...row.pasted, "", "", ""]);

        for (const index of row.original) {
          const { pos, text } = cellPositions(view)[index];
          selectRange(view, pos + 2, pos + 2 + text.length);
          press("Backspace");
        }
        expect(markedCells(view, id)).toEqual([...row.left, "", "", ""]);
      });
    }
  );

  test.each([
    { over: 0, sources: ["b.png", "b.png"], marked: [false, true] },
    { over: 1, sources: ["a.png", "b.png"], marked: [true, true] },
  ])(
    "a commented picture over the picture of cell $over: the mark stays on the pictures it stood on",
    async (row) => {
      await withEditor("| ![x](a.png) | ![y](b.png) | Cc |\n| --- | --- | --- |\n", ({ view }) => {
        const cells = cellPositions(view).map(({ pos }) => pos);
        const id = commentOn(view, { from: cells[0] + 2, to: endOfText(view.state.doc, "Cc") });
        selectCells(view, cells[1], cells[1]);
        const copied = copy(view);
        selectCells(view, cells[row.over], cells[row.over]);
        withHTMLElementGlobal(() => pasteClipboard(view, copied));

        const images: ProseMirrorNode[] = [];
        view.state.doc.descendants((node) => {
          if (node.type.name === "image") images.push(node);
          return true;
        });
        expect(images.map((image) => image.attrs.src)).toEqual([...row.sources]);
        expect(images.map((image) => image.marks.some((mark) => mark.attrs.id === id))).toEqual([
          ...row.marked,
        ]);
      });
    }
  );

  test("a part of the commented words pasted over the whole cell that holds them: the pasted words carry the mark", async () => {
    await withEditor(TABLE, ({ view }) => {
      const right = endOfText(view.state.doc, "Right words");
      const id = commentOn(view, { from: right - 11, to: right });
      selectRange(view, right - 5, right);
      const copied = copy(view);
      const cell = cellHolding(view.state.doc, "Right words");
      selectCells(view, cell, cell);
      withHTMLElementGlobal(() => pasteClipboard(view, copied));

      expect(markedCells(view, id)).toEqual(["", "words", "", ""]);
    });
  });
});

describe("a paste over table cells", () => {
  test("a paste over two table cells, the comment on the right: the right cell keeps the mark", async () => {
    await withEditor(TABLE, ({ view, press }) => {
      const right = endOfText(view.state.doc, "Right words");
      const id = commentOn(view, { from: right - 11, to: right });
      selectRange(view, right - 11, right);
      const copied = copy(view);
      const cells = cellPositions(view);
      selectCells(view, cells[0].pos, cells[1].pos);
      withHTMLElementGlobal(() => pasteClipboard(view, copied));

      const header = view.state.doc.firstChild?.firstChild;
      expect(header?.textContent).toBe("Right wordsRight words");
      expect(header ? markedText(header.child(0), id) : "").toBe("");
      expect(header ? markedText(header.child(1), id) : "").toBe("Right words");

      const after = cellPositions(view)[1];
      selectRange(view, after.pos + 2, after.pos + 2 + "Right words".length);
      press("Backspace");
      expect(markedText(view.state.doc, id)).toBe("");
    });
  });

  test("a paste over two table cells, the comment on the left: the left cell keeps the mark", async () => {
    await withEditor("| Left words | Right |\n| --- | --- |\n| a | b |\n", ({ view, press }) => {
      const left = endOfText(view.state.doc, "Left words");
      const id = commentOn(view, { from: left - 10, to: left });
      selectRange(view, left - 10, left);
      const copied = copy(view);
      const cells = cellPositions(view);
      selectCells(view, cells[0].pos, cells[1].pos);
      withHTMLElementGlobal(() => pasteClipboard(view, copied));

      const header = view.state.doc.firstChild?.firstChild;
      expect(header?.textContent).toBe("Left wordsLeft words");
      expect(header ? markedText(header.child(0), id) : "").toBe("Left words");
      expect(header ? markedText(header.child(1), id) : "").toBe("");

      const before = cellPositions(view)[0];
      selectRange(view, before.pos + 2, before.pos + 2 + "Left words".length);
      press("Backspace");
      expect(markedText(view.state.doc, id)).toBe("");
    });
  });

  test("a paste over two table cells, the comment running on past them: the first cell carries no mark", async () => {
    await withEditor("| Left | Q | Tail |\n| --- | --- | --- |\n| a | b | c |\n", ({ view }) => {
      const q = endOfText(view.state.doc, "Q");
      const id = commentOn(view, { from: q - 1, to: endOfText(view.state.doc, "Tail") });
      expect(markedText(view.state.doc, id)).toBe("QTail");
      selectRange(view, q - 1, q);
      const copied = copy(view);
      const cells = cellPositions(view);
      selectCells(view, cells[0].pos, cells[1].pos);
      withHTMLElementGlobal(() => pasteClipboard(view, copied));

      const header = view.state.doc.firstChild?.firstChild;
      expect(header?.textContent).toBe("QQTail");
      expect(header ? markedText(header.child(0), id) : "").toBe("");
      expect(header ? markedText(header.child(1), id) : "").toBe("Q");
      expect(header ? markedText(header.child(2), id) : "").toBe("Tail");
    });
  });

  test.each([
    ["an image", "![x](i.png)"],
    ["a linked image", "[![x](i.png)](https://u.com)"],
  ])(
    "a paste over a cell that holds %s alone, inside a comment over three cells: the pasted words carry no mark",
    async (_name, image) => {
      await withEditor(`| A | ${image} | B |\n| --- | --- | --- |\n| a | b | c |\n`, ({ view }) => {
        const start = endOfText(view.state.doc, "A") - 1;
        const end = endOfText(view.state.doc, "B");
        const id = commentOn(view, { from: start, to: end });
        const header = () => view.state.doc.firstChild?.firstChild;
        let markedImages = 0;
        header()
          ?.child(1)
          .descendants((node) => {
            if (node.type.name === "image" && node.marks.some((mark) => mark.attrs.id === id))
              markedImages += 1;
            return true;
          });
        expect(markedImages).toBe(1);

        selectRange(view, end - 1, end);
        const copied = copy(view);
        const middle = cellPositions(view)[1].pos;
        selectCells(view, middle, middle);
        withHTMLElementGlobal(() => pasteClipboard(view, copied));

        const cells = [0, 1, 2].map((index) => header()?.child(index));
        expect(cells.map((cell) => cell?.textContent)).toEqual(["A", "B", "B"]);
        expect(cells.map((cell) => (cell ? markedText(cell, id) : ""))).toEqual(["A", "", "B"]);
      });
    }
  );

  test("a copied grid pasted back at a caret: the cells that held the mark keep it", async () => {
    await withEditor("| Left | Q | Tail |\n| --- | --- | --- |\n| a | b | c |\n", ({ view }) => {
      const q = endOfText(view.state.doc, "Q");
      const id = commentOn(view, { from: q - 1, to: endOfText(view.state.doc, "Tail") });
      const { doc } = view.state;
      selectCells(view, cellHolding(doc, "Left"), cellHolding(doc, "Q"));
      const copied = copy(view);
      placeCaret(view, endOfText(view.state.doc, "Left"));
      withHTMLElementGlobal(() => pasteClipboard(view, copied));

      const header = view.state.doc.firstChild?.firstChild;
      expect(header?.textContent).toBe("LeftQTail");
      expect(header ? markedText(header.child(0), id) : "").toBe("");
      expect(header ? markedText(header.child(1), id) : "").toBe("Q");
      expect(header ? markedText(header.child(2), id) : "").toBe("Tail");
    });
  });

  test("a cut of two cells under one mark, then a paste over two table cells: both cells carry the mark", async () => {
    await withEditor("| Q | Q |\n| --- | --- |\n| a | b |\n", ({ view }) => {
      const cells = cellPositions(view);
      const id = commentOn(view, { from: cells[0].pos + 2, to: cells[1].pos + 3 });
      expect(markedText(view.state.doc, id)).toBe("QQ");
      selectCells(view, cells[0].pos, cells[1].pos);
      const cut = cutSelection(view);
      const emptied = cellPositions(view);
      selectCells(view, emptied[0].pos, emptied[1].pos);
      withHTMLElementGlobal(() => pasteEvent(view, cut));

      const header = view.state.doc.firstChild?.firstChild;
      expect(header?.textContent).toBe("QQ");
      expect(header ? markedText(header.child(0), id) : "").toBe("Q");
      expect(header ? markedText(header.child(1), id) : "").toBe("Q");
    });
  });

  test("a saved copy pasted over two table cells once its original is deleted: the first repetition carries the mark", async () => {
    await withEditor(TABLE, ({ view, press }) => {
      const right = endOfText(view.state.doc, "Right words");
      const id = commentOn(view, { from: right - 11, to: right });
      selectRange(view, right - 11, right);
      const copied = copy(view);
      press("Backspace");
      expect(markedText(view.state.doc, id)).toBe("");
      const cells = cellPositions(view);
      selectCells(view, cells[0].pos, cells[1].pos);
      withHTMLElementGlobal(() => pasteClipboard(view, copied));

      const header = view.state.doc.firstChild?.firstChild;
      expect(header?.textContent).toBe("Right wordsRight words");
      expect(header ? markedText(header.child(0), id) : "").toBe("Right words");
      expect(header ? markedText(header.child(1), id) : "").toBe("");
    });
  });

  test("a cut, then a paste over two table cells: the first repetition carries the mark", async () => {
    await withEditor(TABLE, ({ view }) => {
      const right = endOfText(view.state.doc, "Right words");
      const id = commentOn(view, { from: right - 11, to: right });
      selectRange(view, right - 11, right);
      const cut = cutSelection(view);
      const cells = cellPositions(view);
      selectCells(view, cells[0].pos, cells[1].pos);
      withHTMLElementGlobal(() => pasteEvent(view, cut));

      const header = view.state.doc.firstChild?.firstChild;
      expect(header?.textContent).toBe("Right wordsRight words");
      expect(header ? markedText(header.child(0), id) : "").toBe("Right words");
      expect(header ? markedText(header.child(1), id) : "").toBe("");
    });
  });

  test("a drop from outside the editor while two table cells are selected: the dropped words carry no mark", async () => {
    await withEditor(`${DOCUMENT}\n${TABLE}`, ({ view }) => {
      const id = commentOn(view, BETA_GAMMA);
      selectRange(view, BETA_GAMMA.from, BETA_GAMMA.to);
      const copied = copy(view);
      const cells = cellPositions(view);
      selectCells(view, cells[0].pos, cells[1].pos);
      const dataTransfer = new window.DataTransfer();
      dataTransfer.setData("text/html", copied.html);
      dataTransfer.setData("text/plain", copied.text);
      expect(view.dragging).toBeNull();
      const { clientY } = pointerBelow(view, afterBlock(view, "Other text.").after);
      drag(
        view,
        "drop",
        dataTransfer,
        { inside: -1, pos: endOfText(view.state.doc, "Other text.") },
        clientY
      );

      expect(view.state.doc.child(2).textContent).toBe("beta gamma");
      expect(markedIn(view.state.doc, "beta gamma", id)).toBe("");
      expect(spansOf(view.state.doc, id)).toEqual(["beta gamma"]);
    });
  });

  test("a move of table columns under a comment that runs out of the table: the mark stays", async () => {
    await withEditor("| A | B | Q |\n| --- | --- | --- |\n| a | b | Tail |\n", ({ view }) => {
      const q = endOfText(view.state.doc, "Q");
      const id = commentOn(view, { from: q - 1, to: endOfText(view.state.doc, "Tail") });
      const before = spansOf(view.state.doc, id);
      expect(before.join("")).toContain("Q");
      expect(before.join("")).toContain("Tail");
      moveTableColumn({ from: 0, to: 1, pos: endOfText(view.state.doc, "A") })(
        view.state,
        view.dispatch
      );

      expect(view.state.doc.firstChild?.firstChild?.textContent).toBe("BAQ");
      const after = spansOf(view.state.doc, id).join("");
      expect(after).toContain("Q");
      expect(after).toContain("Tail");
    });
  });

  test("a move of table rows under a comment that runs out of the table: the mark stays", async () => {
    await withEditor("| Head words |\n| --- |\n| one |\n| two |\n\nAfter.\n", ({ view }) => {
      const head = endOfText(view.state.doc, "Head words");
      const id = commentOn(view, { from: head - 10, to: endOfText(view.state.doc, "After.") });
      moveTableRow({ from: 1, to: 2, pos: endOfText(view.state.doc, "one") })(
        view.state,
        view.dispatch
      );

      expect(view.state.doc.firstChild?.textContent).toBe("Head wordstwoone");
      const marked = markedText(view.state.doc, id);
      expect(marked.startsWith("Head words")).toBe(true);
      expect(marked.endsWith("After.")).toBe(true);
    });
  });
});
