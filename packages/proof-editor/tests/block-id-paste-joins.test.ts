import { describe, expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { AllSelection, Plugin, PluginKey, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import {
  BLOCKS,
  BY,
  blockOf,
  CALLOUT,
  caretAtEndOf,
  caretAtTheEnd,
  closedSlice,
  DOCUMENT,
  everyBlock,
  expectEachIdOnce,
  holdersOf,
  idOf,
  idOfType,
  inlineHtml,
  markHolders,
  paragraph,
  selectBlock,
  selectRange,
  selectWords,
  startOfWords,
  TASK,
  withEditor,
} from "./block-id-paste-fixture";
import { blocks } from "./block-schema-fixture";
import { markedText } from "./mark-text";
import {
  cellHolding,
  copySelection,
  cutSelection,
  endOfText,
  pasteEvent,
  placeCaret,
  selectCells,
  withHTMLElementGlobal,
} from "./paste";

function tableRow(doc: ProseMirrorNode, index: number): [string, unknown, unknown][] {
  let table: ProseMirrorNode | null = null;
  doc.forEach((block) => {
    if (table === null && block.type.name === "table") table = block;
  });
  if (table === null) throw new Error("the document holds no table");
  return (table as ProseMirrorNode)
    .child(index)
    .children.map((cell) => [cell.textContent, cell.attrs.blockId, cell.firstChild?.attrs.blockId]);
}

interface Item {
  text: string;
  item: unknown;
  paragraph: unknown;
  label: unknown;
}

function itemsOf(doc: ProseMirrorNode): Item[] {
  const items: Item[] = [];
  doc.descendants((node) => {
    if (node.type.name !== "list_item") return true;
    items.push({
      text: node.textContent,
      item: node.attrs.blockId,
      paragraph: node.firstChild?.attrs.blockId,
      label: node.attrs.label,
    });
    return false;
  });
  return items;
}

function selectLeavingLabels(view: EditorView, from: number, to: number): void {
  view.dispatch(
    view.state.tr
      .setSelection(TextSelection.create(view.state.doc, from, to))
      .setMeta("addToHistory", false)
  );
}

function rewritingEveryParagraph(): Plugin {
  const key = new PluginKey("rewrites-every-paragraph");
  return new Plugin({
    key,
    appendTransaction(transactions, _before, state) {
      if (!transactions.some((tr) => tr.docChanged && tr.getMeta(key) === undefined)) return null;
      const tr = state.tr.setMeta(key, true);
      state.doc.descendants((node, pos) => {
        if (node.type.name === "paragraph") tr.setNodeMarkup(pos, undefined, node.attrs);
      });
      return tr;
    },
  });
}

describe("a paste that joins the blocks around it", () => {
  test("a copy pasted over the boundary of two paragraphs leaves the later paragraph's id on its text, and its comment", async () => {
    await withEditor("A\n\nB\n", ({ view }) => {
      const a = idOf(view.state.doc, "A");
      const b = idOf(view.state.doc, "B");
      const { id } = comment(view, "B", BY, "", { from: 4, to: 5 });
      selectRange(view, 1, 4);
      const copy = copySelection(view);
      selectRange(view, 2, 4);
      pasteEvent(view, copy);

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "AA"],
        ["paragraph", "B"],
      ]);
      expect(idOf(view.state.doc, "AA")).toBe(a);
      expect(idOf(view.state.doc, "B")).toBe(b);
      expect(markHolders(view.state.doc, id)).toEqual([b]);
      expectEachIdOnce(view.state.doc);
    });
  });

  for (const numbered of [true, false]) {
    test(`a copy from an ordered list's first item to its second, pasted over the end of the first item's text to the second's start, leaves both items and their paragraphs their ids, with the labels ${numbered ? "numbered" : "still the load's"}`, async () => {
      await withEditor("1. A\n2. B\n", ({ view }) => {
        const [first, second] = itemsOf(view.state.doc);
        if (numbered) placeCaret(view, 3);
        expect(itemsOf(view.state.doc).map((item) => item.label)).toEqual(
          numbered ? ["1.", "2."] : ["•", "•"]
        );
        selectLeavingLabels(view, 3, 8);
        const copy = copySelection(view);
        selectLeavingLabels(view, 4, 8);
        withHTMLElementGlobal(() => pasteEvent(view, copy));

        expect(itemsOf(view.state.doc)).toEqual([
          { text: "AA", label: "1.", item: first.item, paragraph: first.paragraph },
          { text: "B", label: "2.", item: second.item, paragraph: second.paragraph },
        ]);
        expectEachIdOnce(view.state.doc);
      });
    });
  }

  test("a copy from a quote's start to the next quote's, pasted over the end of the first quote's text to the next one's start, leaves both quotes and their paragraphs their ids", async () => {
    await withEditor("> Alpha\n\n> Beta\n", ({ view }) => {
      const before = everyBlock(view.state.doc);
      expect(before.map((block) => [block.type, block.text])).toEqual([
        ["blockquote", "Alpha"],
        ["paragraph", "Alpha"],
        ["blockquote", "Beta"],
        ["paragraph", "Beta"],
      ]);
      const beta = startOfWords(view.state.doc, "Beta");
      selectRange(view, startOfWords(view.state.doc, "Alpha"), beta);
      const copy = copySelection(view);
      selectRange(view, endOfText(view.state.doc, "Alpha"), beta);
      withHTMLElementGlobal(() => pasteEvent(view, copy));

      expect(everyBlock(view.state.doc)).toEqual(
        before.map((block, index) => ({ ...block, text: index < 2 ? "AlphaAlpha" : "Beta" }))
      );
      expectEachIdOnce(view.state.doc);
    });
  });

  test("a copy from a paragraph's start to the end of a quote inside a quote, pasted over the end of a paragraph's text to the end of a quote's first paragraph, leaves the quote that still holds its last paragraph its id and gives the pasted quote a new one", async () => {
    await withEditor("P\n\n> > X\n\nA\n\n> B\n>\n> C\n", ({ view }) => {
      const held = everyBlock(view.state.doc).map((block) => block.id);
      selectRange(view, startOfWords(view.state.doc, "P"), endOfText(view.state.doc, "X"));
      const copy = copySelection(view);
      selectRange(view, endOfText(view.state.doc, "A"), endOfText(view.state.doc, "B"));
      withHTMLElementGlobal(() => pasteEvent(view, copy));

      const after = everyBlock(view.state.doc);
      expect(after.map((block) => [block.type, block.text])).toEqual([
        ["paragraph", "P"],
        ["blockquote", "X"],
        ["blockquote", "X"],
        ["paragraph", "X"],
        ["paragraph", "AP"],
        ["blockquote", "XC"],
        ["blockquote", "X"],
        ["paragraph", "X"],
        ["paragraph", "C"],
      ]);
      expect(after.slice(0, 6).map((block) => block.id)).toEqual(held.slice(0, 6));
      expect(held).not.toContain(after[6].id);
      expect(held).not.toContain(after[7].id);
      expect(after[8].id).toBe(held[7]);
      expectEachIdOnce(view.state.doc);
    });
  });

  test("a copy from a paragraph's start to the end of a bullet list inside a quote, pasted over the end of a paragraph's text to the start of an ordered list inside a quote, leaves the quote its id and gives the pasted bullet list a new one", async () => {
    await withEditor("P\n\n> - X\n\nA\n\n> 1. B\n>\n> C\n", ({ view }) => {
      const held = everyBlock(view.state.doc).map((block) => block.id);
      selectRange(view, startOfWords(view.state.doc, "P"), endOfText(view.state.doc, "X"));
      const copy = copySelection(view);
      selectRange(view, endOfText(view.state.doc, "A"), startOfWords(view.state.doc, "B"));
      withHTMLElementGlobal(() => pasteEvent(view, copy));

      const after = everyBlock(view.state.doc);
      expect(after.map((block) => [block.type, block.text])).toEqual([
        ["paragraph", "P"],
        ["blockquote", "X"],
        ["bullet_list", "X"],
        ["list_item", "X"],
        ["paragraph", "X"],
        ["paragraph", "AP"],
        ["blockquote", "XBC"],
        ["bullet_list", "XB"],
        ["list_item", "XB"],
        ["paragraph", "XB"],
        ["paragraph", "C"],
      ]);
      expect(after.slice(0, 7).map((block) => block.id)).toEqual(held.slice(0, 7));
      expect(held).not.toContain(after[7].id);
      expect(after.slice(8).map((block) => block.id)).toEqual(held.slice(8));
      expectEachIdOnce(view.state.doc);
    });
  });

  test("a copy from a paragraph's start to the end of a quote inside a quote, pasted at the start of a quote's first paragraph, leaves the quote its id and gives the pasted quotes new ones", async () => {
    await withEditor("P\n\n> > X\n\n> B\n>\n> C\n", ({ view }) => {
      const held = everyBlock(view.state.doc).map((block) => block.id);
      selectRange(view, startOfWords(view.state.doc, "P"), endOfText(view.state.doc, "X"));
      const copy = copySelection(view);
      placeCaret(view, startOfWords(view.state.doc, "B"));
      withHTMLElementGlobal(() => pasteEvent(view, copy));

      const after = everyBlock(view.state.doc);
      expect(after.map((block) => [block.type, block.text])).toEqual([
        ["paragraph", "P"],
        ["blockquote", "X"],
        ["blockquote", "X"],
        ["paragraph", "X"],
        ["blockquote", "PXBC"],
        ["paragraph", "P"],
        ["blockquote", "XB"],
        ["blockquote", "XB"],
        ["paragraph", "XB"],
        ["paragraph", "C"],
      ]);
      expect(after.slice(0, 5).map((block) => block.id)).toEqual(held.slice(0, 5));
      for (const pasted of after.slice(5, 8)) expect(held).not.toContain(pasted.id);
      expect(after.slice(8).map((block) => block.id)).toEqual(held.slice(5));
      expectEachIdOnce(view.state.doc);
    });
  });

  test("a copy from a paragraph's start to the end of a bullet list inside a quote, pasted at the start of an ordered item's paragraph, leaves the item that encloses the paste its id and gives the pasted bullet item a new one", async () => {
    await withEditor("P\n\n> - X\n\n1. B\n2. C\n", ({ view }) => {
      const held = everyBlock(view.state.doc).map((block) => block.id);
      selectRange(view, startOfWords(view.state.doc, "P"), endOfText(view.state.doc, "X"));
      const copy = copySelection(view);
      placeCaret(view, startOfWords(view.state.doc, "B"));
      withHTMLElementGlobal(() => pasteEvent(view, copy));

      const after = everyBlock(view.state.doc);
      expect(after.map((block) => [block.type, block.text])).toEqual([
        ["paragraph", "P"],
        ["blockquote", "X"],
        ["bullet_list", "X"],
        ["list_item", "X"],
        ["paragraph", "X"],
        ["ordered_list", "PXBC"],
        ["list_item", "PXB"],
        ["paragraph", "P"],
        ["blockquote", "XB"],
        ["bullet_list", "XB"],
        ["list_item", "XB"],
        ["paragraph", "XB"],
        ["list_item", "C"],
        ["paragraph", "C"],
      ]);
      expect(after.slice(0, 7).map((block) => block.id)).toEqual(held.slice(0, 7));
      for (const pasted of after.slice(7, 11)) expect(held).not.toContain(pasted.id);
      expect(after.slice(11).map((block) => block.id)).toEqual(held.slice(7));
      expectEachIdOnce(view.state.doc);
    });
  });

  test("a copy from a callout's start to the next callout's, pasted over the end of the first callout's text to the next one's start, leaves both callouts and their paragraphs their ids", async () => {
    const callout = (id: string, words: string) =>
      `:::callout{#${id} kind="note" title="T"}\n${words}\n:::\n`;
    await withEditor(`${callout("c1", "Alpha")}\n${callout("c2", "Beta")}`, ({ view }) => {
      const alpha = idOfType(view.state.doc, "paragraph", "Alpha");
      const beta = idOfType(view.state.doc, "paragraph", "Beta");
      const at = startOfWords(view.state.doc, "Beta");
      selectRange(view, startOfWords(view.state.doc, "Alpha"), at);
      const copy = copySelection(view);
      selectRange(view, endOfText(view.state.doc, "Alpha"), at);
      withHTMLElementGlobal(() => pasteEvent(view, copy));

      expect(holdersOf(view.state.doc, "c1")).toHaveLength(1);
      expect(holdersOf(view.state.doc, "c2")).toEqual(["Beta"]);
      expect(holdersOf(view.state.doc, alpha)).toEqual(["Alpha"]);
      expect(holdersOf(view.state.doc, beta)).toEqual(["Beta"]);
      expectEachIdOnce(view.state.doc);
    });
  });

  test("a cut of a whole paragraph up to an empty one, pasted back at the caret, keeps both paragraphs' ids", async () => {
    await withEditor("A\n\nB\n", ({ view }) => {
      const a = idOf(view.state.doc, "A");
      const b = idOf(view.state.doc, "B");
      view.dispatch(view.state.tr.delete(4, 5));
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "A"],
        ["paragraph", ""],
      ]);
      selectRange(view, 1, 4);
      const cut = cutSelection(view);
      expect(blocks(view.state.doc)).toEqual([["paragraph", ""]]);
      expect(idOf(view.state.doc, "")).toBe(b);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "A"],
        ["paragraph", ""],
      ]);
      expect(idOf(view.state.doc, "A")).toBe(a);
      expect(idOf(view.state.doc, "")).toBe(b);
    });
  });

  test("a copy from a heading's start to the next paragraph's, pasted at that paragraph's start, leaves the paragraph's id on its text, and its comment", async () => {
    await withEditor("# X\n\nB\n", ({ view }) => {
      const x = idOf(view.state.doc, "X");
      const b = idOf(view.state.doc, "B");
      const { id } = comment(view, "B", BY, "", { from: 4, to: 5 });
      selectRange(view, 1, 4);
      const copy = copySelection(view);
      placeCaret(view, 4);
      withHTMLElementGlobal(() => pasteEvent(view, copy));

      expect(blocks(view.state.doc)).toEqual([
        ["heading", "X"],
        ["heading", "X"],
        ["paragraph", "B"],
      ]);
      expect(idOf(view.state.doc, "X", 0)).toBe(x);
      expect([x, b]).not.toContain(idOf(view.state.doc, "X", 1));
      expect(idOf(view.state.doc, "B")).toBe(b);
      expect(markHolders(view.state.doc, id)).toEqual([b]);
      expectEachIdOnce(view.state.doc);
    });
  });

  test("a cut of two cells, undone, then pasted at a caret in the second gives the cells it replaces new ids", async () => {
    await withEditor(
      "| H1 | H2 | H3 |\n| --- | --- | --- |\n| A | B | C |\n",
      ({ view, press }) => {
        const before = tableRow(view.state.doc, 1);
        const { doc } = view.state;
        selectCells(view, cellHolding(doc, "A"), cellHolding(doc, "B"));
        const cut = cutSelection(view);
        press("Mod-z");
        expect(tableRow(view.state.doc, 1)).toEqual(before);
        caretAtEndOf(view, "B");
        withHTMLElementGlobal(() => pasteEvent(view, cut));

        const after = tableRow(view.state.doc, 1);
        expect(after.map(([text]) => text)).toEqual(["A", "A", "B"]);
        expect(after[0]).toEqual(before[0]);
        const held = before.flatMap(([, cell, paragraph]) => [cell, paragraph]);
        for (const [text, cell, paragraph] of after.slice(1)) {
          expect(held, `the pasted cell ${text}`).not.toContain(cell);
          expect(held, `the pasted cell ${text}'s paragraph`).not.toContain(paragraph);
        }
        expectEachIdOnce(view.state.doc);
      }
    );
  });
});

