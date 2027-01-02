import { describe, expect, test } from "bun:test";
import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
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
  markHolders,
  peerUpdate,
  selectBlock,
  selectRange,
  selectTopLevel,
} from "./block-id-paste-fixture";
import { serverBlockSchema } from "./block-schema-fixture";
import { markedText } from "./mark-text";
import {
  copySelection,
  cutSelection,
  inputOf,
  pasteEvent,
  pasteHtml,
  placeCaret,
  replayDrag,
  withHTMLElementGlobal,
} from "./paste";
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

function commentLedgerWords(fragment: Y.XmlFragment, index: number, words = LEDGER_WORDS): void {
  const text = childElement(fragment, index).get(0);
  if (!(text instanceof Y.XmlText)) throw new Error(`the block ${index} holds no text`);
  const at = textOf(text).indexOf(words);
  if (at < 0) throw new Error(`the block ${index} does not hold ${words}`);
  text.format(at, words.length, { proofComment: { by: BY, id: COMMENT } });
}

function caretAfterLedgerLine(view: EditorView, index: number): void {
  const block = view.state.doc.child(index);
  const end = view.state.doc.resolve(0).posAtIndex(index) + block.nodeSize - 1;
  placeCaret(view, end);
}

const FIRST_BATCH = 8;

const PASTE_FORMS = ["the clipboard's HTML", "a local insert"] as const;

