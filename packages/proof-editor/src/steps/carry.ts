import { Fragment, type Mark, type Node as PmNode, NodeRange, type Schema, Slice } from "@milkdown/kit/prose/model";
import {
  AddMarkStep,
  AddNodeMarkStep,
  AttrStep,
  liftTarget,
  RemoveMarkStep,
  RemoveNodeMarkStep,
  ReplaceAroundStep,
  ReplaceStep,
  Step,
  StepMap,
  StepResult,
  Transform,
} from "@milkdown/kit/prose/transform";
import { kept } from "./question";

interface Mapped { pos: number; deleted: boolean; deletedBefore: boolean; deletedAfter: boolean; deletedAcross: boolean; recover: null }

/** Positions through a move: what stands inside the moved blocks goes along. */
export class MoveMap {
  constructor(readonly from: number, readonly to: number, readonly target: number) {}
  map(pos: number, assoc = 1): number {
    const { from, to, target } = this, size = to - from, at = target >= to ? target - size : target;
    if (pos > from && pos < to) return at + pos - from;
    const rest = pos >= to ? pos - size : pos;
    return rest > at || (rest === at && assoc > 0) ? rest + size : rest;
  }
  mapResult(pos: number, assoc = 1): Mapped {
    return { pos: this.map(pos, assoc), deleted: false, deletedBefore: false, deletedAfter: false, deletedAcross: false, recover: null };
  }
  recover(value: number): number { return value; }
  /** The plugins and the view look again at all that stands between the two places. */
  forEach(f: (from: number, to: number, newFrom: number, newTo: number) => void): void {
    const low = Math.min(this.from, this.target), high = Math.max(this.to, this.target);
    f(low, high, low, high);
  }
  invert(): MoveMap {
    const size = this.to - this.from;
    return this.target >= this.to ? new MoveMap(this.target - size, this.target, this.from) : new MoveMap(this.target, this.target + size, this.to);
  }
  toString(): string { return `move ${this.from}-${this.to}>${this.target}`; }
}

/** A run of whole sibling blocks goes to another place between blocks. */
export class MoveStep extends Step {
  constructor(readonly from: number, readonly to: number, readonly target: number) { super(); }
  apply(doc: PmNode): StepResult {
    const { from, to, target } = this;
    try {
      const $from = doc.resolve(from), $to = doc.resolve(to);
      if (to <= from || $from.parent.inlineContent || !$from.sameParent($to) || (target > from && target < to)) return StepResult.fail("No whole blocks, or a place inside of them");
      const put = doc.slice(from, to), add = new ReplaceStep(target, target, put), cut = new ReplaceStep(from, to, Slice.empty);
      const tr = new Transform(doc);
      for (const step of target >= to ? [add, cut] : [cut, add]) tr.step(step);
      tr.doc.check();
      return StepResult.ok(tr.doc);
    } catch (error) { return StepResult.fail(String(error)); }
  }
  getMap(): StepMap { return new MoveMap(this.from, this.to, this.target) as never; }
  invert(): MoveStep { const m = new MoveMap(this.from, this.to, this.target).invert(); return new MoveStep(m.from, m.to, m.target); }
  map(mapping: { mapResult(pos: number, assoc?: number): { pos: number; deletedAcross: boolean }; map(pos: number, assoc?: number): number }): MoveStep | null {
    const a = mapping.mapResult(this.from, 1), b = mapping.mapResult(this.to, -1), target = mapping.map(this.target, 1);
    return a.deletedAcross || b.deletedAcross || b.pos <= a.pos || (target > a.pos && target < b.pos) ? null : new MoveStep(a.pos, b.pos, target);
  }
  toJSON() { return { stepType: "move", from: this.from, to: this.to, target: this.target }; }
  static fromJSON(_schema: Schema, json: { from: number; to: number; target: number }): MoveStep { return new MoveStep(json.from, json.to, json.target); }
}
try { Step.jsonID("move", MoveStep as never); } catch (error) { if (!(error instanceof RangeError)) throw error; }

/** Where the tokens of a text went in one step. `r`: start, old size, new size, and so on. `m`: from, to, target. */
export type Went = { r: number[] } | { m: [number, number, number] } | Record<string, never>;
export function wentBy(step: Step): Went {
  if (step instanceof MoveStep) return { m: [step.from, step.to, step.target] };
  const r: number[] = [];
  step.getMap().forEach((from, to, newFrom, newTo) => { r.push(from, to - from, newTo - newFrom); });
  return r.length ? { r } : {};
}
export function mapOf(went: Went): StepMap { return "m" in went && went.m ? (new MoveMap(...(went.m as [number, number, number])) as never) : new StepMap("r" in went && went.r ? went.r : []); }
/** The names of a text's tokens after a step. `put` names what the step puts in. */
export function follow(ids: readonly number[], went: Went, put: readonly number[]): { ids: number[]; took: number[] } {
  if ("m" in went && went.m) {
    const [from, to, target] = went.m, block = ids.slice(from, to);
    return { ids: target >= to ? [...ids.slice(0, from), ...ids.slice(to, target), ...block, ...ids.slice(target)] : [...ids.slice(0, target), ...block, ...ids.slice(target, from), ...ids.slice(to)], took: [] };
  }
  const out: number[] = [], took: number[] = []; let at = 0, used = 0;
  const r = "r" in went && went.r ? went.r : [];
  for (let i = 0; i < r.length; i += 3) {
    const [start, old, size] = [r[i]!, r[i + 1]!, r[i + 2]!];
    for (; at < start; at++) out.push(ids[at]!);
    for (; at < start + old; at++) took.push(ids[at]!);
    for (let n = 0; n < size; n++) out.push(put[used++]!);
  }
  for (; at < ids.length; at++) out.push(ids[at]!);
  return { ids: out, took };
}
export const sizePut = (went: Went) => ("r" in went && went.r ? went.r.reduce((sum, n, i) => (i % 3 === 2 ? sum + n : sum), 0) : 0);

/** A text, and a name for each of its tokens: a letter, a leaf, the start of a block, its end. A name is a number of one page; it never leaves it. */
export class Text {
  private places?: Map<number, number>;
  constructor(readonly doc: PmNode, readonly ids: readonly number[]) {
    if (ids.length !== doc.content.size) throw new Error(`${ids.length} names for ${doc.content.size} tokens`);
  }
  find(id: number): number {
    this.places ??= new Map(this.ids.map((name, at) => [name, at]));
    return this.places.get(id) ?? -1;
  }
  has(id: number): boolean { return this.find(id) >= 0; }
  /** The text after a step, or null where the step does not fit or leaves a text that the editor's rules refuse. */
  put(step: Step, put: readonly number[]): { text: Text; took: number[] } | null {
    let doc: PmNode | null;
    try { doc = step.apply(this.doc).doc; if (!doc || (!sound(doc) && sound(this.doc))) return null; } catch { return null; }
    const { ids, took } = follow(this.ids, wentBy(step), put);
    return { text: new Text(doc, ids), took };
  }
}
/** The whole text against the schema, as the editor itself checks it: a table may lack its header row until the plugin of the tables has mended it, but not every row. */
export function sound(doc: PmNode): boolean {
  try { doc.check(); } catch { return false; }
  let ok = true;
  doc.descendants((node) => { if (node.type.name === "table" && !node.childCount) ok = false; return ok && !node.isTextblock; });
  return ok;
}

const isInline = (doc: PmNode, at: number) => { const $at = doc.resolve(at); return $at.parent.inlineContent && $at.parentOffset < $at.parent.content.size; };
const nameOfParent = (t: Text, at: number) => { const $at = t.doc.resolve(at); return $at.depth ? t.ids[$at.before()]! : 0; };
const blockHolding = (t: Text, id: number) => nameOfParent(t, t.find(id));
const ancestors = (t: Text, at: number) => { const $at = t.doc.resolve(at), out: number[] = []; for (let d = 1; d <= $at.depth; d++) out.push(t.ids[$at.before(d)]!); return out; };

interface Token { kind: "letter" | "open" | "close" | "leaf"; node: PmNode }
/** What a slice puts into a text, one by one. */
function tokensOf(slice: Slice): Token[] {
  const out: Token[] = [];
  const walk = (fragment: Fragment) => fragment.forEach((node) => {
    if (node.isText) for (let i = 0; i < node.text!.length; i++) out.push({ kind: "letter", node: node.cut(i, i + 1) });
    else if (node.isLeaf) out.push({ kind: "leaf", node });
    else { const shell = node.copy(Fragment.empty); out.push({ kind: "open", node: shell }); walk(node.content); out.push({ kind: "close", node: shell }); }
  });
  walk(slice.content);
  return out.slice(slice.openStart, out.length - slice.openEnd);
}
/** The slice that puts these tokens in. */
function sliceOf(tokens: readonly Token[]): Slice {
  const open: { node: PmNode; content: PmNode[] }[] = []; let content: PmNode[] = [], openStart = 0, openEnd = 0;
  for (const { kind, node } of tokens) {
    if (kind === "open") { open.push({ node, content }); content = []; }
    else if (kind !== "close") content.push(node);
    else if (open.length) { const last = open.pop()!; content = [...last.content, last.node.copy(Fragment.from(content))]; }
    else { content = [node.copy(Fragment.from(content))]; openStart++; }
  }
  while (open.length) { const last = open.pop()!; content = [...last.content, last.node.copy(Fragment.from(content))]; openEnd++; }
  return new Slice(Fragment.from(content), openStart, openEnd);
}
const isLetter = (token: Token) => token.kind === "letter" || (token.kind === "leaf" && token.node.isInline);