describe("a plain-text paste of a typed block at a paragraph's start", () => {
  for (const [named, written] of [
    ["an id no block holds", (_delta: string) => "c-new"],
    ["the paragraph's own id", (delta: string) => delta],
  ] as const) {
    test(`a callout that writes ${named} leaves the paragraph its id, and its comment`, async () => {
      await withEditor(DOCUMENT, ({ view }) => {
        const delta = idOf(view.state.doc, "Delta.");
        const at = startOfWords(view.state.doc, "Delta.");
        const { id } = comment(view, "Delta", BY, "", { from: at, to: at + 5 });
        placeCaret(view, at);
        const k = written(delta);
        pasteEvent(view, { text: `:::callout{#${k} kind="note" title="T"}\nX\n:::\n` });

        expect(blocks(view.state.doc)).toEqual([
          ["paragraph", "Alpha."],
          ["paragraph", "Beta gamma."],
          ["callout", "X"],
          ["paragraph", "Delta."],
          ["paragraph", "End."],
        ]);
        expect(idOf(view.state.doc, "Delta.")).toBe(delta);
        if (k === delta) expect(idOf(view.state.doc, "X")).not.toBe(delta);
        else expect(idOf(view.state.doc, "X")).toBe(k);
        expect(markHolders(view.state.doc, id)).toEqual([delta]);
        expectEachIdOnce(view.state.doc);
      });
    });
  }
});

