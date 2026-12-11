import { deleteSelection } from "@milkdown/kit/prose/commands";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { NodeSelection } from "@milkdown/kit/prose/state";
import { Transform } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { prosemirrorToYXmlFragment, yCursorPluginKey } from "y-prosemirror";
import { Awareness } from "y-protocols/awareness";
import * as Y from "yjs";
import {
  type CreateProofEditorOptions,
  createProofEditor,
  type ProofEditorHandle,
} from "../src/lib";
import { BLOCK_ID_ATTR, createHeadlessProof } from "../src/lib-headless.js";
import { withDomWindow } from "./dom-window";
import { textOf } from "./progressive-build-fixture";

/** The origin the relay applies each update with, so an update a replica emits with any other
 *  origin is a change its own editor made. */
export const RELAY = "relay";

export interface Room {
  alice: EditorView;
  bob: EditorView;
  aliceHandle: ProofEditorHandle;
  bobHandle: ProofEditorHandle;
  aliceDoc: Y.Doc;
  bobDoc: Y.Doc;
  observer?: ProofEditorHandle;
  observerDoc?: Y.Doc;
  server: Y.Doc;
  sync(): void;
}

interface RoomOptions
  extends Pick<CreateProofEditorOptions, "blockSchema" | "highlightCode" | "proofMarks" | "undo"> {
  awareness?: boolean;
  observerAccess?: "comment" | "read";
  /** Rewrites the parsed seed before the relay's document takes it, for a seed stored otherwise
   *  than the editor parses it (`storedAsTheServerStoresIt`). */
  stored?: (parsed: ProseMirrorNode) => ProseMirrorNode;
  /** Writes to the server's document after the seed and before any editor opens it, as the
   *  document service writes a document it stores. */
  store?: (server: Y.Doc) => void;
}

/**
 * `doc` with every list item labelled `•` and typed `bullet`, ordered or not, as the server stores
 * each item it parses (`pmdoc`'s `parseListItem` starts from `tightListItemCore`). The editor's
 * parse labels an ordered item with its number, and so does Milkdown's `syncListOrderPlugin` at a
 * page's first generic transaction: both attributes are ones the editor derives
 * (`../src/derived-attributes.mjs`).
 */
export function storedAsTheServerStoresIt(doc: ProseMirrorNode): ProseMirrorNode {
  const stored = new Transform(doc);
  doc.descendants((node, pos) => {
    if (node.type.name === "list_item") {
      stored.setNodeMarkup(pos, undefined, { ...node.attrs, label: "•", listType: "bullet" });
    }
  });
  return stored.doc;
}

/** Every update `doc` makes from now on that the relay did not hand it: the page's own. */
export function ownUpdates(doc: Y.Doc): Uint8Array[] {
  const updates: Uint8Array[] = [];
  doc.on("update", (update: Uint8Array, origin: unknown) => {
    if (origin !== RELAY) updates.push(update);
  });
  return updates;
}

/** Where the one node of `doc` of type `name` whose text is `words` starts. */
export function nodeAt(doc: ProseMirrorNode, name: string, words = ""): number {
  const at: number[] = [];
  doc.descendants((node, pos) => {
    if (node.type.name === name && node.textContent === words) at.push(pos);
  });
  if (at.length !== 1) throw new Error(`${at.length} ${name} nodes read "${words}"`);
  return at[0];
}

/** Selects the node that starts at `at` as a Ctrl-click does: prosemirror-view's
 *  `selectClickedNode` sets the selection with the `pointer` meta. */
export function selectNode(view: EditorView, at: number): void {
  view.dispatch(
    view.state.tr.setSelection(NodeSelection.create(view.state.doc, at)).setMeta("pointer", true)
  );
}

/**
 * Deletes the node that starts at `at` as a Ctrl-click then Delete does. The click's transaction
 * carries the `pointer` meta, which Milkdown's `syncListOrderPlugin` skips as not generic, so on a
 * page that has made no edit yet Delete's `deleteSelection` is the first generic transaction, and
 * the plugin's relabel of an ordered list reaches the binding with the delete. A plain
 * `setSelection` first would have the plugin write the labels before the delete.
 */
export function deleteNode(view: EditorView, at: number): void {
  selectNode(view, at);
  deleteSelection(view.state, view.dispatch);
}

/** One element of a Yjs document as a row reads it: which element of the seed it is (`inserted`
 *  for one the seed did not hold), its node, its block id and its text. */
export interface ElementReading {
  element: number | "inserted";
  name: string;
  blockId: unknown;
  text: string;
}

/** Every element under `parent`, depth first. */
function elementsOf(parent: Y.XmlFragment): Y.XmlElement[] {
  return parent
    .toArray()
    .flatMap((child) => (child instanceof Y.XmlElement ? [child, ...elementsOf(child)] : []));
}

/**
 * The elements of the Yjs document `seed` encodes once `updates` are applied to a copy of it, each
 * read against the seed's own (`actual`), and the elements a page's delete of the paragraph that
 * reads `deleted` leaves (`expected`): every element of the seed but that paragraph's, each with
 * its Yjs item, node and block id, and with `deleted`'s words gone from the text of the elements
 * that held them. An update that rewrote one element to hold another's words reads as the first
 * element holding the second's text and block id.
 */
