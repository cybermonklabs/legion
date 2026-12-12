/**
 * Names overflowing scroll boxes inside the editor using ProseMirror's own decoration mechanism.
 * Writing attributes directly into ProseMirror-managed DOM from outside makes ProseMirror read
 * the mutation as a document edit, so tables take `aria-label` via `Decoration.node` while they
 * scroll and overflow, keeping their native `table` role and writing no `tabindex`. A node view
 * names a scroll box of its own drawing directly (`syncScrollBoxName`), since its
 * `ignoreMutation` reads no edit there. A node decoration's attributes land on the root of the
 * node's DOM, so a table that a node view frames below that root (`AnchoredNodeView`) takes its
 * name through the decoration's spec instead, and the view draws it on the table
 * (`framedTableName`).
 */

import type { EditorState } from "@milkdown/kit/prose/state";
import { Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";

/** Accessible names a host gives boxes in the editor that scroll sideways while their content
 *  runs past their box. Without a name for a kind, the editor leaves boxes of that kind unnamed. */
export interface ScrollerLabels {
  readonly code?: string;
  readonly diagram?: string;
  /** A display formula's drawing; an inline formula's never scrolls, so it takes no name. */
  readonly formula?: string;
  readonly table?: string;
}

/** Whether `element`'s content runs past its box on either axis, so it has somewhere to scroll. */
function overflows(element: Element): boolean {
  return element.scrollWidth > element.clientWidth || element.scrollHeight > element.clientHeight;
}

/** Gives `element` `role="region"` and `label` while it is `shown` and its content overflows,
 *  and removes both once it fits, is hidden, or has no label. It reads no layout unless it is
 *  shown with a label. */
export function syncScrollBoxName(
  element: HTMLElement,
  label: string | undefined,
  shown: boolean
): void {
  if (label !== undefined && label !== "" && shown && overflows(element)) {
    if (element.getAttribute("aria-label") !== label) element.setAttribute("aria-label", label);
    if (element.getAttribute("role") !== "region") element.setAttribute("role", "region");
  } else {
    element.removeAttribute("aria-label");
    element.removeAttribute("role");
  }
}

/** Whether `element`'s computed overflow lets it scroll on either axis. */
function scrolls(element: Element): boolean {
  const win = element.ownerDocument.defaultView;
  const style = win?.getComputedStyle(element);
  if (style === undefined) return false;
  return (
    style.overflowX === "auto" ||
    style.overflowX === "scroll" ||
    style.overflowY === "auto" ||
    style.overflowY === "scroll"
  );
}

/** A table this plugin names: where it stands, and whether a node view frames it below the root
 *  of the node's DOM, where a `Decoration.node` attribute would land on the frame. */
interface NamedTable {
  readonly framed: boolean;
  readonly pos: number;
}

interface ScrollerNamesState {
  readonly decorations: DecorationSet;
  readonly tables: readonly NamedTable[];
}

const EMPTY_STATE: ScrollerNamesState = {
  decorations: DecorationSet.empty,
  tables: [],
};

const scrollerNamesKey = new PluginKey<ScrollerNamesState>("dispatch-scroller-names");

/** The key of a table decoration's spec that holds the name for the node view framing it. */
const FRAMED_TABLE_NAME = "framedTableName";

function sameTables(left: readonly NamedTable[], right: readonly NamedTable[]): boolean {
  if (left.length !== right.length) return false;
  for (let index = 0; index < left.length; index += 1) {
    if (left[index].pos !== right[index].pos || left[index].framed !== right[index].framed) {
      return false;
    }
  }
  return true;
}

function tableDecorations(
  doc: EditorState["doc"],
  tables: readonly NamedTable[],
  label: string
): DecorationSet {
  if (tables.length === 0) return DecorationSet.empty;
  const decorations: Decoration[] = [];
  for (const { framed, pos } of tables) {
    const node = doc.nodeAt(pos);
    if (node === null || node.type.name !== "table") continue;
    const to = pos + node.nodeSize;
    decorations.push(
      framed
        ? Decoration.node(pos, to, {}, { [FRAMED_TABLE_NAME]: label })
        : Decoration.node(pos, to, { "aria-label": label })
    );
  }
  return DecorationSet.create(doc, decorations);
}

/** The `table` element around a table node's content hole: the box that scrolls, which is the
 *  root of the node's DOM unless a node view frames it below that root. */
export function tableBoxOf(contentHole: Node | null | undefined): HTMLElement | null {
  if (contentHole?.nodeType !== 1) return null;
  return (contentHole as Element).closest("table");
}

/** The name this plugin hands, through `decorations`, to the node view that frames a table node
 *  (`AnchoredNodeView`), or undefined while the table fits or is not framed. */
export function framedTableName(decorations: readonly Decoration[]): string | undefined {
  for (const decoration of decorations) {
    const name: unknown = decoration.spec[FRAMED_TABLE_NAME];
    if (typeof name === "string") return name;
  }
  return undefined;
}

/** The `ResizeObserver` of the window `view` is drawn in, else the global one, else undefined
 *  where neither exists. */
export function resizeObserverOf(view: EditorView): typeof ResizeObserver | undefined {
  const win = view.dom.ownerDocument.defaultView as
    | (Window & { ResizeObserver?: typeof ResizeObserver })
    | null;
  if (win?.ResizeObserver !== undefined) return win.ResizeObserver;
  return typeof ResizeObserver === "undefined" ? undefined : ResizeObserver;
}

/**
 * Gives every overflowing `table` node in the editor `aria-label={labels.table}` through
 * `Decoration.node`, and drops the decoration once the table fits its box again. It measures the
 * `table` element itself (`tableBoxOf`), so a table a node view frames below the root of the
 * node's DOM is measured as well, and named through the decoration's spec, which that view draws
 * on the table (`framedTableName`). Re-measures on document changes and on size changes of the
 * editor, each table, and its `tbody`.
 */
export function scrollerNamesPlugin(labels: ScrollerLabels | undefined) {
  const tableLabel = labels?.table;
  if (tableLabel === undefined || tableLabel === "") return [];
  return $prose(
    () =>
      new Plugin<ScrollerNamesState>({
        key: scrollerNamesKey,
        state: {
          init: () => EMPTY_STATE,
          apply(transaction, value) {
            const next = transaction.getMeta(scrollerNamesKey) as readonly NamedTable[] | undefined;
            if (next !== undefined) {
              return {
                decorations: tableDecorations(transaction.doc, next, tableLabel),
                tables: next,
              };
            }
            if (!transaction.docChanged) return value;
            if (value.tables.length === 0) return value;
            const decorations = value.decorations.map(transaction.mapping, transaction.doc);
            const tables = decorations.find().map((decoration) => ({
              framed: decoration.spec[FRAMED_TABLE_NAME] !== undefined,
              pos: decoration.from,
            }));
            return { decorations, tables };
          },
        },
        props: {
          decorations: (state: EditorState) =>
            (scrollerNamesKey.getState(state) ?? EMPTY_STATE).decorations,
        },
        view(editorView) {
          let destroyed = false;
          let scheduled = false;
          const sized = new Set<Element>();
          const ResizeObs = resizeObserverOf(editorView);
          const sizes = ResizeObs === undefined ? undefined : new ResizeObs(() => measure());

          const measure = (): void => {
            if (destroyed || editorView.isDestroyed) return;
            const tables: Array<{
              readonly box: HTMLElement;
              readonly framed: boolean;
              readonly pos: number;
            }> = [];
            editorView.state.doc.descendants((node, pos) => {
              if (node.type.name === "table") {
                const dom = editorView.nodeDOM(pos);
                // The `table` element holds the node's content hole, which may sit below the root
                // of its DOM, which `nodeDOM` answers: a node view's frame (`AnchoredNodeView`).
                const box = dom === null ? null : tableBoxOf(editorView.domAtPos(pos + 1).node);
                if (dom !== null && box !== null && dom.contains(box)) {
                  tables.push({ box, framed: box !== dom, pos });
                }
                return false;
              }
              return !node.isTextblock;
            });

            // Read styles and layout before dispatching any decoration update.
            const nextTables: NamedTable[] = [];
            const wanted = new Set<Element>();
            if (tables.length > 0) wanted.add(editorView.dom);
            for (const { box, framed, pos } of tables) {
              wanted.add(box);
              if (box.firstElementChild !== null) wanted.add(box.firstElementChild);
              if (scrolls(box) && overflows(box)) nextTables.push({ framed, pos });
            }

            if (sizes !== undefined) {
              for (const target of sized) {
                if (wanted.has(target)) continue;
                sizes.unobserve(target);
                sized.delete(target);
              }
              for (const target of wanted) {
                if (sized.has(target)) continue;
                sizes.observe(target);
                sized.add(target);
              }
            }

            const current = (scrollerNamesKey.getState(editorView.state) ?? EMPTY_STATE).tables;
            if (sameTables(current, nextTables)) return;
            editorView.dispatch(
              editorView.state.tr
                .setMeta(scrollerNamesKey, nextTables)
                .setMeta("addToHistory", false)
            );
          };

          const scheduleMeasure = (): void => {
            if (destroyed || scheduled) return;
            scheduled = true;
            queueMicrotask(() => {
              scheduled = false;
              measure();
            });
          };

          scheduleMeasure();

          return {
            update(view, prevState) {
              if (view.state.doc !== prevState.doc) scheduleMeasure();
            },
            destroy() {
              destroyed = true;
              sizes?.disconnect();
              sized.clear();
            },
          };
        },
      })
  );
}