describe("a paste's ids through its undo and its redo", () => {
  test("a copy pasted at the start of the next paragraph, undone and redone, leaves that paragraph its id, and its comment", async () => {
    await withEditor("A\n\nB\n", ({ view, press }) => {
      const a = idOf(view.state.doc, "A");
      const b = idOf(view.state.doc, "B");
      const { id } = comment(view, "B", BY, "", { from: 4, to: 5 });
      selectRange(view, 1, 4);
      const copy = copySelection(view);
      placeCaret(view, 4);
      pasteEvent(view, copy);
      const pasted = idOf(view.state.doc, "A", 1);
      expect([idOf(view.state.doc, "A", 0), idOf(view.state.doc, "B")]).toEqual([a, b]);
      expect([a, b]).not.toContain(pasted);

      press("Mod-z");
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "A"],
        ["paragraph", "B"],
      ]);
      expect([idOf(view.state.doc, "A"), idOf(view.state.doc, "B")]).toEqual([a, b]);
      expect(markHolders(view.state.doc, id)).toEqual([b]);

      press("Mod-Shift-z");
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "A"],
        ["paragraph", "A"],
        ["paragraph", "B"],
      ]);
      expect([idOf(view.state.doc, "A", 0), idOf(view.state.doc, "B")]).toEqual([a, b]);
      expect(idOf(view.state.doc, "A", 1)).toBe(pasted);
      expect(markHolders(view.state.doc, id)).toEqual([b]);
      expectEachIdOnce(view.state.doc);
    });
  });
});

