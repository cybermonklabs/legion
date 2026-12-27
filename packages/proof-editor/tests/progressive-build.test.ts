import { describe, expect, test } from "bun:test";
import { Fragment, type Node as ProseMirrorNode, Slice } from "@milkdown/kit/prose/model";
import { NodeSelection, Plugin, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import type { Window as HappyWindow } from "happy-dom";
import {
  prosemirrorToYXmlFragment,
  ySyncPluginKey,
  yXmlFragmentToProsemirrorJSON,
} from "y-prosemirror";
import * as Y from "yjs";

import { constructProofEditor, createProofEditor, type ProofEditorConstruction } from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { endOfTask } from "../src/progressive-build";
import { serverBlockSchema } from "./block-schema-fixture";
import { withDomWindow } from "./dom-window";
import { pasteEvent, pasteHtml, pastePlainText, withHTMLElementGlobal } from "./paste";
import {
  type Batch,
  BLOCKS,
  blocksBuilt,
  everyBlockText,
  paragraph,
  paragraphs,
  textOf,
} from "./progressive-build-fixture";

function openingWith(opening: string): string {
  const rest = Array.from({ length: BLOCKS - 1 }, (_, index) => paragraph(index + 1));
  return `${opening}\n\n${rest.join("\n\n")}\n`;
}

function sections(count: number): string {
  return `${Array.from(
    { length: count },
    (_, index) => `## Section ${index}\n\n${paragraph(index)}`
  ).join("\n\n")}\n`;
}

function headingsAt(at: readonly number[], words: string): string {
  return `${Array.from({ length: BLOCKS }, (_, index) =>
    at.includes(index) ? `## ${words}` : paragraph(index)
  ).join("\n\n")}\n`;
}

interface Look {
  readonly blocks: number;
  readonly shown: boolean;
}

function watchTheBuild(
  root: HTMLElement,
  act: () => void
): { readonly looks: Look[]; stop: () => void } {
  const looks: Look[] = [];
  let acted = false;
  let watching = true;
  const look = () => {
    if (!watching) return;
    const blocks = blocksBuilt(root);
    looks.push({ blocks, shown: root.style.display !== "none" });
    if (!acted && blocks > 0 && blocks < BLOCKS) {
      acted = true;
      act();
    }
    setTimeout(look, 0);
  };
  setTimeout(look, 0);
  return {
    looks,
    stop: () => {
      watching = false;
    },
  };
}

function peerOf(ydoc: Y.Doc): Y.Doc {
  const peer = new Y.Doc();
  Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
  return peer;
}

function sendToTheEditor(peer: Y.Doc, ydoc: Y.Doc): void {
  Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer, Y.encodeStateVector(ydoc)));
}

function paragraphBlock(id: string, text: string): Y.XmlElement {
  const block = new Y.XmlElement("paragraph");
  block.setAttribute("blockId", id);
  const content = new Y.XmlText();
  content.insert(0, text);
  block.insert(0, [content]);
  return block;
}

function headingBlock(id: string, text: string): Y.XmlElement {
  const block = new Y.XmlElement("heading");
  block.setAttribute("blockId", id);
  (block as Y.XmlElement<Record<string, string | number>>).setAttribute("level", 2);
  const content = new Y.XmlText();
  content.insert(0, text);
  block.insert(0, [content]);
  return block;
}

function refusedBlock(id: string): Y.XmlElement {
  const block = new Y.XmlElement("quokka_block");
  block.setAttribute("blockId", id);
  const content = new Y.XmlText();
  content.insert(0, "Quokka.");
  block.insert(0, [content]);
  return block;
}

function textAt(block: Y.XmlElement, path: readonly number[]): Y.XmlText {
  let at: Y.XmlElement | Y.XmlText | undefined = block;
  for (const step of path) {
    if (!(at instanceof Y.XmlElement)) throw new Error(`no element at ${path.join(".")}`);
    at = at.get(step) as Y.XmlElement | Y.XmlText | undefined;
  }
  if (!(at instanceof Y.XmlText)) throw new Error(`no text at ${path.join(".")}`);
  return at;
}

function startOf(doc: ProseMirrorNode, index: number): number {
  return doc.resolve(0).posAtIndex(index);
}

function caretIn(view: EditorView, index: number, offset: number): void {
  const at = startOf(view.state.doc, index) + 1 + offset;
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at)));
}

function shapeOf(node: Y.XmlFragment | Y.XmlText | Y.XmlHook): string {
  if (node instanceof Y.XmlText) return JSON.stringify(textOf(node));
  if (node instanceof Y.XmlElement) {
    return `${node.nodeName}(${node.toArray().map(shapeOf).join(", ")})`;
  }
  return node instanceof Y.XmlFragment ? node.toArray().map(shapeOf).join(", ") : "";
}

function blockText(fragment: Y.XmlFragment, index: number): string {
  const block = fragment.get(index);
  return block === undefined ? "" : textOf(block);
}

function everyBlock(fragment: Y.XmlFragment): string[] {
  return fragment
    .toArray()
    .map(
      (block, index) =>
        `${block instanceof Y.XmlElement ? (block.getAttribute("blockId") ?? "-") : "-"}:` +
        blockText(fragment, index)
    );
}

interface WrittenNode {
  attrs?: Record<string, unknown>;
  content?: WrittenNode[];
  marks?: { attrs?: Record<string, unknown>; type: string }[];
  text?: string;
  type: string;
}

interface WrittenBlock {
  readonly blockId: string;
  readonly marks: string[];
  readonly text: string;
}

function writtenBlocks(fragment: Y.XmlFragment): WrittenBlock[] {
  const read = yXmlFragmentToProsemirrorJSON(fragment) as WrittenNode;
  const identities = (node: WrittenNode, found: string[]): string[] => {
    for (const mark of node.marks ?? []) {
      const identity = `${mark.type}#${String(mark.attrs?.id ?? "")}`;
      if (!found.includes(identity)) found.push(identity);
    }
    for (const child of node.content ?? []) identities(child, found);
    return found;
  };
  const text = (node: WrittenNode): string =>
    (node.text ?? "") + (node.content ?? []).map(text).join("");
  return (read.content ?? []).map((block) => ({
    blockId: typeof block.attrs?.blockId === "string" ? block.attrs.blockId : "",
    marks: identities(block, []),
    text: text(block),
  }));
}