/** A place in a text, by the names of what stood before it and after it, the nearest first, and by the block around it: its start, its end and its look. `up` is the place of that block. */
export interface Spot { inline: boolean; before: number[]; /** Between blocks, the end of each one in `before`. Where somebody split it since, its end is that of the last part. */ tails: number[]; /** The end of the last line in each one in `before`, and the start of the first line in each one in `after`, or 0 where that is the block itself. Somebody can take that line out of its list. */ lasts: number[]; heads: number[]; after: number[]; in: number; end: number; look: Look | null; up: Spot | null }
function spotAt(t: Text, from: number, to = from, without: ReadonlySet<number> = new Set()): Spot {
  const $from = t.doc.resolve(from), $to = t.doc.resolve(to), before: number[] = [], tails: number[] = [], after: number[] = [], lasts: number[] = [], heads: number[] = [];
  const line = (node: PmNode, at: number, last: boolean): number => { let deep = 0, one = node; for (let child = last ? one.lastChild : one.firstChild; child && !child.isInline; child = last ? one.lastChild : one.firstChild) { one = child; deep++; } return deep ? t.ids[last ? at + node.nodeSize - 1 - deep : at + deep]! : 0; };
  const inline = $from.parent.inlineContent, up = $from.depth ? spotAt(t, $from.before(), $from.after(), without) : null;
  if (inline) for (let at = from - 1; at >= $from.start(); at--) before.push(t.ids[at]!);
  else { let at = $from.start(); $from.parent.forEach((node) => { if (at < from && !without.has(t.ids[at]!)) { before.unshift(t.ids[at]!); tails.unshift(t.ids[at + node.nodeSize - 1]!); lasts.unshift(line(node, at, true)); } at += node.nodeSize; }); }
  if ($to.parent.inlineContent) for (let at = to; at < $to.end(); at++) after.push(t.ids[at]!);
  else { let at = $to.start(); $to.parent.forEach((node) => { if (at >= to && !without.has(t.ids[at]!)) { after.push(t.ids[at]!); heads.push(line(node, at, false)); } at += node.nodeSize; }); }
  const keep = (id: number) => !without.has(id);
  return { inline, before: before.filter(keep), tails, lasts, after: after.filter(keep), heads, in: $from.depth ? t.ids[$from.before()]! : 0, end: $from.depth ? t.ids[$from.after() - 1]! : 0, look: $from.depth ? looks($from.parent) : null, up };
}
/** Whether this puts in words in more than one line. Letters that others typed at the very place of the caret, and that its writer never saw, stay in their line then, and it goes behind them: else they would go along to another line, in a table even out of their cell. Letters that its writer knew stand behind the caret, also where somebody has moved them up to it. */
export const manyLines = ({ content }: Slice): boolean => content.childCount > 1 && content.textBetween(0, content.size).length > 0;
const pastTyped = (t: Text, at: number, next: number): number => { let to = at; while (to < t.ids.length && isInline(t.doc, to) && t.ids[to]! >= next) to++; return to; };
/** Between which letters: beside the nearest one that is left, first the one before. */
function amongLetters(spot: Spot, t: Text, next = Number.POSITIVE_INFINITY): number | null {
  for (const id of spot.before) if (t.has(id)) return pastTyped(t, t.find(id) + 1, next);
  for (const id of spot.after) if (t.has(id)) return t.find(id);
  return t.has(spot.in) && t.doc.nodeAt(t.find(spot.in))!.isTextblock ? t.find(spot.in) + 1 : t.has(spot.end) && t.doc.resolve(t.find(spot.end)).parent.isTextblock ? t.find(spot.end) : null;
}
/**
 * In the same parent as before, beside the nearest block that is left there. Null where that parent is gone.
 * A neighbour that somebody wrapped since counts by what it is wrapped in: `next` is the first name that the writer had not seen.
 */
function atHome(spot: Spot, t: Text, next: number, without: ReadonlySet<number> = new Set()): number | null {
  const at = beside(spot, t, without, (at) => { for (let $at = t.doc.resolve(at); ; $at = t.doc.resolve($at.before())) { const name = nameOfParent(t, $at.pos); if (name === spot.in) return $at.pos; if (name < next) return null; } }); if (at !== null) return at;
  const parent = spot.in === 0 ? t.doc : t.has(spot.in) ? t.doc.nodeAt(t.find(spot.in)) : null, start = spot.in === 0 ? 0 : t.find(spot.in) + 1;
  return !parent || parent.inlineContent ? null : spot.before.length ? start + parent.content.size : start;
}
/** Beside the nearest neighbour that is left and that `block` finds a block for. */
function beside(spot: Spot, t: Text, without: ReadonlySet<number>, block: (at: number) => number | null): number | null {
  const siblings = new Set([...spot.before, ...spot.after]);
  /** Where somebody took the line `id` of a neighbour out of it, and it stands right beside it now, the place is on the far side of that line too. */
  const past = (place: number, id: number | undefined, behind: boolean): number => {
    if (!id || without.has(id) || !t.has(id) || isInline(t.doc, t.find(id))) return place;
    // The block beside the place that holds this line now.
    const $place = t.doc.resolve(place), $id = t.doc.resolve(t.find(id)), d = $place.depth; if ($id.depth < d || $id.start(d) !== $place.start(d)) return place;
    const at = $id.depth === d ? $id.pos : $id.before(d + 1), far = behind ? at + t.doc.nodeAt(at)!.nodeSize : at; if (behind ? far <= place : far >= place) return place;
    let clear = true; $place.parent.forEach((_, offset) => { const pos = $place.start() + offset; if (pos >= Math.min(place, far) && pos < Math.max(place, far) && siblings.has(t.ids[pos]!)) clear = false; }); return clear ? far : place;
  };
  for (let i = 0; i < Math.max(spot.before.length, spot.after.length); i++) for (const [id, behind] of [[spot.before[i], true], [spot.after[i], false]] as const) {
    const tail = behind ? spot.tails[i] : undefined, divider = tail !== undefined && tail !== id && t.has(tail) && t.doc.nodeAt(t.find(tail))?.isLeaf && !isInline(t.doc, t.find(tail)) && !without.has(tail) ? block(t.find(tail)) : null; if (divider !== null) return past(divider + t.doc.nodeAt(divider)!.nodeSize, spot.lasts[i], true);
    const last = tail !== undefined && t.has(tail) && !isInline(t.doc, t.find(tail)) ? t.doc.resolve(t.find(tail)) : null, end = last?.depth && !without.has(tail!) ? block(last.before()) : null;
    if (end !== null && !without.has(t.ids[end]!)) return past(end + t.doc.nodeAt(end)!.nodeSize, spot.lasts[i], true);
    if (id === undefined || without.has(id) || !t.has(id) || t.doc.resolve(t.find(id)).parent.inlineContent) continue;
    const at = block(t.find(id)); if (at !== null && !without.has(t.ids[at]!)) return behind ? past(at + t.doc.nodeAt(at)!.nodeSize, spot.lasts[i], true) : past(at, spot.heads[i], false);
  }
  return null;
}
/** The same, and where the parent is gone beside a neighbour that went elsewhere, or at the parent's own place. */
function amongBlocks(spot: Spot, t: Text, next: number, without: ReadonlySet<number> = new Set()): number {
  return atHome(spot, t, next, without) ?? beside(spot, t, without, (at) => at) ?? (spot.up ? amongBlocks(spot.up, t, next, without) : t.doc.content.size);
}
/** What a block stands in, from the inside out. */
const typesAround = (t: Text, at: number) => { const $at = t.doc.resolve(at); return Array.from({ length: $at.depth }, (_, i) => $at.node($at.depth - i).type.name); };
/** The same for the place where a writer put it. Where that parent is gone, the ones around it count. */
const typesAt = (spot: Spot | null, t: Text): string[] => (!spot || spot.in === 0 ? [] : t.has(spot.in) ? [t.doc.nodeAt(t.find(spot.in))!.type.name, ...typesAround(t, t.find(spot.in))] : [spot.look!.type, ...typesAt(spot.up, t)]);

interface Look { type: string; attrs: Record<string, unknown>; marks: unknown[] }
/** The tokens just before and just after all that a step touched, and 0 at the start and the end of the text. */
type Edge = [number, number];
/** What a person did, by names. `next` is the first name that did not exist then: what has a later name, they did not see. */
export type Op = { next: number } & (
  | { do: "replace"; took: number[]; made: number[]; slice: Slice; spot: Spot; letters: number[]; edge: Edge;
      /** What this puts in again was taken out a moment before, by the same gesture, which names it here. What others deleted since stays away. */ again?: number[];
      /** What this takes out is put in again by the same gesture. Where somebody wrote into it, it stays until then. */ stays?: boolean }
  | { do: "around"; tookBefore: number[]; tookAfter: number[]; madeBefore: number[]; madeAfter: number[]; slice: Slice; insert: number; gap: number[]; words: number[]; end: number; out: number[]; into: number[]; place: Spot; letters: number[]; spot: Spot; structure: boolean; edge: Edge; levels: [number, number] }
  | { do: "set"; node: number; words: number[]; was: Look; is: Look; careful: boolean }
  | { do: "become"; sets: { node: number; was: Look; is: Look }[]; careful: boolean }
  | { do: "mark"; on: number[]; mark: Mark; add: boolean }
  | { do: "move"; blocks: number[]; end: number; spot: Spot; /** What the blocks passed, the nearest to their new place first. */ over: number[]; up: boolean }
  | { do: "other"; step: Step }
);
export interface Done { step: Step; inverse: Step; put: number[]; took: number[]; back: Op }
export interface Tools {
  /** The next free name. */
  name(): number;
  /** An id for a block that the rules themselves make. */
  blockId?(): string;
  /** Rules that are switched off, to show that the checks see it. */
  off?: ReadonlySet<Rule>;
  trace?(line: string): void;
  /** What a gesture took out and puts in again, as it stood in the newest text: others can have changed its marks or its types. */
  shed?: Map<number, PmNode>;
  /** The editor made this edit, and not its writer. */
  auto?: boolean;
  /** What the edits before this one took out of the newest text. */
  taken?: ReadonlySet<number>;
  /** A rule threw. The edit is told to its writer, and the text stays as it was. */
  broke?(error: unknown): void;
}
export type Rule = "own" | "move" | "seen" | "neighbours" | "nearest" | "back" | "block" | "tell" | "twice" | "repair" | "small" | "grid" | "ask";
export const RULES: Rule[] = ["own", "move", "seen", "neighbours", "nearest", "back", "block", "tell", "twice", "repair", "small", "ask"];
/** Words whose paragraph is gone stand in a paragraph of their own: its id, and the words. */
export interface Rescued { block: string | null; words: string; /** The paragraph that was gone stands again. */ again: boolean }
/** `why` is set where the edit, or a part of it, has no effect. `words` are the letters that found no place. */
export interface Carried { done: Done[]; text: Text; why?: Why; words?: string; rescued?: Rescued; /** So many steps at the start of `done` only put letters of others below a table. Nobody is asked about them as the work of this edit. */ aside?: number }
/** `others`: it would have changed what its writer did not mean, so nothing of it was done. `otherwise`: it stands, and not as its writer made it. */
export type Why = "gone" | "between" | "changed" | "no place" | "others" | "grid" | "otherwise";

const looks = (node: PmNode): Look => ({ type: node.type.name, attrs: node.attrs, marks: node.marks.map((mark) => mark.toJSON()) });
const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);
const idOf = (node: PmNode) => { const id = node.attrs.blockId; return typeof id === "string" && id ? id : null; };
/** One node keeps its content and gets another type or other attributes. */
export const isSet = (step: Step, doc: PmNode): step is ReplaceAroundStep => step instanceof ReplaceAroundStep && doc.nodeAt(step.from)?.nodeSize === step.to - step.from && step.gapFrom === step.from + 1 && step.gapTo === step.to - 1 && step.insert === 1 && step.slice.size === 2 && !step.slice.openStart && !step.slice.openEnd;
/** One block is put in again with the same words and other types, as the row that becomes a table's header. */
const isBecome = (step: Step, doc: PmNode): step is ReplaceStep => {
  if (!(step instanceof ReplaceStep) || step.slice.openStart || step.slice.openEnd || step.slice.content.childCount !== 1 || step.slice.size !== step.to - step.from) return false;
  const node = doc.nodeAt(step.from), is = step.slice.content.firstChild!; return !!node && !node.isLeaf && node.nodeSize === is.nodeSize && sameWords(node, is);
};
export const sameWords = (a: PmNode, b: PmNode): boolean => a.inlineContent || b.inlineContent ? a.content.eq(b.content) : a.childCount === b.childCount && a.children.every((child, i) => sameWords(child, b.child(i)));
/**
 * The same change in the steps that say most of what the writer did.
 * Enter at the start of a block puts an empty block before it, so the block keeps its words, and at its end an empty block behind it. In an empty block it is the end, because the first half keeps the block's id.
 * A header row goes, and the next row becomes the header with its words, and is no copy of them. So does any block that is put in again beside others.
 */
