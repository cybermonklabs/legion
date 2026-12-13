import type { Node, Slice } from "@milkdown/kit/prose/model";
import type { EditorState, SelectionBookmark, Transaction } from "@milkdown/kit/prose/state";
import { Mapping, ReplaceStep, type Step, type StepMap } from "@milkdown/kit/prose/transform";
import { historyProviderPlugin } from "@milkdown/plugin-history";
import type { FactAt, RoleFact } from "./html-atom-facts";

// prosemirror-history 1.5.0 owns these objects. This adapter only reads them.
interface HistoryItem {
  readonly map: StepMap;
  readonly step?: Step;
  readonly selection?: SelectionBookmark;
}
interface Branch {
  readonly items: {
    readonly length: number;
    get(index: number): HistoryItem;
    forEach(visit: (item: HistoryItem, index: number) => void): void;
  };
  remapping(from: number, to: number): Mapping;
}
interface NativeHistory {
  readonly done: Branch;
  readonly undone: Branch;
}
interface SliceFact {
  readonly offset: number;
  readonly node: Node;
  readonly fact: RoleFact;
}
interface Link {
  readonly step: ReplaceStep;
  readonly facts: readonly SliceFact[];
}
export type HistoryFactLinks = ReadonlyMap<HistoryItem, Link>;

export type HistoryEventLinks<T> = ReadonlyMap<HistoryItem, ReadonlySet<T>>;

export function replayedHistoryEvents<T>(
  tr: Transaction,
  state: EditorState,
  links: HistoryEventLinks<T>
): ReadonlySet<T> {
  const key = historyProviderPlugin.key();
  const root = (tr.getMeta("appendedTransaction") ?? tr) as Transaction;
  const replay = key ? (root.getMeta(key) as { redo: boolean } | undefined) : undefined;
  const history = nativeHistory(state);
  const events = new Set<T>();
  if (!replay || !history) return events;
  const branch = replay.redo ? history.undone : history.done;
  for (let index = branch.items.length - 1; index >= 0; index--) {
    const item = branch.items.get(index);
    for (const event of links.get(item) ?? []) events.add(event);
    if (item.selection) break;
  }
  return events;
}

export function captureHistoryEvents<T>(
  tr: Transaction,
  before: EditorState,
  after: EditorState,
  events: ReadonlySet<T>,
  previous: HistoryEventLinks<T>
): HistoryEventLinks<T> {
  // Native history bounds events, not the items one event holds, so the scans below grow with
  // every adjacent edit inside its group delay; with no link to keep and no event to link they
  // could only answer an empty map.
  if (previous.size === 0 && events.size === 0) return previous;
  const oldHistory = nativeHistory(before);
  const history = nativeHistory(after);
  if (!oldHistory || !history) return new Map();
  const existing = new Set<HistoryItem>();
  const surviving = new Set<HistoryItem>();
  const kept = new Map<HistoryItem, ReadonlySet<T>>();
  for (const branch of [oldHistory.done, oldHistory.undone]) {
    branch.items.forEach((item) => {
      existing.add(item);
    });
  }
  const added: HistoryItem[] = [];
  for (const branch of [history.done, history.undone]) {
    branch.items.forEach((item) => {
      surviving.add(item);
      const linked = previous.get(item);
      if (linked) kept.set(item, linked);
      if (item.step && !existing.has(item)) added.push(item);
    });
  }
  if (!added.length) return kept;
  const key = historyProviderPlugin.key();
  const root = (tr.getMeta("appendedTransaction") ?? tr) as Transaction;
  const replay = key ? (root.getMeta(key) as { redo: boolean } | undefined) : undefined;
  const branch = replay?.redo ? oldHistory.done : replay ? oldHistory.undone : oldHistory.done;
  const last = branch.items.length ? branch.items.get(branch.items.length - 1) : undefined;
  let tail = last?.step && !surviving.has(last) ? last.step : undefined;
  const linked = new Set(events);
  if (last && tail) for (const event of previous.get(last) ?? []) linked.add(event);
  const preserve = before.plugins.some((plugin) => plugin.spec.historyPreserveItems);
  const pending: Step[] = [];
  for (let index = 0; index < tr.steps.length; index++) {
    let inverse = tr.steps[index]!.invert(tr.docs[index]!);
    const merged = !preserve && tail ? inverse.merge(tail) : null;
    if (merged) {
      inverse = merged;
      if (index) pending.pop();
    }
    pending.push(inverse);
    tail = preserve ? undefined : inverse;
  }
  for (const item of added) {
    const matches = pending.filter(
      (step) =>
        item.step?.constructor === step.constructor &&
        JSON.stringify(item.step.toJSON()) === JSON.stringify(step.toJSON())
    );
    if (matches.length === 1 && linked.size) kept.set(item, linked);
  }
  return kept;
}

