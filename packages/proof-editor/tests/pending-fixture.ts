/**
 * What the pending-edit store's suites build their documents, frames and stores with: this
 * package's (`pending-edits.test.ts`, `pending-sync.test.ts`) and Dispatch's web suites of the
 * transport, which read it through `@legion/proof-editor/testing`. A file that opens a store
 * through it runs over an IndexedDB of its runner's (`./fake-indexeddb.ts` here, the web app's
 * test setup there).
 */

import * as Y from "yjs";

import {
  newFormKey,
  openPendingEdits,
  type PendingEdits,
  type PendingKey,
  type RowWriter,
} from "../src/pending-edits";
import { type PendingState, type PendingSync, startPendingSync } from "../src/pending-sync";
import { putOldFormRow, storedRowsOf } from "./pending-raw";

// The frames a Hocuspocus peer exchanges: the document name, a message tag, then the message.
// Built by hand here so the expected bytes never come from the code under test.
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
/** An awareness frame naming no client, as a room no other peer is in sends it. */
export const awarenessFrame = (name: string) => frame(name, [1], varBytes(Uint8Array.of(0)));
/** The Stateless frame a document server sends: the document name, Stateless (5), then `payload`. */
export const statelessFrame = (payload: string, name: string) =>
  frame(name, [5], varBytes(new TextEncoder().encode(payload)));

let next = 0;
export function artifactId(): string {
  next += 1;
  return `pending-test-${next}`;
}

const openStores: PendingEdits[] = [];

/** Closes every store `storeFor` opened; a test file runs it after each test. */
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

/** The key of every row a document's rows hold, in either form and whatever its state, as stored,
 *  in key order: read below the store, so a row the store keeps but never restores counts too. */
export async function rowsOf(artifact: string): Promise<PendingKey[]> {
  return (await storedRowsOf(artifact)).map(
    (row) => [row.artifactId, row.clientId, row.seq] as PendingKey
  );
}

/** Stores `update` as the next row of `clientId`, as that client's page does, and returns its key. */
export async function storedRow(
  artifact: string,
  clientId: number,
  update: Uint8Array
): Promise<PendingKey> {
  const row = (await storeFor(artifact, clientId)).record(update);
  await row.written;
  return newFormKey(artifact, clientId, row.seq);
}

/** Sorts keys as IndexedDB orders one document's keys, so two lists of keys compare as sets. */
export function sortedKeys(keys: readonly (PendingKey | undefined)[]): (PendingKey | undefined)[] {
  return [...keys].sort(
    (left, right) => (left?.[1] ?? 0) - (right?.[1] ?? 0) || (left?.[2] ?? 0) - (right?.[2] ?? 0)
  );
}

/** Stands in for the provider: updates it applies from the server carry it as their origin. */
export const SERVER = { server: true };

const startedSyncs: PendingSync[] = [];

/** Destroys every sync `scripted` started; a test file runs it after each test. */
export function destroySyncs(): void {
  for (const sync of startedSyncs.splice(0)) {
    sync.destroy();
  }
}

export interface Scripted {
  artifact: string;
  doc: Y.Doc;
  /** Each update the sync sent through its `send`, in order: the bytes of each restored row. */
  sent: Uint8Array[];
  states: PendingState[];
  sync: PendingSync;
  /** Types `text` at the end of the document's paragraph, as a local edit, and returns its update. */
  type(text: string): Uint8Array;
}

/** A document's held blocks where it holds none, or the page's manifest creates every content
 *  shape it reads: the `heldBlocks` of a pending sync whose restore parks nothing for them. */
export function noHeldBlocks(): ReadonlySet<string> {
  return new Set();
}

/**
 * A `startPendingSync` over a fresh document and its store. `wrapStore` stands in for the store
 * with one that changes how it behaves, given the real store of the document's client, and
 * `heldBlocks` answers the blocks a restored row may not erase (`noHeldBlocks` by default).
 */