export function finer(step: Step, doc: PmNode): Step[] {
  if (!(step instanceof ReplaceStep)) return [step];
  const { from, to, slice } = step; let out: Step[] = [step];
  if (from === to && slice.openStart && slice.openStart === slice.openEnd && slice.size === 2 * slice.openStart && slice.content.childCount === 2) {
    const $at = doc.resolve(from), depth = slice.openStart;
    if (Array.from({ length: depth }, (_, i) => $at.end($at.depth - i) === from + i).every(Boolean)) out = [new ReplaceStep(from + depth, from + depth, new Slice(Fragment.from(slice.content.lastChild!), 0, 0))];
    else if (Array.from({ length: depth }, (_, i) => $at.parentOffset === 0 && $at.start($at.depth - i) === from - i).every(Boolean)) out = [new ReplaceStep(from - depth, from - depth, new Slice(Fragment.from(slice.content.firstChild!), 0, 0))];
  } else if (to > from && !slice.openStart && !slice.openEnd && !slice.content.firstChild?.isInline) {
    const $from = doc.resolve(from), $to = doc.resolve(to), is = slice.content.content;
    if ($from.sameParent($to) && !$from.parent.inlineContent && !$from.textOffset && is.length && $to.index() - $from.index() + is.length > 2) for (let at = from, i = $from.index(); i < $to.index(); i++) {
      const node = $from.parent.child(i), j = is.findIndex((one) => !one.isLeaf && one.textContent && sameWords(node, one)), end = at + node.nodeSize, closed = (nodes: readonly PmNode[]) => new Slice(Fragment.from(nodes), 0, 0);
      if (j < 0) { at = end; continue; }
      const start = from + is.slice(0, j).reduce((sum, one) => sum + one.nodeSize, 0);
      out = [...(end < to || j + 1 < is.length ? [new ReplaceStep(end, to, closed(is.slice(j + 1)))] : []), ...(at > from || j ? [new ReplaceStep(from, at, closed(is.slice(0, j)))] : []), ...(node.eq(is[j]!) ? [] : [new ReplaceStep(start, start + node.nodeSize, closed([is[j]!]))])]; break;
    }
  }
  if (out[0] === step) return out;
  try { let now = doc; for (const one of out) now = one.apply(now).doc!; return now.eq(step.apply(doc).doc!) ? out : [step]; } catch { return [step]; }
}
const isLeafSet = (step: Step, doc: PmNode): step is ReplaceStep => step instanceof ReplaceStep && step.to === step.from + 1 && step.slice.size === 1 && !!step.slice.content.firstChild?.isLeaf && !step.slice.content.firstChild.isText && doc.nodeAt(step.from)?.type === step.slice.content.firstChild.type;

/** A paste into a line comes as a step that puts the rest of the line into the last new block. What stands behind that rest are ends of blocks, before and after. So it is an insertion, and the ends stay. */
const endsOnly = (step: Step, doc: PmNode): step is ReplaceAroundStep => {
  if (!(step instanceof ReplaceAroundStep) || step.slice.size - step.insert !== step.to - step.gapTo) return false;
  const ends = tokensOf(step.slice).slice(step.insert);
  for (let at = step.gapTo; at < step.to; at++) { const $at = doc.resolve(at), end = ends[at - step.gapTo]!; if ($at.parentOffset < $at.parent.content.size || end.kind !== "close" || end.node.type !== $at.parent.type) return false; }
  return step.to > step.gapTo || step.insert > 0;
};
/** Names for what a step puts in. A block that a step takes out and puts in again keeps its name, so what others do to it still finds it. */
export function namesFor(step: Step, before: Text, tools: Tools): number[] {
  if (!(step instanceof ReplaceStep || step instanceof ReplaceAroundStep)) return [];
  const keep = !tools.off?.has("block");
  if (keep && isSet(step, before.doc)) return [before.ids[step.from]!, before.ids[step.to - 1]!];
  if (keep && isLeafSet(step, before.doc)) return [before.ids[step.from]!];
  if (keep && isBecome(step, before.doc)) return before.ids.slice(step.from, step.to);
  if (keep && endsOnly(step, before.doc)) return tokensOf(step.slice).map((_, i) => (i < step.insert ? tools.name() : before.ids[step.gapTo + i - step.insert]!));
  const opens = new Map<string, number>(), closes = new Map<string, number>();
  const ranges = step instanceof ReplaceStep ? [[step.from, step.to]] : [[step.from, step.gapFrom], [step.gapTo, step.to]];
  if (keep) for (const [from, to] of ranges) for (let at = from!; at < to!; at++) {
    if (isInline(before.doc, at)) continue;
    const $at = before.doc.resolve(at), after = $at.nodeAfter, node = after ?? $at.parent, id = idOf(node); if (!id) continue;
    (after ? opens : closes).set(`${node.type.name} ${id}`, before.ids[at]!);
  }
  const tokens = tokensOf(step.slice), taken = ranges.flatMap(([from, to]) => before.ids.slice(from, to).filter((_, i) => isInline(before.doc, from! + i)));
  // The same words come back in other blocks: they are no copies.
  const again = keep && taken.length > 0 && ranges.map(([from, to]) => before.doc.textBetween(from!, to!, "", "\u0001")).join("") === step.slice.content.textBetween(0, step.slice.content.size, "", "\u0001") && tokens.filter(isLetter).length === taken.length ? taken : null; let letter = 0;
  // What closes the line behind the words that stay is its old end, as after Enter, also where a paste gives the front half the old id.
  const round = keep && step instanceof ReplaceAroundStep ? step : null, line = round && round.gapTo < round.to && !before.doc.nodeAt(round.gapTo) ? before.doc.resolve(round.gapTo).parent : null, behind = round && line?.isTextblock ? before.ids[round.gapTo] : undefined, same = round !== null && behind !== undefined && tokens[round.insert]?.kind === "close" && tokens[round.insert]!.node.type === line!.type;
  if (same) for (const [key, id] of closes) if (id === behind) closes.delete(key);
  return tokens.map(({ kind, node }, i) => {
    if (same && i === round.insert) return behind;
    if (again && isLetter({ kind, node })) return again[letter++]!;
    const from = kind === "open" ? opens : kind === "close" ? closes : null, key = `${node.type.name} ${idOf(node)}`, known = from?.get(key);
    if (known === undefined) return tools.name();
    from!.delete(key); return known;
  });
}

/** What a step does, by the names of the text that it was made on. */
export function opOf(step: Step, before: Text, put: readonly number[], next: number, careful = false): Op {
  const { doc, ids } = before, names = (from: number, to: number) => ids.slice(from, to), edge = (from: number, to: number): Edge => [from ? ids[from - 1]! : 0, to < ids.length ? ids[to]! : 0];
  if (step instanceof MoveStep) {
    const blocks: number[] = []; const $from = doc.resolve(step.from);
    for (let at = step.from, i = $from.index(); at < step.to; i++) { blocks.push(ids[at]!); at += $from.parent.child(i).nodeSize; }
    const up = step.target < step.from, over = up ? names(step.target, step.from) : names(step.to, step.target).reverse();
    return { do: "move", next, blocks, end: ids[step.to - 1]!, over: over.filter((id) => { const at = before.find(id); return isInline(doc, at) || doc.resolve(at).nodeAfter !== null; }).slice(0, 200), up, spot: spotAt(before, step.target, step.target, new Set(names(step.from, step.to))) };
  }
  if (step instanceof AddMarkStep || step instanceof RemoveMarkStep) {
    const on: number[] = [];
    for (let at = step.from; at < step.to; at++) if (isInline(doc, at)) on.push(ids[at]!);
    return { do: "mark", next, on, mark: step.mark, add: step instanceof AddMarkStep };
  }
  const wordsAt = (pos: number, is?: PmNode) => { const node = doc.nodeAt(pos)!, kids: number[] = []; if (node.isTextblock) return names(pos + 1, pos + 1 + node.content.size); if (is && is.type !== node.type) node.forEach((_, offset) => kids.push(ids[pos + 1 + offset]!)); return kids; };
  if (isSet(step, doc) || isLeafSet(step, doc)) return { do: "set", next, node: ids[step.from]!, words: wordsAt(step.from, step.slice.content.firstChild!), was: looks(doc.nodeAt(step.from)!), is: looks(step.slice.content.firstChild!), careful };
  if (isBecome(step, doc)) {
    const sets: { node: number; was: Look; is: Look }[] = [], walk = (a: PmNode, b: PmNode, at: number) => { if (!same(looks(a), looks(b))) sets.push({ node: ids[at]!, was: looks(a), is: looks(b) }); if (!a.inlineContent) a.forEach((child, offset, i) => walk(child, b.child(i), at + 1 + offset)); };
    walk(doc.nodeAt(step.from)!, step.slice.content.firstChild!, step.from); return { do: "become", next, sets, careful };
  }
  if (step instanceof AttrStep) { const node = doc.nodeAt(step.pos)!, was = looks(node); return { do: "set", next, node: ids[step.pos]!, words: wordsAt(step.pos), was, is: { ...was, attrs: { ...was.attrs, [step.attr]: step.value } }, careful }; }
  if (step instanceof AddNodeMarkStep || step instanceof RemoveNodeMarkStep) { const was = looks(doc.nodeAt(step.pos)!); return { do: "set", next, node: ids[step.pos]!, words: wordsAt(step.pos), was, is: looks(step.apply(doc).doc!.nodeAt(step.pos)!), careful }; }
  const lettersIn = (from: number, to: number) => { const out: number[] = []; for (let at = from; at < to; at++) if (isInline(doc, at)) out.push(ids[at]!); return out; };
  if (endsOnly(step, doc) && step.to > step.gapTo) return { do: "replace", next, took: names(step.from, step.gapFrom), made: put.slice(0, step.insert), slice: sliceOf(tokensOf(step.slice).slice(0, step.insert)), spot: spotAt(before, step.from, step.gapFrom), letters: lettersIn(step.from, step.gapFrom), edge: edge(step.from, step.gapFrom) };
  if (step instanceof ReplaceAroundStep) {
    const after = before.put(step, put)!.text, gap: number[] = [], $gap = doc.resolve(step.gapFrom);
    if ($gap.parent.inlineContent) gap.push(...names(step.gapFrom, step.gapTo));
    else for (let at = step.gapFrom, i = $gap.index(); at < step.gapTo; i++) { gap.push(ids[at]!); at += $gap.parent.child(i).nodeSize; }
    const was = ancestors(before, step.gapFrom), is = gap.length ? ancestors(after, after.find(gap[0]!)) : was;
    return { do: "around", next, tookBefore: names(step.from, step.gapFrom), tookAfter: names(step.gapTo, step.to), madeBefore: put.slice(0, step.insert), madeAfter: put.slice(step.insert), slice: step.slice, insert: step.insert, gap, words: lettersIn(step.gapFrom, step.gapTo), end: ids[step.gapTo - 1]!, out: was.filter((id) => !is.includes(id)), into: is.filter((id) => !was.includes(id)), place: gap.length ? spotAt(after, after.find(gap[0]!), after.find(ids[step.gapTo - 1]!) + 1) : spotAt(after, step.from), letters: [...lettersIn(step.from, step.gapFrom), ...lettersIn(step.gapTo, step.to)], spot: spotAt(before, step.from, step.gapFrom), structure: step.toJSON().structure === true, edge: edge(step.from, step.to), levels: [was.length, is.length] };
  }
  if (step instanceof ReplaceStep) {
    return { do: "replace", next, took: names(step.from, step.to), made: [...put], slice: step.slice, spot: spotAt(before, step.from, step.to), letters: lettersIn(step.from, step.to), edge: edge(step.from, step.to) };
  }
  return { do: "other", next, step };
}
/** Puts one step on a text, and says what takes it back. */
export function doStep(step: Step, before: Text, put: number[], next: number): { done: Done; text: Text } | null {
  const after = before.put(step, put); if (!after) return null;
  const inverse = step.invert(before.doc);
  return { done: { step, inverse, put, took: after.took, back: opOf(inverse, after.text, after.took, next, true) }, text: after.text };
}

