import type { Node } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import type { Mappable } from "@milkdown/kit/prose/transform";
import { Decoration, DecorationSet } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { fragmentDiff } from "./fragment-diff";
import {
  firstChildRow,
  isOutlineList,
  OUTLINE_FOLDABLE_ATTR,
  OUTLINE_ROW_ATTR,
  ownsOutlineRows,
  UNINDENTED_PARAGRAPH_CLASS,
} from "./outliner-row-types";

interface RowDecoration extends Decoration {
  copy(from: number, to: number): RowDecoration;
}

interface Row {
  readonly span: RowDecoration;
  readonly section: readonly number[];
  readonly nextLevel: number | undefined;
  readonly nested: RowDecorations | undefined;
}

type DecorationTree = readonly (number | RowDecorations)[];

const DecorationSetFromChildren = DecorationSet as unknown as new (
  local: readonly Decoration[],
  children: DecorationTree
) => DecorationSet;

class RowDecorations extends DecorationSetFromChildren {
  private readonly nestedByOffset: ReadonlyMap<number, RowDecorations> | undefined;

  constructor(readonly rows: readonly Row[]) {
    const local: Decoration[] = [];
    const children: (number | RowDecorations)[] = [];
    let nestedByOffset: Map<number, RowDecorations> | undefined;
    for (const { span, nested } of rows) {
      local.push(span);
      if (nested?.rows.length) {
        children.push(span.from, span.to, nested);
        nestedByOffset ??= new Map();
        nestedByOffset.set(span.from, nested);
      }
    }
    super(local, children);
    this.nestedByOffset = nestedByOffset;
  }

  override forChild(offset: number): DecorationSet {
    return this.nestedByOffset?.get(offset) ?? DecorationSet.empty;
  }
}

const emptyRows = new RowDecorations([]);

interface PreviousRows {
  readonly node: Node;
  readonly decorations: RowDecorations;
  readonly start: number;
  readonly inverse: Mappable;
}

const noHeadings: readonly number[] = [];

function sameSection(a: readonly number[], b: readonly number[]): boolean {
  return a === b || (a.length === b.length && a.every((level, i) => level === b[i]));
}

function rowWithRange(row: Row, from: number, to: number, nested = row.nested): Row {
  const { span } = row;
  const mapped = span.from === from && span.to === to ? span : span.copy(from, to);
  if (mapped === span && nested === row.nested) return row;
  return { ...row, span: mapped, nested };
}

function rowIndexAt(rows: readonly Row[], offset: number): number {
  let left = 0;
  let right = rows.length;
  while (left < right) {
    const mid = (left + right) >>> 1;
    const from = rows[mid].span.from;
    if (from === offset) return mid;
    if (from < offset) left = mid + 1;
    else right = mid;
  }
  return -1;
}

function levelOf(node: Node | null): number | undefined {
  return node?.type.name === "heading" ? node.attrs.level : undefined;
}

function inlineChange(
  before: Node,
  after: Node,
  start: number,
  endA: number,
  endB: number
): boolean {
  const left = before.resolve(start);
  const right = after.resolve(start);
  return (
    left.parent.isTextblock &&
    right.parent.sameMarkup(left.parent) &&
    left.sameParent(before.resolve(endA)) &&
    right.sameParent(after.resolve(endB))
  );
}

const outlineRowsKey = new PluginKey<RowDecorations>("outline-rows");

export function hasOutlineRows(state: EditorState): boolean {
  return outlineRowsKey.get(state) !== undefined;
}

