/**
 * The editor's property of a person's transaction (INFRA-4848, R1; `src/typed-email-links.ts`),
 * held by generated edit sequences: whatever kind of edit a person dispatches, in each word one of
 * its steps touched, no `mailto:` link whose text was its target's whole address covers less or
 * more than the run R1's rule links whole (`emailLinksInText`) with the rule-shaped links off, or
 * with it alone off, or targets another address than that run, and in each textblock one of its
 * steps touched, no word a space or a line end follows holds an unlinked run the rule links whole,
 * with the rule-shaped links off or with the links as they stand; inside the text a plain-text
 * paste puts in, each link is the engine's reading of that text.
 *
 * From a fixed seed it draws sequences of dispatches over the deep review's shapes
 * (`tests/review-shapes.ts`, the port of `pmdoc/pmdoctest/reviewshapes`'s generator, which the sha256 of its
 * markdowns holds to it): a typed character (drawn from the shape's own characters, a space, `.`,
 * `-`, `/` and `@`), Enter, Shift-Enter, Mod-b,
 * Mod-i and Mod-e over a drawn range, a paste of plain text and one of HTML (a drawn shape or a
 * drawn part of one, with and without a `mailto:` link) and a paste with Shift held, with and
 * without HTML on the clipboard, each over a drawn selection (a caret, a drawn range, or the whole
 * document after Mod-a) and each as prosemirror-view's `doPaste` makes it, a drop from outside the
 * editor and a drag within it, the deletion of a drawn range, and undo and redo (Mod-z and
 * Mod-Shift-z, which reach prosemirror-history and y-prosemirror's undo manager: its undo once
 * history has nothing left to undo, and its redo while it took the last undo, `src/redo-key.ts`).
 * Each sequence starts from a document the headless engine reads from a drawn shape, or from an
 * empty one, as the room's first content, and draws from a generator of its own, seeded by the
 * seed and its index.
 *
 * After each dispatch it checks the property in every word one of the dispatch's steps touched,
 * which it finds by its own reading of the steps, not the plugin's: each step's range mapped to the
 * final document (a replace's inserted range or the point of a deletion, a `ReplaceAroundStep`'s
 * whole range with its gap, a mark step's `from`..`to`, none for a step that changes only
 * attributes), a y-prosemirror undo or redo narrowed to where the two documents differ, and none
 * for the plugin's own appended transaction. After a paste the engine reads (the clipboard
 * plugin's `'pasted-reading'` paste), whose pasted text it finds as the new ranges of the paste's
 * own steps' maps, it checks instead that each touched word wholly inside the pasted text holds,
 * in every character, the links the headless engine's reading of the pasted text gives it, and
 * that in the pasted characters of each other touched word the targets agree with that reading in
 * both directions, then the property in those edge words. The ended words it checks for an
 * unlinked run the rule links are every ended word of a textblock a step touched, but those wholly
 * inside the pasted text. After every dispatch no inline node that is no text holds a mark in the
 * editor's document (R4, `src/typed-leaf-marks.ts`). After a y-prosemirror undo or redo, once the
 * plugin's microtask has run, the room's Yjs document reads as the editor's document and the undo
 * and redo depths are as the undo left them. Every kind is drawn and counted, and a kind that ran
 * 0 times fails it. A failing sequence prints the seed, its index and its dispatches, and
 * `TYPED_EMAIL_LINKS_SEQUENCES=<index>` replays it alone.
 *
 * Its default count is a run that takes at most 23 s, half of the package's per-test timeout
 * (47 s, `package.json`), in the issue's pod beside one other busy process; `TYPED_EMAIL_LINKS_FULL=1`
 * runs one sequence from every shape, each starting from its shape, for which the run needs its own
 * `--timeout`.
 */

import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode, ResolvedPos } from "@milkdown/kit/prose/model";
import { Slice } from "@milkdown/kit/prose/model";
import { type EditorState, TextSelection, type Transaction } from "@milkdown/kit/prose/state";
import {
  AddMarkStep,
  AddNodeMarkStep,
  AttrStep,
  DocAttrStep,
  Mapping,
  RemoveMarkStep,
  RemoveNodeMarkStep,
  ReplaceAroundStep,
  ReplaceStep,
  type Step,
  StepMap,
} from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as proseView from "@milkdown/kit/prose/view";
import { ySyncPluginKey, yXmlFragmentToProseMirrorRootNode } from "y-prosemirror";
import { createHeadlessProof } from "../src/lib-headless.js";
import { typedEmailLinksKey } from "../src/typed-email-links";
import { emailLinksInText, type TextRun, textRunsOf } from "../src/whole-email-links.js";
import { serverBlockSchema as blockSchema } from "./block-schema-fixture";
import { type MarksEditor, withMarksEditor } from "./marks-editor";
import { withHTMLElementGlobal } from "./paste";
import { REVIEW_SHAPES, REVIEW_SHAPES_SHA256 } from "./review-shapes";

/** The draw's seed. */
const SEED = 4848;
/** The sequences of a default run: a run of them takes at most 23 s, half of 47 s, in the issue's
 *  pod with one other process busy on its second CPU. */
const DEFAULT_SEQUENCES = 200;
/** Dispatches drawn for each sequence. */
const DISPATCHES = 10;
const FULL = process.env.TYPED_EMAIL_LINKS_FULL === "1";

/** The seed of sequence `index`'s own generator: the draw's seed mixed with the index. */
function sequenceSeed(index: number): number {
  return (SEED ^ Math.imul(index + 1, 0x9e3779b1)) >>> 0;
}

/** `reviewshapes.SHA256`, read from the generator's own source. */
const GENERATOR_SHA256 = /const SHA256 = "([0-9a-f]{64})"/.exec(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/pmdoctest/reviewshapes/reviewshapes.go",
      import.meta.url
    ),
    "utf8"
  )
)?.[1];