/** The blocks whose content their rule does not allow, though the editor lets them pass, as an ask with a quote in it. ProseMirror throws on a later paste in such a block, so no carried edit may make one. */
function odd(doc: PmNode): number {
  let n = 0; doc.descendants((node) => { if (node.type.name !== "table" && Object.hasOwn(node.type, "validContent") && !node.type.contentMatch.matchFragment(node.content)?.validEnd) n++; return !node.isTextblock; }); return n;
}
/** Steps that are made one after the other. */
class Work {
  done: Done[] = [];
  constructor(public text: Text, readonly tools: Tools, readonly next: number) {}
  step(step: Step, put: number[] = namesFor(step, this.text, this.tools)): boolean {
    // A name that stands elsewhere is not given a second time: two tokens with one name could not be told apart any more.
    const gone = new Set(follow(this.text.ids, wentBy(step), put).took), given = new Set<number>(), names = put.map((id) => { const free = !given.has(id) && (!this.text.has(id) || gone.has(id)); given.add(id); return free ? id : this.tools.name(); });
    const one = doStep(step, this.text, names, this.next); if (!one || odd(one.text.doc) > odd(this.text.doc)) return false;
    this.done.push(one.done); this.text = one.text; return true;
  }
  /** Takes out the tokens from..to, and a block that this leaves without any content where it must have some. */
  cut(from: number, to: number): boolean {
    for (;;) {
      if (this.step(new ReplaceStep(from, to, Slice.empty), [])) return true;
      const $from = this.text.doc.resolve(from);
      if ($from.parent.inlineContent || !$from.depth || $from.start() !== from || $from.end() !== to) return false;
      from = $from.before(); to = $from.after();
    }
  }
}
const runsOf = (at: number[]) => { const out: [number, number][] = []; for (const p of [...at].sort((a, b) => a - b)) { const last = out.at(-1); if (last && last[1] === p) last[1]++; else out.push([p, p + 1]); } return out; };
const places = (ids: readonly number[], t: Text) => ids.filter((id) => t.has(id)).map((id) => t.find(id));

/** Puts an edit, made on an older text, on the newest one. It never throws: what has no effect is in `why` and `words`. */
export function carry(op: Op, now: Text, tools: Tools): Carried {
  try { return carryOr(op, now, tools); } catch (error) {
    tools.broke?.(error); const words = op.do === "replace" || op.do === "around" ? op.slice.content.textBetween(0, op.slice.content.size) : "";
    return { done: [], text: now, why: "no place", ...(words ? { words } : {}) };
  }
}
function carryOr(op: Op, now: Text, tools: Tools): Carried {
  const out = op.do === "become" ? become(op, now, tools) : op.do === "replace" ? replace(op, now, tools) : op.do === "around" ? around(op, now, tools) : op.do === "set" ? set(op, now, tools) : op.do === "mark" ? mark(op, now, tools) : op.do === "move" ? move(op, now, tools) : other(op, now, tools);
  // A wrap or a lift can take out what it puts in again. Where that is all, the edit had no effect.
  if (op.do === "around" && out.done.length && !out.why && !out.words && out.text.doc.eq(now.doc)) { tools.trace?.(`${op.do} idle`); return { done: [], text: now, why: "gone" }; }
  // Every rule above answers for itself. This asks once more for all of them, from the texts alone.
  // Nothing was left to do, and yet a part of what the writer took away stands: only the rest of it is gone by somebody else.
  const idle = op.do === "replace" && !out.done.length && op.took.some((id) => !op.letters.includes(id) && out.text.has(id));
  const held = out.why || out.words || out.rescued || tools.auto || (op.do === "replace" && op.stays) ? true : !idle && stands(op, out.text); if (!held) { tools.trace?.(`${op.do} does not stand`); return { ...out, why: subject(op).some((id) => now.has(id)) ? "between" : "gone" }; }
  if (out.why && op.do === "replace") tools.trace?.(JSON.stringify(opToJSON(op)).slice(0, 1500));
  tools.trace?.(`${op.do} ${out.why ?? "ok"} ${out.words ?? ""} ${out.done.map((d) => JSON.stringify(d.step.toJSON()).slice(0, 300)).join(" ; ")}`);
  return out;
}
/** What an edit is about. */
const subject = (op: Op): readonly number[] => (op.do === "mark" ? op.on : op.do === "set" ? [op.node] : op.do === "become" ? op.sets.map(({ node }) => node) : op.do === "move" ? op.blocks : op.do === "around" ? [...op.gap, ...op.words] : op.do === "replace" ? (op.took.length ? op.took : op.spot.before) : [0]);
/** Whether all letters that both texts have follow one another as before. */
export function inOrder(a: Text, b: Text): boolean {
  const was = a.ids.filter((id, at) => b.has(id) && isInline(a.doc, at)), is = b.ids.filter((id, at) => a.has(id) && isInline(b.doc, at)); return was.length === is.length && was.every((id, i) => id === is[i]);
}
/** Whether a block stands between its neighbours. Where others changed the order of these two, one side is enough: after a move the side of the one that it passed. */
function between(block: number, own: readonly number[], spot: Spot, t: Text, up?: boolean): boolean {
  const at = t.find(block), blocks = new Set(own), side = (ids: readonly number[]) => ids.find((id) => t.has(id) && !blocks.has(id)), l = side(spot.before), r = side(spot.after), left = l === undefined || t.find(l) < at, right = r === undefined || t.find(r) > at;
  return l !== undefined && r !== undefined && t.find(l) > t.find(r) ? (up === undefined ? left || right : up ? right : left) : left && right;
}
/** Whether what the writer did stands in this text. */
function stands(op: Op, t: Text): boolean {
  const there = (ids: readonly number[]) => ids.filter((id) => t.has(id)), typeOf = (id: number) => t.doc.nodeAt(t.find(id))!.type.name;
  if (op.do === "mark") return there(op.on).length > 0 && there(op.on).every((id) => !!op.mark.isInSet(t.doc.nodeAt(t.find(id))!.marks) === op.add);
  if (op.do === "set") {
    const typed = op.was.type !== op.is.type, parts = there(op.words).map((id) => blockHolding(t, id)).filter((id) => id >= op.next); if (!t.has(op.node)) return typed && parts.length > 0 && parts.every((id) => typeOf(id) === op.is.type); const now = looks(t.doc.nodeAt(t.find(op.node))!);
    return Object.keys(op.is.attrs).every((key) => key === "blockId" || same(op.is.attrs[key], op.was.attrs[key]) || !(key in now.attrs) || same(now.attrs[key], op.is.attrs[key])) && (!typed || (now.type === op.is.type && (op.careful || parts.every((id) => typeOf(id) === op.is.type))));
  }
  if (op.do === "become") return there(op.sets.map(({ node }) => node)).length > 0 && op.sets.every(({ node, is }) => !t.has(node) || typeOf(node) === is.type);
  if (op.do === "move") {
    const [first] = there(op.blocks); return first !== undefined && between(first, op.blocks, op.spot, t, op.up);
  }
  if (op.do === "other") return true;
  // A line without a letter is there only because its parent needs one. Where the parent has another by now, or stands no more, it is the parent that counts.
  const made = madeBy(op), tokens = tokensOf(op.slice), idle = new Set<number>(); tokens.forEach((token, i) => { if (token.kind === "open" && token.node.isTextblock && tokens[i + 1]?.kind === "close") { idle.add(made[i]!); idle.add(made[i + 1]!); } });
  const all = op.do === "replace" && op.again ? new Set(op.again) : null, back = op.do === "replace" && all && !op.spot.inline ? made.find((id, i) => tokens[i]!.kind === "open" && all.has(id) && t.has(id)) : undefined;
  // A block that the writer dragged has to stand where the writer put it.
  if (op.do === "replace" && back !== undefined && !between(back, op.made, op.spot, t)) return false;
  return tokens.every((token, i) => t.has(made[i]!) || (idle.has(made[i]!) && made.length > 2) || !!all?.has(made[i]!)) && (op.do === "replace" || units(op, t).every((id) => { const up = ancestors(t, t.find(id)); return op.out.every((w) => !up.includes(w)) && op.into.every((w) => up.includes(w)); }));
}
/** Nobody has touched the place: the same step, where that place stands now. */
function unchanged(op: Op & { do: "replace" | "around" }, now: Text, tools: Tools): Carried | null {
  const [before, after] = op.edge, [lead, tail, made] = op.do === "replace" ? [op.took, [], op.made] : [op.tookBefore, op.tookAfter, [...op.madeBefore, ...op.madeAfter]];
  if ((before && !now.has(before)) || (after && !now.has(after))) return null;
  const start = before ? now.find(before) + 1 : 0, from = op.do === "around" && !lead.length && op.spot.inline && manyLines(op.slice) ? pastTyped(now, start, op.next) : start, to = after ? now.find(after) : now.ids.length, gapFrom = from + lead.length, gapTo = to - tail.length, stand = (ids: readonly number[], at: number) => ids.every((id, i) => now.ids[at + i] === id);
  if (gapFrom > gapTo || !stand(lead, from) || !stand(tail, gapTo) || made.some((id) => now.has(id) && !lead.includes(id) && !tail.includes(id))) return null;
  if (op.do === "replace" ? gapFrom !== gapTo : op.gap.some((id) => now.has(id) && (now.find(id) < gapFrom || now.find(id) >= gapTo))) return null;
  // What stood outside of these blocks and is between them now stays outside.
  if (op.do === "around" && op.gap.length && !now.doc.resolve(gapFrom).parent.inlineContent && (now.ids[gapFrom] !== op.gap[0] || now.ids[gapTo - 1] !== op.end)) return null;
  if (op.do === "around") for (let at = gapFrom; at < gapTo;) { const node = now.doc.nodeAt(at), id = now.ids[at]!; if (id < op.next && !op.gap.includes(id)) return null; at += node && !isInline(now.doc, at) ? node.nodeSize : 1; }
  const step = op.do === "replace" ? new ReplaceStep(from, to, op.slice) : new ReplaceAroundStep(from, to, gapFrom, gapTo, op.slice, op.insert, op.structure);
  const one = doStep(step, now, [...made], op.next); return one && { done: [one.done], text: one.text };
}
function other(op: Op & { do: "other" }, now: Text, tools: Tools): Carried {
  const work = new Work(now, tools, op.next);
  return work.step(op.step, []) ? { done: work.done, text: work.text } : { done: [], text: now, why: "no place" };
}

