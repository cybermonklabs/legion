// What `createProofEditor` does with a document of many blocks: it builds the editor a batch of
// blocks at a time, each batch its own task, shows the reader each batch as it lands, takes
// their edits in the blocks it has built, and has the collab binding adopt what the batches made
// (`src/progressive-build.ts`). These rows read what that makes true of the editor a reader is
// handed: every block of the document is in its DOM, the root is shown with part of the document
// in it, the host is told which blocks each batch built, an edit the reader makes in a built block
// is in the Yjs document before the last batch, another person's change to a built block is in the
// editor in the task it arrives in, and the end of the build is three tasks - the last batch, the
// binding's adoption, and the host's continuation (which runs when `createProofEditor`
// resolves) - rather than one, which holds the thread for 1,370 ms on a phone at 4x CPU
// throttling.
// What the host has of the build beside those blocks - its own node views, the thread each batch
// hands back, and the hold it may put there in that hand-back's place - is
// `progressive-build-host.test.ts`'s.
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
import { withDomWindow } from "./dom-window";
import { pasteHtml, pastePlainText, withHTMLElementGlobal } from "./paste";
import {
  type Batch,
  BLOCKS,
  blocksBuilt,
  everyBlockText,
  paragraph,
  paragraphs,
  textOf,
} from "./progressive-build-fixture";

/** A document of `BLOCKS` top-level blocks whose first is `opening` - a list, a quote, a table:
 *  a block whose own content is blocks, which the first batch builds, so another person's edit
 *  inside it lands in a block the batches have built. */
function openingWith(opening: string): string {
  const rest = Array.from({ length: BLOCKS - 1 }, (_, index) => paragraph(index + 1));
  return `${opening}\n\n${rest.join("\n\n")}\n`;
}

/** A document of `count` sections, each a heading of its own and a paragraph under it, which is
 *  `count * 2` top-level blocks. A heading in every batch is what brings Milkdown's
 *  `syncHeadingIdPlugin` into the build: it is a plugin view, so ProseMirror runs its `update`
 *  inside the `view.dispatch` each batch is placed with, and it dispatches an `id` for every
 *  heading the batch brought (`@milkdown/preset-commonmark`). */
