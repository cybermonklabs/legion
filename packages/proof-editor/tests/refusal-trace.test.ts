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

const PAGE_EDIT = { pageEdit: true };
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
  readField(decoder);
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
    throw new Error(`could not read captured trace ${path}: ${String(error)}`);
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

function applyOwnEdit(doc: Y.Doc, update: Uint8Array): void {
  const own = doc.clientID;
  doc.clientID = own === APPLYING_CLIENT ? APPLYING_CLIENT - 1 : APPLYING_CLIENT;
  try {
    Y.applyUpdate(doc, update, PAGE_EDIT);
  } finally {
    doc.clientID = own;
  }
}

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
    onChange() {},
    remoteOrigin: SERVER,
    send() {},
    store: Promise.resolve(store),
  });
  cleanups.push(() => sync.destroy());
  sync.authenticated(false);
  await sync.synced();

  applyOwnEdit(doc, a);
  applyOwnEdit(doc, r);
  const c = changeOf(doc, (target) => typeInto(target, " c"));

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
  scene.sync.socketOpened();
  scene.sync.frameWritten(step2.raw);

  const outcome = await playRefusalFromTrace(trace, step2.index, scene.sync);
  await expectSceneParked(scene, outcome);
});