function putTheBlocks(
  view: EditorView,
  nodes: readonly ProseMirrorNode[],
  form: (typeof PASTE_FORMS)[number]
): void {
  const { from, to } = view.state.selection;
  if (form === "a local insert") {
    const tr = view.state.tr;
    view.dispatch(
      from === to
        ? tr.insert(from, Fragment.from(nodes.slice()))
        : tr.replaceWith(from, to, Fragment.from(nodes.slice()))
    );
    return;
  }
  const { dom, text } = view.serializeForClipboard(new Slice(Fragment.from(nodes.slice()), 0, 0));
  withHTMLElementGlobal(() => pasteHtml(view, dom.innerHTML, text));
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

  test("a cut of a drawn block whose id an undrawn block repeats, pasted once a peer deleted that undrawn block, takes a new id, since the undrawn block still held the id after the cut, and carries the comment", async () => {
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
    expect(stored[1]?.id).not.toBe("");
    expect(stored[1]?.id).not.toBe(k);
    expect(stored.filter((block) => block.id === k)).toEqual([]);
    expect(stored[1]?.comments).toEqual([COMMENT]);
  });

  test("a cut of a drawn callout whose id an undrawn block repeats, pasted as its Markdown once a peer deleted that undrawn block, takes a new id, since the undrawn block still held the id after the cut", async () => {
    let stored: StoredBlock[] = [];
    await buildInBatches(
      paragraphs(HELD_BLOCKS).replace(
        `${ledgerLine(1)}\n`,
        `:::callout{#k kind="note" title="T"}\n${ledgerLine(1)}\n:::\n`
      ),
      {
        blockSchema: serverBlockSchema,
        heldAfterTheFirstBatch: ({ fragment, view, ydoc }) => {
          selectTopLevel(view, 1);
          const cut = cutSelection(view);
          peerUpdate(ydoc, (blocks) => blocks.delete(storedIndex(blocks, ledgerLine(UNDRAWN)), 1));
          caretAfterLedgerLine(view, 0);
          inputOf(view).shiftKey = true;
          inputOf(view).lastKeyCode = 86;
          withHTMLElementGlobal(() => pasteEvent(view, cut));
          stored = storedBlocks(fragment);
        },
        seed: (fragment) => childElement(fragment, UNDRAWN).setAttribute("blockId", "k"),
      },
      () => {}
    );

    expect(stored.map((block) => block.text)).not.toContain(ledgerLine(UNDRAWN));
    expect(stored[1]?.text).toBe(ledgerLine(1));
    expect(stored[1]?.id).not.toBe("");
    expect(stored[1]?.id).not.toBe("k");
    expect(stored.filter((block) => block.id === "k")).toEqual([]);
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

describe("a paste or an id set while the build holds blocks it has not drawn", () => {
  test("a block pasted while the build runs takes a fresh id where a block not drawn yet holds its id", async () => {
    for (const form of PASTE_FORMS) {
      let undrawn = "";
      let stored: StoredBlock[] = [];
      await duringAHeldBuild(({ fragment, view }) => {
        undrawn = storedId(fragment, UNDRAWN);
        const { schema } = view.state;
        caretAfterLedgerLine(view, 0);
        putTheBlocks(
          view,
          [
            schema.nodes.paragraph.create({ blockId: undrawn }, schema.text("copy words")),
            schema.nodes.paragraph.create(null, schema.text("more words")),
          ],
          form
        );
        stored = storedBlocks(fragment);
      });

      expect(stored.length, form).toBe(HELD_BLOCKS + 2);
      expect(
        stored.slice(1, 3).map((block) => block.text),
        form
      ).toEqual(["copy words", "more words"]);
      expect(stored[1]?.id, `${form}: the pasted block holds no id`).not.toBe("");
      expect(stored[1]?.id, `${form}: the pasted block holds the undrawn block's id`).not.toBe(
        undrawn
      );
      expect(
        stored.filter((block) => block.id === undrawn).map((block) => block.text),
        form
      ).toEqual([ledgerLine(UNDRAWN)]);
    }
  });

  test("two copies pasted while the build runs each take a fresh id", async () => {
    for (const form of PASTE_FORMS) {
      let undrawn = "";
      let stored: StoredBlock[] = [];
      await duringAHeldBuild(({ fragment, view }) => {
        undrawn = storedId(fragment, UNDRAWN);
        const { schema } = view.state;
        caretAfterLedgerLine(view, 0);
        putTheBlocks(
          view,
          [
            schema.nodes.paragraph.create({ blockId: undrawn }, schema.text("copy words")),
            schema.nodes.paragraph.create({ blockId: undrawn }, schema.text("more words")),
          ],
          form
        );
        stored = storedBlocks(fragment);
      });

      expect(stored.length, form).toBe(HELD_BLOCKS + 2);
      expect(
        stored.slice(1, 3).map((block) => block.text),
        form
      ).toEqual(["copy words", "more words"]);
      const copies = stored.slice(1, 3).map((block) => block.id);
      expect(
        copies.filter((id) => id !== "" && id !== undrawn).length,
        `${form}: the copies holding a fresh id`
      ).toBe(2);
      expect(new Set(copies).size, `${form}: the two copies hold one id`).toBe(2);
      expect(
        stored.filter((block) => block.id === undrawn).map((block) => block.text),
        form
      ).toEqual([ledgerLine(UNDRAWN)]);
    }
  });

  test("a paste over a block that repeats an undrawn block's id gives the copy a fresh id", async () => {
    for (const form of PASTE_FORMS) {
      let undrawn = "";
      let stored: StoredBlock[] = [];
      await duringAHeldBuild(
        ({ fragment, view }) => {
          undrawn = storedId(fragment, UNDRAWN);
          const { schema } = view.state;
          selectTopLevel(view, 1);
          putTheBlocks(
            view,
            [
              schema.nodes.paragraph.create({ blockId: undrawn }, schema.text("copy words")),
              schema.nodes.paragraph.create(null, schema.text("more words")),
            ],
            form
          );
          stored = storedBlocks(fragment);
        },
        {
          seed: (fragment) =>
            childElement(fragment, 1).setAttribute("blockId", storedId(fragment, UNDRAWN)),
        }
      );

      expect(stored.length, form).toBe(HELD_BLOCKS + 1);
      expect(
        stored.slice(1, 3).map((block) => block.text),
        form
      ).toEqual(["copy words", "more words"]);
      expect(stored[1]?.id, `${form}: the copy holds no id`).not.toBe("");
      expect(stored[1]?.id, `${form}: the copy holds the undrawn block's id`).not.toBe(undrawn);
      expect(
        stored.filter((block) => block.id === undrawn).map((block) => block.text),
        form
      ).toEqual([ledgerLine(UNDRAWN)]);
    }
  });

  test("an id set on a drawn block that an undrawn block holds is set fresh", async () => {
    let undrawn = "";
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(({ fragment, view }) => {
      undrawn = storedId(fragment, UNDRAWN);
      const second = view.state.doc.resolve(0).posAtIndex(1);
      view.dispatch(view.state.tr.setNodeAttribute(second, "blockId", undrawn));
      stored = storedBlocks(fragment);
    });

    expect(stored.length).toBe(HELD_BLOCKS);
    expect(stored[1]?.text).toBe(ledgerLine(1));
    expect(stored[1]?.id, "the block the id was set on holds none").not.toBe("");
    expect(stored[1]?.id, "the id was left where it was set").not.toBe(undrawn);
    expect(stored.filter((block) => block.id === undrawn).map((block) => block.text)).toEqual([
      ledgerLine(UNDRAWN),
    ]);
  });

  test("a plain-text paste of a typed block whose id a peer gave a block not drawn yet, after a split read the undrawn ids, gives the paste a fresh id", async () => {
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ fragment, view, ydoc }) => {
        caretAfterLedgerLine(view, 0);
        view.dispatch(view.state.tr.split(view.state.selection.from));
        peerUpdate(ydoc, (blocks) =>
          childElement(blocks, blocks.length - 1).setAttribute("blockId", "k")
        );
        caretAfterLedgerLine(view, 0);
        withHTMLElementGlobal(() =>
          pasteEvent(view, { text: ':::callout{#k kind="note" title="T"}\nPasted.\n:::\n' })
        );
        stored = storedBlocks(fragment);
      },
      { blockSchema: serverBlockSchema }
    );

    const pasted = stored.find((block) => block.text === "Pasted.");
    expect(pasted, "the pasted callout in the Yjs document").toBeDefined();
    expect(pasted?.id, "the pasted callout holds no id").not.toBe("");
    expect(stored.filter((block) => block.id === "k").map((block) => block.text)).toEqual([
      ledgerLine(HELD_BLOCKS - 1),
    ]);
  });

  test("a plain-text paste of a typed block whose id an inline node not drawn yet carries keeps that id", async () => {
    let stored: StoredBlock[] = [];
    await duringAHeldBuild(
      ({ fragment, view }) => {
        caretAfterLedgerLine(view, 0);
        withHTMLElementGlobal(() =>
          pasteEvent(view, { text: ':::callout{#k kind="note" title="T"}\nPasted.\n:::\n' })
        );
        stored = storedBlocks(fragment);
      },
      {
        blockSchema: serverBlockSchema,
        seed: (fragment) => {
          const html = new Y.XmlElement("html");
          html.setAttribute("value", "<b>");
          html.setAttribute("blockId", "k");
          childElement(fragment, UNDRAWN).insert(0, [html]);
        },
      }
    );

    const pasted = stored.find((block) => block.text === "Pasted.");
    expect(pasted, "the pasted callout in the Yjs document").toBeDefined();
    expect(pasted?.id).toBe("k");
  });

  test("a copy pasted while the build runs carries no mark of a comment on a block not drawn yet", async () => {
    let held: StoredBlock[] = [];
    let adopted: StoredBlock[] = [];
    let marked = "";
    let markedBlocks: unknown[] = [];
    await duringAHeldBuild(
      ({ fragment, view }) => {
        const { schema } = view.state;
        const mark = schema.marks.proofComment.create({ by: BY, id: COMMENT });
        const copy = schema.nodes.paragraph.create(null, schema.text(LEDGER_WORDS, [mark]));
        const { dom, text } = view.serializeForClipboard(new Slice(Fragment.from(copy), 1, 1));
        caretAfterLedgerLine(view, 0);
        pasteHtml(view, dom.innerHTML, text);
        held = storedBlocks(fragment);
      },
      {
        afterwards: ({ fragment, view }) => {
          adopted = storedBlocks(fragment);
          marked = markedText(view.state.doc, COMMENT);
          markedBlocks = markHolders(view.state.doc, COMMENT);
        },
        seed: (fragment) => commentLedgerWords(fragment, UNDRAWN),
      }
    );

    expect(held[0]?.text).toBe(ledgerLine(0) + LEDGER_WORDS);
    expect(held[0]?.comments, "the pasted copy in the Yjs document").not.toContain(COMMENT);
    expect(held[UNDRAWN]?.comments).toContain(COMMENT);
    expect(
      adopted.filter((block) => block.comments.includes(COMMENT)).map((block) => block.text)
    ).toEqual([ledgerLine(UNDRAWN)]);
    expect(marked).toBe(LEDGER_WORDS);
    expect(markedBlocks).toHaveLength(1);
  });

  for (const how of ["cut", "copy"] as const) {
    test(`a ${how} of a comment's drawn part, pasted ${how === "copy" ? "once that part is deleted and " : ""}while the rest is not drawn, carries no mark`, async () => {
      const last = FIRST_BATCH - 1;
      const tail = "the ledger.";
      const head = `Paragraph ${FIRST_BATCH}`;
      let held: StoredBlock[] = [];
      await duringAHeldBuild(
        ({ fragment, view }) => {
          const block = view.state.doc.resolve(0).posAtIndex(last);
          const start = block + 1 + ledgerLine(last).indexOf(tail);
          selectRange(view, start, start + tail.length);
          const { html, text } = how === "cut" ? cutSelection(view) : copySelection(view);
          if (how === "copy") view.dispatch(view.state.tr.deleteSelection());
          caretAfterLedgerLine(view, 0);
          pasteHtml(view, html, text);
          held = storedBlocks(fragment);
        },
        {
          seed: (fragment) => {
            commentLedgerWords(fragment, last, tail);
            commentLedgerWords(fragment, FIRST_BATCH, head);
          },
        }
      );

      expect(held[0]?.text).toBe(ledgerLine(0) + tail);
      expect(held[0]?.comments, "the pasted part in the Yjs document").not.toContain(COMMENT);
      expect(held[FIRST_BATCH]?.comments).toContain(COMMENT);
    });
  }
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