describe("a paste that replaces a whole paragraph", () => {
  for (const [named, to, texts] of [
    ["and the boundary after it", 4, ["A", "C"]],
    ["and not the boundary after it", 2, ["A", "", "C"]],
  ] as const) {
    test(`a cut from a paragraph's start to the next one's, pasted over the next paragraph's text ${named}, gives the moved paragraph its id`, async () => {
      await withEditor("A\n\nB\n\nC\n", ({ view }) => {
        const a = idOf(view.state.doc, "A");
        const b = idOf(view.state.doc, "B");
        const c = idOf(view.state.doc, "C");
        selectRange(view, 1, 4);
        const cut = cutSelection(view);
        expect(blocks(view.state.doc).map(([, text]) => text)).toEqual(["B", "C"]);
        expect(idOf(view.state.doc, "B")).toBe(b);
        selectRange(view, 1, to);
        pasteEvent(view, cut);

        expect(blocks(view.state.doc).map(([, text]) => text)).toEqual([...texts]);
        expect(idOf(view.state.doc, "A")).toBe(a);
        expect(idOf(view.state.doc, "C")).toBe(c);
        expect(holdersOf(view.state.doc, b)).toEqual(to === 4 ? [] : [""]);
        expectEachIdOnce(view.state.doc);
      });
    });
  }
});

