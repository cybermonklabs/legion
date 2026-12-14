import { isHistoryTransaction } from "@milkdown/kit/prose/history";
import { type Node, type ResolvedPos, Slice } from "@milkdown/kit/prose/model";
import {
  EditorState,
  Plugin,
  PluginKey,
  Selection,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { Mapping, ReplaceAroundStep, ReplaceStep } from "@milkdown/kit/prose/transform";
import { ySyncPluginKey } from "y-prosemirror";
import { mintBlockId } from "./editor/schema/block-ids";
import { roleAt, seedHtmlRole } from "./html-atom-facts";
import { classifyHtmlOccurrence, type HtmlReadingContext } from "./html-flow-reading";
import { isADocumentLoad } from "./table-editing";

export interface HtmlFacts {
  roleAt(state: EditorState, atomPos: number): "flow" | "inline" | "unknown";
}

export interface FlowReading {
  role: "flow" | "inline" | "unknown";
  needsSpread: boolean;
}

export type FlowReader = (
  doc: Node,
  paragraphPos: number,
  role: "flow" | "inline" | "unknown"
) => FlowReading;

interface ParagraphAt {
  node: Node;
  pos: number;
}

function htmlOnly(node: Node | null | undefined): node is Node {
  return (
    node?.type.name === "paragraph" &&
    node.childCount === 1 &&
    node.firstChild?.type.name === "html"
  );
}

function paragraphAt($pos: ResolvedPos): ParagraphAt | undefined {
  if ($pos.parent.type.name !== "paragraph") return;
  return { node: $pos.parent, pos: $pos.before() };
}

// Mapping.invert() uses every backing map, even when called on a slice.
function inverseBefore(root: Transaction, step: number): Mapping {
  const inverse = new Mapping();
  for (let index = step - 1; index >= 0; index--) {
    const mirror = root.mapping.getMirror(index);
    inverse.appendMap(
      root.mapping.maps[index]!.invert(),
      mirror !== undefined && mirror > index && mirror < step ? step - mirror - 1 : undefined
    );
  }
  return inverse;
}

function changedParagraphs(before: EditorState, root: Transaction): ParagraphAt[] {
  const found = new Map<number, ParagraphAt>();
  for (let index = 0; index < root.mapping.maps.length; index++) {
    const back = inverseBefore(root, index);
    root.mapping.maps[index]!.forEach((from, to) => {
      for (const at of from === to ? [from] : [from, to]) {
        const mapped = back.mapResult(at, 1);
        if (mapped.deletedAcross) continue;
        const paragraph = paragraphAt(before.doc.resolve(mapped.pos));
        if (paragraph) found.set(paragraph.pos, paragraph);
      }
    });
  }
  return [...found.values()];
}

function survivingAtom(root: Transaction, pos: number, atom: Node): number | undefined {
  for (let index = 0; index < root.steps.length; index++) {
    const step = root.steps[index]!;
    const mapped = root.mapping.maps[index]!.mapResult(pos, 1);
    if (mapped.deletedAfter) {
      const insertion = step instanceof ReplaceStep && step.from === pos && step.to === pos;
      const gap =
        step instanceof ReplaceAroundStep &&
        step.gapFrom <= pos &&
        pos + atom.nodeSize <= step.gapTo &&
        mapped.pos === step.from + step.insert + pos - step.gapFrom;
      if (!insertion && !gap) return;
    }
    const next = root.docs[index + 1] ?? root.doc;
    const after = next.nodeAt(mapped.pos);
    if (after?.type !== atom.type || after.attrs.value !== atom.attrs.value) return;
    pos = mapped.pos;
  }
  return pos;
}

function keptParagraphBoundary(root: Transaction, paragraph: ParagraphAt): boolean {
  let from = paragraph.pos;
  let to = from + paragraph.node.nodeSize;
  for (let index = 0; index < root.steps.length; index++) {
    const step = root.steps[index]!;
    const opening = root.mapping.maps[index]!.mapResult(from, 1);
    const closing = root.mapping.maps[index]!.mapResult(to, -1);
    let identityRewrite = false;
    if (
      step instanceof ReplaceAroundStep &&
      step.gapFrom === step.from + 1 &&
      step.gapTo === step.to - 1 &&
      step.insert === 1 &&
      step.slice.openStart === 0 &&
      step.slice.openEnd === 0 &&
      step.slice.content.childCount === 1
    ) {
      const before = root.docs[index]!.nodeAt(step.from);
      const after = step.slice.content.firstChild!;
      identityRewrite =
        before?.type === paragraph.node.type &&
        after.type === before.type &&
        before.nodeSize === step.to - step.from &&
        after.content.size === 0 &&
        Object.keys(before.attrs).every(
          (name) => name === "blockId" || before.attrs[name] === after.attrs[name]
        ) &&
        before.marks.length === after.marks.length &&
        before.marks.every((mark, at) => mark.eq(after.marks[at]!));
    }
    // ID stamping rewrites the fitted paragraph's shell but preserves its entire inner gap.
    if (
      (opening.deletedAcross &&
        !(identityRewrite && step instanceof ReplaceAroundStep && from === step.from)) ||
      (closing.deletedBefore &&
        !(identityRewrite && step instanceof ReplaceAroundStep && to === step.to))
    )
      return false;
    from = opening.pos;
    to = closing.pos;
  }
  return true;
}

function restoreInput(
  repair: Transaction,
  root: Transaction,
  splitAt: ReadonlySet<number>
): Transaction {
  const selection = root.selection;
  if (selection instanceof TextSelection) {
    repair.setSelection(
      TextSelection.create(
        repair.doc,
        repair.mapping.map(selection.anchor, splitAt.has(selection.anchor) ? -1 : 1),
        repair.mapping.map(selection.head, splitAt.has(selection.head) ? -1 : 1)
      )
    );
    if (selection.empty) repair.setStoredMarks(root.storedMarks ?? selection.$from.marks());
  } else {
    repair.setSelection(selection.map(repair.doc, repair.mapping));
  }
  return repair;
}

function spreadFor(repair: Transaction, atomPos: number, read: FlowReader): void {
  const $atom = repair.doc.resolve(atomPos);
  if ($atom.node(-1).type.name !== "list_item") return;
  const item = $atom.node(-1);
  if (item.attrs.spread || !read(repair.doc, $atom.before(), "flow").needsSpread) return;
  repair.setNodeAttribute($atom.before(-1), "spread", true);
}

export function separateFlowPrefix(
  before: EditorState,
  root: Transaction,
  facts: HtmlFacts,
  read: FlowReader
): Transaction | undefined {
  let repair: Transaction | undefined;
  const splits = new Set<number>();
  for (const paragraph of changedParagraphs(before, root)) {
    if (!htmlOnly(paragraph.node) || !keptParagraphBoundary(root, paragraph)) continue;
    const oldAtomPos = paragraph.pos + 1;
    const atomPos = survivingAtom(root, oldAtomPos, paragraph.node.firstChild!);
    if (atomPos === undefined) continue;
    const $atom = root.doc.resolve(atomPos);
    if (
      $atom.parent.type !== paragraph.node.type ||
      $atom.parentOffset === 0 ||
      $atom.parentOffset + 1 !== $atom.parent.content.size
    )
      continue;
    const prefix = $atom.parent.content.cut(0, $atom.parentOffset);
    let words = false;
    prefix.forEach((node) => {
      words ||= node.isText;
    });
    if (!words) continue;
    const role = facts.roleAt(before, oldAtomPos);
    if (read(before.doc, paragraph.pos, role).role !== "flow") continue;
    repair ??= EditorState.create({
      schema: before.schema,
      doc: root.doc,
      selection: root.selection,
      storedMarks: root.storedMarks,
    }).tr;
    if (role === "unknown") seedHtmlRole(repair, atomPos, "flow");
    const at = repair.mapping.map(atomPos, 1);
    repair.split(at, 1, [{ type: paragraph.node.type, attrs: paragraph.node.attrs }]);
    splits.add(atomPos);
    const htmlPos = repair.mapping.map(atomPos, 1);
    const from = repair.mapping.map(root.mapping.map(paragraph.pos, -1), -1);
    repair.doc.nodesBetween(from, htmlPos - 1, (node, pos) => {
      if (
        node.type.name === "paragraph" &&
        (!node.attrs.blockId || node.attrs.blockId === paragraph.node.attrs.blockId)
      ) {
        repair!.setNodeAttribute(pos, "blockId", mintBlockId());
      }
      return !node.isTextblock;
    });
    spreadFor(repair, htmlPos, read);
  }
  return repair && restoreInput(repair, root, splits);
}

function spreadInsertedParagraphs(
  before: EditorState,
  root: Transaction,
  facts: HtmlFacts,
  read: FlowReader
): Transaction | undefined {
  let repair: Transaction | undefined;
  for (let index = 0; index < root.steps.length; index++) {
    const step = root.steps[index]!;
    if (
      !(step instanceof ReplaceStep) ||
      step.from !== step.to ||
      step.slice.size === 0 ||
      step.slice.openStart !== 0 ||
      step.slice.openEnd !== 0 ||
      !step.slice.content.content.every((node) => node.type.name === "paragraph")
    )
      continue;
    const mapped = inverseBefore(root, index).mapResult(step.from, 1);
    if (mapped.deletedAcross) continue;
    const $before = before.doc.resolve(mapped.pos);
    const paragraph = $before.nodeAfter;
    if (
      $before.parent.type.name !== "list_item" ||
      !htmlOnly(paragraph) ||
      !keptParagraphBoundary(root, { node: paragraph, pos: mapped.pos })
    )
      continue;
    const atomPos = survivingAtom(root, mapped.pos + 1, paragraph.firstChild!);
    if (atomPos === undefined) continue;
    const remaining = root.mapping.slice(index);
    const $from = root.doc.resolve(remaining.map(step.from, -1));
    const $to = root.doc.resolve(remaining.map(step.from, 1));
    if (
      atomPos !== $to.pos + 1 ||
      $from.parent.type.name !== "list_item" ||
      $from.parent !== $to.parent ||
      !$to.nodeAfter?.eq(paragraph) ||
      $to.parent.attrs.spread
    )
      continue;
    let words = false;
    for (let child = $from.index(); child < $to.index(); child++) {
      const inserted = $from.parent.child(child);
      if (inserted.type.name !== "paragraph") {
        words = false;
        break;
      }
      words ||= inserted.children.some((node) => node.isText);
    }
    if (!words) continue;
    const role = facts.roleAt(before, mapped.pos + 1);
    if (read(before.doc, mapped.pos, role).role !== "flow") continue;
    repair ??= EditorState.create({
      schema: before.schema,
      doc: root.doc,
      selection: root.selection,
      storedMarks: root.storedMarks,
    }).tr;
    spreadFor(repair, atomPos, read);
  }
  if (!repair?.docChanged) return;
  repair.setSelection(root.selection.map(repair.doc, repair.mapping));
  return repair.setStoredMarks(root.storedMarks);
}

function textWasDeleted(root: Transaction, paragraph: ParagraphAt): boolean {
  let deleted = false;
  for (let index = 0; index < root.steps.length; index++) {
    const step = root.steps[index]!;
    if (!(step instanceof ReplaceStep)) continue;
    const back = inverseBefore(root, index);
    const from = back.map(step.from, 1);
    const to = back.map(step.to, -1);
    if (
      from >= paragraph.pos + 1 &&
      to <= paragraph.pos + paragraph.node.nodeSize - 1 &&
      to > from
    ) {
      if (step.slice.size !== 0) return false;
      deleted = true;
    }
  }
  return deleted;
}

function splitAtWordsEnd(before: EditorState, root: Transaction, paragraph: ParagraphAt): boolean {
  const end = paragraph.pos + paragraph.node.nodeSize - 1;
  if (!before.selection.empty || before.selection.from !== end) return false;
  for (let index = 0; index < root.steps.length; index++) {
    const step = root.steps[index]!;
    if (!(step instanceof ReplaceStep) || step.from !== step.to || step.slice.size === 0) continue;
    if (inverseBefore(root, index).map(step.from) !== end) continue;
    let structural = true;
    step.slice.content.descendants((node) => {
      if (node.isText || node.isLeaf) structural = false;
    });
    if (structural) return true;
  }
  return false;
}

export function removeNewEmptyPrefix(
  before: EditorState,
  root: Transaction,
  facts: HtmlFacts,
  read: FlowReader
): Transaction | undefined {
  let repair: Transaction | undefined;
  let removedCaret = false;
  let caretAt: number | undefined;
  for (const paragraph of changedParagraphs(before, root)) {
    if (paragraph.node.content.size === 0) continue;
    const $before = before.doc.resolve(paragraph.pos);
    if ($before.parent.type.name !== "list_item") continue;
    const index = $before.index();
    const html = $before.parent.maybeChild(index + 1);
    if (!htmlOnly(html)) continue;
    const oldAtomPos = paragraph.pos + paragraph.node.nodeSize + 1;
    const atomPos = survivingAtom(root, oldAtomPos, html.firstChild!);
    if (atomPos === undefined) continue;
    const $atom = root.doc.resolve(atomPos);
    const item = $atom.node(-1);
    const empty = item.maybeChild(index);
    if (
      !htmlOnly($atom.parent) ||
      item.type.name !== "list_item" ||
      $atom.index(-1) !== index + 1 ||
      empty?.type.name !== "paragraph" ||
      empty.content.size !== 0
    )
      continue;
    const deleted = textWasDeleted(root, paragraph);
    if (!deleted && !splitAtWordsEnd(before, root, paragraph)) continue;
    if (index > 0) {
      if (!deleted || !keptParagraphBoundary(root, paragraph)) continue;
      let authoredEmpties = true;
      for (let preceding = 0; preceding < index; preceding++) {
        const original = $before.parent.child(preceding);
        if (
          original.type.name !== "paragraph" ||
          original.content.size !== 0 ||
          !original.eq(item.child(preceding))
        ) {
          authoredEmpties = false;
          break;
        }
      }
      if (!authoredEmpties) continue;
    }
    const role = facts.roleAt(before, oldAtomPos);
    if (read(before.doc, oldAtomPos - 1, role).role !== "flow") continue;
    const emptyEnd = $atom.before();
    const emptyPos = emptyEnd - empty.nodeSize;
    if (index > 0) {
      // A second blank can end a bare-marker item; its authored blanks are not ours to remove.
      if (read(root.doc, emptyEnd, role).role === "flow") continue;
      const withoutEmpty = root.doc.replace(emptyPos, emptyEnd, Slice.empty);
      if (read(withoutEmpty, emptyPos, role).role !== "flow") continue;
    }
    repair ??= EditorState.create({
      schema: before.schema,
      doc: root.doc,
      selection: root.selection,
      storedMarks: root.storedMarks,
    }).tr;
    if (role === "unknown") seedHtmlRole(repair, atomPos, "flow");
    if (root.selection.from > emptyPos && root.selection.to < emptyEnd) {
      removedCaret = true;
      caretAt = atomPos;
    }
    repair.delete(repair.mapping.map(emptyPos, 1), repair.mapping.map(emptyEnd, -1));
  }
  if (!repair) return;
  if (removedCaret && caretAt !== undefined) {
    repair.setSelection(TextSelection.create(repair.doc, repair.mapping.map(caretAt, 1)));
    repair.setStoredMarks(root.storedMarks ?? root.selection.$from.marks());
  } else {
    restoreInput(repair, root, new Set());
  }
  return repair;
}

const boundaryKey = new PluginKey("proof-html-flow-boundary");

export function flowHtmlBoundaryPlugin(context: HtmlReadingContext): Plugin {
  const facts: HtmlFacts = { roleAt };
  const read: FlowReader = (doc, paragraphPos, role) =>
    classifyHtmlOccurrence(doc, paragraphPos, { context, role });
  return new Plugin({
    key: boundaryKey,
    appendTransaction(transactions, before, state) {
      if (
        transactions.some((tr) => tr.getMeta(boundaryKey)) ||
        !transactions.some((tr) => tr.docChanged)
      )
        return;
      for (const transaction of transactions) {
        let root = transaction;
        while (root.getMeta("appendedTransaction")) root = root.getMeta("appendedTransaction");
        const sync = root.getMeta(ySyncPluginKey) as
          | { isChangeOrigin?: boolean; isUndoRedoOperation?: boolean }
          | undefined;
        if (
          isADocumentLoad(root) ||
          isHistoryTransaction(root) ||
          (sync?.isChangeOrigin === true && sync.isUndoRedoOperation !== true) ||
          sync?.isUndoRedoOperation === true ||
          root.getMeta("composition") !== undefined
        )
          return;
      }
      const input = before.tr;
      for (const transaction of transactions) {
        for (const step of transaction.steps) input.step(step);
      }
      input.setSelection(Selection.fromJSON(input.doc, state.selection.toJSON()));
      input.setStoredMarks(state.storedMarks);
      const repair =
        separateFlowPrefix(before, input, facts, read) ??
        spreadInsertedParagraphs(before, input, facts, read) ??
        removeNewEmptyPrefix(before, input, facts, read);
      return repair?.setMeta(boundaryKey, true);
    },
  });
}
