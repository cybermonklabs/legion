import { describe, expect, test } from "bun:test";
import type { EditorView } from "@milkdown/kit/prose/view";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import * as Y from "yjs";
import {
  BY,
  blockOf,
  caretAtEndOf,
  caretAtTheEnd,
  childElement,
  closedSlice,
  dropFromOutside,
  everyBlock,
  holdersOf,
  idOf,
  peerUpdate,
  selectBlock,
  selectTopLevel,
} from "./block-id-paste-fixture";
import { serverBlockSchema } from "./block-schema-fixture";
import { markedText } from "./mark-text";
import { cutSelection, pasteEvent, placeCaret, replayDrag, withHTMLElementGlobal } from "./paste";
import {
  type BuildHooks,
  type BuiltEditor,
  buildInBatches,
  HELD_BLOCKS,
  paragraph as ledgerLine,
  type MidBuild,
  paragraphs,
  type StoredBlock,
  storedBlocks,
  storedId,
  storedIndex,
  textOf,
  UNDRAWN,
} from "./progressive-build-fixture";

function duringAHeldBuild(
  held: (build: MidBuild) => void,
  {
    afterwards = () => {},
    ...hooks
  }: Omit<BuildHooks, "heldAfterTheFirstBatch"> & {
    afterwards?: (built: BuiltEditor) => void;
  } = {}
): Promise<void> {
  return buildInBatches(
    paragraphs(HELD_BLOCKS),
    { ...hooks, heldAfterTheFirstBatch: held },
    afterwards
  );
}

const COMMENT = "comment-1";
const LEDGER_WORDS = "of the ledger";

function commentLedgerWords(fragment: Y.XmlFragment, index: number): void {
  const text = childElement(fragment, index).get(0);
  if (!(text instanceof Y.XmlText)) throw new Error(`the block ${index} holds no text`);
  const at = textOf(text).indexOf(LEDGER_WORDS);
  text.format(at, LEDGER_WORDS.length, { proofComment: { by: BY, id: COMMENT } });
}

function caretAfterLedgerLine(view: EditorView, index: number): void {
  const block = view.state.doc.child(index);
  const end = view.state.doc.resolve(0).posAtIndex(index) + block.nodeSize - 1;
  placeCaret(view, end);
}

