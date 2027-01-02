import { MessageType } from "@hocuspocus/provider";
import { createDecoder, readVarUint } from "lib0/decoding";
import { messageYjsSyncStep2, messageYjsUpdate } from "y-protocols/sync";
import * as Y from "yjs";

import type { LetterRange, LostWords, WordContext, WordPlace } from "./lost-words-store";
import { readField } from "./sync-wire";

const BLOCK_ID = "blockId";
const SPACE = /\s/u;
const WORDS = /\S+/gu;
const GAP = " … ";

type Ranges = Map<number, { clock: number; len: number }[]>;
type LetterTest = (client: number, clock: number) => boolean;
type TextItem = Y.Item & { content: Y.ContentString };

const isText = (struct: Y.Item | Y.GC | Y.Skip | null): struct is TextItem =>
  struct instanceof Y.Item && struct.content instanceof Y.ContentString;

const idText = (client: number, clock: number): string => `${client}:${clock}`;

function addLetter(letters: LetterRange[], client: number, clock: number): void {
  const last = letters.at(-1);
  if (last?.client === client && last.clock + last.len === clock) last.len += 1;
  else letters.push({ client, clock, len: 1 });
}

function inRanges(ranges: Ranges, client: number, clock: number): boolean {
  return (ranges.get(client) ?? []).some(
    (range) => range.clock <= clock && clock < range.clock + range.len
  );
}

function lettersOf(updates: readonly Uint8Array[]): Ranges {
  const letters: Ranges = new Map();
  for (const update of updates) {
    for (const struct of Y.decodeUpdate(update).structs) {
      if (!isText(struct)) continue;
      const { client, clock } = struct.id;
      const ranges = letters.get(client) ?? [];
      ranges.push({ clock, len: struct.length });
      letters.set(client, ranges);
    }
  }
  return letters;
}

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

function parentItem(item: Y.Item): Y.Item | null {
  return (item.parent as Y.XmlFragment | Y.XmlElement | Y.XmlText)._item;
}

function topBlock(text: Y.Item): Y.Item {
  let top = text;
  for (let item: Y.Item | null = text; item !== null; item = parentItem(item)) top = item;
  return top;
}

function placeOf(top: Y.Item): WordPlace {
  const own = blockIdOfItem(top);
  const after = blockIdOfItem(standing(top.left, "left"));
  const before = blockIdOfItem(standing(top.right, "right"));
  return {
    ...(own === undefined ? {} : { own }),
    ...(after === undefined ? {} : { after }),
    ...(before === undefined ? {} : { before }),
  };
}

function wordPart(item: Y.Item | null, towards: "left" | "right"): string {
  let part = "";
  for (let at = item; at !== null; at = at[towards]) {
    if (at.deleted || !at.countable) continue;
    if (!isText(at)) break;
    const letters = at.content.str;
    const found = towards === "left" ? /\S*$/u.exec(letters)?.[0] : /^\S*/u.exec(letters)?.[0];
    const more = found ?? "";
    part = towards === "left" ? more + part : part + more;
    if (more.length < letters.length) break;
  }
  return part;
}

function standingText(text: Y.XmlText): string {
  let standing = "";
  for (let item = text._start; item !== null; item = item.right) {
    if (isText(item) && !item.deleted) standing += item.content.str;
  }
  return standing;
}

function insertedWords(doc: Y.Doc, transaction: Y.Transaction): string {
  const texts = new Set<Y.XmlText>();
  for (const [client, end] of transaction.afterState) {
    const start = transaction.beforeState.get(client) ?? 0;
    const structs = doc.store.clients.get(client);
    if (end === start || structs === undefined) continue;
    for (let index = Y.findIndexSS(structs, start); index < structs.length; index += 1) {
      const item = structs[index];
      if (item !== undefined && isText(item) && !item.deleted) texts.add(item.parent as Y.XmlText);
    }
  }
  return [...texts].map(standingText).join(" ");
}

function holdsWords(text: string, words: string): boolean {
  const spaced = (value: string): string => ` ${(value.match(WORDS) ?? []).join(" ")} `;
  return spaced(text).includes(spaced(words));
}

