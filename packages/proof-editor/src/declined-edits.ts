/**
 * The local edits the editor declines in a block that holds a content shape it reads and may not
 * create (`heldShape` in `./content-shapes.ts`), and the report of each to the host. The editor
 * alone loads it: the display entry draws such a block and edits nothing.
 *
 * Inside such a block the editor's commands read the type's own content rule, which the block
 * breaks, so a structural edit there throws or makes what the person did not ask for; and while the
 * shape is not creatable, a deletion of the whole block is one that no Undo could take back, since
 * the server refuses to have the block put back into a document that no longer holds the shape.
 */

import { isHistoryTransaction } from "@milkdown/prose/history";
import type { Fragment, Node as ProseMirrorNode, Slice } from "@milkdown/prose/model";
import type { EditorState, Transaction } from "@milkdown/prose/state";
import { ReplaceAroundStep, ReplaceStep, type Step } from "@milkdown/prose/transform";
import type { DirectEditorProps, EditorView } from "@milkdown/prose/view";
import { ySyncPluginKey } from "y-prosemirror";
import { heldShape } from "./content-shapes";
import { blockIdOf } from "./editor/schema/block-ids";
import { losesHeldBlock } from "./held-blocks";
import { isADocumentLoad } from "./table-editing";

/** Why a local transaction is declined: it removes a held block whole (`node` is the type of the
 *  first such block, in document order), or it changes the structure inside one. */
export type DeclinedEdit =
  | { readonly kind: "deletion"; readonly node: string }
  | { readonly kind: "structure" };

/** A declined edit the host is told of, which names the type of the block it would have lost:
 *  a deletion, a move whose cut would have deleted it, or an Undo or Redo that would have
 *  removed it. */
export interface EditDeclined {
  readonly kind: "deletion" | "move" | "undo" | "redo";
  readonly node: string;
}

/** What `lib.ts` hands the host of a view: each declined edit it reports, and each local edit
 *  that applied, after which the host lets go of the last one it showed. */
export interface EditReporter {
  declined(edit: EditDeclined): void;
  localEdit(): void;
}

/** A block of a document that holds a content shape its editor may not create. */
interface HeldBlock {
  readonly id: string | null;
  readonly node: ProseMirrorNode;
  readonly pos: number;
}

const heldOf = new WeakMap<ProseMirrorNode, readonly HeldBlock[]>();

/** The blocks of `doc` that hold a content shape its schema may not create, in document order. A
 *  text block holds no block, so the walk stops at each. */
function heldBlocks(doc: ProseMirrorNode): readonly HeldBlock[] {
  const known = heldOf.get(doc);
  if (known !== undefined) return known;
  const held: HeldBlock[] = [];
  doc.descendants((node, pos) => {
    if (node.isTextblock) return false;
    if (heldShape(node) !== undefined) held.push({ id: blockIdOf(node), node, pos });
    return true;
  });
  heldOf.set(doc, held);
  return held;
}

/**
 * The inline content `slice` adds when put between two points of one text block, or undefined
 * where it adds more: it is opened as deep at both ends, along one node at each open depth, around
 * inline content. Such is the slice of typed or pasted text, and of a composition ProseMirror
 * reads back from the DOM; a slice of two paragraphs or of a list's two items is not.
 */
export function inlineContentOf(slice: Slice): Fragment | undefined {
  if (slice.openStart !== slice.openEnd) return undefined;
  let content = slice.content;
  for (let depth = 0; depth < slice.openStart; depth++) {
    if (content.childCount !== 1) return undefined;
    content = content.child(0).content;
  }
  let inline = true;
  content.forEach((child) => {
    inline &&= child.isInline;
  });
  return inline ? content : undefined;
}

/**
 * Whether `step`, made on `doc`, changes no structure where it lies inside a held block: a
 * replace within one text block that adds inline content alone, or a `setNodeMarkup` that keeps
 * the node's type. A mark or attribute step maps no position, so it never lies inside a block.
 */
function keepsStructure(step: Step, doc: ProseMirrorNode): boolean {
  if (step instanceof ReplaceStep) {
    const $from = doc.resolve(step.from);
    return (
      $from.parent.isTextblock &&
      $from.sameParent(doc.resolve(step.to)) &&
      inlineContentOf(step.slice) !== undefined
    );
  }
  if (step instanceof ReplaceAroundStep) {
    const { from, to, gapFrom, gapTo, insert, slice } = step;
    const node = doc.nodeAt(from);
    return (
      insert === 1 &&
      gapFrom === from + 1 &&
      gapTo === to - 1 &&
      slice.openStart === 0 &&
      slice.openEnd === 0 &&
      slice.content.childCount === 1 &&
      node !== null &&
      node.nodeSize === to - from &&
      slice.content.child(0).type === node.type
    );
  }
  return false;
}

const answers = new WeakMap<Transaction, DeclinedEdit>();

