/**
 * The witness records under fixtures/structural-carry (README.md there says where each comes from
 * and what it holds), read and replayed for the suites that use them.
 */

import { readFileSync } from "node:fs";
import { join } from "node:path";
import * as Y from "yjs";

export const FIXTURES = join(import.meta.dir, "fixtures", "structural-carry");

/** Saved from the witness's K-tab b-offline row once a real run produces its reconnect frames. */
export const SYNC_STEP2_CAPTURE = "K-tab-b-offline-1-process.json";

export interface Frame {
  direction: "in" | "out";
  at: number;
  fate: string;
  hex: string;
  step?: "update" | "step2";
}

export interface Capture {
  document: string;
  heading: string;
  seed: string;
  pages: Record<string, { client: number; frames: Frame[] }>;
  events: { at: number; what: string }[];
  tree: RecordNode;
}

/** A node of a record's tree: the shape the record writes `.merged.tree` in. */
export interface RecordNode {
  type: string;
  attrs?: Record<string, unknown>;
  content?: RecordNode[];
  text?: string;
  marks?: { type: string; attrs?: Record<string, unknown> }[];
}

export function readCapture(file: string): Capture {
  return JSON.parse(readFileSync(join(FIXTURES, file), "utf8")) as Capture;
}

/** The bytes `hex` writes, refusing a string that is not canonical lower-case hex of even length. */
export function bytes(hex: string): Uint8Array {
  if (hex.length % 2 !== 0 || !/^[0-9a-f]*$/.test(hex)) {
    throw new Error(`not canonical lower-case hex: ${hex.slice(0, 24)}…`);
  }
  return Buffer.from(hex, "hex");
}

/**
 * `page`'s frames in the order the page applied them. An outgoing frame is the page's own local
 * edit at its own moment, even if a sever left it never sent. A never-sent incoming frame never
 * reached the page and is skipped. Every other incoming frame reached the page when the harness
 * released its incoming frames, the first such release at or after the frame's moment.
 */
function pageOrder(capture: Capture, page: string): Frame[] {
  const releases = capture.events
    .filter(({ what }) => what === `released ${page}'s incoming frames`)
    .map(({ at }) => at)
    .sort((a, b) => a - b);
  const severs = capture.events
    .filter(({ what }) => what === `severed ${page}'s connections while its step was held`)
    .map(({ at }) => at);
  const placed = capture.pages[page].frames.flatMap((frame, index) => {
    if (frame.fate === "never sent" && severs.some((at) => at >= frame.at)) {
      return frame.direction === "out" ? [{ at: frame.at, frame, index }] : [];
    }
    if (frame.fate !== "released") {
      throw new Error(`${page}'s frame of ${frame.at} has the fate ${frame.fate}, not released`);
    }
    if (frame.direction === "out") return [{ at: frame.at, frame, index }];
    const release = releases.find((at) => at >= frame.at);
    if (release === undefined) {
      throw new Error(`${page}'s incoming frame of ${frame.at} has no release at or after it`);
    }
    return [{ at: release, frame, index }];
  });
  return placed.sort((a, b) => a.at - b.at || a.index - b.index).map(({ frame }) => frame);
}

const OWN_EDIT = "the page's own edit";
const FROM_SERVER = "the server";

/**
 * A bare document, with no editor and so no carry, that takes the page's client, the seed, and
 * the page's frames in the order it applied them. `Y.applyUpdate` marks the transaction it runs in
 * remote, the page's own outer one too (yjs src/utils/encoding.js, readUpdateV2), and Yjs gives a
 * document whose own client's clock moved under a remote transaction a new client, taking it for a
 * clash of client IDs (src/utils/Transaction.js:357-359). So an outgoing frame runs inside the
 * page's own transaction, which marks itself local again before it ends. `seeded`, when given,
 * sees the document once it holds the seed, before the page's first frame.
 */
export function replay(capture: Capture, page: string, seeded?: (doc: Y.Doc) => void): Y.Doc {
  const doc = new Y.Doc();
  doc.clientID = capture.pages[page].client;
  Y.applyUpdate(doc, bytes(capture.seed), FROM_SERVER);
  seeded?.(doc);
  for (const frame of pageOrder(capture, page)) {
    const update = bytes(frame.hex);
    if (frame.direction === "in") {
      Y.applyUpdate(doc, update, FROM_SERVER);
      continue;
    }
    doc.transact((transaction) => {
      Y.applyUpdate(doc, update, OWN_EDIT);
      transaction.local = true;
    }, OWN_EDIT);
  }
  return doc;
}