interface Built {
  readonly batches: Batch[];
  readonly blocks: number;
  readonly displayWhenHandled: string;
  readonly displayWhenRevealed: string;
  readonly documentAfter: string[];
  readonly documentBefore: string[];
  readonly looks: Look[];
  readonly markdown: string;
  readonly text: string;
  readonly writePath: string | undefined;
}

interface MidBuild {
  readonly fragment: Y.XmlFragment;
  readonly root: HTMLElement;
  readonly view: EditorView;
  readonly ydoc: Y.Doc;
}

interface Hooks {
  readonly afterwards?: (what: MidBuild) => void;
  readonly blockSchema?: typeof serverBlockSchema;
  readonly heldAfterTheFirstBatch?: (what: MidBuild) => void;
  readonly inTheGap?: (what: MidBuild) => void;
  readonly seed?: (fragment: Y.XmlFragment) => void;
}

async function build(
  markdown: string,
  act: (what: MidBuild) => void = () => {},
  hooks: Hooks = {}
): Promise<Built> {
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: hooks.blockSchema });
  const ydoc = new Y.Doc();
  const fragment = ydoc.getXmlFragment("prosemirror");
  prosemirrorToYXmlFragment(parseMarkdown(markdown), fragment);
  hooks.seed?.(fragment);
  const documentBefore = everyBlock(fragment);
  return withDomWindow(async (window) => {
    const root = window.document.body.appendChild(
      window.document.createElement("div")
    ) as unknown as HTMLElement;
    const batches: Batch[] = [];
    let view: EditorView | undefined;
    const watch = watchTheBuild(root, () => {
      if (view === undefined) throw new Error("the build never handed its view over");
      act({ fragment, root, view, ydoc });
    });
    let gap = hooks.inTheGap;
    const held = hooks.heldAfterTheFirstBatch;
    const handle = await createProofEditor(root, {
      beforeBuild: (built) => {
        view = built;
      },
      betweenBatches:
        held === undefined
          ? undefined
          : async (batchesDone) => {
              await endOfTask();
              if (batchesDone !== 1) return;
              if (view === undefined) throw new Error("the build never handed its view over");
              held({ fragment, root, view, ydoc });
            },
      blockSchema: hooks.blockSchema,
      heatMapMode: "hidden",
      onBatch: (ids) => {
        const before = blocksBuilt(root);
        return () => {
          batches.push({ after: blocksBuilt(root), before, ids });
          const built = view;
          if (gap === undefined || built === undefined) return;
          if (built.state.doc.childCount !== fragment.length) return;
          const inTheGap = gap;
          gap = undefined;
          setTimeout(() => inTheGap({ fragment, root, view: built, ydoc }), 0);
        };
      },
      onMarkClick: () => {},
      onMarkHover: () => {},
      user: { color: "#0369a1", name: "alice" },
      ydoc,
    });
    watch.stop();
    const displayWhenHandled = root.style.display;
    const writePath = root.dataset.writePath;
    handle.reveal();
    const displayWhenRevealed = root.style.display;
    if (view !== undefined) hooks.afterwards?.({ fragment, root, view, ydoc });
    try {
      return {
        batches,
        blocks: blocksBuilt(root),
        displayWhenHandled,
        displayWhenRevealed,
        documentAfter: everyBlock(fragment),
        documentBefore,
        looks: watch.looks,
        markdown: handle.getMarkdown(),
        text: handle.view.dom.textContent ?? "",
        writePath,
      };
    } finally {
      await handle.destroy();
    }
  });
}

function partway(built: Built): Look[] {
  return built.looks.filter((look) => look.blocks > 0 && look.blocks < BLOCKS);
}

const UNDRAWN_DOCUMENT_BLOCKS = 12;

const UNDRAWN_PARAGRAPH = 9;

const FIRST_BATCH = 8;

const COMMENT = "comment-1";
const COMMENT_MARK = `proofComment#${COMMENT}`;

const MARKED_WORDS = "of the ledger";

function markWords(fragment: Y.XmlFragment, index: number, words: string): void {
  const block = fragment.get(index);
  if (!(block instanceof Y.XmlElement)) throw new Error(`no paragraph at ${index}`);
  const text = textAt(block, [0]);
  const at = paragraph(index).indexOf(words);
  if (at < 0) throw new Error(`the paragraph ${index} does not hold ${words}`);
  text.format(at, words.length, { proofComment: { by: "alice", id: COMMENT } });
}

function commentedTexts(doc: ProseMirrorNode): string[] {
  const texts: string[] = [];
  doc.forEach((block) => {
    let text = "";
    block.descendants((node) => {
      if (node.isText && node.marks.some((mark) => mark.attrs.id === COMMENT)) text += node.text;
      return true;
    });
    if (text !== "") texts.push(text);
  });
  return texts;
}

const PASTE_FORMS = ["the clipboard's HTML", "a local insert"] as const;

function idOfBlock(fragment: Y.XmlFragment, index: number): string {
  const block = fragment.get(index);
  const id = block instanceof Y.XmlElement ? block.getAttribute("blockId") : undefined;
  if (typeof id !== "string" || id === "") throw new Error(`the block ${index} carries no id`);
  return id;
}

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

function holdersOf(written: readonly WrittenBlock[], id: string): string[] {
  return written.filter((block) => block.blockId === id).map((block) => block.text);
}

