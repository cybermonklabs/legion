import { ySyncPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import { type MoveElement, type MoveItemId, readMovedElements } from "./move-snapshot";

export interface OutlineMoveRecord {
  source: readonly MoveElement[];
  destination: readonly MoveElement[];
}

interface MoveCapture {
  updates?: Uint8Array[] | undefined;
  finish: (update: Uint8Array, record: OutlineMoveRecord | undefined) => void;
}

const captures = new WeakMap<Y.Doc, MoveCapture>();

export function registerOutlineMoveCapture(doc: Y.Doc, finish: MoveCapture["finish"]): () => void {
  if (captures.has(doc)) throw new Error("The document already has a move capture");
  const capture = { finish };
  captures.set(doc, capture);
  return () => {
    if (captures.get(doc) === capture) captures.delete(doc);
  };
}

export function capturingOutlineMove(doc: Y.Doc): boolean {
  return captures.get(doc)?.updates !== undefined;
}

export function collectOutlineMoveUpdate(doc: Y.Doc, update: Uint8Array): boolean {
  const updates = captures.get(doc)?.updates;
  if (updates === undefined) return false;
  updates.push(update);
  return true;
}

function sameId(left: MoveItemId, right: MoveItemId): boolean {
  return left.client === right.client && left.clock === right.clock;
}

function pairedOwners(
  before: readonly MoveElement[],
  after: readonly MoveElement[]
): OutlineMoveRecord | undefined {
  const byBlock = new Map(before.map((element) => [element.blockId, element]));
  const source: MoveElement[] = [];
  const destination: MoveElement[] = [];
  for (const next of after) {
    const previous = byBlock.get(next.blockId);
    if (previous === undefined) continue;
    if (
      sameId(previous.owner, next.owner) &&
      previous.textSlots.length === next.textSlots.length &&
      previous.textSlots.every((slot, index) => sameId(slot.owner, next.textSlots[index].owner))
    ) {
      continue;
    }
    source.push(previous);
    destination.push(next);
  }
  return source.length > 0 ? { source, destination } : undefined;
}

export function captureOutlineMove<T>(
  state: Parameters<typeof ySyncPluginKey.getState>[0],
  dispatch: () => T
): T {
  const fragment = ySyncPluginKey.getState(state)?.binding.type as Y.XmlFragment | undefined;
  const doc = fragment?.doc;
  const capture = doc === undefined || doc === null ? undefined : captures.get(doc);
  if (capture === undefined || fragment === undefined || capture.updates !== undefined) {
    return dispatch();
  }
  const source = readMovedElements(fragment);
  const updates: Uint8Array[] = [];
  capture.updates = updates;
  try {
    return dispatch();
  } finally {
    capture.updates = undefined;
    if (updates.length > 0) {
      capture.finish(Y.mergeUpdates(updates), pairedOwners(source, readMovedElements(fragment)));
    }
  }
}
