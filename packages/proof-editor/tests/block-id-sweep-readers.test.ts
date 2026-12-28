import { describe, expect, spyOn, test } from "bun:test";
import { DOMParser, DOMSerializer, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { NodeSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { prosemirrorToYXmlFragment } from "y-prosemirror";
import * as Y from "yjs";
import {
  createDisplaySchema,
  type DocumentJSON,
  drawDisplayTree,
  findBlockHost,
} from "../src/display";
import { ACTIVE_BLOCK_CLASS } from "../src/display-decorations";
import { createProofEditor, type ProofEditorHandle } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { outlineFoldsKey, toggleFold } from "../src/outliner-folds";
import { endOfTask } from "../src/progressive-build";
import { createTypedBlockCommands } from "../src/typed-block-commands";
import {
  blockOf,
  CALLOUT,
  caretAtEndOf,
  childElement,
  dragByHandle,
  holdersOf,
  idOf,
  inlineHtml,
  peerUpdate,
  withEditor,
} from "./block-id-paste-fixture";
import { serverBlockSchema } from "./block-schema-fixture";
import { withDomWindow } from "./dom-window";
import { pressKey, withMarksEditor } from "./marks-editor";
import { endOfText, placeCaret, pointerBelow, replayDrag, withHTMLElementGlobal } from "./paste";
import { paragraph, paragraphs } from "./progressive-build-fixture";

const Q = "Q words.";
const P = "P words.";
const B = "B words.";

function giveInlineId(ydoc: Y.Doc, index: number, id: string): void {
  peerUpdate(ydoc, (fragment) => {
    const html = new Y.XmlElement("html");
    html.setAttribute("value", "X");
    html.setAttribute("blockId", id);
    childElement(fragment, index).insert(0, [html]);
  });
}

function texts(doc: ProseMirrorNode): string[] {
  const found: string[] = [];
  doc.forEach((block) => {
    found.push(block.textBetween(0, block.content.size, "", () => ""));
  });
  return found;
}

function selectTopLevel(view: EditorView, index: number): void {
  const { doc } = view.state;
  view.dispatch(
    view.state.tr.setSelection(NodeSelection.create(doc, doc.resolve(0).posAtIndex(index)))
  );
}

function focusedOn(view: EditorView, handle: ProofEditorHandle, id: string): string[] {
  const drawn = Array.from(view.dom.querySelectorAll<HTMLElement>('p, span[data-type="html"]'));
  const spies = drawn.map((element) =>
    spyOn(element, "scrollIntoView").mockImplementation(() => {})
  );
  try {
    expect(handle.focusBlock(id)).toBe(true);
    return drawn
      .filter((_, index) => spies[index].mock.calls.length > 0)
      .map((element) => `${element.localName} ${element.textContent}`);
  } finally {
    for (const spy of spies) spy.mockRestore();
  }
}

function dragByHandleAbove(view: EditorView, text: string, above: number): void {
  caretAtEndOf(view, text);
  view.focus();
  const handle = view.dom.ownerDocument.querySelector<HTMLButtonElement>(
    '.proof-outline-controls button[aria-label="Move block"]'
  );
  if (handle === null) throw new Error("the editor shows no handle that moves a block");
  const dataTransfer = new window.DataTransfer();
  dataTransfer.setDragImage = () => {};
  const start = new window.DragEvent("dragstart", { bubbles: true, cancelable: true });
  Object.defineProperty(start, "dataTransfer", { value: dataTransfer });
  const { clientX } = pointerBelow(view, above);
  const target = view.nodeDOM(above);
  if (!(target instanceof window.HTMLElement)) throw new Error(`no element draws ${above}`);
  view.root.elementFromPoint = () => target;
  const drop = new window.DragEvent("drop", { bubbles: true, cancelable: true });
  Object.defineProperties(drop, {
    clientX: { value: clientX },
    clientY: { value: target.getBoundingClientRect().top },
    dataTransfer: { value: dataTransfer },
  });
  withHTMLElementGlobal(() => {
    handle.dispatchEvent(start);
    target.dispatchEvent(drop);
    handle.dispatchEvent(new window.DragEvent("dragend", { bubbles: true }));
  });
}

describe("a block id an inline node holds", () => {
  test("the schema draws no block id on an inline node and reads none off its element", async () => {
    const { schema } = await createHeadlessProof({});
    await withDomWindow((window) => {
      const document = window.document as unknown as Document;
      const inline = schema.nodes.html.create({ value: "X", blockId: "k" });
      const drawn = DOMSerializer.fromSchema(schema).serializeNode(inline, { document });
      expect((drawn as Element).getAttribute("data-block-id")).toBeNull();

      const dom = document.createElement("div");
      dom.innerHTML =
        '<p data-block-id="p"><span data-type="html" data-value="X" data-block-id="k">X</span></p>';
      const parsed = DOMParser.fromSchema(schema).parse(dom);
      const read: unknown[][] = [];
      parsed.descendants((node) => {
        if (!node.isText) read.push([node.type.name, node.attrs.blockId]);
      });
      expect(read).toEqual([
        ["paragraph", "p"],
        ["html", null],
      ]);
    });
  });

  test("a native copy drop of the paragraph above the block whose id its inline node holds leaves focus by that id on the block", async () => {
    await withEditor(`${Q}\n\n${P}\n\n${B}\n`, ({ handle, view, ydoc }) => {
      const k = idOf(view.state.doc, P);
      giveInlineId(ydoc, 0, k);
      expect(inlineHtml(view.state.doc)).toEqual([["X", k]]);
      selectTopLevel(view, 0);
      replayDrag(view, false, () => ({ after: 0 }));

      expect(texts(view.state.doc)).toEqual([Q, Q, P, B]);
      expect(holdersOf(view.state.doc, k)).toEqual([P]);
      expect(focusedOn(view, handle, k)).toEqual([`p ${P}`]);
    });
  });

  test("a native move drop of the paragraph above the block whose id its inline node holds leaves focus by that id on the block", async () => {
    await withEditor(`${P}\n\n${Q}\n\n${B}\n`, ({ handle, view, ydoc }) => {
      const k = idOf(view.state.doc, P);
      giveInlineId(ydoc, 1, k);
      expect(inlineHtml(view.state.doc)).toEqual([["X", k]]);
      selectTopLevel(view, 1);
      replayDrag(view, true, () => ({ after: 0, pointer: 0 }));

      expect(texts(view.state.doc)).toEqual([Q, P, B]);
      expect(holdersOf(view.state.doc, k)).toEqual([P]);
      expect(focusedOn(view, handle, k)).toEqual([`p ${P}`]);
    });
  });

  test("a handle drop of the paragraph above the block whose id its inline node holds leaves focus by that id on the block", async () => {
    await withEditor(`${P}\n\n${Q}\n\n${B}\n`, ({ handle, view, ydoc }) => {
      const k = idOf(view.state.doc, P);
      giveInlineId(ydoc, 1, k);
      dragByHandleAbove(view, Q, 0);

      expect(texts(view.state.doc)).toEqual([Q, P, B]);
      expect(inlineHtml(view.state.doc)).toEqual([["X", k]]);
      expect(holdersOf(view.state.doc, k)).toEqual([P]);
      expect(focusedOn(view, handle, k)).toEqual([`p ${P}`]);
    });
  });

  test("a shared undo of a handle drag of a block above a paragraph whose inline node holds its id moves the block back, and a redo moves it again", async () => {
    await withMarksEditor(
      `${Q}\n\n${P}\n\n${B}\n`,
      ({ press, view, ydoc }) => {
        const k = idOf(view.state.doc, P);
        giveInlineId(ydoc, 0, k);
        dragByHandleAbove(view, P, 0);
        expect(texts(view.state.doc)).toEqual([P, Q, B]);

        press("Mod-z");
        expect(texts(view.state.doc)).toEqual([Q, P, B]);
        expect(holdersOf(view.state.doc, k)).toEqual([P]);

        press("Mod-Shift-z");
        expect(texts(view.state.doc)).toEqual([P, Q, B]);
        expect(holdersOf(view.state.doc, k)).toEqual([P]);
      },
      { blockSchema: serverBlockSchema, undo: "shared" }
    );
  });

  test("an active block and a block mark are drawn on the block, not on an inline node that holds its id", async () => {
    await withEditor(`${Q}\n\n${P}\n`, ({ handle, view, ydoc }) => {
      const k = idOf(view.state.doc, P);
      giveInlineId(ydoc, 0, k);
      handle.setActiveBlocks([k]);
      handle.setBlockMarks([{ blockId: k, className: "flagged-block" }]);

      const drawnWith = (className: string) =>
        Array.from(view.dom.getElementsByClassName(className), (element) => element.localName);
      expect(drawnWith(ACTIVE_BLOCK_CLASS)).toEqual(["p"]);
      expect(drawnWith("flagged-block")).toEqual(["p"]);
    });
  });

  test("a folded heading stays folded through a peer's edit into its section, with an inline node above it holding its id", async () => {
    await withMarksEditor(
      `${Q}\n\n## Head\n\nUnder words.\n\n## Next\n\nTail words.\n`,
      ({ view, ydoc }) => {
        giveInlineId(ydoc, 0, idOf(view.state.doc, "Head"));
        placeCaret(view, endOfText(view.state.doc, Q));
        expect(toggleFold(view, blockOf(view.state.doc, "Head").pos)).toBe(true);
        const folded = () => [...(outlineFoldsKey.getState(view.state)?.folds.keys() ?? [])];
        expect(folded()).toEqual([blockOf(view.state.doc, "Head").pos]);

        peerUpdate(ydoc, (fragment) => {
          (childElement(fragment, 0).get(1) as Y.XmlText).insert(0, "Now ");
          (childElement(fragment, 2).get(0) as Y.XmlText).insert(0, "New ");
        });

        expect(texts(view.state.doc)).toEqual([
          `Now ${Q}`,
          "Head",
          "New Under words.",
          "Next",
          "Tail words.",
        ]);
        expect(folded()).toEqual([blockOf(view.state.doc, "Head").pos]);
      }
    );
  });

  test("a typed block command finds the block an id names, not an inline node before it that holds the id", async () => {
    await withEditor(`${Q}\n\n${CALLOUT}`, ({ view, ydoc }) => {
      giveInlineId(ydoc, 0, "k");
      expect(inlineHtml(view.state.doc)).toEqual([["X", "k"]]);
      const commands = createTypedBlockCommands({
        blockSchema: serverBlockSchema,
        dispatch: (transaction) => view.dispatch(transaction),
        getState: () => view.state,
      });

      expect(commands.setBlockAttributes("k", { kind: "warning" })).toBe(true);
      const callout = view.state.doc.child(1);
      expect([callout.type.name, callout.attrs.blockId, callout.attrs.kind]).toEqual([
        "callout",
        "k",
        "warning",
      ]);
    });
  });
});

describe("a display drawn with a block whose id an inline node also holds", () => {
  const tree: DocumentJSON = {
    type: "doc",
    content: [
      {
        type: "paragraph",
        attrs: { blockId: "q" },
        content: [
          { type: "html", attrs: { value: "X", blockId: "k" } },
          { type: "text", text: Q },
        ],
      },
      { type: "paragraph", attrs: { blockId: "k" }, content: [{ type: "text", text: P }] },
    ],
  };

  async function drawnWith(
    serializerOf: (base: DOMSerializer) => DOMSerializer
  ): Promise<{ active: string[]; flagged: string[]; host: string | undefined; inline: unknown }> {
    const schema = await createDisplaySchema();
    return withDomWindow((window) => {
      const document = window.document as unknown as Document;
      const root = document.createElement("div");
      root.appendChild(
        drawDisplayTree(tree, {
          activeBlocks: new Set(["k"]),
          blockMarks: [{ blockId: "k", className: "flagged-block" }],
          document,
          schema,
          serializer: serializerOf(DOMSerializer.fromSchema(schema)),
        })
      );
      const named = (className: string) =>
        Array.from(root.getElementsByClassName(className), (element) => element.localName);
      return {
        active: named(ACTIVE_BLOCK_CLASS),
        flagged: named("flagged-block"),
        host: findBlockHost(root, "k", schema)?.textContent ?? undefined,
        inline: root.querySelector('span[data-type="html"]')?.getAttribute("data-block-id"),
      };
    });
  }

  test("the schema's drawing marks and finds the block alone", async () => {
    expect(await drawnWith((base) => base)).toEqual({
      active: ["p"],
      flagged: ["p"],
      host: P,
      inline: null,
    });
  });

  test("a drawing that puts the id on the inline node's element still marks and finds the block alone", async () => {
    const withInlineIds = (base: DOMSerializer) =>
      new DOMSerializer(
        {
          ...base.nodes,
          html: (node) => [
            "span",
            { "data-type": "html", "data-block-id": String(node.attrs.blockId) },
            String(node.attrs.value),
          ],
        },
        base.marks
      );
    expect(await drawnWith(withInlineIds)).toEqual({
      active: ["p"],
      flagged: ["p"],
      host: P,
      inline: "k",
    });
  });
});

const BUILD_BLOCKS = 12;
const MOVED = 2;
const BELOW = 5;
const UNDRAWN = 9;

interface HeldBuild {
  readonly view: EditorView;
  readonly ydoc: Y.Doc;
}

async function buildHeldWithSharedUndo(
  held: (build: HeldBuild) => void,
  afterwards: (build: HeldBuild) => void
): Promise<void> {
  const { parseMarkdown } = await createHeadlessProof({});
  const ydoc = new Y.Doc();
  prosemirrorToYXmlFragment(
    parseMarkdown(paragraphs(BUILD_BLOCKS)),
    ydoc.getXmlFragment("prosemirror")
  );
  await withDomWindow(async (window) => {
    const root = window.document.body.appendChild(
      window.document.createElement("div")
    ) as unknown as HTMLElement;
    let view: EditorView | undefined;
    const handle = await createProofEditor(root, {
      beforeBuild: (built) => {
        view = built;
      },
      betweenBatches: async (batchesDone) => {
        await endOfTask();
        if (batchesDone !== 1) return;
        if (view === undefined) throw new Error("the build never handed its view over");
        if (view.state.doc.childCount >= BUILD_BLOCKS) {
          throw new Error("the build had drawn the whole document when the row acted");
        }
        held({ view, ydoc });
      },
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      undo: "shared",
      user: { color: "#0369a1", name: "alice" },
      ydoc,
    });
    try {
      afterwards({ view: handle.view, ydoc });
    } finally {
      await handle.destroy();
    }
  });
}

function order(doc: ProseMirrorNode): number[] {
  return texts(doc).map((text) => {
    const index = Number(/^Paragraph (\d+) /.exec(text)?.[1]);
    if (Number.isNaN(index)) throw new Error(`no paragraph reads ${JSON.stringify(text)}`);
    return index;
  });
}

const DRAWN = [0, 1, 2, 3, 4, 5, 6, 7];
const DRAWN_MOVED = [0, 1, 3, 4, 5, 2, 6, 7];
const WHOLE = Array.from({ length: BUILD_BLOCKS }, (_, index) => index);
const WHOLE_MOVED = [...DRAWN_MOVED, 8, 9, 10, 11];

function moveWhileAPeerHoldsItsId({ view, ydoc }: HeldBuild): { k: string; moved: string } {
  const k = idOf(view.state.doc, paragraph(MOVED));
  peerUpdate(ydoc, (fragment) => childElement(fragment, UNDRAWN).setAttribute("blockId", k));
  dragByHandle(view, paragraph(MOVED), paragraph(BELOW));
  expect(order(view.state.doc)).toEqual(DRAWN_MOVED);
  const moved = idOf(view.state.doc, paragraph(MOVED));
  expect(moved).not.toBe(k);
  return { k, moved };
}

describe("a shared undo of a handle move whose block a peer's undrawn block gave a new id", () => {
  test("an undo before the build draws that block moves the block back, and a redo moves it again", async () => {
    let ids = { k: "", moved: "" };
    await buildHeldWithSharedUndo(
      (build) => {
        ids = moveWhileAPeerHoldsItsId(build);
        const { view } = build;

        pressKey(view, "Mod-z");
        expect(order(view.state.doc)).toEqual(DRAWN);
        expect(holdersOf(view.state.doc, ids.moved)).toEqual([paragraph(MOVED)]);

        pressKey(view, "Mod-Shift-z");
        expect(order(view.state.doc)).toEqual(DRAWN_MOVED);
        expect(holdersOf(view.state.doc, ids.moved)).toEqual([paragraph(MOVED)]);
      },
      ({ view }) => {
        expect(order(view.state.doc)).toEqual(WHOLE_MOVED);
        expect(holdersOf(view.state.doc, ids.k)).toEqual([paragraph(UNDRAWN)]);
        expect(holdersOf(view.state.doc, ids.moved)).toEqual([paragraph(MOVED)]);
      }
    );
  });

  test("an undo after the build draws that block moves the moved block back, not the drawn one, and a redo moves it again", async () => {
    let ids = { k: "", moved: "" };
    await buildHeldWithSharedUndo(
      (build) => {
        ids = moveWhileAPeerHoldsItsId(build);
      },
      ({ view }) => {
        expect(order(view.state.doc)).toEqual(WHOLE_MOVED);
        expect(holdersOf(view.state.doc, ids.k)).toEqual([paragraph(UNDRAWN)]);

        pressKey(view, "Mod-z");
        expect(order(view.state.doc)).toEqual(WHOLE);
        expect(holdersOf(view.state.doc, ids.k)).toEqual([paragraph(UNDRAWN)]);
        expect(holdersOf(view.state.doc, ids.moved)).toEqual([paragraph(MOVED)]);

        pressKey(view, "Mod-Shift-z");
        expect(order(view.state.doc)).toEqual(WHOLE_MOVED);
        expect(holdersOf(view.state.doc, ids.k)).toEqual([paragraph(UNDRAWN)]);
        expect(holdersOf(view.state.doc, ids.moved)).toEqual([paragraph(MOVED)]);
      }
    );
  });
});
