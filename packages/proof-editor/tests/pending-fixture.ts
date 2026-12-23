
import * as Y from "yjs";

import { openPendingEdits } from "../src/pending-edits";
import {
  newFormKey,
  type PendingEdits,
  type PendingKey,
  type RowWriter,
} from "../src/pending-rows";
import { type PendingState, type PendingSync, startPendingSync } from "../src/pending-sync";
import { putOldFormRow, storedRowsOf } from "./pending-raw";

function varUint(value: number): number[] {
  const bytes: number[] = [];
  let rest = value;
  while (rest >= 0x80) {
    bytes.push((rest & 0x7f) | 0x80);
    rest = Math.floor(rest / 0x80);
  }
  bytes.push(rest);
  return bytes;
}
export function varBytes(value: Uint8Array): number[] {
  return [...varUint(value.length), ...value];
}
export function frame(name: string, ...parts: number[][]): Uint8Array {
  return Uint8Array.from([...varBytes(new TextEncoder().encode(name)), ...parts.flat()]);
}
export const NAME = "the-document";
export const updateFrame = (update: Uint8Array) => frame(NAME, [0, 2], varBytes(update));
export const syncStep2Frame = (update: Uint8Array, name = NAME) =>
  frame(name, [0, 1], varBytes(update));
export const syncStep1Frame = (stateVector: Uint8Array, name: string) =>
  frame(name, [0, 0], varBytes(stateVector));
export const syncStatusFrame = (applied: boolean, name = NAME) => frame(name, [8, applied ? 1 : 0]);
export const authenticatedFrame = (scope: string, name: string) =>
  frame(name, [2, 2], varBytes(new TextEncoder().encode(scope)));
export const awarenessFrame = (name: string) => frame(name, [1], varBytes(Uint8Array.of(0)));
export const statelessFrame = (payload: string, name: string) =>
  frame(name, [5], varBytes(new TextEncoder().encode(payload)));

let next = 0;
export function artifactId(): string {
  next += 1;
  return `pending-test-${next}`;
}

const openStores: PendingEdits[] = [];

export function closeStores(): void {
  for (const store of openStores.splice(0)) {
    store.close();
  }
}

export async function storeFor(
  artifact: string,
  clientId: number,
  deleteCount?: number,
  writer?: RowWriter
): Promise<PendingEdits> {
  const store = await openPendingEdits(artifact, clientId, deleteCount, writer);
  if (store === undefined) {
    throw new Error("fake-indexeddb refused to open");
  }
  openStores.push(store);
  return store;
}

export async function rowsOf(artifact: string): Promise<PendingKey[]> {
  return (await storedRowsOf(artifact)).map(
    (row) => [row.artifactId, row.clientId, row.seq] as PendingKey
  );
}

export async function storedRow(
  artifact: string,
  clientId: number,
  update: Uint8Array
): Promise<PendingKey> {
  const row = (await storeFor(artifact, clientId)).record(update);
  await row.written;
  return newFormKey(artifact, clientId, row.seq);
}

export function sortedKeys(keys: readonly (PendingKey | undefined)[]): (PendingKey | undefined)[] {
  return [...keys].sort(
    (left, right) => (left?.[1] ?? 0) - (right?.[1] ?? 0) || (left?.[2] ?? 0) - (right?.[2] ?? 0)
  );
}

export const SERVER = { server: true };

const startedSyncs: PendingSync[] = [];

export function destroySyncs(): void {
  for (const sync of startedSyncs.splice(0)) {
    sync.destroy();
  }
}

export interface Scripted {
  artifact: string;
  doc: Y.Doc;
  /** Every update the sync asked its socket to send as an Update frame (`PendingSyncOptions.send`),
   *  in order: the bytes of each restored row, a row the restore sends again. The row drives the
   *  frames themselves. */
  sent: Uint8Array[];
  states: PendingState[];
  sync: PendingSync;
  type(text: string): Uint8Array;
}

export async function scripted(
  artifact = artifactId(),
  seed?: Uint8Array,
  wrapStore: (store: PendingEdits) => PendingEdits = (store) => store
): Promise<Scripted> {
  const doc = new Y.Doc();
  if (seed !== undefined) {
    Y.applyUpdate(doc, seed, SERVER);
  }
  const store = wrapStore(await storeFor(artifact, doc.clientID));
  const sent: Uint8Array[] = [];
  const states: PendingState[] = [];
  const sync = startPendingSync({
    artifactId: artifact,
    doc,
    onChange: (state) => states.push(state),
    remoteOrigin: SERVER,
    send: (update) => sent.push(update),
    store: Promise.resolve(store),
  });
  startedSyncs.push(sync);
  return {
    artifact,
    doc,
    sent,
    states,
    sync,
    type(text) {
      let emitted: Uint8Array | undefined;
      const capture = (update: Uint8Array) => {
        emitted = update;
      };
      doc.on("update", capture);
      typeInto(doc, text);
      doc.off("update", capture);
      if (emitted === undefined) {
        throw new Error("a local edit emits an update");
      }
      return emitted;
    },
  };
}

function changesOf(
  server: Y.Doc,
  changes: readonly ((browser: Y.Doc) => void)[]
): { clientId: number; updates: Uint8Array[] } {
  const browser = new Y.Doc();
  Y.applyUpdate(browser, Y.encodeStateAsUpdate(server));
  const updates: Uint8Array[] = [];
  for (const change of changes) {
    let update: Uint8Array | undefined;
    const capture = (emitted: Uint8Array) => {
      update = emitted;
    };
    browser.on("update", capture);
    change(browser);
    browser.off("update", capture);
    if (update === undefined) {
      throw new Error("a local edit emits an update");
    }
    updates.push(update);
  }
  return { clientId: browser.clientID, updates };
}

