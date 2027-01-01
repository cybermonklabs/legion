import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { setCurrentActor } from "proof-sdk-upstream/src/editor/actor";
import { prosemirrorToYXmlFragment, yCursorPluginKey } from "y-prosemirror";
import { Awareness } from "y-protocols/awareness";
import * as Y from "yjs";
import {
  type CreateProofEditorOptions,
  createProofEditor,
  type ProofEditorHandle,
} from "../src/lib";
import { createHeadlessProof } from "../src/lib-headless.js";
import { createProofDoc } from "../src/proof-doc";
import { withDomWindow } from "./dom-window";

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
  /** Bob's page is a second window of alice, as one person can have the document open twice. */
  onePerson?: boolean;
  store?: (server: Y.Doc) => void;
}

export const SHARED_UNDO = { awareness: true, undo: "shared" } as const;

export const LOCAL_UNDO = { awareness: true, undo: "local" } as const;

/**
 * Has view's page write under name whenever it acts. The editor keeps one name for the whole
 * process, since a browser's page has one person, so of several pages here all would write under the
 * name of the one that opened last. Whatever a page does, by a key, by a transaction or for an
 * update that arrives, starts at its view's state.
 */
function writesAs(view: EditorView, name: string): void {
  let { state } = view;
  Object.defineProperty(view, "state", {
    configurable: true,
    enumerable: true,
    get() {
      setCurrentActor(`human:${name}`);
      return state;
    },
    set(next: typeof state) {
      state = next;
    },
  });
}

export async function withTwoEditors(
  markdown: string,
  run: (room: Room) => void | Promise<void>,
  options: RoomOptions = {}
): Promise<void> {
  const { parseMarkdown } = await createHeadlessProof({ blockSchema: options.blockSchema });
  const server = createProofDoc();
  prosemirrorToYXmlFragment(parseMarkdown(markdown), server.getXmlFragment("prosemirror"));
  options.store?.(server);
  const peers = [
    { name: "alice", doc: createProofDoc(), access: "edit" },
    { name: options.onePerson ? "alice" : "bob", doc: createProofDoc(), access: "edit" },
  ] as const;
  const browsers = [
    ...peers,
    ...(options.observerAccess === undefined
      ? []
      : [{ name: "observer", doc: createProofDoc(), access: options.observerAccess }]),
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
          writesAs(handle.view, name);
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
