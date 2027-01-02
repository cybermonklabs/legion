import { MessageType } from "@hocuspocus/provider";
import { createDecoder, readVarUint } from "lib0/decoding";
import { messageYjsSyncStep2, messageYjsUpdate } from "y-protocols/sync";
import * as Y from "yjs";

import type { LetterRange, LostWords, StandsAt, WordContext } from "./lost-words-store";
import { readField } from "./sync-wire";
import {
  blocksOf,
  comparePaths,
  idText,
  inDocumentOrder,
  parentItem,
  pathIn,
  placeOf,
  topBlock,
} from "./word-places";

const SPACE = /\s/u;
const WORDS = /\S+/gu;
const GAP = " … ";

type Ranges = Map<number, { clock: number; len: number }[]>;
type LetterTest = (client: number, clock: number) => boolean;
type TextItem = Y.Item & { content: Y.ContentString };

const isText = (struct: Y.Item | Y.GC | Y.Skip | null): struct is TextItem =>
  struct instanceof Y.Item && struct.content instanceof Y.ContentString;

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

function writtenTexts(doc: Y.Doc, transaction: Y.Transaction): string[] {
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
  return [...texts].map(standingText);
}

function besideEachOther(words: readonly string[], at: number): string[] {
  const word = words[at] ?? "";
  if (words.length === 1) return [word];
  return [words.slice(at - 1, at + 1), words.slice(at, at + 2)]
    .filter((pair) => pair.length === 2)
    .map((pair) => pair.join(" "));
}

function wordPairs(texts: readonly string[]): ReadonlySet<string> {
  return new Set(
    texts.flatMap((text) => {
      const words = text.match(WORDS) ?? [];
      return words.flatMap((_, at) => besideEachOther(words, at));
    })
  );
}

function lostWordsIn(
  text: Y.XmlText,
  transaction: Y.Transaction,
  lost: LetterTest,
  written: ReadonlySet<string>
): { first: string; letters: LetterRange[]; words: string } | undefined {
  let before = "";
  let first: string | undefined;
  const letters: LetterRange[] = [];
  const lostAt = new Set<number>();
  for (let item = text._start; item !== null; item = item.right) {
    if (!isText(item)) continue;
    if (item.id.clock >= (transaction.beforeState.get(item.id.client) ?? 0)) continue;
    if (item.deleted && !Y.isDeleted(transaction.deleteSet, item.id)) continue;
    for (let offset = 0; item.deleted && offset < item.length; offset += 1) {
      if (!lost(item.id.client, item.id.clock + offset)) continue;
      lostAt.add(before.length + offset);
      first ??= idText(item.id.client, item.id.clock + offset);
      addLetter(letters, item.id.client, item.id.clock + offset);
    }
    before += item.content.str;
  }
  const pieces: { from: number; to: number; kept: boolean }[] = [];
  let touches = false;
  const words = [...before.matchAll(WORDS)];
  const spelled = words.map(([word]) => word);
  for (const [index, word] of words.entries()) {
    const to = word.index + word[0].length;
    let isLost = false;
    for (let at = word.index; at < to; at += 1) isLost ||= lostAt.has(at);
    const kept = besideEachOther(spelled, index).some((pair) => written.has(pair));
    const last = pieces.at(-1);
    if (isLost && touches && last !== undefined) {
      last.to = to;
      last.kept &&= kept;
    } else if (isLost) pieces.push({ from: word.index, kept, to });
    touches = isLost;
  }
  const gone = pieces.filter((piece) => !piece.kept);
  if (first === undefined || gone.length === 0) return undefined;
  return { first, letters, words: gone.map(({ from, to }) => before.slice(from, to)).join(GAP) };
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
  onLost(lost: readonly LostWords[], standsAt: StandsAt): void;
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
    const written = wordPairs(writtenTexts(doc, transaction));
    const blocks = new Map<Y.Item, LostWords & { letters: LetterRange[] }>();
    const parents = new Map<Y.Item, Y.Item | null>();
    for (const text of inDocumentOrder(doc, texts)) {
      const item = text._item;
      const found = item === null ? undefined : lostWordsIn(text, transaction, isLost, written);
      if (item === null || found === undefined) continue;
      const top = topBlock(item);
      const parent = parentItem(item);
      const held = blocks.get(top);
      if (held === undefined) {
        const { first: key, letters, words } = found;
        const block = idText(top.id.client, top.id.clock);
        blocks.set(top, { block, key, letters, place: placeOf(top), text: words });
      } else {
        held.letters.push(...found.letters);
        held.text += `${parents.get(top) === parent ? GAP : "\n"}${found.words}`;
      }
      parents.set(top, parent);
    }
    if (blocks.size > 0) onLost([...blocks.values()], blocksOf(doc));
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
        const update = kind === messageYjsUpdate ? readField(decoder) : undefined;
        const comparesUnsent = !answered || update === undefined;
        answered ||= update === undefined;
        lostBy = () => {
          const unsent: Ranges = comparesUnsent ? lettersOf(unconfirmed()) : new Map();
          const named =
            update === undefined ? undefined : (Y.decodeUpdate(update).ds.clients as Ranges);
          return (client, clock) =>
            inRanges(unsent, client, clock) ||
            (named !== undefined && !inRanges(named, client, clock));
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
          at: pathIn(top, item),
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
      const pathOf = (run: readonly Letter[] | undefined) => run?.[0]?.context?.at;
      for (const [block, { context, texts }] of blocks) {
        const inOrder = [...texts.values()]
          .map((runs) => runs.sort((left, right) => comparePaths(pathOf(left), pathOf(right))))
          .sort(([left], [right]) => comparePaths(pathOf(left), pathOf(right)));
        const lines = inOrder.map(wordsOfRuns).filter((line) => line !== "");
        const lost = inOrder.flat(2).filter((letter) => letter.lost);
        const [first] = lost;
        if (lines.length === 0 || first === undefined) continue;
        const letters: LetterRange[] = [];
        for (const { client, clock } of lost) addLetter(letters, client, clock);
        const { own, after, before } = context ?? {};
        found.push({
          block,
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
      if (found.length > 0) onLost(found, blocksOf(doc));
    },
    destroy() {
      doc.off("afterTransaction", onAfterTransaction);
    },
  };
}