function nativeHistory(state: EditorState): NativeHistory | undefined {
  return historyProviderPlugin.key()?.getState(state) as NativeHistory | undefined;
}

function sameStep(a: Step, b: Step): boolean {
  return (
    a instanceof ReplaceStep &&
    b instanceof ReplaceStep &&
    a.from === b.from &&
    a.to === b.to &&
    a.slice.eq(b.slice)
  );
}

function guardedFacts(slice: Slice, facts: readonly SliceFact[]): readonly SliceFact[] {
  return facts.filter(
    ({ offset, node }) =>
      offset >= 0 && offset + node.nodeSize <= slice.content.size && nodeAt(slice, offset)?.eq(node)
  );
}

function nodeAt(slice: Slice, offset: number): Node | null {
  let found: Node | null = null;
  slice.content.nodesBetween(offset, offset + 1, (node, pos) => {
    if (pos === offset) found = node;
    return pos !== offset;
  });
  return found;
}

export function restoredHistoryFacts(
  tr: Transaction,
  state: EditorState,
  links: HistoryFactLinks
): ReadonlyMap<number, readonly { pos: number; fact: RoleFact; node: Node }[]> {
  const key = historyProviderPlugin.key();
  const replay = key ? (tr.getMeta(key) as { redo: boolean } | undefined) : undefined;
  const history = nativeHistory(state);
  const restored = new Map<number, readonly { pos: number; fact: RoleFact; node: Node }[]>();
  if (!replay || !history) return restored;
  const branch = replay.redo ? history.undone : history.done;
  let first = branch.items.length;
  while (first > 0 && !branch.items.get(--first).selection) {}
  const used = new Set<number>();
  for (let index = branch.items.length - 1; index >= first; index--) {
    const item = branch.items.get(index);
    const link = links.get(item);
    if (!link || item.step !== link.step) continue;
    const candidates: number[] = [];
    for (let step = 0; step < tr.steps.length; step++) {
      if (used.has(step)) continue;
      const mapping = new Mapping();
      mapping.appendMapping(branch.remapping(index + 1, branch.items.length));
      // appendMapping ignores a Mapping view's from/to bounds in the pinned transform.
      for (let prior = 0; prior < step; prior++) mapping.appendMap(tr.mapping.maps[prior]!);
      const mapped = item.step.map(mapping);
      if (mapped && sameStep(mapped, tr.steps[step]!)) candidates.push(step);
    }
    if (candidates.length !== 1) continue;
    const step = candidates[0]!;
    const actual = tr.steps[step] as ReplaceStep;
    used.add(step);
    restored.set(
      step,
      guardedFacts(actual.slice, link.facts).map(({ offset, fact, node }) => ({
        pos: actual.from + offset - actual.slice.openStart,
        fact,
        node,
      }))
    );
  }
  return restored;
}