async function whileTheBuildIsHeld(
  act: (view: EditorView, undrawn: string) => void,
  seed?: (fragment: Y.XmlFragment) => void
): Promise<{ undrawn: string; written: WrittenBlock[] }> {
  let undrawn = "";
  let written: WrittenBlock[] = [];
  await build(paragraphs(UNDRAWN_DOCUMENT_BLOCKS), () => {}, {
    heldAfterTheFirstBatch: ({ fragment, view }) => {
      if (view.state.doc.childCount >= UNDRAWN_DOCUMENT_BLOCKS) {
        throw new Error("the build had drawn the whole document when the row acted");
      }
      undrawn = idOfBlock(fragment, UNDRAWN_PARAGRAPH);
      act(view, undrawn);
      written = writtenBlocks(fragment);
    },
    seed,
  });
  return { undrawn, written };
}

describe("a document built in batches", () => {
  test("ends with every one of its blocks in the DOM, having held part of it on the way", async () => {
    const built = await build(paragraphs(BLOCKS));

    expect(built.blocks).toBe(BLOCKS);
    expect(partway(built).length).toBeGreaterThan(0);
    expect(built.text).toContain(paragraph(0));
    expect(built.text).toContain(paragraph(BLOCKS - 1));
  });

  test("shows the reader the editor with part of the document in it", async () => {
    const built = await build(paragraphs(BLOCKS));

    expect(partway(built).length, "the whole document was built in one batch").toBeGreaterThan(0);
    expect(
      partway(built).filter((look) => !look.shown),
      "the editor was built out of sight again: the reader waits for the last batch to see any " +
        "of it"
    ).toEqual([]);
    expect(built.displayWhenHandled).toBe("");
    expect(built.displayWhenRevealed).toBe("");
    expect(built.writePath).toBe("live");
  });

  test("hands the host each batch's blocks, before and after they are in the editor", async () => {
    const built = await build(paragraphs(BLOCKS));

    expect(built.batches.length).toBeGreaterThan(1);
    expect(built.batches[0]?.ids.length).toBe(8);
    expect(built.batches.flatMap((batch) => batch.ids).length).toBe(BLOCKS);
    expect(new Set(built.batches.flatMap((batch) => batch.ids)).size).toBe(BLOCKS);
    let standing = 0;
    for (const batch of built.batches) {
      expect({ after: batch.after, before: batch.before }).toEqual({
        after: standing + batch.ids.length,
        before: standing,
      });
      standing = batch.after;
    }
  });

  test("leaves the Yjs document's blocks as it found them, under the ids it was given", async () => {
    const built = await build(sections(BLOCKS / 2));

    expect(built.documentBefore.length).toBe(BLOCKS);
    expect(built.documentAfter).toEqual(built.documentBefore);
    expect(built.blocks).toBe(BLOCKS);
    expect(partway(built).length).toBeGreaterThan(0);
  });

  test("a block pasted while the build runs takes a fresh id where a block not drawn yet holds its id", async () => {
    for (const form of PASTE_FORMS) {
      const { undrawn, written } = await whileTheBuildIsHeld((view, id) => {
        const { schema } = view.state;
        caretIn(view, 0, paragraph(0).length);
        putTheBlocks(
          view,
          [
            schema.nodes.paragraph.create({ blockId: id }, schema.text("copy words")),
            schema.nodes.paragraph.create(null, schema.text("more words")),
          ],
          form
        );
      });

      expect(written.length, form).toBe(UNDRAWN_DOCUMENT_BLOCKS + 2);
      expect(
        written.slice(1, 3).map((block) => block.text),
        form
      ).toEqual(["copy words", "more words"]);
      expect(written[1]?.blockId, `${form}: the pasted block holds no id`).not.toBe("");
      expect(
        written[1]?.blockId,
        `${form}: the pasted block holds the undrawn block's id`
      ).not.toBe(undrawn);
      expect(holdersOf(written, undrawn), form).toEqual([paragraph(UNDRAWN_PARAGRAPH)]);
    }
  });

  test("two copies pasted while the build runs each take a fresh id", async () => {
    for (const form of PASTE_FORMS) {
      const { undrawn, written } = await whileTheBuildIsHeld((view, id) => {
        const { schema } = view.state;
        caretIn(view, 0, paragraph(0).length);
        putTheBlocks(
          view,
          [
            schema.nodes.paragraph.create({ blockId: id }, schema.text("copy words")),
            schema.nodes.paragraph.create({ blockId: id }, schema.text("more words")),
          ],
          form
        );
      });

      expect(written.length, form).toBe(UNDRAWN_DOCUMENT_BLOCKS + 2);
      expect(
        written.slice(1, 3).map((block) => block.text),
        form
      ).toEqual(["copy words", "more words"]);
      const copies = written.slice(1, 3).map((block) => block.blockId);
      expect(
        copies.filter((id) => id !== "" && id !== undrawn).length,
        `${form}: the copies holding a fresh id`
      ).toBe(2);
      expect(new Set(copies).size, `${form}: the two copies hold one id`).toBe(2);
      expect(holdersOf(written, undrawn), form).toEqual([paragraph(UNDRAWN_PARAGRAPH)]);
    }
  });

  test("a paste over a block that repeats an undrawn block's id gives the copy a fresh id", async () => {
    for (const form of PASTE_FORMS) {
      const { undrawn, written } = await whileTheBuildIsHeld(
        (view, id) => {
          const { schema } = view.state;
          const second = startOf(view.state.doc, 1);
          view.dispatch(view.state.tr.setSelection(NodeSelection.create(view.state.doc, second)));
          putTheBlocks(
            view,
            [
              schema.nodes.paragraph.create({ blockId: id }, schema.text("copy words")),
              schema.nodes.paragraph.create(null, schema.text("more words")),
            ],
            form
          );
        },
        (fragment) => {
          const repeated = idOfBlock(fragment, UNDRAWN_PARAGRAPH);
          (fragment.get(1) as Y.XmlElement).setAttribute("blockId", repeated);
        }
      );

      expect(written.length, form).toBe(UNDRAWN_DOCUMENT_BLOCKS + 1);
      expect(
        written.slice(1, 3).map((block) => block.text),
        form
      ).toEqual(["copy words", "more words"]);
      expect(written[1]?.blockId, `${form}: the copy holds no id`).not.toBe("");
      expect(written[1]?.blockId, `${form}: the copy holds the undrawn block's id`).not.toBe(
        undrawn
      );
      expect(holdersOf(written, undrawn), form).toEqual([paragraph(UNDRAWN_PARAGRAPH)]);
    }
  });

  test("an id set on a drawn block that an undrawn block holds is set fresh", async () => {
    const { undrawn, written } = await whileTheBuildIsHeld((view, id) => {
      view.dispatch(view.state.tr.setNodeAttribute(startOf(view.state.doc, 1), "blockId", id));
    });

    expect(written.length).toBe(UNDRAWN_DOCUMENT_BLOCKS);
    expect(written[1]?.text).toBe(paragraph(1));
    expect(written[1]?.blockId, "the block the id was set on holds none").not.toBe("");
    expect(written[1]?.blockId, "the id was left where it was set").not.toBe(undrawn);
    expect(holdersOf(written, undrawn)).toEqual([paragraph(UNDRAWN_PARAGRAPH)]);
  });

  test("a plain-text paste of a typed block whose id a peer gave a block not drawn yet, after a split read the undrawn ids, gives the paste a fresh id", async () => {
    let written: WrittenBlock[] = [];
    await build(paragraphs(UNDRAWN_DOCUMENT_BLOCKS), () => {}, {
      blockSchema: serverBlockSchema,
      heldAfterTheFirstBatch: ({ fragment, view, ydoc }) => {
        if (view.state.doc.childCount >= UNDRAWN_DOCUMENT_BLOCKS) {
          throw new Error("the build had drawn the whole document when the row acted");
        }
        caretIn(view, 0, paragraph(0).length);
        view.dispatch(view.state.tr.split(view.state.selection.from));
        const peer = peerOf(ydoc);
        const blocks = peer.getXmlFragment("prosemirror");
        (blocks.get(blocks.length - 1) as Y.XmlElement).setAttribute("blockId", "k");
        sendToTheEditor(peer, ydoc);
        caretIn(view, 0, paragraph(0).length);
        withHTMLElementGlobal(() =>
          pasteEvent(view, { text: ':::callout{#k kind="note" title="T"}\nPasted.\n:::\n' })
        );
        written = writtenBlocks(fragment);
      },
    });

    const pasted = written.find((block) => block.text === "Pasted.");
    expect(pasted, "the pasted callout in the Yjs document").toBeDefined();
    expect(pasted?.blockId, "the pasted callout holds no id").not.toBe("");
    expect(holdersOf(written, "k")).toEqual([paragraph(UNDRAWN_DOCUMENT_BLOCKS - 1)]);
  });

  test("a plain-text paste of a typed block whose id an inline node not drawn yet carries keeps that id", async () => {
    let written: WrittenBlock[] = [];
    await build(paragraphs(UNDRAWN_DOCUMENT_BLOCKS), () => {}, {
      blockSchema: serverBlockSchema,
      seed: (fragment) => {
        const html = new Y.XmlElement("html");
        html.setAttribute("value", "<b>");
        html.setAttribute("blockId", "k");
        (fragment.get(UNDRAWN_PARAGRAPH) as Y.XmlElement).insert(0, [html]);
      },
      heldAfterTheFirstBatch: ({ fragment, view }) => {
        if (view.state.doc.childCount >= UNDRAWN_DOCUMENT_BLOCKS) {
          throw new Error("the build had drawn the whole document when the row acted");
        }
        caretIn(view, 0, paragraph(0).length);
        withHTMLElementGlobal(() =>
          pasteEvent(view, { text: ':::callout{#k kind="note" title="T"}\nPasted.\n:::\n' })
        );
        written = writtenBlocks(fragment);
      },
    });

    const pasted = written.find((block) => block.text === "Pasted.");
    expect(pasted, "the pasted callout in the Yjs document").toBeDefined();
    expect(pasted?.blockId).toBe("k");
  });

  test("a copy pasted while the build runs carries no mark of a comment on a block not drawn yet", async () => {
    let held: WrittenBlock[] = [];
    let adopted: WrittenBlock[] = [];
    let shown: string[] = [];
    await build(paragraphs(UNDRAWN_DOCUMENT_BLOCKS), () => {}, {
      seed: (fragment) => markWords(fragment, UNDRAWN_PARAGRAPH, MARKED_WORDS),
      heldAfterTheFirstBatch: ({ fragment, view }) => {
        const { schema } = view.state;
        const mark = schema.marks.proofComment.create({ by: "alice", id: COMMENT });
        const copy = schema.nodes.paragraph.create(null, schema.text(MARKED_WORDS, [mark]));
        const { dom, text } = view.serializeForClipboard(new Slice(Fragment.from(copy), 1, 1));
        caretIn(view, 0, paragraph(0).length);
        pasteHtml(view, dom.innerHTML, text);
        held = writtenBlocks(fragment);
      },
      afterwards: ({ fragment, view }) => {
        adopted = writtenBlocks(fragment);
        shown = commentedTexts(view.state.doc);
      },
    });

    expect(held[0]?.text).toBe(paragraph(0) + MARKED_WORDS);
    expect(held[0]?.marks, "the pasted copy in the Yjs document").not.toContain(COMMENT_MARK);
    expect(held[UNDRAWN_PARAGRAPH]?.marks).toContain(COMMENT_MARK);
    expect(
      adopted.filter((block) => block.marks.includes(COMMENT_MARK)).map((block) => block.text)
    ).toEqual([paragraph(UNDRAWN_PARAGRAPH)]);
    expect(shown).toEqual([MARKED_WORDS]);
  });

  test("a cut of a comment's drawn part, pasted while the rest is not drawn, carries no mark", async () => {
    const last = FIRST_BATCH - 1;
    const tail = "the ledger.";
    const head = `Paragraph ${FIRST_BATCH}`;
    let held: WrittenBlock[] = [];
    await build(paragraphs(UNDRAWN_DOCUMENT_BLOCKS), () => {}, {
      seed: (fragment) => {
        markWords(fragment, last, tail);
        markWords(fragment, FIRST_BATCH, head);
      },
      heldAfterTheFirstBatch: ({ fragment, view }) => {
        const start = startOf(view.state.doc, last) + 1 + paragraph(last).indexOf(tail);
        view.dispatch(
          view.state.tr.setSelection(
            TextSelection.create(view.state.doc, start, start + tail.length)
          )
        );
        const { dom, text } = view.serializeForClipboard(view.state.selection.content());
        view.dispatch(view.state.tr.deleteSelection().setMeta("uiEvent", "cut"));
        caretIn(view, 0, paragraph(0).length);
        pasteHtml(view, dom.innerHTML, text);
        held = writtenBlocks(fragment);
      },
    });

    expect(held[0]?.text).toBe(paragraph(0) + tail);
    expect(held[0]?.marks, "the pasted part in the Yjs document").not.toContain(COMMENT_MARK);
    expect(held[FIRST_BATCH]?.marks).toContain(COMMENT_MARK);
  });
});