export async function savedChangesAt(
  deleteCount: number | undefined,
  artifact: string,
  server: Y.Doc,
  ...changes: ((browser: Y.Doc) => void)[]
): Promise<{ key: PendingKey; update: Uint8Array }[]> {
  return savedChangesBy(deleteCount, undefined, artifact, server, ...changes);
}

export async function savedChangesBy(
  deleteCount: number | undefined,
  writer: RowWriter | undefined,
  artifact: string,
  server: Y.Doc,
  ...changes: ((browser: Y.Doc) => void)[]
): Promise<{ key: PendingKey; update: Uint8Array }[]> {
  const { clientId, updates } = changesOf(server, changes);
  const store = await storeFor(artifact, clientId, deleteCount, writer);
  const saved: { key: PendingKey; update: Uint8Array }[] = [];
  for (const update of updates) {
    const row = store.record(update);
    await row.written;
    saved.push({ key: newFormKey(artifact, clientId, row.seq), update });
  }
  return saved;
}

export function savedChanges(
  artifact: string,
  server: Y.Doc,
  ...changes: ((browser: Y.Doc) => void)[]
): Promise<{ key: PendingKey; update: Uint8Array }[]> {
  return savedChangesAt(undefined, artifact, server, ...changes);
}

export async function savedEdit(
  artifact: string,
  server: Y.Doc,
  text: string,
  deleteCount?: number
): Promise<Uint8Array> {
  const [saved] = await savedChangesAt(deleteCount, artifact, server, (browser) =>
    typeInto(browser, text)
  );
  if (saved === undefined) {
    throw new Error("one change saves one row");
  }
  return saved.update;
}

export async function savedOldFormChanges(
  artifact: string,
  server: Y.Doc,
  ...changes: ((browser: Y.Doc) => void)[]
): Promise<{ key: PendingKey; update: Uint8Array }[]> {
  const { clientId, updates } = changesOf(server, changes);
  const saved: { key: PendingKey; update: Uint8Array }[] = [];
  for (const [index, update] of updates.entries()) {
    const seq = index + 1;
    await putOldFormRow({ artifactId: artifact, at: Date.now(), clientId, seq, update });
    saved.push({ key: [artifact, clientId, seq], update });
  }
  return saved;
}

export function serverWithHeading(clientId: number): Y.Doc {
  const server = new Y.Doc();
  server.clientID = clientId;
  const heading = new Y.XmlElement("heading");
  heading.setAttribute("id", "");
  heading.insert(0, [new Y.XmlText("Plan")]);
  server.getXmlFragment("prosemirror").insert(0, [heading]);
  return server;
}

export function stampHeadingId(doc: Y.Doc): void {
  const heading = doc.getXmlFragment("prosemirror").get(0);
  if (!(heading instanceof Y.XmlElement)) {
    throw new Error("the document's first block is a heading");
  }
  heading.setAttribute("id", "plan");
}

export function typeParagraph(doc: Y.Doc): void {
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText("Typed.")]);
  doc.getXmlFragment("prosemirror").insert(1, [paragraph]);
}

export function paragraphText(doc: Y.Doc): Y.XmlText {
  const paragraph = doc.getXmlFragment("prosemirror").get(0);
  const text = paragraph instanceof Y.XmlElement ? paragraph.get(0) : undefined;
  if (!(text instanceof Y.XmlText)) {
    throw new Error("the document's first block is a paragraph of text");
  }
  return text;
}

export function typeInto(doc: Y.Doc, text: string): void {
  const fragment = doc.getXmlFragment("prosemirror");
  if (fragment.length === 0) {
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.insert(0, [new Y.XmlText(text)]);
    fragment.insert(0, [paragraph]);
    return;
  }
  const typed = paragraphText(doc);
  typed.insert(typed.length, text);
}

export function serverWith(text: string, clientId: number): Y.Doc {
  const server = new Y.Doc();
  server.clientID = clientId;
  typeInto(server, text);
  return server;
}

export function browserDoc(clientId: number, base: Y.Doc): Y.Doc {
  const doc = new Y.Doc();
  doc.clientID = clientId;
  Y.applyUpdate(doc, Y.encodeStateAsUpdate(base), SERVER);
  return doc;
}

export function changeOf(doc: Y.Doc, change: (doc: Y.Doc) => void): Uint8Array {
  let update: Uint8Array | undefined;
  const capture = (emitted: Uint8Array) => {
    update = emitted;
  };
  doc.on("update", capture);
  doc.transact(() => change(doc));
  doc.off("update", capture);
  if (update === undefined) {
    throw new Error("a local change emits an update");
  }
  return update;
}

export function appendParagraph(doc: Y.Doc, text: string): void {
  const fragment = doc.getXmlFragment("prosemirror");
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText(text)]);
  fragment.insert(fragment.length, [paragraph]);
}

export function carries(update: Uint8Array, client: number, clock = 0): boolean {
  return Y.decodeUpdate(update).structs.some(
    (struct) =>
      !(struct instanceof Y.Skip) &&
      struct.id.client === client &&
      struct.id.clock + struct.length > clock
  );
}
