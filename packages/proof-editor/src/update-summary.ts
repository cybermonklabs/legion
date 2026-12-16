/**
 * What Yjs updates change in a document, as the view of kept rows says it: the text they insert,
 * whether they delete text, and whether they change formatting, read by decoding them with Yjs.
 *
 * The inserted text is the text the updates insert and do not delete. Each item they carry, of any
 * client, is placed among the others by its left and right origins, as Yjs places it: after its
 * left origin where that is one of their items, among items with the same left origin by Yjs's
 * rule, else just before its right origin where that is one of them. An item with neither origin
 * among them starts a run of its own: the updates cannot place one run against another, because
 * they do not carry the text between them. Runs follow the order of the updates that first carry
 * them, then the order of their first item's clock, each on a line of its own. So a run reads as
 * the page last showed it, also where a person typed inside their own earlier typing and where a
 * restore saved a row again.
 *
 * A format of text changes formatting only where its run holds no other format of the same key:
 * two in one run bound text the updates insert, as typing with a mark writes it, the editor's
 * authorship mark among them. An attribute changes formatting only on an element the updates do
 * not insert, and not where the editor derives or stamps it (`derivesAttribute`,
 * `stampsAttribute`); a record of a root map, the margin's, is neither text nor formatting.
 *
 * A delete names the item it removes, and an attribute's new value the value it replaces, not what
 * that item held or which attribute it was. A delete of an item the updates carry takes back
 * their own insert. Every other such item is read in the document the page holds (`current`),
 * where it has one. Without it, a delete reads as deleted text and a replaced value names nothing,
 * and the summary is not exact (`exact`). Read against the document:
 *
 * - Only characters are deleted text. Yjs deletes the formats around text it deletes
 *   (`cleanupFormattingGap`), and a block's attributes and children with the block, so a deleted
 *   format counts as formatting only where neither nearest character beside it is deleted too,
 *   and a deleted attribute only where its element stays.
 * - y-prosemirror writes a split, a join and a change of a block's type as a delete of the block's
 *   text and an insert of the same text beside that block. A run of deleted characters that the
 *   updates insert again in the same order moved, in those three shapes alone (`movesInto`): it
 *   is neither inserted nor deleted, and the move changes formatting where the block that takes
 *   it differs from the block it left by its type or by an attribute a person sets. Text deleted
 *   in one block and typed anywhere else is a delete and an insert.
 * - An item the document already holds, as a stored row whose receipt never came back, changes
 *   nothing; where every change is so, the summary says so (`alreadyHeld`).
 */

import * as Y from "yjs";

import { derivesAttribute, stampsAttribute } from "./sync-wire";

export interface UpdateSummary {
  /** The updates insert text they do not delete again. */
  insertsText: boolean;
  /** The updates delete text that they do not carry themselves. */
  deletesText: boolean;
  /** The updates set or remove a format of existing text, or an attribute of an existing element,
   *  or move text into a block of another type. */
  changesFormatting: boolean;
  /** The text they insert and do not delete, each run on a line of its own. */
  insertedText: string;
  /** Whether each change is read whole: false where a delete or a replaced value names an item the
   *  updates do not carry, and no document holding it was given. */
  exact: boolean;
  /** Whether the document given already holds every change of the updates. */
  alreadyHeld: boolean;
}

/** One clock of an item of a sequence: the unit Yjs's origins point at. */
interface Unit {
  left: string | null;
  right: string | null;
  client: number;
  /** This unit's own clock, which orders the units of one client. */
  clock: number;
  /** The character this unit inserts, or undefined for what is not text: a format, an element. */
  character: string | undefined;
  /** The key of the format this unit is, or undefined for what is no format. */
  format: string | undefined;
  /** The item that holds this unit, where the encoding names it: one whose item has no origin. */
  parent: string | undefined;
  /** The index of the first update that carries it. */
  update: number;
}

/** A value of an attribute the updates set: a first set names its key, its value and its element,
 *  or null for a root map's; a later one names only the value it replaces. */
type AttributeSet =
  | { id: string; key: string; value: unknown; element: string | null }
  | { id: string; replaces: string };

/** A block as a move compares it: its type and its attributes. */
interface Block {
  nodeName: string;
  attributes: Record<string, unknown>;
}