function sections(count: number): string {
  return `${Array.from(
    { length: count },
    (_, index) => `## Section ${index}\n\n${paragraph(index)}`
  ).join("\n\n")}\n`;
}

/** A document of `BLOCKS` blocks in which each block at an index of `at` is a heading of
 *  `words`, and every other block is the paragraph of its own index. */
function headingsAt(at: readonly number[], words: string): string {
  return `${Array.from({ length: BLOCKS }, (_, index) =>
    at.includes(index) ? `## ${words}` : paragraph(index)
  ).join("\n\n")}\n`;
}

/** What one look at the build found: how many blocks the editor's root held, and whether the
 *  reader could see it. */
interface Look {
  readonly blocks: number;
  readonly shown: boolean;
}

/**
 * Reads how far the build has got, once per task, for as long as the build runs, and calls `act`
 * the first time it finds the editor holding part of the document and not all of it - which is a
 * batch that has landed while others have not, the only moment an edit can cross a build.
 *
 * The watcher is a real `setTimeout(0)` chain, not a fake clock: it waits for nothing, it reads
 * the editor once per task, and what it watches for is the build's own yield between batches,
 * which a fake clock would drive rather than observe.
 */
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

/** A second client's copy of `ydoc`, for an edit made while the editor is being built. */
function peerOf(ydoc: Y.Doc): Y.Doc {
  const peer = new Y.Doc();
  Y.applyUpdate(peer, Y.encodeStateAsUpdate(ydoc));
  return peer;
}

/** Sends everything `peer` has that `ydoc` has not, as a collaborator's socket does. */
function sendToTheEditor(peer: Y.Doc, ydoc: Y.Doc): void {
  Y.applyUpdate(ydoc, Y.encodeStateAsUpdate(peer, Y.encodeStateVector(ydoc)));
}

/** A paragraph block, as a collaborator's client builds one. */
function paragraphBlock(id: string, text: string): Y.XmlElement {
  const block = new Y.XmlElement("paragraph");
  block.setAttribute("blockId", id);
  const content = new Y.XmlText();
  content.insert(0, text);
  block.insert(0, [content]);
  return block;
}

/** A heading block, as a collaborator's client builds one: with no `id`, which Milkdown's
 *  `syncHeadingIdPlugin` gives it once it is in the editor. */
function headingBlock(id: string, text: string): Y.XmlElement {
  const block = new Y.XmlElement("heading");
  block.setAttribute("blockId", id);
  // A number, as the schema's `level` is and as y-prosemirror writes it from a heading node; Yjs
  // types an element's attributes as strings unless told otherwise.
  (block as Y.XmlElement<Record<string, string | number>>).setAttribute("level", 2);
  const content = new Y.XmlText();
  content.insert(0, text);
  block.insert(0, [content]);
  return block;
}

/** A block of a kind the schema has no node for, as a client of a newer schema writes one:
 *  `createNodeFromYElement` refuses it, and deletes it from the Yjs document as it refuses. */
function refusedBlock(id: string): Y.XmlElement {
  const block = new Y.XmlElement("quokka_block");
  block.setAttribute("blockId", id);
  const content = new Y.XmlText();
  content.insert(0, "Quokka.");
  block.insert(0, [content]);
  return block;
}

/** The `Y.XmlText` at `path` under `block`: what another person types into, inside the blocks a
 *  nested block is made of. */
function textAt(block: Y.XmlElement, path: readonly number[]): Y.XmlText {
  let at: Y.XmlElement | Y.XmlText | undefined = block;
  for (const step of path) {
    if (!(at instanceof Y.XmlElement)) throw new Error(`no element at ${path.join(".")}`);
    at = at.get(step) as Y.XmlElement | Y.XmlText | undefined;
  }
  if (!(at instanceof Y.XmlText)) throw new Error(`no text at ${path.join(".")}`);
  return at;
}

/** Where the editor's top-level block `index` starts. */
function startOf(doc: ProseMirrorNode, index: number): number {
  return doc.resolve(0).posAtIndex(index);
}

/** Puts the caret `offset` characters into the editor's top-level block `index`. */
function caretIn(view: EditorView, index: number, offset: number): void {
  const at = startOf(view.state.doc, index) + 1 + offset;
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at)));
}

/** The shape `node` holds, as Yjs holds it: each element's own name around the names of its
 *  children, with the text at the leaves. A block another person edits inside has to come out
 *  of the build the one block it went in as, and its text alone cannot say so - a list item
 *  split into three list items spells the same characters as the one item does. */
function shapeOf(node: Y.XmlFragment | Y.XmlText | Y.XmlHook): string {
  if (node instanceof Y.XmlText) return JSON.stringify(textOf(node));
  // A `Y.XmlElement` is a `Y.XmlFragment`, so this arm is first.
  if (node instanceof Y.XmlElement) {
    return `${node.nodeName}(${node.toArray().map(shapeOf).join(", ")})`;
  }
  return node instanceof Y.XmlFragment ? node.toArray().map(shapeOf).join(", ") : "";
}

/** The text of the Yjs document's top-level block `index`, which is what a reader's edit has to
 *  reach: read off the fragment itself, so nothing of the editor's own state is in the answer. */
function blockText(fragment: Y.XmlFragment, index: number): string {
  const block = fragment.get(index);
  return block === undefined ? "" : textOf(block);
}

/** Every top-level block of the Yjs document, by the id it carries and the text it holds: what
 *  a build of a document nobody is editing has to leave exactly as it found it. */
function everyBlock(fragment: Y.XmlFragment): string[] {
  return fragment
    .toArray()
    .map(
      (block, index) =>
        `${block instanceof Y.XmlElement ? (block.getAttribute("blockId") ?? "-") : "-"}:` +
        blockText(fragment, index)
    );
}

/** A node of the ProseMirror JSON `yXmlFragmentToProsemirrorJSON` answers for a fragment. */
interface WrittenNode {
  attrs?: Record<string, unknown>;
  content?: WrittenNode[];
  marks?: { attrs?: Record<string, unknown>; type: string }[];
  text?: string;
  type: string;
}

/** One top-level block of the Yjs document: its `blockId`, the text it holds, and the record
 *  marks on that text, each by its type and its `id`. */
interface WrittenBlock {
  readonly blockId: string;
  readonly marks: string[];
  readonly text: string;
}

/** Every top-level block of the Yjs document as the next client to open it reads one: through
 *  y-prosemirror's own public reader of a fragment (`yXmlFragmentToProsemirrorJSON`, which
 *  packages/envoy/internal/dispatch/pmdoc/gen/decode.ts reads a document with), so what a row
 *  reads is what the document holds and not what the editor happens to show. The ids and the
 *  marks of the blocks the build has not drawn yet are in the answer too: they stand in the Yjs
 *  document from the first batch. */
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

/** What the build left behind, for a row to read. */
interface Built {
  readonly batches: Batch[];
  readonly blocks: number;
  readonly displayWhenHandled: string;
  readonly displayWhenRevealed: string;
  /** The Yjs document's own blocks as the build found them, and as it left them. */
  readonly documentAfter: string[];
  readonly documentBefore: string[];
  readonly looks: Look[];
  readonly markdown: string;
  readonly text: string;
  readonly writePath: string | undefined;
}

/** What a row is handed the first time it finds the build partway through. */
interface MidBuild {
  readonly fragment: Y.XmlFragment;
  readonly root: HTMLElement;
  readonly view: EditorView;
  readonly ydoc: Y.Doc;
}

/** The other moments of a build a row acts in, each a task of the build's own. */
interface Hooks {
  /** Once the binding has adopted the batches' mapping and the handle is in hand: the reader's
   *  next keystroke, which is what carries whatever the build left in the editor into the Yjs
   *  document. */
  readonly afterwards?: (what: MidBuild) => void;
  /** With the build held after its first batch (`betweenBatches`): the editor holds that
   *  batch's blocks and no more, and the build places no other batch until this has run. */
  readonly heldAfterTheFirstBatch?: (what: MidBuild) => void;
  /** In the task between the last batch and the binding's adoption - the build's own
   *  `await endOfTask()` before it adopts. A socket message lands there like any other. */
  readonly inTheGap?: (what: MidBuild) => void;
  /** The Yjs document as the build finds it, before any batch: a row whose document holds
   *  something no markdown spells - one id on two blocks, as a peer's split leaves one - writes
   *  it onto the fragment here. */
  readonly seed?: (fragment: Y.XmlFragment) => void;
}

/**
 * Builds the editor over a Y.Doc holding `markdown`, with `act` run the first time the build is
 * found partway through and `hooks` run at the moments they name, and answers what the build
 * left behind.
 */
async function build(
  markdown: string,
  act: (what: MidBuild) => void = () => {},
  hooks: Hooks = {}
): Promise<Built> {
  const { parseMarkdown } = await createHeadlessProof({});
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
      // Held only for a row that acts there: in a task of its own after the first batch, and the
      // build goes on once the row has acted. Every other row leaves the build its own hand-back.
      betweenBatches:
        held === undefined
          ? undefined
          : async (batchesDone) => {
              await endOfTask();
              if (batchesDone !== 1) return;
              if (view === undefined) throw new Error("the build never handed its view over");
              held({ fragment, root, view, ydoc });
            },
      heatMapMode: "hidden",
      onBatch: (ids) => {
        const before = blocksBuilt(root);
        return () => {
          batches.push({ after: blocksBuilt(root), before, ids });
          // The last batch: the editor holds every block the fragment has, so what the build
          // does next is the `await endOfTask()` it adopts after. A real 0 ms timer, as the
          // watcher above is and for the same reason: what this rides on is the order the
          // browsing context's own queue serves two tasks in - this one was set first, so it
          // runs in the gap, before the build's own continuation - which a fake clock would
          // drive rather than observe. It waits for nothing.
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

/** Every look that found the editor holding part of the document and not all of it. */
function partway(built: Built): Look[] {
  return built.looks.filter((look) => look.blocks > 0 && look.blocks < BLOCKS);
}

/** A document of twelve paragraphs: four more than the first batch's eight
 *  (`FIRST_BATCH_BLOCKS`, src/progressive-build.ts), so a row held after that batch has blocks
 *  the build has not drawn. */
const UNDRAWN_DOCUMENT_BLOCKS = 12;

/** The paragraph those rows take an id from: the tenth, which the first batch does not draw. */
const UNDRAWN_PARAGRAPH = 9;

/** The blocks the first batch draws (`FIRST_BATCH_BLOCKS`, src/progressive-build.ts). */
const FIRST_BATCH = 8;

/** The comment the mark rows seed, and its mark as `writtenBlocks` names it. */
const COMMENT = "comment-1";
const COMMENT_MARK = `proofComment#${COMMENT}`;