function mark(op: Op & { do: "mark" }, now: Text, tools: Tools): Carried {
  const at = places(op.on, now), work = new Work(now, tools, op.next); if (!at.length) return { done: [], text: now, why: "gone" };
  const has = (p: number) => { const marks = now.doc.nodeAt(p)!.marks; return op.add ? op.mark.isInSet(marks) : !op.mark.isInSet(marks); };
  const open = at.filter((p) => !has(p)), can = open.filter((p) => !op.add || now.doc.resolve(p).parent.type.allowsMarkType(op.mark.type));
  for (const [from, to] of runsOf(can)) work.step(op.add ? new AddMarkStep(from, to, op.mark) : new RemoveMarkStep(from, to, op.mark), []);
  return { done: work.done, text: work.text, ...(open.length && !can.length ? { why: "no place" as const } : {}) };
}

/** What a node becomes: only what the writer changed changes. `careful`: and only where nobody has changed it since. */
function newLook(op: { was: Look; is: Look; careful: boolean }, node: PmNode, other = false): { node: PmNode; missed: boolean } {
  const is = looks(node), typed = op.was.type !== op.is.type, free = (now: unknown, was: unknown) => !op.careful || same(now, was);
  const attrs: Record<string, unknown> = { ...is.attrs }; let { type } = node, missed = false;
  // An undo gives back the old type only where the block is what the gesture made of it. A type or a setting that somebody gave it since stays.
  if (typed && op.careful && (is.type !== op.was.type || kept(is) !== kept(op.was))) return { node, missed: is.type !== op.is.type || kept(is) !== kept(op.is) };
  if (typed && is.type !== op.is.type) {
    type = node.type.schema.nodes[op.is.type]!; for (const key in attrs) if (!(key in op.is.attrs)) delete attrs[key]; for (const key in op.is.attrs) if (!(key in is.attrs)) attrs[key] = op.is.attrs[key];
  }
  for (const key in op.is.attrs) {
    // An undo takes back the id that the page gave a block. The block that stays keeps it.
    if (key === "blockId" && (other || (!typed && op.is.attrs[key] === null))) continue;
    if (same(op.is.attrs[key], op.was.attrs[key]) || same(attrs[key], op.is.attrs[key])) continue;
    // A plugin makes the link id of a heading from its words, so that is nobody's edit.
    const link = key === "id" && [op.was.type, op.is.type].includes("heading"); if (!(key in attrs)) { missed ||= !link; continue; }
    if (key in op.was.attrs && key in is.attrs && !free(is.attrs[key], op.was.attrs[key])) missed ||= !link; else attrs[key] = op.is.attrs[key];
  }
  const marks = same(op.was.marks, op.is.marks) ? node.marks : op.is.marks.map((mark) => node.type.schema.markFromJSON(mark as never));
  return { node: type.create(attrs, null, marks), missed };
}
/** The block that has the words: a paste or Enter at the start of a line can leave another line under its name. */
function withWords(op: Op & { do: "set" }, now: Text): number {
  const at = now.find(op.node), word = op.words.find((id) => now.has(id)); if (at < 0 || word === undefined) return at;
  const $word = now.doc.resolve(now.find(word)), known = now.ids.slice($word.start(), $word.end()).filter((id) => id < op.next);
  return now.doc.nodeAt(at)!.isTextblock && !op.words.some((id) => now.has(id) && blockHolding(now, id) === op.node) && known.every((id) => op.words.includes(id)) ? $word.before() : at;
}
function set(op: Op & { do: "set" }, now: Text, tools: Tools): Carried {
  const at = op.careful ? now.find(op.node) : withWords(op, now), work = new Work(now, tools, op.next), typed = !op.careful && op.was.type !== op.is.type, node = at < 0 ? null : now.doc.nodeAt(at)!; let why: Why | undefined = node ? undefined : "gone";
  if (node) {
    const { node: look, missed } = newLook(op, node, now.ids[at] !== op.node); if (missed) why = "changed";
    if (!same(looks(look), looks(node)) && !dress(work, at, look, tools)) return { done: [], text: now, why: "no place" };
  }
  // What others split off from the block since is the same block for its writer, also where nothing else is left of it.
  if (typed) for (const id of new Set(op.words.filter((id) => work.text.has(id)).map((id) => blockHolding(work.text, id)))) {
    if (id < op.next) continue; const pos = work.text.find(id), part = work.text.doc.nodeAt(pos)!; if (part.type.name === op.was.type && dress(work, pos, newLook(op, part, true).node, tools) && !node) why = undefined;
  }
  return { done: work.done, text: work.text, ...(why ? { why } : {}) };
}
/** Gives a node another type or other attributes. All that is in it stays. */
function dress(work: Work, at: number, look: PmNode, tools: Tools): boolean {
  const { ids, doc } = work.text, node = doc.nodeAt(at)!, size = node.nodeSize;
  const names = tools.off?.has("block") ? undefined : node.isLeaf ? [ids[at]!] : [ids[at]!, ids[at + size - 1]!], slice = new Slice(Fragment.from(look), 0, 0);
  return work.step(node.isLeaf ? new ReplaceStep(at, at + 1, slice) : new ReplaceAroundStep(at, at + size, at + 1, at + size - 1, slice, 1, true), names);
}
function become(op: Op & { do: "become" }, now: Text, tools: Tools): Carried {
  const at = op.sets.length ? now.find(op.sets[0]!.node) : -1, work = new Work(now, tools, op.next); if (at < 0) return { done: [], text: now, why: "gone" };
  const sets = new Map(op.sets.map((one) => [one.node, one])), types = new Map(op.sets.map((one) => [one.was.type, one.is.type])); let missed = false;
  const made = (node: PmNode, pos: number): PmNode => {
    if (node.isText || node.isLeaf) return node;
    const one = sets.get(now.ids[pos]!), is = one ? newLook({ ...one, careful: op.careful }, node) : { node: types.has(node.type.name) ? node.type.schema.nodes[types.get(node.type.name)!]!.create(node.attrs, null, node.marks) : node, missed: false };
    missed ||= is.missed; const content: PmNode[] = []; node.forEach((child, offset) => content.push(made(child, pos + 1 + offset)));
    return is.node.copy(Fragment.from(content));
  };
  const node = now.doc.nodeAt(at)!, is = made(node, at), why = missed ? { why: "changed" as const } : {}; if (is.eq(node)) return { done: [], text: now, ...why };
  return work.step(new ReplaceStep(at, at + node.nodeSize, new Slice(Fragment.from(is), 0, 0)), now.ids.slice(at, at + node.nodeSize)) ? { done: work.done, text: work.text, ...why } : { done: [], text: now, why: "no place" };
}

/** The run of blocks from the first one that is left to the end of the last one, as far as they still stand side by side. What others put in between goes along, but no block that stood elsewhere when the edit was made: none that is older than the edit, or none of `others` where they are known. */
function runOf(blocks: readonly number[], end: number, now: Text, next: number, others?: ReadonlySet<number>): [number, number] | null {
  const first = blocks.find((id) => now.has(id)); if (first === undefined) return null;
  const from = now.find(first), stop = now.doc.resolve(from).end(), last = now.find(end) + 1; let to = from + now.doc.nodeAt(from)!.nodeSize;
  for (let at = to; at < stop && to !== last;) { const id = now.ids[at]!; if (!blocks.includes(id) && (others ? others.has(id) : id < next)) break; at += now.doc.nodeAt(at)!.nodeSize; if (blocks.includes(id) || at === last) to = at; }
  return [from, to];
}
function move(op: Op & { do: "move" }, now: Text, tools: Tools): Carried {
  const work = new Work(now, tools, op.next); let rest = op.blocks.filter((id) => now.has(id) && !now.doc.resolve(now.find(id)).parent.inlineContent), why: Why | undefined = rest.includes(op.blocks[0]!) ? undefined : "gone", spot = op.spot;
  // Where somebody split the last block, the part behind has its end, and can have gone elsewhere since.
  const tail = now.has(op.end) && !isInline(now.doc, now.find(op.end)) ? blockHolding(now, op.end) : 0; if (rest.length && tail >= op.next && now.doc.nodeAt(now.find(tail))!.type === now.doc.nodeAt(now.find(rest.at(-1)!))!.type) rest.push(tail);
  // The one that it passed last. Where the neighbours on both sides went apart, the block stays on the side of this one that its writer saw.
  const near = op.up ? op.spot.after[0] : op.spot.before[0], // What is left of that one, with its words: others can have put a part of them elsewhere.
    start = near === undefined ? -1 : op.over.indexOf(near), rows = new Set([...op.spot.before, ...op.spot.after]), stop = op.over.findIndex((id, i) => i > start && rows.has(id)), part = start < 0 ? [] : op.up ? op.over.slice(start, stop < 0 ? undefined : stop) : op.over.slice(0, start + 1), passed = (t: Text, at: number) => part.every((id) => !t.has(id) || t.find(id) >= at === op.up);
  // A line that somebody took out of one of the moved blocks is none of the others.
  const others = new Set([...op.spot.before, ...op.spot.after, ...op.over]);
  while (rest.length) {
    const t = work.text, [from, to] = runOf(rest, op.end, t, op.next, others)!, inside = new Set(t.ids.slice(from, to)); let home = atHome(spot, t, op.next, inside);
    if (home !== null && !passed(t, home)) { const there = atHome(op.up ? { ...spot, before: [], tails: [], lasts: [] } : { ...spot, after: [], heads: [] }, t, op.next, inside); if (there !== null && passed(t, there)) home = there; }
    const target = home ?? amongBlocks(spot, t, op.next, inside);
    if (home === null) why ??= "gone";
    // What it passed last is gone, and its next neighbour would take it the other way.
    if (near !== undefined && !t.has(near) && op.over.length && (op.up ? target > to : target < from)) { why ??= "gone"; rest = rest.filter((id) => !inside.has(id)); continue; }
    if (target < from || target > to ? !work.step(new MoveStep(from, to, target), []) : target !== from && target !== to) why = "no place";
    spot = { ...spot, before: [t.ids[from]!, ...spot.before], tails: [t.ids[to - 1]!, ...spot.tails], lasts: [0, ...spot.lasts] };
    rest = rest.filter((id) => !inside.has(id));
  }
  // Where others joined or moved what the blocks passed, they can be beside their new neighbour already and still on the old side of it.
  const at = now.find(op.blocks.find((id) => now.has(id)) ?? 0); if (!why && !work.done.length && op.over.some((id) => now.has(id) && now.find(id) < at === op.up)) why = "between";
  if (!why && !work.done.length && op.over.length && !op.over.some((id) => now.has(id))) why = "gone";
  return { done: work.done, text: work.text, ...(why ? { why } : {}) };
}

