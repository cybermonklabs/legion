import type { Mark, Node as ProseMirrorNode } from "@milkdown/prose/model";
import { indexedQuoteText } from "../quote-anchor.js";
import type { HeldBlock } from "./run.js";

const WORD = /[^\p{White_Space}]+/gu;
const SPACE = /^\p{White_Space}$/u;
const MARKUP: ReadonlySet<string> = new Set(["inlineCode", "strong", "emphasis", "link"]);
const TEXTBLOCKS: ReadonlySet<string> = new Set(["paragraph", "heading", "code_block"]);

export interface Range {
  readonly from: number;
  readonly to: number;
}

interface Word extends Range {
  readonly at: number;
}

interface MarkedRun extends Range {
  readonly marks: readonly Mark[];
}

interface SpelledUnit {
  readonly at: number;
  readonly marks: readonly Mark[];
}

export type Spelling = readonly SpelledUnit[];

interface TextMatch extends Range {
  readonly spells?: { readonly quote: FlatText; readonly at: number };
}

export interface QuoteMatch extends Range {
  readonly length: number;
  readonly spelled: Spelling;
}

export interface Reading {
  readonly words: string;
  find(text: FlatText): readonly TextMatch[];
}

export type Keeps = (block: HeldBlock, match: TextMatch, text: FlatText) => boolean;

export function spacedAlike(text: string): string {
  return (text.match(WORD) ?? []).join(" ");
}

export function spaceAtTheStart(text: string): string {
  let to = 0;
  while (SPACE.test(text.charAt(to))) to++;
  return text.slice(0, to);
}

export function spaceAtTheEnd(text: string): string {
  let from = text.length;
  while (SPACE.test(text.charAt(from - 1))) from--;
  return text.slice(from);
}

export function endsInSpace(text: string): boolean {
  return SPACE.test(text.charAt(text.length - 1));
}

export function trimmed(text: string): string {
  const behind = text.slice(spaceAtTheStart(text).length);
  return behind.slice(0, behind.length - spaceAtTheEnd(behind).length);
}

function lastWhere<T>(items: readonly T[], holds: (item: T) => boolean): number {
  let low = 0;
  let high = items.length;
  while (low < high) {
    const middle = (low + high) >> 1;
    if (holds(items[middle])) low = middle + 1;
    else high = middle;
  }
  return low - 1;
}

function placesOf(words: string, text: string): readonly number[] {
  const places: number[] = [];
  for (let at = text.indexOf(words); at !== -1; at = text.indexOf(words, at + 1)) places.push(at);
  return places;
}

function endsInText({ lastChild }: ProseMirrorNode): boolean {
  return lastChild === null || lastChild.isText;
}

export class FlatText {
  readonly text: string;
  readonly #holder: ProseMirrorNode;
  readonly #positions: readonly (number | undefined)[];
  #words: readonly Word[] | undefined;
  #spaced: string | undefined;
  #runs: readonly MarkedRun[] | undefined;
  readonly #lacking = new Map<string, Uint32Array>();

  constructor(holder: ProseMirrorNode, textFollows = false) {
    const { text, positions } = indexedQuoteText(holder);
    this.#holder = holder;
    this.text = textFollows && text !== "" ? `${text} ` : text;
    this.#positions = positions;
  }

  get spaced(): string {
    this.#spaced ??= spacedAlike(this.text);
    return this.#spaced;
  }

  positionOf(unit: number): number {
    return this.#positions[unit] ?? (this.#positions[unit - 1] as number) + 1;
  }

  unitAt(position: number): number {
    let low = 0;
    let high = this.#positions.length;
    while (low < high) {
      const middle = (low + high) >> 1;
      if (this.positionOf(middle) < position) low = middle + 1;
      else high = middle;
    }
    return low;
  }

  unitsOf(at: number): Range {
    const words = this.#allWords();
    const index = lastWhere(words, (word) => word.at <= at);
    const { at: first, from, to } = words[index];
    const unit = from + at - first;
    return unit < to ? { from: unit, to: unit + 1 } : { from: to, to: words[index + 1].from };
  }

