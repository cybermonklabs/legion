import { MessageType } from "@hocuspocus/provider";
import { createDecoder, readVarUint } from "lib0/decoding";
import { messageYjsSyncStep2, messageYjsUpdate } from "y-protocols/sync";
import * as Y from "yjs";
import { FRAGMENT_NAME } from "./roots";
import { readField } from "./sync-wire";
import { summarizeUpdates } from "./update-summary";

export interface LostWords { key: string; text: string; after?: string; before?: string }
export interface WordContext { root: string; left: string; right: string; after?: string; before?: string }
type Ranges = Map<number, { clock: number; len: number }[]>;
type Parent = Y.XmlFragment | Y.XmlElement | Y.XmlText;

const SPACE = /\s/u;
const holds = (ranges: Ranges, client: number, clock: number): boolean =>
  (ranges.get(client) ?? []).some((range) => range.clock <= clock && clock < range.clock + range.len);

export function insertedText(updates: readonly Uint8Array[]): Ranges {
  const ranges: Ranges = new Map();
  for (const update of updates)
    for (const struct of Y.decodeUpdate(update).structs)
      if (struct instanceof Y.Item && struct.content instanceof Y.ContentString)
        ranges.set(struct.id.client, [...(ranges.get(struct.id.client) ?? []), { clock: struct.id.clock, len: struct.length }]);
  return ranges;
}

const blockIdOf = (item: Y.Item | null): string | undefined => {
  const type = item?.content instanceof Y.ContentType ? item.content.type : undefined;
  return type instanceof Y.XmlElement ? (type.getAttribute("blockId") as string | undefined) : undefined;
};

/** The place of `text`'s top-level block: the living blocks beside it, or itself where it stands. */
function placeOf(text: Y.Item): { root: Y.Item; after?: string; before?: string } {
  let top = text;
  let root = text;
  for (let item: Y.Item | null = text; item !== null; item = (item.parent as Parent)._item) {
    if (item.deleted) root = item;
    top = item;
  }
  if (!top.deleted) return { after: blockIdOf(top), root };
  let left = top.left;
  while (left !== null && left.deleted) left = left.left;
  let right = top.right;
  while (right !== null && right.deleted) right = right.right;
  return { after: blockIdOf(left), before: blockIdOf(right), root: top };
}