describe("a paste's ids through a later step that rewrites a block's markup", () => {
  for (const numbered of [true, false]) {
    test(`a copy from an ordered list's first item to its second, pasted at the second's start, leaves the second item and its paragraph their ids, with the labels ${numbered ? "numbered" : "still the load's"}`, async () => {
      await withEditor("1. A\n2. B\n", ({ view }) => {
        const [first, second] = itemsOf(view.state.doc);
        if (numbered) placeCaret(view, 3);
        expect(itemsOf(view.state.doc).map((item) => item.label)).toEqual(
          numbered ? ["1.", "2."] : ["•", "•"]
        );
        selectLeavingLabels(view, 3, 8);
        const copy = copySelection(view);
        selectLeavingLabels(view, 8, 8);
        withHTMLElementGlobal(() => pasteEvent(view, copy));

        const items = itemsOf(view.state.doc);
        expect(items.map((item) => [item.text, item.label])).toEqual([
          ["A", "1."],
          ["A", "2."],
          ["B", "3."],
        ]);
        expect(items[0]).toMatchObject({ item: first.item, paragraph: first.paragraph });
        expect(items[2]).toMatchObject({ item: second.item, paragraph: second.paragraph });
        const held = [first.item, first.paragraph, second.item, second.paragraph];
        expect(held).not.toContain(items[1].item);
        expect(held).not.toContain(items[1].paragraph);
        expectEachIdOnce(view.state.doc);
      });
    });
  }

  test("a copy pasted at a paragraph's start, whose markup another plugin then rewrites, leaves that paragraph its id on its text", async () => {
    await withEditor("A\n\nB\n", ({ view }) => {
      const a = idOf(view.state.doc, "A");
      const b = idOf(view.state.doc, "B");
      view.updateState(
        view.state.reconfigure({ plugins: [rewritingEveryParagraph(), ...view.state.plugins] })
      );
      selectRange(view, 1, 4);
      const copy = copySelection(view);
      placeCaret(view, 4);
      pasteEvent(view, copy);

      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual(["A", "A", "B"]);
      expect(idOf(view.state.doc, "A", 0)).toBe(a);
      expect([a, b]).not.toContain(idOf(view.state.doc, "A", 1));
      expect(idOf(view.state.doc, "B")).toBe(b);
      expectEachIdOnce(view.state.doc);
    });
  });
});

