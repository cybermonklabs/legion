import { describe, expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { Plugin, PluginKey, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import {
  DOCUMENT,
  everyBlock,
  holdersOf,
  idOf,
  selectBlock,
  selectRange,
  withEditor,
} from "./block-id-paste-fixture";
import { blocks } from "./block-schema-fixture";
import {
  copySelection,
  cutSelection,
  endOfText,
  pasteEvent,
  placeCaret,
  withHTMLElementGlobal,
} from "./paste";

function expectEachIdOnce(doc: ProseMirrorNode): void {
  for (const { id } of everyBlock(doc)) expect(holdersOf(doc, id), id).toHaveLength(1);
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
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
      expectEachIdOnce(view.state.doc);
    });
  });
});