/** A run of text the updates insert: its text, whether its text node is one they insert, and the
 *  block that holds it, where the document given says; its element's item, whether the updates
 *  insert that element and, where they do, its origins; and whether the run goes at the end of a
 *  text the document holds. */
interface InsertedRun {
  text: string;
  newText: boolean;
  block: Block | undefined;
  element: string | undefined;
  elementNew: boolean;
  elementOrigin: string | undefined;
  elementRightOrigin: string | undefined;
  atEnd: boolean;
}

/** A run of characters the updates delete that the document holds, one text's in its order: its
 *  text, that text node's item, the block that holds it and that block's item, and whether the
 *  run is the tail of its text. */
interface DeletedRun {
  text: string;
  textItem: Y.Item | null;
  block: Block | undefined;
  element: Y.Item | null;
  tail: boolean;
}

const idOf = (client: number, clock: number): string => `${client}:${clock}`;

/** What stands in an inserted run for text that moved into it. */
const MOVED = "\u0000";

/** The struct `current` holds at `id`, or undefined where it holds none. */
function heldAt(current: Y.Doc, id: string): Y.Item | Y.GC | undefined {
  const [client = 0, clock = 0] = id.split(":").map(Number);
  if (Y.getState(current.store, client) <= clock) {
    return undefined;
  }
  return Y.getItem(current.store, Y.createID(client, clock));
}

/** Whether a value of attribute `key` of `parent` is formatting: an attribute of an element that
 *  the editor neither derives nor stamps. */
function formatsElement(parent: unknown, key: string): boolean {
  return (
    parent instanceof Y.XmlElement &&
    !stampsAttribute(key) &&
    !derivesAttribute(parent.nodeName, key)
  );
}

/** `element` as a move compares it, or undefined where it is no element. */
function blockOf(element: unknown): Block | undefined {
  return element instanceof Y.XmlElement
    ? { attributes: element.getAttributes(), nodeName: element.nodeName }
    : undefined;
}

/** Whether two blocks have one type and the same attributes a person sets. */
function sameBlock(left: Block, right: Block): boolean {
  const set = ({ attributes, nodeName }: Block) =>
    JSON.stringify(
      Object.entries(attributes)
        .filter(([key]) => !stampsAttribute(key) && !derivesAttribute(nodeName, key))
        .sort(([one], [other]) => one.localeCompare(other))
    );
  return left.nodeName === right.nodeName && set(left) === set(right);
}

/** Whether the nearest character on either side of format `item` is one the updates delete. */
function bordersDeletedText(item: Y.Item, deleted: ReadonlySet<string>): boolean {
  const passes = (next: Y.Item): boolean => next.deleted || next.content instanceof Y.ContentFormat;
  let left = item.left;
  while (left !== null && passes(left)) left = left.left;
  if (left !== null && deleted.has(idOf(left.id.client, left.id.clock + left.length - 1))) {
    return true;
  }
  let right = item.right;
  while (right !== null && passes(right)) right = right.right;
  return right !== null && deleted.has(idOf(right.id.client, right.id.clock));
}

/** The runs of characters of `chars` that `current` holds, each one text's, in document order. */
function deletedRuns(current: Y.Doc, chars: ReadonlySet<string>): DeletedRun[] {
  const runs: DeletedRun[] = [];
  // A shared type, read through the two members Yjs keeps on every one: its first item, and the
  // item that holds it.
  const visit = (type: { _start: Y.Item | null; _item: Y.Item | null }): void => {
    const element = (type._item?.parent as { _item: Y.Item | null } | null | undefined)?._item;
    let text = "";
    const close = (tail: boolean): void => {
      if (text.length > 0) {
        runs.push({
          block: blockOf(type._item?.parent),
          element: element ?? null,
          tail,
          text,
          textItem: type._item,
        });
        text = "";
      }
    };
    for (let item = type._start; item !== null; item = item.right) {
      if (item.deleted || item.content instanceof Y.ContentFormat) continue;
      if (item.content instanceof Y.ContentString) {
        const { str } = item.content;
        for (let offset = 0; offset < item.length; offset += 1) {
          if (chars.has(idOf(item.id.client, item.id.clock + offset))) text += str[offset] ?? "";
          else close(false);
        }
        continue;
      }
      close(false);
      if (item.content instanceof Y.ContentType) visit(item.content.type);
    }
    close(true);
  };
  for (const type of current.share.values()) visit(type);
  return runs;
}