export function elementsAfterADelete(
  seed: Uint8Array,
  deleted: string,
  updates: readonly Uint8Array[]
): { actual: ElementReading[]; expected: ElementReading[] } {
  const copy = new Y.Doc();
  try {
    Y.applyUpdate(copy, seed);
    const fragment = copy.getXmlFragment("prosemirror");
    const before = elementsOf(fragment);
    const index = new Map(before.map((element, at) => [element, at]));
    const reading = (element: Y.XmlElement): ElementReading => ({
      blockId: element.getAttribute(BLOCK_ID_ATTR),
      element: index.get(element) ?? "inserted",
      name: element.nodeName,
      text: textOf(element),
    });
    const expected = before
      .filter((element) => !(element.nodeName === "paragraph" && textOf(element) === deleted))
      .map((element) => {
        const kept = reading(element);
        return { ...kept, text: kept.text.replace(deleted, "") };
      });
    for (const update of updates) Y.applyUpdate(copy, update);
    return { actual: elementsOf(fragment).map(reading), expected };
  } finally {
    copy.destroy();
  }
}

/** The `withTwoEditors` options that open a room whose editors run shared Undo. */
export const SHARED_UNDO = { awareness: true, undo: "shared" } as const;

/** The `withTwoEditors` options that open a room whose editors run local Undo. */
export const LOCAL_UNDO = { awareness: true, undo: "local" } as const;

/** Opens separate replicas. The relay holds each update until `sync()`. */
export async function withTwoEditors(
  markdown: string,
  run: (room: Room) => void | Promise<void>,
  options: RoomOptions = {}
): Promise<void> {
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: options.blockSchema });
  const server = new Y.Doc();
  const parsed = parseMarkdown(markdown);
  prosemirrorToYXmlFragment(
    options.stored === undefined ? parsed : options.stored(parsed),
    server.getXmlFragment("prosemirror")
  );
  options.store?.(server);
  const peers = [
    { name: "alice", doc: new Y.Doc(), access: "edit" },
    { name: "bob", doc: new Y.Doc(), access: "edit" },
  ] as const;
  const browsers = [
    ...peers,
    ...(options.observerAccess === undefined
      ? []
      : [{ name: "observer", doc: new Y.Doc(), access: options.observerAccess }]),
  ];
  const docs = [...browsers.map(({ doc }) => doc), server];
  const pending: { from: Y.Doc; update: Uint8Array }[] = [];
  const seed = Y.encodeStateAsUpdate(server);
  for (const { doc } of browsers) Y.applyUpdate(doc, seed, RELAY);
  for (const doc of docs) {
    doc.on("update", (update: Uint8Array, origin: unknown) => {
      if (origin !== RELAY) pending.push({ from: doc, update });
    });
  }
  const sync = (): void => {
    for (let next = pending.shift(); next !== undefined; next = pending.shift()) {
      for (const doc of docs) {
        if (doc !== next.from) Y.applyUpdate(doc, next.update, RELAY);
      }
    }
  };
  try {
    await withDomWindow(async (window) => {
      const handles: ProofEditorHandle[] = [];
      try {
        for (const { name, doc, access } of browsers) {
          const root = window.document.body.appendChild(window.document.createElement("div"));
          const handle = await createProofEditor(root as unknown as HTMLElement, {
            access,
            awareness: options.awareness ? new Awareness(doc) : undefined,
            blockSchema: options.blockSchema,
            heatMapMode: "hidden",
            highlightCode: options.highlightCode,
            onMarkClick: () => {},
            onMarkHover: () => {},
            proofMarks: options.proofMarks,
            undo: options.undo,
            user: { color: "#0369a1", name },
            ydoc: doc,
          });
          handles.push(handle);
          if (options.awareness) {
            for (let frame = 0; yCursorPluginKey.get(handle.view.state) === undefined; frame += 1) {
              if (frame > 120) throw new Error(`the cursor plugin was not installed for ${name}`);
              const { promise, resolve } = Promise.withResolvers<void>();
              window.requestAnimationFrame(() => resolve());
              await promise;
            }
          }
        }
        const [aliceHandle, bobHandle, observer] = handles;
        await run({
          alice: aliceHandle.view,
          aliceDoc: peers[0].doc,
          aliceHandle,
          bob: bobHandle.view,
          bobDoc: peers[1].doc,
          bobHandle,
          observer,
          observerDoc: browsers[2]?.doc,
          server,
          sync,
        });
      } finally {
        // Plugin teardown needs the DOM. Destroy the documents afterwards, including awareness.
        for (const handle of handles) await handle.destroy();
      }
    });
  } finally {
    for (const doc of docs) doc.destroy();
  }
}

export function endOfParagraph(doc: ProseMirrorNode, index: number): number {
  let pos = 0;
  for (let i = 0; i < index; i += 1) pos += doc.child(i).nodeSize;
  return pos + doc.child(index).nodeSize - 1;
}