describe("a transfer while the build holds blocks it has not drawn", () => {
  test("a cut of a drawn block whose id an undrawn block repeats, pasted, takes a new id and carries the comment no other block holds", async () => {
    let k = "";
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ fragment, view }) => {
        k = storedId(fragment, UNDRAWN);
        selectTopLevel(view, 1);
        const cut = cutSelection(view);
        caretAfterLedgerLine(view, 0);
        withHTMLElementGlobal(() => pasteEvent(view, cut));
        stored = storedBlocks(fragment);
      },
      {
        seed: (fragment) => {
          childElement(fragment, 1).setAttribute("blockId", storedId(fragment, UNDRAWN));
          commentLedgerWords(fragment, 1);
        },
      }
    );

    expect(stored.map((block) => block.text).slice(0, 3)).toEqual([0, 1, 2].map(ledgerLine));
    expect(stored[1]?.id).not.toBe("");
    expect(stored[1]?.id).not.toBe(k);
    expect(stored.filter((block) => block.id === k).map((block) => block.text)).toEqual([
      ledgerLine(UNDRAWN),
    ]);
    expect(stored[1]?.comments).toEqual([COMMENT]);
  });

  test("a cut of a drawn block no other block holds the id of, pasted before the next batch, keeps its id and its comment", async () => {
    let k = "";
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ fragment, view }) => {
        k = storedId(fragment, 1);
        selectTopLevel(view, 1);
        const cut = cutSelection(view);
        caretAfterLedgerLine(view, 0);
        withHTMLElementGlobal(() => pasteEvent(view, cut));
        stored = storedBlocks(fragment);
      },
      { seed: (fragment) => commentLedgerWords(fragment, 1) }
    );

    expect(stored.map((block) => block.text).slice(0, 3)).toEqual([0, 1, 2].map(ledgerLine));
    expect(stored[1]?.id).toBe(k);
    expect(stored[1]?.comments).toEqual([COMMENT]);
  });

  test("a cut of a drawn block whose id an undrawn block repeats, pasted once a peer deleted that undrawn block, keeps the id and the comment", async () => {
    let k = "";
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ fragment, view, ydoc }) => {
        k = storedId(fragment, 1);
        const third = view.state.doc.resolve(0).posAtIndex(2);
        view.dispatch(view.state.tr.setNodeAttribute(third, "blockId", "set-before-the-cut"));
        selectTopLevel(view, 1);
        const cut = cutSelection(view);
        peerUpdate(ydoc, (blocks) => blocks.delete(storedIndex(blocks, ledgerLine(UNDRAWN)), 1));
        caretAfterLedgerLine(view, 0);
        withHTMLElementGlobal(() => pasteEvent(view, cut));
        stored = storedBlocks(fragment);
      },
      {
        seed: (fragment) => {
          childElement(fragment, UNDRAWN).setAttribute("blockId", storedId(fragment, 1));
          commentLedgerWords(fragment, 1);
        },
      }
    );

    expect(stored.map((block) => block.text)).not.toContain(ledgerLine(UNDRAWN));
    expect(stored[1]?.text).toBe(ledgerLine(1));
    expect(stored[1]?.id).toBe(k);
    expect(stored[1]?.comments).toEqual([COMMENT]);
  });

  test("a drop of a cut's HTML, after a peer gave an undrawn block the cut block's id and comment, takes a new id and no mark", async () => {
    let k = "";
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ fragment, view, ydoc }) => {
        k = storedId(fragment, 1);
        selectTopLevel(view, 1);
        const cut = cutSelection(view);
        peerUpdate(ydoc, (blocks) => {
          const tail = storedIndex(blocks, ledgerLine(UNDRAWN));
          childElement(blocks, tail).setAttribute("blockId", k);
          commentLedgerWords(blocks, tail);
        });
        dropFromOutside(view, cut, ledgerLine(0));
        stored = storedBlocks(fragment);
      },
      { seed: (fragment) => commentLedgerWords(fragment, 1) }
    );

    const dropped = stored[1];
    expect(dropped?.text).toBe(ledgerLine(1));
    expect(dropped?.id).not.toBe("");
    expect(dropped?.id).not.toBe(k);
    expect(dropped?.comments).toEqual([]);
    const tail = stored.find((block) => block.text === ledgerLine(UNDRAWN));
    expect(tail?.id).toBe(k);
    expect(tail?.comments).toEqual([COMMENT]);
  });

  test("a drop from outside the editor of HTML naming an undrawn block's id and comment takes a new id and no mark", async () => {
    let k = "";
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ fragment, view }) => {
        k = storedId(fragment, UNDRAWN);
        const { schema } = view.state;
        const mark = schema.marks.proofComment.create({ by: BY, id: COMMENT });
        const copy = schema.nodes.paragraph.create(
          { blockId: k },
          schema.text(LEDGER_WORDS, [mark])
        );
        dropFromOutside(view, closedSlice(view, [copy]), ledgerLine(0));
        stored = storedBlocks(fragment);
      },
      { seed: (fragment) => commentLedgerWords(fragment, UNDRAWN) }
    );

    expect(stored[1]?.text).toBe(LEDGER_WORDS);
    expect(stored[1]?.id).not.toBe("");
    expect(stored[1]?.id).not.toBe(k);
    expect(stored[1]?.comments).toEqual([]);
    const tail = stored.find((block) => block.text === ledgerLine(UNDRAWN));
    expect(tail?.id).toBe(k);
    expect(tail?.comments).toEqual([COMMENT]);
  });

  test("a drag that moves a drawn block whose id an undrawn block repeats gives the moved block a new id", async () => {
    let k = "";
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ fragment, view }) => {
        k = storedId(fragment, UNDRAWN);
        selectTopLevel(view, 1);
        replayDrag(view, true, () => ({ after: view.state.doc.resolve(0).posAtIndex(3) }));
        stored = storedBlocks(fragment);
      },
      {
        seed: (fragment) =>
          childElement(fragment, 1).setAttribute("blockId", storedId(fragment, UNDRAWN)),
      }
    );

    expect(stored.map((block) => block.text).slice(0, 4)).toEqual([0, 2, 3, 1].map(ledgerLine));
    expect(stored[3]?.id).not.toBe("");
    expect(stored[3]?.id).not.toBe(k);
    expect(stored.filter((block) => block.id === k).map((block) => block.text)).toEqual([
      ledgerLine(UNDRAWN),
    ]);
  });

  test("a plain-text paste of a typed block under a free id keeps it once the build draws the rest", async () => {
    let held: string[] = [];
    let drawn: string[] = [];
    let marked = "";
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ view }) => {
        caretAfterLedgerLine(view, 0);
        withHTMLElementGlobal(() =>
          pasteEvent(view, { text: ':::callout{#k9 kind="note" title="T"}\nPasted.\n:::\n' })
        );
        held = holdersOf(view.state.doc, "k9");
      },
      {
        afterwards: ({ fragment, view }) => {
          drawn = holdersOf(view.state.doc, "k9");
          marked = markedText(view.state.doc, COMMENT);
          stored = storedBlocks(fragment);
        },
        blockSchema: serverBlockSchema,
        seed: (fragment) => commentLedgerWords(fragment, UNDRAWN),
      }
    );

    expect(held).toEqual(["Pasted."]);
    expect(drawn).toEqual(["Pasted."]);
    expect(marked).toBe(LEDGER_WORDS);
    expect(stored.filter((block) => block.id === "k9").map((block) => block.text)).toEqual([
      "Pasted.",
    ]);
    expect(
      stored.filter((block) => block.comments.includes(COMMENT)).map((block) => block.text)
    ).toEqual([ledgerLine(UNDRAWN)]);
  });

  test("a plain-text paste of a typed block under an undrawn block's id never takes that id, before or after the build draws that block", async () => {
    let k = "";
    let held: string[] = [];
    let drawn: string[] = [];
    let pasted = "";
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ fragment, view }) => {
        k = storedId(fragment, UNDRAWN);
        caretAfterLedgerLine(view, 0);
        withHTMLElementGlobal(() =>
          pasteEvent(view, { text: `:::callout{#${k} kind="note" title="T"}\nPasted.\n:::\n` })
        );
        held = holdersOf(view.state.doc, k);
      },
      {
        afterwards: ({ fragment, view }) => {
          drawn = holdersOf(view.state.doc, k);
          pasted = everyBlock(view.state.doc).find((block) => block.type === "callout")?.id ?? "";
          stored = storedBlocks(fragment);
        },
        blockSchema: serverBlockSchema,
      }
    );

    expect(held).toEqual([]);
    expect(drawn).toEqual([ledgerLine(UNDRAWN)]);
    expect(pasted).not.toBe("");
    expect(pasted).not.toBe(k);
    expect(stored.filter((block) => block.id === k).map((block) => block.text)).toEqual([
      ledgerLine(UNDRAWN),
    ]);
  });

  test("a plain-text paste of a typed block under a free id keeps it after a peer gives an undrawn block that id and the build draws it", async () => {
    let drawn: { id: string; type: string }[] = [];
    let holders: string[] = [];
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ view, ydoc }) => {
        caretAfterLedgerLine(view, 0);
        withHTMLElementGlobal(() =>
          pasteEvent(view, { text: ':::callout{#k9 kind="note" title="T"}\nPasted.\n:::\n' })
        );
        peerUpdate(ydoc, (blocks) =>
          childElement(blocks, storedIndex(blocks, ledgerLine(UNDRAWN))).setAttribute(
            "blockId",
            "k9"
          )
        );
      },
      {
        afterwards: ({ fragment, view }) => {
          drawn = everyBlock(view.state.doc)
            .filter((block) => block.type === "callout")
            .map(({ id, type }) => ({ id, type }));
          holders = holdersOf(view.state.doc, "k9");
          stored = storedBlocks(fragment);
        },
        blockSchema: serverBlockSchema,
      }
    );

    expect(drawn).toEqual([{ id: "k9", type: "callout" }]);
    expect(holders).toEqual(["Pasted.", ledgerLine(UNDRAWN)]);
    expect(stored.filter((block) => block.id === "k9").map((block) => block.text)).toEqual([
      "Pasted.",
      ledgerLine(UNDRAWN),
    ]);
  });
});