/**
 * Whether the editor declines `tr`, a local transaction on `state`, and why. Inside a held block
 * (`heldShape`) only text typed or pasted within one text block, marks, attributes and a
 * `setNodeMarkup` that keeps the node's type apply; every other step whose range lies inside it
 * (Enter that lifts out of a list, Backspace that joins out, Tab and Shift-Tab, a delete, cut or
 * drop across its edge, a native edit read back from the DOM) is declined as `structure`. A
 * transaction that loses a held block (`losesHeldBlock`) is declined as a `deletion` of the first
 * lost, in document order: a selected block's delete or cut, select-all and Delete, typing over a
 * selection that holds one, the cut half of a move, an Undo of prosemirror-history that would
 * take back an insertion another writer has since put a list in. A drop of the whole block keeps
 * its id, so it applies.
 *
 * The caller passes ySync and document-load transactions first. The answer is kept for `tr`
 * (`declinedEditOf`), since ProseMirror filters a transaction that nobody dispatches too (a trial
 * apply), and only the place that declines what a person asked for reports it.
 */
export function declinesWidenedBlockEdit(
  tr: Transaction,
  state: EditorState
): DeclinedEdit | undefined {
  const answer = decline(tr, state);
  if (answer === undefined) answers.delete(tr);
  else answers.set(tr, answer);
  return answer;
}

function decline(tr: Transaction, state: EditorState): DeclinedEdit | undefined {
  const held = heldBlocks(state.doc);
  if (held.length === 0 || !tr.docChanged) return undefined;
  const covered = new Set<HeldBlock>();
  for (let index = 0; index < tr.steps.length; index++) {
    const step = tr.steps[index];
    const doc = tr.docs[index];
    const before = tr.mapping.slice(0, index);
    for (const block of held) {
      const start = before.map(block.pos, 1);
      const end = before.map(block.pos + block.node.nodeSize, -1);
      if (end <= start) continue;
      let inside = false;
      step.getMap().forEach((from, to) => {
        if (from <= start && to >= end) covered.add(block);
        else if (from < end && to > start) inside = true;
      });
      if (inside && !keepsStructure(step, doc)) return { kind: "structure" };
    }
  }
  const after = new Set<string>();
  for (const block of heldBlocks(tr.doc)) if (block.id !== null) after.add(block.id);
  // A held block with no id is lost once a step covers it: it gets a key no block of `after`
  // holds. One that no step covers gets none, so typing beside it applies.
  const keys = new Map<HeldBlock, string>();
  for (const block of held) {
    if (block.id !== null) keys.set(block, block.id);
    else if (covered.has(block)) keys.set(block, unheldKey(after, keys.size));
  }
  if (!losesHeldBlock(new Set(keys.values()), after)) return undefined;
  // The judge alone decides. The block named is the first, in document order, whose key `after`
  // lacks, or the first held block where it lacks none.
  const lost =
    held.find((block) => {
      const key = keys.get(block);
      return key !== undefined && !after.has(key);
    }) ?? held[0];
  return { kind: "deletion", node: lost.node.type.name };
}

/** A key that no id of `after` is, from `seed` on. */
function unheldKey(after: ReadonlySet<string>, seed: number): string {
  let key = seed;
  while (after.has(`\u0000${key}`)) key += 1;
  return `\u0000${key}`;
}

/** The answer `declinesWidenedBlockEdit` gave for `tr`, or undefined where it declined nothing. */
export function declinedEditOf(tr: Transaction): DeclinedEdit | undefined {
  return answers.get(tr);
}

const reporters = new WeakMap<EditorView, EditReporter>();

/** Has `view` report to `reporter` from now on, or to nobody once it is undefined. */
export function setEditReporter(view: EditorView, reporter: EditReporter | undefined): void {
  if (reporter === undefined) reporters.delete(view);
  else reporters.set(view, reporter);
}

/** Reports `edit` to `view`'s reporter: a place that declined what the person asked for calls it
 *  once for that request. */
export function reportDeclinedEdit(view: EditorView, edit: EditDeclined): void {
  reporters.get(view)?.declined(edit);
}

/** The meta of each part of an Undo or Redo the shared history replays as transactions of its
 *  own (`./shared-undo.ts`), which is no new local edit. */
export const HISTORY_REPLAY_META = "proof-editor:history-replay";

/**
 * The view's dispatch, which `lib.ts` installs: `prev`'s, or ProseMirror's own, and then the
 * report of what it dispatched. A transaction the filter declined as a deletion
 * (`declinedEditOf`) is reported as one; one that applied, changed the document and is the
 * person's own edit, no Undo or Redo, no change of another writer's and no load, is reported as a
 * local edit, after which the host lets go of the decline it showed. A selection, a blur and
 * another reader's cursor change no document, so they leave it shown.
 */
export function reportingDispatch(
  prev: DirectEditorProps["dispatchTransaction"]
): DirectEditorProps["dispatchTransaction"] {
  return function dispatchTransaction(this: EditorView, tr: Transaction): void {
    const before = this.state.doc;
    if (prev === undefined) this.updateState(this.state.apply(tr));
    else prev.call(this, tr);
    const reporter = reporters.get(this);
    if (reporter === undefined) return;
    const declined = declinedEditOf(tr);
    if (declined?.kind === "deletion") {
      reporter.declined(declined);
    } else if (
      tr.docChanged &&
      this.state.doc !== before &&
      !isHistoryTransaction(tr) &&
      tr.getMeta(HISTORY_REPLAY_META) !== true &&
      tr.getMeta(ySyncPluginKey)?.isChangeOrigin !== true &&
      !isADocumentLoad(tr)
    ) {
      reporter.localEdit();
    }
  };
}