/** After a deletion over several blocks, its two ends stand in one block. Where one end has no letter left, no block that it took may begin there. */
function joined(t: Text, left: readonly number[], right: readonly number[], blocks: readonly number[]): boolean {
  const inText = (id: number) => t.has(id) && isInline(t.doc, t.find(id)), l = left.find(inText), r = right.find(inText);
  return l !== undefined && r !== undefined ? blockHolding(t, l) === blockHolding(t, r) : !begins(t, blocks);
}
/** Whether one of these blocks still begins somewhere in the text. */
const begins = (t: Text, blocks: readonly number[]): boolean => blocks.some((id) => { const at = t.find(id); return at >= 0 && !isInline(t.doc, at) && t.doc.resolve(at).nodeAfter !== null; });
/** Enter at the start of a line puts an empty line before it, and so between the end and the beginning that one line break takes out. The text cannot lose these two alone. So the break behind the empty line goes, and the one before it stays. */
function pastEmpty(at: readonly number[], now: Text): number[] {
  const own = new Set(at), block = (i: number) => i >= 0 && i < now.ids.length && !isInline(now.doc, i), closes = (i: number) => block(i) && now.doc.resolve(i).nodeAfter === null;
  for (const start of at.filter((i) => block(i) && !closes(i) && !own.has(i - 1))) {
    let end = start, n = 0; while (block(end - 1) && !own.has(end - 1)) end--;
    while (own.has(end - 1 - n) && closes(end - 1 - n)) n++;
    if (end < start - n && Array.from({ length: n }, (_, i) => start - 1 - i).every(closes)) for (let i = 1; i <= n; i++) { own.delete(end - i); own.add(start - i); }
  }
  return [...own].sort((a, b) => a - b);
}
function replace(op: Op & { do: "replace" }, now: Text, tools: Tools): Carried {
  if (tools.auto && fills(op, now)) return { done: [], text: now };
  if (op.stays && tools.shed) for (const [from, to] of runsOf(places(op.took, now))) tokensOf(now.doc.slice(from, to)).forEach(({ node }, i) => { tools.shed!.set(now.ids[from + i]!, node); });
  const as = (token: Token, id: number): Token => { const is = op.again?.includes(id) ? tools.shed?.get(id) : undefined; return is && (isLetter(token) || token.node.isTextblock) && !is.eq(token.node) ? { ...token, node: is } : token; }, was = tokensOf(op.slice), all = was.map((token, i) => as(token, op.made[i]!));
  const fresh = was.some((token, i) => token.node !== all[i]!.node && !token.node.eq(all[i]!.node));
  const same = fresh || op.again?.some((id) => now.has(id) || !tools.taken?.has(id)) ? null : unchanged(op, now, tools); if (same) return same;
  const tokens: Named[] = all.map((token, i) => ({ ...token, id: op.made[i]! })).filter(({ id }) => !op.again?.includes(id) || now.has(id) || tools.taken?.has(id)), letters = new Set(op.letters), took = new Set(op.took), blocks = op.took.filter((id) => !letters.has(id) && !op.made.includes(id));
  if (op.again && !tokens.some(({ id }) => op.again!.includes(id))) return { done: [], text: now, why: "gone" };
  const fits = (work: Work) => {
    const { text } = work, lost = now.ids.some((id, at) => !took.has(id) && !text.has(id) && isInline(now.doc, at));
    return !lost && tokens.every((token) => text.has(token.id) || !isLetter(token)) && op.letters.every((id) => !text.has(id) || op.made.includes(id));
  };
  const effect = (work: Work): Why | undefined => {
    const { text } = work;
    if (tokens.some((token) => !isLetter(token) && !text.has(token.id))) return "no place";
    const l = op.spot.before.find((id) => text.has(id)), r = op.spot.after.find((id) => text.has(id));
    // A line that the writer broke between two letters is broken only where these two stand in two lines.
    if (op.spot.inline && op.slice.openStart && l !== undefined && r !== undefined && !op.letters.length && blockHolding(text, l) === blockHolding(text, r)) return "between";
    // A block whose list or quote is gone went beside an old neighbour, and that can be in another one.
    const first = op.spot.inline || op.slice.openStart ? undefined : tokens[0]; if (first && !isLetter(first) && typesAround(text, text.find(first.id)).join() !== typesAt(op.spot, text).join()) return "between";
    if (!blocks.length) return undefined;
    if (tokens.some((token) => !isLetter(token)) || !op.spot.inline) return blocks.some((id) => text.has(id)) ? "between" : undefined;
    return !begins(text, blocks) || joined(text, op.spot.before, op.spot.after, blocks) ? undefined : "between";
  };
  const ends = places(op.took, now).sort((a, b) => a - b);
  if (ends.length) {
    const from = ends[0]!, to = ends.at(-1)! + 1;
    // A line break that the writer never saw is like a letter that he never saw: what joins or deletes lines around it leaves it there. Whole blocks go with the breaks inside them.
    const whole = new Work(now, tools, op.next), unseen = now.ids.slice(from, to).some((id, i) => !took.has(id) && (!blocks.length || op.stays || op.spot.inline || isInline(now.doc, from + i))), put = tokens.filter(({ id }) => !now.has(id) || took.has(id)),
      // Where others took a part out of a block that moves, the block goes as it stands now, and not as its writer saw it.
      parted = op.stays && now.ids.slice(from, to).some((id, i, all) => i > 0 && op.took.indexOf(id) <= op.took.indexOf(all[i - 1]!));
    if ((!unseen && !parted) || tools.off?.has("seen")) whole.step(new ReplaceStep(from, to, sliceOf(put)), put.map((token) => token.id));
    if (whole.done.length && (tools.off?.has("seen") || (fits(whole) && !effect(whole)))) return { done: whole.done, text: whole.text };
  }
  if (op.stays) return { done: [], text: now };
  const parts = new Work(now, tools, op.next);
  const gone = places(op.took.filter((id) => !op.made.includes(id)), now).sort((a, b) => a - b);
  for (const [from, to] of runsOf(op.spot.inline ? pastEmpty(gone, now) : gone).reverse()) cutRun(parts, from, to);
  const put = putIn(op, tokens, parts, tools), why = effect(parts);
  return { done: parts.done, text: parts.text, ...(why ? { why } : {}), ...put };
}
/** Takes out a run of tokens: as a whole where that fits, else its whole blocks and its letters. */
function cutRun(work: Work, from: number, to: number): void { if (!work.cut(from, to)) cutParts(work, from, to); }
/** Takes out the whole blocks and the letters of a run, and joins nothing. */
function cutParts(work: Work, from: number, to: number): void {
  const { doc } = work.text, parts: [number, number][] = [];
  for (let at = from; at < to;) {
    const node = doc.nodeAt(at);
    if (isInline(doc, at)) { const last = parts.at(-1); if (last && last[1] === at && isInline(doc, last[0])) last[1]++; else parts.push([at, at + 1]); at++; }
    else if (node && !node.isText && at + node.nodeSize <= to && !(at === from && at + node.nodeSize === to)) { parts.push([at, at + node.nodeSize]); at += node.nodeSize; }
    else at++;
  }
  for (const [a, b] of parts.reverse()) if (isInline(doc, a)) work.step(new ReplaceStep(a, b, Slice.empty), []); else cutRun(work, a, b);
}
type Named = Token & { id: number };
const plain = (node: PmNode, parent: PmNode) => node.mark(node.marks.filter((m) => parent.type.allowsMarkType(m.type)));
/** The runs of tokens that are not in the text, and the ones beside them that are. */
function runsOfFresh(tokens: readonly Named[], stands: ReadonlySet<number>): { tokens: Named[]; before?: number; after?: number }[] {
  const out: { tokens: Named[]; before?: number; after?: number }[] = [];
  tokens.forEach((token, i) => { if (stands.has(token.id)) { const last = out.at(-1); if (last && last.after === undefined && i && !stands.has(tokens[i - 1]!.id)) last.after = token.id; return; } if (i && !stands.has(tokens[i - 1]!.id)) out.at(-1)!.tokens.push(token); else out.push({ tokens: [token], ...(i ? { before: tokens[i - 1]!.id } : {}) }); });
  return out;
}
/** Blocks that stand somewhere go to the place of an edit, with what it puts around them and with all that others wrote into them. */
function bringAll(op: Op & { do: "replace" }, blocks: readonly number[], outer: readonly Named[], work: Work, tools: Tools): boolean {
  if (op.spot.inline) return outer.length === blocks.length;
  const whole = (t: Text, id: number): [number, number] => { const at = t.find(id); return [at, at + t.doc.nodeAt(at)!.nodeSize]; }, inside = new Set(blocks.flatMap((id) => work.text.ids.slice(...whole(work.text, id)))), trial = new Work(work.text, tools, op.next);
  if (outer.length === blocks.length && blocks.length === 1) {
    const [from, to] = whole(work.text, blocks[0]!), target = amongBlocks(op.spot, work.text, op.next, inside); return target === from || target === to || work.step(new MoveStep(from, to, target), []);
  }
  const all = outer.flatMap((token) => { if (!blocks.includes(token.id)) return [token]; const [from, to] = whole(work.text, token.id); return tokensOf(work.text.doc.slice(from, to)).map((one, i) => ({ ...one, id: work.text.ids[from + i]! })); });
  for (const id of blocks) if (!trial.cut(...whole(trial.text, id))) return false;
  const at = amongBlocks(op.spot, trial.text, op.next); if (!trial.step(new ReplaceStep(at, at, sliceOf(all)), all.map(({ id }) => id))) return false;
  work.done.push(...trial.done); work.text = trial.text; return true;
}
/** The places right below a table: behind the table itself, or behind what holds it, where that takes no paragraph. */
export function belowTable(text: Text, table: number): number[] { const pos = text.find(table), $pos = text.doc.resolve(pos); return [pos + text.doc.nodeAt(pos)!.nodeSize, ...Array.from({ length: $pos.depth }, (_, i) => $pos.after($pos.depth - i))]; }
/** Puts what an edit adds at its place, or its letters at the nearest place that is left. */
function putIn(op: Op & { do: "replace" }, tokens: readonly Named[], work: Work, tools: Tools): { why?: Why; words?: string; rescued?: Rescued } {
  const put = (at: number, tokens: readonly Named[]) => work.step(new ReplaceStep(at, at, sliceOf(tokens)), tokens.map((token) => token.id));
  let fresh = tokens.filter(({ id }) => !work.text.has(id)); if (!fresh.length && !op.again) return {};
  // A part of it stands already, as where somebody typed into a paragraph that was gone and comes back, or into one that moves: the rest goes beside that part.
  if (fresh.length < tokens.length) {
    const stands = new Set(tokens.filter(({ id }) => work.text.has(id)).map(({ id }) => id)), rest: Named[] = [], blocks: number[] = [], outer: Named[] = [];
    for (let i = 0; i < tokens.length;) {
      const { id, kind } = tokens[i]!; let end = i + 1;
      if (kind === "open" && stands.has(id)) {
        for (let depth = 1; depth && end < tokens.length; end++) depth += tokens[end]!.kind === "open" ? 1 : tokens[end]!.kind === "close" ? -1 : 0;
        blocks.push(id); outer.push(tokens[i]!);
      } else { while (end < tokens.length && !stands.has(tokens[end]!.id)) end++; if (!stands.has(id)) { outer.push(...tokens.slice(i, end)); i = end; continue; } }
      for (let from = i + 1; from < end;) {
        let to = from; while (to < end && !stands.has(tokens[to]!.id)) to++;
        if (to > from && !put(work.text.find(tokens[from - 1]!.id) + 1, tokens.slice(from, to))) rest.push(...tokens.slice(from, to));
        from = Math.max(to, from + 1);
      }
      i = end;
    }
    fresh = rest;
    if (blocks.length) { if (!bringAll(op, blocks, outer, work, tools)) { if (!fresh.length && op.again) return { why: "no place" }; fresh.push(...outer.filter((token) => isLetter(token) && !stands.has(token.id))); } }
    else { fresh = []; for (const run of runsOfFresh(tokens, stands)) if (run.tokens.some(({ id }) => !work.text.has(id)) && !put(run.before === undefined ? work.text.find(run.after!) : work.text.find(run.before) + 1, run.tokens)) fresh.push(...run.tokens); }
    if (!fresh.length) return {};
  }
  const letters = fresh.filter(isLetter), { spot } = op;
  if (spot.inline) {
    const at = amongLetters(spot, work.text, manyLines(op.slice) ? op.next : undefined);
    if (at !== null) {
      const { parent } = work.text.doc.resolve(at);
      if (put(at, fresh)) return {};
      if (!letters.length) {
        const open = [...fresh].reverse().find((token) => token.kind === "open"), close = fresh.find((token) => token.kind === "close");
        if (open && close) put(at, [{ ...close, node: parent.copy(Fragment.empty) }, { ...open, node: parent.type.create({ ...parent.attrs, ...("blockId" in parent.attrs ? { blockId: open.node.attrs.blockId ?? null } : {}) }) }]);
        return {};
      }
      if (put(at, letters.map((token) => ({ ...token, node: plain(token.node, parent) })))) return {};
      if (put(at, letters.filter((token) => token.kind === "letter").map((token) => ({ ...token, node: plain(token.node, parent) })))) return {};
    }
    if (!letters.length) return {};
  } else if (put(amongBlocks(spot, work.text, op.next), fresh)) return {};
  if (!letters.length) return {};
  const words = letters.map((token) => token.node.text ?? "").join("");
  if (tools.off?.has("nearest")) return { words };
  const { schema } = work.text.doc.type, paragraph = schema.nodes.paragraph!, item = schema.nodes.list_item;
  // The paragraph was deleted, and its writer had not seen these letters. It stands again, and holds only them.
  let inside: Named[] = fresh; const used = new Set<string>(); work.text.doc.descendants((node) => { const id = idOf(node); if (id) used.add(id); return !node.isTextblock; });
  // Not a cell: in a row that is gone or beside other cells it would stand under another heading, and its words with it.
  let cell: Spot | null = spot; while (cell && !/^table_(cell|header)$/.test(cell.look?.type ?? "")) cell = cell.up; const homeless = cell !== null && !work.text.has(cell.in);
  for (let level: Spot | null = spot.inline && !homeless ? spot : null; level?.up && !work.text.has(level.in) && !work.text.has(level.end); level = level.up) {
    const look = level.look!, node = schema.nodes[look.type]!.create({ ...look.attrs, ...(used.has(look.attrs.blockId as string) ? { blockId: tools.blockId?.() ?? null } : {}) }, null, look.marks.map((mark) => schema.markFromJSON(mark as never)));
    inside = [{ kind: "open", node, id: level.in }, ...inside, { kind: "close", node, id: level.end }];
    if (put(amongBlocks(level.up, work.text, op.next), inside)) return { rescued: { block: idOf(node), words, again: true } };
  }
  const shell = (type: typeof paragraph) => type.create("blockId" in (type.spec.attrs ?? {}) ? { blockId: tools.blockId?.() ?? null } : null);
  const block = (type: typeof paragraph, inner: Named[]): Named[] => { const node = shell(type); return [{ kind: "open", node, id: tools.name() }, ...inner, { kind: "close", node, id: tools.name() }]; };
  const lines: Named[][] = [[]]; for (const token of fresh) { if (token.kind === "open" && token.node.isTextblock && lines.at(-1)!.length) lines.push([]); if (isLetter(token)) lines.at(-1)!.push({ ...token, node: plain(token.node, shell(paragraph)) }); }
  const paragraphs = lines.filter((line) => line.length).flatMap((line) => block(paragraph, line));
  const table = homeless ? (cell?.up?.up?.in ?? 0) : 0; if (work.text.has(table)) for (const at of belowTable(work.text, table)) if (put(at, paragraphs)) return { rescued: { block: idOf(paragraphs[0]!.node), words, again: false } };
  for (let level: Spot | null = spot.inline ? spot.up : spot; level; level = level.up) {
    const at = amongBlocks(level, work.text, op.next); if (put(at, paragraphs) || (item && put(at, block(item, paragraphs)))) return { rescued: { block: idOf(paragraphs[0]!.node), words, again: false } };
  }
  return { words };
}