/** The words of the tenth paragraph a comment covers. */
const MARKED_WORDS = "of the ledger";

/** Puts the comment's mark on `words` of the Yjs document's top-level paragraph `index`, as a
 *  comment written before the document was opened stands there. */
function markWords(fragment: Y.XmlFragment, index: number, words: string): void {
  const block = fragment.get(index);
  if (!(block instanceof Y.XmlElement)) throw new Error(`no paragraph at ${index}`);
  const text = textAt(block, [0]);
  const at = paragraph(index).indexOf(words);
  if (at < 0) throw new Error(`the paragraph ${index} does not hold ${words}`);
  text.format(at, words.length, { proofComment: { by: "alice", id: COMMENT } });
}

/** The text the comment's mark covers in each top-level block of `doc` that it covers. */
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

/** The two ways the same blocks reach the editor. The clipboard's HTML is the reader's own
 *  paste, whose ids the block-id plugin also decides on the HTML; the local insert, which no
 *  clipboard prop sees, is the form that rests on the plugin's read of the undrawn blocks
 *  alone. */
const PASTE_FORMS = ["the clipboard's HTML", "a local insert"] as const;

/** The id the Yjs document's top-level block `index` carries. */
function idOfBlock(fragment: Y.XmlFragment, index: number): string {
  const block = fragment.get(index);
  const id = block instanceof Y.XmlElement ? block.getAttribute("blockId") : undefined;
  if (typeof id !== "string" || id === "") throw new Error(`the block ${index} carries no id`);
  return id;
}

