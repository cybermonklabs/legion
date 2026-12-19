/**
 * The pending-edit store's sync (`../src/pending-sync.ts`) and the transport's refusal-message
 * parser (`refusalSeed`, `../src/transport.ts`), driven with the frames Dispatch's real server
 * wrote when it refused a page's edit: `edit-refused.trace` and `step2-refused.trace` under
 * `packages/envoy/cmd/dispatch/testdata/status-frames/`, captured by
 * `TestCaptureTheStatusFrameFixtures` (`packages/envoy/internal/dispatch/docs/status_frames_capture_test.go`).
 *
 * Each trace holds, one item per line: comments starting with `#` (the trace's name first, then
 * its capture commit and ygo version); `sent <hex>` and `read <hex>` lines for every binary
 * websocket message, in lowercase hex; right after the `read` line of each stateless message the
 * room sent, a `stateless <payload>` line whose payload is encoded as a JSON string (`JSON.parse`
 * reads back the message's UTF-8 VarString payload); one `end` line (`end open`, `end closed` when
 * the connection ended with no close frame, or `end closed <code> <reason>` when the room closed
 * with a close frame); and `expect <state>` lines after it.
 */

import { afterEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { MessageType } from "@hocuspocus/provider";
import {
  DOCUMENT_TOO_LARGE_CLOSE_CODE,
  DOCUMENT_UPDATE_REFUSED_CLOSE_REASON,
  DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX,
} from "@legion/contracts/dispatch-api-limits";
import { createDecoder, readVarString, readVarUint } from "lib0/decoding";
import { messageYjsSyncStep1, messageYjsSyncStep2, messageYjsUpdate } from "y-protocols/sync";
import * as Y from "yjs";

import { newFormKey, type PendingEdits, type PendingKey } from "../src/pending-edits";
import { type PendingSync, type RefusalOutcome, startPendingSync } from "../src/pending-sync";
import { FRAGMENT_NAME } from "../src/roots";
import { readField } from "../src/sync-wire";
import { refusalSeed } from "../src/transport";
import { withFakeIndexedDB } from "./fake-indexeddb";
import {
  artifactId,
  browserDoc,
  changeOf,
  closeStores,
  noHeldBlocks,
  rowsOf,
  SERVER,
  sortedKeys,
  storedRow,
  storeFor,
  typeInto,
} from "./pending-fixture";

withFakeIndexedDB();

const cleanups: (() => void)[] = [];
afterEach(() => {
  for (const cleanup of cleanups.splice(0)) {
    cleanup();
  }
  closeStores();
});

const TRACES_DIR = new URL("../../envoy/cmd/dispatch/testdata/status-frames/", import.meta.url);
const LOWERCASE_HEX = /^[0-9a-f]+$/;
const CLOSE_FRAME_END = /^closed (\d+) ([!-~]+)$/;

/** The origin of an edit from the trace applied as this page's own local change. */
const PAGE_EDIT = { pageEdit: true };
/** Yjs clients that stand in for the other tabs of the scene (B and D), and a temporary id held
 *  only while applying the trace's own updates to the page's document (`applyOwnEdit`). */
const OTHER_ON_REFUSED = 5001;
const OTHER_INDEPENDENT = 5002;
const APPLYING_CLIENT = 0x7fffffff;

interface SyncPayload {
  kind: number;
  update: Uint8Array;
}

interface ParsedMessage {
  type: number;
  sync?: SyncPayload;
  stateless?: string;
  applied?: boolean;
}

type TraceItem =
  | { kind: "sent" | "read"; raw: Uint8Array; message: ParsedMessage }
  | { kind: "stateless"; payload: string };

interface TraceEnd {
  closed: boolean;
  code?: number;
  reason?: string;
}

interface RefusalTrace {
  name: string;
  path: string;
  items: TraceItem[];
  end: TraceEnd;
}

function decodeHex(hex: string, path: string, lineNumber: number): Uint8Array {
  if (hex.length === 0 || hex.length % 2 !== 0 || !LOWERCASE_HEX.test(hex)) {
    throw new Error(`${path}:${lineNumber}: message bytes are not lowercase hex`);
  }
  return Uint8Array.from(Buffer.from(hex, "hex"));
}

function readMessage(raw: Uint8Array, path: string, lineNumber: number): ParsedMessage {
  const decoder = createDecoder(raw);
  readField(decoder); // the document's artifact id
  const type = readVarUint(decoder);
  switch (type) {
    case MessageType.Sync: {
      const kind = readVarUint(decoder);
      if (
        kind !== messageYjsSyncStep1 &&
        kind !== messageYjsSyncStep2 &&
        kind !== messageYjsUpdate
      ) {
        throw new Error(`${path}:${lineNumber}: unknown sync sub-kind ${kind}`);
      }
      const update = readField(decoder);
      if (decoder.pos !== raw.length) {
        throw new Error(`${path}:${lineNumber}: trailing bytes after sync message`);
      }
      return { sync: { kind, update }, type };
    }
    case MessageType.Stateless: {
      const stateless = readVarString(decoder);
      if (decoder.pos !== raw.length) {
        throw new Error(`${path}:${lineNumber}: trailing bytes after stateless message`);
      }
      return { stateless, type };
    }
    case MessageType.SyncStatus: {
      const flag = readVarUint(decoder);
      if ((flag !== 0 && flag !== 1) || decoder.pos !== raw.length) {
        throw new Error(`${path}:${lineNumber}: malformed SyncStatus flag ${flag}`);
      }
      return { applied: flag === 1, type };
    }
    default:
      return { type };
  }
}

function readEndLine(rest: string, path: string, lineNumber: number): TraceEnd {
  if (rest === "open") {
    return { closed: false };
  }
  if (rest === "closed") {
    return { closed: true };
  }
  const match = CLOSE_FRAME_END.exec(rest);
  if (match === null) {
    throw new Error(`${path}:${lineNumber}: unrecognized end line "end ${rest}"`);
  }
  const code = Number(match[1]);
  const reason = match[2];
  return { closed: true, code, reason };
}

function readTrace(name: string): RefusalTrace {
  const path = fileURLToPath(new URL(`${name}.trace`, TRACES_DIR));
  let text: string;
  try {
    text = readFileSync(path, "utf8");
  } catch (error) {
    throw new Error(
      `could not read captured trace ${path} (run TestCaptureTheStatusFrameFixtures in packages/envoy/internal/dispatch/docs): ${String(error)}`
    );
  }
  const lines = text.endsWith("\n") ? text.slice(0, -1).split("\n") : text.split("\n");
  const items: TraceItem[] = [];
  let end: TraceEnd | undefined;
  let owedStateless: string | undefined;

  lines.forEach((line, offset) => {
    const lineNumber = offset + 1;
    const space = line.indexOf(" ");
    const word = space === -1 ? line : line.slice(0, space);
    const rest = space === -1 ? "" : line.slice(space + 1);
    if (owedStateless !== undefined && word !== "stateless") {
      throw new Error(
        `${path}:${lineNumber}: stateless message on line ${lineNumber - 1} has no stateless line after it`
      );
    }
    if (lineNumber === 1) {
      if (line !== `# status-frames trace ${name}`) {
        throw new Error(
          `${path}:1: expected "# status-frames trace ${name}", got ${JSON.stringify(line)}`
        );
      }
      return;
    }
    if (line.startsWith("#")) {
      return;
    }
    switch (word) {
      case "sent":
      case "read": {
        if (end !== undefined) {
          throw new Error(`${path}:${lineNumber}: message after the end line`);
        }
        const raw = decodeHex(rest, path, lineNumber);
        const message = readMessage(raw, path, lineNumber);
        items.push({ kind: word, message, raw });
        if (word === "read" && message.type === MessageType.Stateless) {
          owedStateless = message.stateless;
        }
        return;
      }
      case "stateless": {
        if (owedStateless === undefined) {
          throw new Error(
            `${path}:${lineNumber}: stateless line without a preceding stateless read`
          );
        }
        let payload: unknown;
        try {
          payload = JSON.parse(rest);
        } catch (error) {
          throw new Error(
            `${path}:${lineNumber}: stateless payload is not a JSON string: ${String(error)}`
          );
        }
        if (typeof payload !== "string" || payload !== owedStateless) {
          throw new Error(
            `${path}:${lineNumber}: stateless line does not match the preceding message's payload`
          );
        }
        items.push({ kind: "stateless", payload });
        owedStateless = undefined;
        return;
      }
      case "end": {
        if (end !== undefined) {
          throw new Error(`${path}:${lineNumber}: second end line`);
        }
        end = readEndLine(rest, path, lineNumber);
        return;
      }
      case "expect": {
        if (end === undefined) {
          throw new Error(`${path}:${lineNumber}: expect line before the end line`);
        }
        return;
      }
      default:
        throw new Error(`${path}:${lineNumber}: unrecognized trace line ${JSON.stringify(line)}`);
    }
  });

  if (owedStateless !== undefined) {
    throw new Error(`${path}: trace ended without a stateless line after its stateless message`);
  }
  if (end === undefined) {
    throw new Error(`${path}: trace has no end line`);
  }
  return { end, items, name, path };
}

/** The sent sync frames the room answers with a SyncStatus (SyncStep2 or Update), with each frame's
 *  index in `trace.items`. */
function sentSyncFrames(
  trace: RefusalTrace,
  syncKind: number
): { index: number; raw: Uint8Array; update: Uint8Array }[] {
  const frames: { index: number; raw: Uint8Array; update: Uint8Array }[] = [];
  trace.items.forEach((item, index) => {
    if (item.kind === "sent" && item.message.sync?.kind === syncKind) {
      frames.push({ index, raw: item.raw, update: item.message.sync.update });
    }
  });
  return frames;
}

/** The document the room sent the page before `beforeIndex`: every SyncStep2 and Update the room
 *  wrote up to that point, applied in order. */
function roomDocBefore(trace: RefusalTrace, beforeIndex: number): Y.Doc {
  const room = new Y.Doc();
  let updates = 0;
  for (let index = 0; index < beforeIndex; index += 1) {
    const item = trace.items[index];
    if (
      item?.kind === "read" &&
      item.message.sync !== undefined &&
      (item.message.sync.kind === messageYjsSyncStep2 ||
        item.message.sync.kind === messageYjsUpdate)
    ) {
      Y.applyUpdate(room, item.message.sync.update, SERVER);
      updates += 1;
    }
  }
  if (updates === 0) {
    throw new Error(
      `${trace.path}: no room document sync message found before item ${beforeIndex}`
    );
  }
  return room;
}

/** The one Yjs client that authored the structs in `update`. */
function soleClientOf(update: Uint8Array, trace: RefusalTrace, what: string): number {
  const clients = [
    ...new Set(
      Y.decodeUpdate(update)
        .structs.filter((struct) => !(struct instanceof Y.Skip))
        .map((struct) => struct.id.client)
    ),
  ];
  if (clients.length !== 1 || clients[0] === undefined) {
    throw new Error(`${trace.path}: ${what} carries ${clients.length} Yjs clients, want 1`);
  }
  return clients[0];
}

/**
 * Splits a `SyncStep2` update that holds one valid edit (A) and then, by the same client at later
 * clocks, a `bullet_list` inserted into a `requirement` (R), into A's update and R's update. The
 * cut is the clock of that `bullet_list` struct read off the update itself, never off the room's
 * refusal message.
 */
function splitStep2AtBulletList(
  room: Y.Doc,
  combined: Uint8Array,
  client: number,
  trace: RefusalTrace
): { a: Uint8Array; r: Uint8Array } {
  const listClocks = Y.decodeUpdate(combined)
    .structs.filter(
      (struct): struct is Y.Item =>
        struct instanceof Y.Item &&
        struct.id.client === client &&
        struct.content instanceof Y.ContentType &&
        struct.content.type instanceof Y.XmlElement &&
        struct.content.type.nodeName === "bullet_list"
    )
    .map((struct) => struct.id.clock);
  if (listClocks.length !== 1 || listClocks[0] === undefined) {
    throw new Error(
      `${trace.path}: SyncStep2 holds ${listClocks.length} bullet_list structs for client ${client}, want 1`
    );
  }
  const cutClock = listClocks[0];
  if (cutClock === 0) {
    throw new Error(
      `${trace.path}: SyncStep2 bullet_list starts at clock 0, leaving no earlier valid edit A`
    );
  }
  const roomState = Y.encodeStateAsUpdate(room);
  const full = new Y.Doc({ gc: false });
  Y.applyUpdate(full, roomState);
  Y.applyUpdate(full, combined);
  const svBeforeList = Y.decodeStateVector(Y.encodeStateVector(full));
  svBeforeList.set(client, cutClock);
  const withA = Y.createDocFromSnapshot(full, Y.createSnapshot(Y.createDeleteSet(), svBeforeList));
  const a = Y.diffUpdate(Y.encodeStateAsUpdate(withA), Y.encodeStateVector(room));
  const r = Y.diffUpdate(combined, Y.encodeStateVector(svBeforeList));
  return { a, r };
}

/**
 * Applies `update`, authored by `doc.clientID` in the captured trace, to `doc` as a local edit of
 * this page. Yjs treats every `Y.applyUpdate` transaction as non-local and reassigns `doc.clientID`
 * whenever a non-local transaction adds structs under `doc.clientID`; holding an unused client id
 * only for the apply keeps the page's id intact so later edits (C) continue the trace's clock.
 */
function applyOwnEdit(doc: Y.Doc, update: Uint8Array): void {
  const own = doc.clientID;
  doc.clientID = own === APPLYING_CLIENT ? APPLYING_CLIENT - 1 : APPLYING_CLIENT;
  try {
    Y.applyUpdate(doc, update, PAGE_EDIT);
  } finally {
    doc.clientID = own;
  }
}

/** Finds the refused `bullet_list` inside the room's `requirement` so another browser (B) can build
 *  a child on it. */
function refusedListIn(doc: Y.Doc, trace: RefusalTrace): Y.XmlElement {
  const fragment = doc.getXmlFragment(FRAGMENT_NAME);
  for (const child of fragment.toArray()) {
    if (!(child instanceof Y.XmlElement) || child.nodeName !== "requirement") {
      continue;
    }
    for (const inner of child.toArray()) {
      if (inner instanceof Y.XmlElement && inner.nodeName === "bullet_list") {
        return inner;
      }
    }
  }
  throw new Error(`${trace.path}: document holds no bullet_list inside a requirement after R`);
}

interface TraceScene {
  artifact: string;
  client: number;
  doc: Y.Doc;
  sync: PendingSync;
  keys: Record<"a" | "b" | "c" | "d" | "r", PendingKey>;
  updates: Record<"a" | "b" | "c" | "d" | "r", Uint8Array>;
  replaced: Parameters<PendingEdits["replace"]>[0][];
}

/**
 * Sets up the five-row refusal scene of `pending-sync.test.ts` from a captured trace's room state
 * and edits A and R: A (valid edit, page's client), R (the trace's refused list in a requirement,
 * same client at later clocks), C (typed by the page's client after R, continuing R's clock), B
 * (another browser's item inserted into R's `bullet_list`), and D (a third browser's edit on the
 * paragraph the room held before R).
 */
async function buildScene(
  trace: RefusalTrace,
  room: Y.Doc,
  client: number,
  a: Uint8Array,
  r: Uint8Array
): Promise<TraceScene> {
  const artifact = artifactId();
  const doc = browserDoc(client, room);

  const replaced: Parameters<PendingEdits["replace"]>[0][] = [];
  const rawStore = await storeFor(artifact, client);
  const store: PendingEdits = {
    ...rawStore,
    replace(change) {
      replaced.push(change);
      return rawStore.replace(change);
    },
  };
  const sync = startPendingSync({
    artifactId: artifact,
    doc,
    heldBlocks: noHeldBlocks,
    onChange() {},
    remoteOrigin: SERVER,
    send() {},
    store: Promise.resolve(store),
  });
  cleanups.push(() => sync.destroy());
  sync.authenticated(false);
  await sync.synced();

  // Apply the trace's A and R as this page's own local edits, then type C with the same client.
  applyOwnEdit(doc, a);
  applyOwnEdit(doc, r);
  const c = changeOf(doc, (target) => typeInto(target, " c"));

  // B builds directly on R's bullet_list; D edits the room's earlier paragraph independently.
  const b = changeOf(browserDoc(OTHER_ON_REFUSED, doc), (other) => {
    const list = refusedListIn(other, trace);
    const item = new Y.XmlElement("list_item");
    const paragraph = new Y.XmlElement("paragraph");
    paragraph.insert(0, [new Y.XmlText("b")]);
    item.insert(0, [paragraph]);
    list.insert(list.length, [item]);
  });
  const d = changeOf(browserDoc(OTHER_INDEPENDENT, room), (other) => typeInto(other, " d"));
  Y.applyUpdate(doc, b, SERVER);
  Y.applyUpdate(doc, d, SERVER);

  const keys = {
    a: newFormKey(artifact, client, 1),
    b: await storedRow(artifact, OTHER_ON_REFUSED, b),
    c: newFormKey(artifact, client, 3),
    d: await storedRow(artifact, OTHER_INDEPENDENT, d),
    r: newFormKey(artifact, client, 2),
  };
  return { artifact, client, doc, keys, replaced, sync, updates: { a, b, c, d, r } };
}

/** Plays the room's refusal answer from `afterIndex` in `trace` to `sync` (stateless refusal
 *  message parsed with the transport's `refusalSeed`, SyncStatus(0) frame, and the 4413
 *  `DOC_UPDATE_REFUSED` close) and returns `sync.refused()`'s outcome. */
async function playRefusalFromTrace(
  trace: RefusalTrace,
  afterIndex: number,
  sync: PendingSync
): Promise<RefusalOutcome> {
  let sawRefusal = false;
  let sawStatusZero = false;
  for (let index = afterIndex + 1; index < trace.items.length; index += 1) {
    const item = trace.items[index];
    if (item === undefined) {
      continue;
    }
    if (item.kind === "stateless") {
      if (!item.payload.startsWith(DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX)) {
        continue;
      }
      const seed = refusalSeed(item.payload.slice(DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX.length));
      if (seed === undefined) {
        throw new Error(
          `${trace.path}: refusalSeed rejected captured payload ${JSON.stringify(item.payload)}`
        );
      }
      sawRefusal = true;
      sync.refusalSeen(seed);
      continue;
    }
    if (item.kind === "read") {
      await sync.frameReceived(item.raw);
      if (item.message.type === MessageType.SyncStatus && item.message.applied === false) {
        sawStatusZero = true;
      }
    }
  }
  if (!sawRefusal) {
    throw new Error(
      `${trace.path}: missing stateless refusal line (${DOCUMENT_UPDATE_REFUSED_MESSAGE_PREFIX}...) after item ${afterIndex + 1}`
    );
  }
  if (!sawStatusZero) {
    throw new Error(`${trace.path}: missing SyncStatus(0) frame after item ${afterIndex + 1}`);
  }
  if (
    !trace.end.closed ||
    trace.end.code !== DOCUMENT_TOO_LARGE_CLOSE_CODE ||
    trace.end.reason !== DOCUMENT_UPDATE_REFUSED_CLOSE_REASON
  ) {
    throw new Error(
      `${trace.path}: expected close ${DOCUMENT_TOO_LARGE_CLOSE_CODE} ${DOCUMENT_UPDATE_REFUSED_CLOSE_REASON}, got ${JSON.stringify(trace.end)}`
    );
  }
  return sync.refused();
}

/** Asserts what a refusal of the scene's R leaves: R, B and C parked in one transaction that
 *  deletes nothing, A and D sendable beside the recovery row, and 3 counted. */
async function expectSceneParked(scene: TraceScene, answered: RefusalOutcome): Promise<void> {
  const { artifact, client, keys, replaced } = scene;
  const recovery = newFormKey(artifact, client, 4);
  expect(answered).toEqual({ changed: true, dropped: 3, kept: 3, keptInTab: 0 });
  expect(replaced).toHaveLength(1);
  expect(sortedKeys(replaced[0]?.park ?? [])).toEqual(sortedKeys([keys.r, keys.b, keys.c]));
  expect(replaced[0]?.add.map((row) => row.kind)).toEqual(["recovery"]);
  expect(sortedKeys(await rowsOf(artifact))).toEqual(
    sortedKeys([keys.a, keys.b, keys.c, keys.d, keys.r, recovery])
  );
  const sendable = (await (await storeFor(artifact, -1)).restoreRows()).map((row) => row.key);
  expect(sortedKeys(sendable)).toEqual(sortedKeys([keys.a, keys.d, recovery]));
}

test("edit-refused.trace, a refused Update in a frame of its own, parks R, B and C in one transaction and keeps A and D", async () => {
  const trace = readTrace("edit-refused");
  const updates = sentSyncFrames(trace, messageYjsUpdate);
  if (updates.length !== 2) {
    throw new Error(
      `${trace.path}: expected 2 sent Update frames (valid edit A then refused list R), found ${updates.length}`
    );
  }
  const [frameA, frameR] = updates as [(typeof updates)[number], (typeof updates)[number]];
  const room = roomDocBefore(trace, frameA.index);
  const client = soleClientOf(frameR.update, trace, "refused Update R");
  if (soleClientOf(frameA.update, trace, "earlier Update A") !== client) {
    throw new Error(`${trace.path}: Update A and Update R were not authored by one client`);
  }

  const scene = await buildScene(trace, room, client, frameA.update, frameR.update);
  // A went out on an earlier socket that dropped before its answer; R goes out in a frame of its
  // own on the refused socket. Both are the trace's exact frame bytes.
  scene.sync.socketOpened();
  scene.sync.frameWritten(frameA.raw);
  scene.sync.socketOpened();
  scene.sync.frameWritten(frameR.raw);

  const outcome = await playRefusalFromTrace(trace, frameR.index, scene.sync);
  await expectSceneParked(scene, outcome);
});

test("step2-refused.trace, a refused reconnect SyncStep2 that holds A and R, parks R, B and C in one transaction and keeps A and D", async () => {
  const trace = readTrace("step2-refused");
  const step2s = sentSyncFrames(trace, messageYjsSyncStep2);
  if (step2s.length !== 1) {
    throw new Error(
      `${trace.path}: expected 1 sent SyncStep2 frame holding A and R, found ${step2s.length}`
    );
  }
  const [step2] = step2s as [(typeof step2s)[number]];
  const room = roomDocBefore(trace, step2.index);
  const client = soleClientOf(step2.update, trace, "refused SyncStep2");
  const { a, r } = splitStep2AtBulletList(room, step2.update, client, trace);

  const scene = await buildScene(trace, room, client, a, r);
  // On reconnect the page writes one SyncStep2 frame (covering every recorded row so far); playing
  // the trace's SyncStep2, stateless refusal, SyncStatus(0) and close drives the same park.
  scene.sync.socketOpened();
  scene.sync.frameWritten(step2.raw);

  const outcome = await playRefusalFromTrace(trace, step2.index, scene.sync);
  await expectSceneParked(scene, outcome);
});