/** mulberry32: a small generator whose draws depend on the seed alone. */
function generator(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = state;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

class Draw {
  private readonly next: () => number;
  constructor(seed: number) {
    this.next = generator(seed);
  }
  int(bound: number): number {
    return Math.floor(this.next() * bound);
  }
  chance(probability: number): boolean {
    return this.next() < probability;
  }
  pick<T>(items: readonly T[]): T {
    return items[this.int(items.length)];
  }
  weighted<T extends string>(weights: Readonly<Record<T, number>>): T {
    const entries = Object.entries(weights) as [T, number][];
    let at = this.next() * entries.reduce((sum, [, weight]) => sum + weight, 0);
    for (const [kind, weight] of entries) {
      at -= weight;
      if (at < 0) return kind;
    }
    return entries[entries.length - 1][0];
  }
}

/** The kinds of person's transaction the test draws, with their weights. */
const KIND_WEIGHTS = {
  type: 30,
  enter: 5,
  "shift-enter": 4,
  "mod-b": 4,
  "mod-i": 4,
  "mod-e": 4,
  "paste text": 8,
  "paste html": 5,
  "paste with shift, html": 4,
  "paste with shift, no html": 4,
  drop: 4,
  drag: 4,
  delete: 6,
  undo: 7,
  redo: 5,
} as const;

type Kind = keyof typeof KIND_WEIGHTS;

/** What the run counts: each kind, and the undo and redo y-prosemirror's undo manager made. */
type Counted = Kind | "undo through y-prosemirror" | "redo through y-prosemirror";

const SNIPPETS = [
  "alice@example.com",
  "[x@y.co](mailto:x@y.co)",
  "agent-hosts@example.com",
  "bob@example.co",
  ".uk",
  "x-",
  "a/",
  "@example.com",
  "foo bar baz",
  "[docs](https://example.com)",
  "[write to us](mailto:a@b.co)",
  "projects/example-project/serviceAccounts/agent-[hosts@example-project.iam.gserviceaccount.com](mailto:hosts@example-project.iam.gserviceaccount.com)",
  "one\n\n- two@example.com",
];

/** prosemirror-view's own clipboard parser, as `tests/paste.ts` reads it. */
const parseFromClipboard = (
  proseView as unknown as {
    __parseFromClipboard: (
      view: EditorView,
      text: string,
      html: string | null,
      plainText: boolean,
      context: ResolvedPos
    ) => Slice | null;
  }
).__parseFromClipboard;

/** A paste as prosemirror-view's `doPaste` makes it: the view reads the clipboard into a slice
 *  (as plain text when Shift is held, `preferPlain`), offers it to every `handlePaste`, and puts
 *  it in itself when none takes it. A paste the clipboard plugin declines, as in a code block,
 *  reaches the next plugin's `handlePaste` with that slice. */
function paste(view: EditorView, html: string, text: string, preferPlain: boolean): void {
  const slice = parseFromClipboard(
    view,
    text,
    html === "" ? null : html,
    preferPlain,
    view.state.selection.$from
  );
  const event = {
    clipboardData: {
      getData: (type: string) => (type === "text/html" ? html : type === "text/plain" ? text : ""),
    },
  } as unknown as ClipboardEvent;
  if (view.someProp("handlePaste", (handle) => handle(view, event, slice ?? Slice.empty))) return;
  if (slice) view.dispatch(view.state.tr.replaceSelection(slice));
}

function escapeHtml(text: string): string {
  return text.replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
}

const ADDRESS_PATTERN = /[\w.+-]+@[\w-]+(?:\.[\w-]+)+/;

/** HTML a browser copy of `text` could carry, with a `mailto:` link on its first address, or on
 *  one after it, when `linked`. */
function htmlOf(text: string, linked: boolean): string {
  const lines = text.split("\n").filter((line) => line.trim() !== "");
  const body = lines.map(escapeHtml);
  if (linked) {
    const found = lines.findIndex((line) => ADDRESS_PATTERN.test(line));
    if (found >= 0) {
      const line = lines[found];
      const match = ADDRESS_PATTERN.exec(line);
      if (match !== null) {
        const before = line.slice(0, match.index);
        const after = line.slice(match.index + match[0].length);
        body[found] =
          `${escapeHtml(before)}<a href="mailto:${match[0]}">${escapeHtml(match[0])}</a>${escapeHtml(after)}`;
      }
    } else {
      body.push('<a href="mailto:alice@example.com">alice@example.com</a>');
    }
  }
  return body.map((line) => `<p>${line}</p>`).join("");
}

/** Each textblock of `doc` with the position its content starts at. */
function textblocks(doc: ProseMirrorNode): { node: ProseMirrorNode; start: number }[] {
  const out: { node: ProseMirrorNode; start: number }[] = [];
  doc.descendants((node, pos) => {
    if (!node.isTextblock) return true;
    out.push({ node, start: pos + 1 });
    return false;
  });
  return out;
}

/** The inline text of `runs`: each run's text, an inline node that is no text as one character. */
function inlineText(runs: readonly TextRun[]): string {
  return runs.map((run) => run.text).join("");
}

/** A word of a textblock: the text between two whitespace characters or line breaks, or the
 *  textblock's edge, as offsets into its inline text, and whether it is ended. */
interface Word {
  readonly from: number;
  readonly to: number;
  readonly ended: boolean;
}

/** The words of a textblock whose runs are `runs`; `followed` says another textblock follows it. */
function wordsOf(runs: readonly TextRun[], followed: boolean): Word[] {
  const text = inlineText(runs);
  const breaks = new Set<number>();
  let offset = 0;
  for (const run of runs) {
    if (run.node === "hardBreak") breaks.add(offset);
    offset += run.text.length;
  }
  const words: Word[] = [];
  let start = 0;
  for (let at = 0; at <= text.length; at += 1) {
    if (at === text.length || breaks.has(at) || /\s/u.test(text.charAt(at))) {
      words.push({ from: start, to: at, ended: at < text.length || followed });
      start = at + 1;
    }
  }
  return words;
}

/** A maximal run of one link target in a textblock: its offsets and its target. */
interface LinkRun {
  readonly from: number;
  readonly to: number;
  readonly href: string;
}

function linkRunsOf(runs: readonly TextRun[]): LinkRun[] {
  const links: LinkRun[] = [];
  let offset = 0;
  for (const run of runs) {
    const end = offset + run.text.length;
    const last = links.at(-1);
    if (run.link !== null && run.node === undefined) {
      if (last !== undefined && last.to === offset && last.href === run.link) {
        links[links.length - 1] = { ...last, to: end };
      } else {
        links.push({ from: offset, to: end, href: run.link });
      }
    }
    offset = end;
  }
  return links;
}

function addressOf(href: string): string | null {
  return href.startsWith("mailto:") ? href.slice("mailto:".length) : null;
}

/** One `view.dispatch`: the state before it, every transaction it applied, root and appended,
 *  and the state after it. */
interface Dispatched {
  readonly before: EditorState;
  readonly transactions: readonly Transaction[];
  readonly after: EditorState;
}

function rootOf(tr: Transaction): Transaction {
  return (tr.getMeta("appendedTransaction") as Transaction | undefined) ?? tr;
}

function isYUndoRedo(tr: Transaction): boolean {
  const sync = tr.getMeta(ySyncPluginKey) as
    | { isChangeOrigin?: boolean; isUndoRedoOperation?: boolean }
    | undefined;
  return sync?.isChangeOrigin === true && sync.isUndoRedoOperation === true;
}

function isPeerChange(tr: Transaction): boolean {
  const sync = tr.getMeta(ySyncPluginKey) as
    | { isChangeOrigin?: boolean; isUndoRedoOperation?: boolean }
    | undefined;
  return sync?.isChangeOrigin === true && sync.isUndoRedoOperation !== true;
}

function isPluginOwn(tr: Transaction): boolean {
  return tr.getMeta(typedEmailLinksKey) !== undefined;
}

/** The range a step wrote, in the document after it, or null for a step that changes only a
 *  node's attributes, by the test's own reading of item 7's ranges. */
function stepRange(step: Step, before: ProseMirrorNode): [number, number] | null {
  if (step instanceof AttrStep || step instanceof DocAttrStep) return null;
  if (step instanceof AddNodeMarkStep || step instanceof RemoveNodeMarkStep) return null;
  if (step instanceof AddMarkStep || step instanceof RemoveMarkStep) return [step.from, step.to];
  if (step instanceof ReplaceStep) return [step.from, step.from + step.slice.size];
  if (step instanceof ReplaceAroundStep) {
    const replaced = before.nodeAt(step.from);
    const markup =
      step.insert === 1 &&
      step.gapFrom === step.from + 1 &&
      step.gapTo === step.to - 1 &&
      step.slice.openStart === 0 &&
      step.slice.openEnd === 0 &&
      step.slice.content.childCount === 1 &&
      replaced !== null &&
      step.slice.content.firstChild?.type === replaced.type;
    if (markup) return null;
    const map = step.getMap();
    return [map.map(step.from, -1), map.map(step.to, 1)];
  }
  const ranges: [number, number][] = [];
  step.getMap().forEach((_oldStart, _oldEnd, newStart, newEnd) => {
    ranges.push([newStart, newEnd]);
  });
  if (ranges.length === 0) return null;
  return [ranges[0][0], ranges[ranges.length - 1][1]];
}

/** The two documents' difference, as a map and the range it wrote in the second. */
function narrowed(
  before: ProseMirrorNode,
  after: ProseMirrorNode
): [StepMap, [number, number] | null] {
  const start = before.content.findDiffStart(after.content);
  if (start === null) return [StepMap.empty, null];
  const end = after.content.findDiffEnd(before.content) ?? {
    a: after.content.size,
    b: before.content.size,
  };
  let endAfter = end.a;
  let endBefore = end.b;
  const overlap = start - Math.min(endAfter, endBefore);
  if (overlap > 0) {
    endAfter += overlap;
    endBefore += overlap;
  }
  return [new StepMap([start, endBefore - start, endAfter - start]), [start, endAfter]];
}

/** The test's own reading of one dispatch: the touched ranges in the final document, the pasted
 *  ranges of a paste's own steps, the mapping of every step to the final document, the document
 *  as the person's steps left it, before the plugin's own transaction, and the mappings to it and
 *  from it to the final document. */
interface Reading {
  readonly before: ProseMirrorNode;
  readonly final: ProseMirrorNode;
  readonly beforePlugin: ProseMirrorNode;
  readonly touched: [number, number][];
  readonly pasted: [number, number][];
  readonly mapping: Mapping;
  readonly toBeforePlugin: Mapping;
  readonly fromPlugin: Mapping;
}

function readDispatch(log: readonly Dispatched[], pasteRoot: Transaction | null): Reading {
  const before = log[0].before.doc;
  const maps: StepMap[] = [];
  const ranges: { at: number; range: [number, number]; pasted: boolean }[] = [];
  let beforePlugin: ProseMirrorNode | null = null;
  let pluginAt = -1;
  for (const { transactions } of log) {
    for (const tr of transactions) {
      const root = rootOf(tr);
      const own = isPluginOwn(tr);
      if (own && beforePlugin === null) {
        beforePlugin = tr.before;
        pluginAt = maps.length;
      }
      const person = !own && !isPeerChange(root) && root.getMeta(typedEmailLinksKey) === undefined;
      if (tr === root && isYUndoRedo(tr)) {
        const [map, range] = narrowed(tr.before, tr.doc);
        maps.push(map);
        if (range !== null && person) ranges.push({ at: maps.length, range, pasted: false });
        continue;
      }
      tr.steps.forEach((step, index) => {
        const range = stepRange(step, tr.docs[index]);
        maps.push(step.getMap());
        if (range !== null && person) ranges.push({ at: maps.length, range, pasted: false });
        if (pasteRoot !== null && tr === pasteRoot) {
          step.getMap().forEach((_oldStart, _oldEnd, newStart, newEnd) => {
            if (newEnd > newStart)
              ranges.push({ at: maps.length, range: [newStart, newEnd], pasted: true });
          });
        }
      });
    }
  }
  const mapping = new Mapping(maps);
  const touched: [number, number][] = [];
  const pasted: [number, number][] = [];
  for (const { at, range, pasted: isPasted } of ranges) {
    const rest = mapping.slice(at);
    if (isPasted) {
      const from = rest.map(range[0], 1);
      const to = rest.map(range[1], -1);
      if (to > from) pasted.push([from, to]);
    } else {
      touched.push([rest.map(range[0], -1), rest.map(range[1], 1)]);
    }
  }
  const final = log[log.length - 1].after.doc;
  return {
    before,
    final,
    beforePlugin: beforePlugin ?? final,
    touched,
    pasted,
    mapping,
    // Fresh mappings rather than slices: `Mapping.invert` inverts every map a mapping holds,
    // whatever bounds a slice gives it.
    toBeforePlugin: pluginAt < 0 ? mapping : new Mapping(maps.slice(0, pluginAt)),
    fromPlugin: new Mapping(pluginAt < 0 ? [] : maps.slice(pluginAt)),
  };
}

/** The final positions of each character a rule-shaped link held before the dispatch, and of each
 *  character a rule-shaped link the dispatch put in held as it was put in, and the final positions
 *  of every character any link held before it: a link is read by its run, so a final link run that
 *  holds one of the first is rule-shaped, and so is one that holds none of the last whose text is
 *  its target's address as the dispatch left it, a link the plugin's own transaction put on. */
function ruleShapedCharacters(reading: Reading): {
  before: Set<number>;
  beforeInPlugin: Set<number>;
  putIn: Set<number>;
  linkedBefore: Set<number>;
} {
  const before = new Set<number>();
  const beforeInPlugin = new Set<number>();
  const oldLinked = new Set<number>();
  const linkedBefore = new Set<number>();
  for (const { node, start } of textblocks(reading.before)) {
    const runs = textRunsOf(node);
    const text = inlineText(runs);
    for (const link of linkRunsOf(runs)) {
      const rule = addressOf(link.href) === text.slice(link.from, link.to);
      for (let offset = link.from; offset < link.to; offset += 1) {
        const pos = start + offset;
        const toFinal = reading.mapping.mapResult(pos, 1);
        const toPlugin = reading.toBeforePlugin.mapResult(pos, 1);
        if (!toPlugin.deletedAfter) oldLinked.add(toPlugin.pos);
        if (!toFinal.deletedAfter) linkedBefore.add(toFinal.pos);
        if (!rule) continue;
        if (!toFinal.deletedAfter) before.add(toFinal.pos);
        if (!toPlugin.deletedAfter) beforeInPlugin.add(toPlugin.pos);
      }
    }
  }
  const putIn = new Set<number>();
  for (const { node, start } of textblocks(reading.beforePlugin)) {
    const runs = textRunsOf(node);
    const text = inlineText(runs);
    for (const link of linkRunsOf(runs)) {
      let old = false;
      for (let offset = link.from; offset < link.to && !old; offset += 1)
        old = oldLinked.has(start + offset);
      if (old || addressOf(link.href) !== text.slice(link.from, link.to)) continue;
      for (let offset = link.from; offset < link.to; offset += 1) {
        const result = reading.fromPlugin.mapResult(start + offset, 1);
        if (!result.deletedAfter) putIn.add(result.pos);
      }
    }
  }
  return { before, beforeInPlugin, putIn, linkedBefore };
}

/** The characters of a document's textblocks in order, each with its position and its link, an
 *  inline node that is no text as one character. */
interface Character {
  readonly pos: number;
  readonly char: string;
  readonly link: string | null;
}

function charactersOf(doc: ProseMirrorNode, within?: readonly [number, number][]): Character[] {
  const out: Character[] = [];
  for (const { node, start } of textblocks(doc)) {
    let offset = 0;
    for (const run of textRunsOf(node)) {
      for (const char of run.text) {
        const pos = start + offset;
        if (within === undefined || within.some(([from, to]) => pos >= from && pos < to)) {
          out.push({ pos, char, link: run.link });
        }
        offset += char.length;
      }
    }
  }
  return out;
}

/** The pairs of an alignment of `a` and `b` that hold the same character: their longest common
 *  subsequence. */
function aligned(a: readonly Character[], b: readonly Character[]): [Character, Character][] {
  const rows = a.length + 1;
  const columns = b.length + 1;
  const table = new Uint16Array(rows * columns);
  for (let i = a.length - 1; i >= 0; i -= 1) {
    for (let j = b.length - 1; j >= 0; j -= 1) {
      table[i * columns + j] =
        a[i].char === b[j].char
          ? table[(i + 1) * columns + j + 1] + 1
          : Math.max(table[(i + 1) * columns + j], table[i * columns + j + 1]);
    }
  }
  const pairs: [Character, Character][] = [];
  for (let i = 0, j = 0; i < a.length && j < b.length; ) {
    if (a[i].char === b[j].char) {
      pairs.push([a[i], b[j]]);
      i += 1;
      j += 1;
    } else if (table[(i + 1) * columns + j] >= table[i * columns + j + 1]) {
      i += 1;
    } else {
      j += 1;
    }
  }
  return pairs;
}

/** The link run of `doc` that holds position `pos`, as the positions it covers. */
function linkRunAt(doc: ProseMirrorNode, pos: number): [number, number] | null {
  for (const { node, start } of textblocks(doc)) {
    if (pos < start || pos > start + node.content.size) continue;
    for (const link of linkRunsOf(textRunsOf(node))) {
      if (pos >= start + link.from && pos < start + link.to)
        return [start + link.from, start + link.to];
    }
  }
  return null;
}

/** Checks one dispatch; answers what failed. */
function check(
  log: readonly Dispatched[],
  paste: { root: Transaction; text: string; reading: ProseMirrorNode } | null
): string[] {
  if (log.every(({ transactions }) => transactions.every((tr) => !tr.docChanged))) return [];
  const failures: string[] = [];
  const reading = readDispatch(log, paste?.root ?? null);
  const { before, putIn, beforeInPlugin, linkedBefore } = ruleShapedCharacters(reading);
  const blocks = textblocks(reading.final);
  const pastedAt = (pos: number) => reading.pasted.some(([from, to]) => pos >= from && pos < to);
  const pairs = new Map<number, Character>();
  const readingLinks = new Map<Character, boolean>();
  if (paste !== null) {
    const readingCharacters = charactersOf(paste.reading);
    for (const { node, start } of textblocks(paste.reading)) {
      const runs = textRunsOf(node);
      const text = inlineText(runs);
      for (const link of linkRunsOf(runs)) {
        const rule = addressOf(link.href) === text.slice(link.from, link.to);
        for (const character of readingCharacters) {
          if (character.pos >= start + link.from && character.pos < start + link.to)
            readingLinks.set(character, rule);
        }
      }
    }
    for (const [doc, read] of aligned(
      charactersOf(reading.final, reading.pasted),
      readingCharacters
    )) {
      pairs.set(doc.pos, read);
    }
  }
  blocks.forEach(({ node, start }, index) => {
    const end = start + node.content.size;
    const touches = reading.touched.filter(([from, to]) => start <= to && end >= from);
    if (touches.length === 0) return;
    const runs = textRunsOf(node);
    const text = inlineText(runs);
    const words = wordsOf(runs, index < blocks.length - 1).filter((word) =>
      touches.some(([from, to]) => start + word.from <= to && start + word.to >= from)
    );
    const inside = (word: Word) =>
      paste !== null &&
      word.to > word.from &&
      Array.from({ length: word.to - word.from }, (_, k) => start + word.from + k).every(pastedAt);
    const checked = words.filter((word) => !inside(word));
    for (const word of words.filter(inside)) {
      for (let offset = word.from; offset < word.to; offset += 1) {
        const read = pairs.get(start + offset);
        if (read === undefined) continue;
        const link = linkAt(runs, offset);
        if (link !== read.link) {
          failures.push(
            `inside the paste, ${JSON.stringify(text.slice(word.from, word.to))} holds ${link} at ${offset}, where the engine's reading of the paste holds ${read.link}`
          );
        }
      }
    }
    if (paste !== null) {
      for (const word of checked) {
        for (let offset = word.from; offset < word.to; offset += 1) {
          const pos = start + offset;
          const read = pairs.get(pos);
          if (!pastedAt(pos) || read === undefined) continue;
          const link = linkAt(runs, offset);
          if (read.link !== null && readingLinks.get(read) === false && link !== read.link) {
            const joined = linkRunAt(reading.beforePlugin, reading.fromPlugin.invert().map(pos, 1));
            const joinedRuleShaped =
              joined !== null &&
              [...beforeInPlugin].some((at) => at >= joined[0] && at < joined[1]);
            if (!joinedRuleShaped) {
              failures.push(
                `at the paste's edge, ${JSON.stringify(text.slice(word.from, word.to))} holds ${link} at ${offset}, where the engine's reading links ${read.link}`
              );
            }
          }
          if (link !== null && link !== read.link) {
            const run = linkRunsOf(runs).find(
              (candidate) => offset >= candidate.from && offset < candidate.to
            );
            const ruleBefore =
              run !== undefined &&
              [...before].some((at) => at >= start + run.from && at < start + run.to);
            const ruleLeft =
              run !== undefined && addressOf(run.href) === text.slice(run.from, run.to);
            if (!ruleBefore && !ruleLeft) {
              failures.push(
                `at the paste's edge, ${JSON.stringify(text.slice(word.from, word.to))} holds ${link} at ${offset}, which the engine's reading of the paste does not hold there (${read.link})`
              );
            }
          }
        }
      }
    }
    // The property, over the links still present after the dispatch.
    const links = linkRunsOf(runs);
    const ruleShaped = links.filter((link) => {
      const held = (set: Set<number>) =>
        [...set].some((at) => at >= start + link.from && at < start + link.to);
      const left = !held(linkedBefore) && addressOf(link.href) === text.slice(link.from, link.to);
      return (
        checked.some((word) => link.from < word.to && link.to > word.from) &&
        (held(before) || held(putIn) || left)
      );
    });
    let runStart = 0;
    const offRuns = runs.map((run) => {
      const off = ruleShaped.some((link) => runStart >= link.from && runStart < link.to);
      runStart += run.text.length;
      return off ? { ...run, link: null } : run;
    });
    const rule = emailLinksInText(offRuns);
    // The rule's reading of the block with only `link` off, the other links as they stand.
    const withOnlyOff = (link: LinkRun) => {
      let at = 0;
      return emailLinksInText(
        runs.map((run) => {
          const off = at >= link.from && at < link.to;
          at += run.text.length;
          return off ? { ...run, link: null } : run;
        })
      );
    };
    for (const link of ruleShaped) {
      const isLink = (candidate: { from: number; to: number; href: string }) =>
        candidate.from === link.from && candidate.to === link.to && candidate.href === link.href;
      if (!rule.some(isLink) && !withOnlyOff(link).some(isLink)) {
        failures.push(
          `the rule-shaped link on ${JSON.stringify(text.slice(link.from, link.to))} (${link.href}) in ${JSON.stringify(text)} is not the rule's link there (${JSON.stringify(rule.map((candidate) => [text.slice(candidate.from, candidate.to), candidate.href]))})`
        );
      }
    }
    // Every ended word of the textblock, as the rule reads the whole textblock, but those wholly
    // inside the pasted text.
    const ended = wordsOf(runs, index < blocks.length - 1).filter(
      (word) => word.ended && !inside(word)
    );
    for (const word of ended) {
      for (const linked of rule.filter(
        (candidate) => candidate.from >= word.from && candidate.to <= word.to
      )) {
        if (
          !links.some(
            (link) =>
              link.from === linked.from && link.to === linked.to && link.href === linked.href
          )
        ) {
          failures.push(
            `the ended word ${JSON.stringify(text.slice(word.from, word.to))} in ${JSON.stringify(text)} holds ${JSON.stringify(text.slice(linked.from, linked.to))} with no link ${linked.href}`
          );
        }
      }
    }
    // The rule as the room's reader reads the block, its links as they stand: no ended word holds
    // an unlinked run it links.
    const standing = emailLinksInText(runs);
    for (const word of ended) {
      for (const linked of standing.filter(
        (candidate) => candidate.from >= word.from && candidate.to <= word.to
      )) {
        failures.push(
          `the ended word ${JSON.stringify(text.slice(word.from, word.to))} in ${JSON.stringify(text)} holds ${JSON.stringify(text.slice(linked.from, linked.to))} with no link ${linked.href}, read with its links as they stand`
        );
      }
    }
  });
  return failures;
}

/** Each inline node of `doc` that is no text and holds a mark, as its type, position and marks. */
function markedLeaves(doc: ProseMirrorNode): string[] {
  const found: string[] = [];
  doc.descendants((node, pos) => {
    if (node.isInline && node.isLeaf && !node.isText && node.marks.length > 0) {
      found.push(
        `${node.type.name} at ${pos} holds ${node.marks.map((mark) => mark.type.name).join(", ")}`
      );
    }
  });
  return found;
}

function linkAt(runs: readonly TextRun[], offset: number): string | null {
  let at = 0;
  for (const run of runs) {
    if (offset < at + run.text.length) return run.link;
    at += run.text.length;
  }
  return null;
}

/** A drawn position in a textblock of `doc`, or null where it holds none. */
function drawPosition(draw: Draw, doc: ProseMirrorNode): number | null {
  const blocks = textblocks(doc);
  if (blocks.length === 0) return null;
  const { node, start } = draw.pick(blocks);
  return start + draw.int(node.content.size + 1);
}

/** A drawn non-empty range inside one textblock of `doc`, or null where none holds text. */
function drawRange(draw: Draw, doc: ProseMirrorNode): [number, number] | null {
  const blocks = textblocks(doc).filter(({ node }) => node.content.size > 0);
  if (blocks.length === 0) return null;
  if (blocks.length > 1 && draw.chance(0.2)) {
    const first = draw.int(blocks.length);
    const second = draw.int(blocks.length);
    const a = blocks[Math.min(first, second)];
    const b = blocks[Math.max(first, second)];
    const from = a.start + draw.int(a.node.content.size + 1);
    const to = b.start + draw.int(b.node.content.size + 1);
    if (to > from) return [from, to];
  }
  const { node, start } = draw.pick(blocks);
  const from = draw.int(node.content.size);
  const to = from + 1 + draw.int(Math.min(node.content.size - from, 24));
  return [start + from, start + to];
}

function describeSelection(view: EditorView): string {
  const { from, to } = view.state.selection;
  return from === to ? `at ${from}` : `over ${from}..${to}`;
}

function select(view: EditorView, from: number, to = from): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
}

