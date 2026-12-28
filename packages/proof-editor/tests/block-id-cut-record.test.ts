import { describe, expect, test } from "bun:test";
import { Fragment, Slice } from "@milkdown/kit/prose/model";
import { AllSelection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import { holdEditsToBlock } from "../src/block-edit-hold";
import { createProofEditor } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import {
  ASK,
  BLOCKS,
  BY,
  blockOf,
  CALLOUT,
  caretAtEndOf,
  caretAtTheEnd,
  childElement,
  DOCUMENT,
  everyBlock,
  expectEachIdOnce,
  holdersOf,
  idOf,
  idOfType,
  inputOf,
  markHolders,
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
  copySelection,
  cutSelection,
  endOfText,
  pasteEvent,
  pastePreferringText,
  placeCaret,
  serializedSelection,
  withHTMLElementGlobal,
} from "./paste";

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

  test("a cut with nothing selected, then a copy of a whole callout a microtask later, writes the callout with its id and pastes it as a copy", async () => {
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
