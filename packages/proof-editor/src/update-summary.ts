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
 * A delete names the items it removes, not what they held. A delete of an item the updates carry
 * takes back their own insert. A delete of one they do not carry deletes text, unless it is the
 * value an attribute they set replaces, or the document the page holds, where it has one, holds
 * the item as a format or an attribute: then it changes formatting.
 */

import * as Y from "yjs";

export interface UpdateSummary {
  /** The updates insert text they do not delete again. */
  insertsText: boolean;
  /** The updates delete text, or an element, that they do not carry themselves. */
  deletesText: boolean;
  /** The updates set or remove a format of text, or set an attribute of an element. */
  changesFormatting: boolean;
  /** The text they insert and do not delete, each run on a line of its own. */
  insertedText: string;
}

/** One clock of an item of a sequence: the unit Yjs's origins point at. */
interface Unit {
  left: string | null;
  right: string | null;
  client: number;
  /** The character this unit inserts, or undefined for what is not text: a format, an element. */
  character: string | undefined;
  /** Whether this unit is a format of text. */
  format: boolean;
  /** The index of the first update that carries it. */
  update: number;
}

const idOf = (client: number, clock: number): string => `${client}:${clock}`;

/** Whether `current` holds the item at `id` as a format of text or an attribute of an element. */
function heldAsFormatting(current: Y.Doc | undefined, id: string): boolean {
  if (current === undefined) {
    return false;
  }
  const [client = 0, clock = 0] = id.split(":").map(Number);
  if (Y.getState(current.store, client) <= clock) {
    return false;
  }
  const struct = Y.getItem(current.store, Y.createID(client, clock));
  return (
    struct instanceof Y.Item &&
    (struct.content instanceof Y.ContentFormat || struct.parentSub !== null)
  );
}

/** The runs of text `units` place and `deleted` does not take back, in the order of the module's
 *  description. */
function runsOf(units: ReadonlyMap<string, Unit>, deleted: ReadonlySet<string>): string[] {
  // Each run is a list of ids; `placed` names the run each placed id is in.
  const runs: { first: { update: number; id: string }; ids: string[] }[] = [];
  const placed = new Map<string, (typeof runs)[number]>();
  const inUpdates = (id: string | null): id is string => id !== null && units.has(id);
  const integrate = (id: string, unit: Unit) => {
    const leftRun = inUpdates(unit.left) ? placed.get(unit.left) : undefined;
    if (unit.left !== null && leftRun !== undefined) {
      // Yjs's own integration, among the items the updates hold (`Item.integrate`): from just
      // after the left origin, past each item that sits before this one by its client or by an
      // origin of its own among the items passed.
      const ids = leftRun.ids;
      let index = ids.indexOf(unit.left) + 1;
      let at = index;
      const passed = new Set<string>();
      const conflicting = new Set<string>();
      while (at < ids.length && ids[at] !== unit.right) {
        const otherId = ids[at] as string;
        const other = units.get(otherId) as Unit;
        passed.add(otherId);
        conflicting.add(otherId);
        if (other.left === unit.left) {
          if (other.client < unit.client) {
            index = at + 1;
            conflicting.clear();
          } else if (other.right === unit.right) {
            break;
          }
        } else if (other.left !== null && passed.has(other.left)) {
          if (!conflicting.has(other.left)) {
            index = at + 1;
            conflicting.clear();
          }
        } else {
          break;
        }
        at += 1;
      }
      ids.splice(index, 0, id);
      placed.set(id, leftRun);
      return;
    }
    const rightRun = inUpdates(unit.right) ? placed.get(unit.right) : undefined;
    if (unit.right !== null && rightRun !== undefined) {
      rightRun.ids.splice(rightRun.ids.indexOf(unit.right), 0, id);
      placed.set(id, rightRun);
      return;
    }
    const run = { first: { id, update: unit.update }, ids: [id] };
    runs.push(run);
    placed.set(id, run);
  };

  // An item's origins existed before it, so each is placed once the origins it holds are; the
  // order updates carry them in, then the clock, breaks ties.
  const waiting = [...units].sort(
    ([leftId, left], [rightId, right]) =>
      left.update - right.update ||
      left.client - right.client ||
      Number(leftId.split(":")[1]) - Number(rightId.split(":")[1])
  );
  while (waiting.length > 0) {
    const ready = waiting.findIndex(
      ([, unit]) =>
        (!inUpdates(unit.left) || placed.has(unit.left)) &&
        (!inUpdates(unit.right) || placed.has(unit.right))
    );
    const [next] = waiting.splice(ready === -1 ? 0 : ready, 1);
    if (next !== undefined) {
      integrate(...next);
    }
  }

  return runs
    .sort(
      (left, right) =>
        left.first.update - right.first.update ||
        Number(left.first.id.split(":")[1]) - Number(right.first.id.split(":")[1])
    )
    .map((run) =>
      run.ids
        .filter((id) => !deleted.has(id))
        .map((id) => units.get(id)?.character ?? "")
        .join("")
    )
    .filter((text) => text.length > 0);
}

/**
 * What `updates`, applied in turn, change together. `current` is the document the page holds,
 * where it has one: a delete of an item it holds as a format or an attribute changes formatting.
 */
export function summarizeUpdates(updates: readonly Uint8Array[], current?: Y.Doc): UpdateSummary {
  const units = new Map<string, Unit>();
  const carried = new Set<string>();
  const deleted = new Set<string>();
  // The attribute values the updates set, and the values those replace: an attribute's new value
  // names the value it replaces as its left origin.
  const attributes = new Set<string>();
  const replaced = new Set<string>();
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
      // encoding names its key only where it names no origin, as on a first set, so a later set,
      // whose left origin is the value it replaces, is known by its content: a Dispatch document
      // holds `ContentAny` only as an attribute's value.
      if (struct.parentSub !== null || struct.content instanceof Y.ContentAny) {
        attributes.add(idOf(client, clock));
        if (struct.origin !== null) {
          replaced.add(idOf(struct.origin.client, struct.origin.clock));
        }
        continue;
      }
      const text = struct.content instanceof Y.ContentString ? struct.content.str : undefined;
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
          format: struct.content instanceof Y.ContentFormat,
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

  const insertedText = runsOf(units, deleted).join("\n");
  let changesFormatting =
    [...units].some(([id, unit]) => unit.format && !deleted.has(id)) ||
    [...attributes].some((id) => !deleted.has(id));
  let deletesText = false;
  for (const id of deleted) {
    if (deletesText && changesFormatting) {
      break;
    }
    if (carried.has(id)) {
      continue;
    }
    if (replaced.has(id) || heldAsFormatting(current, id)) {
      changesFormatting = true;
    } else {
      deletesText = true;
    }
  }
  return { changesFormatting, deletesText, insertedText, insertsText: insertedText.length > 0 };
}

/** What one update changes. */
export function summarizeUpdate(update: Uint8Array): UpdateSummary {
  return summarizeUpdates([update]);
}