describe("a cut while the build is held", () => {
  for (const [named, early] of [
    ["before the cut", true],
    ["after the cut", false],
  ] as const) {
    test(`a cut of a drawn block pasted while a block not drawn yet holds its id, given ${named}, gives the paste a new id`, async () => {
      let k = "";
      let stored: StoredBlock[] = [];
      await duringAHeldBuild(
        ({ fragment, view, ydoc }) => {
          selectBlock(view, ledgerLine(1));
          const cut = cutSelection(view);
          if (!early) {
            peerUpdate(ydoc, (blocks) =>
              childElement(blocks, storedIndex(blocks, ledgerLine(UNDRAWN))).setAttribute(
                "blockId",
                k
              )
            );
          }
          caretAtEndOf(view, ledgerLine(0));
          pasteEvent(view, cut);
          stored = storedBlocks(fragment);
        },
        {
          seed: (fragment) => {
            k = storedId(fragment, 1);
            if (early) childElement(fragment, UNDRAWN).setAttribute("blockId", k);
          },
        }
      );

      expect(stored.map((block) => block.text).slice(0, 3)).toEqual([0, 1, 2].map(ledgerLine));
      expect(stored[1]?.id).not.toBe(k);
      expect(stored.filter((block) => block.id === k).map((block) => block.text)).toEqual([
        ledgerLine(UNDRAWN),
      ]);
    });
  }

  test("a cut while the build is held, pasted once the build has drawn the whole document, keeps its id and its comment", async () => {
    let k = "";
    let mark = "";
    let cut = { html: "", text: "" };
    let pasted: unknown[] = [];
    await duringAHeldBuild(
      ({ view }) => {
        const { pos } = blockOf(view.state.doc, ledgerLine(1));
        mark = comment(view, "Paragraph", BY, "", { from: pos + 1, to: pos + 10 }).id;
        selectBlock(view, ledgerLine(1));
        cut = cutSelection(view);
      },
      {
        afterwards: ({ handle, view }) => {
          handle.reveal();
          caretAtTheEnd(view);
          pasteEvent(view, cut);
          pasted = [idOf(view.state.doc, ledgerLine(1)), markedText(view.state.doc, mark)];
        },
        seed: (fragment) => {
          k = storedId(fragment, 1);
        },
      }
    );

    expect(pasted).toEqual([k, "Paragraph"]);
  });
});
