/**
 * Keeps a web address or an email that a document holds as plain text plain in what the writer
 * writes. GFM's literal autolinks, the tokenizer's (micromark-extension-gfm-autolink-literal) and
 * the transform over each text node the reader makes (mdast-util-gfm-autolink-literal), make such
 * text a link the document does not hold. No escape or character reference stops the transform,
 * which reads the decoded text: an edit beside the address would read back with a link mark the
 * document never had, and be refused.
 *
 * Where the plain text of a paragraph, heading or table cell holds what every literal of those
 * pinned readers holds (`@`, or `www.`, `http://` or `https://` in any case: `MAY_HOLD_LITERAL`),
 * the whole writing is read back by `readSyntax`, the engine's own reader with its transforms,
 * with an empty definition of each footnote label the tree calls after it (`standInDefinitions`). A
 * link that reading holds over a range where the textblock holds no link is a literal of its plain
 * text. Inside each such range an empty link goes after the first character of every `www.`,
 * `http://` and `https://`, and before every `@`, where plain text holds the characters on both
 * sides: the reader drops an empty link from the document, and the text on either side of it is a
 * text node of its own, so no literal starts there. Every textblock's empty links go in together,
 * and the writing is read again until it holds no such link and each textblock that took empty
 * links reads as it first read but for those links. A reading that finds no place where an empty
 * link can go, whose textblocks the tree's do not match, or that still holds such a link after
 * `ROUNDS` readings leaves the first writing, which the write's own read-back then refuses.
 *
 * Writer only: it wraps the compiler, and `serializeProcessor` in `./lib-headless`, the one writer,
 * installs it last, so the writing it reads is the whole writing.
 */

import type { MarkdownNode } from "@milkdown/kit/transformer";
import type { Processor } from "unified";
import { emptyLink } from "./empty-links.js";
import { textblocksOf, withReplaced } from "./without-empty-texts.js";
import { labelValue } from "./written-footnotes.js";

/** What the text of any literal of the pinned readers holds. */
const MAY_HOLD_LITERAL = /@|www\.|https?:\/\//i;

/** Where a literal starts: an empty link goes after the first character of `www.`, `http://` and
 *  `https://`, and before `@`. */
const LITERAL_STARTS = /www\.|https?:\/\/|@/gi;

/** How many times a writing is read: its first reading, then two more after empty links. */
const ROUNDS = 3;

/** The text a leaf holds in a textblock's text, as each reader counts it. */
function leafText(node: MarkdownNode): string {
  if (node.type === "text" || node.type === "inlineCode") return String(node.value ?? "");
  return node.type === "break" ? "\n" : "\uFFFC";
}

function isLink(node: MarkdownNode): boolean {
  return node.type === "link" || node.type === "linkReference";
}

/** A textblock as a reader holds it: its text (`leafText` of each leaf), each link's address over
 *  each range it covers and each other node's type over its range (`url from to`, `type from
 *  to`), and the ranges plain text holds outside any link (`plain`). */
interface Reading {
  readonly text: string;
  readonly links: readonly string[];
  readonly marks: readonly string[];
  readonly plain: readonly (readonly [number, number])[];
}

function readingOf(block: MarkdownNode): Reading {
  let text = "";
  const links: string[] = [];
  const marks: string[] = [];
  const plain: [number, number][] = [];
  const visit = (node: MarkdownNode, linked: boolean): void => {
    const from = text.length;
    if (node.children !== undefined) {
      for (const child of node.children) visit(child, linked || isLink(node));
      // An empty link, the one this module writes, holds no text: the document drops it.
      if (text.length === from) return;
      if (node.type === "link") links.push(`${String(node.url)} ${from} ${text.length}`);
      else marks.push(`${node.type} ${from} ${text.length}`);
      return;
    }
    text += leafText(node);
    if (node.type !== "text") marks.push(`${node.type} ${from} ${text.length}`);
    else if (!linked && text.length > from) {
      const last = plain.at(-1);
      if (last !== undefined && last[1] === from) last[1] = text.length;
      else plain.push([from, text.length]);
    }
  };
  for (const child of block.children ?? []) visit(child, false);
  return { text, links, marks, plain };
}

/** Whether a run of plain text in `reading` holds what a literal holds. */
function mayHoldLiteral(reading: Reading): boolean {
  return reading.plain.some(([from, to]) => MAY_HOLD_LITERAL.test(reading.text.slice(from, to)));
}

/** Whether plain text holds the characters at `place - 1` and `place` of `reading`'s text. */
function plainAround(reading: Reading, place: number): boolean {
  return reading.plain.some(([from, to]) => from < place && place < to);
}

/** `block` with an empty link (./empty-links.ts) at each of `places`, offsets of its text
 *  (`readingOf`). */
function withEmptyLinks(block: MarkdownNode, places: ReadonlySet<number>): MarkdownNode {
  let offset = 0;
  const visit = (node: MarkdownNode, linked: boolean): MarkdownNode[] => {
    if (node.children !== undefined) {
      const children = node.children.flatMap((child) => visit(child, linked || isLink(node)));
      return [{ ...node, children }];
    }
    const value = leafText(node);
    const from = offset;
    offset += value.length;
    if (node.type !== "text" || linked) return [node];
    const parts: MarkdownNode[] = [];
    let start = 0;
    for (let at = 0; at < value.length; at++) {
      if (!places.has(from + at)) continue;
      if (at > start) parts.push({ ...node, value: value.slice(start, at) });
      parts.push(emptyLink());
      start = at;
    }
    if (parts.length === 0) return [node];
    parts.push({ ...node, value: value.slice(start) });
    return parts;
  };
  return { ...block, children: (block.children ?? []).flatMap((child) => visit(child, false)) };
}

