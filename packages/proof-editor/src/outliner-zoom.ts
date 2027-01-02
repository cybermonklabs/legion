import { isIdPrefix } from "@legion/contracts/dispatch-text-rules";
import { isHistoryTransaction } from "@milkdown/kit/prose/history";
import type { Node } from "@milkdown/kit/prose/model";
import {
  AllSelection,
  type EditorState,
  NodeSelection,
  Plugin,
  PluginKey,
  Selection,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import {
  AddMarkStep,
  AddNodeMarkStep,
  AttrStep,
  Mapping,
  RemoveMarkStep,
  RemoveNodeMarkStep,
  StepMap,
} from "@milkdown/kit/prose/transform";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { ySyncPluginKey } from "y-prosemirror";
import { findBlock } from "./block-pointers";
import { blockIdOf } from "./editor/schema/block-ids";
import { focusView } from "./focus-view";
import {
  OUTLINE_HIDDEN_ATTR,
  OUTLINE_ZOOM_IN_ATTR,
  OUTLINE_ZOOM_OUT_ATTR,
  OUTLINE_ZOOMED_ATTR,
  zoomHides,
} from "./fold-anchor";
import { fragmentDiff, isInlineChange, readingDiff } from "./fragment-diff";
import { firstChildRow, isOutlineList, outlineRowAt, ownsOutlineRows } from "./outliner-row-types";
import { sectionEnd } from "./outliner-structure";
import { PENDING_PICTURE_SETTLE_META } from "./picture-settle-meta";
import { isTheDocumentsOwn } from "./progressive-build";
import { isRecordMarkRemoval } from "./record-mark-retype";
import { asElement } from "./record-mark-target";
import { rowKeys } from "./row-keys";
import { rowIndex, selectedRow, selectedRows, setRowSelection } from "./row-selection";
import { syncSkipsViewState } from "./sync-view-states";
import { isADocumentLoad } from "./table-editing";
import { revealTableRowsAt } from "./table-rows";

export type ZoomHistory = "push" | "replace";

export interface OutlineZoom {
  readonly address?: string;
  readonly documentName: string;
  href(blockId: string | null): string;
  onZoom?(blockId: string | null, history: ZoomHistory): void;
  onShown?(): void;
}

interface Crumb {
  readonly id: string | null;
  readonly pos: number;
  readonly words: string;
}

interface Zoomed {
  readonly pos: number;
  readonly id: string | null;
  readonly from: number;
  readonly to: number;
  readonly outer: number;
  readonly depth: number;
  readonly crumbs: readonly Crumb[];
  readonly decorations: DecorationSet;
  readonly seen: ReadonlySet<string>;
}

interface ZoomState {
  readonly zoomed: Zoomed | undefined;
  readonly awaiting: string | undefined;
  readonly addressChange?: { readonly how: ZoomHistory };
}

type ZoomChange = { to: number | null } | { settle: true };

const ZOOM_ROW_ATTR = "data-outline-zoom-row";
const ZOOM_PATH_ATTR = "data-outline-zoom-path";
const CRUMB_ATTR = "data-outline-crumb";

const rowAttrs = { [OUTLINE_ZOOM_IN_ATTR]: "", [ZOOM_ROW_ATTR]: "" };
const inAttrs = { [OUTLINE_ZOOM_IN_ATTR]: "" };
const topPathAttrs = { [OUTLINE_ZOOM_IN_ATTR]: "", [ZOOM_PATH_ATTR]: "" };
const pathAttrs = { [ZOOM_PATH_ATTR]: "" };
const outAttrs = { [OUTLINE_ZOOM_OUT_ATTR]: "" };

const whole: ZoomState = { zoomed: undefined, awaiting: undefined };

export const outlineZoomKey = new PluginKey<ZoomState>("outline-zoom");

const documentNames = new WeakMap<EditorView, (name: string) => void>();
const zoomSettings = new WeakMap<EditorView, OutlineZoom>();
const markIndexes = new WeakMap<Node, Map<string, number[]>>();
const blockPlaces = new WeakMap<Node, ReadonlyMap<string, number>>();

function rowAt(doc: Node, pos: number): number | undefined {
  const $pos = doc.resolve(pos);
  return (
    outlineRowAt($pos, true)?.pos ?? ($pos.depth === 0 && $pos.nodeAfter !== null ? pos : undefined)
  );
}

function holderAt(doc: Node, pos: number): number | undefined {
  const row = rowAt(doc, pos);
  const node = row === undefined ? null : doc.nodeAt(row);
  if (row === undefined || node === null) return undefined;
  const $row = doc.resolve(row);
  if (
    $row.depth === 0 ||
    !node.isTextblock ||
    node.type.name === "heading" ||
    !ownsOutlineRows($row.parent)
  )
    return row;
  const parentRow = rowIndex(doc).byPosition.get(row)?.parent;
  return parentRow?.node.type.name === "heading" ? parentRow.pos : $row.before();
}

function sectionOf(doc: Node, pos: number): number {
  const node = doc.nodeAt(pos);
  if (node === null) return pos;
  return node.type.name === "heading" ? sectionEnd(doc, pos) : pos + node.nodeSize;
}

function crumbWords(node: Node): string {
  let words = node.isTextblock ? node.textContent : "";
  if (!node.isTextblock) {
    node.descendants((child) => {
      if (words !== "") return false;
      if (!child.isTextblock) return true;
      words = child.textContent;
      return false;
    });
  }
  words = words.replace(/\s+/g, " ").trim();
  return words === "" ? node.type.name.replaceAll("_", " ") : words;
}

function rowId(node: Node): string | null {
  const title = firstChildRow(node) === 1 ? node.firstChild : null;
  return blockIdOf(node) ?? (title ? blockIdOf(title) : null);
}

function crumbsOf(doc: Node, pos: number): Crumb[] {
  const index = rowIndex(doc);
  const end = pos + (doc.nodeAt(pos)?.nodeSize ?? 0);
  const row =
    index.byPosition.get(pos) ?? index.rows.find((inner) => inner.pos > pos && inner.pos < end);
  const crumbs: Crumb[] = [];
  for (let up = row?.parent; up; up = up.parent) {
    crumbs.unshift({ id: rowId(up.node), pos: up.pos, words: crumbWords(up.node) });
  }
  return crumbs;
}

function zoomedAt(
  doc: Node,
  pos: number,
  from = pos,
  to = sectionOf(doc, pos),
  earlier: ReadonlySet<string> = new Set()
): Zoomed | undefined {
  const node = doc.nodeAt(pos);
  if (node === null) return undefined;
  const $pos = doc.resolve(pos);
  const crumbs = crumbsOf(doc, pos);
  const decorations: Decoration[] = [];
  const top = $pos.depth === 0;
  const listStart: unknown = $pos.parent.attrs.order;
  const titleAttrs =
    node.type.name === "list_item" && $pos.parent.type.name === "ordered_list"
      ? {
          ...rowAttrs,
          style: `counter-set: list-item ${(typeof listStart === "number" ? listStart : 1) + $pos.index()}`,
        }
      : rowAttrs;
  if (top) {
    for (let at = from; at < to; ) {
      const size = doc.nodeAt(at)?.nodeSize ?? 0;
      if (size === 0) break;
      decorations.push(Decoration.node(at, at + size, at === pos ? rowAttrs : inAttrs));
      at += size;
    }
  } else {
    for (let depth = 1; depth <= $pos.depth; depth++) {
      const ancestor = $pos.node(depth);
      const start = $pos.before(depth);
      decorations.push(
        Decoration.node(start, start + ancestor.nodeSize, depth === 1 ? topPathAttrs : pathAttrs)
      );
      const innermost = depth === $pos.depth;
      const kept = $pos.index(depth);
      ancestor.forEach((child, offset, index) => {
        const at = start + 1 + offset;
        const shown = innermost ? at >= from && at < to : index === kept;
        const attrs = !shown ? outAttrs : innermost ? (at === pos ? titleAttrs : inAttrs) : null;
        if (attrs !== null) decorations.push(Decoration.node(at, at + child.nodeSize, attrs));
      });
    }
  }
  return {
    pos,
    id: rowId(node),
    from,
    to,
    outer: top ? to : $pos.after(1),
    depth: top ? crumbs.length : 0,
    crumbs,
    decorations: DecorationSet.create(doc, decorations),
    seen: seenIds(doc, from, to, earlier),
  };
}

function seenIds(
  doc: Node,
  from: number,
  to: number,
  earlier: ReadonlySet<string>
): ReadonlySet<string> {
  const seen = new Set<string>();
  for (let at = from; at < to; ) {
    const child = doc.nodeAt(at);
    if (child === null) break;
    const id = rowId(child);
    if (id !== null) seen.add(id);
    at += child.nodeSize;
  }
  const missing = [...earlier].filter((id) => !seen.has(id));
  if (missing.length === 0) return seen;
  const present = blockPlacesIn(doc);
  for (const id of missing) if (!present.has(id)) seen.add(id);
  return seen;
}

function blockPlacesIn(doc: Node): ReadonlyMap<string, number> {
  const cached = blockPlaces.get(doc);
  if (cached !== undefined) return cached;
  const places = new Map<string, number>();
  doc.descendants((node, pos) => {
    const id = blockIdOf(node);
    if (id !== null && !places.has(id)) places.set(id, pos);
  });
  blockPlaces.set(doc, places);
  return places;
}

function withoutReturned(zoomed: Zoomed, doc: Node, from: number, to: number): Zoomed {
  const returned = new Set<string>();
  if (from < to) {
    doc.nodesBetween(from, to, (node) => {
      const id = blockIdOf(node);
      if (id !== null && zoomed.seen.has(id)) returned.add(id);
    });
  }
  if (returned.size === 0) return zoomed;
  return { ...zoomed, seen: new Set([...zoomed.seen].filter((id) => !returned.has(id))) };
}

function uniquePrefix(doc: Node, prefix: string): { id: string; pos: number } | undefined {
  const lower = prefix.toLowerCase();
  let found: { id: string; pos: number } | undefined;
  let twice = false;
  doc.descendants((node, pos) => {
    if (twice) return false;
    const id = blockIdOf(node);
    if (id === null || id === found?.id || !id.toLowerCase().startsWith(lower)) return true;
    if (found !== undefined) twice = true;
    else found = { id, pos };
    return !twice;
  });
  return twice ? undefined : found;
}

function blockAt(
  doc: Node,
  address: string,
  settled: boolean
): { id: string; pos: number } | undefined {
  if (isIdPrefix(address)) return settled ? uniquePrefix(doc, address) : undefined;
  const exact = findBlock(doc, address);
  return exact === null ? undefined : { id: address, pos: exact.pos };
}

function holderOfBlock(doc: Node, id: string): number | undefined {
  const found = findBlock(doc, id);
  return found === null ? undefined : holderAt(doc, found.pos);
}

function addressedHolder(
  doc: Node,
  address: string,
  settled: boolean
): { id: string; holder: number } | undefined {
  const block = blockAt(doc, address, settled);
  if (block === undefined) return undefined;
  const holder = holderAt(doc, block.pos);
  return holder === undefined ? undefined : { id: block.id, holder };
}

function zoomedOnAddress(doc: Node, address: string, settled: boolean): Zoomed | undefined {
  const found = addressedHolder(doc, address, settled);
  return found === undefined ? undefined : zoomedAt(doc, found.holder);
}

function siblingRange(doc: Node, pos: number, from: number, to: number, wasHeading: boolean) {
  const $pos = doc.resolve(pos);
  const end = sectionOf(doc, pos);
  const between = (at: number) => {
    if (at < 0 || at > doc.content.size) return false;
    const $at = doc.resolve(at);
    return $at.depth === $pos.depth && $at.sameParent($pos);
  };
  return {
    from: between(from) && from <= pos ? from : pos,
    to:
      !wasHeading && doc.nodeAt(pos)?.type.name !== "heading" && between(to) && to >= end
        ? to
        : end,
  };
}

function peerRange(before: Node, after: Node, zoom: Zoomed, row: number) {
  const $before = before.resolve(zoom.pos);
  const $after = after.resolve(row);
  const start = before.resolve(zoom.from).index();
  const end = before.resolve(zoom.to).index();
  const at = $before.index();
  const sibling = (index: number) => {
    const id = rowId($before.parent.child(index));
    const found = id === null ? undefined : holderOfBlock(after, id);
    return found !== undefined && after.resolve(found).sameParent($after) ? found : undefined;
  };
  let from = row;
  let to = sectionOf(after, row);
  for (let index = start; index < at; index++) {
    const found = sibling(index);
    if (found !== undefined && found < row) {
      from = found;
      break;
    }
  }
  if (
    before.nodeAt(zoom.pos)?.type.name !== "heading" &&
    after.nodeAt(row)?.type.name !== "heading"
  ) {
    for (let index = end - 1; index > at; index--) {
      const found = sibling(index);
      if (found !== undefined && found >= to) {
        to = found + (after.nodeAt(found)?.nodeSize ?? 0);
        break;
      }
    }
  }
  return { from, to };
}

function survivingAncestor(zoomed: Zoomed, doc: Node): Zoomed | undefined {
  for (let at = zoomed.crumbs.length - 1; at >= 0; at--) {
    const { id } = zoomed.crumbs[at];
    const holder = id === null ? undefined : holderOfBlock(doc, id);
    if (holder !== undefined) return zoomedAt(doc, holder);
  }
  return undefined;
}

function mappedZoom(
  zoomed: Zoomed,
  tr: Transaction,
  before: Node
): { zoomed: Zoomed | undefined; lost: boolean } {
  const after = tr.doc;
  const diff = fragmentDiff(before.content, after.content);
  if (diff === null) return { zoomed, lost: false };
  const { start, endA, endB } = diff;
  const local = !isTheDocumentsOwn(tr);
  const heading = before.nodeAt(zoomed.pos)?.type.name === "heading";
  if (start > zoomed.outer || (start === zoomed.outer && !local && !heading)) {
    return { zoomed: withoutReturned(zoomed, after, start, endB), lost: false };
  }
  const diffMapping = new Mapping([new StepMap([start, endA - start, endB - start])]);
  if (start > zoomed.from && endA < zoomed.to && isInlineChange(before, after, start, endA, endB)) {
    const grown = endB - endA;
    return {
      zoomed: {
        ...zoomed,
        to: zoomed.to + grown,
        outer: zoomed.outer + grown,
        decorations: zoomed.decorations.map(diffMapping, after),
      },
      lost: false,
    };
  }
  const mapping = local ? tr.mapping : diffMapping;
  const mapped = mapping.mapResult(zoomed.pos, 1);
  const node = mapped.deleted ? null : after.nodeAt(mapped.pos);
  const kept = node !== null && (zoomed.id === null || rowId(node) === zoomed.id);
  const row = kept ? mapped.pos : zoomed.id === null ? undefined : holderOfBlock(after, zoomed.id);
  if (row === undefined) return { zoomed: survivingAncestor(zoomed, after), lost: true };
  const range = local
    ? siblingRange(after, row, mapping.map(zoomed.from, -1), mapping.map(zoomed.to, 1), heading)
    : peerRange(before, after, zoomed, row);
  return { zoomed: zoomedAt(after, row, range.from, range.to, zoomed.seen), lost: false };
}

function editsOnlyInside(tr: Transaction, zoomed: Zoomed): boolean {
  let from = zoomed.from;
  let to = zoomed.to;
  for (const step of tr.steps) {
    const map = step.getMap();
    if (step instanceof AddMarkStep || step instanceof RemoveMarkStep) {
      if (step.from < from || step.to > to) return false;
    } else if (
      step instanceof AttrStep ||
      step instanceof AddNodeMarkStep ||
      step instanceof RemoveNodeMarkStep
    ) {
      if (step.pos < from || step.pos >= to) return false;
    }
    let inside = true;
    map.forEach((start, end) => {
      if (start < from || end > to) inside = false;
    });
    if (!inside) return false;
    from = map.map(from, -1);
    to = map.map(to, 1);
  }
  return true;
}

function isUndoOrRedo(tr: Transaction): boolean {
  const sync = tr.getMeta(ySyncPluginKey) as { isUndoRedoOperation?: boolean } | undefined;
  return sync?.isUndoRedoOperation === true || isHistoryTransaction(tr);
}

function identityRange(before: Node, after: Node, zoom: Zoomed, row: number) {
  const range = peerRange(before, after, zoom, row);
  const $row = after.resolve(row);
  const parent = $row.parent;
  const index = $row.index();
  const seen = (child: Node) => {
    const id = rowId(child);
    return id !== null && zoom.seen.has(id);
  };
  let { from, to } = range;
  let at = row;
  for (let back = index - 1; back >= 0; back--) {
    const child = parent.child(back);
    at -= child.nodeSize;
    if (at >= from || seen(child)) from = Math.min(from, at);
    else break;
  }
  const heading =
    before.nodeAt(zoom.pos)?.type.name === "heading" || after.nodeAt(row)?.type.name === "heading";
  if (!heading) {
    let end = row + (after.nodeAt(row)?.nodeSize ?? 0);
    for (let next = index + 1; next < parent.childCount; next++) {
      const child = parent.child(next);
      if (end < to || seen(child)) {
        end += child.nodeSize;
        to = Math.max(to, end);
      } else break;
    }
  }
  return { from, to };
}

function historyRow(tr: Transaction, zoomed: Zoomed): number | undefined {
  if (zoomed.id === null) {
    const mapped = tr.mapping.mapResult(zoomed.pos, 1);
    return mapped.deleted ? undefined : mapped.pos;
  }
  const row = holderOfBlock(tr.doc, zoomed.id);
  if (row !== undefined) return row;
  const node = tr.before.nodeAt(zoomed.pos);
  const title = node !== null && firstChildRow(node) === 1 ? node.firstChild : null;
  const titleId = title === null ? null : blockIdOf(title);
  return titleId === null ? undefined : holderOfBlock(tr.doc, titleId);
}

interface Touched {
  readonly after: boolean;
  readonly end: number;
  readonly pos: number;
}

function ownChange(was: Node, now: Node): boolean {
  const attrs = was.type.name === "heading" ? { ...was.attrs, id: now.attrs.id } : was.attrs;
  if (!now.hasMarkup(was.type, attrs, was.marks)) return true;
  return was.isTextblock && !was.content.eq(now.content);
}

function touchedRows(before: Node, after: Node, start: number, endA: number, endB: number) {
  const touched: Touched[] = [];
  const visit = (doc: Node, other: Node, from: number, to: number, isAfter: boolean) => {
    const places = blockPlacesIn(other);
    doc.nodesBetween(from, to, (node, pos) => {
      if (!node.isBlock) return false;
      const id = isOutlineList(node) ? null : blockIdOf(node);
      if (id === null) return !node.isTextblock;
      const at = places.get(id);
      const twin = at === undefined ? null : other.nodeAt(at);
      if (at === undefined || twin === null) {
        touched.push({ after: isAfter, end: pos + node.nodeSize, pos });
      } else if (isAfter && ownChange(twin, node)) {
        touched.push({ after: true, end: pos + node.nodeSize, pos });
      } else if (!isAfter && ownChange(node, twin)) {
        touched.push({ after: true, end: at + twin.nodeSize, pos: at });
      }
      return !node.isTextblock;
    });
  };
  visit(before, after, start, endA, false);
  visit(after, before, start, endB, true);
  return touched;
}

function historyZoom(tr: Transaction, zoomed: Zoomed): Zoomed | null | undefined {
  const diff = readingDiff(tr.before.content, tr.doc.content);
  if (diff === null) return undefined;
  const { start, endA, endB } = diff;
  const row = historyRow(tr, zoomed);
  if (row === undefined) {
    const outside = isTheDocumentsOwn(tr)
      ? start < zoomed.from || endA > zoomed.to
      : !editsOnlyInside(tr, zoomed);
    return outside ? null : undefined;
  }
  const range = identityRange(tr.before, tr.doc, zoomed, row);
  const inside = ({ after, end, pos }: Touched) =>
    after ? pos >= range.from && end <= range.to : pos >= zoomed.from && end <= zoomed.to;
  if (!touchedRows(tr.before, tr.doc, start, endA, endB).every(inside)) return null;
  return zoomedAt(tr.doc, row, range.from, range.to, zoomed.seen);
}

function clampedSelection(state: EditorState, zoomed: Zoomed): Selection | undefined {
  const { doc, selection } = state;
  const { from, to } = zoomed;
  if (
    !(selection instanceof AllSelection) &&
    selection.from >= from &&
    selection.to <= to &&
    (!selection.empty || selection.from < to)
  )
    return undefined;
  const within = (found: Selection | null) =>
    found !== null && found.from >= from && found.to <= to ? found : null;
  const row = doc.nodeAt(zoomed.pos);
  const onRow =
    row !== null && NodeSelection.isSelectable(row) ? NodeSelection.create(doc, zoomed.pos) : null;
  const first =
    within(Selection.findFrom(doc.resolve(from), 1, true)) ??
    within(Selection.findFrom(doc.resolve(from), 1)) ??
    onRow;
  const last =
    within(Selection.findFrom(doc.resolve(to), -1, true)) ??
    within(Selection.findFrom(doc.resolve(to), -1)) ??
    onRow;
  if (first === null || last === null) return undefined;
  if (!(first instanceof TextSelection) || !(last instanceof TextSelection)) return first;
  if (selection instanceof AllSelection) return TextSelection.between(first.$from, last.$to);
  const clamp = (pos: number) => (pos <= from ? first.from : pos >= to ? last.to : pos);
  const anchor = clamp(selection.anchor);
  const head = clamp(selection.head);
  return TextSelection.between(doc.resolve(anchor), doc.resolve(head));
}

function markPositions(doc: Node, markId: string): readonly number[] | undefined {
  let index = markIndexes.get(doc);
  if (index === undefined) {
    const found = new Map<string, number[]>();
    doc.descendants((node, pos) => {
      for (const mark of node.marks) {
        const id: unknown = mark.attrs.id;
        if (typeof id !== "string") continue;
        const positions = found.get(id);
        if (positions === undefined) found.set(id, [pos]);
        else positions.push(pos);
      }
      return true;
    });
    markIndexes.set(doc, found);
    index = found;
  }
  return index.get(markId);
}

export function zoomedBlockId(state: EditorState): string | null {
  return outlineZoomKey.getState(state)?.zoomed?.id ?? null;
}

export function zoomActive(state: EditorState): boolean {
  const zoom = outlineZoomKey.getState(state);
  return zoom?.zoomed !== undefined || zoom?.awaiting !== undefined;
}

export interface ZoomRange {
  readonly row: number;
  readonly from: number;
  readonly to: number;
}

export function zoomedRange(state: EditorState): ZoomRange | undefined {
  const zoomed = outlineZoomKey.getState(state)?.zoomed;
  return zoomed === undefined ? undefined : { row: zoomed.pos, from: zoomed.from, to: zoomed.to };
}

export function zoomKeepsRow(state: EditorState, pos: number): boolean {
  const zoomed = outlineZoomKey.getState(state)?.zoomed;
  return zoomed === undefined || (pos >= zoomed.from && pos < zoomed.to);
}

export function zoomShows(
  state: EditorState,
  blockId: string | null,
  markId: string | null
): boolean {
  const zoom = outlineZoomKey.getState(state);
  if (zoom === undefined || (zoom.zoomed === undefined && zoom.awaiting === undefined)) return true;
  const { zoomed } = zoom;
  if (zoomed === undefined) return false;
  const inside = (at: number) => at >= zoomed.from && at < zoomed.to;
  const marks = markId === null ? undefined : markPositions(state.doc, markId);
  if (marks !== undefined) return marks.some(inside);
  const block = blockId === null ? null : findBlock(state.doc, blockId);
  return block !== null && inside(block.pos);
}

function dispatchZoom(view: EditorView, change: ZoomChange): void {
  view.dispatch(view.state.tr.setMeta(outlineZoomKey, change).setMeta("addToHistory", false));
}

function zoomTo(view: EditorView, pos: number | null): void {
  const zoom = outlineZoomKey.getState(view.state);
  if (zoom?.awaiting === undefined && (zoom?.zoomed?.pos ?? null) === pos) return;
  dispatchZoom(view, { to: pos });
}

function zoomAsReader(view: EditorView, pos: number | null): boolean {
  const zoom = view.isDestroyed ? undefined : outlineZoomKey.getState(view.state);
  if (zoom === undefined) return false;
  const before = zoom.zoomed;
  if (pos === null && before === undefined) return false;
  zoomTo(view, pos);
  const after = outlineZoomKey.getState(view.state)?.zoomed;
  const shown =
    after === undefined
      ? before === undefined
        ? null
        : view.nodeDOM(before.pos)
      : view.dom.previousElementSibling;
  asElement(shown)?.scrollIntoView?.({ block: "nearest" });
  if (before?.pos !== after?.pos && (after === undefined || after.id !== null))
    zoomSettings.get(view)?.onZoom?.(after?.id ?? null, "push");
  return true;
}

export function zoomIntoRow(view: EditorView, pos: number): boolean {
  const row = holderAt(view.state.doc, pos);
  return row !== undefined && zoomAsReader(view, row);
}

export function zoomOutOneLevel(view: EditorView): boolean {
  const zoomed = outlineZoomKey.getState(view.state)?.zoomed;
  if (zoomed === undefined) return false;
  const above = zoomed.crumbs.at(-1);
  const holder = above?.id ? holderOfBlock(view.state.doc, above.id) : undefined;
  return zoomAsReader(view, holder ?? above?.pos ?? null);
}

export function zoomToAddress(view: EditorView, address: string | null): string | null {
  if (view.isDestroyed || outlineZoomKey.getState(view.state) === undefined) return null;
  const found = address === null ? undefined : addressedHolder(view.state.doc, address, true);
  zoomTo(view, found?.holder ?? null);
  return found?.id ?? null;
}

export function settleZoom(view: EditorView): void {
  if (view.isDestroyed || outlineZoomKey.getState(view.state)?.awaiting === undefined) return;
  dispatchZoom(view, { settle: true });
}

export function revealZoomAt(view: EditorView, element: Element): void {
  if (!zoomHides(element)) return;
  const pos = view.posAtDOM(element, 0);
  zoomAsReader(view, holderAt(view.state.doc, pos) ?? null);
}

export function setZoomDocumentName(view: EditorView, name: string): void {
  documentNames.get(view)?.(name);
}

function selectRowAt(view: EditorView, before: Zoomed | undefined): void {
  if (view.isDestroyed) return;
  if (!view.hasFocus()) focusView(view);
  if (view.isDestroyed) return;
  const { state } = view;
  const { rows, byId, byPosition } = rowIndex(state.doc);
  const folded = (pos: number) =>
    asElement(view.nodeDOM(pos))?.closest(`[${OUTLINE_HIDDEN_ATTR}]`) != null;
  const zoomed = outlineZoomKey.getState(state)?.zoomed;
  let row = zoomed === undefined ? undefined : byPosition.get(zoomed.pos);
  if (row === undefined && before !== undefined) {
    if (before.id !== null) {
      row = byId.get(before.id);
      const container =
        row === undefined && zoomed === undefined ? findBlock(state.doc, before.id) : null;
      if (container !== null) {
        const end = container.pos + container.node.nodeSize;
        const contained = rows.filter(({ pos }) => pos > container.pos && pos < end);
        row = contained.find(({ pos }) => !folded(pos)) ?? contained[0];
      }
    }
    for (let index = before.crumbs.length - 1; index >= 0 && row === undefined; index--) {
      const { id } = before.crumbs[index];
      if (id !== null) row = byId.get(id);
    }
    if (row === undefined) {
      const near = rowAt(state.doc, state.selection.from);
      if (near !== undefined) row = byPosition.get(near);
    }
  }
  if (row !== undefined) {
    let at = rows.indexOf(row);
    while (at > 0 && folded(row.pos)) {
      at--;
      row = rows[at];
    }
    if (zoomed === undefined && row.pos !== before?.pos)
      asElement(view.nodeDOM(row.pos))?.scrollIntoView?.({ block: "nearest" });
  }
  view.dispatch(
    setRowSelection(state.tr, row === undefined ? [] : [row]).setMeta("addToHistory", false)
  );
}

interface DrawnCrumb {
  readonly crumb: Crumb;
  readonly step: HTMLElement;
  readonly link: HTMLAnchorElement;
}

function crumbLine(view: EditorView, settings: OutlineZoom) {
  const page = view.dom.ownerDocument;
  const line = page.createElement("nav");
  line.className = "proof-outline-crumbs";
  line.setAttribute("aria-label", "Path");
  line.setAttribute("data-outline-crumbs", "");
  line.hidden = true;
  let documentName = settings.documentName;
  const crumbOf = new WeakMap<Element, Crumb | null>();
  let coveredFocus: Crumb | undefined;
  line.addEventListener("focusout", () => {
    coveredFocus = undefined;
  });
  line.addEventListener("mousedown", (event) => {
    if (asElement(event.target)?.closest(`[${CRUMB_ATTR}]`)) event.preventDefault();
  });
  line.addEventListener("click", (event) => {
    const link = asElement(event.target)?.closest(`[${CRUMB_ATTR}]`);
    if (link == null) return;
    const crumb = crumbOf.get(link);
    if (
      crumb === undefined ||
      event.button !== 0 ||
      event.metaKey ||
      event.ctrlKey ||
      event.shiftKey ||
      event.altKey
    )
      return;
    event.preventDefault();
    if (view.isDestroyed || line.hidden || !line.contains(link) || link.hasAttribute("hidden"))
      return;
    const held = event.detail === 0 && view.root.activeElement === link;
    const { state } = view;
    const before = outlineZoomKey.getState(state)?.zoomed;
    const { doc } = state;
    const holder =
      crumb === null
        ? null
        : crumb.id === null
          ? holderAt(doc, crumb.pos)
          : holderOfBlock(doc, crumb.id);
    if (holder === undefined) {
      if (held) focusView(view);
      return;
    }
    if (zoomAsReader(view, holder) && held) selectRowAt(view, before);
  });
  const step = () => {
    const mark = page.createElement("span");
    mark.setAttribute("aria-hidden", "true");
    mark.textContent = "›";
    return mark;
  };
  const linkTo = (crumb: Crumb | null, words: string) => {
    const link = page.createElement("a");
    link.href = settings.href(crumb?.id ?? null);
    link.setAttribute(CRUMB_ATTR, crumb?.id ?? "");
    link.textContent = words;
    link.title = words;
    crumbOf.set(link, crumb);
    return link;
  };
  const show = (shown: boolean, ...elements: HTMLElement[]) => {
    for (const element of elements) element.hidden = !shown;
  };
  let drawn:
    | {
        readonly crumbs: readonly Crumb[];
        readonly rows: readonly DrawnCrumb[];
        readonly documentLink: HTMLAnchorElement;
        readonly more: { readonly step: HTMLElement; readonly link: HTMLAnchorElement };
      }
    | undefined;
  let width = -1;
  const keepFocus = (change: () => void) => {
    const active = view.root.activeElement;
    const held =
      active !== null && line.contains(active)
        ? ((active === drawn?.more.link ? coveredFocus : undefined) ?? crumbOf.get(active))
        : undefined;
    change();
    if (held === undefined || view.isDestroyed) return;
    const focused = view.root.activeElement;
    if (focused !== active && focused !== null && focused !== page.body) return;
    const oldRow =
      held === null
        ? undefined
        : drawn?.rows.find(({ crumb }) =>
            held.id === null ? crumb.id === null && crumb.pos === held.pos : crumb.id === held.id
          );
    const target =
      held === null ? drawn?.documentLink : oldRow?.link.hidden ? drawn?.more.link : oldRow?.link;
    if (target === undefined) {
      coveredFocus = undefined;
      focusView(view);
      return;
    }
    if (target !== focused) target.focus({ preventScroll: true });
    coveredFocus =
      target === drawn?.more.link && view.root.activeElement === target && held !== null
        ? held
        : undefined;
  };
  const fit = () => {
    const path = drawn;
    const visibleWidth = line.clientWidth;
    width = visibleWidth;
    if (path === undefined || visibleWidth === 0 || path.rows.length < 2) return;
    const { more, rows } = path;
    show(false, more.step, more.link);
    for (const row of rows) show(true, row.step, row.link);
    if (line.scrollWidth <= visibleWidth) return;
    show(true, more.step, more.link);
    const folded: DrawnCrumb[] = [];
    for (const row of rows.slice(0, -1)) {
      show(false, row.step, row.link);
      folded.push(row);
      if (line.scrollWidth <= visibleWidth) break;
    }
    const deepest = folded.at(-1);
    if (deepest === undefined || path !== drawn) return;
    const names = folded.map(({ crumb }) => crumb.words).join(" › ");
    more.link.setAttribute("href", deepest.link.getAttribute("href") ?? "");
    more.link.setAttribute(CRUMB_ATTR, deepest.crumb.id ?? "");
    more.link.title = names;
    more.link.setAttribute("aria-label", names);
    crumbOf.set(more.link, deepest.crumb);
  };
  const draw = (crumbs: readonly Crumb[] | undefined) =>
    keepFocus(() => {
      if (!line.isConnected) view.dom.before(line);
      line.hidden = crumbs === undefined;
      if (crumbs === undefined) {
        drawn = undefined;
        line.replaceChildren();
        return;
      }
      const documentLink = linkTo(null, documentName);
      const more = { step: step(), link: linkTo(null, "…") };
      show(false, more.step, more.link);
      const rows = crumbs.map((crumb) => ({
        crumb,
        step: step(),
        link: linkTo(crumb, crumb.words),
      }));
      drawn = { crumbs, documentLink, more, rows };
      line.replaceChildren(
        documentLink,
        more.step,
        more.link,
        ...rows.flatMap(({ step, link }) => [step, link])
      );
      fit();
    });
  const Observer = page.defaultView?.ResizeObserver;
  const resizes =
    Observer === undefined
      ? undefined
      : new Observer(() => {
          if (!line.hidden && line.clientWidth !== width) keepFocus(fit);
        });
  resizes?.observe(line);
  documentNames.set(view, (name) => {
    if (name === documentName) return;
    documentName = name;
    draw(drawn?.crumbs);
  });
  const update = (state: EditorState) => {
    const crumbs = outlineZoomKey.getState(state)?.zoomed?.crumbs;
    if (crumbs !== drawn?.crumbs) draw(crumbs);
  };
  update(view.state);
  return {
    update,
    destroy: () => {
      resizes?.disconnect();
      documentNames.delete(view);
      line.remove();
    },
  };
}

function shownChanged(before: ZoomState | undefined, after: ZoomState | undefined): boolean {
  const was = before?.zoomed;
  const is = after?.zoomed;
  if ((before?.awaiting === undefined) !== (after?.awaiting === undefined)) return true;
  if (was === undefined || is === undefined) return was !== is;
  return (
    was.id !== is.id ||
    was.from !== is.from ||
    was.pos !== is.pos ||
    (was.to !== is.to && was.crumbs !== is.crumbs)
  );
}

function zoomView(view: EditorView, settings: OutlineZoom) {
  syncSkipsViewState(view, outlineZoomKey);
  zoomSettings.set(view, settings);
  const crumbs = crumbLine(view, settings);
  return {
    update(updated: EditorView, previous: EditorState) {
      crumbs.update(updated.state);
      const before = outlineZoomKey.getState(previous);
      const after = outlineZoomKey.getState(updated.state);
      if (before === after) return;
      if (after?.addressChange !== undefined && after.addressChange !== before?.addressChange) {
        settings.onZoom?.(after.zoomed?.id ?? null, after.addressChange.how);
      }
      if (shownChanged(before, after)) settings.onShown?.();
      if (before?.awaiting !== undefined && after?.awaiting === undefined && after?.zoomed) {
        const block = blockAt(updated.state.doc, before.awaiting, true);
        const element = block === undefined ? null : updated.nodeDOM(block.pos);
        if (element?.nodeType === 1) revealTableRowsAt(element as Element);
      }
    },
    destroy() {
      zoomSettings.delete(view);
      crumbs.destroy();
    },
  };
}

export function outlinerZoomPlugin(settings: OutlineZoom) {
  return $prose(
    () =>
      new Plugin<ZoomState>({
        key: outlineZoomKey,
        state: {
          init: () =>
            settings.address === undefined ? whole : { ...whole, awaiting: settings.address },
          apply(tr, previous, oldState) {
            const change = tr.getMeta(outlineZoomKey) as ZoomChange | undefined;
            if (change !== undefined && "to" in change) {
              const zoomed = change.to === null ? undefined : zoomedAt(tr.doc, change.to);
              return { ...previous, zoomed, awaiting: undefined };
            }
            if (change !== undefined) {
              const zoomed =
                previous.awaiting === undefined
                  ? previous.zoomed
                  : zoomedOnAddress(tr.doc, previous.awaiting, true);
              return { ...previous, zoomed, awaiting: undefined };
            }
            if (!tr.docChanged) return previous;
            if (previous.awaiting !== undefined) {
              const zoomed = zoomedOnAddress(tr.doc, previous.awaiting, false);
              return zoomed === undefined ? previous : { ...previous, zoomed, awaiting: undefined };
            }
            if (previous.zoomed === undefined) return previous;
            if (isUndoOrRedo(tr)) {
              const next = historyZoom(tr, previous.zoomed);
              if (next === null) return { ...whole, addressChange: { how: "push" } };
              if (next !== undefined) {
                const moved = next.id !== previous.zoomed.id;
                return {
                  ...previous,
                  zoomed: next,
                  addressChange: moved ? { how: "replace" } : previous.addressChange,
                };
              }
            }
            const next = mappedZoom(previous.zoomed, tr, oldState.doc);
            if (next.zoomed === previous.zoomed) return previous;
            return {
              ...previous,
              zoomed: next.zoomed,
              addressChange: next.lost ? { how: "replace" } : previous.addressChange,
            };
          },
        },
        filterTransaction(tr, state) {
          const zoomed = outlineZoomKey.getState(state)?.zoomed;
          if (
            zoomed === undefined ||
            !tr.docChanged ||
            isTheDocumentsOwn(tr) ||
            isUndoOrRedo(tr) ||
            isADocumentLoad(tr) ||
            isRecordMarkRemoval(tr) ||
            tr.getMeta(PENDING_PICTURE_SETTLE_META) !== undefined ||
            tr.getMeta("appendedTransaction") !== undefined
          )
            return true;
          return editsOnlyInside(tr, zoomed);
        },
        appendTransaction(_transactions, _before, state) {
          const zoomed = outlineZoomKey.getState(state)?.zoomed;
          if (zoomed === undefined) return null;
          const rows = selectedRows(state);
          const inside = rows.filter(({ pos }) => zoomKeepsRow(state, pos));
          if (inside.length !== rows.length)
            return setRowSelection(state.tr, inside).setMeta("addToHistory", false);
          const next = clampedSelection(state, zoomed);
          return next === undefined
            ? null
            : state.tr.setSelection(next).setMeta("addToHistory", false);
        },
        view: (view) => zoomView(view, settings),
        props: {
          attributes(state): Record<string, string> {
            const zoom = outlineZoomKey.getState(state);
            if (zoom?.zoomed === undefined && zoom?.awaiting === undefined) return {};
            return {
              [OUTLINE_ZOOMED_ATTR]: "",
              style: `--outline-zoom-depth: ${zoom.zoomed?.depth ?? 0}`,
            };
          },
          decorations: (state) => outlineZoomKey.getState(state)?.zoomed?.decorations ?? null,
          handleDOMEvents: {
            keydown(view, event) {
              if (
                event.defaultPrevented ||
                event.metaKey ||
                event.ctrlKey ||
                event.altKey ||
                event.isComposing ||
                view.composing
              )
                return false;
              const row = selectedRow(view.state);
              if (row === undefined) return false;
              const zoomed =
                event.key === rowKeys.zoomIn.key
                  ? zoomIntoRow(view, row)
                  : event.key === rowKeys.zoomOut.key && zoomOutOneLevel(view);
              if (zoomed) event.preventDefault();
              return zoomed;
            },
          },
        },
      })
  );
}
