import {
  DOMParser,
  type Fragment,
  type Node,
  type ParseOptions,
  type Slice,
} from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import { ReplaceAroundStep, ReplaceStep } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { ySyncPluginKey, yUndoPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import {
  captureHistoryFacts,
  type HistoryFactLinks,
  restoredHistoryFacts,
} from "./history-fact-links";
import {
  classifyHtmlOccurrence,
  type HtmlReadingContext,
  readHtmlOccurrences,
} from "./html-flow-reading";
import type { ProsemirrorMapping } from "./progressive-build";
import { observeSharedHistoryItems } from "./shared-history-items";
import { observeSyncView } from "./sync-view-hooks";

export type { HtmlReadingContext } from "./html-flow-reading";
export type RoleFact = { role: "flow" | "inline"; token: object };
export type FactAt = { pos: number; fact: RoleFact };
export type Seed = { node: Node; fact: RoleFact | null };
interface CapturedAtom extends Seed {
  offset: number;
}
interface StepRange {
  step: number;
  from: number;
  to: number;
}
interface DetachedRange {
  token: object;
}
export interface AtomTransfer {
  source: StepRange | DetachedRange;
  destination: StepRange | DetachedRange;
  copy?: boolean;
}
interface IncomingAtoms {
  /** The source slice is read before fitting; step names its fitted destination's post-step epoch. */
  step: number;
  source: Slice;
  roles: readonly Seed[];
  keepTokens?: boolean;
}
export interface AtomFactsState {
  facts: readonly FactAt[];
  readonly detached: ReadonlyMap<object, readonly CapturedAtom[]>;
  readonly history: HistoryFactLinks;
  removed: readonly { node: Node; fact: RoleFact }[];
  readonly remote: boolean;
}

export const htmlAtomFactsKey = new PluginKey<AtomFactsState>("html-atom-facts");
export const atomTransfersKey = new PluginKey<readonly AtomTransfer[]>("html-atom-transfers");
export const incomingAtomsKey = new PluginKey<readonly IncomingAtoms[]>("incoming-html-atoms");
const parsedSources = new WeakMap<Node, readonly Seed[]>();
const parsedLeaves = new WeakMap<Node, { source: object; pos: number; seed: Seed }>();
const sliceSources = new WeakMap<Slice, readonly Seed[]>();
const tombstonesKey = Symbol("html-occurrence-tombstones");
const roleSeedsKey = new PluginKey<readonly FactAt[]>("html-role-seeds");
type Tombstone = { element: Y.XmlElement; node: Node; fact: RoleFact };

export function factAt(state: EditorState, atomPos: number): RoleFact | undefined {
  const facts = htmlAtomFactsKey.getState(state)?.facts;
  if (!facts) return;
  let low = 0;
  let high = facts.length;
  while (low < high) {
    const middle = (low + high) >>> 1;
    if (facts[middle]!.pos < atomPos) low = middle + 1;
    else high = middle;
  }
  return facts[low]?.pos === atomPos ? facts[low]!.fact : undefined;
}

export function roleAt(state: EditorState, atomPos: number): "flow" | "inline" | "unknown" {
  return factAt(state, atomPos)?.role ?? "unknown";
}

export function seedHtmlRole(
  tr: Transaction,
  atomPos: number,
  role: RoleFact["role"]
): Transaction {
  if (tr.before.nodeAt(atomPos)?.type.name !== "html") return tr;
  return tr.setMeta(roleSeedsKey, [
    ...(tr.getMeta(roleSeedsKey) ?? []),
    { pos: atomPos, fact: { role, token: {} } },
  ]);
}

export function recordAtomTransfer(tr: Transaction, transfer: AtomTransfer): Transaction {
  return tr.setMeta(atomTransfersKey, [...(tr.getMeta(atomTransfersKey) ?? []), transfer]);
}

function htmlAtoms(fragment: Fragment): { node: Node; pos: number }[] {
  const atoms: { node: Node; pos: number }[] = [];
  fragment.descendants((node, pos) => {
    if (node.type.name === "html") atoms.push({ node, pos });
  });
  return atoms;
}

export function recordParsedHtml(doc: Node, source: string, context: HtmlReadingContext): Node {
  const atoms = htmlAtoms(doc.content);
  if (atoms.length === 0) return doc;
  const occurrences = readHtmlOccurrences(source, context);
  const sourceRecord = {};
  const roles: Seed[] = [];
  for (let index = 0; index < atoms.length; index++) {
    const atom = atoms[index]!;
    const occurrence = occurrences[index];
    const role =
      occurrence?.pos === atom.pos && occurrence.atom.attrs.value === atom.node.attrs.value
        ? occurrence.role
        : "unknown";
    roles.push({
      node: atom.node,
      fact: role === "flow" || role === "inline" ? { role, token: {} } : null,
    });
    parsedLeaves.set(atom.node, {
      source: sourceRecord,
      pos: atom.pos,
      seed: roles[roles.length - 1]!,
    });
  }
  parsedSources.set(doc, roles);
  return doc;
}

export function parsedHtmlSeeds(doc: Node, from = 0, to = doc.content.size): readonly Seed[] {
  const seeds = parsedSources.get(doc);
  if (!seeds)
    return htmlAtoms(doc.content)
      .filter(({ pos }) => pos >= from && pos < to)
      .map(({ node }) => ({ node, fact: null }));
  return seeds.filter(({ node }) => {
    const pos = parsedLeaves.get(node)?.pos;
    return pos !== undefined && pos >= from && pos < to;
  });
}

export function recordHtmlSlice(slice: Slice, roles: readonly Seed[]): Slice {
  sliceSources.set(slice, roles);
  return slice;
}

export function htmlSliceSeeds(slice: Slice): readonly Seed[] {
  return (
    sliceSources.get(slice) ?? htmlAtoms(slice.content).map(({ node }) => ({ node, fact: null }))
  );
}

export function classifyHtmlSlice(slice: Slice, context: HtmlReadingContext): Slice {
  if (sliceSources.has(slice)) return slice;
  const inline = slice.content.firstChild?.isInline === true;
  const content = inline
    ? context.schema.nodes.paragraph!.create(null, slice.content)
    : slice.content;
  const doc = context.schema.topNodeType.createAndFill(null, content);
  const roles: Seed[] = [];
  slice.content.descendants((node, pos) => {
    if (node.type.name !== "html") return;
    let fact: RoleFact | null = null;
    if (doc) {
      const $pos = doc.resolve(pos + (inline ? 1 : 0));
      const role =
        $pos.parent.type.name !== "paragraph" || $pos.parent.childCount !== 1
          ? "inline"
          : classifyHtmlOccurrence(doc, $pos.before(), { context, role: "unknown" }).role;
      if (role === "flow" || role === "inline") fact = { role, token: {} };
    }
    roles.push({ node, fact });
  });
  return recordHtmlSlice(slice, roles);
}

export function recordIncomingHtml(
  tr: Transaction,
  source: Slice,
  roles: readonly Seed[],
  insert: (tr: Transaction) => void
): Transaction {
  const step = tr.steps.length;
  // Keep the source witness before the fitter can add, open or discard wrappers.
  tr.setMeta(incomingAtomsKey, [...(tr.getMeta(incomingAtomsKey) ?? []), { step, source, roles }]);
  insert(tr);
  return tr;
}

export function seedParsedHtml(tr: Transaction, sourceDoc: Node): Transaction {
  const source = sourceDoc.slice(0, sourceDoc.content.size);
  const roles = parsedHtmlSeeds(sourceDoc);
  const steps = tr.steps
    .map((step, index) => ({ step, index }))
    .filter(({ step }) => step instanceof ReplaceStep && step.slice.content.size > 0);
  if (steps.length !== 1) return tr;
  const { step, index } = steps[0]!;
  if (!(step instanceof ReplaceStep)) return tr;
  return tr.setMeta(incomingAtomsKey, [
    ...(tr.getMeta(incomingAtomsKey) ?? []),
    { step: index, source, roles },
  ]);
}

export function withParsedHtmlInsertion<T>(
  view: EditorView,
  range: { from: number; to: number } | undefined,
  run: () => T
): T {
  const dispatch = view.dispatch;
  view.dispatch = (tr) => {
    for (let index = 0; index < tr.steps.length; index++) {
      const step = tr.steps[index];
      if (!(step instanceof ReplaceStep) || step.slice.content.size === 0) continue;
      const roles = htmlAtoms(step.slice.content).map(
        ({ node }) => parsedLeaves.get(node)?.seed ?? { node, fact: null }
      );
      if (roles.some(({ fact }) => fact)) {
        tr.setMeta(incomingAtomsKey, [
          ...(tr.getMeta(incomingAtomsKey) ?? []),
          { step: index, source: step.slice, roles },
        ]);
      }
      if (!range) continue;
      const mappedFrom = tr.mapping.slice(0, index).mapResult(range.from, -1);
      const mappedTo = tr.mapping.slice(0, index).mapResult(range.to, 1);
      if (mappedFrom.deletedAfter || mappedTo.deletedBefore) continue;
      // This producer copies the untouched prefix and suffix around its suggestion range.
      const from = Math.max(step.from, mappedFrom.pos);
      const to = Math.min(step.to, mappedTo.pos);
      if (step.from < from)
        recordAtomTransfer(tr, {
          source: { step: index, from: step.from, to: from },
          destination: { step: index, from: step.from, to: from },
        });
      if (to < step.to) {
        const end = step.from + step.slice.size;
        recordAtomTransfer(tr, {
          source: { step: index, from: to, to: step.to },
          destination: { step: index, from: end - (step.to - to), to: end },
        });
      }
    }
    dispatch(tr);
  };
  try {
    return run();
  } finally {
    view.dispatch = dispatch;
  }
}

function fittedFacts(
  record: IncomingAtoms,
  step: ReplaceStep
): { pos: number; node: Node; fact: RoleFact }[] {
  const source = htmlAtoms(record.source.content);
  const fitted = htmlAtoms(step.slice.content);
  if (source.length !== record.roles.length || fitted.length !== source.length) return [];
  // Native fitting preserves source order. Identity and size only guard that explicit producer relation.
  if (
    source.some(
      ({ node }, index) => node !== record.roles[index]!.node || fitted[index]!.node !== node
    )
  )
    return [];
  return fitted.flatMap(({ node, pos }, index) => {
    const fact = record.roles[index]!.fact;
    return fact
      ? [
          {
            pos: step.from + pos - step.slice.openStart,
            node,
            fact: record.keepTokens ? fact : { role: fact.role, token: {} },
          },
        ]
      : [];
  });
}

function recordNativeAtomTransfer(tr: Transaction, step: number, from: number, to: number): void {
  const source = tr.docs[step]!.nodeAt(from);
  const doc = step + 1 < tr.steps.length ? tr.docs[step + 1]! : tr.doc;
  const destination = doc.nodeAt(to);
  if (
    source?.type.name !== "html" ||
    destination?.type !== source.type ||
    destination.attrs.value !== source.attrs.value
  )
    return;
  const explicit = (tr.getMeta(atomTransfersKey) ?? []) as readonly AtomTransfer[];
  if (
    explicit.some(
      ({ destination: at }) => "step" in at && at.step === step && at.from <= to && to < at.to
    )
  )
    return;
  recordAtomTransfer(tr, {
    source: { step, from, to: from + source.nodeSize },
    destination: { step, from: to, to: to + source.nodeSize },
  });
}

function applyFacts(
  tr: Transaction,
  previous: AtomFactsState,
  before: EditorState,
  after: EditorState
): AtomFactsState {
  const seeds = (tr.getMeta(roleSeedsKey) ?? []) as readonly FactAt[];
  if (!tr.docChanged && seeds.length === 0) return previous;
  const transfers = (tr.getMeta(atomTransfersKey) ?? []) as readonly AtomTransfer[];
  const incoming = (tr.getMeta(incomingAtomsKey) ?? []) as readonly IncomingAtoms[];
  const detached = new Map(previous.detached);
  const captured = new Map<AtomTransfer, readonly CapturedAtom[]>();
  const restore = restoredHistoryFacts(tr, before, previous.history);
  const snapshots: (readonly FactAt[])[] = [];
  const removed = [...previous.removed];
  let facts = previous.facts;
  if (seeds.length) {
    const established = new Map(facts.map(({ pos, fact }) => [pos, fact]));
    for (const { pos, fact } of seeds) if (!established.has(pos)) established.set(pos, fact);
    facts = [...established].map(([pos, fact]) => ({ pos, fact })).sort((a, b) => a.pos - b.pos);
  }
  for (let step = 0; step < tr.steps.length; step++) {
    const doc = tr.docs[step]!;
    snapshots.push(facts);
    for (const transfer of transfers) {
      if (!("step" in transfer.source) || transfer.source.step !== step) continue;
      const { from, to } = transfer.source;
      captured.set(
        transfer,
        facts
          .filter(({ pos }) => pos >= from && pos < to)
          .map(({ pos, fact }) => ({
            offset: pos - from,
            node: doc.nodeAt(pos)!,
            fact,
          }))
      );
    }
    const mapped: FactAt[] = [];
    const next = step + 1 < tr.steps.length ? tr.docs[step + 1]! : tr.doc;
    for (const { pos, fact } of facts) {
      const result = tr.mapping.maps[step]!.mapResult(pos, 1);
      const node = doc.nodeAt(pos);
      const current = next.nodeAt(result.pos);
      if (
        !result.deletedAfter &&
        node?.type.name === "html" &&
        current?.type === node.type &&
        current.attrs.value === node.attrs.value
      ) {
        mapped.push({ pos: result.pos, fact });
      } else if (node?.type.name === "html") removed.push({ node, fact });
    }
    const seeds = [...(restore.get(step) ?? [])];
    for (const transfer of transfers) {
      if (
        "token" in transfer.destination &&
        "step" in transfer.source &&
        transfer.source.step === step
      ) {
        detached.set(transfer.destination.token, captured.get(transfer) ?? []);
      }
      if (!("step" in transfer.destination) || transfer.destination.step !== step) continue;
      const source =
        "token" in transfer.source ? detached.get(transfer.source.token) : captured.get(transfer);
      if (!source) continue;
      for (const { offset, node, fact } of source) {
        if (!fact) continue;
        const pos = transfer.destination.from + offset;
        if (pos + node.nodeSize > transfer.destination.to) continue;
        seeds.push({ pos, node, fact: transfer.copy ? { role: fact.role, token: {} } : fact });
      }
      if ("token" in transfer.source) detached.delete(transfer.source.token);
    }
    const native = tr.steps[step];
    if (native instanceof ReplaceStep) {
      for (const record of incoming)
        if (record.step === step) seeds.push(...fittedFacts(record, native));
    }
    for (const { pos, node, fact } of seeds) {
      const current = next.nodeAt(pos);
      if (current?.type !== node.type || current.attrs.value !== node.attrs.value) continue;
      const existing = mapped.findIndex((entry) => entry.pos === pos);
      if (existing >= 0) mapped.splice(existing, 1);
      mapped.push({ pos, fact });
    }
    facts = mapped.sort((a, b) => a.pos - b.pos);
  }
  return {
    facts,
    detached,
    removed,
    history: captureHistoryFacts(tr, before, after, snapshots, previous.history),
    remote: tr.getMeta(ySyncPluginKey)?.isChangeOrigin === true,
  };
}

function mappedOccurrences(
  doc: Node,
  mapping: ProsemirrorMapping,
  fragment: Y.XmlFragment
): Map<number, Y.XmlElement> {
  const found = new Map<number, Y.XmlElement>();
  const walk = (parent: Y.XmlFragment, start: number) => {
    let offset = 0;
    for (const child of parent.toArray()) {
      if (child instanceof Y.XmlText) {
        offset += child.length;
        continue;
      }
      const mapped = mapping.get(child);
      if (!mapped) return;
      const nodes = Array.isArray(mapped) ? mapped : [mapped];
      for (const current of nodes) {
        const pos = start + offset;
        // Walking the containing occurrence disambiguates a PM object reused at several positions.
        if (doc.nodeAt(pos) !== current) return;
        if (child instanceof Y.XmlElement && !Array.isArray(mapped)) {
          if (current.type.name === "html") found.set(pos, child);
          else if (!current.isLeaf) walk(child, pos + 1);
        }
        offset += current.nodeSize;
      }
    }
  };
  walk(fragment, 0);
  return found;
}

export function createHtmlAtomFactsPlugin(context: HtmlReadingContext): Plugin<AtomFactsState> {
  const elements = new WeakMap<RoleFact, Y.XmlElement>();
  const byElement = new WeakMap<Y.XmlElement, { node: Node; fact: RoleFact }>();
  const seenElements = new WeakSet<Y.XmlElement>();
  const pending = new Map<Y.XmlElement, Tombstone>();
  const domSources = new WeakMap<Node, { doc: Node; pos: number; fact: RoleFact }>();
  let drop: { doc: Node; slice: Slice; roles: readonly Seed[]; move: boolean } | undefined;
  let view: EditorView | undefined;
  let observedDoc: Y.Doc | undefined;
  let sessionDoc: Y.Doc | undefined;
  const beforeObservers = (transaction: Y.Transaction) => {
    if (!view) return;
    const state = htmlAtomFactsKey.getState(view.state);
    for (const { fact, node } of [
      ...(state?.facts.map(({ pos, fact }) => ({ fact, node: view!.state.doc.nodeAt(pos)! })) ??
        []),
      ...(state?.removed ?? []),
    ]) {
      const element = elements.get(fact);
      if (element?._item && Y.isDeleted(transaction.deleteSet, element._item.id))
        pending.set(element, { element, node, fact });
    }
    const manager = yUndoPluginKey.getState(view.state)?.undoManager as Y.UndoManager | undefined;
    if (transaction.origin !== manager || !manager?.currStackItem) return;
    const tombstones = manager.currStackItem.meta.get(tombstonesKey) as
      | readonly Tombstone[]
      | undefined;
    for (const tombstone of tombstones ?? []) {
      let item = tombstone.element._item;
      while (item?.redone) {
        const redone = Y.getItem(transaction.doc.store, item.redone);
        if (!(redone instanceof Y.Item)) {
          item = null;
          break;
        }
        item = redone;
      }
      if (item?.deleted || !(item?.content instanceof Y.ContentType)) continue;
      const element = item.content.type;
      if (
        element instanceof Y.XmlElement &&
        element.nodeName === "html" &&
        element.getAttribute("value") === tombstone.node.attrs.value
      ) {
        byElement.set(element, { node: tombstone.node, fact: tombstone.fact });
        elements.set(tombstone.fact, element);
      }
    }
  };
  const cleaned = () => {
    pending.clear();
  };
  const detachDocument = () => {
    observedDoc?.off("beforeObserverCalls", beforeObservers);
    observedDoc?.off("afterTransactionCleanup", cleaned);
    observedDoc = undefined;
    pending.clear();
  };
  const observeDocument = (doc: Y.Doc): void => {
    sessionDoc = doc;
    if (observedDoc === doc) return;
    detachDocument();
    observedDoc = doc;
    doc.on("beforeObserverCalls", beforeObservers);
    doc.on("afterTransactionCleanup", cleaned);
  };
  return new Plugin<AtomFactsState>({
    key: htmlAtomFactsKey,
    state: {
      init: () => ({
        facts: [],
        detached: new Map(),
        history: new Map(),
        removed: [],
        remote: false,
      }),
      apply: applyFacts,
    },
    filterTransaction(tr, state) {
      if (drop && tr.getMeta("uiEvent") === "drop" && tr.docChanged) {
        if (drop.doc === state.doc) {
          for (let index = tr.steps.length - 1; index >= 0; index--) {
            const step = tr.steps[index];
            if (!(step instanceof ReplaceStep) || step.slice.content.size === 0) continue;
            tr.setMeta(incomingAtomsKey, [
              ...(tr.getMeta(incomingAtomsKey) ?? []),
              {
                step: index,
                source: drop.slice,
                roles: drop.roles,
                keepTokens: drop.move,
              },
            ]);
            break;
          }
        }
        drop = undefined;
      }
      for (let index = 0; index < tr.steps.length; index++) {
        const step = tr.steps[index];
        if (step instanceof ReplaceAroundStep) {
          tr.docs[index]!.nodesBetween(step.gapFrom, step.gapTo, (node, pos) => {
            if (node.type.name === "html") {
              recordNativeAtomTransfer(
                tr,
                index,
                pos,
                step.from + step.insert + pos - step.gapFrom
              );
            }
          });
        }
        if (step instanceof ReplaceStep && step.from === step.to && step.slice.size > 0) {
          recordNativeAtomTransfer(tr, index, step.from, step.from + step.slice.size);
        }
        if (!(step instanceof ReplaceStep)) continue;
        for (const { node, pos } of htmlAtoms(step.slice.content)) {
          const source = domSources.get(node);
          if (!source || source.doc !== state.doc || factAt(state, source.pos) !== source.fact)
            continue;
          const mapped = tr.mapping.slice(0, index).mapResult(source.pos, 1);
          if (mapped.deletedAfter) continue;
          const at = step.from + pos - step.slice.openStart;
          recordAtomTransfer(tr, {
            source: { step: index, from: mapped.pos, to: mapped.pos + node.nodeSize },
            destination: { step: index, from: at, to: at + node.nodeSize },
          });
        }
      }
      return true;
    },
    props: {
      handleDrop(editor, _event, slice, moved) {
        const dragging = editor.dragging as { node?: { from: number; to: number } } | null;
        if (dragging) {
          const source = dragging.node ?? editor.state.selection;
          const sourceSlice = editor.state.doc.slice(source.from, source.to);
          const selected = htmlAtoms(sourceSlice.content);
          const atoms = htmlAtoms(slice.content);
          const roles = atoms.map(({ node }, index) => {
            const origin = selected[index];
            const absolute = source.from + (origin?.pos ?? 0) - sourceSlice.openStart;
            return {
              node,
              fact: origin?.node === node ? (factAt(editor.state, absolute) ?? null) : null,
            };
          });
          drop = { doc: editor.state.doc, slice, roles, move: moved };
        } else {
          classifyHtmlSlice(slice, context);
          drop = { doc: editor.state.doc, slice, roles: htmlSliceSeeds(slice), move: false };
        }
        return false;
      },
    },
    view(editor) {
      view = editor;
      // Reconfiguration clears the binding's mapped-doc guard before its next captured write.
      const doc = ySyncPluginKey.getState(editor.state)?.type.doc ?? sessionDoc;
      if (doc) observeDocument(doc);
      const parser = DOMParser.fromSchema(editor.state.schema);
      const parse = parser.parse;
      parser.parse = (dom, options: ParseOptions = {}) => {
        const state = editor.state;
        const markers = (htmlAtomFactsKey.getState(state)?.facts ?? []).flatMap(({ pos, fact }) => {
          const element = editor.nodeDOM(pos);
          if (!element?.parentNode || !dom.contains(element)) return [];
          return [
            {
              node: element.parentNode,
              offset: Array.from(element.parentNode.childNodes).indexOf(element as ChildNode),
              pos: undefined as number | undefined,
              original: pos,
              fact,
            },
          ];
        });
        const doc = parse.call(parser, dom, {
          ...options,
          findPositions: [...(options.findPositions ?? []), ...markers],
        });
        for (const marker of markers) {
          if (marker.pos === undefined) continue;
          const node = doc.nodeAt(marker.pos);
          const original = state.doc.nodeAt(marker.original);
          if (node?.type.name === "html" && original?.attrs.value === node.attrs.value) {
            domSources.set(node, { doc: state.doc, pos: marker.original, fact: marker.fact });
          }
        }
        return doc;
      };
      const disposeItems = observeSharedHistoryItems(editor, htmlAtomFactsKey, (notice) => {
        const retained = (notice.stackItem.meta.get(tombstonesKey) ?? []) as readonly Tombstone[];
        const byType = new Map(retained.map((entry) => [entry.element, entry]));
        for (const entry of pending.values()) {
          if (
            entry.element._item &&
            Y.isDeleted(notice.stackItem.deletions, entry.element._item.id)
          )
            byType.set(entry.element, entry);
        }
        if (byType.size) notice.stackItem.meta.set(tombstonesKey, [...byType.values()]);
      });
      const disposeSync = observeSyncView(editor, htmlAtomFactsKey, {
        mapped(current, mapping, fragment) {
          if (fragment.doc) observeDocument(fragment.doc);
          const state = htmlAtomFactsKey.getState(current.state);
          if (!state) return;
          if (!state.remote) {
            for (const { fact } of state.removed) {
              const element = elements.get(fact);
              if (element && !element._item?.deleted) byElement.delete(element);
            }
          }
          const positions = mappedOccurrences(current.state.doc, mapping, fragment);
          const facts = new Map(state.facts.map(({ pos, fact }) => [pos, fact]));
          state.removed = [];
          for (const [pos, element] of positions) {
            const node = current.state.doc.nodeAt(pos)!;
            let known = byElement.get(element);
            if (known && known.node.attrs.value !== node.attrs.value) {
              byElement.delete(element);
              elements.delete(known.fact);
              known = undefined;
            }
            let fact = facts.get(pos);
            if (!fact && known && known.node.attrs.value === node.attrs.value) fact = known.fact;
            if (!fact && state.remote && !known && !seenElements.has(element)) {
              const $pos = current.state.doc.resolve(pos);
              const paragraph = $pos.parent;
              const role =
                paragraph.type.name !== "paragraph" || paragraph.childCount !== 1
                  ? "inline"
                  : classifyHtmlOccurrence(current.state.doc, $pos.before(), {
                      context,
                      role: "unknown",
                    }).role;
              if (role === "flow" || role === "inline") fact = { role, token: {} };
            }
            seenElements.add(element);
            if (!fact) continue;
            facts.set(pos, fact);
            elements.set(fact, element);
            byElement.set(element, { node, fact });
          }
          state.facts = [...facts]
            .map(([pos, fact]) => ({ pos, fact }))
            .sort((a, b) => a.pos - b.pos);
        },
      });
      return {
        destroy() {
          disposeSync();
          disposeItems();
          detachDocument();
          parser.parse = parse;
          drop = undefined;
          view = undefined;
        },
      };
    },
  });
}