export function startLostWords({ doc, remoteOrigin, unconfirmed, onLost }: {
  doc: Y.Doc; remoteOrigin: unknown; unconfirmed(): readonly Uint8Array[]; onLost(lost: LostWords[]): void;
}) {
  let synced = false;
  let arriving: { named: Ranges } | { unconfirmed: Ranges } | undefined;
  const own = new Set([doc.clientID]);

  const collect = (transaction: Y.Transaction, lostLetter: (client: number, clock: number) => boolean): LostWords[] => {
    const texts = new Set<Y.XmlText>();
    for (const client of own) {
      for (const range of transaction.deleteSet.clients.get(client) ?? []) {
        const structs = doc.store.clients.get(client) ?? [];
        for (let index = Y.findIndexSS(structs, range.clock); index < structs.length; index += 1) {
          const item = structs[index];
          if (item.id.clock >= range.clock + range.len) break;
          if (!(item instanceof Y.Item) || !(item.content instanceof Y.ContentString)) continue;
          for (let offset = 0; offset < item.length; offset += 1)
            if (lostLetter(client, item.id.clock + offset) && !SPACE.test(item.content.str[offset])) { texts.add(item.parent as Y.XmlText); break; }
        }
      }
    }
    if (texts.size === 0) return [];
    let inserted = "";
    for (const [client, end] of transaction.afterState) {
      const start = transaction.beforeState.get(client) ?? 0;
      if (end === start) continue;
      const structs = doc.store.clients.get(client) ?? [];
      for (let index = Y.findIndexSS(structs, start); index < structs.length; index += 1) {
        const item = structs[index];
        if (item instanceof Y.Item && !item.deleted && item.content instanceof Y.ContentString) inserted += item.content.str;
      }
    }
    const blocks = new Map<Y.Item, LostWords>();
    for (const text of texts) {
      let before = "";
      const lostAt = new Set<number>();
      let first: string | undefined;
      for (let item = text._start; item !== null; item = item.right) {
        if (item.deleted && !Y.isDeleted(transaction.deleteSet, item.id)) continue;
        if (item.content instanceof Y.ContentEmbed) before += "\n";
        if (!(item.content instanceof Y.ContentString)) continue;
        for (let offset = 0; offset < item.length; offset += 1) {
          if (item.deleted && own.has(item.id.client) && lostLetter(item.id.client, item.id.clock + offset)) {
            lostAt.add(before.length + offset);
            first ??= `${item.id.client}:${item.id.clock + offset}`;
          }
        }
        before += item.content.str;
      }
      const pieces: string[] = [];
      let from = -1;
      let to = -1;
      for (const word of before.matchAll(/\S+/gu)) {
        const end = word.index + word[0].length;
        let lost = false;
        for (let at = word.index; at < end; at += 1) lost ||= lostAt.has(at);
        if (!lost) { if (from >= 0) pieces.push(before.slice(from, to)); from = -1; continue; }
        if (from < 0) from = word.index;
        to = end;
      }
      if (from >= 0) pieces.push(before.slice(from, to));
      const words = pieces.join(" … ");
      if (words === "" || inserted.includes(words)) continue;
      const { root, after, before: next } = placeOf(text._item as Y.Item);
      const held = blocks.get(root);
      if (held === undefined) blocks.set(root, { after, before: next, key: first as string, text: words });
      else held.text += `\n${words}`;
    }
    return [...blocks.values()];
  };

  const onAfterTransaction = (transaction: Y.Transaction) => {
    if (transaction.origin !== remoteOrigin || arriving === undefined) return;
    const rule = arriving;
    arriving = undefined;
    if (transaction.deleteSet.clients.size === 0) return;
    const lost = collect(transaction, (client, clock) =>
      "named" in rule ? !holds(rule.named, client, clock) : holds(rule.unconfirmed, client, clock)
    );
    if (lost.length > 0) onLost(lost);
  };
  doc.on("afterTransaction", onAfterTransaction);

  return {
    socketOpened() { synced = false; },
    frameReceived(frame: Uint8Array) {
      const decoder = createDecoder(frame);
      readField(decoder);
      if (readVarUint(decoder) !== MessageType.Sync) return;
      const kind = readVarUint(decoder);
      if (kind !== messageYjsSyncStep2 && kind !== messageYjsUpdate) return;
      if (synced && kind === messageYjsUpdate) {
        arriving = { named: Y.decodeUpdate(readField(decoder)).ds.clients as Ranges };
        return;
      }
      if (kind === messageYjsSyncStep2) synced = true;
      arriving = { unconfirmed: insertedText(unconfirmed()) };
    },
    /** What stands left and right of the letters a local change inserted, for its row. */
    contextOf(transaction: Y.Transaction): WordContext | undefined {
      const client = doc.clientID;
      const start = transaction.beforeState.get(client) ?? 0;
      if (Y.getState(doc.store, client) === start) return undefined;
      const structs = doc.store.clients.get(client) ?? [];
      for (let index = Y.findIndexSS(structs, start); index < structs.length; index += 1) {
        const item = structs[index];
        if (!(item instanceof Y.Item) || item.id.clock < start && item.id.clock + item.length <= start || !(item.content instanceof Y.ContentString)) continue;
        const text = item.parent as Y.XmlText;
        if (text._item === null) return undefined;
        const whole = text.toDelta().map((part: { insert: unknown }) => typeof part.insert === "string" ? part.insert : "\n").join("");
        let at = Math.max(0, start - item.id.clock);
        for (let left = item.left; left !== null; left = left.left) if (!left.deleted && left.countable) at += left.length;
        const inserted = item.length - Math.max(0, start - item.id.clock);
        const place = placeOf(text._item);
        let top = text._item;
        for (let up = (top.parent as Parent)._item; up !== null; up = (up.parent as Parent)._item) top = up;
        let previous = top.left; while (previous?.deleted) previous = previous.left;
        let next = top.right; while (next?.deleted) next = next.right;
        return { after: blockIdOf(previous), before: blockIdOf(next), left: /\S*$/u.exec(whole.slice(0, at))?.[0] ?? "", right: /^\S*/u.exec(whole.slice(at + inserted))?.[0] ?? "", root: `${text._item.id.client}:${text._item.id.clock}`, ...(place ? {} : {}) };
      }
      return undefined;
    },
    /** The rows of an earlier load that were just put into the document. */
    restored(rows: readonly { update: Uint8Array; context?: WordContext }[]) {
      for (const row of rows) for (const client of insertedText([row.update]).keys()) own.add(client);
      const personDeleted = Y.mergeDeleteSets(rows.map((row) => Y.decodeUpdate(row.update).ds));
      const byText = new Map<string, { update: Uint8Array; context?: WordContext }[]>();
      for (const row of rows) {
        let lost = false;
        for (const [client, ranges] of insertedText([row.update])) {
          const structs = doc.store.clients.get(client) ?? [];
          for (const { clock, len } of ranges)
            for (let at = clock; at < clock + len; at += 1) {
              if (Y.getState(doc.store, client) <= at || Y.isDeleted(personDeleted, Y.createID(client, at))) continue;
              lost ||= structs[Y.findIndexSS(structs, at)].deleted;
            }
        }
        if (!lost) continue;
        const key = row.context?.root ?? "";
        byText.set(key, [...(byText.get(key) ?? []), row]);
      }
      const all: LostWords[] = [];
      for (const group of byText.values()) {
        const { insertedText: text } = summarizeUpdates(group.map((row) => row.update));
        if (text.trim() === "") continue;
        const [first] = group;
        const left = SPACE.test(text[0]) ? "" : first.context?.left ?? "";
        const right = SPACE.test(text.at(-1) as string) ? "" : first.context?.right ?? "";
        const struct = Y.decodeUpdate(first.update).structs[0];
        all.push({ after: first.context?.after, before: first.context?.before, key: `${struct.id.client}:${struct.id.clock}`, text: `${left}${text}${right}`.trim() });
      }
      if (all.length > 0) onLost(all);
    },
    destroy() { doc.off("afterTransaction", onAfterTransaction); },
  };
}