/** Puts `nodes` into the editor over what the row selected, as `form` says: the clipboard's
 *  HTML of a closed slice of them, which `data-pm-slice="0 0 []"` has the paste insert as blocks
 *  rather than as the text of one, or a local insert of the nodes themselves. */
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

/** The text of every block of `written` holding `id`: a row reads it to hold an id to the one
 *  block that keeps it. */
function holdersOf(written: readonly WrittenBlock[], id: string): string[] {
  return written.filter((block) => block.blockId === id).map((block) => block.text);
}

/**
 * Builds the twelve-paragraph document with the build held after its first batch, runs `act`
 * there with the id of the tenth paragraph - a block the build has not drawn - and answers that
 * id and the Yjs document's blocks read at once, in the held task, before any other batch lands.
 * A row whose document holds one id on two blocks writes that with `seed`.
 */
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
    // The build was in batches: at least one look found the editor holding some of the document
    // and not all of it, which a build done in one task never shows.
    expect(partway(built).length).toBeGreaterThan(0);
    expect(built.text).toContain(paragraph(0));
    expect(built.text).toContain(paragraph(BLOCKS - 1));
  });

  // The last batch, the binding's adoption and the host's continuation (which runs when
  // `createProofEditor` resolves) are three tasks, so the look between them runs twice with the
  // whole document built and the editor not yet handed over: once while the adoption is still
  // owed, and once before the handle resolves. Made in one task, the three hold the thread for
  // 1,370 ms on a phone at 4x CPU throttling - a freeze a reader sees.
  test("ends in three tasks: the last batch, the binding's adoption and the host's continuation", async () => {
    const built = await build(paragraphs(BLOCKS));

    expect(built.blocks).toBe(BLOCKS);
    expect(
      built.looks.filter((look) => look.blocks === BLOCKS).length,
      "the whole document was built, the binding adopted it and the handle was answered in one " +
        "task: nothing else could run between them, which is the freeze this build exists to end"
    ).toBeGreaterThanOrEqual(2);
  });

  // The root is hidden until the first batch and shown in the task it lands in, so what a reader
  // has from then on is the editor's own blocks, growing. A root shown only once the last batch
  // lands keeps the reader waiting eight to thirteen seconds for a document whose first batch is
  // ready in half of one.
  test("shows the reader the editor with part of the document in it", async () => {
    const built = await build(paragraphs(BLOCKS));

    // A build of one batch has no look partway through it, and would pass the check below on no
    // look at all.
    expect(partway(built).length, "the whole document was built in one batch").toBeGreaterThan(0);
    expect(
      partway(built).filter((look) => !look.shown),
      "the editor was built out of sight again: the reader waits for the last batch to see any " +
        "of it"
    ).toEqual([]);
    expect(built.displayWhenHandled).toBe("");
    expect(built.displayWhenRevealed).toBe("");
    // And the root says those blocks take edits that reach the Yjs document, which is how a test
    // or a measurement tells when the editor's first block is usable.
    expect(built.writePath).toBe("live");
  });

  test("hands the host each batch's blocks, before and after they are in the editor", async () => {
    const built = await build(paragraphs(BLOCKS));

    expect(built.batches.length).toBeGreaterThan(1);
    expect(built.batches[0]?.ids.length).toBe(8);
    // Every block of the document, once, in document order: what the host takes its own draw of
    // off the page as each batch lands.
    expect(built.batches.flatMap((batch) => batch.ids).length).toBe(BLOCKS);
    expect(new Set(built.batches.flatMap((batch) => batch.ids)).size).toBe(BLOCKS);
    // Each batch's blocks were in the editor between the call and what it answered, and nothing
    // of the batch was in it before.
    let standing = 0;
    for (const batch of built.batches) {
      expect({ after: batch.after, before: batch.before }).toEqual({
        after: standing + batch.ids.length,
        before: standing,
      });
      standing = batch.after;
    }
  });

  // Nobody edited this document, so the build has to leave it block for block as it found it.
  // Milkdown's `syncHeadingIdPlugin` dispatches an `id` for each heading a batch brought, inside
  // the very `view.dispatch` that batch is placed with, and the write path reads that as a
  // reader's edit and writes the editor's blocks through a window as many blocks wide as the
  // frontier says. The frontier moves before that dispatch, so the window is the editor's own
  // run of blocks. A frontier that moved after it would leave the window a batch short of the
  // editor: `updateYFragment` would write the difference into the Yjs document - the batch's
  // blocks a second time - and then, a batch later, with the frontier counting that batch
  // twice, delete blocks the batches had still to reach. The reader would be left with a
  // document missing blocks of its own, and blocks under ids nothing had indexed.
  test("leaves the Yjs document's blocks as it found them, under the ids it was given", async () => {
    const built = await build(sections(BLOCKS / 2));

    expect(built.documentBefore.length).toBe(BLOCKS);
    expect(built.documentAfter).toEqual(built.documentBefore);
    expect(built.blocks).toBe(BLOCKS);
    expect(partway(built).length).toBeGreaterThan(0);
  });

  // What a reader's copy of a block means while the build runs: the blocks the batches have not
  // drawn stand in the Yjs document and not in the editor, so a block pasted under the id of one
  // of them is a second holder of that id for the server, which the browser is the one to repair
  // ("A browser repairs the repeats of its own edits before it sends them", the spec's R1). The
  // block-id plugin reads those blocks through `undrawnOf` (src/progressive-build.ts) for the ids
  // the transaction wrote, and counts an id one of them holds as held outside the edit, so every
  // copy of it in the edit takes a fresh id. Each row reads the Yjs document at once, in the held
  // task, which is what the server would be sent.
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
          // One id on two blocks, as a peer's split leaves one: the second paragraph, which the
          // first batch draws, and the tenth, which it does not.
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

  // What a copy of a comment's words means while the build runs: the comment's mark stays on the
  // text that held it, and a copy pasted elsewhere loses it while the mark still covers other
  // text (dispatch://INFRA-7439 R3) - which, while the build runs, includes the text of the
  // blocks the batches have not drawn, which stand in the Yjs document and not in the editor. The
  // copied-mark plugin reads them through `undrawnOf` (src/progressive-build.ts), so the paste the
  // build writes to the Yjs document in the same dispatch carries no copy of the mark.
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
    // The comment runs from the end of the eighth paragraph, the last the first batch draws,
    // across to the start of the ninth, which it does not.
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

