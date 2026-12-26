import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import type { MarkRange } from "proof-sdk-upstream/src/editor/plugins/marks";
import { comment, suggestReplace } from "proof-sdk-upstream/src/editor/plugins/marks";
import type { RecordMarkPlacement, SelectionBarActionKind } from "./dispatch-marks";
import { createAskMark } from "./dispatch-marks";
import { blockIdOf } from "./editor/schema/block-ids";

const MARK_TYPE_FOR_KIND: Record<SelectionBarActionKind, string> = {
  ask: "dispatchAsk",
  comment: "proofComment",
  suggest: "proofSuggestion",
};
export const RECORD_MARK_TYPES: ReadonlySet<string> = new Set(Object.values(MARK_TYPE_FOR_KIND));

export interface RetypedMark {
  readonly markId: string;
  readonly placement: RecordMarkPlacement | null;
  readonly quote: string;
}

export interface RetypeRefusal {
  readonly refused: "missing" | "unmarkable";
}

export type RetypeOutcome = RetypedMark | RetypeRefusal;

export interface RemarkRefusal {
  readonly refused:
    | "ambiguous"
    | "gone"
    | "unmarkable"
    | "unplaceable"
    | "unremembered"
    | "unsurrounded";
}

export type RemarkOutcome = RetypedMark | RemarkRefusal;

export function findRecordMark(
  doc: ProseMirrorNode,
  markId: string
): { range: MarkRange; type: string } | null {
  let from = -1;
  let to = -1;
  let type = "";
  let sawText = false;
  doc.descendants((node, pos) => {
    if (!node.isInline) return true;
    const held = node.marks.find(
      (mark) => RECORD_MARK_TYPES.has(mark.type.name) && mark.attrs.id === markId
    );
    if (held === undefined) return true;
    if (from === -1) {
      from = pos;
      type = held.type.name;
    }
    to = pos + node.nodeSize;
    if (node.isText) sawText = true;
    return true;
  });
  return from === -1 || !sawText ? null : { range: { from, to }, type };
}

const recordMarkRemoval = new PluginKey("recordMarkRemoval");
const composerRemoval = Symbol("composer's own record-mark removal");

export function isRecordMarkRemoval(transaction: Transaction): boolean {
  return transaction.getMeta(recordMarkRemoval) === composerRemoval;
}

export function removeRecordMark(view: EditorView, markId: string): boolean {
  let transaction = view.state.tr.setMeta(recordMarkRemoval, composerRemoval);
  view.state.doc.descendants((node, pos) => {
    if (!node.isInline) return true;
    for (const mark of node.marks) {
      if (RECORD_MARK_TYPES.has(mark.type.name) && mark.attrs.id === markId) {
        transaction = transaction.removeMark(pos, pos + node.nodeSize, mark);
      }
    }
    return true;
  });
  if (!transaction.docChanged) return false;
  view.dispatch(transaction);
  return true;
}

function createRecordMark(
  view: EditorView,
  kind: SelectionBarActionKind,
  range: MarkRange,
  quote: string,
  by: string
): string | null {
  if (kind === "comment") return comment(view, quote, by, "", range).id;
  if (kind === "suggest") return suggestReplace(view, quote, by, "", range)?.id ?? null;
  return createAskMark(view, range, by)?.id ?? null;
}

export function retypeMark(
  view: EditorView,
  markId: string,
  kind: SelectionBarActionKind,
  by: string
): RetypeOutcome {
  const held = findRecordMark(view.state.doc, markId);
  if (held === null) return { refused: "missing" };
  const quote = view.state.doc.textBetween(held.range.from, held.range.to, "\n", "\n");
  const placement = placementOf(view.state.doc, held.range, quote);
  if (held.type === MARK_TYPE_FOR_KIND[kind]) return { markId, placement, quote };
  const created = createRecordMark(view, kind, held.range, quote, by);
  if (created === null) return { refused: "unmarkable" };
  removeRecordMark(view, markId);
  return { markId: created, placement, quote };
}

export const QUOTE_CONTEXT_CHARS = 32;

interface Surroundings {
  readonly prefix: string;
  readonly prefixAtBlockStart: boolean;
  readonly suffix: string;
  readonly suffixAtBlockEnd: boolean;
}

const NO_SURROUNDINGS: Surroundings = {
  prefix: "",
  prefixAtBlockStart: false,
  suffix: "",
  suffixAtBlockEnd: false,
};

interface Readings {
  readonly count: number;
  readonly first: MarkRange | undefined;
  readonly surrounded: readonly MarkRange[];
}

interface TextBlock {
  readonly at: number;
  readonly base: number;
  readonly length: number;
}

function blockAt(blocks: readonly TextBlock[], at: number): TextBlock {
  let low = 0;
  let high = blocks.length - 1;
  while (low < high) {
    const middle = (low + high + 1) >> 1;
    if (blocks[middle].at <= at) low = middle;
    else high = middle - 1;
  }
  return blocks[low];
}

function surroundedBy(
  text: string,
  at: number,
  length: number,
  surroundings: Surroundings,
  blocks: readonly TextBlock[]
): boolean {
  const prefixAt = at - surroundings.prefix.length;
  if (prefixAt < 0 || !text.startsWith(surroundings.prefix, prefixAt)) return false;
  if (surroundings.prefixAtBlockStart && blockAt(blocks, prefixAt).at !== prefixAt) return false;
  const suffixAt = at + length;
  if (!text.startsWith(surroundings.suffix, suffixAt)) return false;
  const suffixEnd = suffixAt + surroundings.suffix.length;
  if (!surroundings.suffixAtBlockEnd) return true;
  const block = blockAt(blocks, suffixEnd);
  return block.at + block.length === suffixEnd;
}