describe("an editor constructed before its document arrives", () => {
  async function construct(
    window: HappyWindow,
    markdown: string,
    into?: HTMLElement
  ): Promise<{ construction: ProofEditorConstruction; root: HTMLElement; view: EditorView }> {
    const { parseMarkdown } = await createHeadlessProof({});
    const ydoc = new Y.Doc();
    prosemirrorToYXmlFragment(parseMarkdown(markdown), ydoc.getXmlFragment("prosemirror"));
    const root =
      into ??
      (window.document.body.appendChild(
        window.document.createElement("div")
      ) as unknown as HTMLElement);
    let view: EditorView | undefined;
    const construction = await constructProofEditor(root, {
      beforeBuild: (built) => {
        view = built;
      },
      heatMapMode: "hidden",
      onMarkClick: () => {},
      onMarkHover: () => {},
      user: { color: "#0369a1", name: "alice" },
      ydoc,
    });
    if (view === undefined) throw new Error("the construction never handed its view over");
    return { construction, root, view };
  }

  test("stands hidden and empty until it is bound, and holds the document after", async () => {
    await withDomWindow(async (window) => {
      const { construction, root } = await construct(window, paragraphs(BLOCKS));

      expect(root.classList.contains("proof-editor")).toBe(true);
      expect(root.style.display).toBe("none");
      expect(blocksBuilt(root)).toBe(0);
      expect(root.dataset.writePath).toBeUndefined();

      const handle = await construction.bind();
      try {
        expect(blocksBuilt(root)).toBe(BLOCKS);
        expect(root.style.display).toBe("");
        expect(root.dataset.writePath).toBe("live");
      } finally {
        await handle.destroy();
      }
    });
  });

  test("takes a read-only decision made before it was bound", async () => {
    await withDomWindow(async (window) => {
      const { construction, root } = await construct(window, paragraphs(8));

      construction.setAccess("read");
      const handle = await construction.bind();
      try {
        expect(handle.view.editable).toBe(false);
        expect(blocksBuilt(root)).toBe(8);
      } finally {
        await handle.destroy();
      }
    });
  });

  test("keeps a plugin its host put on the view before the binding, through the adoption", async () => {
    await withDomWindow(async (window) => {
      const { construction, view } = await construct(window, paragraphs(BLOCKS));
      expect(construction.view).toBe(view);
      const host = new Plugin({ filterTransaction: () => true });
      view.updateState(view.state.reconfigure({ plugins: [...view.state.plugins, host] }));

      const handle = await construction.bind();
      try {
        expect(handle.view).toBe(view);
        expect(handle.view.state.plugins).toContain(host);
      } finally {
        await handle.destroy();
      }
    });
  });

  test("gives the root back when it is destroyed unbound", async () => {
    await withDomWindow(async (window) => {
      const { construction, root } = await construct(window, paragraphs(8));

      void construction.destroy();
      expect(root.style.display).toBe("");
      expect(blocksBuilt(root)).toBe(0);
      await construction.destroy();
    });
  });

  test("is shown when it was built into a root a construction before it had hidden", async () => {
    await withDomWindow(async (window) => {
      const first = await construct(window, paragraphs(8));
      const second = await constructProofEditor(first.root, {
        heatMapMode: "hidden",
        onMarkClick: () => {},
        onMarkHover: () => {},
        user: { color: "#0369a1", name: "alice" },
        ydoc: new Y.Doc(),
      });
      const handle = await second.bind();
      try {
        handle.reveal();
        expect(first.root.style.display).toBe("");
      } finally {
        await Promise.all([handle.destroy(), first.construction.destroy()]);
      }
    });
  });

  test("leaves the root to a construction that took it before it was destroyed", async () => {
    await withDomWindow(async (window) => {
      const first = await construct(window, paragraphs(8));
      const second = await construct(window, paragraphs(8), first.root);
      const handle = await second.construction.bind();
      try {
        expect(first.root.dataset.writePath).toBe("live");

        await first.construction.destroy();
        expect(first.root.dataset.writePath).toBe("live");
        expect(first.root.style.display).toBe("");
        expect(blocksBuilt(first.root)).toBe(8);
      } finally {
        await handle.destroy();
      }
    });
  });

  test("leaves hidden a root a later construction took when it is bound", async () => {
    await withDomWindow(async (window) => {
      const first = await construct(window, paragraphs(8));
      const second = await construct(window, paragraphs(8), first.root);
      const handle = await first.construction.bind();
      try {
        expect(first.root.style.display).toBe("none");
        expect(first.root.dataset.writePath).toBeUndefined();
      } finally {
        await Promise.all([handle.destroy(), second.construction.destroy()]);
      }
    });
  });
});