// The two phases available to a host whose document is still arriving: the editor is constructed
// with nothing of the document in it, and the binding builds the document into it (`src/lib.ts`).
// A host whose document arrives over a socket can construct as the socket is admitted and bind
// when the room's answer has been applied, so what the construction must never do is put an empty
// editor on the screen before the first batch lands.
describe("an editor constructed before its document arrives", () => {
  /** The editor built over a Y.Doc holding `markdown`, with nothing bound to it yet, in `into`
   *  where it is given and in a fresh element of the page where it is not; its view comes from
   *  `beforeBuild`, which the construction calls over the empty document. */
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

      // Built and standing: the root is the editor's own, and nothing of the document is in
      // it, on the screen, or writable through it.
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

  // A read-only admission lands before the sync that binds, so the access it decides for is
  // one the editor has already been built with (`ProofDocument`'s `onAdmission`).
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

  // A host that holds the editor's own edits by a plugin - a row of an issue's outline does, in
  // Dispatch - can put it on the construction's view before the binding, so the plugin stands
  // from the first batch. Milkdown's collab service draws the view's plugins from its own
  // context as the binding connects, and the binding carries the host's into that context
  // first: a plugin left out of it would go with the adoption, and the editor would take the
  // edits it refuses from then on.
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

  // A construction the host never binds - a page left, a socket the server refused - is torn
  // down as it stands, and the root it was built in is the host's again, for the editor it
  // builds there next.
  test("gives the root back when it is destroyed unbound", async () => {
    await withDomWindow(async (window) => {
      const { construction, root } = await construct(window, paragraphs(8));

      void construction.destroy();
      expect(root.style.display).toBe("");
      expect(blocksBuilt(root)).toBe(0);
      await construction.destroy();
    });
  });

  // The construction's `setAccess` is the handle's, which does nothing once the view is gone: an
  // admission that lands after the host let the construction go finds nothing to change.
  test("takes an access set after it was destroyed without throwing", async () => {
    await withDomWindow(async (window) => {
      const { construction } = await construct(window, paragraphs(8));

      await construction.destroy();
      expect(() => construction.setAccess("read")).not.toThrow();
    });
  });

  // A host's effect that re-runs while a construction is still standing hands the same element
  // to a second construction, which finds it hidden: the first hid it, and nothing but this
  // module writes that root's `display`. An editor that remembered the value it found would
  // remember `none`, and its `reveal` would put the root back to hidden: a version deep link
  // would draw its quote into an editor the reader cannot see, and no host can prevent it, since
  // tearing a construction down is itself a promise away.
  test("is shown when it was built into a root a construction before it had hidden", async () => {
    await withDomWindow(async (window) => {
      const first = await construct(window, paragraphs(8));
      // The second construction, in the same root, while the first still stands there hidden.
      // Its document holds no blocks - a past version's editor, which is drawn with
      // `setMarkdown` after the binding - so showing the root is `reveal`'s alone.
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

  // The same re-run, the other way round: the host can tear the first construction down only
  // once it holds it, a promise after the construction began, and by then the second may have
  // taken the root and bound, its first batch marking the root live. The root is the second
  // editor's then, and the first one's teardown leaves it as the second's build set it.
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

  // The same re-run, with the first construction's batches landing before its host tears it
  // down: the second has taken the root and hidden it by then, so the root is the second
  // editor's, and the first one's batches leave it hidden and unmarked, for the second's own
  // build to show and mark live.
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
    // Every other block of the document is as it was: the window the edit is written through
    // reaches the built blocks and no further.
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
      // Enter in the middle of the first block: two blocks where there was one.
      caretIn(view, 0, "Paragraph 0".length);
      view.dispatch(view.state.tr.split(view.state.selection.head));
      afterSplit = everyBlockText(fragment).slice(0, 3);
      // Backspace at the start of the second half joins it back onto the first.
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
      // The reader selects from inside the first block to inside the third and pastes three
      // blocks over them, which is a delete and an insert across the built run at once.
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

  // Dispatch's pending store keeps a local write of y-prosemirror's origin only when it carries
  // the `addToHistory` meta, and y-prosemirror's undo manager skips one whose meta is false. The
  // binding's typed path sets that meta from the editor's transaction, and the write path the
  // build runs before the binding sets it the same way.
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
      // The reader writes on without looking, and their word lands where their cursor was
      // rather than at the top of the block another person has just rewritten.
      view.dispatch(view.state.tr.insertText("!"));
      inside = blockText(ydoc.getXmlFragment("prosemirror"), 1);
    });

    // The caret stayed on the reader's own words, which another person's ten characters have
    // pushed along: it is where "Paragraph 1" ends, not where it ended before they wrote.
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

  // The loop ends when the frontier reaches the fragment's length, and the adoption is a task
  // of its own after it. A block another person appends in that gap - a peer pressing Enter at
  // the end of the document - reaches `restructure` at the frontier, which leaves it to the
  // batch that reaches it, and the adoption's task draws it as a batch of its own before it
  // adopts. With no batch drawn there, the editor would never hold the block, and the binding's
  // first write of the editor's document over the fragment would delete it from the Yjs
  // document.
  test("keeps a block they append in the gap between the last batch and the adoption", async () => {
    let afterwards: string[] = [];
    const built = await build(paragraphs(BLOCKS), () => {}, {
      afterwards: ({ fragment, view }) => {
        // The reader's next keystroke, which is what carries the editor's own document into
        // the Yjs document through the binding that has just adopted it.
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

  // A block the schema has no node for costs nothing but itself. `createNodeFromYElement`
  // deletes such a block from the Yjs document as it refuses it, inside a transaction of
  // y-prosemirror's own origin that never comes back to the observer here, so what the
  // conversion made - not what the batch or the insert held - is what the frontier moves by:
  // counting the refused block would leave the window one block wider than the editor, and the
  // first block the batches have not reached would be read and then deleted from the Yjs
  // document.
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
          // The reader's next keystroke, which carries the editor's own document into the Yjs
          // document through the binding that has just adopted it.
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

  // The same refusal with more of their delta behind it: one transaction of theirs puts the
  // refused block inside the built run, a paragraph of their own further down, and takes a
  // block out after that. The refusal leaves the fragment one block shorter than the insert
  // held, so a cursor that moved by what the insert held rather than by what the conversion
  // made reads every op after it one index high: their paragraph goes into the editor a block
  // late and their delete takes the block after the one they removed, and the binding's first
  // write after the adoption carries that order into the Yjs document.
  test("reads the ops after a refused one of theirs at the indices the fragment holds", async () => {
    let afterwards: string[] = [];
    const built = await build(
      paragraphs(BLOCKS),
      ({ ydoc }) => {
        const peer = peerOf(ydoc);
        const theirs = peer.getXmlFragment("prosemirror");
        // One transaction, so one delta: a retain, the refused insert, their own insert, and
        // their delete, every one of them inside the run the first batch has built.
        peer.transact(() => {
          theirs.insert(1, [refusedBlock("refused-while-building")]);
          theirs.insert(4, [paragraphBlock("written-while-building", "Otter.")]);
          theirs.delete(6, 1);
        });
        sendToTheEditor(peer, ydoc);
      },
      {
        afterwards: ({ fragment, view }) => {
          // The reader's next keystroke, which carries the editor's own document into the Yjs
          // document through the binding that has just adopted it.
          caretIn(view, 0, 0);
          view.dispatch(view.state.tr.insertText("!"));
          afterwards = everyBlockText(fragment);
        },
      }
    );

    // Their paragraph stands where the fragment holds it, between the second and the third of
    // the document's own, and the block their delete took is the one they deleted.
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

  // The same refusal reached through `redraw`: their edit makes a block the batches have
  // already built one the schema cannot hold, so the whole block is refused and deleted from
  // the Yjs document. `redraw` takes the block out of the editor, and the frontier down by one
  // with it. An editor that kept the block, and a frontier still counting it, would leave the
  // window one block wider than the editor for every block after it.
  test("takes a built block out of the editor when their edit makes the schema refuse it", async () => {
    let afterwards: string[] = [];
    const built = await build(
      paragraphs(BLOCKS),
      ({ ydoc }) => {
        const peer = peerOf(ydoc);
        const first = peer.getXmlFragment("prosemirror").get(0) as Y.XmlElement;
        // A paragraph inside a paragraph: content the block's own node type does not allow, so
        // `createNodeFromYElement` refuses the block whole.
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

  // Milkdown's `syncHeadingIdPlugin` gives a heading its `id` in a dispatch of its own, inside
  // the dispatch that puts their change in the editor and before the frontier has moved to match
  // it. That dispatch is the editor's own, not the reader's edit, and the next diff of the
  // editor's blocks against the fragment carries it. Read as the reader's edit, it would write
  // the editor's blocks through a window as wide as the stale frontier: a heading they added
  // would put a paragraph into the Yjs document twice, a heading they removed would take out a
  // paragraph the batches had still to reach, and a paragraph they made a heading would go back
  // in beside the heading.

  /** The top-level block texts of the Yjs document once the build is done, read before anything
   *  else writes to it, and the room's - the peer's copy - after `change` was made on that copy
   *  with the build held after its first batch, and sent to the editor there. */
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

  // Two headings of the same words: the second's `id` is the first's with a count after it, so
  // removing the first gives the second a new one.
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
        // One transaction, as a client that changes a block's type writes it: the paragraph
        // out, and a heading of its words in at its index.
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

// A block whose own content is blocks - a list item, a quote, a table cell, a typed block
// holding paragraphs - differs from its drawn copy at a position inside one of its own
// children. `redraw` puts the smallest range that differs in as an open `Slice` of the drawn
// block, which carries the depths it is open to, so the range goes in as the characters it is.
// Cut out with `Fragment.cut`, which keeps every ancestor of a cut that ends inside a child, the
// same range would be `list_item(paragraph("X"))` put at a position inside the reader's own
// paragraph, which ProseMirror fits by splitting the paragraph and the item around it: one list
// item would become three, all three under the one `blockId`, and the binding's first write
// after the adoption would carry that into the Yjs document.
describe("another person's edit inside a nested block", () => {
  /** The Yjs shape of the document's first block, after another person typed `X` two characters
   *  into the text at `path` inside it while the batches ran, and the reader typed a character
   *  of their own once the binding had adopted - the keystroke that carries whatever the build
   *  left in the editor into the Yjs document. */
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
