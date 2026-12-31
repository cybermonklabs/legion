import { describe, expect, test } from "bun:test";
import { AllSelection, EditorState, NodeSelection, TextSelection } from "@milkdown/kit/prose/state";
import { EditorView } from "@milkdown/kit/prose/view";
import { comment } from "proof-sdk-upstream/src/editor/plugins/marks";
import { createBlockIdsPlugin } from "../src/editor/schema/block-ids-plugin";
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
  drawnHolders,
  everyBlock,
  expectEachIdOnce,
  holdersOf,
  idOf,
  inlineHtml,
  paragraph,
  peerUpdate,
  selectBlock,
  selectRange,
  startOfWords,
  withEditor,
} from "./block-id-paste-fixture";
import { blocks } from "./block-schema-fixture";
import { markedText } from "./mark-text";
import { typeText } from "./marks-editor";
import {
  cutSelection,
  drag,
  endOfText,
  inputOf,
  pasteClipboard,
  pasteEvent,
  pasteHtml,
  pastePreferringText,
  placeCaret,
  pointerBelow,
  serializedSelection,
  withHTMLElementGlobal,
} from "./paste";

describe("a paste of HTML", () => {
  test("a paste of two paragraphs copied from another document gives each a new id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const copy = closedSlice(view, [
        paragraph(view, "First other.", "other-1"),
        paragraph(view, "Second other.", "other-2"),
      ]);
      caretAtEndOf(view, "End.");
      pasteHtml(view, copy.html, copy.text);

      expect(blocks(view.state.doc)).toEqual([
        ...BLOCKS,
        ["paragraph", "First other."],
        ["paragraph", "Second other."],
      ]);
      const ids = [idOf(view.state.doc, "First other."), idOf(view.state.doc, "Second other.")];
      for (const id of ids) {
        expect(id).not.toBe("");
        expect(["other-1", "other-2"]).not.toContain(id);
      }
      expect(new Set(ids).size).toBe(2);
    });
  });

  test("a paste of a callout copied from another document gives it a new id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const { schema } = view.state;
      const copy = closedSlice(view, [
        schema.nodes.callout.create({ blockId: "other-k", kind: "note", title: "T" }, [
          paragraph(view, "Theirs."),
        ]),
      ]);
      caretAtEndOf(view, "End.");
      pasteHtml(view, copy.html, copy.text);

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["callout", "Theirs."]]);
      const id = idOf(view.state.doc, "Theirs.");
      expect(id).not.toBe("other-k");
      expect(holdersOf(view.state.doc, "other-k")).toEqual([]);
    });
  });

  test("a paste of HTML that names its block id in upper case gives the block a new id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      caretAtEndOf(view, "End.");
      pasteEvent(view, {
        html: '<p DATA-PM-SLICE="0 0 []" DATA-BLOCK-ID="foreign">Copy</p>',
        text: "Copy",
      });

      expect(blocks(view.state.doc)).toEqual([...BLOCKS, ["paragraph", "Copy"]]);
      expect(idOf(view.state.doc, "Copy")).not.toBe("foreign");
      expect(holdersOf(view.state.doc, "foreign")).toEqual([]);
    });
  });

  for (const [named, html, type] of [
    [
      "a quote with an id around the paragraph",
      `<p data-pm-slice='0 0 ["paragraph",{},"blockquote",{"blockId":"foreign"}]'>X</p>`,
      "blockquote",
    ],
    [
      "a paragraph around the paragraph, which names an id",
      `<p data-pm-slice='0 0 ["paragraph",{}]' data-block-id="foreign">X</p>`,
      "paragraph",
    ],
  ] as const) {
    test(`a paste over the whole document of a paragraph whose data-pm-slice names ${named} gives the block it inserts a new id`, async () => {
      await withEditor(DOCUMENT, ({ view }) => {
        view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
        withHTMLElementGlobal(() => pasteEvent(view, { html, text: "X" }));

        expect(blocks(view.state.doc)).toEqual([[type, "X"]]);
        expect(idOf(view.state.doc, "X")).not.toBe("foreign");
        expect(holdersOf(view.state.doc, "foreign")).toEqual([]);
      });
    });
  }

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

  test("a paste of an inline HTML node that names a block's id leaves that id on the block alone", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const end = idOf(view.state.doc, "End.");
      caretAtEndOf(view, "Alpha.");
      withHTMLElementGlobal(() =>
        pasteEvent(view, {
          html: `<p><span data-type="html" data-value="X" data-block-id="${end}">X</span></p>`,
          text: "X",
        })
      );

      expect(drawnHolders(view, end)).toEqual(["p"]);
      expect(inlineHtml(view.state.doc)).toEqual([["X", null]]);
      expect(holdersOf(view.state.doc, end)).toEqual(["End."]);
    });
  });

  test("a cut and a paste of a block in one editor keep its id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      caretAtEndOf(view, "End.");
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);
    });
  });

  test("a second paste of the same cut beside the first gives a new id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      caretAtEndOf(view, "End.");
      pasteEvent(view, cut);
      caretAtTheEnd(view);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(idOf(view.state.doc, "Beta gamma.", 0)).toBe(beta);
      expect(idOf(view.state.doc, "Beta gamma.", 1)).not.toBe(beta);
    });
  });

  test("a second paste of the same cut over the first gives a new id", async () => {
    await withEditor(DOCUMENT, ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      caretAtEndOf(view, "End.");
      pasteEvent(view, cut);
      caretAtEndOf(view, "Beta gamma.");
      typeText(view, "x");
      selectBlock(view, "Beta gamma.x");
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(idOf(view.state.doc, "Beta gamma.")).not.toBe(beta);
      expect(holdersOf(view.state.doc, beta)).toEqual([]);
    });
  });

  test("a block of another editor under a cut block's id gives it a new id", async () => {
    await withEditor(`${DOCUMENT}\n${CALLOUT}`, ({ view }) => {
      selectBlock(view, "Mine.");
      const cut = cutSelection(view);
      expect(holdersOf(view.state.doc, "k")).toEqual([]);

      const { schema } = view.state;
      const host = view.dom.ownerDocument.body.appendChild(
        view.dom.ownerDocument.createElement("div")
      );
      const other = new EditorView(host, {
        state: EditorState.create({
          schema,
          doc: schema.nodes.doc.create(null, [
            schema.nodes.callout.create({ blockId: "k", kind: "note", title: "T" }, [
              paragraph(view, "Mine.", "theirs-p"),
            ]),
          ]),
          plugins: [createBlockIdsPlugin()],
        }),
      });
      other.dispatch(other.state.tr.setSelection(NodeSelection.create(other.state.doc, 0)));
      const theirs = serializedSelection(other);
      other.destroy();

      caretAtEndOf(view, "End.");
      pasteEvent(view, theirs);
      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "Beta gamma."],
        ["paragraph", "Delta."],
        ["paragraph", "End."],
        ["callout", "Mine."],
      ]);
      expect(idOf(view.state.doc, "Mine.")).not.toBe("k");
      expect(holdersOf(view.state.doc, "k")).toEqual([]);

      caretAtTheEnd(view);
      pasteEvent(view, cut);
      expect(blocks(view.state.doc).slice(4)).toEqual([
        ["callout", "Mine."],
        ["callout", "Mine."],
      ]);
      expect(holdersOf(view.state.doc, "k")).toEqual([]);
    });
  });

  test("a cut, a paste of something else, then the cut gives a new id", async () => {
    await withEditor(`${DOCUMENT}\n${CALLOUT}`, ({ view }) => {
      const { pos } = blockOf(view.state.doc, "Mine.");
      const { id } = comment(view, "Mine", BY, "", { from: pos + 2, to: pos + 6 });
      selectBlock(view, "Mine.");
      const cut = cutSelection(view);
      caretAtEndOf(view, "End.");
      pasteClipboard(view, closedSlice(view, [paragraph(view, "Other.", "o")]));
      caretAtTheEnd(view);
      pasteEvent(view, cut);

      expect(blocks(view.state.doc).slice(3)).toEqual([
        ["paragraph", "End."],
        ["paragraph", "Other."],
        ["callout", "Mine."],
      ]);
      expect(idOf(view.state.doc, "Mine.")).not.toBe("k");
      expect(markedText(view.state.doc, id)).toBe("Mine");
    });
  });

  test("a cut of the first of two holders of an id, pasted once the other is gone, gives the pasted block a new id, since the other still held the id after the cut", async () => {
    await withEditor(
      "Alpha.\n\nBeta *gamma*.\n\nBeta *gamma*.\n\nEnd.\n",
      ({ view, ydoc, press }) => {
        const shared = idOf(view.state.doc, "Beta gamma.", 0);
        peerUpdate(ydoc, (fragment) => childElement(fragment, 2).setAttribute("blockId", shared));
        expect(holdersOf(view.state.doc, shared)).toEqual(["Beta gamma.", "Beta gamma."]);
        selectBlock(view, "Beta gamma.", 0);
        const cut = cutSelection(view);
        expect(holdersOf(view.state.doc, shared)).toEqual(["Beta gamma."]);
        selectBlock(view, "Beta gamma.", 0);
        press("Backspace");
        expect(holdersOf(view.state.doc, shared)).toEqual([]);
        caretAtEndOf(view, "End.");
        pasteEvent(view, cut);

        expect(blocks(view.state.doc)).toEqual([
          ["paragraph", "Alpha."],
          ["paragraph", "End."],
          ["paragraph", "Beta gamma."],
        ]);
        const pasted = blockOf(view.state.doc, "Beta gamma.").node;
        expect(pasted.lastChild?.marks.map((mark) => mark.type.name) ?? []).toEqual([]);
        expect(pasted.child(1).marks.map((mark) => mark.type.name)).toEqual(["emphasis"]);
        expect(holdersOf(view.state.doc, shared)).toEqual([]);
      }
    );
  });

  test("a cut of the later half of a split whose halves share one attrs object gives the pasted half a new id once the other half is gone", async () => {
    await withEditor("AB\n\nEnd.\n", ({ view }) => {
      const k = idOf(view.state.doc, "AB");
      view.dispatch(view.state.tr.split(2).setMeta("document-load", true));
      expect(blockOf(view.state.doc, "B").node.attrs).toBe(blockOf(view.state.doc, "A").node.attrs);
      selectBlock(view, "B");
      const cut = cutSelection(view);
      view.dispatch(view.state.tr.delete(0, blockOf(view.state.doc, "A").node.nodeSize));
      expect(holdersOf(view.state.doc, k)).toEqual([]);
      caretAtEndOf(view, "End.");
      pasteEvent(view, cut);

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "End."],
        ["paragraph", "B"],
      ]);
      expect(holdersOf(view.state.doc, k)).toEqual([]);
    });
  });

  test("a cut of one of two callouts that share one attrs object writes the callout with no id to the clipboard's text and HTML", async () => {
    await withEditor(
      ':::callout{#k kind="note" title="T"}\nMine.\n\nTheirs.\n:::\n',
      ({ view }) => {
        const between = startOfWords(view.state.doc, "Theirs.") - 1;
        view.dispatch(view.state.tr.split(between, 1).setMeta("document-load", true));
        const { doc } = view.state;
        expect(blockOf(doc, "Theirs.").node.attrs).toBe(blockOf(doc, "Mine.").node.attrs);
        selectBlock(view, "Theirs.");
        const cut = cutSelection(view);

        expect(cut.text).toBe(':::callout{kind="note" title="T"}\nTheirs.\n:::\n');
        const copied = view.dom.ownerDocument.createElement("div");
        copied.innerHTML = cut.html;
        const section = copied.querySelector('section[data-proof-block-type="callout"]');
        expect(section?.textContent).toBe("Theirs.");
        expect(section?.hasAttribute("data-block-id")).toBe(false);
      }
    );
  });

  for (const [named, cut] of [
    ["with a cut event", cutSelection],
    [
      "with no cut event",
      (view: EditorView) => {
        const clipboard = serializedSelection(view);
        view.dispatch(view.state.tr.deleteSelection().setMeta("uiEvent", "cut"));
        return clipboard;
      },
    ],
  ] as const) {
    test(`a cut ${named} inside a quote whose id a block of the cut also holds, pasted once the quote is gone, gives that id to no block, since the quote kept it through the cut`, async () => {
      await withEditor("> > Alpha\n> >\n> > Beta\n> >\n> > Gamma\n\nEnd.\n", ({ view, ydoc }) => {
        const quote = idOf(view.state.doc, "AlphaBetaGamma");
        peerUpdate(ydoc, (fragment) =>
          childElement(childElement(childElement(fragment, 0), 0), 1).setAttribute("blockId", quote)
        );
        expect(holdersOf(view.state.doc, quote)).toEqual(["AlphaBetaGamma", "Beta"]);
        const end = endOfText(view.state.doc, "End.");
        view.dispatch(view.state.tr.delete(end - "End.".length, end));
        const { doc } = view.state;
        selectRange(view, startOfWords(doc, "Alpha") + 2, startOfWords(doc, "Gamma") + 2);
        const clipboard = cut(view);
        expect(holdersOf(view.state.doc, quote)).toEqual(["Almma"]);
        view.dispatch(view.state.tr.delete(0, view.state.doc.child(0).nodeSize));
        expect(blocks(view.state.doc)).toEqual([["paragraph", ""]]);
        placeCaret(view, 1);
        withHTMLElementGlobal(() => pasteEvent(view, clipboard));

        expect(holdersOf(view.state.doc, quote)).toEqual([]);
        for (const { id } of everyBlock(view.state.doc)) {
          expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
        }
      });
    });
  }

  test("a cut of a quote inside a quote whose id two of its paragraphs hold, pasted once the outer quote is gone, gives that id to no block, since the outer quote, first in document order, kept it through the cut", async () => {
    await withEditor("> Lead\n>\n> > One\n> >\n> > Two\n\nEnd.\n", ({ view, ydoc }) => {
      const quote = idOf(view.state.doc, "LeadOneTwo");
      peerUpdate(ydoc, (fragment) => {
        const inner = childElement(childElement(fragment, 0), 1);
        for (const index of [0, 1]) childElement(inner, index).setAttribute("blockId", quote);
      });
      expect(holdersOf(view.state.doc, quote)).toEqual(["LeadOneTwo", "One", "Two"]);
      let inner = -1;
      view.state.doc.descendants((node, pos) => {
        if (node.type.name === "blockquote" && node.textContent === "OneTwo") inner = pos;
      });
      view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, inner)));
      const cut = cutSelection(view);
      expect(holdersOf(view.state.doc, quote)).toEqual(["Lead"]);
      view.dispatch(view.state.tr.delete(0, view.state.doc.child(0).nodeSize));
      expect(holdersOf(view.state.doc, quote)).toEqual([]);
      caretAtEndOf(view, "End.");
      withHTMLElementGlobal(() => pasteEvent(view, cut));

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "End."],
        ["blockquote", "OneTwo"],
      ]);
      expect(holdersOf(view.state.doc, quote)).toEqual([]);
      for (const { id } of everyBlock(view.state.doc)) {
        expect(holdersOf(view.state.doc, id), id).toHaveLength(1);
      }
    });
  });

  test("a drop of the cut's HTML is the cut's move", async () => {
    await withEditor("Alpha.\n\nBeta *gamma*.\n\nEnd.\n", ({ view }) => {
      const beta = idOf(view.state.doc, "Beta gamma.");
      selectBlock(view, "Beta gamma.");
      const cut = cutSelection(view);
      const dataTransfer = new window.DataTransfer();
      dataTransfer.setData("text/html", cut.html);
      dataTransfer.setData("text/plain", cut.text);
      expect(view.dragging).toBeNull();
      const { clientY } = pointerBelow(view, blockOf(view.state.doc, "End.").pos);
      drag(
        view,
        "drop",
        dataTransfer,
        { inside: -1, pos: endOfText(view.state.doc, "End.") },
        clientY
      );

      expect(blocks(view.state.doc)).toEqual([
        ["paragraph", "Alpha."],
        ["paragraph", "End."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(idOf(view.state.doc, "Beta gamma.")).toBe(beta);

      caretAtTheEnd(view);
      pasteEvent(view, cut);
      expect(blocks(view.state.doc).slice(2)).toEqual([
        ["paragraph", "Beta gamma."],
        ["paragraph", "Beta gamma."],
      ]);
      expect(idOf(view.state.doc, "Beta gamma.", 1)).not.toBe(beta);
    });
  });

  test("a drop the ask guard declines spends the cut", async () => {
    await withEditor(`${ASK}\n${CALLOUT}`, ({ view, ydoc }) => {
      peerUpdate(ydoc, (fragment) => {
        const ask = childElement(fragment, 1);
        ask.insert(ask.length, [childElement(ask, 1).clone()]);
      });
      expect(blocks(view.state.doc).map(([type]) => type)).toEqual(["paragraph", "ask", "callout"]);
      selectBlock(view, "Mine.");
      const cut = cutSelection(view);

      const question = endOfText(view.state.doc, "Which one?");
      const option = question + 4 + "Option A".length;
      view.dispatch(
        view.state.tr.setSelection(TextSelection.create(view.state.doc, question - 3, option - 2))
      );
      const slice = view.state.selection.content();
      view.dragging = { slice, move: true };
      const intro = endOfText(view.state.doc, "Intro");
      view.posAtCoords = () => ({ inside: -1, pos: intro });
      const event = new window.DragEvent("drop", { cancelable: true });
      Object.defineProperty(event, "dataTransfer", { value: new window.DataTransfer() });
      const before = view.state.doc;
      try {
        const taken = view.someProp("handleDOMEvents", (handlers) => {
          const drop = handlers.drop;
          return drop ? drop(view, event) || event.defaultPrevented : false;
        });
        if (!taken) {
          expect(
            view.someProp("handleDrop", (handleDrop) => handleDrop(view, event, slice, true))
          ).toBe(true);
        }
      } finally {
        view.dragging = null;
      }
      expect(view.state.doc.eq(before)).toBe(true);

      caretAtTheEnd(view);
      pasteEvent(view, cut);
      expect(blocks(view.state.doc).map(([type]) => type)).toEqual(["paragraph", "ask", "callout"]);
      expect(idOf(view.state.doc, "Mine.")).not.toBe("k");
    });
  });
});