function mergeLinks(newer: Link, older: Link): Link | undefined {
  const step = newer.step.merge(older.step);
  if (!(step instanceof ReplaceStep)) return;
  let before = newer.facts;
  let after = older.facts;
  if (
    newer.step.from + newer.step.slice.size === older.step.from &&
    !newer.step.slice.openEnd &&
    !older.step.slice.openStart
  ) {
    after = after.map((fact) => ({ ...fact, offset: fact.offset + newer.step.slice.content.size }));
  } else if (
    older.step.to === newer.step.from &&
    !newer.step.slice.openStart &&
    !older.step.slice.openEnd
  ) {
    before = before.map((fact) => ({
      ...fact,
      offset: fact.offset + older.step.slice.content.size,
    }));
  } else return;
  return { step, facts: guardedFacts(step.slice, [...before, ...after]) };
}

export function captureHistoryFacts(
  tr: Transaction,
  before: EditorState,
  after: EditorState,
  snapshots: readonly (readonly FactAt[])[],
  previous: HistoryFactLinks
): HistoryFactLinks {
  // No link to keep and no fact before any step: the scans below could only answer an empty map
  // (`captureHistoryEvents` says what they cost).
  if (previous.size === 0 && snapshots.every((facts) => facts.length === 0)) return previous;
  const oldHistory = nativeHistory(before);
  const history = nativeHistory(after);
  if (!history || !oldHistory) return new Map();
  const kept = new Map<HistoryItem, Link>();
  const existing = new Set<HistoryItem>();
  for (const branch of [oldHistory.done, oldHistory.undone]) {
    branch.items.forEach((item) => {
      existing.add(item);
    });
  }
  const added: HistoryItem[] = [];
  const surviving = new Set<HistoryItem>();
  for (const branch of [history.done, history.undone]) {
    branch.items.forEach((item) => {
      surviving.add(item);
      const link = previous.get(item);
      if (link) kept.set(item, link);
      if (item.step && !existing.has(item)) added.push(item);
    });
  }
  if (added.length === 0) return kept;
  const pending: Link[] = [];
  const key = historyProviderPlugin.key();
  const root = (tr.getMeta("appendedTransaction") ?? tr) as Transaction;
  const replay = key ? (root.getMeta(key) as { redo: boolean } | undefined) : undefined;
  const targetBefore = replay?.redo
    ? oldHistory.done
    : replay
      ? oldHistory.undone
      : oldHistory.done;
  const last = targetBefore.items.length
    ? targetBefore.items.get(targetBefore.items.length - 1)
    : undefined;
  // A native event boundary keeps its preceding item instead of merging it.
  let tail =
    last?.step instanceof ReplaceStep && !surviving.has(last)
      ? (previous.get(last) ?? { step: last.step, facts: [] })
      : undefined;
  const preserveItems = before.plugins.some((plugin) => plugin.spec.historyPreserveItems);
  for (let index = 0; index < tr.steps.length; index++) {
    const inverse = tr.steps[index]!.invert(tr.docs[index]!);
    if (!(inverse instanceof ReplaceStep)) {
      tail = undefined;
      continue;
    }
    const source = tr.docs[index]!;
    const facts = (snapshots[index] ?? [])
      .filter(({ pos }) => pos >= inverse.from && pos < inverse.from + inverse.slice.size)
      .map(({ pos, fact }) => ({
        offset: pos - inverse.from + inverse.slice.openStart,
        fact,
        node: source.nodeAt(pos)!,
      }));
    let link: Link = { step: inverse, facts: guardedFacts(inverse.slice, facts) };
    const merged = !preserveItems && tail ? mergeLinks(link, tail) : undefined;
    if (merged) {
      link = merged;
      if (index > 0) pending.pop();
    }
    pending.push(link);
    tail = preserveItems ? undefined : link;
  }
  for (const item of added) {
    const candidates = pending.filter((link) => item.step && sameStep(link.step, item.step));
    if (candidates.length !== 1 || !(item.step instanceof ReplaceStep)) continue;
    const link = candidates[0]!;
    if (link.facts.length)
      kept.set(item, { step: item.step, facts: guardedFacts(item.step.slice, link.facts) });
  }
  return kept;
}