describe("a reader's edit in a block the batches have built", () => {
  test("is in the Yjs document before the last batch lands", async () => {
    let written = "";
    let untouched: string[] = [];
    const built = await build(paragraphs(BLOCKS), ({ fragment, view }) => {
      caretIn(view, 0, 0);
      view.dispatch(view.state.tr.insertText("Pangolin. "));
      written = blockText(fragment, 0);
      untouched = everyBlockText(fragment).slice(1);
    });

    expect(written).toBe(`Pangolin. ${paragraph(0)}`);
    expect(untouched).toEqual(
      Array.from({ length: BLOCKS - 1 }, (_, index) => paragraph(index + 1))
    );
    expect(built.markdown).toContain(`Pangolin. ${paragraph(0)}`);
    expect(built.text).toContain(paragraph(BLOCKS - 1));
  });

  test("splits a block at Enter and joins two at Backspace, in the Yjs document", async () => {
    let afterSplit: string[] = [];
    let afterJoin: string[] = [];
    const built = await build(paragraphs(BLOCKS), ({ fragment, view }) => {
      caretIn(view, 0, "Paragraph 0".length);
      view.dispatch(view.state.tr.split(view.state.selection.head));
      afterSplit = everyBlockText(fragment).slice(0, 3);
      caretIn(view, 1, 0);
      view.dispatch(view.state.tr.join(startOf(view.state.doc, 1)));
      afterJoin = everyBlockText(fragment).slice(0, 2);
    });

    expect(afterSplit).toEqual(["Paragraph 0", " of the ledger.", paragraph(1)]);
    expect(afterJoin).toEqual([paragraph(0), paragraph(1)]);
    expect(built.markdown).toContain(paragraph(0));
    expect(built.markdown).toContain(paragraph(BLOCKS - 1));
  });

  test("writes a paste that spans several blocks to the Yjs document", async () => {
    let pasted: string[] = [];
    const built = await build(paragraphs(BLOCKS), ({ fragment, view }) => {
      const from = startOf(view.state.doc, 0) + 1;
      const to = startOf(view.state.doc, 2) + 1 + "Paragraph 2".length;
      view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
      withHTMLElementGlobal(() => pastePlainText(view, "Otter one\n\nOtter two\n\nOtter three"));
      pasted = everyBlockText(fragment).slice(0, 4);
    });

    expect(pasted).toEqual(["Otter one", "Otter two", "Otter three of the ledger.", paragraph(3)]);
    expect(built.markdown).toContain("Otter two");
    expect(built.markdown).toContain(paragraph(BLOCKS - 1));
  });

  test("is written with the editor transaction's addToHistory as its Yjs meta", async () => {
    const metas: unknown[] = [];
    await build(paragraphs(BLOCKS), ({ view, ydoc }) => {
      const read = (transaction: Y.Transaction): void => {
        if (transaction.origin === ySyncPluginKey) metas.push(transaction.meta.get("addToHistory"));
      };
      ydoc.on("afterTransaction", read);
      try {
        caretIn(view, 0, 0);
        view.dispatch(view.state.tr.insertText("Pangolin. "));
        view.dispatch(view.state.tr.insertText("Otter. ").setMeta("addToHistory", false));
      } finally {
        ydoc.off("afterTransaction", read);
      }
    });

    expect(metas).toEqual([true, false]);
  });
});