/** The id of the nearest sibling of `item` on `side` that the document still holds. */
function liveSibling(item: Y.Item, side: "left" | "right"): string | undefined {
  let next = item[side];
  while (next?.deleted) next = next[side];
  return next === null ? undefined : idOf(next.id.client, next.id.clock);
}

/**
 * Whether deleted run `run` moved into inserted run `into` in one of the three shapes y-prosemirror
 * writes, each beside the run's own block: a split, where the run is its text's tail and goes into
 * a new block right after its block; a join, where its block goes and its text goes to the end of
 * the block just before it; and a change of type, where its block goes and its text goes into a
 * new block in its place.
 */
function movesInto(run: DeletedRun, into: InsertedRun, deleted: ReadonlySet<string>): boolean {
  if (run.element === null || run.textItem === null || !into.text.includes(run.text)) {
    return false;
  }
  const element = idOf(run.element.id.client, run.element.id.clock);
  const blockGone = deleted.has(idOf(run.textItem.id.client, run.textItem.id.clock));
  if (!into.elementNew) {
    return blockGone && into.atEnd && into.element === liveSibling(run.element, "left");
  }
  if (!blockGone) {
    return run.tail && into.elementOrigin === element;
  }
  return (
    into.elementOrigin === element ||
    into.elementOrigin === liveSibling(run.element, "left") ||
    into.elementRightOrigin === element ||
    into.elementRightOrigin === liveSibling(run.element, "right")
  );
}

/** The runs `units` make, each the ids of its units in order, in the order of the module's
 *  description. */
function placeRuns(units: ReadonlyMap<string, Unit>): string[][] {
  // Each run is a doubly linked list of its ids, so an insert costs the walk Yjs's rule makes and
  // nothing more: an array of ids would cost a search and a shift of every id after it, which is
  // the length of the run for each of its units.
  interface Node {
    id: string;
    unit: Unit;
    prev: Node | undefined;
    next: Node | undefined;
    run: Run;
  }
  interface Run {
    head: Node | undefined;
    first: { update: number; clock: number };
  }
  const runs: Run[] = [];
  const placed = new Map<string, Node>();
  const inUpdates = (id: string | null): id is string => id !== null && units.has(id);
  /** Places the unit `id` in `run`, just after `after`, or at the run's head where `after` is
   *  undefined. */
  const link = (id: string, unit: Unit, after: Node | undefined, run: Run): void => {
    const next = after === undefined ? run.head : after.next;
    const node: Node = { id, next, prev: after, run, unit };
    if (next !== undefined) next.prev = node;
    if (after === undefined) run.head = node;
    else after.next = node;
    placed.set(id, node);
  };
  const integrate = (id: string, unit: Unit): void => {
    const leftNode = inUpdates(unit.left) ? placed.get(unit.left) : undefined;
    if (leftNode !== undefined) {
      // Yjs's own integration, among the items the updates hold (`Item.integrate`): from just
      // after the left origin, past each item that sits before this one by its client or by an
      // origin of its own among the items passed.
      let after = leftNode;
      let at = leftNode.next;
      const passed = new Set<string>();
      const conflicting = new Set<string>();
      while (at !== undefined && at.id !== unit.right) {
        const other = at.unit;
        passed.add(at.id);
        conflicting.add(at.id);
        if (other.left === unit.left) {
          if (other.client < unit.client) {
            after = at;
            conflicting.clear();
          } else if (other.right === unit.right) {
            break;
          }
        } else if (other.left !== null && passed.has(other.left)) {
          if (!conflicting.has(other.left)) {
            after = at;
            conflicting.clear();
          }
        } else {
          break;
        }
        at = at.next;
      }
      link(id, unit, after, leftNode.run);
      return;
    }
    const rightNode = inUpdates(unit.right) ? placed.get(unit.right) : undefined;
    if (rightNode !== undefined) {
      link(id, unit, rightNode.prev, rightNode.run);
      return;
    }
    const run: Run = { first: { clock: unit.clock, update: unit.update }, head: undefined };
    runs.push(run);
    link(id, unit, undefined, run);
  };

  // An item's origins existed before it, so each is placed once the origins it holds are. An item
  // whose origin is in the updates and not yet placed waits on that origin and is taken again
  // when it is placed, rather than the list being searched for one that is ready.
  const order = [...units].sort(
    ([, left], [, right]) =>
      left.update - right.update || left.client - right.client || left.clock - right.clock
  );
  const waitingOn = new Map<string, [string, Unit][]>();
  const deferred = new Set<string>();
  const waitsFor = (unit: Unit): string | undefined => {
    if (inUpdates(unit.left) && !placed.has(unit.left)) return unit.left;
    if (inUpdates(unit.right) && !placed.has(unit.right)) return unit.right;
    return undefined;
  };
  const take = (entry: [string, Unit]): void => {
    const ready: [string, Unit][] = [entry];
    while (ready.length > 0) {
      const next = ready.pop() as [string, Unit];
      const waits = waitsFor(next[1]);
      if (waits !== undefined) {
        deferred.add(next[0]);
        const held = waitingOn.get(waits);
        if (held === undefined) waitingOn.set(waits, [next]);
        else held.push(next);
        continue;
      }
      deferred.delete(next[0]);
      integrate(...next);
      ready.push(...(waitingOn.get(next[0]) ?? []));
      waitingOn.delete(next[0]);
    }
  };
  for (const entry of order) {
    if (placed.has(entry[0])) continue;
    take(entry);
  }
  // An item left waiting is one whose origins are in a cycle, which no order places: it is
  // integrated where it stands.
  for (const [id, unit] of order) {
    if (!deferred.has(id) || placed.has(id)) continue;
    deferred.delete(id);
    integrate(id, unit);
  }

  return runs
    .sort(
      (left, right) =>
        left.first.update - right.first.update || left.first.clock - right.first.clock
    )
    .map((run) => {
      const ids: string[] = [];
      for (let node = run.head; node !== undefined; node = node.next) ids.push(node.id);
      return ids;
    });
}