const engine = createHeadlessProof({ blockSchema });

/** Whether the headless engine reads `markdown`, as a paste or a room's first content needs. */
async function engineReads(markdown: string): Promise<boolean> {
  try {
    (await engine).parseMarkdown(markdown);
    return true;
  } catch {
    return false;
  }
}

async function drawPasteText(draw: Draw): Promise<string> {
  for (;;) {
    const roll = draw.int(10);
    let text: string;
    if (roll < 3) {
      text = draw.pick(SNIPPETS);
    } else {
      const shape = draw.pick(REVIEW_SHAPES).markdown.replace(/\n+$/, "");
      if (roll < 6) {
        text = shape;
      } else {
        const from = draw.int(shape.length);
        text = shape.slice(from, from + 1 + draw.int(40));
      }
    }
    if (text.trim() !== "" && (await engineReads(text))) return text;
  }
}

/** One drawn dispatch: its description, its kind, and the text of a paste the engine reads. */
interface Made {
  readonly description: string;
  readonly kind: Kind;
  readonly paste: { readonly text: string } | null;
}

/** Draws and makes one dispatch. Right after an undo, another undo is drawn three times in five
 *  and a redo one time in five, and right after a redo another redo three times in four, so that a
 *  run of undos empties prosemirror-history's stack and the next goes to y-prosemirror's undo
 *  manager, and a redo can follow it. */