  marksOver({ from, to }: Range): readonly Mark[] {
    const runs = this.#allRuns();
    const marks: Mark[] = [];
    for (
      let index = Math.max(
        0,
        lastWhere(runs, (run) => run.from <= from)
      );
      ;
      index++
    ) {
      const run = runs[index];
      if (run === undefined || run.from >= to) return marks;
      if (run.to > from) marks.push(...run.marks);
    }
  }

  holdsMarkup(): boolean {
    return this.#allRuns().some(({ marks }) => marks.length > 0);
  }

  spacesBehind(to: number): number {
    const $to = this.#holder.resolve(this.positionOf(to - 1) + 1);
    const block = $to.parent;
    if (!TEXTBLOCKS.has(block.type.name)) return 0;
    let end = block.content.size;
    for (const { text } of [...block.children].reverse()) {
      if (text === undefined) break;
      const space = spaceAtTheEnd(text).length;
      end -= space;
      if (space < text.length) break;
    }
    return $to.parentOffset >= end ? block.content.size - $to.parentOffset : 0;
  }

  stretchesWith(mark: string): readonly Range[] {
    const stretches: { from: number; to: number }[] = [];
    this.#eachCarrying(mark, (at) => {
      const last = stretches.at(-1);
      if (last?.to === at) last.to++;
      else stretches.push({ from: at, to: at + 1 });
    });
    return stretches;
  }

  carries(mark: string, { from, to }: Range): boolean {
    let lacking = this.#lacking.get(mark);
    if (lacking === undefined) {
      const carried = new Uint32Array(this.spaced.length + 1);
      this.#eachCarrying(mark, (at) => {
        carried[at + 1] = 1;
      });
      for (let at = 1; at < carried.length; at++) carried[at] = carried[at - 1] + 1 - carried[at];
      lacking = carried;
      this.#lacking.set(mark, lacking);
    }
    return lacking[to] === lacking[from];
  }

  #eachCarrying(mark: string, visit: (at: number) => void): void {
    const carrying = new Uint8Array(this.text.length);
    for (const { from, to, marks } of this.#allRuns()) {
      if (marks.some(({ type }) => type.name === mark)) carrying.fill(1, from, to);
    }
    const words = this.#allWords();
    for (const [index, { at, from, to }] of words.entries()) {
      for (let unit = from; unit < to; unit++) if (carrying[unit] === 1) visit(at + unit - from);
      const next = words[index + 1];
      if (next !== undefined && carrying.subarray(to, next.from).includes(1)) visit(next.at - 1);
    }
  }

  #allWords(): readonly Word[] {
    if (this.#words === undefined) {
      let at = 0;
      this.#words = Array.from(this.text.matchAll(WORD), ({ 0: word, index }) => {
        const own = { at, from: index, to: index + word.length };
        at += word.length + 1;
        return own;
      });
    }
    return this.#words;
  }

  #allRuns(): readonly MarkedRun[] {
    if (this.#runs === undefined) {
      const runs: MarkedRun[] = [];
      let unit = 0;
      this.#holder.descendants((node) => {
        if (!node.isText) return;
        if (this.#positions[unit] === undefined) unit++;
        const from = unit;
        unit += node.nodeSize;
        const marks = node.marks.filter(({ type }) => MARKUP.has(type.name));
        runs.push({ from, to: unit, marks });
      });
      this.#runs = runs;
    }
    return this.#runs;
  }
}

const FLAT_TEXTS = new WeakMap<ProseMirrorNode, FlatText>();

export function flatTextOf(holder: ProseMirrorNode): FlatText {
  const held = FLAT_TEXTS.get(holder) ?? new FlatText(holder);
  FLAT_TEXTS.set(holder, held);
  return held;
}

export function textblocksIn(doc: ProseMirrorNode): readonly HeldBlock[] {
  const blocks: HeldBlock[] = [];
  doc.descendants((node, pos) => {
    if (TEXTBLOCKS.has(node.type.name)) blocks.push({ node, pos });
    return !node.isTextblock;
  });
  return blocks;
}