/**
 * What `updates`, applied in turn, change together. `current` is the document the page holds,
 * where it has one: the items a delete or a replaced value names, the items the updates insert,
 * and the blocks text moves between are read in it.
 */
export function summarizeUpdates(updates: readonly Uint8Array[], current?: Y.Doc): UpdateSummary {
  const units = new Map<string, Unit>();
  const carried = new Set<string>();
  const deleted = new Set<string>();
  const attributes: AttributeSet[] = [];
  // The element names of the elements the updates insert, the item that holds each element or text
  // they insert, where the encoding names it, and each such item's origins.
  const elementNames = new Map<string, string>();
  const parentOf = new Map<string, string>();
  const originsOf = new Map<string, { left: string | undefined; right: string | undefined }>();
  updates.forEach((update, index) => {
    const { structs, ds } = Y.decodeUpdate(update);
    for (const [client, ranges] of ds.clients) {
      for (const { clock, len } of ranges) {
        for (let offset = 0; offset < len; offset += 1) {
          deleted.add(idOf(client, clock + offset));
        }
      }
    }
    for (const struct of structs) {
      if (struct instanceof Y.Skip) {
        continue;
      }
      const { client, clock } = struct.id;
      for (let offset = 0; offset < struct.length; offset += 1) {
        carried.add(idOf(client, clock + offset));
      }
      if (!(struct instanceof Y.Item)) {
        continue;
      }
      // A decoded struct's parent is the id of the item that holds it, or a root's name, and the
      // encoding gives it only for an item with no origin.
      const parent: unknown = struct.parent;
      const parentId = parent instanceof Y.ID ? idOf(parent.client, parent.clock) : undefined;
      // A map entry's value, an element's attribute, is no member of a sequence of text. The
      // encoding names its key and its parent only where it names no origin, as on a first set,
      // so a later set, whose left origin is the value it replaces, is known by its content: a
      // Dispatch document holds `ContentAny` only as an attribute's value.
      if (struct.parentSub !== null || struct.content instanceof Y.ContentAny) {
        const id = idOf(client, clock);
        if (struct.origin !== null) {
          attributes.push({ id, replaces: idOf(struct.origin.client, struct.origin.clock) });
        } else if (struct.parentSub !== null) {
          attributes.push({
            element: parentId ?? null,
            id,
            key: struct.parentSub,
            value: struct.content.getContent()[0],
          });
        }
        continue;
      }
      if (struct.content instanceof Y.ContentType) {
        const id = idOf(client, clock);
        if (struct.content.type instanceof Y.XmlElement) {
          elementNames.set(id, struct.content.type.nodeName);
        }
        if (parentId !== undefined) {
          parentOf.set(id, parentId);
        }
        originsOf.set(id, {
          left:
            struct.origin === null ? undefined : idOf(struct.origin.client, struct.origin.clock),
          right:
            struct.rightOrigin === null
              ? undefined
              : idOf(struct.rightOrigin.client, struct.rightOrigin.clock),
        });
      }
      const text = struct.content instanceof Y.ContentString ? struct.content.str : undefined;
      const format = struct.content instanceof Y.ContentFormat ? struct.content.key : undefined;
      for (let offset = 0; offset < struct.length; offset += 1) {
        const id = idOf(client, clock + offset);
        if (struct.content instanceof Y.ContentDeleted) {
          deleted.add(id);
        }
        if (units.has(id)) {
          continue;
        }
        const origin = struct.origin;
        units.set(id, {
          character: text?.[offset],
          client,
          clock: clock + offset,
          format,
          left:
            offset > 0
              ? idOf(client, clock + offset - 1)
              : origin === null
                ? null
                : idOf(origin.client, origin.clock),
          parent: parentId,
          right:
            struct.rightOrigin === null
              ? null
              : idOf(struct.rightOrigin.client, struct.rightOrigin.clock),
          update: index,
        });
      }
    }
  });

  const holds = (id: string): boolean => current !== undefined && heldAt(current, id) !== undefined;
  /** The block the updates insert as element `id`, or the block the document holds there. */
  const blockAt = (id: string | undefined): Block | undefined => {
    if (id === undefined) {
      return undefined;
    }
    const nodeName = elementNames.get(id);
    if (nodeName !== undefined) {
      return {
        attributes: Object.fromEntries(
          attributes.flatMap((set) =>
            "key" in set && set.element === id ? [[set.key, set.value]] : []
          )
        ),
        nodeName,
      };
    }
    const held = current === undefined ? undefined : heldAt(current, id);
    return held instanceof Y.Item && held.content instanceof Y.ContentType
      ? blockOf(held.content.type)
      : undefined;
  };
  /** Run `ids` as text the updates insert: its text node, by the unit whose item names it, else
   *  by the document's item its first unit is placed against, and the element that holds it. */
  const insertedRun = (ids: readonly string[]): InsertedRun => {
    const kept = ids.filter((id) => !deleted.has(id) && !holds(id));
    const text = kept.map((id) => units.get(id)?.character ?? "").join("");
    const none = {
      atEnd: false,
      block: undefined,
      element: undefined,
      elementNew: false,
      elementOrigin: undefined,
      elementRightOrigin: undefined,
      newText: false,
      text,
    };
    const textNode = ids.map((id) => units.get(id)?.parent).find((id) => id !== undefined);
    if (textNode !== undefined && carried.has(textNode)) {
      const element = parentOf.get(textNode);
      const origins = element === undefined ? undefined : originsOf.get(element);
      return {
        ...none,
        block: blockAt(element),
        element,
        elementNew: element !== undefined && elementNames.has(element),
        elementOrigin: origins?.left,
        elementRightOrigin: origins?.right,
        newText: true,
      };
    }
    if (current === undefined) {
      return none;
    }
    const first = ids[0] === undefined ? undefined : units.get(ids[0]);
    const against = textNode ?? first?.left ?? first?.right ?? undefined;
    const held = against === undefined ? undefined : heldAt(current, against);
    if (!(held instanceof Y.Item)) {
      return none;
    }
    // The element type: the held text item's parent, or the parent of the held character's text.
    const elementType =
      textNode !== undefined
        ? held.parent
        : (held.parent as { _item: Y.Item | null } | null)?._item?.parent;
    const elementItem = (elementType as { _item: Y.Item | null } | null | undefined)?._item;
    // At the end of its text: placed right after the held character, the last character of its
    // text the document holds, formats aside.
    let atEnd = false;
    if (textNode === undefined && against !== undefined && first?.left === against) {
      let after = held.right;
      while (after !== null && (after.deleted || after.content instanceof Y.ContentFormat)) {
        after = after.right;
      }
      atEnd = Number(against.split(":")[1]) === held.id.clock + held.length - 1 && after === null;
    }
    return {
      ...none,
      atEnd,
      block: blockOf(elementType),
      element:
        elementItem === null || elementItem === undefined
          ? undefined
          : idOf(elementItem.id.client, elementItem.id.clock),
    };
  };

  let changesFormatting = false;
  let deletesText = false;
  let exact = true;
  const placed = placeRuns(units);
  for (const ids of placed) {
    const formats = new Map<string, number>();
    for (const id of ids) {
      const key = units.get(id)?.format;
      if (key !== undefined && !deleted.has(id) && !holds(id)) {
        formats.set(key, (formats.get(key) ?? 0) + 1);
      }
    }
    if ([...formats.values()].includes(1)) {
      changesFormatting = true;
    }
  }
  const inserted = placed.map(insertedRun);

  const replaced = new Set<string>();
  for (const set of attributes) {
    if ("replaces" in set) {
      replaced.add(set.replaces);
    }
    if (deleted.has(set.id) || holds(set.id)) {
      continue;
    }
    if ("replaces" in set) {
      // A value the updates set themselves was judged where they set it.
      if (carried.has(set.replaces)) {
        continue;
      }
      const held = current === undefined ? undefined : heldAt(current, set.replaces);
      if (held instanceof Y.Item && held.parentSub !== null) {
        changesFormatting ||= formatsElement(held.parent, held.parentSub);
      } else {
        exact = false;
      }
      continue;
    }
    if (set.element === null || carried.has(set.element) || stampsAttribute(set.key)) {
      continue;
    }
    const held = current === undefined ? undefined : heldAt(current, set.element);
    if (held instanceof Y.Item && held.content instanceof Y.ContentType) {
      changesFormatting ||= formatsElement(held.content.type, set.key);
    } else if (derivesAttribute(undefined, set.key)) {
      exact = false;
    } else {
      changesFormatting = true;
    }
  }

  // The characters the updates delete that the document holds, which a move may account for.
  const deletedCharacters = new Set<string>();
  let deletesHeld = false;
  for (const id of deleted) {
    if (carried.has(id) || replaced.has(id)) {
      continue;
    }
    const held = current === undefined ? undefined : heldAt(current, id);
    if (held === undefined) {
      deletesText = true;
      exact = false;
      continue;
    }
    if (!(held instanceof Y.Item) || held.deleted) {
      // The document no longer holds it: the delete changes nothing there.
      continue;
    }
    deletesHeld = true;
    if (held.content instanceof Y.ContentString) {
      deletedCharacters.add(id);
    } else if (held.content instanceof Y.ContentFormat) {
      changesFormatting ||= !bordersDeletedText(held, deleted);
    } else if (held.parentSub !== null) {
      const element = (held.parent as { _item: Y.Item | null } | null)?._item ?? null;
      if (element === null || !deleted.has(idOf(element.id.client, element.id.clock))) {
        changesFormatting ||= formatsElement(held.parent, held.parentSub);
      }
    }
  }
  if (current !== undefined && deletedCharacters.size > 0) {
    for (const run of deletedRuns(current, deletedCharacters)) {
      const into = inserted.find((candidate) => movesInto(run, candidate, deleted));
      if (into === undefined) {
        deletesText = true;
        continue;
      }
      into.text = into.text.replace(run.text, MOVED);
      if (run.block === undefined || into.block === undefined) {
        exact = false;
      } else if (!sameBlock(run.block, into.block)) {
        changesFormatting = true;
      }
    }
  }

  const insertedText = inserted
    .flatMap((run) => run.text.split(MOVED))
    .filter((text) => text.length > 0)
    .join("\n");
  // A delete of an item the document never held is no change it holds: that summary is not exact.
  const alreadyHeld =
    current !== undefined &&
    exact &&
    (carried.size > 0 || deleted.size > 0) &&
    !deletesHeld &&
    [...carried].every(holds);
  return {
    alreadyHeld,
    changesFormatting,
    deletesText,
    exact,
    insertedText,
    insertsText: insertedText.length > 0,
  };
}

/** What one update changes, read with no document. */
export function summarizeUpdate(update: Uint8Array): UpdateSummary {
  return summarizeUpdates([update]);
}