async function drawDispatch(
  draw: Draw,
  editor: MarksEditor,
  characters: readonly string[],
  counts: Map<Counted, number>,
  previous: Kind | null
): Promise<Made> {
  const { press, view } = editor;
  const roll = draw.int(20);
  let kind: Kind;
  if (previous === "undo" && roll < 12) kind = "undo";
  else if ((previous === "undo" && roll < 16) || (previous === "redo" && roll < 15)) kind = "redo";
  else kind = draw.weighted(KIND_WEIGHTS);
  counts.set(kind, (counts.get(kind) ?? 0) + 1);
  const doc = view.state.doc;
  const placeSelection = (ranged: number) => {
    if (draw.chance(ranged)) {
      const range = drawRange(draw, doc);
      if (range !== null) return select(view, range[0], range[1]);
    }
    const pos = drawPosition(draw, doc);
    if (pos !== null) select(view, pos);
  };
  switch (kind) {
    case "type": {
      placeSelection(0.15);
      const character = draw.pick(characters);
      const where = describeSelection(view);
      const { from, to } = view.state.selection;
      const insert = () => view.state.tr.insertText(character, from, to);
      if (
        !view.someProp("handleTextInput", (handle) => handle(view, from, to, character, insert))
      ) {
        view.dispatch(insert());
      }
      return { description: `type ${JSON.stringify(character)} ${where}`, paste: null, kind };
    }
    case "enter":
    case "shift-enter": {
      placeSelection(0.1);
      const where = describeSelection(view);
      press(kind === "enter" ? "Enter" : "Shift-Enter");
      return { description: `${kind} ${where}`, paste: null, kind };
    }
    case "mod-b":
    case "mod-i":
    case "mod-e":
    case "delete": {
      const range = drawRange(draw, doc);
      if (range !== null) select(view, range[0], range[1]);
      const where = describeSelection(view);
      press(
        kind === "mod-b"
          ? "Mod-b"
          : kind === "mod-i"
            ? "Mod-i"
            : kind === "mod-e"
              ? "Mod-e"
              : "Backspace"
      );
      return { description: `${kind} ${where}`, paste: null, kind };
    }
    case "paste text":
    case "paste html":
    case "paste with shift, html":
    case "paste with shift, no html": {
      const text = await drawPasteText(draw);
      const selection = draw.int(20);
      let where: string;
      if (selection < 3) {
        press("Mod-a");
        where = "over the whole document after Mod-a";
      } else {
        placeSelection(selection < 8 ? 1 : 0);
        where = describeSelection(view);
      }
      const html = htmlOf(text, draw.chance(0.5));
      if (kind === "paste text") paste(view, "", text, false);
      else if (kind === "paste html") withHTMLElementGlobal(() => paste(view, html, text, false));
      else if (kind === "paste with shift, html")
        withHTMLElementGlobal(() => paste(view, html, text, true));
      else withHTMLElementGlobal(() => paste(view, "", text, true));
      const shown =
        kind === "paste html" || kind === "paste with shift, html"
          ? `${JSON.stringify(text)} as ${JSON.stringify(html)}`
          : JSON.stringify(text);
      const read = kind === "paste text" || kind === "paste with shift, no html";
      return { description: `${kind} ${shown} ${where}`, paste: read ? { text } : null, kind };
    }
    case "drop": {
      const text = await drawPasteText(draw);
      const pos = drawPosition(draw, doc) ?? 0;
      const slice = parseFromClipboard(view, text, null, false, doc.resolve(pos));
      if (slice !== null)
        view.dispatch(view.state.tr.replaceRange(pos, pos, slice).setMeta("uiEvent", "drop"));
      return { description: `drop ${JSON.stringify(text)} at ${pos}`, paste: null, kind };
    }
    case "drag": {
      const range = drawRange(draw, doc);
      const target = drawPosition(draw, doc);
      if (range === null || target === null || (target > range[0] && target < range[1])) {
        return { description: "drag of nothing", paste: null, kind };
      }
      const slice = doc.slice(range[0], range[1]);
      const tr = view.state.tr.deleteRange(range[0], range[1]);
      const pos = tr.mapping.map(target);
      view.dispatch(tr.replaceRange(pos, pos, slice).setMeta("uiEvent", "drop"));
      return { description: `drag ${range[0]}..${range[1]} to ${target}`, paste: null, kind };
    }
    case "undo":
      press("Mod-z");
      return { description: kind, paste: null, kind };
    case "redo":
      press("Mod-Shift-z");
      return { description: kind, paste: null, kind };
  }
}