function lostWordsIn(
  text: Y.XmlText,
  transaction: Y.Transaction,
  lost: LetterTest
): { first: string; letters: LetterRange[]; words: string } | undefined {
  let before = "";
  let first: string | undefined;
  const letters: LetterRange[] = [];
  const lostAt = new Set<number>();
  for (let item = text._start; item !== null; item = item.right) {
    if (!isText(item)) continue;
    if (item.deleted && !Y.isDeleted(transaction.deleteSet, item.id)) continue;
    for (let offset = 0; item.deleted && offset < item.length; offset += 1) {
      if (!lost(item.id.client, item.id.clock + offset)) continue;
      lostAt.add(before.length + offset);
      first ??= idText(item.id.client, item.id.clock + offset);
      addLetter(letters, item.id.client, item.id.clock + offset);
    }
    before += item.content.str;
  }
  const pieces: { from: number; to: number }[] = [];
  let touches = false;
  for (const word of before.matchAll(WORDS)) {
    const to = word.index + word[0].length;
    let isLost = false;
    for (let at = word.index; at < to; at += 1) isLost ||= lostAt.has(at);
    const last = pieces.at(-1);
    if (isLost && touches && last !== undefined) last.to = to;
    else if (isLost) pieces.push({ from: word.index, to });
    touches = isLost;
  }
  if (first === undefined || pieces.length === 0) return undefined;
  return { first, letters, words: pieces.map(({ from, to }) => before.slice(from, to)).join(GAP) };
}

interface Letter {
  client: number;
  clock: number;
  character: string;
  lost: boolean;
  context: WordContext | undefined;
}

function wordsOfRuns(runs: readonly (readonly Letter[])[]): string {
  return runs
    .flatMap((run) => {
      const letters = run.filter((letter) => letter.lost);
      const typed = letters.map((letter) => letter.character).join("");
      if (typed.trim() === "") return [];
      const left = SPACE.test(typed.charAt(0)) ? "" : (letters[0]?.context?.left ?? "");
      const right = SPACE.test(typed.charAt(typed.length - 1))
        ? ""
        : (letters.at(-1)?.context?.right ?? "");
      return [`${left}${typed}${right}`.trim()];
    })
    .join(GAP);
}

export interface LostWordsWatch {
  socketOpened(): void;
  frameReceived(frame: Uint8Array): void;
  contextOf(transaction: Y.Transaction): WordContext | undefined;
  rowsRestored(rows: readonly { update: Uint8Array; context?: WordContext }[]): void;
  destroy(): void;
}

