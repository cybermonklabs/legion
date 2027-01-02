import * as Y from "yjs";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";

export interface MoveItemId {
  client: number;
  clock: number;
}

export interface MoveTextRun {
  start: MoveItemId;
  length: number;
}

export interface MoveTextSlot {
  index: number;
  owner: MoveItemId;
  runs: readonly MoveTextRun[];
}

export interface MoveElement {
  blockId: string;
  owner: MoveItemId;
  kind: string;
  children: readonly MoveItemId[];
  textSlots: readonly MoveTextSlot[];
}

type XmlChild = Y.XmlElement | Y.XmlText | Y.XmlHook;

function copyItemId(id: Y.ID): MoveItemId {
  return { client: id.client, clock: id.clock };
}

function ownerOf(child: XmlChild): MoveItemId {
  const { type: owner } = Y.createRelativePositionFromTypeIndex(child, 0, -1);
  if (owner === null) throw new Error("A moved XML child has no Yjs owner item");
  return copyItemId(owner);
}

function readTextRuns(text: Y.XmlText): readonly MoveTextRun[] {
  const runs: MoveTextRun[] = [];
  for (const item of Y.getTypeChildren(text)) {
    if (!item.deleted && item.content instanceof Y.ContentString) {
      runs.push({ start: copyItemId(item.id), length: item.length });
    }
  }
  return runs;
}

function readElement(
  element: Y.XmlElement,
  blockId: string,
  children: readonly XmlChild[]
): MoveElement {
  const childOwners: MoveItemId[] = [];
  const textSlots: MoveTextSlot[] = [];
  for (const [index, child] of children.entries()) {
    const owner = ownerOf(child);
    childOwners.push(owner);
    if (child instanceof Y.XmlText) textSlots.push({ index, owner, runs: readTextRuns(child) });
  }
  return {
    blockId,
    owner: ownerOf(element),
    kind: element.nodeName,
    children: childOwners,
    textSlots,
  };
}

export function readMovedElements(fragment: Y.XmlFragment): readonly MoveElement[] {
  const seen = new Set<string>();
  const elements: MoveElement[] = [];
  function visit(children: readonly XmlChild[]): void {
    for (const child of children) {
      if (!(child instanceof Y.XmlElement)) continue;
      const blockId = child.getAttribute(BLOCK_ID_ATTR);
      const childNodes = child.toArray();
      if (typeof blockId === "string" && blockId !== "") {
        if (seen.has(blockId)) throw new Error(`Duplicate block ID in move snapshot: ${blockId}`);
        seen.add(blockId);
        elements.push(readElement(child, blockId, childNodes));
      }
      visit(childNodes);
    }
  }
  visit(fragment.toArray());
  return elements;
}