/** Runs the microtasks queued so far, and those they queue. */
async function microtasks(): Promise<void> {
  for (let round = 0; round < 3; round += 1) await Promise.resolve();
}

interface SequenceFailure {
  readonly index: number;
  readonly dispatches: string[];
  readonly failures: string[];
}

async function runSequence(
  index: number,
  draw: Draw,
  counts: Map<Counted, number>,
  draws: string[]
): Promise<SequenceFailure | null> {
  const shape = FULL ? REVIEW_SHAPES[index] : draw.pick(REVIEW_SHAPES);
  const empty = !FULL && draw.chance(1 / 8);
  const markdown = empty || !(await engineReads(shape.markdown)) ? "" : shape.markdown;
  const characters = [...new Set([...shape.markdown.replace(/\s/g, ""), " ", ".", "-", "/", "@"])];
  const dispatches: string[] = [
    empty
      ? "start from an empty document"
      : `start from shape ${shape.index}${markdown === "" ? ", which the engine refuses: an empty document" : ""}`,
  ];
  draws.push(`sequence ${index}: ${dispatches[0]}`);
  const failures: string[] = [];
  await withMarksEditor(
    markdown,
    async (editor) => {
      const { view, ydoc, depths, redoDepths } = editor;
      let log: Dispatched[] = [];
      view.setProps({
        dispatchTransaction(this: EditorView, tr: Transaction) {
          const before = this.state;
          const { state, transactions } = before.applyTransaction(tr);
          log.push({ before, transactions, after: state });
          this.updateState(state);
        },
      });
      let previous: Kind | null = null;
      for (let step = 0; step < DISPATCHES && failures.length === 0; step += 1) {
        log = [];
        let made: Made;
        try {
          made = await drawDispatch(draw, editor, characters, counts, previous);
        } catch (error) {
          failures.push(
            `dispatch ${step} threw: ${error instanceof Error ? (error.stack ?? error.message) : String(error)}`
          );
          break;
        }
        previous = made.kind;
        dispatches.push(made.description);
        draws.push(made.description);
        const selections = log.filter(({ transactions }) =>
          transactions.every((tr) => !tr.docChanged)
        );
        const changes = log.filter((entry) => !selections.includes(entry));
        const yUndo = changes.some(({ transactions }) =>
          transactions.some((tr) => tr === rootOf(tr) && isYUndoRedo(tr))
        );
        if (yUndo) {
          const counted: Counted =
            made.kind === "undo" ? "undo through y-prosemirror" : "redo through y-prosemirror";
          counts.set(counted, (counts.get(counted) ?? 0) + 1);
        }
        const left = { undo: depths(), redo: redoDepths() };
        // A paste the clipboard plugin's markdown reader read, by its own transaction: in a code
        // block the plugin declines the paste, and the view puts in its own plain slice, which no
        // markdown reader read; and the selection a draw places can bring a transaction of its own
        // before the paste's (Milkdown's list item label sync).
        const pasteRoot =
          made.paste === null
            ? null
            : (changes
                .flatMap(({ transactions }) => transactions)
                .find((tr) => tr.getMeta("pasted-reading") !== undefined) ?? null);
        if (changes.length > 0) {
          const paste =
            made.paste === null || pasteRoot === null
              ? null
              : {
                  root: pasteRoot,
                  text: made.paste.text,
                  reading: (await engine).parseMarkdown(made.paste.text),
                };
          for (const failure of check(changes, paste))
            failures.push(`after ${made.description}: ${failure}`);
        }
        for (const leaf of markedLeaves(view.state.doc))
          failures.push(`after ${made.description}: the editor's document holds a mark on ${leaf}`);
        if (yUndo) {
          await microtasks();
          const room = yXmlFragmentToProseMirrorRootNode(
            ydoc.getXmlFragment("prosemirror"),
            view.state.schema
          );
          if (!room.eq(view.state.doc))
            failures.push(
              `after ${made.description}: the room's Yjs document does not read as the editor's document`
            );
          const now = { undo: depths(), redo: redoDepths() };
          if (JSON.stringify(now) !== JSON.stringify(left)) {
            failures.push(
              `after ${made.description}: the depths moved from ${JSON.stringify(left)} to ${JSON.stringify(now)} once the plugin's microtask ran`
            );
          }
        }
      }
    },
    { blockSchema }
  );
  return failures.length === 0 ? null : { index, dispatches, failures };
}