/** A lift, a Tab or an undo makes a part of a list again, as its writer knew it. Where others gave that list another type since, the part is of the new type. */
function listsOfNow(slice: Slice, took: readonly number[], now: Text): Slice {
  const isList = (node: PmNode) => node.type.name === "bullet_list" || node.type.name === "ordered_list", lists = took.filter((id) => now.has(id)).flatMap((id) => { const node = isInline(now.doc, now.find(id)) ? null : now.doc.nodeAt(now.find(id)); return node && isList(node) ? [node] : []; }), types = new Set(lists.map(({ type }) => type));
  const tokens = tokensOf(slice); if (!tokens.some(({ node }) => isList(node))) return slice;
  // Where the edit took no list out yet, the one that it parts has the same id.
  const byId = new Map<string, PmNode>(); now.doc.descendants((node) => { if (isList(node) && node.attrs.blockId) byId.set(node.attrs.blockId as string, node); return !node.isTextblock; });
  const origin = (node: PmNode) => byId.get(node.attrs.blockId as string) ?? (types.size === 1 ? lists[0] : undefined), is = tokens.map((token) => { const list = isList(token.node) ? origin(token.node) : undefined; return list && list.type !== token.node.type ? { ...token, node: list.type.create({ ...list.attrs, blockId: token.node.attrs.blockId }) } : token; });
  return is.some((token, i) => token !== tokens[i]) ? sliceOf(is) : slice;
}
function around(edit: Op & { do: "around" }, now: Text, tools: Tools): Carried {
  const op = { ...edit, slice: listsOfNow(edit.slice, [...edit.tookBefore, ...edit.tookAfter, ...edit.out], now) };
  const made = [...op.madeBefore, ...op.madeAfter], took = [...op.tookBefore, ...op.tookAfter], tokens: Named[] = tokensOf(op.slice).map((token, i) => ({ ...token, id: made[i]! })), newLetters = tokens.filter(isLetter);
  const kept = (t: Text) => !now.ids.some((id, at) => !t.has(id) && !op.letters.includes(id) && isInline(now.doc, at)) && newLetters.every(({ id }) => t.has(id)) && op.letters.every((id) => !t.has(id) || made.includes(id));
  const there = (t: Text) => op.gap.some((id) => t.has(id)) && units(op, t).every((id) => { const up = ancestors(t, t.find(id)); return op.out.every((w) => !up.includes(w)) && op.into.every((w) => up.includes(w)); });
  // The blocks can be where the writer put them while another block that the writer closed still stands, as an item that was split off.
  const left = (t: Text): { why?: Why } => (took.some((id) => !made.includes(id) && !op.out.includes(id) && t.has(id) && !isInline(t.doc, t.find(id)) && t.doc.nodeAt(t.find(id))) ? { why: "between" } : {});
  const same = unchanged(op, now, tools); if (same) return { ...same, ...left(same.text) };
  const gap = op.gap.filter((id) => now.has(id) && !isInline(now.doc, now.find(id))), blocks = took.filter((id) => !op.letters.includes(id) && !made.includes(id));
  if (gap.length && !newLetters.length && !op.letters.length) {
    if (there(now)) { const [was, is] = op.levels, d = ancestors(now, now.find(gap[0]!)).length - was; return { done: [], text: now, ...(was === is || Math.sign(d) === Math.sign(is - was) ? left(now) : { why: "changed" }) }; }
    for (const way of [lift, wrap, bring]) { const work = new Work(now, tools, op.next); way(op, gap, work, tokens); if (work.done.length && there(work.text) && kept(work.text)) return { done: work.done, text: work.text, ...left(work.text) }; }
  }
  // A deletion up to a line whose rest went to the line before: the same deletion again, as the editor makes it on this text.
  if (!gap.length && !newLetters.length && op.spot.inline) {
    const ends = places(op.tookBefore, now).sort((a, b) => a - b), rest = op.gap.find((id) => now.has(id)), from = ends[0] ?? -1, to = rest === undefined ? (ends.at(-1) ?? -1) + 1 : now.find(rest);
    if (from >= 0 && to > from && now.ids.slice(from, to).every((id, i) => took.includes(id) || !isInline(now.doc, from + i))) {
      const work = new Work(now, tools, op.next), tr = new Transform(now.doc).delete(from, to);
      // The blocks that this opens or closes are the same ones as in the writer's text, where they are of the same kinds.
      const kind = (token: Token) => `${token.kind} ${token.node.type.name}`, free = tokens.slice(), names = (step: Step) => (step instanceof ReplaceStep || step instanceof ReplaceAroundStep ? tokensOf(step.slice).map((token) => { const i = free.findIndex((one) => kind(one) === kind(token)); return i < 0 ? tools.name() : free.splice(0, i + 1).at(-1)!.id; }) : undefined);
      if (tr.steps.every((step) => work.step(step, names(step))) && kept(work.text) && joined(work.text, op.spot.before, op.gap, blocks)) return { done: work.done, text: work.text, ...left(work.text) };
    }
  }
  // Whole blocks that the writer took away go, also where the rest of the edit has no place.
  if (!newLetters.length && op.letters.length) {
    const work = new Work(now, tools, op.next); for (const [from, to] of runsOf(places(took.filter((id) => !made.includes(id)), now)).reverse()) cutParts(work, from, to);
    if (work.done.length && op.letters.every((id) => !work.text.has(id))) return { done: work.done, text: work.text, ...(joined(work.text, op.spot.before, op.gap, blocks) ? left(work.text) : { why: "between" }) };
  }
  const about = [...op.gap, ...op.words], why: Why = !about.length || about.some((id) => now.has(id)) ? "between" : "gone"; if (!newLetters.length && !op.letters.length) return { done: [], text: now, why };
  const letters = replace({ do: "replace", next: op.next, took: op.letters, made: newLetters.map(({ id }) => id), slice: sliceOf(newLetters), spot: op.spot, letters: op.letters, edge: op.edge }, now, tools);
  return { ...letters, ...(letters.why || took.length + made.length === op.letters.length + newLetters.length || (!made.length && joined(letters.text, op.spot.before, op.gap, blocks)) ? {} : { why }) };
}
type Way = (op: Op & { do: "around" }, gap: number[], work: Work, tokens: Named[]) => void;
/** The blocks that the edit had between its two parts, and what others split off from them since: the block that now has the end of the last one, and new ones in between that are still in what the writer took away. */
function units(op: Op & { do: "around" }, t: Text): number[] {
  const out = op.gap.filter((id) => t.has(id)), $end = t.has(op.end) && !isInline(t.doc, t.find(op.end)) ? t.doc.resolve(t.find(op.end)) : null, last = $end?.depth ? t.ids[$end.before()]! : undefined;
  if (last !== undefined && out.length && !out.includes(last) && $end!.parent.type === t.doc.nodeAt(t.find(out.at(-1)!))!.type) out.push(last);
  if (out.length > 1 && op.out.length) {
    const kinds = new Set(out.map((id) => t.doc.nodeAt(t.find(id))!.type));
    t.doc.nodesBetween(t.find(out[0]!), Math.max(...out.map((id) => t.find(id))), (node, pos) => { const id = t.ids[pos]!; if (out.includes(id)) return false; if (id < op.next || !kinds.has(node.type) || !ancestors(t, pos).some((up) => op.out.includes(up))) return true; out.push(id); return false; });
  }
  return out;
}
/** The blocks leave the ones around them, as far as their writer took them out. */
const lift: Way = (op, _gap, work) => {
  if (op.into.length || !op.out.length) return;
  for (let n = 0; n < 20; n++) {
    const t = work.text, all = units(op, t).sort((a, b) => t.find(a) - t.find(b)), first = all.find((id) => ancestors(t, t.find(id)).some((up) => op.out.includes(up))); if (first === undefined) return;
    const $from = t.doc.resolve(t.find(first)), $to = all.map((id) => t.doc.resolve(t.find(id))).filter((one) => one.sameParent($from)).at(-1)!, range = new NodeRange($from, t.doc.resolve($to.pos + $to.nodeAfter!.nodeSize), $from.depth), target = liftTarget(range); if (target === null) return;
    const tr = new Transform(t.doc); try { tr.lift(range, target); } catch { return; }
    for (const step of tr.steps) if (!work.step(step)) return;
  }
};
/** The blocks get new ones around them, as far as they still stand side by side. */
const wrap: Way = (op, gap, work, tokens) => {
  if (op.out.length || op.into.some((id) => work.text.has(id)) || op.tookBefore.length || op.tookAfter.length) return;
  const [from, to] = runOf(gap, op.end, work.text, op.next)!;
  work.step(new ReplaceAroundStep(from, to, from, to, op.slice, op.insert, op.structure), tokens.map(({ id }) => id));
};
/** The blocks go into one that was there already, as with Tab or with Backspace behind a list. */
const bring: Way = (op, gap, work) => {
  if (op.place.in !== 0 && !work.text.has(op.place.in)) return;
  const [from, to] = runOf(gap, op.end, work.text, op.next)!; work.step(new MoveStep(from, to, amongBlocks(op.place, work.text, op.next, new Set(work.text.ids.slice(from, to)))), []);
};

