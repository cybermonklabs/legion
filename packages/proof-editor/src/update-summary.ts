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
 * not insert, and not where the editor derives it (`derivesAttribute`); a record of a root map,
 * the margin's, is neither text nor formatting.
 *
 * A delete names the item it removes, and an attribute's new value the value it replaces, not what
 * that item held or which attribute it was. A delete of an item the updates carry takes back
 * their own insert. Every other such item is read in the document the page holds (`current`),
 * where it has one. Without it, a delete reads as deleted text and a replaced value names nothing,
 * and the summary is not exact (`exact`).
 */

import * as Y from "yjs";

import { derivesAttribute } from "./sync-wire";

export interface UpdateSummary {
  /** The updates insert text they do not delete again. */
  insertsText: boolean;
  /** The updates delete text, or an element, that they do not carry themselves. */
  deletesText: boolean;
  /** The updates set or remove a format of existing text, or an attribute of an existing element. */
  changesFormatting: boolean;
  /** The text they insert and do not delete, each run on a line of its own. */
  insertedText: string;
  /** Whether each change is read whole: false where a delete or a replaced value names an item the
   *  updates do not carry, and no document holding it was given. */
  exact: boolean;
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
  /** The index of the first update that carries it. */
  update: number;
}

/** A value of an attribute the updates set: a first set names its key and its element, or null
 *  for a root map's; a later one names only the value it replaces. */
type AttributeSet =
  | { id: string; key: string; element: string | null }
  | { id: string; replaces: string };

const idOf = (client: number, clock: number): string => `${client}:${clock}`;

/** The struct `current` holds at `id`, or undefined where it holds none. */
function heldAt(current: Y.Doc, id: string): Y.Item | Y.GC | undefined {
  const [client = 0, clock = 0] = id.split(":").map(Number);
  if (Y.getState(current.store, client) <= clock) {
    return undefined;
  }
  return Y.getItem(current.store, Y.createID(client, clock));
}

/** Whether a value of attribute `key` of `parent` is formatting: an attribute of an element that
 *  the editor does not derive. */
function formatsElement(parent: unknown, key: string): boolean {
  return parent instanceof Y.XmlElement && !derivesAttribute(parent.nodeName, key);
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
 * where it has one: the items a delete or a replaced value names are read in it.
 */
export function summarizeUpdates(updates: readonly Uint8Array[], current?: Y.Doc): UpdateSummary {
  const units = new Map<string, Unit>();
  const carried = new Set<string>();
  const deleted = new Set<string>();
  const attributes: AttributeSet[] = [];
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
      // A map entry's value, an element's attribute, is no member of a sequence of text. The
      // encoding names its key and its parent only where it names no origin, as on a first set,
      // so a later set, whose left origin is the value it replaces, is known by its content: a
      // Dispatch document holds `ContentAny` only as an attribute's value.
      if (struct.parentSub !== null || struct.content instanceof Y.ContentAny) {
        const id = idOf(client, clock);
        // A decoded struct's parent is the id of the item that holds it, or a root's name.
        const parent: unknown = struct.parent;
        if (struct.origin !== null) {
          attributes.push({ id, replaces: idOf(struct.origin.client, struct.origin.clock) });
        } else if (struct.parentSub !== null) {
          attributes.push({
            element: parent instanceof Y.ID ? idOf(parent.client, parent.clock) : null,
            id,
            key: struct.parentSub,
          });
        }
        continue;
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
          right:
            struct.rightOrigin === null
              ? null
              : idOf(struct.rightOrigin.client, struct.rightOrigin.clock),
          update: index,
        });
      }
    }
  });

  let changesFormatting = false;
  let deletesText = false;
  let exact = true;
  const runs = placeRuns(units).map((ids) => ids.filter((id) => !deleted.has(id)));
  for (const ids of runs) {
    const formats = new Map<string, number>();
    for (const id of ids) {
      const key = units.get(id)?.format;
      if (key !== undefined) {
        formats.set(key, (formats.get(key) ?? 0) + 1);
      }
    }
    if ([...formats.values()].includes(1)) {
      changesFormatting = true;
    }
  }
  const insertedText = runs
    .map((ids) => ids.map((id) => units.get(id)?.character ?? "").join(""))
    .filter((text) => text.length > 0)
    .join("\n");

  const replaced = new Set<string>();
  for (const set of attributes) {
    if ("replaces" in set) {
      replaced.add(set.replaces);
    }
    if (deleted.has(set.id)) {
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
    if (set.element === null || carried.has(set.element)) {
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

  for (const id of deleted) {
    if (carried.has(id) || replaced.has(id)) {
      continue;
    }
    const held = current === undefined ? undefined : heldAt(current, id);
    if (held === undefined) {
      deletesText = true;
      exact = false;
    } else if (!(held instanceof Y.Item) || held.deleted) {
      // The document no longer holds it: the delete changes nothing there.
    } else if (held.content instanceof Y.ContentFormat) {
      changesFormatting = true;
    } else if (held.parentSub !== null) {
      changesFormatting ||= formatsElement(held.parent, held.parentSub);
    } else {
      deletesText = true;
    }
  }
  return {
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