export async function scripted(
  artifact = artifactId(),
  seed?: Uint8Array,
  wrapStore: (store: PendingEdits) => PendingEdits = (store) => store,
  heldBlocks: (doc: Y.Doc) => ReadonlySet<string> = noHeldBlocks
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
    heldBlocks,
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

/** The updates a browser that applied `server` emits for each of `changes`, made in turn. */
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

/**
 * A browser of an earlier page load: it applied `server`, made each of `changes` in turn, and kept
 * each as a row of its own, as the edits of one page load are kept. The rows name `deleteCount`,
 * the count of the document's deletes that page load's connection carried, and none when it is
 * undefined, and what `writer` records.
 */
export async function savedChangesAt(
  deleteCount: number | undefined,
  artifact: string,
  server: Y.Doc,
  ...changes: ((browser: Y.Doc) => void)[]
): Promise<{ key: PendingKey; update: Uint8Array }[]> {
  return savedChangesBy(deleteCount, undefined, artifact, server, ...changes);
}

/** `savedChangesAt` for a page load that recorded what `writer` names on each row. */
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

/** `savedChangesAt` for a page load whose connection carried no count. */
export function savedChanges(
  artifact: string,
  server: Y.Doc,
  ...changes: ((browser: Y.Doc) => void)[]
): Promise<{ key: PendingKey; update: Uint8Array }[]> {
  return savedChangesAt(undefined, artifact, server, ...changes);
}

/**
 * A browser of an earlier page load: it applied `server`, typed `text`, and kept the edit, at the
 * count `deleteCount` of the document's deletes its connection carried, none when it is undefined.
 */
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

/**
 * A tab of legion-envoy-v36.7.0 that applied `server`, made each of `changes` in turn, and kept
 * each as a row of its own in that build's form: keyed by the document's id, with no count, no
 * login and no name (`./pending-raw.ts`).
 */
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

/** A server document holding one heading whose `id` is empty, as the server writes a heading. */
export function serverWithHeading(clientId: number): Y.Doc {
  const server = new Y.Doc();
  server.clientID = clientId;
  const heading = new Y.XmlElement("heading");
  heading.setAttribute("id", "");
  heading.insert(0, [new Y.XmlText("Plan")]);
  server.getXmlFragment("prosemirror").insert(0, [heading]);
  return server;
}

/** Stamps the heading's id from its text, as the editor's heading-id plugin does on every load. */
export function stampHeadingId(doc: Y.Doc): void {
  const heading = doc.getXmlFragment("prosemirror").get(0);
  if (!(heading instanceof Y.XmlElement)) {
    throw new Error("the document's first block is a heading");
  }
  heading.setAttribute("id", "plan");
}

/** Types a paragraph after the heading, as a person does in a writable document. */
export function typeParagraph(doc: Y.Doc): void {
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText("Typed.")]);
  doc.getXmlFragment("prosemirror").insert(1, [paragraph]);
}

/** The text of the document's first paragraph, where these tests type. */
export function paragraphText(doc: Y.Doc): Y.XmlText {
  const paragraph = doc.getXmlFragment("prosemirror").get(0);
  const text = paragraph instanceof Y.XmlElement ? paragraph.get(0) : undefined;
  if (!(text instanceof Y.XmlText)) {
    throw new Error("the document's first block is a paragraph of text");
  }
  return text;
}

/** Types `text` at the end of the first paragraph, opening one in an empty document. */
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

/** A server document holding one paragraph of `text`. */
export function serverWith(text: string, clientId: number): Y.Doc {
  const server = new Y.Doc();
  server.clientID = clientId;
  typeInto(server, text);
  return server;
}

/** A browser document of Yjs client `clientId` that holds what `base` holds. */
export function browserDoc(clientId: number, base: Y.Doc): Y.Doc {
  const doc = new Y.Doc();
  doc.clientID = clientId;
  Y.applyUpdate(doc, Y.encodeStateAsUpdate(base), SERVER);
  return doc;
}

/** The update `change` makes to `doc` as one local transaction of `origin`. */
export function changeOf(doc: Y.Doc, change: (doc: Y.Doc) => void, origin?: unknown): Uint8Array {
  let update: Uint8Array | undefined;
  const capture = (emitted: Uint8Array) => {
    update = emitted;
  };
  doc.on("update", capture);
  doc.transact(() => change(doc), origin);
  doc.off("update", capture);
  if (update === undefined) {
    throw new Error("a local change emits an update");
  }
  return update;
}

/** Appends a paragraph of `text`: the block a refused update inserts in the refusal rows. */
export function appendParagraph(doc: Y.Doc, text: string): void {
  const fragment = doc.getXmlFragment("prosemirror");
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText(text)]);
  fragment.insert(fragment.length, [paragraph]);
}

/** Appends a block of type `type` whose id is `id`, holding one paragraph of `text`. */
export function appendBlock(doc: Y.Doc, type: string, id: string, text: string): void {
  const paragraph = new Y.XmlElement("paragraph");
  paragraph.insert(0, [new Y.XmlText(text)]);
  const block = new Y.XmlElement(type);
  block.setAttribute("blockId", id);
  block.insert(0, [paragraph]);
  const fragment = doc.getXmlFragment("prosemirror");
  fragment.insert(fragment.length, [block]);
}

/** Whether `update` carries a struct of `client` at `clock` or past it. */
export function carries(update: Uint8Array, client: number, clock = 0): boolean {
  return Y.decodeUpdate(update).structs.some(
    (struct) =>
      !(struct instanceof Y.Skip) &&
      struct.id.client === client &&
      struct.id.clock + struct.length > clock
  );
}
