/**
 * Three relative positions y-prosemirror takes of the reader's selection equal the ones upstream's
 * walk over the binding's mapping gives, as the root `package.json` patches the package
 * (`patches/y-prosemirror@1.3.7.patch`, listed in `docs/upstream.md`).
 *
 * The undo plugin's `apply` takes the selection of each transaction's old state (`prevSel`), which
 * the undo stacks keep as the caret an Undo or a Redo puts back; the binding takes the selection as
 * each Yjs transaction begins (`beforeTransactionSelection`), which `_typeChanged` puts back after
 * the change; and the cursor plugin takes it on each view update and publishes it to the other
 * readers. The binding's fourth walk, in `_prosemirrorChanged` over the document it has just
 * written, has no probe of its own: the host row's restored selection is what a reader sees of it.
 *
 * The patch gives those walks the document the binding knows its mapping to hold (`_mappedDoc`,
 * read through `_mappedDocNow`), so each walk starts at the block that holds its position rather
 * than at the first block. The position may come from another document: in the dispatch of
 * `_typeChanged`, the mapping holds the new nodes while the old state's selection is in the
 * document before them; after a transaction appended to that dispatch, which the binding does not
 * write to Yjs, the view's own document is not the one the mapping holds; and a transaction a
 * plugin view starts inside the dispatch changes the fragment at once, while its observers redraw
 * the editor later. A listener registered before the binding's own, on `beforeAllTransactions` or
 * on `beforeTransaction`, writes into a transaction whose start the binding has not yet heard. And
 * the binding's own checks hold: a replace that has to fit another reader's block into the schema
 * dispatches other nodes than the mapping holds, and the binding's write into a Yjs transaction a
 * host has open may be followed by more of the host's changes, which an observer that runs before
 * the binding's reads once that transaction has ended. Yjs also starts a formatting-cleanup
 * transaction after a remote change to marked text. When that cleanup changes nothing, the
 * document is kept, so the next change's walk still starts at the block that holds the caret.
 * A transaction appended to a local edit takes no walk: the patch's undo hunk keeps the caret its
 * root saved, and the undo plugin's probe holds it to the old state's.
 *
 * Each row runs Dispatch's own editor (`createProofEditor`, with shared Undo and a cursor plugin)
 * in happy-dom, beside the room's other copy of the document, whose changes reach the reader at
 * once. Probes beside the three readers compare each value they take, at the moment they take it,
 * with upstream's walk over the same mapping: `getRelativeSelection` and
 * `absolutePositionToRelativePosition` given no document. Each row also records the reader's
 * selection after each step, as the restores leave it, and holds it to `UPSTREAM`; before each
 * Undo and Redo the row moves the caret, so a restore that did not happen shows.
 */

