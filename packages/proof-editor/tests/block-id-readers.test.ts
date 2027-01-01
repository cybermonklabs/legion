import { describe, expect, spyOn, test } from "bun:test";
import { DOMParser, DOMSerializer, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { EditorState } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import type * as Y from "yjs";
import {
  createDisplaySchema,
  type DocumentJSON,
  drawDisplayTree,
  findBlockHost,
} from "../src/display";
import { ACTIVE_BLOCK_CLASS } from "../src/display-decorations";
import type { ProofEditorHandle } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { outlineFoldsKey, toggleFold } from "../src/outliner-folds";
import { placementOf, remarkRecordMark } from "../src/record-mark-retype";
import { createTypedBlockCommands } from "../src/typed-block-commands";
import {
  BY,
  blockOf,
  CALLOUT,
  childElement,
  dragByHandle,
  giveInlineId,
  holdersOf,
  idOf,
  inlineHtml,
  peerUpdate,
  selectTopLevel,
  startOfWords,
  withEditor,
} from "./block-id-paste-fixture";
import { serverBlockSchema } from "./block-schema-fixture";
import { withDomWindow } from "./dom-window";
import { pressKey, withMarksEditor } from "./marks-editor";
import { control, HOST } from "./menu-dom";
import { endOfText, placeCaret, replayDrag } from "./paste";
import {
  buildInBatches,
  HELD_BLOCKS,
  type MidBuild,
  paragraph,
  paragraphs,
  UNDRAWN,
} from "./progressive-build-fixture";
import { documentTable, placeInCell, TABLE_DOCUMENT } from "./table-actions";

const Q = "Q words.";
const P = "P words.";
const B = "B words.";

function texts(doc: ProseMirrorNode): string[] {
  const found: string[] = [];
  doc.forEach((block) => {
    found.push(block.textBetween(0, block.content.size, "", () => ""));
  });
  return found;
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

  for (const { how, markdown, dragged, drop, after, inline } of [
    {
      how: "native copy drop",
      markdown: `${Q}\n\n${P}\n\n${B}\n`,
      dragged: 0,
      drop: (view: EditorView) => {
        selectTopLevel(view, 0);
        replayDrag(view, false, () => ({ after: 0 }));
      },
      after: [Q, Q, P, B],
      inline: (k: string) => [
        ["X", k],
        ["X", null],
      ],
    },
    {
      how: "native move drop",
      markdown: `${P}\n\n${Q}\n\n${B}\n`,
      dragged: 1,
      drop: (view: EditorView) => {
        selectTopLevel(view, 1);
        replayDrag(view, true, () => ({ after: 0, pointer: 0 }));
      },
      after: [Q, P, B],
      inline: () => [["X", null]],
    },
    {
      how: "handle drop",
      markdown: `${P}\n\n${Q}\n\n${B}\n`,
      dragged: 1,
      drop: (view: EditorView) => dragByHandle(view, Q, P, { above: true }),
      after: [Q, P, B],
      inline: () => [["X", null]],
    },
  ]) {
    test(`a ${how} of the paragraph above the block whose id its inline node holds gives the dropped inline node no id and leaves focus by that id on the block`, async () => {
      await withEditor(markdown, ({ handle, view, ydoc }) => {
        const k = idOf(view.state.doc, P);
        giveInlineId(ydoc, [dragged], k);
        expect(inlineHtml(view.state.doc)).toEqual([["X", k]]);
        drop(view);

        expect(texts(view.state.doc)).toEqual(after);
        expect(inlineHtml(view.state.doc)).toEqual(inline(k));
        expect(holdersOf(view.state.doc, k)).toEqual([P]);
        expect(focusedOn(view, handle, k)).toEqual([`p ${P}`]);
      });
    });
  }

  test("a shared undo of a handle drag of a block above a paragraph whose inline node holds its id moves the block back, and a redo moves it again", async () => {
    await withMarksEditor(
      `${Q}\n\n${P}\n\n${B}\n`,
      ({ press, view, ydoc }) => {
        const k = idOf(view.state.doc, P);
        giveInlineId(ydoc, [0], k);
        dragByHandle(view, P, Q, { above: true });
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
      giveInlineId(ydoc, [0], k);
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
        giveInlineId(ydoc, [0], idOf(view.state.doc, "Head"));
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
      giveInlineId(ydoc, [0], "k");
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

  test("a block pointer at a block whose id an inline node before it holds is checked against the block, not the inline node", async () => {
    const documentRef = "dispatch://CORE-1/spec";
    const blockSchema = {
      version: 1,
      types: [
        { name: "requirement", content: "paragraph+", render: "host", attributes: {} },
        {
          name: "claim",
          content: "paragraph+",
          render: "host",
          attributes: { serves: { kind: "block[]", targets: ["requirement"] } },
        },
      ],
    } as const;
    const { schema } = await createHeadlessProof({ blockSchema });
    const words = (text: string) => schema.nodes.paragraph.create(null, schema.text(text));
    let state = EditorState.create({
      schema,
      doc: schema.nodes.doc.create(null, [
        schema.nodes.paragraph.create({ blockId: "q" }, [
          schema.nodes.html.create({ value: "X", blockId: "r1" }),
          schema.text(Q),
        ]),
        schema.nodes.requirement.create({ blockId: "r1" }, words("Need.")),
        schema.nodes.claim.create({ blockId: "c1" }, words("Claim.")),
      ]),
    });
    const commands = createTypedBlockCommands({
      blockSchema,
      dispatch: (transaction) => {
        state = state.apply(transaction);
      },
      documentRef,
      getState: () => state,
    });
    const pointer = `${documentRef}#b-r1`;

    expect(commands.setBlockAttributes("c1", { serves: [pointer] })).toBe(true);
    expect(state.doc.child(2).attrs.serves).toEqual([pointer]);
  });
});

describe("a block a peer gave an id that is no id", () => {
  test("a quote's placement in a paragraph a peer gave an empty id names no block, and a placement naming an empty id is found by its surroundings in the whole document", async () => {
    await withEditor("Beta gamma.\n\nDelta gamma.\n", ({ view, ydoc }) => {
      const delta = idOf(view.state.doc, "Delta gamma.");
      peerUpdate(ydoc, (fragment) => childElement(fragment, 0).setAttribute("blockId", ""));
      expect(view.state.doc.child(0).attrs.blockId).toBe("");
      const beta = startOfWords(view.state.doc, "gamma");

      expect(placementOf(view.state.doc, [{ from: beta, to: beta + 5 }], "gamma")).toEqual({
        blockId: null,
        prefix: "Beta ",
        readings: 1,
        suffix: ".",
      });
      const remarked = remarkRecordMark(view, "gone", "comment", BY, "gamma", {
        blockId: "",
        prefix: "Delta ",
        readings: 1,
        suffix: ".",
      });
      expect(remarked).toEqual({
        markId: expect.any(String),
        placement: { blockId: delta, prefix: "Delta ", readings: 1, suffix: "." },
        quote: "gamma",
      });
    });
  });

  test("a table a peer gave a number for its id holds no id, so the caret in its cell shows no Edit table button", async () => {
    await withMarksEditor(TABLE_DOCUMENT, ({ handle, view, ydoc }) => {
      placeInCell(view, 2, 1);
      view.focus();
      handle.setInsertHost(HOST);
      expect(control(view, "Edit table")).not.toBeNull();

      peerUpdate(ydoc, (fragment) => {
        const table = childElement(fragment, 1) as Y.XmlElement<{ blockId: number }>;
        table.setAttribute("blockId", 7);
      });
      placeInCell(view, 2, 1);

      expect(documentTable(view.state.doc).attrs.blockId).toBe(7);
      expect(control(view, "Edit table")).toBeNull();
    });
  });
});

describe("focus by a block's id", () => {
  test("focusBlock finds a code block, which its node view draws with its id, and scrolls it into view", async () => {
    await withEditor(`${Q}\n\n\`\`\`\nsource\n\`\`\`\n`, ({ handle, view }) => {
      const { pos } = blockOf(view.state.doc, "source");
      const id = idOf(view.state.doc, "source");
      const drawn = view.nodeDOM(pos) as HTMLElement;
      expect(drawn.getAttribute("data-block-id")).toBe(id);
      const scrolled = spyOn(drawn, "scrollIntoView").mockImplementation(() => {});
      try {
        expect(handle.focusBlock(id)).toBe(true);
        expect(scrolled).toHaveBeenCalledTimes(1);
      } finally {
        scrolled.mockRestore();
      }
    });
  });

  test("focusBlock puts a block taller than the window at its start, and a shorter one in the middle", async () => {
    await withEditor(`${Q}\n\n${P}\n`, ({ handle, view }) => {
      const { pos } = blockOf(view.state.doc, Q);
      const id = idOf(view.state.doc, Q);
      const drawn = view.nodeDOM(pos) as HTMLElement;
      const room = drawn.ownerDocument.defaultView?.innerHeight ?? 0;
      expect(room).toBeGreaterThan(0);
      const scrolled = spyOn(drawn, "scrollIntoView").mockImplementation(() => {});
      const size = spyOn(drawn, "getBoundingClientRect");
      try {
        for (const [height, block] of [
          [room + 1, "start"],
          [room, "center"],
        ] as const) {
          size.mockReturnValue({ height } as DOMRect);
          scrolled.mockClear();
          expect(handle.focusBlock(id)).toBe(true);
          expect(scrolled.mock.calls, `a block ${height} px tall in ${room} px`).toEqual([
            [{ behavior: "auto", block }],
          ]);
        }
      } finally {
        size.mockRestore();
        scrolled.mockRestore();
      }
    });
  });

  test("focusBlock on a destroyed editor answers false and throws nothing", async () => {
    await withEditor(`${Q}\n`, async ({ handle, view }) => {
      const id = idOf(view.state.doc, Q);
      await handle.destroy();

      expect(view.isDestroyed).toBe(true);
      expect(handle.focusBlock(id)).toBe(false);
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

  test("the schema's drawing marks and finds the block alone", async () => {
    const schema = await createDisplaySchema();
    const drawn = await withDomWindow((window) => {
      const document = window.document as unknown as Document;
      const root = document.createElement("div");
      root.appendChild(
        drawDisplayTree(tree, {
          activeBlocks: new Set(["k"]),
          blockMarks: [{ blockId: "k", className: "flagged-block" }],
          document,
          schema,
        })
      );
      const named = (className: string) =>
        Array.from(root.getElementsByClassName(className), (element) => element.localName);
      return {
        active: named(ACTIVE_BLOCK_CLASS),
        flagged: named("flagged-block"),
        host: findBlockHost(root, "k")?.textContent ?? undefined,
        inline: root.querySelector('span[data-type="html"]')?.getAttribute("data-block-id"),
      };
    });

    expect(drawn).toEqual({ active: ["p"], flagged: ["p"], host: P, inline: null });
  });
});

const MOVED = 2;
const BELOW = 5;

function buildHeldWithSharedUndo(
  held: (build: MidBuild) => void,
  afterwards: (build: MidBuild) => void
): Promise<void> {
  return buildInBatches(
    paragraphs(HELD_BLOCKS),
    { heldAfterTheFirstBatch: held, undo: "shared" },
    afterwards
  );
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
const WHOLE = Array.from({ length: HELD_BLOCKS }, (_, index) => index);
const WHOLE_MOVED = [...DRAWN_MOVED, 8, 9, 10, 11];

function moveWhileAPeerHoldsItsId({ view, ydoc }: MidBuild): { k: string; moved: string } {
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
