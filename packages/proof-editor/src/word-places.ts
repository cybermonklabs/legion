import * as Y from "yjs";

import type { StandsAt, WordPlace } from "./lost-words-store";
import { FRAGMENT_NAME } from "./roots";

const BLOCK_ID = "blockId";

export const idText = (client: number, clock: number): string => `${client}:${clock}`;

function standing(item: Y.Item | null, towards: "left" | "right"): Y.Item | null {
  let at = item;
  while (at?.deleted) at = at[towards];
  return at;
}

function blockIdOfItem(item: Y.Item | null): string | undefined {
  const type = item?.content instanceof Y.ContentType ? item.content.type : undefined;
  const set = type instanceof Y.XmlElement ? type._map.get(BLOCK_ID)?.content : undefined;
  const id: unknown = set instanceof Y.ContentAny ? set.arr.at(-1) : undefined;
  return typeof id === "string" && id !== "" ? id : undefined;
}

export function parentItem(item: Y.Item): Y.Item | null {
  return (item.parent as Y.XmlFragment | Y.XmlElement | Y.XmlText)._item;
}

export function topBlock(text: Y.Item): Y.Item {
  let top = text;
  for (let item: Y.Item | null = text; item !== null; item = parentItem(item)) top = item;
  return top;
}

export function placeOf(top: Y.Item): WordPlace {
  const own = blockIdOfItem(top);
  const after = blockIdOfItem(standing(top.left, "left"));
  const before = blockIdOfItem(standing(top.right, "right"));
  return {
    ...(own === undefined ? {} : { own }),
    ...(after === undefined ? {} : { after }),
    ...(before === undefined ? {} : { before }),
  };
}

function itemOf(doc: Y.Doc, block: string): Y.Item | undefined {
  const [client = 0, clock = 0] = block.split(":").map(Number);
  if (clock >= Y.getState(doc.store, client)) return undefined;
  const struct: Y.Item | Y.GC = Y.getItem(doc.store, Y.createID(client, clock));
  return struct instanceof Y.Item && struct.parent === doc.getXmlFragment(FRAGMENT_NAME)
    ? struct
    : undefined;
}

export function neighboursNow(doc: Y.Doc, block: string): WordPlace {
  const item = itemOf(doc, block);
  return item === undefined ? {} : placeOf(item);
}

export function inDocumentOrder(doc: Y.Doc, texts: ReadonlySet<Y.XmlText>): Y.XmlText[] {
  const around = new Set<Y.Item>();
  for (const text of texts) {
    for (let item = text._item; item !== null; item = parentItem(item)) around.add(item);
  }
  const ordered: Y.XmlText[] = [];
  const visit = (start: Y.Item | null): void => {
    for (let item = start; item !== null; item = item.right) {
      if (!around.has(item)) continue;
      const { type } = item.content as Y.ContentType;
      if (type instanceof Y.XmlText) ordered.push(type);
      else visit(type._start);
    }
  };
  visit(doc.getXmlFragment(FRAGMENT_NAME)._start);
  return ordered;
}

export function blocksOf(doc: Y.Doc): StandsAt {
  const starts = new Map<Y.Item, number>();
  let length = 0;
  for (let item = doc.getXmlFragment(FRAGMENT_NAME)._start; item !== null; item = item.right) {
    starts.set(item, length);
    length += item.length;
  }
  return (block) => {
    const item = itemOf(doc, block);
    const start = item === undefined ? undefined : starts.get(item);
    return item === undefined || start === undefined
      ? undefined
      : start + Number(block.split(":")[1]) - item.id.clock;
  };
}

export function pathIn(top: Y.Item, letter: Y.Item): number[] {
  const path: number[] = [];
  for (let item: Y.Item | null = letter; item !== null && item !== top; item = parentItem(item)) {
    let before = 0;
    for (let left = item.left; left !== null; left = left.left) before += left.length;
    path.unshift(before);
  }
  return path;
}

export function comparePaths(left: readonly number[] = [], right: readonly number[] = []): number {
  const differs = left.findIndex((index, depth) => index !== right[depth]);
  return differs === -1 ? 0 : (left[differs] ?? 0) - (right[differs] ?? 0);
}