describe("a slice paste and the blocks it joins", () => {
  test("a paste of another document's block under a held id gives it a new id, beside the holder and over it", async () => {
    for (const over of [false, true]) {
      await withEditor(DOCUMENT, ({ view }) => {
        const beta = idOf(view.state.doc, "Beta gamma.");
        const copy = closedSlice(view, [paragraph(view, "Theirs.", beta)]);
        if (over) selectBlock(view, "Beta gamma.");
        else caretAtEndOf(view, "End.");
        pasteEvent(view, copy);

        expect(idOf(view.state.doc, "Theirs.")).not.toBe(beta);
        expect(holdersOf(view.state.doc, beta)).toEqual(over ? [] : ["Beta gamma."]);
      });
    }
  });

  test("a paste of another document's callout gives the callout and its paragraph new ids", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const { schema } = view.state;
      const callout = schema.nodes.callout.create(
        { blockId: "other-k", kind: "note", title: "T" },
        [paragraph(view, "Theirs.", "other-p")]
      );
      const copy = closedSlice(view, [callout]);
      caretAtEndOf(view, "End.");
      pasteEvent(view, copy);

      expect(blocks(view.state.doc).at(-1)).toEqual(["callout", "Theirs."]);
      expect(holdersOf(view.state.doc, "other-k")).toEqual([]);
      expect(holdersOf(view.state.doc, "other-p")).toEqual([]);
      expect(idOf(view.state.doc, "Theirs.")).not.toBe("");
      expect(typeof blockOf(view.state.doc, "Theirs.").node.firstChild?.attrs.blockId).toBe(
        "string"
      );
      expectEachIdOnce(view.state.doc);
    });
  });

  test("a paste of an inline HTML node that names an id no block holds gives no node that id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      caretAtEndOf(view, "Alpha.");
      withHTMLElementGlobal(() =>
        pasteEvent(view, {
          html: '<p><span data-type="html" data-value="X" data-block-id="free-k">X</span></p>',
          text: "X",
        })
      );

      expect(inlineHtml(view.state.doc)).toEqual([["X", null]]);
      expect(holdersOf(view.state.doc, "free-k")).toEqual([]);
    });
  });

  test("an open copy pasted into an empty paragraph leaves the paragraph's id on the pasted words and brings no id of its source and no comment", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const ids = BLOCKS.map(([, text]) => idOf(view.state.doc, text));
      const at = startOfWords(view.state.doc, "Beta");
      const { id } = comment(view, "Beta", BY, "", { from: at, to: at + 4 });
      selectRange(view, at, startOfWords(view.state.doc, "Delta."));
      const copy = copySelection(view);
      const end = endOfText(view.state.doc, "End.");
      view.dispatch(view.state.tr.delete(end - 4, end));
      placeCaret(view, end - 4);
      pasteEvent(view, copy);

      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual([
        "Alpha.",
        "Beta gamma.",
        "Delta.",
        "Beta gamma.",
        "",
      ]);
      expect(idOf(view.state.doc, "Beta gamma.", 1)).toBe(ids[3]);
      expect(ids).not.toContain(idOf(view.state.doc, ""));
      expect(markHolders(view.state.doc, id)).toEqual([ids[1]]);
      expectEachIdOnce(view.state.doc);
    });
  });

  test("an open copy pasted over the first words of a paragraph leaves the paragraph's id and comment on the rest of its words", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const ids = BLOCKS.map(([, text]) => idOf(view.state.doc, text));
      const at = startOfWords(view.state.doc, "Delta.");
      selectRange(view, startOfWords(view.state.doc, "Beta"), at);
      const copy = copySelection(view);
      const { id } = comment(view, "ta.", BY, "", { from: at + 3, to: at + 6 });
      selectRange(view, at, at + 3);
      pasteEvent(view, copy);

      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual([
        "Alpha.",
        "Beta gamma.",
        "Beta gamma.",
        "ta.",
        "End.",
      ]);
      expect(idOf(view.state.doc, "ta.")).toBe(ids[2]);
      expect(markHolders(view.state.doc, id)).toEqual([ids[2]]);
      expect(ids).not.toContain(idOf(view.state.doc, "Beta gamma.", 1));
    });
  });

  for (const [named, from, to] of [
    ["middle", 5, 8],
    ["end", 5, 11],
  ] as const) {
    test(`a closed copy pasted over the ${named} of a paragraph's text leaves the paragraph's id on the words before it and gives the copy a new id`, async () => {
      await withEditor(DOCUMENT, ({ view }) => {
        const ids = BLOCKS.map(([, text]) => idOf(view.state.doc, text));
        selectBlock(view, "Alpha.");
        const copy = copySelection(view);
        const beta = blockOf(view.state.doc, "Beta gamma.").pos + 1;
        selectRange(view, beta + from, beta + to);
        pasteEvent(view, copy);

        const texts = blocks(view.state.doc).map(([, text]) => text);
        expect(texts.slice(0, 3)).toEqual(["Alpha.", "Beta ", "Alpha."]);
        expect(idOf(view.state.doc, "Beta ")).toBe(ids[1]);
        expect(ids).not.toContain(idOf(view.state.doc, "Alpha.", 1));
        expectEachIdOnce(view.state.doc);
      });
    });
  }

  test("a closed copy pasted over the whole text of a paragraph replaces the paragraph with a block of a new id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const ids = BLOCKS.map(([, text]) => idOf(view.state.doc, text));
      selectBlock(view, "Alpha.");
      const copy = copySelection(view);
      selectWords(view, "Beta gamma.");
      pasteEvent(view, copy);

      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual([
        "Alpha.",
        "Alpha.",
        "Delta.",
        "End.",
      ]);
      expect(ids).not.toContain(idOf(view.state.doc, "Alpha.", 1));
      expect(holdersOf(view.state.doc, ids[1])).toEqual([]);
    });
  });

  test("a copy pasted over the whole document gives the block a new id and puts back the comment it covers", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const at = startOfWords(view.state.doc, "Beta");
      const { id } = comment(view, "Beta", BY, "", { from: at, to: at + 4 });
      selectBlock(view, "Beta gamma.");
      const copy = copySelection(view);
      view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
      pasteEvent(view, copy);

      expect(blocks(view.state.doc)).toEqual([["paragraph", "Beta gamma."]]);
      expect(idOf(view.state.doc, "Beta gamma.")).not.toBe(beta);
      expect(markedText(view.state.doc, id)).toBe("Beta");
    });
  });

  for (const [type, markdown, words, wrapper] of [
    ["callout", CALLOUT, "Mine.", "k"],
    ["plan_task", TASK, "Build it.", "t1"],
  ] as const) {
    test(`a copy of two paragraphs pasted at the end of a ${type}'s text keeps the ${type}'s ids and gives the copies new ones`, async () => {
      await withEditor(`${DOCUMENT}\n${markdown}`, ({ view }) => {
        const ids = everyBlock(view.state.doc).map((block) => block.id);
        const inner = idOfType(view.state.doc, "paragraph", words);
        selectRange(
          view,
          startOfWords(view.state.doc, "Alpha."),
          endOfText(view.state.doc, "Beta gamma.")
        );
        const copy = copySelection(view);
        caretAtEndOf(view, words);
        pasteEvent(view, copy);

        const block = view.state.doc.lastChild;
        expect(block?.type.name).toBe(type);
        expect(block?.attrs.blockId).toBe(wrapper);
        expect(block?.textContent).toBe(`${words}Alpha.Beta gamma.`);
        expect(idOfType(view.state.doc, "paragraph", `${words}Alpha.`)).toBe(inner);
        expect(ids).not.toContain(block?.lastChild?.attrs.blockId);
        expectEachIdOnce(view.state.doc);
      });
    });

    test(`a cut of two whole paragraphs pasted at the start of a ${type}'s text moves both into it and keeps the ${type}'s ids`, async () => {
      await withEditor(`${DOCUMENT}\n${markdown}`, ({ view }) => {
        const beta = idOf(view.state.doc, "Beta gamma.");
        const delta = idOf(view.state.doc, "Delta.");
        const inner = idOfType(view.state.doc, "paragraph", words);
        selectRange(
          view,
          startOfWords(view.state.doc, "Beta gamma."),
          startOfWords(view.state.doc, "End.")
        );
        const cut = cutSelection(view);
        placeCaret(view, startOfWords(view.state.doc, words));
        pasteEvent(view, cut);

        const block = view.state.doc.lastChild;
        expect(block?.attrs.blockId).toBe(wrapper);
        expect(block?.textContent).toBe(`Beta gamma.Delta.${words}`);
        expect(holdersOf(view.state.doc, beta)).toEqual(["Beta gamma."]);
        expect(holdersOf(view.state.doc, delta)).toEqual(["Delta."]);
        expect(idOfType(view.state.doc, "paragraph", words)).toBe(inner);
        expectEachIdOnce(view.state.doc);
      });
    });
  }

  const TABLE_FIRST = "| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n\nBeta gamma.\n\nDelta.\n";

  for (const [named, how] of [
    ["an open copy", "copy"],
    ["an open cut", "cut"],
    ["an open cut, undone,", "undone"],
  ] as const) {
    test(`${named} pasted into a cell's text leaves the cell and its paragraph their ids`, async () => {
      await withEditor(TABLE_FIRST, ({ view, press }) => {
        const cell = tableRow(view.state.doc, 1)[0];
        const beta = idOf(view.state.doc, "Beta gamma.");
        const from = startOfWords(view.state.doc, "gamma.");
        const { id } = comment(view, "gamma", BY, "", { from, to: from + 5 });
        selectRange(view, from, startOfWords(view.state.doc, "Delta.") + 3);
        const clipboard = how === "copy" ? copySelection(view) : cutSelection(view);
        if (how === "undone") press("Mod-z");
        caretAtEndOf(view, "A1");
        withHTMLElementGlobal(() => pasteEvent(view, clipboard));

        const [text, cellId, paragraphId] = tableRow(view.state.doc, 1)[0];
        expect(text.startsWith("A1gamma.")).toBe(true);
        expect([cellId, paragraphId]).toEqual([cell[1], cell[2]]);
        expect(markHolders(view.state.doc, id)).toEqual(how === "cut" ? [cell[2]] : [beta]);
        expectEachIdOnce(view.state.doc);
      });
    });
  }

  test("a closed cut pasted into an empty paragraph keeps its id and its comment", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const at = startOfWords(view.state.doc, "Beta");
      const { id } = comment(view, "Beta", BY, "", { from: at, to: at + 4 });
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      const end = endOfText(view.state.doc, "End.");
      view.dispatch(view.state.tr.delete(end - 4, end));
      placeCaret(view, end - 4);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual([
        "Alpha.",
        "Delta.",
        "Beta gamma.",
      ]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
      expect(markedText(view.state.doc, id)).toBe("Beta");
    });
  });

  for (const [named, place, texts] of [
    ["at the start of", 0, ["Alpha.", "Beta gamma.", "Delta.", "End."]],
    ["inside", 3, ["Alpha.", "Del", "Beta gamma.", "ta.", "End."]],
  ] as const) {
    test(`a closed cut pasted ${named} a paragraph's text keeps its id, and the paragraph its id on the words before it`, async () => {
      await withEditor(DOCUMENT, ({ view }) => {
        const ids = BLOCKS.map(([, text]) => idOf(view.state.doc, text));
        selectBlock(view, "Beta gamma.");
        const cut = cutSelection(view);
        placeCaret(view, startOfWords(view.state.doc, "Delta.") + place);
        pasteEvent(view, cut);

        expect(blocks(view.state.doc).map(([, text]) => text)).toEqual([...texts]);
        expect(idOf(view.state.doc, "Beta gamma.")).toBe(ids[1]);
        expect(idOf(view.state.doc, texts[1] === "Del" ? "Del" : "Delta.")).toBe(ids[2]);
        expectEachIdOnce(view.state.doc);
      });
    });
  }

  test("a closed cut pasted over the whole text of another paragraph keeps its id and leaves that paragraph's id to no block", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const ids = BLOCKS.map(([, text]) => idOf(view.state.doc, text));
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      selectWords(view, "Delta.");
      pasteEvent(view, cut);

      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual([
        "Alpha.",
        "Beta gamma.",
        "End.",
      ]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(ids[1]);
      expect(holdersOf(view.state.doc, ids[2])).toEqual([]);
    });
  });

  test("a closed cut pasted over the whole document keeps its id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual([["paragraph", "Beta gamma."]]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
    });
  });

  test("an open cut pasted inside a paragraph's text leaves the paragraph's id on the words before it and moves the whole blocks between", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const ids = BLOCKS.map(([, text]) => idOf(view.state.doc, text));
      selectRange(
        view,
        startOfWords(view.state.doc, "Beta gamma."),
        startOfWords(view.state.doc, "End.")
      );
      const cut = cutSelection(view);
      placeCaret(view, startOfWords(view.state.doc, "Alpha.") + 3);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual([
        "AlpBeta gamma.",
        "Delta.",
        "ha.",
        "End.",
      ]);
      expect(idOf(view.state.doc, "AlpBeta gamma.")).toBe(ids[0]);
      expect(idOf(view.state.doc, "Delta.")).toBe(ids[2]);
      expect(ids).not.toContain(idOf(view.state.doc, "ha."));
    });
  });

  test("a cut and a paste of a whole callout keep the ids of the callout and its paragraph, and its comment", async () => {
    await withEditor(`${DOCUMENT}\n${CALLOUT}`, ({ view }) => {
      const inner = idOfType(view.state.doc, "paragraph", "Mine.");
      const { pos } = blockOf(view.state.doc, "Mine.");
      const { id } = comment(view, "Mine", BY, "", { from: pos + 2, to: pos + 6 });
      selectBlock(view, "Mine.");
      const cut = cutSelection(view);
      caretAtEndOf(view, "Beta gamma.");
      pasteEvent(view, cut);

      expect(blocks(view.state.doc).map(([type]) => type)).toContain("callout");
      expect(idOf(view.state.doc, "Mine.")).toBe("k");
      expect(idOfType(view.state.doc, "paragraph", "Mine.")).toBe(inner);
      expect(markedText(view.state.doc, id)).toBe("Mine");
    });
  });

  test("a copy and a paste of a whole callout give the copy and its paragraph new ids", async () => {
    await withEditor(`${DOCUMENT}\n${CALLOUT}`, ({ view }) => {
      const inner = idOfType(view.state.doc, "paragraph", "Mine.");
      selectBlock(view, "Mine.");
      const copy = copySelection(view);
      caretAtTheEnd(view);
      pasteEvent(view, copy);

      expect(blocks(view.state.doc).slice(-2)).toEqual([
        ["callout", "Mine."],
        ["callout", "Mine."],
      ]);
      expect(idOf(view.state.doc, "Mine.", 0)).toBe("k");
      expect(idOf(view.state.doc, "Mine.", 1)).not.toBe("k");
      expect(holdersOf(view.state.doc, inner)).toEqual(["Mine."]);
      expectEachIdOnce(view.state.doc);
    });
  });
});

