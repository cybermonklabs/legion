import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { prosemirrorToYXmlFragment, yCursorPluginKey } from "y-prosemirror";
import { Awareness } from "y-protocols/awareness";
import * as Y from "yjs";
import {
  type CreateProofEditorOptions,
  createProofEditor,
  type ProofEditorHandle,
} from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { applyInRoom } from "./carry-documents";
import { withDomWindow } from "./dom-window";

/** The origin the relay applies each update with, so an update a replica emits with any other
 *  origin is a change its own editor made. */
export const RELAY = "relay";

/** One update the relay applied to a browser's document. */
export interface Delivery {
  to: Y.Doc;
  update: Uint8Array;
}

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
  /** Every update the relay has applied to a browser's document, in the order it applied them. */
  delivered: Delivery[];
  sync(): void;
  /**
   * Sends `doc` what the server holds and `doc` lacks, `Y.encodeStateAsUpdate(server, its state
   * vector)`, as the server's SyncStep2 does when a browser reconnects. The updates `sync()` has
   * not relayed yet stay held.
   */
  reconnect(doc: Y.Doc): void;
}

interface RoomOptions
  extends Pick<CreateProofEditorOptions, "blockSchema" | "highlightCode" | "proofMarks" | "undo"> {
  awareness?: boolean;
  observerAccess?: "comment" | "read";
  /**
   * What `sync()` hands the other browsers for a browser's update. `"sender"`, the default, hands
   * them the sender's own bytes. `"room"` applies the update to the server and hands them the
   * bytes of the server's own `update` event for that apply, as a room re-encodes what it applies:
   * its delete set names every item the apply deleted on the server, the children the server held
   * under a deleted element included, which the sender may never have seen.
   */
  relay?: "room" | "sender";
  /** Writes to the server's document after the seed and before any editor opens it, as the
   *  document service writes a document it stores. */
  store?: (server: Y.Doc) => void;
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
  prosemirrorToYXmlFragment(parseMarkdown(markdown), server.getXmlFragment("prosemirror"));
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
  const delivered: Delivery[] = [];
  const deliver = (to: Y.Doc, update: Uint8Array): void => {
    if (to !== server) delivered.push({ to, update });
    Y.applyUpdate(to, update, RELAY);
  };
  /** What the server's own `update` events wrote while it applied `update`. */
  const reencode = (update: Uint8Array): Uint8Array[] => {
    const written: Uint8Array[] = [];
    applyInRoom(server, update, RELAY, (bytes) => {
      written.push(bytes);
    });
    return written;
  };
  const sync = (): void => {
    for (let next = pending.shift(); next !== undefined; next = pending.shift()) {
      const { from, update } = next;
      if (options.relay !== "room") {
        for (const doc of docs) {
          if (doc !== from) deliver(doc, update);
        }
        continue;
      }
      const updates = from === server ? [update] : reencode(update);
      for (const { doc } of browsers) {
        if (doc === from) continue;
        for (const bytes of updates) deliver(doc, bytes);
      }
    }
  };
  const reconnect = (doc: Y.Doc): void => {
    deliver(doc, Y.encodeStateAsUpdate(server, Y.encodeStateVector(doc)));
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
          delivered,
          observer,
          observerDoc: browsers[2]?.doc,
          reconnect,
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
