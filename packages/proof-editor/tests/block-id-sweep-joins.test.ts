import { describe, expect, test } from "bun:test";
import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import { AllSelection, NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { holdEditsToBlock } from "../src/block-edit-hold";
import { createProofEditor } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { endOfTask } from "../src/progressive-build";
import {
  ASK,
  BLOCKS,
  BY,
  blockOf,
  CALLOUT,
  caretAtEndOf,
  caretAtTheEnd,
  childElement,
  closedSlice,
  DOCUMENT,
  everyBlock,
  holdersOf,
  idOf,
  idOfType,
  inlineHtml,
  inputOf,
  paragraph,
  peerUpdate,
  selectBlock,
  selectRange,
  selectWords,
  startOfWords,
  TASK,
  withEditor,
} from "./block-id-paste-fixture";
import { blocks, serverBlockSchema } from "./block-schema-fixture";
import { withDomWindow } from "./dom-window";
import { markedText } from "./mark-text";
import { withMarksEditor } from "./marks-editor";
import {
  cellHolding,
  copySelection,
  cutSelection,
  endOfText,
  pasteEvent,
  pastePreferringText,
  placeCaret,
  replayDrag,
  selectCells,
  serializedSelection,
  withHTMLElementGlobal,
} from "./paste";
import { paragraphs as ledger, paragraph as ledgerLine, textOf } from "./progressive-build-fixture";

function markHolders(doc: ProseMirrorNode, markId: string): unknown[] {
  const holders: unknown[] = [];
  doc.descendants((node) => {
    if (!node.isTextblock) return true;
    let marked = false;
    node.forEach((child) => {
      if (child.marks.some((mark) => mark.attrs.id === markId)) marked = true;
    });
    if (marked) holders.push(node.attrs.blockId);
    return false;
  });
  return holders;
}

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

function expectEachIdOnce(doc: ProseMirrorNode): void {
  for (const { id } of everyBlock(doc)) expect(holdersOf(doc, id), id).toHaveLength(1);
}

function storedBlocks(fragment: Y.XmlFragment): [unknown, string][] {
  return fragment.toArray().map((block) => {
    const id = block instanceof Y.XmlElement ? block.getAttribute("blockId") : null;
    return [id, textOf(block)];
  });
}

async function withTwoEditors(
  markdown: string,
  run: (first: EditorView, second: EditorView) => void
): Promise<void> {
  const ydoc = new Y.Doc();
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: serverBlockSchema });
  prosemirrorToYXmlFragment(parseMarkdown(markdown), ydoc.getXmlFragment("prosemirror"));
  try {
    await withDomWindow(async (window) => {
      const open = () =>
        createProofEditor(
          window.document.body.appendChild(
            window.document.createElement("div")
          ) as unknown as HTMLElement,
          {
            blockSchema: serverBlockSchema,
            heatMapMode: "hidden",
            onMarkClick: () => {},
            onMarkHover: () => {},
            user: { color: "#0369a1", name: "alice" },
            ydoc,
          }
        );
      const first = await open();
      const second = await open();
      try {
        run(first.view, second.view);
      } finally {
        await second.destroy();
        await first.destroy();
      }
    });
  } finally {
    ydoc.destroy();
  }
}

const LEDGER = 12;
const UNDRAWN = 9;

async function whileTheBuildIsHeld(
  seed: (fragment: Y.XmlFragment) => void,
  held: (view: EditorView, ydoc: Y.Doc) => void,
  built: (view: EditorView) => void = () => {}
): Promise<[unknown, string][]> {
  const { parseMarkdown } = await createHeadlessProof({});
  const ydoc = new Y.Doc();
  const fragment = ydoc.getXmlFragment("prosemirror");
  prosemirrorToYXmlFragment(parseMarkdown(ledger(LEDGER)), fragment);
  seed(fragment);
  let stored: [unknown, string][] = [];
  try {
    await withDomWindow(async (window) => {
      const root = window.document.body.appendChild(
        window.document.createElement("div")
      ) as unknown as HTMLElement;
      let view: EditorView | undefined;
      let acted = false;
      const handle = await createProofEditor(root, {
        beforeBuild: (building) => {
          view = building;
        },
        betweenBatches: async (batchesDone) => {
          await endOfTask();
          if (batchesDone !== 1 || view === undefined) return;
          if (view.state.doc.childCount >= LEDGER) {
            throw new Error("the build had drawn the whole document when the row acted");
          }
          acted = true;
          held(view, ydoc);
          stored = storedBlocks(fragment);
        },
        heatMapMode: "hidden",
        onMarkClick: () => {},
        onMarkHover: () => {},
        user: { color: "#0369a1", name: "alice" },
        ydoc,
      });
      try {
        if (!acted) throw new Error("the build never held after its first batch");
        handle.reveal();
        built(handle.view);
      } finally {
        await handle.destroy();
      }
    });
  } finally {
    ydoc.destroy();
  }
  return stored;
}