import { expect, test } from "bun:test";
import type { Node as ProseMirrorNode, ResolvedPos } from "@milkdown/kit/prose/model";
import { AllSelection, Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import {
  absolutePositionToRelativePosition,
  getRelativeSelection,
  type ProsemirrorBinding,
  prosemirrorToYXmlFragment,
  yCursorPluginKey,
  ySyncPluginKey,
  yUndoPluginKey,
} from "y-prosemirror";
import { Awareness } from "y-protocols/awareness";
import * as Y from "yjs";
import { createHeadlessProof } from "../src/lib-headless.js";
import { EditorUndoManager } from "../src/shared-undo";
import { pressKey, typeText, withMarksEditor } from "./marks-editor";
import { placeCaret } from "./paste";

/** Four top-level blocks, the third a list nested two deep. */
const DOCUMENT = [
  "Opening paragraph before the rest.",
  "",
  "Second paragraph.",
  "",
  "- First item",
  "- Second item",
  "  - Nested item where a caret stands deep",
  "",
  "Closing paragraph where the caret stays put.",
  "",
].join("\n");

const OPENING = "Opening paragraph";
const SECOND = "Second paragraph";
const NESTED = "Nested item";
const CLOSING = "Closing paragraph";

/** A first block of another size than the document's own, which a row writes in its place. */
const REPLACEMENT = "A first block of another size.";

/** The origin of the updates between the reader's document and the room's other copy. */
const RELAY = "relay";

/** The reader's editor and awareness, and the room's other copy of the document. */
interface Reader {
  awareness: Awareness;
  doc: Y.Doc;
  /** The other copy's fragment: each change to it reaches the reader's document at once. */
  peer: Y.XmlFragment;
  view: EditorView;
}

/** A selection as a walk takes it: its type, and each end as a Yjs relative position. */
interface Taken {
  type: string;
  anchor: Y.RelativePosition;
  head: Y.RelativePosition;
}

/** The three readers of the selection whose values the probes compare. */
type Taker = "the undo plugin" | "the binding" | "the cursor plugin";

/** What the probes saw in one row. */
interface Watch {
  /** Each value a reader took that differs from upstream's walk, and where. */
  differences: string[];
  /** How many values the probes compared, by the reader that took them. */
  compared: Record<Taker, number>;
}

/** Opens the reader's editor on `DOCUMENT` and runs `run` against it. */
async function withReader(run: (reader: Reader) => void): Promise<void> {
  const { parseMarkdown } = await createHeadlessProof();
  const peerDoc = new Y.Doc();
  prosemirrorToYXmlFragment(parseMarkdown(DOCUMENT), peerDoc.getXmlFragment("prosemirror"));
  const doc = new Y.Doc();
  Y.applyUpdate(doc, Y.encodeStateAsUpdate(peerDoc), RELAY);
  const relayTo =
    (to: Y.Doc) =>
    (update: Uint8Array, origin: unknown): void => {
      if (origin !== RELAY) Y.applyUpdate(to, update, RELAY);
    };
  doc.on("update", relayTo(peerDoc));
  peerDoc.on("update", relayTo(doc));
  const awareness = new Awareness(doc);
  try {
    await withMarksEditor(
      doc,
      async ({ view }) => {
        for (let frame = 0; yCursorPluginKey.get(view.state) === undefined; frame += 1) {
          if (frame > 120) throw new Error("the cursor plugin was not installed");
          const { promise, resolve } = Promise.withResolvers<void>();
          window.requestAnimationFrame(() => resolve());
          await promise;
        }
        run({ awareness, doc, peer: peerDoc.getXmlFragment("prosemirror"), view });
      },
      { access: "edit", awareness, undo: "shared", user: { color: "#0369a1", name: "reader" } }
    );
  } finally {
    doc.destroy();
    peerDoc.destroy();
  }
}

/** `taken` as JSON, the form two takes are compared in. */
function json(taken: Taken): string {
  return JSON.stringify({
    anchor: Y.relativePositionToJSON(taken.anchor),
    head: Y.relativePositionToJSON(taken.head),
    type: taken.type,
  });
}

/** What kind of transaction `tr` is, for a difference's message. */
function kind(tr: Transaction): string {
  if (tr.getMeta("appendedTransaction") !== undefined) return "an appended transaction";
  if (tr.getMeta(ySyncPluginKey)?.isChangeOrigin) return "a transaction marked isChangeOrigin";
  return "a transaction";
}

/**
 * Puts the probes on `reader`'s editor, with `scenario`'s plugins after every other: one right
 * after the undo plugin, whose state is computed right after its `apply`; one listener on each side
 * of the binding's `beforeAllTransactions`; and a plugin view right after the cursor plugin's. The
 * reconfigure registers the binding's listeners on the document again, after any a row registered
 * before this call.
 */
function watch(reader: Reader, scenario: Plugin[] = []): Watch {
  const { awareness, doc, view } = reader;
  const binding = ySyncPluginKey.getState(view.state)?.binding as ProsemirrorBinding;
  const seen: Watch = {
    compared: { "the binding": 0, "the cursor plugin": 0, "the undo plugin": 0 },
    differences: [],
  };
  const compare = (taker: Taker, where: string, taken: string, upstream: string): void => {
    seen.compared[taker] += 1;
    if (taken !== upstream) seen.differences.push(`${where}: ${taken}, upstream ${upstream}`);
  };
  const undoProbe = new Plugin({
    key: new PluginKey("walkEquivalenceUndo"),
    state: {
      init: () => null,
      apply(tr, _value, oldState, state) {
        const taken: Taken | null | undefined = yUndoPluginKey.getState(state)?.prevSel;
        if (taken == null) return null;
        const root: Transaction | undefined = tr.getMeta("appendedTransaction");
        const kept = root !== undefined && !root.getMeta(ySyncPluginKey)?.isChangeOrigin;
        const before: Taken | null | undefined = yUndoPluginKey.getState(oldState)?.prevSel;
        const upstream = kept
          ? json(before as Taken)
          : json(getRelativeSelection(binding, oldState));
        compare("the undo plugin", `prevSel for ${kind(tr)}`, json(taken), upstream);
        return null;
      },
    },
  });
  const cursorProbe = new Plugin({
    key: new PluginKey("walkEquivalenceCursor"),
    view: () => ({
      update: (updated) => {
        const cursor = awareness.getLocalState()?.cursor;
        if (!updated.hasFocus() || cursor == null) return;
        const { selection } = updated.state;
        for (const end of ["anchor", "head"] as const) {
          const upstream = absolutePositionToRelativePosition(
            selection[end],
            binding.type,
            binding.mapping
          );
          compare(
            "the cursor plugin",
            `the cursor's ${end}`,
            JSON.stringify(Y.relativePositionToJSON(cursor[end])),
            JSON.stringify(Y.relativePositionToJSON(upstream))
          );
        }
      },
    }),
  });
  // Whether the binding takes the selection at this `beforeAllTransactions`: it keeps one a
  // restore left it, as upstream's does.
  let takes = false;
  doc.on("beforeAllTransactions", () => {
    takes = binding.beforeTransactionSelection === null;
  });
  const plugins = [...view.state.plugins];
  plugins.splice(
    plugins.findIndex((plugin) => plugin.spec.key === yUndoPluginKey) + 1,
    0,
    undoProbe
  );
  plugins.splice(
    plugins.findIndex((plugin) => plugin.spec.key === yCursorPluginKey) + 1,
    0,
    cursorProbe
  );
  // The plugin views are made again, and the binding's listeners registered again after the one
  // above.
  view.updateState(view.state.reconfigure({ plugins: [...plugins, ...scenario] }));
  doc.on("beforeAllTransactions", () => {
    const taken = binding.beforeTransactionSelection;
    if (!takes || taken === null || binding.prosemirrorView == null) return;
    const upstream = json(getRelativeSelection(binding, view.state));
    compare("the binding", "the selection as a Yjs transaction begins", json(taken), upstream);
  });
  view.dom.focus();
  return seen;
}

/** The index of the top-level block whose text holds `text`. */
function blockIndex(doc: ProseMirrorNode, text: string): number {
  for (let index = 0; index < doc.childCount; index += 1) {
    if (doc.child(index).textContent.includes(text)) return index;
  }
  throw new Error(`no top-level block holds ${JSON.stringify(text)}`);
}

/** The position `offset` characters after where `text` starts in the first textblock holding it. */
function at(doc: ProseMirrorNode, text: string, offset: number): number {
  let found: number | undefined;
  doc.descendants((node, pos) => {
    if (found !== undefined) return false;
    if (!node.isTextblock) return true;
    const start = node.textContent.indexOf(text);
    if (start >= 0) found = pos + 1 + start + offset;
    return false;
  });
  if (found === undefined) throw new Error(`no textblock holds ${JSON.stringify(text)}`);
  return found;
}

/** The reader's selection: each end as its textblock's text, its offset there and its position. */
function where(view: EditorView): string {
  const { selection } = view.state;
  if (selection instanceof AllSelection) return `all ${selection.from}-${selection.to}`;
  const end = ($pos: ResolvedPos) =>
    `${JSON.stringify($pos.parent.textContent)}:${$pos.parentOffset}@${$pos.pos}`;
  return selection.empty
    ? end(selection.$head)
    : `${end(selection.$anchor)} to ${end(selection.$head)}`;
}

/** A paragraph as another reader's editor writes one. */
function paragraph(text: string): Y.XmlElement {
  const element = new Y.XmlElement("paragraph");
  element.insert(0, [new Y.XmlText(text)]);
  return element;
}

/** The text of the room's top-level block whose text holds `text`. */
function textOf(fragment: Y.XmlFragment, text: string): Y.XmlText {
  for (const block of fragment.toArray()) {
    const first = block instanceof Y.XmlElement ? block.get(0) : undefined;
    if (first instanceof Y.XmlText && first.toString().includes(text)) return first;
  }
  throw new Error(`no top-level paragraph of the room holds ${JSON.stringify(text)}`);
}

/** The selections each row gave on the patched package with the walk's fast start turned off in
 *  `absolutePositionToRelativePosition`, so that every walk, given a document or not, went from
 *  the first block as upstream's does: recorded from runs of this file, and not on an unpatched
 *  package. */
const UPSTREAM = {
  appended: [
    '"Closing paragraph where the caret stays put.":4@134',
    '"Closing paragraph where the caret stays put.":4@147',
    // The binding takes the caret as the next change begins against the mapping, which does not
    // hold the appended words, and puts it back nine characters further on.
    '"Closing paragraph where the caret stays put.":13@151',
  ],
  "early-all": [
    '"Closing paragraph where the caret stays put.":4@134',
    '"Closing paragraph where the caret stays put.":4@138',
    // The walk over the mapping as the change begins counts the listener's new first block, which
    // nothing maps yet, as no size, so the change puts the caret back 36 characters further on.
    '"Closing paragraph where the caret stays put.":40@174',
  ],
  "early-one": [
    '"Closing paragraph where the caret stays put.":4@134',
    '"Closing paragraph where the caret stays put.":4@138',
    '"Closing paragraph where the caret stays put.":4@142',
  ],
  fitted: [
    '"Closing paragraph where the caret stays put.":4@134',
    // The restore reads the mapping, which holds the item without the list the replace put round
    // it, so it lands two characters early: upstream's answer, kept.
    '"Closing paragraph where the caret stays put.":2@182',
    '"Closing paragraph where the caret stays put.":2@186',
  ],
  formatted: [
    '"Closing paragraph where the caret stays put.":4@134',
    '"Closing paragraph where the caret stays put.":4@146',
    '"Closing paragraph where the caret stays put.":4@150',
  ],
  host: [
    '"Closing paragraph where the caret stays put.":4@134',
    '"Closing paragraph where the caret stays put.":4@139',
  ],
  "host-observer": [
    '"Closing paragraph where the caret stays put.":4@134',
    '"Closing paragraph where the caret stays put.":4@139',
  ],
  local: [
    '"Closing paragraph where the caret stays put.":8@138',
    '"Closing paragraph where the caret stays put.":8@150',
    '"Closing paragraph where the caret stays put.":8@157',
    '"Closing paragraph where the caret stays put.":8@138',
    '"Closing !paragraph where the caret stays put.":9@139',
  ],
  nested: [
    '"Closing paragraph where the caret stays put.":4@134',
    '"Closing paragraph where the caret stays put.":4@134',
  ],
  "nested-quiet": [
    '"Closing paragraph where the caret stays put.":4@134',
    '"Closing paragraph where the caret stays put.":4@134',
  ],
  remote: [
    '"Nested item where a caret stands deep":12@99',
    '"Nested item where a caret stands deep":12@112',
    '"Nested item where a caret stands deep":12@150',
    '"Nested item where a caret stands deep":12@131',
    '"Nested item where a caret stands deep":12@131',
    "all 0-237",
    "all 0-207",
  ],
  undo: [
    '"Second typed paragraph.":12@49',
    '"Second typed paragraph.":12@62',
    '"Closing paragraph where the caret stays put.":4@153',
    // The Undo puts back the caret its step kept, where the typing started.
    '"Second paragraph.":6@56',
    // The Redo keeps the caret it maps.
    '"Closing paragraph where the caret stays put.":1@150',
    // After the Redo, `publishStacks` in `src/shared-undo.ts` clears the caret the popped step
    // left in the binding. So another reader's next change keeps the caret the reader holds, the
    // Redo's mapped caret, and the walks give upstream's answer.
    '"Closing paragraph Later where the caret stays put.":1@150',
    '"Closing paragraph Later where the caret stays put.":2@155',
    // The tracked origin's step kept the caret its dispatch took against the mapping holding the
    // longer first block.
    '"Closing paragraph Later where the caret stays put.":0@149',
  ],
} satisfies Record<string, string[]>;

/** Checks one row: no value that differs from upstream's walk, the selections it gave, and a
 *  probe that compared each reader's values. */
function expectRow(row: keyof typeof UPSTREAM, seen: Watch, selections: string[]): void {
  console.log(`y-walk-equivalence ${row}: ${JSON.stringify(selections)}`);
  expect(
    { differences: seen.differences, selections },
    `${row}: the values that differ from upstream's walk, and the reader's selections`
  ).toEqual({ differences: [], selections: UPSTREAM[row] });
  const idle = Object.entries(seen.compared).filter(([, count]) => count === 0);
  expect(idle, `${row}: the readers whose values no probe compared`).toEqual([]);
}

test("another reader's changes before the caret, a block the schema refuses and Mod+A over a changing end: each walk is upstream's", async () => {
  await withReader((reader) => {
    const { peer, view } = reader;
    const seen = watch(reader);
    placeCaret(view, at(view.state.doc, NESTED, 12));
    const selections = [where(view)];
    // Words into the first block, while the caret stands deep in the list after it.
    textOf(peer, OPENING).insert(0, "Remote words ");
    selections.push(where(view));
    // A whole block put in before the caret's, then the second paragraph taken out.
    peer.insert(1, [paragraph("A whole block another reader put in.")]);
    selections.push(where(view));
    peer.delete(blockIndex(view.state.doc, SECOND), 1);
    selections.push(where(view));
    // A block this editor's schema refuses: the binding deletes it again as it draws it.
    peer.insert(0, [new Y.XmlElement("no_such_block")]);
    selections.push(where(view));
    // Mod+A, then a block appended at the end and the last block taken away again: the selection's
    // head then stands past the end of the document the mapping holds, where the walk falls back
    // to upstream's.
    view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
    peer.insert(peer.length, [paragraph("A block appended at the end.")]);
    selections.push(where(view));
    peer.delete(peer.length - 1, 1);
    selections.push(where(view));
    expectRow("remote", seen, selections);
  });
});

test("the reader's own changes before the caret, one marked isChangeOrigin outside the binding's dispatch among them: each walk is upstream's", async () => {
  await withReader((reader) => {
    const { view } = reader;
    const seen = watch(reader);
    placeCaret(view, at(view.state.doc, CLOSING, 8));
    const selections = [where(view)];
    view.dispatch(view.state.tr.insertText("Local words ", at(view.state.doc, OPENING, 0)));
    selections.push(where(view));
    // A transaction marked as the binding's own, from outside its dispatch: a host's write of the
    // document's own content does this (./progressive-build.ts).
    view.dispatch(
      view.state.tr
        .insertText("Tagged ", at(view.state.doc, OPENING, 0))
        .setMeta(ySyncPluginKey, { isChangeOrigin: true })
    );
    selections.push(where(view));
    const index = blockIndex(view.state.doc, SECOND);
    const second = view.state.doc.resolve(0).posAtIndex(index);
    view.dispatch(view.state.tr.delete(second, second + view.state.doc.child(index).nodeSize));
    selections.push(where(view));
    typeText(view, "!");
    selections.push(where(view));
    expectRow("local", seen, selections);
  });
});

test("a transaction appended to the binding's dispatch that changes a block's size: each walk is upstream's, the next change's restore included", async () => {
  await withReader((reader) => {
    const { peer, view } = reader;
    // Appends words to the first block once, to the dispatch of the next change of another
    // reader's. The binding writes no transaction appended to its own dispatch to Yjs, so the
    // view's document holds the words and the mapping does not.
    let armed = false;
    const appender = new Plugin({
      key: new PluginKey("walkEquivalenceAppender"),
      appendTransaction(transactions, _oldState, state) {
        if (!armed || !transactions.some((tr) => tr.getMeta(ySyncPluginKey)?.isChangeOrigin)) {
          return null;
        }
        armed = false;
        return state.tr
          .insertText("Appended ", at(state.doc, OPENING, 0))
          .setMeta("addToHistory", false);
      },
    });
    const seen = watch(reader, [appender]);
    placeCaret(view, at(view.state.doc, CLOSING, 4));
    const selections = [where(view)];
    armed = true;
    textOf(peer, SECOND).insert(SECOND.length, " One");
    selections.push(where(view));
    // The next change of another reader's: the binding takes the caret as it begins, against the
    // mapping, and puts it back where that answer says.
    textOf(peer, SECOND).insert(SECOND.length, " Two");
    selections.push(where(view));
    expectRow("appended", seen, selections);
  });
});

test("a plugin view that changes the fragment's first block inside the binding's dispatch and dispatches before its observers run: each walk is upstream's", async () => {
  await withReader((reader) => {
    const { doc, peer, view } = reader;
    const fragment = doc.getXmlFragment("prosemirror");
    let armed = false;
    /** The editor's first block when the plugin view dispatched. */
    let firstBlock = "";
    // At the next dispatch, replaces the fragment's first block with one of another size, which
    // leaves every later block at its index and as the same node, then dispatches at once: the
    // Yjs transaction's observers run only after the binding's dispatch has ended.
    const rewriter = new Plugin({
      key: new PluginKey("walkEquivalenceRewriter"),
      view: () => ({
        update: (updated) => {
          if (!armed) return;
          armed = false;
          doc.transact(() => {
            fragment.delete(0, 1);
            fragment.insert(0, [paragraph(REPLACEMENT)]);
          }, "a plugin view");
          firstBlock = updated.state.doc.child(0).textContent;
          updated.dispatch(updated.state.tr.setMeta("walkEquivalenceNested", true));
        },
      }),
    });
    const seen = watch(reader, [rewriter]);
    placeCaret(view, at(view.state.doc, CLOSING, 4));
    const selections = [where(view)];
    armed = true;
    textOf(peer, SECOND).insert(SECOND.length, " One");
    selections.push(where(view));
    expectRow("nested", seen, selections);
    expect(firstBlock, "the editor's first block when the plugin view dispatched").toBe(
      DOCUMENT.split("\n")[0]
    );
    expect(view.state.doc.child(0).textContent).toBe(REPLACEMENT);
  });
});

test("a plugin view that changes the fragment's first block inside the binding's dispatch, then opens a Yjs transaction that changes nothing and dispatches before the change's observers run: each walk is upstream's", async () => {
  await withReader((reader) => {
    const { doc, peer, view } = reader;
    const fragment = doc.getXmlFragment("prosemirror");
    let armed = false;
    // As in the row above, and between the change and the dispatch a transaction of the plugin
    // view's own begins and ends having written nothing, as Yjs's own cleanup of a text's
    // formatting most often does: the change has still not been drawn when the dispatch's walks
    // run.
    const rewriter = new Plugin({
      key: new PluginKey("walkEquivalenceQuietRewriter"),
      view: () => ({
        update: (updated) => {
          if (!armed) return;
          armed = false;
          doc.transact(() => {
            fragment.delete(0, 1);
            fragment.insert(0, [paragraph(REPLACEMENT)]);
          }, "a plugin view");
          doc.transact(() => {}, "a plugin view that writes nothing");
          updated.dispatch(updated.state.tr.setMeta("walkEquivalenceQuiet", true));
        },
      }),
    });
    const seen = watch(reader, [rewriter]);
    placeCaret(view, at(view.state.doc, CLOSING, 4));
    const selections = [where(view)];
    armed = true;
    textOf(peer, SECOND).insert(SECOND.length, " One");
    selections.push(where(view));
    expectRow("nested-quiet", seen, selections);
    expect(view.state.doc.child(0).textContent).toBe(REPLACEMENT);
  });
});

test("a beforeAllTransactions listener ahead of the binding's that replaces the first block as another reader's change begins: each walk and the change's restore are upstream's", async () => {
  await withReader((reader) => {
    const { doc, peer, view } = reader;
    const fragment = doc.getXmlFragment("prosemirror");
    let armed = false;
    // Registered before `watch` registers the binding's listeners again, so it runs first, in the
    // transaction that has just begun: its writes join that transaction, and no transaction
    // begins for them. The binding then takes the selection it puts back after the change.
    doc.on("beforeAllTransactions", () => {
      if (!armed) return;
      armed = false;
      fragment.delete(0, 1);
      fragment.insert(0, [paragraph(REPLACEMENT)]);
    });
    const seen = watch(reader);
    placeCaret(view, at(view.state.doc, CLOSING, 4));
    const selections = [where(view)];
    // Another reader's change first, with no listener at work, as the rest of the session has.
    textOf(peer, SECOND).insert(SECOND.length, " One");
    selections.push(where(view));
    armed = true;
    textOf(peer, SECOND).insert(SECOND.length, " Two");
    selections.push(where(view));
    expectRow("early-all", seen, selections);
    expect(view.state.doc.child(0).textContent).toBe(REPLACEMENT);
  });
});

test("a beforeTransaction listener ahead of the binding's that replaces the first block and dispatches as another reader's change begins: each walk is upstream's", async () => {
  await withReader((reader) => {
    const { doc, peer, view } = reader;
    const fragment = doc.getXmlFragment("prosemirror");
    let armed = false;
    /** The editor's first block when the listener dispatched. */
    let firstBlock = "";
    // Registered before `watch` registers the binding's `beforeTransaction` listener again, so it
    // runs first. The editor's dispatch takes the undo plugin's selection in the window between
    // its writes and the binding hearing that the transaction began.
    doc.on("beforeTransaction", () => {
      if (!armed) return;
      armed = false;
      fragment.delete(0, 1);
      fragment.insert(0, [paragraph(REPLACEMENT)]);
      firstBlock = view.state.doc.child(0).textContent;
      view.dispatch(view.state.tr.setMeta("walkEquivalenceEarly", true));
    });
    const seen = watch(reader);
    placeCaret(view, at(view.state.doc, CLOSING, 4));
    const selections = [where(view)];
    textOf(peer, SECOND).insert(SECOND.length, " One");
    selections.push(where(view));
    armed = true;
    textOf(peer, SECOND).insert(SECOND.length, " Two");
    selections.push(where(view));
    expectRow("early-one", seen, selections);
    expect(firstBlock, "the editor's first block when the listener dispatched").toBe(
      DOCUMENT.split("\n")[0]
    );
  });
});

test("a top-level block from another reader that the schema has to wrap: each walk is upstream's", async () => {
  await withReader((reader) => {
    const { peer, view } = reader;
    const seen = watch(reader);
    placeCaret(view, at(view.state.doc, CLOSING, 4));
    const selections = [where(view)];
    // A list item at the top level, where the schema takes blocks alone: the replace that draws
    // the fragment fits it into a list, so the document the binding dispatches does not hold the
    // nodes the mapping holds.
    const item = new Y.XmlElement("list_item");
    item.insert(0, [paragraph("An item another reader put at the top level.")]);
    peer.insert(0, [item]);
    selections.push(where(view));
    textOf(peer, SECOND).insert(SECOND.length, " One");
    selections.push(where(view));
    expectRow("fitted", seen, selections);
  });
});

test("a dispatch inside a Yjs transaction a host opened, which goes on to change the fragment: each walk is upstream's", async () => {
  await withReader((reader) => {
    const { doc, view } = reader;
    const fragment = doc.getXmlFragment("prosemirror");
    const seen = watch(reader);
    placeCaret(view, at(view.state.doc, CLOSING, 4));
    const selections = [where(view)];
    doc.transact(() => {
      // The reader's edit, which the binding writes into the transaction the host has open.
      view.dispatch(view.state.tr.insertText("Host ", at(view.state.doc, OPENING, 0)));
      // The host then replaces the first block with one of another size in that transaction, and
      // the editor dispatches again before the transaction's observers run.
      fragment.delete(0, 1);
      fragment.insert(0, [paragraph("A first block the host wrote.")]);
      view.dispatch(view.state.tr.setMeta("walkEquivalenceHost", true));
    }, "a host");
    selections.push(where(view));
    expectRow("host", seen, selections);
  });
});

test("a deep observer ahead of the binding's that dispatches as a host's transaction ends, which the binding wrote into and the host then changed: each walk is upstream's", async () => {
  await withReader((reader) => {
    const { doc, view } = reader;
    const fragment = doc.getXmlFragment("prosemirror");
    let armed = false;
    // Registered before `watch` registers the binding's observer again, so it runs first once the
    // host's transaction has ended, before `_typeChanged` reads the fragment: no transaction is
    // open then, and none began after the host changed the fragment.
    fragment.observeDeep(() => {
      if (!armed) return;
      armed = false;
      view.dispatch(view.state.tr.setMeta("walkEquivalenceObserver", true));
    });
    const seen = watch(reader);
    placeCaret(view, at(view.state.doc, CLOSING, 4));
    const selections = [where(view)];
    armed = true;
    doc.transact(() => {
      // The reader's edit, which the binding writes into the transaction the host has open, and
      // then the host's own change to the first block in that transaction.
      view.dispatch(view.state.tr.insertText("Host ", at(view.state.doc, OPENING, 0)));
      fragment.delete(0, 1);
      fragment.insert(0, [paragraph(REPLACEMENT)]);
    }, "a host");
    selections.push(where(view));
    expectRow("host-observer", seen, selections);
  });
});

test("another reader's change to a text that holds a mark, whose formatting Yjs then cleans up in a transaction that changes nothing: the next change's walk starts at the caret's block, and each walk is upstream's", async () => {
  await withReader((reader) => {
    const { doc, peer, view } = reader;
    const binding = ySyncPluginKey.getState(view.state)?.binding as ProsemirrorBinding;
    const fragment = doc.getXmlFragment("prosemirror");
    // The top-level blocks the binding's walk looks up in the mapping as each of another reader's
    // changes begins: from this listener, which runs before the binding's own, until the binding
    // keeps the selection its walk took. A walk that starts at the block holding the caret looks
    // up that block alone; upstream's, from the first block, each block up to it.
    let looking = false;
    const looked = new Set<unknown>();
    const lookups: number[] = [];
    const get = binding.mapping.get.bind(binding.mapping);
    binding.mapping.get = (type) => {
      if (looking && binding.beforeTransactionSelection === null) looked.add(type);
      return get(type);
    };
    doc.on("beforeAllTransactions", () => {
      looking = doc._transaction?.origin === RELAY;
      looked.clear();
    });
    const seen = watch(reader);
    doc.on("beforeAllTransactions", () => {
      if (!looking) return;
      looking = false;
      lookups.push(fragment.toArray().filter((block) => looked.has(block)).length);
    });
    placeCaret(view, at(view.state.doc, CLOSING, 4));
    const selections = [where(view)];
    // Words another reader typed, which their editor marks with their author (`proofAuthored`):
    // the reader's copy of the first block's text then holds formatting, so once the change's
    // observers have run, Yjs cleans up that text's formatting in a transaction of its own
    // (`cleanupYTextAfterTransaction`), which here finds nothing to clean up.
    textOf(peer, OPENING).insert(0, "Typed words ", {
      proofAuthored: { by: "human:peer", id: null },
    });
    selections.push(where(view));
    // Another reader's next change, with nothing dispatched since: the binding takes the caret as
    // it begins, and puts it back after the change.
    textOf(peer, SECOND).insert(SECOND.length, " One");
    selections.push(where(view));
    expectRow("formatted", seen, selections);
    expect(
      lookups,
      "the top-level blocks the binding's walk looked up as each change began"
    ).toEqual([1, 1]);
  });
});

test("shared Undo and Redo, and Undo of a tracked origin of its own, put back the selections upstream's walk gives", async () => {
  await withReader((reader) => {
    const { doc, peer, view } = reader;
    const manager = yUndoPluginKey.getState(view.state)?.undoManager;
    if (manager === undefined) throw new Error("the editor runs no shared Undo");
    const seen = watch(reader);
    const selections: string[] = [];
    // The reader types into the second block.
    placeCaret(view, at(view.state.doc, SECOND, 6));
    typeText(view, " typed");
    selections.push(where(view));
    // Another reader's words in the first block, so each block after it starts elsewhere.
    textOf(peer, OPENING).insert(0, "Remote words ");
    selections.push(where(view));
    // Undo, with the caret moved after the block the Undo changes: the redo step keeps the caret
    // as the Undo's own dispatch takes it, against the mapping the Undo leaves.
    placeCaret(view, at(view.state.doc, CLOSING, 4));
    selections.push(where(view));
    pressKey(view, "Mod-z");
    selections.push(where(view));
    // Redo, with the caret moved again. The Redo keeps the caret it maps, and `publishStacks`
    // then clears the caret the popped step left in the binding, so another reader's next change
    // keeps the caret the reader holds.
    placeCaret(view, at(view.state.doc, CLOSING, 1));
    pressKey(view, "Mod-Shift-z");
    selections.push(where(view));
    textOf(peer, CLOSING).insert(CLOSING.length, " Later");
    selections.push(where(view));
    // A tracked origin of the reader's own changes the first block, with the caret after it, as
    // its own undo step; the step keeps the caret its dispatch took.
    const custom = { name: "a tracked origin of the reader's own" };
    manager.addTrackedOrigin(custom);
    if (manager instanceof EditorUndoManager) manager.closeStep();
    placeCaret(view, at(view.state.doc, CLOSING, 2));
    doc.transact(
      () => textOf(doc.getXmlFragment("prosemirror"), OPENING).insert(0, "Own "),
      custom
    );
    selections.push(where(view));
    placeCaret(view, at(view.state.doc, "Second", 1));
    pressKey(view, "Mod-z");
    selections.push(where(view));
    expectRow("undo", seen, selections);
  });
});
