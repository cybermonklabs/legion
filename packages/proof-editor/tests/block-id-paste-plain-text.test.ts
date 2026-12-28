import { describe, expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import {
  ASK,
  BLOCKS,
  BY,
  blockOf,
  CALLOUT,
  caretAtEndOf,
  caretAtTheEnd,
  DIRECTIVE,
  DOCUMENT,
  holdersOf,
  idOf,
  inputOf,
  selectBlock,
  selectRange,
  selectWords,
  startOfWords,
  TASK,
  withEditor,
} from "./block-id-paste-fixture";
import { blocks } from "./block-schema-fixture";
import {
  cellHolding,
  copySelection,
  cutSelection,
  pasteClipboard,
  pasteEvent,
  pastePreferringText,
  selectCells,
  serializedSelection,
  withHTMLElementGlobal,
} from "./paste";

describe("a paste of plain text", () => {
  test("a plain-text paste keeps the ids its markdown writes", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      caretAtEndOf(view, "End.");
      pasteClipboard(view, { text: ':::callout{#c9 kind="note" title="T"}\nX.\n:::\n' });

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["callout", "X."]]);
      expect(idOf(view.state.doc, "X.")).toBe("c9");
    });
  });

  test("the editor's copy writes its plain text with each typed block's id and no record mark", async () => {
    let copied = "";
    await withEditor(`Lead.\n\n${CALLOUT}\nAlpha beta.\n`, ({ view }) => {
      const alpha = blockOf(view.state.doc, "Alpha beta.").pos;
      comment(view, "beta", BY, "", { from: alpha + 7, to: alpha + 11 });
      const lead = blockOf(view.state.doc, "Lead.").pos;
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, lead + 2, alpha + 12))
      );
      copied = serializedSelection(view).text;
    });
    expect(copied).toContain("{#k");
    expect(copied).toContain("Mine.");
    expect(copied).toContain("Alpha beta.");
    expect(copied).not.toContain("data-proof");

    await withEditor("Other.\n", ({ view }) => {
      caretAtEndOf(view, "Other.");
      pasteClipboard(view, { text: copied });
      expect(holdersOf(view.state.doc, "k")).toEqual(["Mine."]);
      const marks: string[] = [];
      view.state.doc.descendants((node) => {
        for (const mark of node.marks) marks.push(mark.type.name);
        return true;
      });
      expect(marks.filter((name) => name === "proofComment")).toEqual([]);
    });
  });

  test("words copied from inside a typed block are their words alone in the plain text", async () => {
    await withEditor(`${CALLOUT}\n${ASK}\n${TASK}`, ({ view }) => {
      for (const words of ["Mine", "Which one", "Option", "Build it"]) {
        selectWords(view, words);
        expect(copySelection(view).text, words).toBe(words);
      }
    });
  });

  test("words copied from inside an ask's question to inside one of its options write no directive of the ask", async () => {
    await withEditor(ASK, ({ view }) => {
      const { doc } = view.state;
      selectRange(view, startOfWords(doc, "ich one?"), startOfWords(doc, "Option A") + 3);
      const { text } = copySelection(view);
      expect(text).toContain("ich one?");
      expect(text).toContain("Opt");
      expect(text).not.toContain(":::");
    });
  });

  test("words copied from inside a callout to inside the next plan task write no directive of either", async () => {
    await withEditor(`${CALLOUT}\n${TASK}`, ({ view }) => {
      const { doc } = view.state;
      selectRange(view, startOfWords(doc, "ine."), startOfWords(doc, "Build it.") + 3);
      const { text } = copySelection(view);
      expect(text).toContain("ine.");
      expect(text).toContain("Bui");
      expect(text).not.toContain(":::");
    });
  });

  test("words copied across a bold run inside a callout's paragraph write no directive of the callout", async () => {
    await withEditor(
      ':::callout{#k kind="note" title="T"}\nMine **bold** text.\n:::\n',
      ({ view }) => {
        const { doc } = view.state;
        selectRange(view, startOfWords(doc, "ine "), startOfWords(doc, " text.") + 3);
        const { text } = copySelection(view);
        expect(text).toContain("ine ");
        expect(text).toContain("bold");
        expect(text).toContain(" te");
        expect(text).not.toContain(":::");
      }
    );
  });

  test("a copy of a whole typed block writes its Markdown with its written id", async () => {
    await withEditor(`${CALLOUT}\n${TASK}`, ({ view }) => {
      selectBlock(view, "Mine.");
      expect(copySelection(view).text).toBe(CALLOUT);
      selectBlock(view, "Build it.");
      expect(copySelection(view).text).toBe(TASK);
    });
  });

  test("a copy of a whole ask writes its directive with its written id", async () => {
    await withEditor(ASK, ({ view }) => {
      selectBlock(view, "Which one?Option AAfter");
      expect(copySelection(view).text).toBe(
        ':::ask{#a1 urgency="med" multiple="false"}\nWhich one?\n\n* Option A\n* After\n:::\n'
      );
    });
  });

  test("a cut and a plain-text paste of a typed block keep its id", async () => {
    await withEditor(`${DOCUMENT}\n${CALLOUT}`, ({ view }) => {
      selectBlock(view, "Mine.");
      const { text } = cutSelection(view);
      caretAtTheEnd(view);
      pasteEvent(view, { text });

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["callout", "Mine."]]);
      expect(idOf(view.state.doc, "Mine.")).toBe("k");
    });
  });

  test("a plain-text paste of an id over its only holder gives a new id", async () => {
    await withEditor(`${DOCUMENT}\n${CALLOUT}`, ({ view }) => {
      selectBlock(view, "Mine.");
      pasteClipboard(view, { text: ':::callout{#k kind="note" title="T"}\nNew.\n:::\n' });

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["callout", "New."]]);
      expect(idOf(view.state.doc, "New.")).not.toBe("k");
      expect(holdersOf(view.state.doc, "k")).toEqual([]);
    });
  });

  test("a plain-text paste of a copy of a typed block gives it a new id", async () => {
    await withEditor(`${DOCUMENT}\n${CALLOUT}`, ({ view }) => {
      selectBlock(view, "Mine.");
      const { text } = serializedSelection(view);
      caretAtTheEnd(view);
      pasteClipboard(view, { text });

      expect(blocks(view.state.doc)).toEqual([
        ...BLOCKS,
        ["callout", "Mine."],
        ["callout", "Mine."],
      ]);
      expect(idOf(view.state.doc, "Mine.", 0)).toBe("k");
      expect(idOf(view.state.doc, "Mine.", 1)).not.toBe("k");
    });
  });

  test("a Shift paste of both formats parses the Markdown", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      caretAtEndOf(view, "End.");
      inputOf(view).shiftKey = true;
      inputOf(view).lastKeyCode = 86;
      pastePreferringText(view, { html: "<p>HTML words</p>", text: DIRECTIVE });

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["callout", "Shifted."]]);
      expect(idOf(view.state.doc, "Shifted.")).toBe("k9");
    });
  });

  test("a Shift paste onto table cells reads the text", async () => {
    await withEditor("| A | B |\n| --- | --- |\n| c | d |\n", ({ view }) => {
      const { doc } = view.state;
      selectCells(view, cellHolding(doc, "A"), cellHolding(doc, "B"));
      inputOf(view).shiftKey = true;
      inputOf(view).lastKeyCode = 86;
      withHTMLElementGlobal(() =>
        pastePreferringText(view, {
          html: "<table><tr><td>H1</td><td>H2</td></tr></table>",
          text: "T1\tT2",
        })
      );

      const header = view.state.doc.firstChild?.firstChild;
      expect(header?.textContent).toBe("T1T2");
    });
  });
});