function ledgerBlock(fragment: Y.XmlFragment, index: number): Y.XmlElement {
  const block = fragment.toArray().find((found) => textOf(found) === ledgerLine(index));
  if (!(block instanceof Y.XmlElement)) throw new Error(`no block reads ${ledgerLine(index)}`);
  return block;
}

function ledgerId(fragment: Y.XmlFragment, index: number): string {
  const id = ledgerBlock(fragment, index).getAttribute("blockId");
  if (typeof id !== "string" || id === "") throw new Error(`the block ${index} carries no id`);
  return id;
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

describe("the copy a cut writes and the record of what it moved", () => {
  test("a cut with no cut event, of the tail of one of two holders of an id and all of the other, pasted over the document once the first is gone, gives that id to no block, since the first still held it after the cut", async () => {
    await withEditor("Xx\n\nYy\n\nEnd\n", ({ view, ydoc }) => {
      const k = idOf(view.state.doc, "Xx");
      peerUpdate(ydoc, (fragment) => childElement(fragment, 1).setAttribute("blockId", k));
      expect(holdersOf(view.state.doc, k)).toEqual(["Xx", "Yy"]);
      selectRange(view, 2, 7);
      const clipboard = serializedSelection(view);
      view.dispatch(view.state.tr.deleteSelection().setMeta("uiEvent", "cut"));
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "X"],
        ["paragraph", "End"],
      ]);
      expect(holdersOf(view.state.doc, k)).toEqual(["X"]);
      view.dispatch(view.state.tr.delete(0, view.state.doc.child(0).nodeSize));
      expect(holdersOf(view.state.doc, k)).toEqual([]);
      view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
      pasteEvent(view, clipboard);

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "x"],
        ["paragraph", "Yy"],
      ]);
      expect(holdersOf(view.state.doc, k)).toEqual([]);
      expectEachIdOnce(view.state.doc);
    });
  });

  for (const [named, access, select] of [
    ["with nothing selected", "edit", (view: EditorView) => caretAtEndOf(view, "End.")],
    ["in a view that reads", "read", (view: EditorView) => selectBlock(view, "Delta.")],
  ] as const) {
    test(`a cut ${named}, then a copy of a whole callout in the same task, writes the callout with its id`, async () => {
      await withMarksEditor(
        `${DOCUMENT}\n${CALLOUT}`,
        ({ view }) => {
          select(view);
          const before = view.state.doc;
          const cut = cutSelection(view);
          expect(cut.html).toBe("");
          expect(view.state.doc.eq(before)).toBe(true);
          const callout = Fragment.from(blockOf(view.state.doc, "Mine.").node);
          const { dom, text } = view.serializeForClipboard(new Slice(callout, 0, 0));

          expect(text).toBe(CALLOUT);
          const section = dom.querySelector('section[data-proof-block-type="callout"]');
          expect(section?.getAttribute("data-block-id")).toBe("k");
        },
        { access, blockSchema: serverBlockSchema }
      );
    });
  }
});

describe("the ids a local drop carries", () => {
  function giveInlineId(ydoc: Y.Doc, path: readonly number[], id: string): void {
    peerUpdate(ydoc, (fragment) => {
      const html = new Y.XmlElement("html");
      html.setAttribute("value", "X");
      html.setAttribute("blockId", id);
      let parent: Y.XmlFragment | Y.XmlElement = fragment;
      for (const index of path) parent = childElement(parent, index);
      (parent as Y.XmlElement).insert(0, [html]);
    });
  }

  test("a copy drag of a quote whose inline node holds a paragraph's id drops a copy whose inline node holds no id", async () => {
    await withEditor("> Q words.\n\nP words.\n\nB words.\n", ({ view, ydoc }) => {
      const k = idOf(view.state.doc, "P words.");
      const quote = idOf(view.state.doc, "Q words.");
      giveInlineId(ydoc, [0, 0], k);
      expect(inlineHtml(view.state.doc)).toEqual([["X", k]]);
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, 0)));
      replayDrag(view, false, () => ({ after: blockOf(view.state.doc, "B words.").pos }));

      expect(blocks(view.state.doc).map(([type]) => type)).toEqual([
        "blockquote",
        "paragraph",
        "paragraph",
        "blockquote",
      ]);
      expect(inlineHtml(view.state.doc)).toEqual([
        ["X", k],
        ["X", null],
      ]);
      expect(view.state.doc.child(0).attrs.blockId).toBe(quote);
      expect(view.state.doc.child(3).attrs.blockId).not.toBe(quote);
      expect(holdersOf(view.state.doc, k)).toEqual(["P words."]);
      expectEachIdOnce(view.state.doc);
    });
  });

  test("a move drag of a quote whose inline node holds a paragraph's id moves the quote with its id and its inline node with none", async () => {
    await withEditor("P words.\n\n> Q words.\n\nB words.\n", ({ view, ydoc }) => {
      const k = idOf(view.state.doc, "P words.");
      giveInlineId(ydoc, [1, 0], k);
      expect(inlineHtml(view.state.doc)).toEqual([["X", k]]);
      const quote = view.state.doc.child(1).attrs.blockId;
      const at = view.state.doc.child(0).nodeSize;
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, at)));
      replayDrag(view, true, () => ({ after: 0, pointer: 0 }));

      expect(blocks(view.state.doc).map(([type]) => type)).toEqual([
        "blockquote",
        "paragraph",
        "paragraph",
      ]);
      expect(view.state.doc.child(0).attrs.blockId).toBe(quote);
      expect(inlineHtml(view.state.doc)).toEqual([["X", null]]);
      expect(holdersOf(view.state.doc, k)).toEqual(["P words."]);
      expectEachIdOnce(view.state.doc);
    });
  });
});