describe("another person's change while the batches run", () => {
  test("is in the editor in the task it arrives in, for the block it touched", async () => {
    let atOnce = "";
    const built = await build(paragraphs(BLOCKS), ({ root, ydoc }) => {
      const peer = peerOf(ydoc);
      const first = peer.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
      (first.get(0) as Y.XmlText).insert(0, "Pangolin. ");
      sendToTheEditor(peer, ydoc);
      atOnce = root.textContent ?? "";
    });

    expect(atOnce).toContain(`Pangolin. ${paragraph(0)}`);
    expect(built.blocks).toBe(BLOCKS);
    expect(built.markdown).toContain(`Pangolin. ${paragraph(0)}`);
    expect(built.text).toContain(paragraph(BLOCKS - 1));
  });

  test("keeps the reader's cursor in the block they are writing in", async () => {
    let where = -1;
    let inside = "";
    const built = await build(paragraphs(BLOCKS), ({ view, ydoc }) => {
      caretIn(view, 1, "Paragraph 1".length);
      const peer = peerOf(ydoc);
      const second = peer.getXmlFragment("prosemirror").get(1) as Y.XmlElement;
      (second.get(0) as Y.XmlText).insert(0, "Pangolin. ");
      sendToTheEditor(peer, ydoc);
      where = view.state.selection.head - startOf(view.state.doc, 1) - 1;
      view.dispatch(view.state.tr.insertText("!"));
      inside = blockText(ydoc.getXmlFragment("prosemirror"), 1);
    });

    expect(where).toBe("Pangolin. Paragraph 1".length);
    expect(inside).toBe("Pangolin. Paragraph 1! of the ledger.");
    expect(built.markdown).toContain("Pangolin. Paragraph 1! of the ledger.");
  });

  test("keeps a block they add inside the built run, at the index they added it", async () => {
    let around: string[] = [];
    const built = await build(paragraphs(BLOCKS), ({ root, ydoc }) => {
      const peer = peerOf(ydoc);
      peer
        .getXmlFragment("prosemirror")
        .insert(1, [paragraphBlock("written-while-building", "Pangolin.")]);
      sendToTheEditor(peer, ydoc);
      around = Array.from(
        root.querySelectorAll('[data-block-id="written-while-building"]'),
        (block) => block.textContent ?? ""
      );
    });

    expect(around).toEqual(["Pangolin."]);
    expect(built.blocks).toBe(BLOCKS + 1);
    expect(built.markdown).toContain("Pangolin.");
    expect(built.text).toContain(paragraph(BLOCKS - 1));
  });

  test("keeps a block whose words are tag-shaped, as the characters they are", async () => {
    let written = "";
    const built = await build(paragraphs(BLOCKS), ({ fragment, ydoc }) => {
      const peer = peerOf(ydoc);
      peer.getXmlFragment("prosemirror").insert(1, [paragraphBlock("tag-shaped", "<script>")]);
      sendToTheEditor(peer, ydoc);
      written = blockText(fragment, 1);
    });

    expect(written).toBe("<script>");
    expect(built.documentAfter[1]).toBe("tag-shaped:<script>");
    expect(built.blocks).toBe(BLOCKS + 1);
  });

  test("takes a block they remove from the built run out of the editor", async () => {
    let afterwards = "";
    const built = await build(paragraphs(BLOCKS), ({ root, ydoc }) => {
      const peer = peerOf(ydoc);
      peer.getXmlFragment("prosemirror").delete(1, 1);
      sendToTheEditor(peer, ydoc);
      afterwards = root.textContent ?? "";
    });

    expect(afterwards).not.toContain(paragraph(1));
    expect(built.blocks).toBe(BLOCKS - 1);
    expect(built.markdown).not.toContain(paragraph(1));
    expect(built.text).toContain(paragraph(BLOCKS - 1));
  });

  test("leaves the reader's own edit of a built block standing beside it", async () => {
    let both: string[] = [];
    const built = await build(paragraphs(BLOCKS), ({ fragment, view, ydoc }) => {
      const peer = peerOf(ydoc);
      const first = peer.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
      (first.get(0) as Y.XmlText).insert(0, "Pangolin. ");
      peer
        .getXmlFragment("prosemirror")
        .insert(1, [paragraphBlock("written-while-building", "Otter.")]);
      peer.getXmlFragment("prosemirror").delete(3, 1);
      sendToTheEditor(peer, ydoc);
      caretIn(view, 2, 0);
      view.dispatch(view.state.tr.insertText("Beaver. "));
      both = everyBlockText(fragment).slice(0, 4);
    });

    expect(both).toEqual([
      `Pangolin. ${paragraph(0)}`,
      "Otter.",
      `Beaver. ${paragraph(1)}`,
      paragraph(3),
    ]);
    expect(built.markdown).toContain(`Beaver. ${paragraph(1)}`);
    expect(built.markdown).toContain(paragraph(BLOCKS - 1));
  });

  test("keeps a block they append in the gap between the last batch and the adoption", async () => {
    let afterwards: string[] = [];
    const built = await build(paragraphs(BLOCKS), () => {}, {
      afterwards: ({ fragment, view }) => {
        caretIn(view, 0, 0);
        view.dispatch(view.state.tr.insertText("!"));
        afterwards = everyBlockText(fragment);
      },
      inTheGap: ({ ydoc }) => {
        const peer = peerOf(ydoc);
        peer
          .getXmlFragment("prosemirror")
          .insert(BLOCKS, [paragraphBlock("written-in-the-gap", "Pangolin.")]);
        sendToTheEditor(peer, ydoc);
      },
    });

    expect(afterwards.length).toBe(BLOCKS + 1);
    expect(afterwards[BLOCKS]).toBe("Pangolin.");
    expect(built.documentAfter[BLOCKS]).toBe("written-in-the-gap:Pangolin.");
    expect(built.blocks).toBe(BLOCKS + 1);
    expect(built.text).toContain("Pangolin.");
  });

  test("loses no block of its own to one of theirs the schema refuses", async () => {
    let afterwards: string[] = [];
    const built = await build(
      paragraphs(BLOCKS),
      ({ ydoc }) => {
        const peer = peerOf(ydoc);
        peer.getXmlFragment("prosemirror").insert(1, [refusedBlock("refused-while-building")]);
        sendToTheEditor(peer, ydoc);
      },
      {
        afterwards: ({ fragment, view }) => {
          caretIn(view, 0, 0);
          view.dispatch(view.state.tr.insertText("!"));
          afterwards = everyBlockText(fragment);
        },
      }
    );

    expect(afterwards.length).toBe(BLOCKS);
    expect(afterwards[0]).toBe(`!${paragraph(0)}`);
    expect(afterwards.slice(1)).toEqual(
      Array.from({ length: BLOCKS - 1 }, (_, index) => paragraph(index + 1))
    );
    expect(built.blocks).toBe(BLOCKS);
    expect(built.text).toContain(paragraph(8));
    expect(built.text).not.toContain("Quokka.");
  });

  test("reads the ops after a refused one of theirs at the indices the fragment holds", async () => {
    let afterwards: string[] = [];
    const built = await build(
      paragraphs(BLOCKS),
      ({ ydoc }) => {
        const peer = peerOf(ydoc);
        const theirs = peer.getXmlFragment("prosemirror");
        peer.transact(() => {
          theirs.insert(1, [refusedBlock("refused-while-building")]);
          theirs.insert(4, [paragraphBlock("written-while-building", "Otter.")]);
          theirs.delete(6, 1);
        });
        sendToTheEditor(peer, ydoc);
      },
      {
        afterwards: ({ fragment, view }) => {
          caretIn(view, 0, 0);
          view.dispatch(view.state.tr.insertText("!"));
          afterwards = everyBlockText(fragment);
        },
      }
    );

    expect(afterwards.slice(0, 6)).toEqual([
      `!${paragraph(0)}`,
      paragraph(1),
      paragraph(2),
      "Otter.",
      paragraph(3),
      paragraph(5),
    ]);
    expect(afterwards.length).toBe(BLOCKS);
    expect(afterwards[BLOCKS - 1]).toBe(paragraph(BLOCKS - 1));
    expect(built.documentAfter[3]).toBe("written-while-building:Otter.");
    expect(built.blocks).toBe(BLOCKS);
    expect(built.text).not.toContain("Quokka.");
  });

  test("takes a built block out of the editor when their edit makes the schema refuse it", async () => {
    let afterwards: string[] = [];
    const built = await build(
      paragraphs(BLOCKS),
      ({ ydoc }) => {
        const peer = peerOf(ydoc);
        const first = peer.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
        first.insert(1, [paragraphBlock("nested-while-building", "Quokka.")]);
        sendToTheEditor(peer, ydoc);
      },
      {
        afterwards: ({ fragment, view }) => {
          caretIn(view, 0, 0);
          view.dispatch(view.state.tr.insertText("!"));
          afterwards = everyBlockText(fragment);
        },
      }
    );

    expect(afterwards.length).toBe(BLOCKS - 1);
    expect(afterwards[0]).toBe(`!${paragraph(1)}`);
    expect(afterwards.slice(1)).toEqual(
      Array.from({ length: BLOCKS - 2 }, (_, index) => paragraph(index + 2))
    );
    expect(built.blocks).toBe(BLOCKS - 1);
    expect(built.text).not.toContain(paragraph(0));
    expect(built.text).toContain(paragraph(BLOCKS - 1));
  });

  async function afterTheirChangeAtTheHold(
    markdown: string,
    change: (theirs: Y.XmlFragment, peer: Y.Doc) => void
  ): Promise<{ readonly built: Built; readonly ours: string[]; readonly room: string[] }> {
    let ours: string[] = [];
    let room: string[] = [];
    const built = await build(markdown, () => {}, {
      afterwards: ({ fragment }) => {
        ours = everyBlockText(fragment);
      },
      heldAfterTheFirstBatch: ({ ydoc }) => {
        const peer = peerOf(ydoc);
        const theirs = peer.getXmlFragment("prosemirror");
        change(theirs, peer);
        sendToTheEditor(peer, ydoc);
        room = everyBlockText(theirs);
      },
    });
    return { built, ours, room };
  }

  test("keeps a heading they add inside the built run, and no block twice", async () => {
    const { built, ours, room } = await afterTheirChangeAtTheHold(paragraphs(BLOCKS), (theirs) => {
      theirs.insert(1, [headingBlock("added-while-building", "Pangolin.")]);
    });

    expect(ours).toEqual(room);
    expect(ours.length).toBe(BLOCKS + 1);
    expect(built.blocks).toBe(BLOCKS + 1);
  });

  test("loses no block to a heading they remove from the built run", async () => {
    const { built, ours, room } = await afterTheirChangeAtTheHold(
      headingsAt([1, 2], "Same"),
      (theirs) => {
        theirs.delete(1, 1);
      }
    );

    expect(ours).toEqual(room);
    expect(ours.length).toBe(BLOCKS - 1);
    expect(built.blocks).toBe(BLOCKS - 1);
  });

  test("keeps a paragraph they make a heading once, as the heading", async () => {
    const { built, ours, room } = await afterTheirChangeAtTheHold(
      paragraphs(BLOCKS),
      (theirs, peer) => {
        peer.transact(() => {
          theirs.delete(1, 1);
          theirs.insert(1, [headingBlock("retyped-while-building", paragraph(1))]);
        });
      }
    );

    expect(ours).toEqual(room);
    expect(ours.length).toBe(BLOCKS);
    expect(built.blocks).toBe(BLOCKS);
  });
});