test("every person's transaction keeps the property in the words it touched", async () => {
  expect(REVIEW_SHAPES.length, "the port draws the generator's 20,000 shapes").toBe(20_000);
  const sum = createHash("sha256");
  for (const shape of REVIEW_SHAPES) sum.update(`${shape.markdown}\0`);
  expect(sum.digest("hex"), "the port draws the generator's shapes").toBe(REVIEW_SHAPES_SHA256);
  expect(REVIEW_SHAPES_SHA256, "the port's sha256 is the generator's").toBe(
    GENERATOR_SHA256 ?? "reviewshapes.go names no SHA256"
  );
  const sequences = FULL ? REVIEW_SHAPES.length : DEFAULT_SEQUENCES;
  // `TYPED_EMAIL_LINKS_SEQUENCES=<index>,...` runs those sequences alone, to replay a failure: each
  // sequence draws from a generator of its own, seeded by the seed and its index.
  const chosen = process.env.TYPED_EMAIL_LINKS_SEQUENCES?.split(",").map(Number);
  const counts = new Map<Counted, number>();
  const draws: string[] = [];
  const failed: SequenceFailure[] = [];
  const began = performance.now();
  for (const index of chosen ?? Array.from({ length: sequences }, (_, at) => at)) {
    const failure = await runSequence(index, new Draw(sequenceSeed(index)), counts, draws);
    if (failure !== null) failed.push(failure);
  }
  const seconds = (performance.now() - began) / 1000;
  const drawsSha256 = createHash("sha256").update(draws.join("\n")).digest("hex");
  console.log(
    `typed-email-links-generated: seed ${SEED}, ${sequences} sequences of ${DISPATCHES} dispatches, ${draws.length} draws with sha256 ${drawsSha256}, in ${seconds.toFixed(1)} s; counts ${JSON.stringify(Object.fromEntries(counts))}`
  );
  for (const failure of failed.slice(0, 5)) {
    console.log(
      `seed ${SEED}, sequence ${failure.index} failed (replay: TYPED_EMAIL_LINKS_SEQUENCES=${failure.index}${FULL ? " TYPED_EMAIL_LINKS_FULL=1" : ""}):\n  ${failure.dispatches.join("\n  ")}\n  ${failure.failures.slice(0, 8).join("\n  ")}`
    );
  }
  expect(failed.map(({ index, failures }) => `sequence ${index}: ${failures[0]}`)).toEqual([]);
  if (chosen !== undefined) return;
  const kinds: Counted[] = [
    ...(Object.keys(KIND_WEIGHTS) as Kind[]),
    "undo through y-prosemirror",
    "redo through y-prosemirror",
  ];
  expect(
    kinds.filter((kind) => (counts.get(kind) ?? 0) === 0),
    "kinds that ran 0 times"
  ).toEqual([]);
});