describe("a cut's record and the open cut", () => {
  test("a cut of part of a comment's words, pasted elsewhere, leaves the comment on the rest alone and every paragraph its id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const ids = BLOCKS.map(([, text]) => idOf(view.state.doc, text));
      const at = startOfWords(view.state.doc, "Beta gamma");
      const { id } = comment(view, "Beta gamma", BY, "", { from: at, to: at + 10 });
      selectWords(view, "gamma");
      const cut = cutSelection(view);
      caretAtEndOf(view, "End.");
      pasteEvent(view, cut);

      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual([
        "Alpha.",
        "Beta .",
        "Delta.",
        "End.gamma",
      ]);
      expect(markedText(view.state.doc, id)).toBe("Beta ");
      expect(everyBlock(view.state.doc).map((block) => block.id)).toEqual(ids);
    });
  });

  test("a cut across two paragraphs under one comment, pasted at the end of another, moves the later paragraph's id and both parts of the comment", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const delta = idOf(view.state.doc, "Delta.");
      const from = startOfWords(view.state.doc, "gamma.");
      const to = startOfWords(view.state.doc, "Delta.") + 3;
      const { id } = comment(view, "gamma.Del", BY, "", { from, to });
      selectRange(view, from, to);
      const cut = cutSelection(view);
      caretAtEndOf(view, "End.");
      pasteEvent(view, cut);

      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual([
        "Alpha.",
        "Beta ta.",
        "End.gamma.",
        "Del",
      ]);
      expect(idOf(view.state.doc, "Del")).toBe(delta);
      expect(markedText(view.state.doc, id)).toBe("gamma.Del");
      expectEachIdOnce(view.state.doc);
    });
  });

  test("a copy pasted after its original is deleted gives the copy a new id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const copy = copySelection(view);
      view.dispatch(view.state.tr.deleteSelection());
      caretAtTheEnd(view);
      pasteEvent(view, copy);

      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
    });
  });

  test("a cut of the whole document pasted into the paragraph left in its place gives every block back its id and the comment", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const ids = BLOCKS.map(([, text]) => idOf(view.state.doc, text));
      const at = startOfWords(view.state.doc, "Beta");
      const { id } = comment(view, "Beta", BY, "", { from: at, to: at + 4 });
      view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
      const cut = cutSelection(view);
      expect(blocks(view.state.doc)).toEqual([["paragraph", ""]]);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual(BLOCKS);
      expect(BLOCKS.map(([, text]) => idOf(view.state.doc, text))).toEqual(ids);
      expect(markedText(view.state.doc, id)).toBe("Beta");
    });
  });

  test("a cut of one of two holders of an id, pasted while the other still holds it, gives the paste a new id", async () => {
    await withEditor("Alpha.\n\nBeta.\n\nBeta.\n\nEnd.\n", ({ view, ydoc }) => {
      const shared = idOf(view.state.doc, "Beta.", 0);
      peerUpdate(ydoc, (fragment) => childElement(fragment, 2).setAttribute("blockId", shared));
      expect(holdersOf(view.state.doc, shared)).toEqual(["Beta.", "Beta."]);
      selectBlock(view, "Beta.", 0);
      const cut = cutSelection(view);
      caretAtTheEnd(view);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual([
        "Alpha.",
        "Beta.",
        "End.",
        "Beta.",
      ]);
      expect(idOf(view.state.doc, "Beta.", 0)).toBe(shared);
      expect(holdersOf(view.state.doc, shared)).toEqual(["Beta."]);
    });
  });

  test("a cut and an HTML paste of a whole plan task write its id and keep the ids of the task and its paragraph, and its comment", async () => {
    await withEditor(`${DOCUMENT}\n${TASK}`, ({ view }) => {
      const inner = idOfType(view.state.doc, "paragraph", "Build it.");
      const { pos } = blockOf(view.state.doc, "Build it.");
      const { id } = comment(view, "Build", BY, "", { from: pos + 2, to: pos + 7 });
      selectBlock(view, "Build it.");
      const cut = cutSelection(view);
      expect(cut.text).toContain("{#t1");
      caretAtTheEnd(view);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["plan_task", "Build it."]]);
      expect(idOf(view.state.doc, "Build it.")).toBe("t1");
      expect(idOfType(view.state.doc, "paragraph", "Build it.")).toBe(inner);
      expect(markedText(view.state.doc, id)).toBe("Build");
    });
  });

  test("a cut and an HTML paste of a whole ask write its id and keep the ids of the ask, its options and their blocks, and its comment", async () => {
    await withEditor(ASK, ({ view }) => {
      const inside = everyBlock(view.state.doc).filter((block) => block.text !== "Intro");
      const at = startOfWords(view.state.doc, "Which");
      const { id } = comment(view, "Which", BY, "", { from: at, to: at + 5 });
      selectBlock(view, "Which one?Option AAfter");
      const cut = cutSelection(view);
      expect(cut.text).toContain("{#a1");
      expect(blocks(view.state.doc)).toEqual([["paragraph", "Intro"]]);
      caretAtTheEnd(view);
      withHTMLElementGlobal(() => pasteEvent(view, cut));

      expect(everyBlock(view.state.doc).filter((block) => block.text !== "Intro")).toEqual(inside);
      expect(markedText(view.state.doc, id)).toBe("Which");
    });
  });

  test("a cut inside a callout the cut leaves writes no directive and leaves the callout its id", async () => {
    await withEditor(':::callout{#k kind="note" title="T"}\nMine.\n\nMore.\n:::\n', ({ view }) => {
      const { doc } = view.state;
      selectRange(view, startOfWords(doc, "ine."), startOfWords(doc, "More.") + 2);
      const cut = cutSelection(view);

      expect(cut.text).not.toContain(":::");
      expect(cut.text).toContain("ine.");
      expect(cut.text).toContain("Mo");
      expect(blocks(view.state.doc)).toEqual([["callout", "Mre."]]);
      expect(idOf(view.state.doc, "Mre.")).toBe("k");
    });
  });

  test("a cut a filter refuses moves nothing and leaves the cut before it open", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const delta = idOf(view.state.doc, "Delta.");
      selectBlock(view, "Delta.");
      const open = cutSelection(view);
      selectBlock(view, "Beta gamma.");
      const release = holdEditsToBlock(view, () => idOf(view.state.doc, "End."));
      const before = view.state.doc;
      expect(cutSelection(view).html).not.toBe("");
      expect(view.state.doc.eq(before)).toBe(true);
      release();
      caretAtTheEnd(view);
      pasteEvent(view, open);

      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Delta."]);
      expect(idOf(view.state.doc, "Delta.")).toBe(delta);
    });
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const release = holdEditsToBlock(view, () => idOf(view.state.doc, "End."));
      const refused = cutSelection(view);
      release();
      selectBlock(view, "Beta gamma.");
      view.dispatch(view.state.tr.deleteSelection());
      caretAtTheEnd(view);
      pasteEvent(view, refused);

      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
    });
  });

  test("a cut the ask guard refuses writes nothing and leaves the cut before it open", async () => {
    await withEditor(`${ASK}\n${CALLOUT}`, ({ view, ydoc }) => {
      peerUpdate(ydoc, (fragment) => {
        const ask = childElement(fragment, 1);
        ask.insert(ask.length, [childElement(ask, 1).clone()]);
      });
      selectBlock(view, "Mine.");
      const open = cutSelection(view);
      const question = endOfText(view.state.doc, "Which one?");
      const option = question + 4 + "Option A".length;
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, question - 3, option - 2))
      );
      const before = view.state.doc;
      expect(cutSelection(view).html).toBe("");
      expect(view.state.doc.eq(before)).toBe(true);
      caretAtTheEnd(view);
      pasteEvent(view, open);

      expect(idOf(view.state.doc, "Mine.")).toBe("k");
    });
  });

  test("a cut with nothing selected, then a copy of a whole callout a task later, writes the callout with its id and pastes it as a copy", async () => {
    await withEditor(`${DOCUMENT}\n${CALLOUT}`, async ({ view }) => {
      caretAtEndOf(view, "End.");
      const before = view.state.doc;
      expect(cutSelection(view).html).toBe("");
      await Promise.resolve();
      expect(view.state.doc.eq(before)).toBe(true);
      selectBlock(view, "Mine.");
      const copy = copySelection(view);
      expect(copy.text).toBe(CALLOUT);
      caretAtTheEnd(view);
      pasteEvent(view, copy);

      expect(blocks(view.state.doc).slice(-2)).toEqual([
        ["callout", "Mine."],
        ["callout", "Mine."],
      ]);
      expect(holdersOf(view.state.doc, "k")).toEqual(["Mine."]);
      expect(idOf(view.state.doc, "Mine.", 0)).toBe("k");
    });
  });

  for (const [named, between, pasted, moves] of [
    ["a cut of another block, then a paste of that cut, moves the later cut", "cut", "later", true],
    [
      "a cut of another block, then a paste of the first cut and of the later, gives both new ids",
      "cut",
      "both",
      false,
    ],
    ["a copy of another block, then a paste of the cut, moves the cut", "copy", "first", true],
    [
      "a copy of another block, then a paste of the copy and of the cut, gives both new ids",
      "copy",
      "both",
      false,
    ],
  ] as const) {
    test(`a cut, ${named}`, async () => {
      await withEditor(DOCUMENT, ({ view }) => {
        const beta = idOf(view.state.doc, "Beta gamma.");
        const delta = idOf(view.state.doc, "Delta.");
        selectBlock(view, "Beta gamma.");
        const first = cutSelection(view);
        selectBlock(view, "Delta.");
        const later = between === "cut" ? cutSelection(view) : copySelection(view);
        const paste = (clipboard: typeof first) => {
          caretAtTheEnd(view);
          pasteEvent(view, clipboard);
        };
        if (pasted === "later") {
          paste(later);
          expect(idOf(view.state.doc, "Delta.")).toBe(delta);
          return;
        }
        if (pasted === "both") paste(between === "cut" ? first : later);
        paste(pasted === "both" && between === "cut" ? later : first);

        if (moves) expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
        else expect(holdersOf(view.state.doc, beta)).toEqual([]);
        if (between === "cut") expect(holdersOf(view.state.doc, delta)).toEqual([]);
        else expect(holdersOf(view.state.doc, delta)).toEqual(["Delta."]);
      });
    });
  }

  test("a cut in one editor, pasted in a second editor of the same document, gives the paste a new id and no comment, and leaves the first editor's cut its move", async () => {
    await withTwoEditors(DOCUMENT, (first, second) => {
      const beta = idOf(first.state.doc, "Beta gamma.");
      const at = startOfWords(first.state.doc, "Beta");
      const { id } = comment(first, "Beta", BY, "", { from: at, to: at + 4 });
      selectBlock(first, "Beta gamma.");
      const cut = cutSelection(first);
      expect(holdersOf(second.state.doc, beta)).toEqual([]);
      caretAtEndOf(second, "End.");
      pasteEvent(second, cut);
      expect(blocks(second.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(holdersOf(second.state.doc, beta)).toEqual([]);
      expect(markedText(second.state.doc, id)).toBe("");

      caretAtTheEnd(first);
      pasteEvent(first, cut);
      expect(idOf(first.state.doc, "Beta gamma.", 1)).toBe(beta);
      expect(markedText(first.state.doc, id)).toBe("Beta");
    });
  });

  test("a cut, then a drag of another block by its handle that ends with no drop, leaves the cut its move", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      caretAtEndOf(view, "Delta.");
      view.focus();
      const handle = view.dom.ownerDocument.querySelector<HTMLButtonElement>(
        '.proof-outline-controls button[aria-label="Move block"]'
      );
      if (handle === null) throw new Error("the editor shows no handle that moves a block");
      const dataTransfer = new window.DataTransfer();
      dataTransfer.setDragImage = () => {};
      const start = new window.DragEvent("dragstart", { bubbles: true, cancelable: true });
      Object.defineProperty(start, "dataTransfer", { value: dataTransfer });
      withHTMLElementGlobal(() => {
        handle.dispatchEvent(start);
        handle.dispatchEvent(new window.DragEvent("dragend", { bubbles: true }));
      });
      caretAtTheEnd(view);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
    });
  });

  test("a cut, then a paste of a file, spends the cut", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      caretAtEndOf(view, "End.");
      const clipboardData = new window.DataTransfer();
      clipboardData.items.add(new window.File(["png"], "shot.png", { type: "image/png" }));
      view.dispatchEvent(
        new window.ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData })
      );
      caretAtTheEnd(view);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
    });
  });
});

