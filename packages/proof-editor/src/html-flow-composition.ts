import { closeHistory, isHistoryTransaction } from "@milkdown/kit/prose/history";
import type { Mark, Node } from "@milkdown/kit/prose/model";
import {
  EditorState,
  Plugin,
  PluginKey,
  type Selection,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { AttrStep, ReplaceAroundStep, ReplaceStep } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { ySyncPluginKey, yUndoPluginKey } from "y-prosemirror";
import * as Y from "yjs";
import { blockIdOf, mintBlockId } from "./editor/schema/block-ids";
import {
  captureHistoryEvents,
  type HistoryEventLinks,
  replayedHistoryEvents,
} from "./history-fact-links";
import { factAt, type RoleFact, roleAt, seedHtmlRole } from "./html-atom-facts";
import {
  classifyHtmlOccurrence,
  type HtmlCorrespondence,
  type HtmlReadingContext,
} from "./html-flow-reading";
import {
  compositionIdOf,
  dispatchUnderMarkCursor,
  finishPendingCompositionInput,
} from "./prosemirror-view-internals";
import { observeSharedHistoryItems } from "./shared-history-items";
import {
  type CompositionCapture,
  holdCapturedStep,
  queueHistoryCorrection,
  separateUndoStep,
} from "./shared-undo";
import type { StackItem } from "./stack-item-fold";
import { observeSyncView } from "./sync-view-hooks";

interface HtmlOccurrenceEvidence {
  readonly value: string;
  readonly paragraphId: string;
  readonly holder: readonly string[];
  readonly reading: HtmlCorrespondence;
  fact?: RoleFact;
}

interface PreparationIdentity {
  readonly id: string;
  readonly source: Node;
  readonly storedMarks: readonly Mark[] | null;
  /** Retain the last local input's or outside selection's marks: a peer redraw resets live
   *  stored marks to null. Undefined means no local input, outside selection or explicit choice. */
  inputMarks?: readonly Mark[] | null;
  element?: Y.XmlElement;
  current?: { readonly doc: Node; readonly pos: number };
}

interface SeparatorRevision {
  readonly prior: unknown;
  readonly itemId: string;
  readonly source: Node;
  owner?: Y.XmlElement;
  inserted?: Y.Item;
  current?: Y.Item;
  retired: boolean;
}

interface LiveDependency {
  needed: boolean;
}

interface PreparationWitness {
  readonly kind: "composition";
  readonly id: number;
  readonly occurrence: HtmlOccurrenceEvidence;
  readonly preparation: PreparationIdentity;
  readonly separator?: SeparatorRevision;
  readonly dependency: LiveDependency;
  sharedItem?: StackItem;
}

interface SpreadEvent {
  readonly kind: "spread";
  readonly itemId: string;
}

type NativeEvent = PreparationWitness | SpreadEvent;

interface SharedEventLink {
  readonly events: ReadonlySet<PreparationWitness>;
  readonly preparations: ReadonlySet<PreparationWitness>;
}

function linksSharedWitness(item: StackItem, witness: PreparationWitness): boolean {
  const inserted = witness.separator?.inserted;
  return item === witness.sharedItem || !!(inserted && Y.isDeleted(item.insertions, inserted.id));
}

interface CompositionState {
  readonly links: HistoryEventLinks<NativeEvent>;
  readonly events: ReadonlySet<NativeEvent>;
  readonly replay: boolean;
}

interface Session {
  readonly id: number;
  readonly promise: Promise<void>;
  readonly resolve: () => void;
  readonly marks: readonly Mark[];
  preparation?: PreparationWitness;
  capture?: CompositionCapture;
  empty?: { readonly promise: Promise<void>; readonly resolve: () => void };
  phase: "starting" | "active" | "ending" | "settling";
}

interface CompositionHost {
  session?: Session;
  settle(): void;
}

const hosts = new WeakMap<EditorView, CompositionHost>();
const compositionKey = new PluginKey<CompositionState>("proof-html-flow-composition");

export function whenCompositionEnds(view: EditorView): Promise<void> | undefined {
  return hosts.get(view)?.session?.promise;
}

export function whenEmptyPreparationEnds(view: EditorView): Promise<void> | undefined {
  return hosts.get(view)?.session?.empty?.promise;
}

export function settleCompositionNow(view: EditorView): void {
  hosts.get(view)?.settle();
}

function holderIds(doc: Node, pos: number): string[] {
  const $pos = doc.resolve(pos);
  const ids = [];
  for (let depth = 1; depth <= $pos.depth; depth++) {
    const node = $pos.node(depth);
    ids.push(`${node.type.name}:${blockIdOf(node) ?? ""}`);
  }
  return ids;
}

function sameHolder(doc: Node, pos: number, occurrence: HtmlOccurrenceEvidence): boolean {
  const current = holderIds(doc, pos);
  if (
    current.length !== occurrence.holder.length ||
    !current.every((id, index) => id === occurrence.holder[index])
  )
    return false;
  const $pos = doc.resolve(pos);
  return occurrence.reading.holder.path.every((edge, index) => {
    const node = $pos.node(index + 1);
    return (
      node.type.name === edge.type &&
      Object.entries(edge.key).every(
        ([name, value]) => JSON.stringify(node.attrs[name] ?? null) === JSON.stringify(value)
      )
    );
  });
}

function identified(doc: Node, id: string): { node: Node; pos: number } | undefined {
  let found: { node: Node; pos: number } | undefined;
  let ambiguous = false;
  doc.descendants((node, pos) => {
    if (blockIdOf(node) !== id) return;
    if (found) ambiguous = true;
    else found = { node, pos };
  });
  return ambiguous ? undefined : found;
}

function elementAt(view: EditorView, pos: number): Y.XmlElement | undefined {
  const binding = ySyncPluginKey.getState(view.state)?.binding;
  if (!binding || binding._mappedDocNow() !== view.state.doc) return;
  let found: Y.XmlElement | undefined;
  const walk = (parent: Y.XmlFragment, start: number) => {
    let offset = 0;
    for (const child of parent.toArray()) {
      if (child instanceof Y.XmlText) {
        offset += child.length;
        continue;
      }
      const mapped = binding.mapping.get(child);
      if (!mapped || Array.isArray(mapped)) return;
      const at = start + offset;
      if (view.state.doc.nodeAt(at) !== mapped) return;
      if (at === pos && child instanceof Y.XmlElement) found = child;
      if (
        !mapped.isLeaf &&
        child instanceof Y.XmlElement &&
        pos > at &&
        pos < at + mapped.nodeSize
      ) {
        walk(child, at + 1);
      }
      offset += mapped.nodeSize;
    }
  };
  walk(binding.type, 0);
  return found;
}

function htmlOf(doc: Node, witness: PreparationWitness): { node: Node; pos: number } | undefined {
  const found = identified(doc, witness.occurrence.paragraphId);
  if (
    !found ||
    found.node.type.name !== "paragraph" ||
    found.node.childCount !== 1 ||
    found.node.firstChild?.type.name !== "html" ||
    found.node.firstChild.attrs.value !== witness.occurrence.value ||
    !sameHolder(doc, found.pos, witness.occurrence)
  )
    return;
  return found;
}

function preparationOf(
  doc: Node,
  witness: PreparationWitness
): { node: Node; pos: number } | undefined {
  if (!witness.preparation.current) return;
  const found = identified(doc, witness.preparation.id);
  if (
    !found ||
    found.node.type.name !== "paragraph" ||
    !sameHolder(doc, found.pos, witness.occurrence)
  )
    return;
  const html = htmlOf(doc, witness);
  return html && found.pos < html.pos ? found : undefined;
}

function holdsSelection(selection: Selection, at: { node: Node; pos: number }): boolean {
  return selection.from > at.pos && selection.to < at.pos + at.node.nodeSize;
}

function mapPreparation(
  tr: Transaction,
  before: EditorState,
  witness: PreparationWitness,
  replayed: boolean,
  view: EditorView | undefined
): void {
  const preparation = witness.preparation;
  const candidate = identified(tr.doc, preparation.id);
  if (!candidate || !sameHolder(tr.doc, candidate.pos, witness.occurrence)) {
    preparation.current = undefined;
    return;
  }
  const previous = preparation.current;
  if (previous?.doc === tr.doc && previous.pos === candidate.pos) return;
  let pos = previous?.pos;
  let paired = previous?.doc === before.doc && pos !== undefined;
  if (paired)
    for (let index = 0; index < tr.steps.length; index++) {
      const step = tr.steps[index]!;
      const node = tr.docs[index]!.nodeAt(pos!);
      if (!node || blockIdOf(node) !== preparation.id) {
        paired = false;
        break;
      }
      const mapped = tr.mapping.maps[index]!.mapResult(pos!, 1);
      const close = tr.mapping.maps[index]!.mapResult(pos! + node.nodeSize, -1);
      const insertion = step instanceof ReplaceStep && step.from === pos && step.to === pos;
      const gap =
        step instanceof ReplaceAroundStep &&
        step.gapFrom <= pos! &&
        pos! + node.nodeSize <= step.gapTo &&
        mapped.pos === step.from + step.insert + pos! - step.gapFrom;
      if ((mapped.deletedAfter && !insertion && !gap) || close.deletedBefore) {
        paired = false;
        break;
      }
      pos = mapped.pos;
    }
  paired = paired && pos === candidate.pos;
  const binding = view && ySyncPluginKey.getState(view.state)?.binding;
  if (!paired && preparation.element && binding?._mappedDocNow() === tr.doc) {
    paired = binding.mapping.get(preparation.element) === candidate.node;
  }
  if (!paired && previous?.doc === before.doc) {
    const from = before.doc.content.findDiffStart(tr.doc.content);
    const end = from === null ? null : before.doc.content.findDiffEnd(tr.doc.content);
    const source = before.doc.nodeAt(previous.pos);
    if (
      source &&
      (from === null || previous.pos + source.nodeSize <= from || (end && previous.pos >= end.a))
    ) {
      const expected = end && previous.pos >= end.a ? previous.pos + end.b - end.a : previous.pos;
      paired = expected === candidate.pos && source.eq(candidate.node);
    }
  }
  if (!paired && replayed && candidate.node.sameMarkup(preparation.source)) {
    paired = tr.steps.some((step) => {
      if (!(step instanceof ReplaceStep)) return false;
      let restored = false;
      step.slice.content.descendants((node) => {
        if (blockIdOf(node) === preparation.id && node.sameMarkup(preparation.source))
          restored = true;
      });
      return restored;
    });
  }
  preparation.current = paired ? { doc: tr.doc, pos: candidate.pos } : undefined;
}

function requiredSpread(doc: Node, paragraphPos: number, context: HtmlReadingContext): boolean {
  const $pos = doc.resolve(paragraphPos);
  if ($pos.parent.type.name !== "list_item" || $pos.parent.attrs.spread !== false) return false;
  const reading = classifyHtmlOccurrence(doc, paragraphPos, { context, role: "flow" });
  if (reading.role === "flow" && !reading.needsSpread) return false;
  const scratch = EditorStateFor(doc).tr.setNodeAttribute($pos.before(), "spread", true).doc;
  return classifyHtmlOccurrence(scratch, paragraphPos, { context, role: "flow" }).role === "flow";
}

function EditorStateFor(doc: Node): EditorState {
  return EditorState.create({ schema: doc.type.schema, doc });
}

function dependencyNeeded(
  doc: Node,
  witness: PreparationWitness,
  context: HtmlReadingContext
): boolean {
  const separator = witness.separator;
  const html = htmlOf(doc, witness);
  if (!separator || separator.retired || !html) return false;
  const $html = doc.resolve(html.pos);
  const holder = $html.parent;
  const sourceBlocks = new Map(separator.source.children.map((node) => [blockIdOf(node), node]));
  let before = false;
  let after = false;
  holder.forEach((node, _pos, index) => {
    if (blockIdOf(node) === witness.preparation.id || node === html.node || !node.content.size)
      return;
    const previous = sourceBlocks.get(blockIdOf(node));
    if (previous?.eq(node)) return;
    if (index < $html.index()) before = true;
    else after = true;
  });
  if (!before && !after) return false;
  const scratch = EditorStateFor(doc).tr;
  const preparation = preparationOf(doc, witness);
  if (preparation) scratch.delete(preparation.pos, preparation.pos + preparation.node.nodeSize);
  const at = scratch.mapping.map(html.pos, 1);
  scratch.setNodeAttribute(scratch.doc.resolve(at).before(), "spread", separator.prior);
  if (!requiredSpread(scratch.doc, at, context)) return false;
  if (after) return true;
  const $at = scratch.doc.resolve(at);
  if ($at.index() + 1 < $at.parent.childCount) {
    scratch.delete(at + html.node.nodeSize, $at.end());
  }
  return requiredSpread(scratch.doc, at, context);
}

export function flowHtmlCompositionPlugin(context: HtmlReadingContext): Plugin<CompositionState> {
  let view: EditorView | undefined;
  const roots = new WeakMap<Transaction, ReadonlySet<NativeEvent>>();
  const preparationRoots = new WeakMap<Transaction, ReadonlySet<PreparationWitness>>();
  const witnesses = new Set<PreparationWitness>();
  const sharedLinks = new Map<StackItem, SharedEventLink>();
  let sharedReplay = new Set<PreparationWitness>();
  let sharedPreparationReplay = new Set<PreparationWitness>();
  let observedDoc: Y.Doc | undefined;
  const host: CompositionHost = {
    settle() {
      const current = host.session;
      if (!current || current.phase === "settling" || !view || view.isDestroyed) return;
      current.phase = "settling";
      finishPendingCompositionInput(view);
      const witness = current.preparation;
      const preparation = witness && preparationOf(view.state.doc, witness);
      if (witness) {
        if (preparation?.node.content.size === 0) {
          const keepCaret = !holdsSelection(view.state.selection, preparation);
          witness.dependency.needed = dependencyNeeded(view.state.doc, witness, context);
          if (current.capture) current.capture.cancelEmpty(witness.dependency.needed, keepCaret);
          const stillEmpty = preparationOf(view.state.doc, witness);
          if (stillEmpty?.node.content.size === 0) {
            const tr = view.state.tr.delete(
              stillEmpty.pos,
              stillEmpty.pos + stillEmpty.node.nodeSize
            );
            const html = htmlOf(tr.doc, witness);
            const separator = witness.separator;
            if (html && separator && !separator.retired && !witness.dependency.needed) {
              tr.setNodeAttribute(tr.doc.resolve(html.pos).before(), "spread", separator.prior);
            }
            if (html && holdsSelection(view.state.selection, stillEmpty)) {
              tr.setSelection(TextSelection.create(tr.doc, html.pos + 1));
            }
            view.dispatch(tr.setMeta("composition", current.id).setMeta(compositionKey, witness));
          }
        } else current.capture?.release();
      }
      current.empty?.resolve();
      current.empty = undefined;
      host.session = undefined;
      const tr = closeHistory(view.state.tr);
      if (witness && preparation?.node.content.size === 0) {
        const { inputMarks, storedMarks } = witness.preparation;
        tr.setStoredMarks(inputMarks === undefined ? storedMarks : inputMarks);
      }
      view.dispatch(tr);
      separateUndoStep(view);
      current.resolve();
    },
  };

  const scheduleSettlement = (session: Session) => {
    if (session.phase === "ending" || session.phase === "settling") return;
    session.phase = "ending";
    queueMicrotask(() => {
      if (host.session === session) host.settle();
    });
  };

  const pruneWitnesses = (manager: Y.UndoManager, state: CompositionState | undefined) => {
    const liveItems = new Set(manager.undoStack);
    for (const item of manager.redoStack) liveItems.add(item);
    const retained = new Set<PreparationWitness>();
    const spreadItems = new Set<string>();
    const retainEvents = (events: ReadonlySet<NativeEvent>) => {
      for (const event of events) {
        if (event.kind === "composition") retained.add(event);
        else spreadItems.add(event.itemId);
      }
    };
    if (state) {
      retainEvents(state.events);
      for (const events of state.links.values()) retainEvents(events);
    }
    for (const [item, link] of sharedLinks) {
      if (!liveItems.has(item)) {
        sharedLinks.delete(item);
        continue;
      }
      for (const witness of link.events) retained.add(witness);
      for (const witness of link.preparations) retained.add(witness);
    }
    for (const witness of witnesses) {
      if (witness === host.session?.preparation || retained.has(witness)) continue;
      const separator = witness.separator;
      if (
        witness.dependency.needed &&
        separator &&
        !separator.retired &&
        spreadItems.has(separator.itemId)
      )
        continue;
      // Re-homing drops B's own entry before E's first replay has acquired a shared link.
      let rehomed = false;
      for (const item of liveItems) {
        if (linksSharedWitness(item, witness)) {
          rehomed = true;
          break;
        }
      }
      if (!rehomed) witnesses.delete(witness);
    }
  };

  const refresh = () => {
    if (!view) return;
    const manager = yUndoPluginKey.getState(view.state)?.undoManager as Y.UndoManager | undefined;
    if (
      witnesses.size &&
      manager &&
      !manager.undoing &&
      !manager.redoing &&
      !manager.currStackItem &&
      !sharedReplay.size &&
      !sharedPreparationReplay.size &&
      host.session?.phase !== "settling"
    ) {
      pruneWitnesses(manager, compositionKey.getState(view.state));
    }
    for (const witness of witnesses) {
      const html = htmlOf(view.state.doc, witness);
      if (!html) continue;
      const currentFact = factAt(view.state, html.pos + 1);
      if (
        currentFact &&
        witness.occurrence.fact &&
        currentFact.token !== witness.occurrence.fact.token
      ) {
        witness.preparation.current = undefined;
        if (witness.separator) witness.separator.retired = true;
        continue;
      }
      witness.occurrence.fact ??= factAt(view.state, html.pos + 1);
      const preparation = preparationOf(view.state.doc, witness);
      if (preparation) witness.preparation.element ??= elementAt(view, preparation.pos);
      const separator = witness.separator;
      if (separator) {
        separator.owner ??= elementAt(view, view.state.doc.resolve(html.pos).before());
      }
    }
    const session = host.session;
    if (session?.preparation) {
      const preparation = preparationOf(view.state.doc, session.preparation);
      if (preparation?.node.content.size === 0 && session.phase !== "settling") {
        session.empty ??= Promise.withResolvers<void>();
      } else {
        session.empty?.resolve();
        session.empty = undefined;
      }
    }
    if (session?.phase === "active" && !view.composing) scheduleSettlement(session);
  };

  const beforeObservers = (transaction: Y.Transaction) => {
    if (!view) return;
    const manager = yUndoPluginKey.getState(view.state)?.undoManager as Y.UndoManager | undefined;
    const source = transaction.origin === manager ? manager?.currStackItem : undefined;
    const link = source ? sharedLinks.get(source) : undefined;
    sharedReplay = new Set(link?.events);
    sharedPreparationReplay = new Set(link?.preparations);
    if (source)
      for (const witness of witnesses) {
        if (source === witness.sharedItem) sharedPreparationReplay.add(witness);
        if (linksSharedWitness(source, witness)) sharedReplay.add(witness);
      }
    if (source && sharedReplay.size)
      sharedLinks.set(source, {
        events: sharedReplay,
        preparations: sharedPreparationReplay,
      });
    const state = compositionKey.getState(view.state);
    for (const witness of witnesses) {
      const separator = witness.separator;
      const current = separator?.owner?._map.get("spread");
      if (!separator || !current || current === separator.current) continue;
      const own = transaction.origin === ySyncPluginKey && state?.events.has(witness) === true;
      if (!separator.inserted) {
        // A plugin view can run before the sync view writes, so adopt only the write that made it.
        if (own && current.id.clock >= (transaction.beforeState.get(current.id.client) ?? 0)) {
          separator.inserted = current;
          separator.current = current;
        }
        continue;
      }
      const linked =
        own ||
        sharedReplay.has(witness) ||
        (transaction.origin === ySyncPluginKey &&
          state?.replay === true &&
          [...state.events].some(
            (event) =>
              event.kind === "spread" &&
              event.itemId === separator.itemId &&
              witness.dependency.needed
          ));
      if (linked) separator.current = current;
      else separator.retired = true;
    }
  };
  const cleaned = () => {
    sharedReplay = new Set();
    sharedPreparationReplay = new Set();
  };

  return new Plugin<CompositionState>({
    key: compositionKey,
    state: {
      init: () => ({ links: new Map(), events: new Set(), replay: false }),
      apply(tr, previous, before, after) {
        const root = (tr.getMeta("appendedTransaction") ?? tr) as Transaction;
        let events = roots.get(root);
        if (!events) {
          const explicit = root.getMeta(compositionKey) as PreparationWitness | undefined;
          if (isHistoryTransaction(root))
            events = replayedHistoryEvents(root, before, previous.links);
          else if (root.getMeta(ySyncPluginKey)?.isUndoRedoOperation) events = sharedReplay;
          else if (explicit) events = new Set([explicit]);
          else if (host.session?.preparation && root.getMeta("composition") === host.session.id) {
            events = new Set([host.session.preparation]);
          } else {
            const first = root.steps[0];
            const pos = first instanceof AttrStep ? first.pos : undefined;
            const id =
              first instanceof AttrStep && first.attr === "spread"
                ? blockIdOf(root.before.nodeAt(first.pos)!)
                : null;
            events =
              id &&
              root.steps.every(
                (step) => step instanceof AttrStep && step.attr === "spread" && step.pos === pos
              )
                ? new Set([{ kind: "spread", itemId: id }])
                : new Set();
          }
          roots.set(root, events);
        }
        let preparations = preparationRoots.get(root);
        if (!preparations) {
          preparations = isHistoryTransaction(root)
            ? new Set(
                [...events].filter(
                  (event): event is PreparationWitness => event.kind === "composition"
                )
              )
            : root.getMeta(ySyncPluginKey)?.isUndoRedoOperation
              ? sharedPreparationReplay
              : new Set();
          preparationRoots.set(root, preparations);
        }
        if (tr.docChanged)
          for (const witness of witnesses) {
            mapPreparation(tr, before, witness, preparations.has(witness), view);
          }
        const active = host.session?.preparation;
        if (
          active &&
          root.getMeta(compositionKey) !== active &&
          root.getMeta(ySyncPluginKey) === undefined
        ) {
          const preparation = preparationOf(after.doc, active);
          if (
            preparation &&
            (preparation.node.content.size > 0 ||
              tr.storedMarksSet ||
              (tr.selectionSet && !holdsSelection(after.selection, preparation)))
          ) {
            active.preparation.inputMarks = after.storedMarks;
          }
        }
        return {
          links: captureHistoryEvents(tr, before, after, events, previous.links),
          events,
          replay:
            isHistoryTransaction(root) ||
            root.getMeta(ySyncPluginKey)?.isUndoRedoOperation === true,
        };
      },
    },
    props: {
      handleDOMEvents: {
        compositionstart(editor) {
          if (host.session?.phase === "ending") host.settle();
          if (!host.session) {
            const ending = Promise.withResolvers<void>();
            host.session = {
              id: compositionIdOf(editor),
              promise: ending.promise,
              resolve: ending.resolve,
              marks: editor.state.storedMarks ?? editor.state.selection.$from.marks(),
              phase: "starting",
            };
            const session = host.session;
            queueMicrotask(() => {
              if (host.session !== session || session.phase !== "starting") return;
              if (editor.composing) session.phase = "active";
              else scheduleSettlement(session);
            });
          }
          return false;
        },
        beforeinput(editor, event) {
          const session = host.session;
          if (session && !editor.composing) host.settle();
          if (
            !session ||
            session !== host.session ||
            session.preparation ||
            !editor.editable ||
            !editor.composing ||
            event.inputType !== "insertCompositionText" ||
            !event.data
          )
            return false;
          session.phase = "active";
          const { selection, doc } = editor.state;
          const { $from } = selection;
          if (
            !selection.empty ||
            $from.parentOffset !== 0 ||
            $from.parent.type.name !== "paragraph" ||
            $from.parent.childCount !== 1 ||
            $from.parent.firstChild?.type.name !== "html"
          )
            return false;
          const paragraphPos = $from.before();
          const role = roleAt(editor.state, selection.from);
          const classification = classifyHtmlOccurrence(doc, paragraphPos, { context, role });
          if (classification.role !== "flow" || !classification.evidence) return false;
          const id = mintBlockId();
          const paragraph = editor.state.schema.nodes.paragraph!.create({ blockId: id });
          const tr = closeHistory(editor.state.tr).insert(paragraphPos, paragraph);
          tr.setSelection(TextSelection.create(tr.doc, paragraphPos + 1)).setStoredMarks(null);
          const htmlPos = tr.mapping.map(paragraphPos, 1);
          const $html = tr.doc.resolve(htmlPos);
          let separator: SeparatorRevision | undefined;
          if ($html.parent.type.name === "list_item") {
            const probe = EditorStateFor(tr.doc).tr.insertText(event.data, paragraphPos + 1);
            const probeHtml = probe.mapping.map(htmlPos, 1);
            if (requiredSpread(probe.doc, probeHtml, context)) {
              separator = {
                prior: $html.parent.attrs.spread,
                itemId: blockIdOf($html.parent)!,
                source: $from.node(-1),
                retired: false,
                owner: elementAt(editor, $from.before(-1)),
              };
              tr.setNodeAttribute($html.before(), "spread", true);
            }
          }
          const witness: PreparationWitness = {
            kind: "composition",
            id: session.id,
            occurrence: {
              value: $from.parent.firstChild.attrs.value,
              paragraphId: blockIdOf($from.parent)!,
              holder: holderIds(doc, paragraphPos),
              reading: classification.evidence,
              fact: factAt(editor.state, selection.from),
            },
            preparation: {
              id,
              source: paragraph,
              storedMarks: editor.state.storedMarks,
              current: { doc: tr.doc, pos: paragraphPos },
            },
            separator,
            dependency: { needed: false },
          };
          witnesses.add(witness);
          session.preparation = witness;
          session.empty = Promise.withResolvers<void>();
          if (role === "unknown") seedHtmlRole(tr, selection.from, "flow");
          tr.setMeta("composition", session.id).setMeta(compositionKey, witness);
          session.capture = holdCapturedStep(
            editor,
            session.id,
            () => {
              dispatchUnderMarkCursor(editor, session.marks, () => editor.dispatch(tr));
            },
            separator?.owner
          );
          refresh();
          return false;
        },
        compositionend() {
          const session = host.session;
          if (session) scheduleSettlement(session);
          return false;
        },
      },
      handleTextInput(editor, from, to, text, deflt) {
        const session = host.session;
        if (!session?.preparation || !editor.composing || !session.marks.length) return false;
        const preparation = preparationOf(editor.state.doc, session.preparation);
        if (
          !preparation ||
          from < preparation.pos + 1 ||
          to >= preparation.pos + preparation.node.nodeSize
        )
          return false;
        const tr = deflt();
        for (const mark of session.marks) tr.addMark(from, from + text.length, mark);
        tr.setStoredMarks(null);
        editor.dispatch(tr);
        return true;
      },
    },
    appendTransaction(transactions, _before, state) {
      if (!view || transactions.some((tr) => tr.getMeta(compositionKey))) return;
      const events = compositionKey.getState(state)?.events ?? new Set<NativeEvent>();
      const linked = new Set<PreparationWitness>();
      for (const event of events) {
        if (event.kind === "composition") linked.add(event);
        else
          for (const witness of witnesses)
            if (witness.separator?.itemId === event.itemId && witness.dependency.needed)
              linked.add(witness);
      }
      if (
        !transactions.some((tr) => {
          const root = (tr.getMeta("appendedTransaction") ?? tr) as Transaction;
          return isHistoryTransaction(root) || root.getMeta(ySyncPluginKey)?.isUndoRedoOperation;
        })
      )
        return;
      const preparations = new Set<PreparationWitness>();
      for (const tr of transactions) {
        const root = (tr.getMeta("appendedTransaction") ?? tr) as Transaction;
        for (const witness of preparationRoots.get(root) ?? []) preparations.add(witness);
      }
      let repair: Transaction | undefined;
      for (const witness of linked) {
        const doc = repair?.doc ?? state.doc;
        const html = htmlOf(doc, witness);
        if (
          !html ||
          classifyHtmlOccurrence(doc, html.pos, { context, role: "flow" }).role === "inline"
        )
          continue;
        const preparation = preparationOf(doc, witness);
        const separator = witness.separator;
        const empty = preparation?.node.content.size === 0;
        const dependency = dependencyNeeded(doc, witness, context);
        if (empty && preparations.has(witness)) {
          repair ??= state.tr;
          repair.delete(preparation.pos, preparation.pos + preparation.node.nodeSize);
          const current = htmlOf(repair.doc, witness);
          if (current && separator && !separator.retired && !dependency) {
            repair.setNodeAttribute(
              repair.doc.resolve(current.pos).before(),
              "spread",
              separator.prior
            );
          }
          if (current && holdsSelection(state.selection, preparation)) {
            repair.setSelection(TextSelection.create(repair.doc, current.pos + 1));
          }
        } else if (
          dependency &&
          separator &&
          !separator.retired &&
          doc.resolve(html.pos).parent.attrs.spread === false
        ) {
          repair ??= state.tr;
          repair.setNodeAttribute(repair.doc.resolve(html.pos).before(), "spread", true);
        }
      }
      if (repair) {
        const root = transactions[0]!.getMeta("appendedTransaction") ?? transactions[0]!;
        if (root.getMeta(ySyncPluginKey)?.isUndoRedoOperation) {
          queueHistoryCorrection(view);
          repair.setMeta("addToHistory", false);
        }
        repair.setMeta(compositionKey, true);
      }
      return repair;
    },
    view(editor) {
      view = editor;
      hosts.set(editor, host);
      const binding = ySyncPluginKey.getState(editor.state)?.binding;
      observedDoc = binding?.doc;
      observedDoc?.on("beforeObserverCalls", beforeObservers);
      observedDoc?.on("afterTransactionCleanup", cleaned);
      const disposeSync = observeSyncView(editor, compositionKey, { mapped: refresh });
      const disposeItems = observeSharedHistoryItems(editor, compositionKey, (notice, source) => {
        if (source && sharedLinks.has(source)) {
          sharedLinks.set(notice.stackItem, sharedLinks.get(source)!);
        } else if (!source && host.session?.preparation && notice.origin === ySyncPluginKey) {
          const witness = host.session.preparation;
          witness.sharedItem ??= notice.stackItem;
          if (witness.sharedItem === notice.stackItem)
            sharedLinks.set(notice.stackItem, {
              events: new Set([witness]),
              preparations: new Set([witness]),
            });
        }
      });
      refresh();
      return {
        update: refresh,
        destroy() {
          disposeSync();
          disposeItems();
          observedDoc?.off("beforeObserverCalls", beforeObservers);
          observedDoc?.off("afterTransactionCleanup", cleaned);
          observedDoc = undefined;
          if (!editor.state.plugins.includes(compositionKey.get(editor.state)!)) {
            host.settle();
            hosts.delete(editor);
            witnesses.clear();
          }
        },
      };
    },
  });
}