function readingsOf(
  text: string,
  quote: string,
  surroundings: Surroundings,
  blocks: readonly TextBlock[]
): Readings {
  const surrounded: MarkRange[] = [];
  let count = 0;
  let first: MarkRange | undefined;
  if (quote === "") return { count, first, surrounded };
  for (let at = text.indexOf(quote); at !== -1; at = text.indexOf(quote, at + 1)) {
    count += 1;
    const matches =
      surrounded.length < 2 && surroundedBy(text, at, quote.length, surroundings, blocks);
    if (first !== undefined && !matches) continue;
    const range = { from: positionIn(blocks, at), to: positionIn(blocks, at + quote.length) };
    first ??= range;
    if (matches) surrounded.push(range);
  }
  return { count, first, surrounded };
}

function textOf(block: ProseMirrorNode): string {
  return block.textBetween(0, block.content.size, "\n", "\n");
}

function documentText(doc: ProseMirrorNode): { blocks: TextBlock[]; text: string } {
  const blocks: TextBlock[] = [];
  let text = "";
  doc.descendants((node, pos) => {
    const leaf = node.isLeaf && !node.isTextblock;
    if (!node.isTextblock && !leaf) return true;
    const own = leaf ? "\n" : textOf(node);
    if (blocks.length > 0) text += "\n";
    blocks.push({ at: text.length, base: leaf ? pos : pos + 1, length: own.length });
    text += own;
    return false;
  });
  return { blocks, text };
}

function positionIn(blocks: readonly TextBlock[], at: number): number {
  const block = blockAt(blocks, at);
  return block.base + Math.min(at - block.at, block.length);
}

export function blockWithId(
  doc: ProseMirrorNode,
  blockId: string
): { base: number; block: ProseMirrorNode } | null {
  let found: { base: number; block: ProseMirrorNode } | null = null;
  doc.descendants((node, pos) => {
    if (found !== null || !node.isBlock) return false;
    if (!node.isTextblock) return true;
    if (blockIdOf(node) === blockId) found = { base: pos + 1, block: node };
    return false;
  });
  return found;
}

export function placementOf(
  doc: ProseMirrorNode,
  range: MarkRange,
  quote: string
): RecordMarkPlacement | null {
  if (quote === "") return null;
  const $start = doc.resolve(range.from);
  if (!$start.parent.isTextblock) return null;
  const base = $start.start();
  const text = textOf($start.parent);
  const offset = range.from - base;
  if (text.slice(offset, offset + quote.length) !== quote) return null;
  const after = offset + quote.length;
  const blocks = [{ at: 0, base, length: text.length }];
  return {
    blockId: blockIdOf($start.parent),
    prefix: text.slice(Math.max(0, offset - QUOTE_CONTEXT_CHARS), offset),
    readings: readingsOf(text, quote, NO_SURROUNDINGS, blocks).count,
    suffix: text.slice(after, after + QUOTE_CONTEXT_CHARS),
  };
}

export function resolveRecordMarkRange(
  state: EditorState,
  markId: string,
  quote: string,
  placement: RecordMarkPlacement | null
): MarkRange | RemarkRefusal {
  const held = findRecordMark(state.doc, markId);
  if (held !== null) return held.range;
  const surroundings: Surroundings =
    placement === null
      ? NO_SURROUNDINGS
      : {
          prefix: placement.prefix,
          prefixAtBlockStart: placement.prefix.length < QUOTE_CONTEXT_CHARS,
          suffix: placement.suffix,
          suffixAtBlockEnd: placement.suffix.length < QUOTE_CONTEXT_CHARS,
        };
  const block =
    placement === null || placement.blockId === null
      ? null
      : blockWithId(state.doc, placement.blockId);
  if (block !== null) {
    const blockText = textOf(block.block);
    const readings = readingsOf(blockText, quote, surroundings, [
      { at: 0, base: block.base, length: blockText.length },
    ]);
    if (readings.surrounded.length > 1) return { refused: "ambiguous" };
    if (readings.surrounded.length === 1) return readings.surrounded[0];
    if (readings.count === 1 && placement?.readings === 1 && readings.first !== undefined) {
      return readings.first;
    }
    if (readings.count > 0) return { refused: "unsurrounded" };
  }
  const { blocks, text } = documentText(state.doc);
  const readings = readingsOf(text, quote, surroundings, blocks);
  if (readings.surrounded.length === 1) return readings.surrounded[0];
  if (readings.surrounded.length > 1 && placement !== null) return { refused: "ambiguous" };
  if (readings.surrounded.length > 1) return { refused: "unremembered" };
  return { refused: readings.count > 0 ? "unplaceable" : "gone" };
}

export function remarkRecordMark(
  view: EditorView,
  markId: string,
  kind: SelectionBarActionKind,
  by: string,
  quote: string,
  placement: RecordMarkPlacement | null
): RemarkOutcome {
  const range = resolveRecordMarkRange(view.state, markId, quote, placement);
  if ("refused" in range) return range;
  const marked = view.state.doc.textBetween(range.from, range.to, "\n", "\n");
  const placed = placementOf(view.state.doc, range, marked);
  const created = createRecordMark(view, kind, range, marked, by);
  if (created === null) return { refused: "unmarkable" };
  removeRecordMark(view, markId);
  return { markId: created, placement: placed, quote: marked };
}