describe("a cut while the build is held", () => {
  for (const [named, early] of [
    ["before the cut", true],
    ["after the cut", false],
  ] as const) {
    test(`a cut of a drawn block pasted while a block not drawn yet holds its id, given ${named}, gives the paste a new id`, async () => {
      let k = "";
      const stored = await whileTheBuildIsHeld(
        (fragment) => {
          k = ledgerId(fragment, 1);
          if (early) ledgerBlock(fragment, UNDRAWN).setAttribute("blockId", k);
        },
        (view, ydoc) => {
          selectBlock(view, ledgerLine(1));
          const cut = cutSelection(view);
          if (!early) {
            peerUpdate(ydoc, (fragment) =>
              ledgerBlock(fragment, UNDRAWN).setAttribute("blockId", k)
            );
          }
          caretAtEndOf(view, ledgerLine(0));
          pasteEvent(view, cut);
        }
      );

      expect(stored.map(([, text]) => text).slice(0, 3)).toEqual([
        ledgerLine(0),
        ledgerLine(1),
        ledgerLine(2),
      ]);
      expect(stored[1]?.[0]).not.toBe(k);
      expect(stored.filter(([id]) => id === k).map(([, text]) => text)).toEqual([
        ledgerLine(UNDRAWN),
      ]);
    });
  }

  test("a cut while the build is held, pasted once the build has drawn the whole document, keeps its id and its comment", async () => {
    let k = "";
    let mark = "";
    let cut = { html: "", text: "" };
    let pasted: unknown[] = [];
    await whileTheBuildIsHeld(
      (fragment) => {
        k = ledgerId(fragment, 1);
      },
      (view) => {
        const { pos } = blockOf(view.state.doc, ledgerLine(1));
        mark = comment(view, "Paragraph", BY, "", { from: pos + 1, to: pos + 10 }).id;
        selectBlock(view, ledgerLine(1));
        cut = cutSelection(view);
      },
      (view) => {
        caretAtTheEnd(view);
        pasteEvent(view, cut);
        pasted = [idOf(view.state.doc, ledgerLine(1)), markedText(view.state.doc, mark)];
      }
    );

    expect(pasted).toEqual([k, "Paragraph"]);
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

describe("a cut pasted after an undo restored its blocks", () => {
  test("a closed cut, undone, pasted into an empty paragraph gives the paste a new id", async () => {
    await withEditor(DOCUMENT, ({ view, press }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      press("Mod-z");
      const end = endOfText(view.state.doc, "End.");
      view.dispatch(view.state.tr.delete(end - 4, end));
      placeCaret(view, end - 4);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc).map(([, text]) => text)).toEqual([
        "Alpha.",
        "Beta gamma.",
        "Delta.",
        "Beta gamma.",
      ]);
      expect(idOf(view.state.doc, "Beta gamma.", 0)).toBe(beta);
      expect(holdersOf(view.state.doc, beta)).toEqual(["Beta gamma."]);
    });
  });

  for (const [named, place, texts, joined] of [
    ["at the start of", 0, ["Beta gamma.", "End."], "End."],
    ["inside", 2, ["EnBeta gamma.", "d."], "EnBeta gamma."],
    ["at the end of", 4, ["End.Beta gamma.", ""], "End.Beta gamma."],
  ] as const) {
    test(`an open cut, undone, pasted ${named} a paragraph's text gives the paste new ids and leaves the paragraph its id`, async () => {
      await withEditor(DOCUMENT, ({ view, press }) => {
        const ids = BLOCKS.map(([, text]) => idOf(view.state.doc, text));
        selectRange(
          view,
          startOfWords(view.state.doc, "Beta gamma."),
          startOfWords(view.state.doc, "Delta.")
        );
        const cut = cutSelection(view);
        press("Mod-z");
        placeCaret(view, startOfWords(view.state.doc, "End.") + place);
        pasteEvent(view, cut);

        expect(blocks(view.state.doc).map(([, text]) => text)).toEqual([
          "Alpha.",
          "Beta gamma.",
          "Delta.",
          ...texts,
        ]);
        expect(idOf(view.state.doc, joined)).toBe(ids[3]);
        expect(idOf(view.state.doc, "Beta gamma.", 0)).toBe(ids[1]);
        for (const { id, text } of everyBlock(view.state.doc).slice(3)) {
          if (text !== joined) expect(ids, text).not.toContain(id);
        }
        expectEachIdOnce(view.state.doc);
      });
    });
  }

  test("a closed cut, undone, pasted over part of its restored original gives the paste a new id and leaves the comment on the original alone", async () => {
    await withEditor(DOCUMENT, ({ view, press }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const at = startOfWords(view.state.doc, "Beta");
      const { id } = comment(view, "Beta", BY, "", { from: at, to: at + 4 });
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      press("Mod-z");
      selectWords(view, "gamma");
      pasteEvent(view, cut);

      expect(idOf(view.state.doc, "Beta ")).toBe(beta);
      expect(holdersOf(view.state.doc, beta)).toEqual(["Beta "]);
      expect(markHolders(view.state.doc, id)).toEqual([beta]);
      expect(markedText(view.state.doc, id)).toBe("Beta");
      expectEachIdOnce(view.state.doc);
    });
  });

  test("a closed cut, undone, pasted over the whole document gives the paste a new id and puts back the comment it covers", async () => {
    await withEditor(DOCUMENT, ({ view, press }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const at = startOfWords(view.state.doc, "Beta");
      const { id } = comment(view, "Beta", BY, "", { from: at, to: at + 4 });
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      press("Mod-z");
      view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual([["paragraph", "Beta gamma."]]);
      expect(idOf(view.state.doc, "Beta gamma.")).not.toBe(beta);
      expect(markedText(view.state.doc, id)).toBe("Beta");
    });
  });

  test("a closed cut, undone, pasted at the start of a list item's text leaves the item and its paragraph their ids", async () => {
    await withEditor("Alpha.\n\n- one\n- two\n\nEnd.\n", ({ view, press }) => {
      const alpha = idOf(view.state.doc, "Alpha.");
      const [item, inner] = ["list_item", "paragraph"].map((type) =>
        idOfType(view.state.doc, type, "two")
      );
      selectBlock(view, "Alpha.");
      const cut = cutSelection(view);
      press("Mod-z");
      placeCaret(view, endOfText(view.state.doc, "two") - "two".length);
      pasteEvent(view, cut);

      expect(holdersOf(view.state.doc, inner)).toEqual(["two"]);
      expect(holdersOf(view.state.doc, item)).toEqual(["Alpha.two"]);
      expect(holdersOf(view.state.doc, alpha)).toEqual(["Alpha."]);
      expectEachIdOnce(view.state.doc);
    });
  });

  for (const [type, markdown, words, wrapper] of [
    ["callout", CALLOUT, "Mine.", "k"],
    ["plan_task", TASK, "Build it.", "t1"],
  ] as const) {
    test(`a closed cut, undone, pasted at the end of a ${type}'s text leaves the ${type} and its paragraph their ids`, async () => {
      await withEditor(`${DOCUMENT}\n${markdown}`, ({ view, press }) => {
        const alpha = idOf(view.state.doc, "Alpha.");
        const inner = idOfType(view.state.doc, "paragraph", words);
        selectBlock(view, "Alpha.");
        const cut = cutSelection(view);
        press("Mod-z");
        caretAtEndOf(view, words);
        pasteEvent(view, cut);

        expect(view.state.doc.lastChild?.type.name).toBe(type);
        expect(view.state.doc.lastChild?.attrs.blockId).toBe(wrapper);
        expect(holdersOf(view.state.doc, inner)).toHaveLength(1);
        expect(holdersOf(view.state.doc, alpha)).toEqual(["Alpha."]);
        expectEachIdOnce(view.state.doc);
      });
    });
  }
});

describe("repeated pastes, marks and the parse of foreign clipboards", () => {
  test("a cut pasted as plain text keeps its written id, and its HTML pasted next gives a new id and no comment", async () => {
    await withEditor(`${DOCUMENT}\n${CALLOUT}`, ({ view }) => {
      const { pos } = blockOf(view.state.doc, "Mine.");
      const { id } = comment(view, "Mine", BY, "", { from: pos + 2, to: pos + 6 });
      selectBlock(view, "Mine.");
      const cut = cutSelection(view);
      caretAtTheEnd(view);
      pasteEvent(view, { text: cut.text });
      expect(idOf(view.state.doc, "Mine.")).toBe("k");
      caretAtTheEnd(view);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc).slice(-2)).toEqual([
        ["callout", "Mine."],
        ["callout", "Mine."],
      ]);
      expect(holdersOf(view.state.doc, "k")).toEqual(["Mine."]);
      expect(idOf(view.state.doc, "Mine.", 1)).not.toBe("k");
      expect(markedText(view.state.doc, id)).toBe("");
    });
  });

  test("a cut pasted twice puts the comment on the first paste alone", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const at = startOfWords(view.state.doc, "Beta");
      const { id } = comment(view, "Beta", BY, "", { from: at, to: at + 4 });
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      caretAtTheEnd(view);
      pasteEvent(view, cut);
      caretAtTheEnd(view);
      pasteEvent(view, cut);

      expect(markHolders(view.state.doc, id)).toEqual([beta]);
      expect(idOf(view.state.doc, "Beta gamma.", 0)).toBe(beta);
      expect(idOf(view.state.doc, "Beta gamma.", 1)).not.toBe(beta);
    });
  });

  test("a cut pasted, then pasted again over its first paste, gives the second a new id and puts back the comment it covers", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      const at = startOfWords(view.state.doc, "Beta");
      const { id } = comment(view, "Beta", BY, "", { from: at, to: at + 4 });
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      caretAtTheEnd(view);
      pasteEvent(view, cut);
      selectBlock(view, "Beta gamma.");
      pasteEvent(view, cut);

      expect(blocks(view.state.doc).at(-1)).toEqual(["paragraph", "Beta gamma."]);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
      expect(markedText(view.state.doc, id)).toBe("Beta");
    });
  });

  test("a cut of a whole table by its node, pasted after the next paragraph, keeps every id of the table", async () => {
    await withEditor("Alpha.\n\n| H1 | H2 |\n| --- | --- |\n| B1 | B2 |\n\nEnd.\n", ({ view }) => {
      const outside = ["Alpha.", "End."];
      const table = everyBlock(view.state.doc).filter((block) => !outside.includes(block.text));
      selectBlock(view, "H1H2B1B2");
      const cut = cutSelection(view);
      caretAtEndOf(view, "End.");
      withHTMLElementGlobal(() => pasteEvent(view, cut));

      expect(blocks(view.state.doc).map(([type]) => type)).toEqual([
        "paragraph",
        "paragraph",
        "table",
      ]);
      expect(everyBlock(view.state.doc).filter((block) => !outside.includes(block.text))).toEqual(
        table
      );
    });
  });

  for (const [named, html, text, words] of [
    [
      "a Google Docs copy",
      '<meta charset="utf-8"><b style="font-weight:normal;" id="docs-internal-guid-1"><p dir="ltr">Docs words.</p><p dir="ltr" data-block-id="foreign"><span>More words.</span></p></b>',
      "Docs words.\n\nMore words.",
      "More words.",
    ],
    [
      "a table with no header row",
      '<table><tbody><tr><td data-block-id="foreign"><p data-block-id="foreign-p">X1</p></td><td>X2</td></tr><tr><td>Y1</td><td>Y2</td></tr></tbody></table>',
      "X1\tX2\nY1\tY2",
      "Y2",
    ],
    [
      "rows with no table",
      '<tr data-block-id="foreign"><td data-block-id="foreign-p">X1</td><td>X2</td></tr>',
      "X1\tX2",
      "X2",
    ],
  ] as const) {
    test(`a paste of ${named} gives its blocks new ids`, async () => {
      await withEditor(DOCUMENT, ({ view }) => {
        const ids = BLOCKS.slice(0, 3).map(([, line]) => idOf(view.state.doc, line));
        caretAtEndOf(view, "End.");
        withHTMLElementGlobal(() => pasteEvent(view, { html, text }));

        expect(view.state.doc.textContent).toContain(words);
        expect(holdersOf(view.state.doc, "foreign")).toEqual([]);
        expect(holdersOf(view.state.doc, "foreign-p")).toEqual([]);
        expect(BLOCKS.slice(0, 3).map(([, line]) => idOf(view.state.doc, line))).toEqual(ids);
        expectEachIdOnce(view.state.doc);
      });
    });
  }

  test("a paste of VS Code source gives the code block it makes a new id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      caretAtEndOf(view, "End.");
      const clipboardData = new window.DataTransfer();
      clipboardData.setData("text/plain", "const x = 1;");
      clipboardData.setData("text/html", '<div data-block-id="foreign">const x = 1;</div>');
      clipboardData.setData("vscode-editor-data", JSON.stringify({ mode: "typescript" }));
      withHTMLElementGlobal(() =>
        view.dispatchEvent(
          new window.ClipboardEvent("paste", { bubbles: true, cancelable: true, clipboardData })
        )
      );

      expect(blocks(view.state.doc).map(([type]) => type)).toContain("code_block");
      expect(holdersOf(view.state.doc, "foreign")).toEqual([]);
      expectEachIdOnce(view.state.doc);
    });
  });

  test("a paste of both formats into a code block pastes its text and leaves the code block its id", async () => {
    await withEditor("```\ncode\n```\n\nEnd.\n", ({ view }) => {
      const code = idOf(view.state.doc, "code");
      caretAtEndOf(view, "code");
      pasteEvent(view, { html: '<p data-block-id="foreign">X</p>', text: "X" });

      expect(blocks(view.state.doc)).toEqual([
        ["code_block", "codeX"],
        ["paragraph", "End."],
      ]);
      expect(idOf(view.state.doc, "codeX")).toBe(code);
      expect(holdersOf(view.state.doc, "foreign")).toEqual([]);
    });
  });

  test("a Shift paste of HTML alone reads the HTML and gives its block a new id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      caretAtEndOf(view, "End.");
      inputOf(view).shiftKey = true;
      inputOf(view).lastKeyCode = 86;
      pastePreferringText(view, {
        html: '<p>Shifted.</p><p data-block-id="foreign">More.</p>',
      });

      expect(blocks(view.state.doc).slice(-2)).toEqual([
        ["paragraph", "End.Shifted."],
        ["paragraph", "More."],
      ]);
      expect(holdersOf(view.state.doc, "foreign")).toEqual([]);
      expectEachIdOnce(view.state.doc);
    });
  });
});