describe("a cut pasted into an empty paragraph it did not empty", () => {
  test("a cut of a selected paragraph, undone, then pasted into that paragraph once its text is deleted, gives the pasted paragraph a new id", async () => {
    await withEditor(DOCUMENT, ({ view, press }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      press("Mod-z");
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
      const end = endOfText(view.state.doc, "Beta gamma.");
      view.dispatch(view.state.tr.delete(end - "Beta gamma.".length, end));
      expect(idOf(view.state.doc, "")).toBe(beta);
      placeCaret(view, end - "Beta gamma.".length);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual([
        "Alpha.",
        "Beta gamma.",
        "Delta.",
        "End.",
      ]);
      expect(idOf(view.state.doc, "Beta gamma.")).not.toBe(beta);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
      expectEachIdOnce(view.state.doc);
    });
  });
});

describe("a cut pasted into the paragraph it emptied", () => {
  test("a cut from one paragraph's start to the next one's end, pasted into the emptied paragraph that another plugin then deletes, gives the emptied paragraph's id to no block", async () => {
    await withEditor("Alpha.\n\nBeta.\n\nGamma.\n\nEnd.\n", ({ view }) => {
      const ids = ["Alpha.", "Beta.", "Gamma.", "End."].map((text) => idOf(view.state.doc, text));
      let armed = false;
      const deletesBeta = new Plugin({
        appendTransaction(transactions, _before, state) {
          if (!armed || !transactions.some((tr) => tr.docChanged)) return null;
          armed = false;
          const tr = state.tr;
          state.doc.forEach((block, pos) => {
            if (block.textContent === "Beta.") tr.delete(pos, pos + block.nodeSize);
          });
          return tr;
        },
      });
      view.updateState(view.state.reconfigure({ plugins: [deletesBeta, ...view.state.plugins] }));
      const at = blockOf(view.state.doc, "Beta.").pos + 1;
      selectRange(view, at, endOfText(view.state.doc, "Gamma."));
      const cut = cutSelection(view);
      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual(["Alpha.", "", "End."]);
      placeCaret(view, at);
      armed = true;
      pasteEvent(view, cut);

      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual(["Alpha.", "Gamma.", "End."]);
      expect(["Alpha.", "Gamma.", "End."].map((text) => idOf(view.state.doc, text))).toEqual([
        ids[0],
        ids[2],
        ids[3],
      ]);
      expect(holdersOf(view.state.doc, ids[1])).toEqual([]);
      expectEachIdOnce(view.state.doc);
    });
  });
});
