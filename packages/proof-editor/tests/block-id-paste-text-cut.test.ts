import { describe, expect, test } from "bun:test";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { AllSelection } from "@milkdown/kit/prose/state";
import {
  blockOf,
  cellIds,
  childElement,
  everyBlock,
  holdersOf,
  idOf,
  idOfType,
  peerUpdate,
  selectRange,
  startOfWords,
  withEditor,
} from "./block-id-paste-fixture";
import { blocks } from "./block-schema-fixture";
import {
  cellHolding,
  cutSelection,
  endOfText,
  pasteEvent,
  placeCaret,
  serializedSelection,
  withHTMLElementGlobal,
} from "./paste";

describe("a text cut across blocks", () => {
  test("a cut from the start of one paragraph to the end of the next, pasted into the emptied paragraph, keeps both paragraphs' ids", async () => {
    await withEditor("Alpha.\n\nBeta.\n\nGamma.\n\nEnd.\n", ({ view }) => {
      const texts = ["Alpha.", "Beta.", "Gamma.", "End."];
      const ids = texts.map((text) => idOf(view.state.doc, text));
      const beta = blockOf(view.state.doc, "Beta.").pos;
      selectRange(view, beta + 1, endOfText(view.state.doc, "Gamma."));
      const cut = cutSelection(view);
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", ""],
        ["paragraph", "End."],
      ]);
      placeCaret(view, beta + 1);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual(texts.map((text) => ["paragraph", text]));
      expect(texts.map((text) => idOf(view.state.doc, text))).toEqual(ids);
      for (const id of ids) expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
    });
  });

  test("a cut from the start of one paragraph to the start of a later one, pasted at the caret, keeps every paragraph's id", async () => {
    await withEditor("Alpha.\n\nBeta.\n\nGamma.\n\nEnd.\n", ({ view }) => {
      const texts = ["Alpha.", "Beta.", "Gamma.", "End."];
      const ids = texts.map((text) => idOf(view.state.doc, text));
      selectRange(
        view,
        blockOf(view.state.doc, "Beta.").pos + 1,
        blockOf(view.state.doc, "End.").pos + 1
      );
      const cut = cutSelection(view);
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "End."],
      ]);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual(texts.map((text) => ["paragraph", text]));
      expect(texts.map((text) => idOf(view.state.doc, text))).toEqual(ids);
      for (const id of ids) expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
    });
  });

  test("a cut from the end of one paragraph's text to the end of a later one's, pasted at the caret, keeps every paragraph's id", async () => {
    await withEditor("Alpha.\n\nBeta.\n\nGamma.\n\nEnd.\n", ({ view }) => {
      const texts = ["Alpha.", "Beta.", "Gamma.", "End."];
      const ids = texts.map((text) => idOf(view.state.doc, text));
      selectRange(view, endOfText(view.state.doc, "Alpha."), endOfText(view.state.doc, "Gamma."));
      const cut = cutSelection(view);
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "End."],
      ]);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual(texts.map((text) => ["paragraph", text]));
      expect(texts.map((text) => idOf(view.state.doc, text))).toEqual(ids);
      for (const id of ids) expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
    });
  });

  test("a cut from the start of one list item to the end of the next, pasted into the emptied item, keeps both items' and their paragraphs' ids", async () => {
    await withEditor("- one\n- two\n- three\n\nEnd.\n", ({ view }) => {
      const idsOf = (text: string): string[] =>
        ["list_item", "paragraph"].map((type) => idOfType(view.state.doc, type, text));
      const before = { two: idsOf("two"), three: idsOf("three") };
      const two = endOfText(view.state.doc, "two") - "two".length;
      selectRange(view, two, endOfText(view.state.doc, "three"));
      const cut = cutSelection(view);
      expect(blocks(view.state.doc)).toEqual([
        ["bullet_list", "one"],
        ["paragraph", "End."],
      ]);
      placeCaret(view, two);
      withHTMLElementGlobal(() => pasteEvent(view, cut));

      expect(blocks(view.state.doc)).toEqual([
        ["bullet_list", "onetwothree"],
        ["paragraph", "End."],
      ]);
      expect({ two: idsOf("two"), three: idsOf("three") }).toEqual(before);
      for (const { id } of everyBlock(view.state.doc)) {
        expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
      }
    });
  });

  test("a cut from the start of one list item's text to the start of a later item's, pasted at the caret, keeps every item's and its paragraph's id", async () => {
    await withEditor("- one\n- two\n- three\n- four\n\nEnd.\n", ({ view }) => {
      const texts = ["one", "two", "three", "four"];
      const idsOf = (text: string): string[] =>
        ["list_item", "paragraph"].map((type) => idOfType(view.state.doc, type, text));
      const before = texts.map(idsOf);
      selectRange(
        view,
        endOfText(view.state.doc, "two") - "two".length,
        endOfText(view.state.doc, "four") - "four".length
      );
      const cut = cutSelection(view);
      expect(blocks(view.state.doc)).toEqual([
        ["bullet_list", "onefour"],
        ["paragraph", "End."],
      ]);
      expect(idsOf("four")).toEqual(before[3]);
      withHTMLElementGlobal(() => pasteEvent(view, cut));

      expect(blocks(view.state.doc)).toEqual([
        ["bullet_list", "onetwothreefour"],
        ["paragraph", "End."],
      ]);
      expect(view.state.doc.firstChild?.childCount).toBe(4);
      expect(texts.map(idsOf)).toEqual(before);
      for (const { id } of everyBlock(view.state.doc)) {
        expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
      }
    });
  });

  test("a copy, no cut, pasted into an emptied list item moves no id to the blocks it puts there", async () => {
    await withEditor("- one\n- two\n- three\n\nEnd.\n", ({ view }) => {
      const idsOf = (text: string): string[] =>
        ["list_item", "paragraph"].map((type) => idOfType(view.state.doc, type, text));
      const emptied = idsOf("two");
      const two = endOfText(view.state.doc, "two") - "two".length;
      selectRange(view, two, endOfText(view.state.doc, "three"));
      const copy = serializedSelection(view);
      view.dispatch(view.state.tr.delete(two, two + "two".length));
      expect(idsOf("")).toEqual(emptied);
      placeCaret(view, two);
      withHTMLElementGlobal(() => pasteEvent(view, copy));

      expect(blocks(view.state.doc)).toEqual([
        ["bullet_list", "onetwothreethree"],
        ["paragraph", "End."],
      ]);
      for (const id of idsOf("two")) expect(emptied).not.toContain(id);
      for (const { id } of everyBlock(view.state.doc)) {
        expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
      }
    });
  });

  test("a cut from the start of one cell's text to the end of the next cell's, pasted back at the first cell, keeps both cells' and their paragraphs' ids", async () => {
    await withEditor("| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n", ({ view }) => {
      const before = { a1: cellIds(view, "A1"), a2: cellIds(view, "A2") };
      const a1 = cellHolding(view.state.doc, "A1");
      selectRange(view, a1 + 2, endOfText(view.state.doc, "A2"));
      const cut = cutSelection(view);
      expect(view.state.doc.firstChild?.textContent).toBe("H1H2B1B2");
      placeCaret(view, a1 + 2);
      withHTMLElementGlobal(() => pasteEvent(view, cut));

      expect(view.state.doc.firstChild?.textContent).toBe("H1H2A1A2B1B2");
      expect({ a1: cellIds(view, "A1"), a2: cellIds(view, "A2") }).toEqual(before);
      for (const { id } of everyBlock(view.state.doc)) {
        expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
      }
    });
  });

  test("a cut from the start of a paragraph's text to the start of the next's, both holding one id, pasted over the document once the next is gone, keeps that id on the cut paragraph", async () => {
    await withEditor("A\n\nB\n\nEnd\n", ({ view, ydoc }) => {
      const k = idOf(view.state.doc, "A");
      peerUpdate(ydoc, (fragment) => childElement(fragment, 1).setAttribute("blockId", k));
      expect(holdersOf(view.state.doc, k)).toEqual(["A", "B"]);
      selectRange(view, 1, 4);
      const cut = cutSelection(view);
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "B"],
        ["paragraph", "End"],
      ]);
      view.dispatch(view.state.tr.delete(0, view.state.doc.child(0).nodeSize));
      expect(holdersOf(view.state.doc, k)).toEqual([]);
      view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "A"],
        ["paragraph", ""],
      ]);
      expect(holdersOf(view.state.doc, k)).toEqual(["A"]);
      for (const { id } of everyBlock(view.state.doc)) {
        expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
      }
    });
  });

  test("a cut from the end of a paragraph to inside a later one, over a table whose paragraph holds the first paragraph's id, pasted over the document once the joined paragraph is gone, keeps that id on the table's paragraph", async () => {
    await withEditor(
      "A\n\n| H1 | H2 |\n| --- | --- |\n| Beta | B2 |\n\nGamma\n\nEnd\n",
      ({ view, ydoc }) => {
        const k = idOf(view.state.doc, "A");
        peerUpdate(ydoc, (fragment) => {
          const beta = childElement(childElement(childElement(fragment, 1), 1), 0);
          childElement(beta, 0).setAttribute("blockId", k);
        });
        expect(holdersOf(view.state.doc, k)).toEqual(["A", "Beta"]);
        const { doc } = view.state;
        selectRange(view, endOfText(doc, "A"), startOfWords(doc, "Gamma") + 2);
        const cut = cutSelection(view);
        expect(blocks(view.state.doc)).toEqual([
          ["paragraph", "Amma"],
          ["paragraph", "End"],
        ]);
        view.dispatch(view.state.tr.delete(0, view.state.doc.child(0).nodeSize));
        expect(holdersOf(view.state.doc, k)).toEqual([]);
        view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
        withHTMLElementGlobal(() => pasteEvent(view, cut));

        expect(holdersOf(view.state.doc, k)).toEqual(["Beta"]);
        for (const { id } of everyBlock(view.state.doc)) {
          expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
        }
      }
    );
  });

  // A move pasted into an empty block that the cut did not empty takes the ids a copy of the same
  // text pasted there takes, under the rules of any paste: the restore of an emptied block does
  // not reach it. Each shape runs the move and the copy over the same document.
  for (const shape of [
    {
      name: "a paragraph",
      markdown: "Alpha.\n\nBeta.\n\nGamma.\n\nEnd.\n\nX.\n",
      first: "Beta.",
      last: "Gamma.",
      empty: "X.",
    },
    {
      name: "a list item",
      markdown: "- one\n- two\n- three\n- four\n\nEnd.\n",
      first: "two",
      last: "three",
      empty: "four",
    },
    {
      name: "a table cell",
      markdown: "| H1 | H2 |\n| --- | --- |\n| A1 | A2 |\n| B1 | B2 |\n| C1 | C2 |\n",
      first: "A1",
      last: "A2",
      empty: "C1",
    },
  ]) {
    test(`a move pasted into ${shape.name} the cut did not empty takes the ids a copy pasted there takes`, async () => {
      const pasteInto = async (move: boolean): Promise<string[]> => {
        let kept: string[] = [];
        await withEditor(shape.markdown, ({ view }) => {
          /** The last textblock reading `text`, with its id and its parent block's. */
          const holding = (text: string): { pos: number; ids: unknown[] } => {
            let found: { node: ProseMirrorNode; pos: number } | null = null;
            view.state.doc.descendants((node, pos) => {
              if (node.isTextblock && node.textContent === text) found = { node, pos };
              return true;
            });
            if (found === null) throw new Error(`no textblock reads ${JSON.stringify(text)}`);
            const { node, pos } = found as { node: ProseMirrorNode; pos: number };
            const $inside = view.state.doc.resolve(pos + 1);
            const parent = $inside.depth > 1 ? $inside.node($inside.depth - 1).attrs.blockId : null;
            return { pos, ids: [node.attrs.blockId, parent] };
          };
          const empty = holding(shape.empty);
          view.dispatch(view.state.tr.delete(empty.pos + 1, empty.pos + 1 + shape.empty.length));
          const first = holding(shape.first);
          const last = holding(shape.last);
          selectRange(view, first.pos + 1, last.pos + 1 + shape.last.length);
          const clipboard = move ? cutSelection(view) : serializedSelection(view);
          let emptyPos = -1;
          view.state.doc.descendants((node, pos) => {
            if (node.isTextblock && node.attrs.blockId === empty.ids[0]) emptyPos = pos;
            return true;
          });
          placeCaret(view, emptyPos + 1);
          withHTMLElementGlobal(() => pasteEvent(view, clipboard));

          kept = holding(shape.first).ids.map((id) =>
            id !== null && empty.ids.includes(id) ? "kept" : "fresh"
          );
          if (move) {
            expect(holding(shape.last).ids).toEqual(last.ids);
            expect(holdersOf(view.state.doc, first.ids[0] as string)).toEqual([""]);
          }
          for (const { id } of everyBlock(view.state.doc)) {
            expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
          }
        });
        return kept;
      };
      expect(await pasteInto(true)).toEqual(await pasteInto(false));
    });
  }
});