describe("another person's edit inside a nested block", () => {
  async function afterTypingInside(
    markdown: string,
    path: readonly number[]
  ): Promise<{ readonly built: Built; readonly shape: string }> {
    let shape = "";
    const built = await build(
      markdown,
      ({ ydoc }) => {
        const peer = peerOf(ydoc);
        textAt(peer.getXmlFragment("prosemirror").get(0) as Y.XmlElement, path).insert(2, "X");
        sendToTheEditor(peer, ydoc);
      },
      {
        afterwards: ({ fragment, view }) => {
          caretIn(view, BLOCKS - 1, 0);
          view.dispatch(view.state.tr.insertText("!"));
          shape = shapeOf(fragment.get(0) as Y.XmlElement);
        },
      }
    );
    return { built, shape };
  }

  test("leaves a list item the one list item it is", async () => {
    const { built, shape } = await afterTypingInside(
      openingWith("- item zero\n- item one"),
      [0, 0, 0]
    );

    expect(shape).toBe(
      'bullet_list(list_item(paragraph("itXem zero")), list_item(paragraph("item one")))'
    );
    expect(built.documentAfter.length).toBe(BLOCKS);
  });

  test("leaves a blockquote's paragraph the one paragraph it is", async () => {
    const { built, shape } = await afterTypingInside(openingWith("> quote zero"), [0, 0]);

    expect(shape).toBe('blockquote(paragraph("quXote zero"))');
    expect(built.documentAfter.length).toBe(BLOCKS);
  });

  test("leaves a table cell's paragraph the one paragraph it is", async () => {
    const { built, shape } = await afterTypingInside(
      openingWith("| head a | head b |\n| --- | --- |\n| cell zero | cell one |"),
      [1, 0, 0, 0]
    );

    expect(shape).toBe(
      "table(" +
        'table_header_row(table_header(paragraph("head a")), table_header(paragraph("head b"))), ' +
        'table_row(table_cell(paragraph("ceXll zero")), table_cell(paragraph("cell one")))' +
        ")"
    );
    expect(built.documentAfter.length).toBe(BLOCKS);
  });
});