export const outlinerRowsPlugin = $prose(() => {
  const byParent = new WeakMap<Node, RowDecorations>();
  const appearances = new Map<string, RowDecoration>();

  function mapText(
    parent: Node,
    previous: RowDecorations,
    start: number,
    end: number,
    delta: number
  ): RowDecorations {
    const rows = previous.rows.map((row) => {
      const { span, nested } = row;
      if (span.to <= start) return row;
      if (span.from >= end) return rowWithRange(row, span.from + delta, span.to + delta);
      let mapped = nested;
      if (nested) {
        const { node } = parent.childAfter(span.from);
        if (node) mapped = mapText(node, nested, start - span.from - 1, end - span.from - 1, delta);
      }
      return rowWithRange(row, span.from, span.to + delta, mapped);
    });
    const decorations = delta === 0 ? previous : new RowDecorations(rows);
    byParent.set(parent, decorations);
    return decorations;
  }

  function draw(parent: Node, previous?: PreviousRows, absoluteStart = 0): RowDecorations {
    if (parent.inlineContent) return emptyRows;
    const cached = byParent.get(parent);
    if (cached) return cached;
    const before = previous?.node.type === parent.type ? previous : undefined;
    const diff = before && fragmentDiff(before.node.content, parent.content);
    if (before && !diff) {
      byParent.set(parent, before.decorations);
      return before.decorations;
    }
    if (before && diff && inlineChange(before.node, parent, diff.start, diff.endA, diff.endB))
      return mapText(parent, before.decorations, diff.start, diff.endA, diff.endB - diff.endA);

    const first = firstChildRow(parent);
    const oldFirst = before ? firstChildRow(before.node) : 0;
    const oldRows = before?.decorations.rows ?? [];
    const prefix =
      diff && first === oldFirst ? Math.max(0, parent.childAfter(diff.start).index - first - 1) : 0;
    const rows = oldRows.slice(0, prefix);
    let section = rows.at(-1)?.section ?? noHeadings;
    let offset = rows.at(-1)?.span.to ?? (first ? parent.child(0).nodeSize : 0);
    const childRows = ownsOutlineRows(parent);

    for (let index = first + prefix; index < parent.childCount; index++) {
      if (diff && offset >= diff.endB) {
        const oldIndex = oldRows.length - (parent.childCount - index);
        if (oldIndex >= 0 && sameSection(section, oldRows[oldIndex - 1]?.section ?? noHeadings)) {
          const delta = diff.endB - diff.endA;
          for (let i = oldIndex; i < oldRows.length; i++) {
            const row = oldRows[i];
            rows.push(rowWithRange(row, row.span.from + delta, row.span.to + delta));
          }
          break;
        }
      }

      const node = parent.child(index);
      const end = offset + node.nodeSize;
      const oldIndex = before
        ? rowIndexAt(oldRows, before.inverse.map(absoluteStart + offset, 1) - before.start)
        : -1;
      const old = oldRows[oldIndex];
      const oldNode = old && before?.node.child(oldFirst + oldIndex);
      const level = levelOf(node);
      const next = level === undefined ? null : parent.maybeChild(index + 1);
      const nextLevel = next ? (levelOf(next) ?? Infinity) : undefined;
      if (
        old &&
        node === oldNode &&
        nextLevel === old.nextLevel &&
        sameSection(section, oldRows[oldIndex - 1]?.section ?? noHeadings)
      ) {
        rows.push(rowWithRange(old, offset, end));
        section = old.section;
        offset = end;
        continue;
      }

      let depth = section.length;
      while (level !== undefined && depth > 0 && section[depth - 1] >= level) depth--;
      const list = isOutlineList(node);
      const ownsRows = ownsOutlineRows(node);
      const foldable =
        level !== undefined
          ? nextLevel !== undefined && nextLevel > level
          : ownsRows && node.childCount > firstChildRow(node);
      const kind = list ? "" : node.type.name;
      const key = `${kind}/${depth}/${childRows}/${foldable}`;
      let appearance = appearances.get(key);
      if (!appearance) {
        const attrs: Record<string, string> = { "data-outline-depth": String(depth) };
        if (!list) attrs[OUTLINE_ROW_ATTR] = kind;
        if (childRows) attrs["data-outline-child"] = "";
        if (!childRows && kind === "paragraph" && depth === 0)
          attrs.class = UNINDENTED_PARAGRAPH_CLASS;
        if (foldable) attrs[OUTLINE_FOLDABLE_ATTR] = "";
        appearance = Decoration.node(0, 1, attrs, { key }) as RowDecoration;
        appearances.set(key, appearance);
      }
      let nested: RowDecorations | undefined;
      if (list || ownsRows) {
        const prior =
          before && old?.nested && oldNode
            ? {
                node: oldNode,
                decorations: old.nested,
                start: before.start + old.span.from + 1,
                inverse: before.inverse,
              }
            : undefined;
        nested = draw(node, prior, absoluteStart + offset + 1);
      }
      if (level !== undefined) section = [...section.slice(0, depth), level];
      const span =
        old?.span.spec === appearance.spec && old.span.from === offset && old.span.to === end
          ? old.span
          : appearance.copy(offset, end);
      rows.push({ span, section, nextLevel, nested });
      offset = end;
    }
    const decorations = new RowDecorations(rows);
    byParent.set(parent, decorations);
    return decorations;
  }

  return new Plugin<RowDecorations>({
    key: outlineRowsKey,
    state: {
      init: (_config, state) => draw(state.doc),
      apply(tr, previous, state) {
        if (!tr.docChanged) return previous;
        return draw(tr.doc, {
          node: state.doc,
          decorations: previous,
          start: 0,
          inverse: tr.mapping.invert(),
        });
      },
    },
    props: {
      decorations(state) {
        return this.getState(state);
      },
    },
  });
});