/** The places in `held`'s text where empty links break each literal `reading` holds over plain
 *  text, a link `held` does not hold. Undefined where the two texts differ, so no place can be
 *  read off. */
function literalBreaks(held: Reading, reading: Reading): number[] | undefined {
  if (reading.text !== held.text) return undefined;
  const heldLinks = new Set(held.links);
  const places: number[] = [];
  for (const link of reading.links) {
    if (heldLinks.has(link)) continue;
    const [from, to] = link.split(" ").slice(-2).map(Number) as [number, number];
    LITERAL_STARTS.lastIndex = from;
    for (let match = LITERAL_STARTS.exec(held.text); match !== null && match.index < to; ) {
      const place = match[0] === "@" ? match.index : match.index + 1;
      if (plainAround(held, place)) places.push(place);
      match = LITERAL_STARTS.exec(held.text);
    }
  }
  return places;
}

/** Whether `after`, a reading of a textblock with empty links, reads as `first`, its first
 *  reading, but for the links `held` does not hold, which it holds no more. */
function readsAsBefore(held: Reading, first: Reading, after: Reading): boolean {
  const heldLinks = new Set(held.links);
  const kept = first.links.filter((link) => heldLinks.has(link));
  const same = (one: readonly string[], other: readonly string[]): boolean =>
    one.length === other.length && one.every((item, index) => item === other[index]);
  return after.text === first.text && same(after.links, kept) && same(after.marks, first.marks);
}

/**
 * An empty footnote definition of each label `tree` calls, each after a blank line, spelled as the
 * writer spells a call's label (./written-footnotes.ts); "" where it calls none. Read after a
 * writing of `tree`, every call reads as a call wherever its definition stands. A call whose
 * definition the writing does not hold, as in a window of a document's blocks that pmdoc's Splice
 * writes, otherwise reads as its text `[^label]`, which the textblock does not hold: no empty link
 * could be placed in it, where the whole document's writing places one.
 */
function standInDefinitions(tree: MarkdownNode): string {
  const labels = new Set<string>();
  const visit = (node: MarkdownNode): void => {
    if (node.type === "footnoteReference") labels.add(String(node.label ?? ""));
    for (const child of node.children ?? []) visit(child);
  };
  visit(tree);
  let definitions = "";
  for (const label of labels) definitions += `\n\n[^${labelValue(label)}]:`;
  return definitions;
}

/**
 * unified plugin, used after every other plugin that wraps the compiler remark-stringify sets: the
 * writer it sets writes each textblock that a pinned reader would read a literal link into with
 * the empty links that keep its plain text plain (see the module comment). `readSyntax` is the
 * engine's own reader with its transforms.
 */
export function remarkPlainAddresses(
  this: Processor,
  readSyntax: (markdown: string) => unknown
): void {
  const compile = this.compiler;
  if (compile === undefined) {
    throw new Error("remarkPlainAddresses wraps the compiler remark-stringify sets");
  }
  // unified types the tree as a node of any kind; it is the one Milkdown's serializer built.
  this.compiler = (tree, file) => {
    const written = compile(tree as never, file);
    const blocks = textblocksOf(tree as MarkdownNode);
    const held = blocks.map(readingOf);
    if (typeof written !== "string" || !held.some(mayHoldLiteral)) return written;
    const definitions = standInDefinitions(tree as MarkdownNode);
    const readings = (markdown: string): Reading[] | undefined => {
      const read = textblocksOf(readSyntax(markdown + definitions) as MarkdownNode)
        // The stand-in of a label no call can name, such as an empty one, reads as a paragraph.
        .filter((block) => (block.position?.start.offset ?? 0) < markdown.length)
        .map(readingOf);
      return read.length === held.length ? read : undefined;
    };
    const writtenWith = (at: readonly Set<number>[]): string => {
      const replaced = new Map<MarkdownNode, MarkdownNode>();
      for (const [index, block] of blocks.entries()) {
        const placed = at[index];
        if (placed !== undefined && placed.size > 0) {
          replaced.set(block, withEmptyLinks(block, placed));
        }
      }
      return String(compile(withReplaced(tree as MarkdownNode, replaced) as never, file));
    };
    const first = readings(written);
    const places = held.map(() => new Set<number>());
    let reading = first;
    let candidate = written;
    for (let read = 1; first !== undefined && reading !== undefined; read++) {
      let found = false;
      let added = false;
      for (const [index, block] of held.entries()) {
        const breaks = literalBreaks(block, reading[index] as Reading) ?? [];
        found ||= breaks.length > 0;
        for (const place of breaks) {
          const before = places[index]?.size;
          places[index]?.add(place);
          added ||= places[index]?.size !== before;
        }
      }
      if (!found) {
        const kept = held.every(
          (block, index) =>
            places[index]?.size === 0 ||
            readsAsBefore(block, first[index] as Reading, reading?.[index] as Reading)
        );
        if (read === 1 || !kept) break;
        return candidate;
      }
      if (read === ROUNDS || !added) break;
      candidate = writtenWith(places);
      reading = readings(candidate);
    }
    return written;
  };
}