const isCell = (node: PmNode) => node.type.name === "table_cell" || node.type.name === "table_header";
/** Cells that the editor added to make a table whole. Somebody else's can stand there already, and then the row needs no more. */
function fills(op: Op & { do: "replace" }, now: Text): boolean {
  let cells = op.slice.size > 0 && !op.slice.openStart && !op.slice.openEnd && !op.took.length; op.slice.content.forEach((node) => { cells &&= isCell(node); }); if (!cells) return false;
  const row = now.has(op.spot.in) ? now.doc.resolve(now.find(op.spot.in)) : null, table = row?.parent; return table?.type.name === "table" && row!.nodeAfter!.childCount >= Math.max(...table.children.map((one) => one.childCount));
}
/** Two edits of two writers can leave a table that neither of them made: without a header row, without a row below it, or with rows of different lengths. Nothing that stands in it goes. */
function mendTables(work: Work): number[] {
  const made: number[] = [], tables: number[] = []; work.text.doc.descendants((node, pos) => { if (node.type.name === "table") tables.push(work.text.ids[pos]!); return !node.isTextblock; });
  for (const id of tables) {
    const at = () => work.text.find(id), table = () => work.text.doc.nodeAt(at())!, { table_header_row, table_row, table_header, table_cell, paragraph } = work.text.doc.type.schema.nodes, width = Math.max(0, ...table().children.map((row) => row.childCount));
    const put = (pos: number, node: PmNode) => { const names = tokensOf(new Slice(Fragment.from(node), 0, 0)).map(() => work.tools.name()); if (work.step(new ReplaceStep(pos, pos, new Slice(Fragment.from(node), 0, 0)), names)) made.push(...names); };
    if (!width) { work.cut(at(), at() + table().nodeSize); continue; }
    const first = table().firstChild!;
    if (first.type !== table_header_row) { const from = at() + 1, to = from + first.nodeSize; work.step(new ReplaceStep(from, to, new Slice(Fragment.from(table_header_row!.create(first.attrs, first.children.map((cell) => table_header!.create(cell.attrs, cell.content, cell.marks)), first.marks)), 0, 0)), work.text.ids.slice(from, to)); }
    const cell = (type: typeof table_cell, column: number) => type!.create({ alignment: table().firstChild!.maybeChild(column)?.attrs.alignment ?? "left" }, paragraph!.create());
    if (table().childCount === 1) put(at() + table().nodeSize - 1, table_row!.create(null, Array.from({ length: width }, (_, i) => cell(table_cell, i))));
    table().children.forEach((_, i) => { for (let n = table().child(i).childCount; n < width; n++) { let end = at() + 1; for (let j = 0; j <= i; j++) end += table().child(j).nodeSize; put(end - 1, cell(i ? table_cell : table_header, n)); } });
  }
  return made;
}
/** An item says itself of which kind its list is. Milkdown's list plugin turns a bullet list whose first item says "ordered" into an ordered one, with positions that can be wrong, so an item follows the list that it is in now. */
function mendItems(work: Work, tools: Tools): void {
  const wrong: number[] = []; work.text.doc.descendants((node, pos, parent) => { if (node.type.name === "list_item" && parent!.type.name === "bullet_list" && node.attrs.listType === "ordered") wrong.push(work.text.ids[pos]!); return !node.isTextblock; });
  for (const name of wrong) { const was = looks(work.text.doc.nodeAt(work.text.find(name))!), out = set({ do: "set", next: work.next, node: name, words: [], was, is: { ...was, attrs: { ...was.attrs, listType: "bullet", label: "•" } }, careful: true }, work.text, tools); work.done.push(...out.done); work.text = out.text; }
}
/** What a merge itself has to put right, for all pages once: tables that are not whole, and blocks without an id of their own. */
export function mend(edits: readonly { done: readonly Done[] }[], now: Text, tools: Tools): Carried {
  const work = new Work(now, tools, tools.name()); mendTables(work); mendItems(work, tools);
  const ids = mendIds([...edits, work], work.text, tools); return { done: [...work.done, ...ids.done], text: ids.text };
}
/** Ids for the blocks that these edits put in without one, or with one that stands in the text already, as where two writers press Enter at one place. */
export function mendIds(edits: readonly { done: readonly Done[] }[], now: Text, tools: Tools): Carried {
  const work = new Work(now, tools, tools.name()), count = new Map<string, number>(), made = new Set(edits.flatMap((edit) => edit.done.flatMap((one) => one.put.filter((id) => !one.took.includes(id)))));
  now.doc.descendants((node) => { const id = idOf(node); if (id) count.set(id, (count.get(id) ?? 0) + 1); return !node.isTextblock; });
  for (const name of made) {
    const at = work.text.find(name), node = at < 0 || isInline(work.text.doc, at) ? null : work.text.doc.nodeAt(at); if (!node || !("blockId" in node.attrs)) continue;
    const id = idOf(node); if (id && count.get(id)! < 2) continue; if (id) count.set(id, count.get(id)! - 1);
    const was = looks(node), out = set({ do: "set", next: work.next, node: name, words: [], was, is: { ...was, attrs: { ...was.attrs, blockId: tools.blockId?.() ?? null } }, careful: true }, work.text, tools); work.done.push(...out.done); work.text = out.text;
  }
  return { done: work.done, text: work.text };
}

/** The tokens that an edit itself puts in, in order. */
/** The same edit, with the type and the settings of these nodes for the blocks of these names that it makes. */
export function withLooks(op: Op, looks: ReadonlyMap<number, PmNode>): Op {
  if (op.do !== "replace" && op.do !== "around") return op; const made = madeBy(op);
  const tokens = tokensOf(op.slice).map((token, i) => { const is = looks.get(made[i]!); return !is || !is.type.compatibleContent(token.node.type) ? token : { ...token, node: is.type.create({ ...is.attrs, ...("blockId" in is.attrs ? { blockId: token.node.attrs.blockId ?? null } : {}) }) }; });
  return { ...op, slice: sliceOf(tokens) };
}
export const madeBy = (op: Op): readonly number[] => (op.do === "replace" ? op.made : op.do === "around" ? [...op.madeBefore, ...op.madeAfter] : []);
/** The names that say where an edit belongs. */
export function namesIn(op: Op): number[] {
  const of = (spot: Spot | null): number[] => (spot ? [...spot.before, ...spot.tails, ...spot.lasts, ...spot.after, ...spot.heads, spot.in, spot.end, ...of(spot.up)] : []);
  if (op.do === "replace") return [...op.took, ...op.made, ...op.edge, ...of(op.spot)];
  if (op.do === "around") return [...op.tookBefore, ...op.tookAfter, ...madeBy(op), ...op.gap, ...op.words, ...op.edge, ...of(op.place), ...of(op.spot)];
  if (op.do === "move") return [...op.blocks, op.end, ...op.over, ...of(op.spot)];
  if (op.do === "mark") return op.on;
  return op.do === "set" ? [op.node, ...op.words] : op.do === "become" ? op.sets.map(({ node }) => node) : [];
}
export function opToJSON(op: Op): unknown {
  const plain = op.do === "replace" || op.do === "around" ? { slice: op.slice.toJSON() } : op.do === "mark" ? { mark: op.mark.toJSON() } : op.do === "other" ? { step: op.step.toJSON() } : {};
  return { ...lists(op, runs), ...plain };
}
export function opFromJSON(schema: Schema, json: unknown): Op {
  const op = lists(json as Op, unrun);
  if (op.do === "replace" || op.do === "around") return { ...op, slice: Slice.fromJSON(schema, op.slice as never) };
  if (op.do === "mark") return { ...op, mark: schema.markFromJSON(op.mark as never) };
  return op.do === "other" ? { ...op, step: Step.fromJSON(schema, op.step as never) } : op;
}
const LISTS = new Set(["tails", "lasts", "heads", "took", "made", "letters", "again", "before", "after", "tookBefore", "tookAfter", "madeBefore", "madeAfter", "gap", "words", "out", "into", "on", "blocks", "over"]), SPOTS = new Set(["spot", "place", "up"]);
/** An edit, or a place in it, with each of its lists of names written in another way. */
const lists = <T extends object>(of: T, as: (ids: number[]) => number[]): T => Object.fromEntries(Object.entries(of).map(([key, value]) => [key, LISTS.has(key) && Array.isArray(value) ? as(value) : SPOTS.has(key) && value && typeof value === "object" ? lists(value as object, as) : value])) as T;
/** Names that follow one another, up or down, as their first one and how many: a line of a thousand letters is two numbers. */
export function runs(ids: readonly number[]): number[] {
  const out: number[] = [];
  for (const id of ids) { const n = out.at(-1), from = out.at(-2); if (n !== undefined && id === from! + n && n > 0) out[out.length - 1] = n + 1; else if (n !== undefined && n <= 1 && id === from! - Math.abs(n)) out[out.length - 1] = n === 1 ? -2 : n - 1; else out.push(id, 1); }
  return out;
}
export function unrun(pairs: readonly number[]): number[] {
  const out: number[] = []; for (let i = 0; i < pairs.length; i += 2) { const from = pairs[i]!, n = pairs[i + 1]!; for (let j = 0; j < Math.abs(n); j++) out.push(n > 0 ? from + j : from - j); } return out;
}
/** Where a caret or another place between tokens stands in another text that has the same names. */
export function placeIn(pos: number, from: Text, to: Text): number {
  const spot = spotAt(from, pos);
  return (spot.inline ? amongLetters(spot, to) : null) ?? amongBlocks(spot.inline ? spot.up! : spot, to, Number.POSITIVE_INFINITY);
}