export function readAsWritten(quote: string): Reading {
  return {
    words: spacedAlike(quote),
    find: ({ text }) => placesOf(quote, text).map((from) => ({ from, to: from + quote.length })),
  };
}

function spacedPlaces(words: string, text: FlatText): readonly (TextMatch & { at: number })[] {
  return placesOf(words, text.spaced).map((at) => ({
    at,
    from: text.unitsOf(at).from,
    to: text.unitsOf(at + words.length - 1).to,
  }));
}

function throughEndSpace(matches: readonly TextMatch[], text: FlatText): readonly TextMatch[] {
  return matches.map((match) => ({ ...match, to: match.to + text.spacesBehind(match.to) }));
}

export function readSpacedAlike(quote: string): Reading {
  const words = spacedAlike(quote);
  return {
    words,
    find: (text) => {
      const matches = spacedPlaces(words, text);
      return endsInSpace(quote) ? throughEndSpace(matches, text) : matches;
    },
  };
}

export function readAsMarkdown(written: string, quote: FlatText): Reading {
  const words = quote.spaced;
  const carried = [...MARKUP].map((mark) => ({ mark, stretches: quote.stretchesWith(mark) }));
  return {
    words,
    find: (text) => {
      const matches = spacedPlaces(words, text)
        .filter(({ at }) =>
          carried.every(({ mark, stretches }) =>
            stretches.every(({ from, to }) => text.carries(mark, { from: at + from, to: at + to }))
          )
        )
        .map(({ at, from, to }) => ({ from, to, spells: { quote, at } }));
      return endsInSpace(written) || endsInSpace(quote.text)
        ? throughEndSpace(matches, text)
        : matches;
    },
  };
}

function spelledBy({ spells }: TextMatch, text: FlatText, start: number): Spelling {
  if (spells === undefined) return [];
  const { quote, at } = spells;
  const indexes = Array.from({ length: quote.spaced.length }, (_, index) => index);
  return indexes.flatMap((index) => {
    const marks = quote.marksOver(quote.unitsOf(index));
    const { from, to } = text.unitsOf(at + index);
    return Array.from({ length: to - from }, (_, unit) => ({
      at: start + text.positionOf(from + unit),
      marks,
    }));
  });
}

function placed(match: TextMatch, text: FlatText, start: number): QuoteMatch {
  return {
    from: start + text.positionOf(match.from),
    to: start + text.positionOf(match.to - 1) + 1,
    length: match.to - match.from,
    spelled: spelledBy(match, text, start),
  };
}

export function matchesInside(
  doc: ProseMirrorNode,
  reading: Reading,
  keeps?: Keeps
): readonly QuoteMatch[] {
  const blocks = textblocksIn(doc);
  return blocks.flatMap((block, index) => {
    const { node, pos } = block;
    const textFollows =
      !endsInText(node) && blocks.slice(index + 1).some((next) => next.node.textContent !== "");
    const text = textFollows ? new FlatText(node, true) : flatTextOf(node);
    return reading
      .find(text)
      .filter((match) => keeps === undefined || keeps(block, match, text))
      .map((match) => placed(match, text, pos + 1));
  });
}

export function matchesAcross(doc: ProseMirrorNode, reading: Reading): readonly QuoteMatch[] {
  const text = flatTextOf(doc);
  return reading.find(text).map((match) => placed(match, text, 0));
}

function within({ from, to }: Range, { at }: SpelledUnit): boolean {
  return at >= from && at < to;
}

export function spellsMark(spelled: Spelling, mark: string, range: Range): boolean {
  const units = spelled.filter((unit) => within(range, unit));
  return (
    units.length > 0 && units.every(({ marks }) => marks.some(({ type }) => type.name === mark))
  );
}

export function spellsAnotherLink(spelled: Spelling, link: Mark, range: Range): boolean {
  return spelled.some((unit) => {
    if (!within(range, unit)) return false;
    const own = unit.marks.find(({ type }) => type === link.type);
    if (own === undefined) return false;
    const { href, title } = own.attrs;
    return href !== link.attrs.href || (title || "") !== (link.attrs.title || "");
  });
}