export function watchLostWords({
  doc,
  remoteOrigin,
  isKept,
  unconfirmed,
  onLost,
}: {
  doc: Y.Doc;
  remoteOrigin: unknown;
  isKept: LetterTest;
  unconfirmed(): readonly Uint8Array[];
  onLost(lost: readonly LostWords[]): void;
}): LostWordsWatch {
  let answered = false;
  let lostBy: (() => LetterTest) | undefined;
  const typedBefore = new Set<number>();
  const isOwn = (client: number): boolean => client === doc.clientID || typedBefore.has(client);

  const textsLosing = (transaction: Y.Transaction, test: () => LetterTest) => {
    const texts = new Set<Y.XmlText>();
    let lost: LetterTest | undefined;
    for (const [client, ranges] of transaction.deleteSet.clients) {
      const structs = doc.store.clients.get(client);
      if (!isOwn(client) || structs === undefined) continue;
      lost ??= test();
      for (const range of ranges) {
        for (let at = Y.findIndexSS(structs, range.clock); at < structs.length; at += 1) {
          const item = structs[at];
          if (item === undefined || item.id.clock >= range.clock + range.len) break;
          if (!isText(item)) continue;
          for (let offset = 0; offset < item.length; offset += 1) {
            if (!lost(client, item.id.clock + offset)) continue;
            texts.add(item.parent as Y.XmlText);
            break;
          }
        }
      }
    }
    return { lost, texts };
  };

  const onAfterTransaction = (transaction: Y.Transaction): void => {
    if (transaction.origin !== remoteOrigin || lostBy === undefined) return;
    const test = lostBy;
    lostBy = undefined;
    const { lost, texts } = textsLosing(transaction, test);
    if (lost === undefined || texts.size === 0) return;
    const isLost: LetterTest = (client, clock) =>
      isOwn(client) && lost(client, clock) && !isKept(client, clock);
    const inserted = insertedWords(doc, transaction);
    const blocks = new Map<Y.Item, LostWords & { letters: LetterRange[] }>();
    const parents = new Map<Y.Item, Y.Item | null>();
    for (const text of texts) {
      const item = text._item;
      const found = item === null ? undefined : lostWordsIn(text, transaction, isLost);
      if (item === null || found === undefined || holdsWords(inserted, found.words)) continue;
      const top = topBlock(item);
      const parent = parentItem(item);
      const held = blocks.get(top);
      if (held === undefined) {
        const { first: key, letters, words } = found;
        blocks.set(top, { key, letters, place: placeOf(top), text: words });
      } else {
        held.letters.push(...found.letters);
        held.text += `${parents.get(top) === parent ? GAP : "\n"}${found.words}`;
      }
      parents.set(top, parent);
    }
    if (blocks.size > 0) onLost([...blocks.values()]);
  };
  doc.on("afterTransaction", onAfterTransaction);

  return {
    socketOpened() {
      answered = false;
      lostBy = undefined;
    },
    frameReceived(frame) {
      lostBy = undefined;
      try {
        const decoder = createDecoder(frame);
        readField(decoder);
        if (readVarUint(decoder) !== MessageType.Sync) return;
        const kind = readVarUint(decoder);
        if (kind !== messageYjsSyncStep2 && kind !== messageYjsUpdate) return;
        if (answered && kind === messageYjsUpdate) {
          const update = readField(decoder);
          lostBy = () => {
            const named = Y.decodeUpdate(update).ds.clients as Ranges;
            return (client, clock) => !inRanges(named, client, clock);
          };
          return;
        }
        answered ||= kind === messageYjsSyncStep2;
        lostBy = () => {
          const letters = lettersOf(unconfirmed());
          return (client, clock) => inRanges(letters, client, clock);
        };
      } catch (error) {
        console.error("Could not read which words an update removes", error);
      }
    },
    contextOf(transaction) {
      const client = doc.clientID;
      const start = transaction.beforeState.get(client) ?? 0;
      const structs = doc.store.clients.get(client);
      if (structs === undefined || Y.getState(doc.store, client) === start) return undefined;
      for (let index = Y.findIndexSS(structs, start); index < structs.length; index += 1) {
        const item = structs[index];
        if (item === undefined || !isText(item) || item.deleted) continue;
        const text = (item.parent as Y.XmlText)._item;
        if (text === null) continue;
        const typedHere = item.content.str.slice(0, Math.max(0, start - item.id.clock));
        const top = topBlock(text);
        return {
          ...placeOf(top),
          block: idText(top.id.client, top.id.clock),
          left: SPACE.test(typedHere)
            ? (/\S*$/u.exec(typedHere)?.[0] ?? "")
            : wordPart(item.left, "left") + typedHere,
          right: wordPart(item.right, "right"),
          text: idText(text.id.client, text.id.clock),
        };
      }
      return undefined;
    },
    rowsRestored(rows) {
      const deletedByPerson = Y.mergeDeleteSets(rows.map((row) => Y.decodeUpdate(row.update).ds));
      const blocks = new Map<string, { context?: WordContext; texts: Map<string, Letter[][]> }>();
      for (const { update, context } of rows) {
        const block = blocks.get(context?.block ?? "") ?? {
          ...(context === undefined ? {} : { context }),
          texts: new Map<string, Letter[][]>(),
        };
        blocks.set(context?.block ?? "", block);
        const runs = block.texts.get(context?.text ?? "") ?? [];
        block.texts.set(context?.text ?? "", runs);
        for (const struct of Y.decodeUpdate(update).structs) {
          if (!isText(struct)) continue;
          const { client, clock } = struct.id;
          typedBefore.add(client);
          const letters = Array.from({ length: struct.length }, (_, offset): Letter => {
            const id = Y.createID(client, clock + offset);
            return {
              character: struct.content.str.charAt(offset),
              context,
              client,
              clock: clock + offset,
              lost:
                clock + offset < Y.getState(doc.store, client) &&
                !isKept(client, clock + offset) &&
                !Y.isDeleted(deletedByPerson, id) &&
                Y.getItem(doc.store, id).deleted,
            };
          });
          const origin = struct.origin;
          const isOrigin = (letter: Letter): boolean =>
            letter.client === origin?.client && letter.clock === origin.clock;
          const run = runs.find((candidate) => candidate.some(isOrigin));
          if (run === undefined) runs.push(letters);
          else run.splice(run.findIndex(isOrigin) + 1, 0, ...letters);
        }
      }
      const found: LostWords[] = [];
      for (const { context, texts } of blocks.values()) {
        const lines = [...texts.values()].map(wordsOfRuns).filter((line) => line !== "");
        const lost = [...texts.values()].flat(2).filter((letter) => letter.lost);
        const [first] = lost;
        if (lines.length === 0 || first === undefined) continue;
        const letters: LetterRange[] = [];
        for (const { client, clock } of lost) addLetter(letters, client, clock);
        const { own, after, before } = context ?? {};
        found.push({
          key: idText(first.client, first.clock),
          letters,
          place: {
            ...(own === undefined ? {} : { own }),
            ...(after === undefined ? {} : { after }),
            ...(before === undefined ? {} : { before }),
          },
          text: lines.join("\n"),
        });
      }
      if (found.length > 0) onLost(found);
    },
    destroy() {
      doc.off("afterTransaction", onAfterTransaction);
    },
  };
}
