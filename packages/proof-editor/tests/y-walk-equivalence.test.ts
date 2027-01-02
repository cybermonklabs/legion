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
import { createProofDoc } from "../src/proof-doc";
import { EditorUndoManager } from "../src/shared-undo";
import { pressKey, typeText, withMarksEditor } from "./marks-editor";
import { placeCaret } from "./paste";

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

const REPLACEMENT = "A first block of another size.";

const RELAY = "relay";

interface Reader {
  awareness: Awareness;
  doc: Y.Doc;
  peer: Y.XmlFragment;
  view: EditorView;
}

interface Taken {
  type: string;
  anchor: Y.RelativePosition;
  head: Y.RelativePosition;
}

type Taker = "the undo plugin" | "the binding" | "the cursor plugin";

interface Watch {
  differences: string[];
  compared: Record<Taker, number>;
}

async function withReader(run: (reader: Reader) => void): Promise<void> {
  const { parseMarkdown } = await createHeadlessProof();
  const peerDoc = createProofDoc();
  prosemirrorToYXmlFragment(parseMarkdown(DOCUMENT), peerDoc.getXmlFragment("prosemirror"));
  const doc = createProofDoc();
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

function json(taken: Taken): string {
  return JSON.stringify({
    anchor: Y.relativePositionToJSON(taken.anchor),
    head: Y.relativePositionToJSON(taken.head),
    type: taken.type,
  });
}

function kind(tr: Transaction): string {
  if (tr.getMeta("appendedTransaction") !== undefined) return "an appended transaction";
  if (tr.getMeta(ySyncPluginKey)?.isChangeOrigin) return "a transaction marked isChangeOrigin";
  return "a transaction";
}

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

function blockIndex(doc: ProseMirrorNode, text: string): number {
  for (let index = 0; index < doc.childCount; index += 1) {
    if (doc.child(index).textContent.includes(text)) return index;
  }
  throw new Error(`no top-level block holds ${JSON.stringify(text)}`);
}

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

function where(view: EditorView): string {
  const { selection } = view.state;
  if (selection instanceof AllSelection) return `all ${selection.from}-${selection.to}`;
  const end = ($pos: ResolvedPos) =>
    `${JSON.stringify($pos.parent.textContent)}:${$pos.parentOffset}@${$pos.pos}`;
  return selection.empty
    ? end(selection.$head)
    : `${end(selection.$anchor)} to ${end(selection.$head)}`;
}

function paragraph(text: string): Y.XmlElement {
  const element = new Y.XmlElement("paragraph");
  element.insert(0, [new Y.XmlText(text)]);
  return element;
}

function textOf(fragment: Y.XmlFragment, text: string): Y.XmlText {
  for (const block of fragment.toArray()) {
    const first = block instanceof Y.XmlElement ? block.get(0) : undefined;
    if (first instanceof Y.XmlText && first.toString().includes(text)) return first;
  }
  throw new Error(`no top-level paragraph of the room holds ${JSON.stringify(text)}`);
}

const UPSTREAM = {
  appended: [
    '"Closing paragraph where the caret stays put.":4@134',
    '"Closing paragraph where the caret stays put.":4@147',
    '"Closing paragraph where the caret stays put.":13@151',
  ],
  "early-all": [
    '"Closing paragraph where the caret stays put.":4@134',
    '"Closing paragraph where the caret stays put.":4@138',
    '"Closing paragraph where the caret stays put.":40@174',
  ],
  "early-one": [
    '"Closing paragraph where the caret stays put.":4@134',
    '"Closing paragraph where the caret stays put.":4@138',
    '"Closing paragraph where the caret stays put.":4@142',
  ],
  fitted: [
    '"Closing paragraph where the caret stays put.":4@134',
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
    '"Second paragraph.":6@56',
    '"Closing paragraph where the caret stays put.":1@150',
    '"Closing paragraph Later where the caret stays put.":10@159',
    '"Closing paragraph Later where the caret stays put.":2@155',
    '"Closing paragraph Later where the caret stays put.":0@149',
  ],
} satisfies Record<string, string[]>;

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
    textOf(peer, OPENING).insert(0, "Remote words ");
    selections.push(where(view));
    peer.insert(1, [paragraph("A whole block another reader put in.")]);
    selections.push(where(view));
    peer.delete(blockIndex(view.state.doc, SECOND), 1);
    selections.push(where(view));
    peer.insert(0, [new Y.XmlElement("no_such_block")]);
    selections.push(where(view));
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
    let firstBlock = "";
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
    doc.on("beforeAllTransactions", () => {
      if (!armed) return;
      armed = false;
      fragment.delete(0, 1);
      fragment.insert(0, [paragraph(REPLACEMENT)]);
    });
    const seen = watch(reader);
    placeCaret(view, at(view.state.doc, CLOSING, 4));
    const selections = [where(view)];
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
    let firstBlock = "";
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
      view.dispatch(view.state.tr.insertText("Host ", at(view.state.doc, OPENING, 0)));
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
      view.dispatch(view.state.tr.insertText("Host ", at(view.state.doc, OPENING, 0)));
      fragment.delete(0, 1);
      fragment.insert(0, [paragraph(REPLACEMENT)]);
    }, "a host");
    selections.push(where(view));
    expectRow("host-observer", seen, selections);
  });
});

test("another reader's change to a text that holds a mark, then an update that holds nothing new, whose transaction changes nothing: the next change's walk starts at the caret's block, and each walk is upstream's", async () => {
  await withReader((reader) => {
    const { doc, peer, view } = reader;
    const binding = ySyncPluginKey.getState(view.state)?.binding as ProsemirrorBinding;
    const fragment = doc.getXmlFragment("prosemirror");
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
    textOf(peer, OPENING).insert(0, "Typed words ", {
      proofAuthored: { by: "human:peer", id: null },
    });
    selections.push(where(view));
    if (peer.doc === null) throw new Error("the peer's fragment belongs to no document");
    Y.applyUpdate(doc, Y.encodeStateAsUpdate(peer.doc), RELAY);
    textOf(peer, SECOND).insert(SECOND.length, " One");
    selections.push(where(view));
    expectRow("formatted", seen, selections);
    expect(
      lookups,
      "the top-level blocks the binding's walk looked up as each update began"
    ).toEqual([1, 1, 1]);
  });
});

test("shared Undo and Redo, and Undo of a tracked origin of its own, put back the selections upstream's walk gives", async () => {
  await withReader((reader) => {
    const { doc, peer, view } = reader;
    const manager = yUndoPluginKey.getState(view.state)?.undoManager;
    if (manager === undefined) throw new Error("the editor runs no shared Undo");
    const seen = watch(reader);
    const selections: string[] = [];
    placeCaret(view, at(view.state.doc, SECOND, 6));
    typeText(view, " typed");
    selections.push(where(view));
    textOf(peer, OPENING).insert(0, "Remote words ");
    selections.push(where(view));
    placeCaret(view, at(view.state.doc, CLOSING, 4));
    selections.push(where(view));
    pressKey(view, "Mod-z");
    selections.push(where(view));
    placeCaret(view, at(view.state.doc, CLOSING, 1));
    pressKey(view, "Mod-Shift-z");
    selections.push(where(view));
    textOf(peer, CLOSING).insert(CLOSING.length, " Later");
    selections.push(where(view));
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
