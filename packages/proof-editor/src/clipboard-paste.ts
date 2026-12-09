import { editorViewOptionsCtx, parserCtx, schemaCtx } from "@milkdown/core";
import { isTextOnlySlice } from "@milkdown/kit/prose";
import {
  type Attrs,
  DOMParser,
  DOMSerializer,
  Fragment,
  type NodeType,
  type Node as ProseMirrorNode,
  type ResolvedPos,
  type Schema,
  Slice,
} from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey, type Transaction } from "@milkdown/kit/prose/state";
import {
  type __Area,
  __clipCells,
  __insertCells,
  __pastedCells,
  CellSelection,
  cellAround,
  selectedRect,
  TableMap,
  type TableRect,
  tableNodeTypes,
} from "@milkdown/kit/prose/tables";
import { Transform } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { htmlTableCells } from "./clipboard-html";

/**
 * What a paste into the editor means, beyond what `@milkdown/plugin-clipboard` does: a paste keeps
 * the caret's typed block and table cell whole, a paste onto table cells is a grid, a pasted table
 * cell with no alignment is written with "none", and a pasted soft line break is a hard break.
 * `@milkdown/plugin-clipboard` stays installed, unpatched, for what it alone does (the cleanup of a
 * Google Docs paste's HTML, a copy from VS Code, HTML pasted without a slice, and the text a copy
 * writes), and this plugin runs before it.
 *
 * It answers a paste at two places, in this order:
 *
 * 1. The view's own `handlePaste` (`editorViewOptionsCtx`), which ProseMirror asks before any
 *    plugin's, so before `prosemirror-tables`' own paste handler: a paste onto selected cells, or
 *    with the caret in a cell, goes into the table (`pasteIntoTable`). Anywhere else it declines.
 * 2. The plugin's `handlePaste`, which `src/lib.ts` registers before the gfm preset's table plugins
 *    and before Milkdown's clipboard plugin: HTML with the slice ProseMirror parsed from it, and
 *    plain text, which it parses as markdown, each pasted without splitting the caret's isolating
 *    block (`pasteKeepingIsolating`). It declines a paste into a code block, a copy from VS Code, an
 *    empty clipboard, and HTML without a slice, which Milkdown's clipboard plugin takes as before.
 *
 * Every parse goes through what the editor installs after its plugins: plain text through
 * `parserCtx`, read again at each paste, so `installSelfHealingParser`, `withoutLeafMarks` and the
 * creation gate of `src/lib.ts` read it; and HTML through `DOMParser.fromSchema`, which answers the
 * schema's cached parser that the creation gate puts there.
 */

/** `@milkdown/plugin-clipboard`'s own way to put a slice in the document, which that module does
 *  not export: an unmarked text alone takes the marks at the caret, anything else is the slice. */
function dispatchPasteSlice(view: EditorView, slice: Slice): boolean {
  const node = isTextOnlySlice(slice);
  if (node) {
    view.dispatch(view.state.tr.replaceSelectionWith(node, true));
    return true;
  }
  try {
    view.dispatch(view.state.tr.replaceSelection(slice));
    return true;
  } catch {
    return false;
  }
}

//#region a pasted table cell with no alignment is written "none"
// An editor built before this release fills a table cell that stores no alignment with "left", and
// the shared document stores no `null` attribute (y-prosemirror leaves it out), so there a pasted
// cell holding `null` reads as left-aligned, and that editor's next edit of the cell's text writes
// "left" back. So each table cell a paste brings in with no alignment of its own is written with
// "none", which every reader takes as no alignment: the document service writes the same value for
// an unset alignment (`live("none")`, packages/envoy/internal/dispatch/pmdoc/attrs.go), and so do
// the table commands for a new table and a new column (./table-commands.ts). Milkdown's
// `keepTableAlignPlugin` then gives each body cell of the table its header cell's alignment, so
// only a header cell keeps a pasted value of its own. A table `setMarkdown` loads keeps `null`.
function storedAlignment(attrs: Attrs): Attrs {
  return attrs.alignment === null ? { ...attrs, alignment: "none" } : attrs;
}

/** `fragment` with each table cell in it written as a pasted cell is (`storedAlignment`), with
 *  the cell's own content as it is. A node in which no cell changes is kept, `fragment` itself
 *  included; a leaf or a textblock holds no cell. */
function withStoredAlignments(fragment: Fragment): Fragment {
  let children: ProseMirrorNode[] | null = null;
  for (let index = 0; index < fragment.childCount; index++) {
    const node = fragment.child(index);
    let stored = node;
    const role = node.type.spec.tableRole;
    if (role === "cell" || role === "header_cell") {
      const attrs = storedAlignment(node.attrs);
      if (attrs !== node.attrs) stored = node.type.create(attrs, node.content, node.marks);
    } else if (!node.isLeaf && !node.isTextblock) {
      stored = node.copy(withStoredAlignments(node.content));
    }
    if (children === null && stored !== node) children = fragment.content.slice(0, index);
    children?.push(stored);
  }
  return children === null ? fragment : Fragment.from(children);
}

/** `tr` with each cell of the rows and columns it added to the table at `tableStart`, which
 *  `before` maps as it was, written as a pasted cell is (`storedAlignment`): prosemirror-tables'
 *  `insertCells` fills a row or a column it adds with cells of the schema's default. */
function withAddedCellsStored(tr: Transaction, tableStart: number, before: TableMap): Transaction {
  const table = tr.doc.nodeAt(tableStart - 1);
  if (table === null) return tr;
  const after = TableMap.get(table);
  for (let row = 0; row < after.height; row++) {
    for (let col = row < before.height ? before.width : 0; col < after.width; col++) {
      const pos = tableStart + after.map[row * after.width + col];
      const cell = tr.doc.nodeAt(pos);
      if (cell === null) continue;
      const attrs = storedAlignment(cell.attrs);
      if (attrs !== cell.attrs) tr.setNodeMarkup(pos, undefined, attrs);
    }
  }
  return tr;
}
//#endregion

//#region a paste keeps typed blocks and table cells whole
// A paste that would split the caret's isolating block (an ask's question, a callout) is flattened
// into the caret's text, and so is one with the caret in a table cell's text. Flattened text takes
// the caret's marks only when the paste is one unmarked line, as an unflattened paste does.
// Clipboard HTML that is only a copy of cells is a grid paste from the caret's cell, as a paste onto
// selected cells is (tab-separated text included, and other HTML one line per cell), each cell
// retyped for the row it lands in and flattened to one line, since a GFM cell holds one. A line is a
// textblock, or a run of inline content that parsed HTML leaves beside blocks (textLines).
function isolatingAncestorType($pos: ResolvedPos): NodeType | null {
  for (let depth = $pos.depth; depth > 0; depth--) {
    const type = $pos.node(depth).type;
    if (type.spec.isolating) return type;
  }
  return null;
}

function countType(fragment: Fragment, type: NodeType): number {
  let count = 0;
  fragment.descendants((node) => {
    if (node.type === type) count++;
  });
  return count;
}

function splitsIsolatingAncestor(state: EditorState, slice: Slice): boolean {
  const type = isolatingAncestorType(state.selection.$from);
  if (!type) return false;
  let pasted: ProseMirrorNode;
  try {
    pasted = state.tr.replaceSelection(slice).doc;
  } catch {
    return true;
  }
  return (
    countType(pasted.content, type) >
    countType(state.doc.content, type) + countType(slice.content, type)
  );
}

function isLineBreak(node: ProseMirrorNode): boolean {
  return node.isLeaf && /\n/.test(node.type.spec.leafText?.(node) ?? "");
}

// A fragment's lines: each textblock's content, and each run of inline nodes beside blocks, which
// parsed HTML leaves unwrapped (text before a list, a Gmail line before a div); any other block is
// read for the lines inside it. A textblock or run holding only blank text or line breaks, such as
// the empty header row ProseMirror's parse gives a pasted table, is not a line.
function textLines(fragment: Fragment): Fragment[] {
  const lines: Fragment[] = [];
  const addLine = (nodes: readonly ProseMirrorNode[]) => {
    if (nodes.some((node) => (node.isText ? /\S/.test(node.text ?? "") : !isLineBreak(node)))) {
      lines.push(Fragment.from(nodes));
    }
  };
  let run: ProseMirrorNode[] = [];
  fragment.forEach((node) => {
    if (node.isInline) {
      run.push(node);
      return;
    }
    addLine(run);
    run = [];
    if (node.isTextblock) addLine(node.content.content);
    else lines.push(...textLines(node.content));
  });
  addLine(run);
  return lines;
}

function inlineSlice(fragment: Fragment, schema: Schema): Slice {
  const inline: ProseMirrorNode[] = [];
  for (const line of textLines(fragment)) {
    if (inline.length > 0) inline.push(schema.text(" "));
    line.forEach((child) => {
      if (child.isText)
        inline.push(schema.text((child.text ?? "").replace(/\s*\n\s*/g, " "), child.marks));
      else if (isLineBreak(child)) inline.push(schema.text(" ", child.marks));
      else inline.push(child);
    });
  }
  return new Slice(Fragment.from(inline), 0, 0);
}

function pasteFlattened(view: EditorView, slice: Slice, schema: Schema): boolean {
  if (isTextOnlySlice(slice)) return dispatchPasteSlice(view, slice);
  view.dispatch(view.state.tr.replaceSelection(inlineSlice(slice.content, schema)));
  return true;
}

function pasteKeepingIsolating(view: EditorView, slice: Slice, schema: Schema): boolean {
  if (splitsIsolatingAncestor(view.state, slice)) return pasteFlattened(view, slice, schema);
  const { content, openEnd, openStart } = slice;
  const stored = withStoredAlignments(content);
  return dispatchPasteSlice(
    view,
    stored === content ? slice : new Slice(stored, openStart, openEnd)
  );
}

/** The type a node of `type` is filled with first. Every table row and cell of the schema has one,
 *  so its absence is a schema this module cannot paste into. */
function defaultTypeOf(type: NodeType): NodeType {
  const { defaultType } = type.contentMatch;
  if (!defaultType) throw new Error(`a ${type.name} node has no default content type`);
  return defaultType;
}

function tsvCells(text: string, schema: Schema): __Area | null {
  const { cell, row } = tableNodeTypes(schema);
  const lines = text.replace(/\r\n?/g, "\n").replace(/\n$/, "").split("\n");
  return gridCells(
    lines.map((line) =>
      row.create(
        null,
        line
          .split("\t")
          .map((value) =>
            cell.create(
              null,
              schema.nodes.paragraph.create(null, value ? schema.text(value) : null)
            )
          )
      )
    )
  );
}

function gridCells(rows: ProseMirrorNode[]): __Area | null {
  return __pastedCells(new Slice(Fragment.from(rows), 0, 0));
}

function fitCell(cellType: NodeType, slice: Slice, attrs?: Attrs): ProseMirrorNode {
  const cell = cellType.createAndFill(attrs);
  if (!cell) throw new Error(`a ${cellType.name} node cannot be filled`);
  return new Transform(cell).replace(0, cell.content.size, slice).doc;
}

function fitCells(cells: __Area, rect: TableRect): __Area {
  const schema = rect.table.type.schema;
  return {
    ...cells,
    rows: cells.rows.map((row, index) => {
      const type = defaultTypeOf(
        rect.table.child(Math.min(rect.top + index, rect.table.childCount - 1)).type
      );
      const fitted: ProseMirrorNode[] = [];
      row.forEach((cell) => {
        fitted.push(
          type.create(
            storedAlignment(cell.attrs),
            defaultTypeOf(type).create(null, inlineSlice(cell.content, schema).content),
            cell.marks
          )
        );
      });
      return Fragment.from(fitted);
    }),
  };
}

/** Puts `cells` into the table at `rect` as prosemirror-tables does, with the cells of each row
 *  and column that adds to the table written as pasted cells are, in the same transaction. */
function insertPastedCells(view: EditorView, rect: TableRect, cells: __Area): void {
  __insertCells(
    view.state,
    (tr) => view.dispatch(withAddedCellsStored(tr, rect.tableStart, rect.map)),
    rect.tableStart,
    rect,
    fitCells(cells, rect)
  );
}

// The cells of clipboard HTML that is only a copy of cells, as ./clipboard-html.ts reads them, each
// flattened to one line and with the alignment the copy gave it; or null.
function copiedCells(html: string, schema: Schema): __Area | null {
  const copied = htmlTableCells(html, schema);
  if (copied === null) return null;
  const { cell, row } = tableNodeTypes(schema);
  return gridCells(
    copied.map((cells) =>
      row.create(
        null,
        cells.map(({ alignment, content }) =>
          fitCell(cell, inlineSlice(content, schema), { alignment })
        )
      )
    )
  );
}

function htmlLineCells(slice: Slice, schema: Schema): __Area | null {
  const { cell, row } = tableNodeTypes(schema);
  const cells = textLines(slice.content).map((line) => fitCell(cell, new Slice(line, 0, 0)));
  return cells.length === 0 ? null : gridCells([row.create(null, cells)]);
}

// Cells to paste onto a cell selection, read from the clipboard itself: HTML's copied cells or its
// lines, or plain text's tab-separated values; null leaves the slice to prosemirror-tables.
function selectionCells(html: string, text: string, slice: Slice, schema: Schema): __Area | null {
  if (html.length > 0) return copiedCells(html, schema) ?? htmlLineCells(slice, schema);
  return text.includes("\t") ? tsvCells(text, schema) : null;
}

function pasteIntoTable(
  view: EditorView,
  event: ClipboardEvent,
  slice: Slice,
  parsePlainText: (text: string) => Slice | null
): boolean {
  const { state } = view;
  const { selection, schema } = state;
  if (!view.props.editable?.(state) || !event.clipboardData) return false;
  const text = event.clipboardData.getData("text/plain");
  const html = event.clipboardData.getData("text/html");
  if (selection instanceof CellSelection) {
    const rect = selectedRect(state);
    const pasted = selectionCells(html, text, slice, schema) ??
      __pastedCells(slice) ?? {
        width: 1,
        height: 1,
        rows: [Fragment.from(fitCell(tableNodeTypes(schema).cell, slice))],
      };
    insertPastedCells(
      view,
      rect,
      __clipCells(pasted, rect.right - rect.left, rect.bottom - rect.top)
    );
    return true;
  }
  if (cellAround(selection.$from) === null) return false;
  const cells = copiedCells(html, schema);
  if (cells) {
    insertPastedCells(view, selectedRect(state), cells);
    return true;
  }
  const pasted = html.length === 0 ? parsePlainText(text) : slice;
  if (!pasted) return false;
  return pasteFlattened(view, pasted, schema);
}
//#endregion

//#region a pasted soft line break is a hard break
// The editor's shared markdown parser (./remark-plugins.ts, `softBreaks: "inline"`) reads a soft
// line break as Milkdown's commonmark preset does, as hardbreak{isInline: true}, which the editor
// draws as a space and every markdown writer stores as a line break. A pasted "alpha\nbeta" keeps
// its line break, so the plain-text parse makes each soft break a hard one (`isInline: false`),
// which the editor shows as the break that is stored. No hard break carries a mark, as
// `withoutLeafMarks` (./editor/schema/leaf-marks.ts) leaves every inline leaf of a parse.
function withHardBreaks(fragment: Fragment): Fragment {
  const children: ProseMirrorNode[] = [];
  fragment.forEach((node) => {
    if (node.type.name === "hardbreak" && node.attrs.isInline === true) {
      children.push(node.type.create({ ...node.attrs, isInline: false }));
    } else {
      children.push(node.isLeaf ? node : node.copy(withHardBreaks(node.content)));
    }
  });
  return Fragment.from(children);
}
//#endregion

export const clipboardPastePlugin = $prose((ctx) => {
  const schema = ctx.get(schemaCtx);
  const parsePlainText = (text: string): Slice | null => {
    const doc = ctx.get(parserCtx)(text);
    if (!doc || typeof doc === "string") return null;
    return DOMParser.fromSchema(schema).parseSlice(
      DOMSerializer.fromSchema(schema).serializeFragment(withHardBreaks(doc.content))
    );
  };
  ctx.update(editorViewOptionsCtx, (prev) => ({
    ...prev,
    handlePaste: (view, event, slice) =>
      prev.handlePaste?.(view, event, slice) || pasteIntoTable(view, event, slice, parsePlainText),
  }));
  return new Plugin({
    key: new PluginKey("LEGION_CLIPBOARD_PASTE"),
    props: {
      handlePaste: (view, event, preProcessedSlice) => {
        const editable = view.props.editable?.(view.state);
        const { clipboardData } = event;
        if (!editable || !clipboardData) return false;
        // ProseMirror inserts the text into a code block as it is.
        if (view.state.selection.$from.node().type.spec.code) return false;
        const text = clipboardData.getData("text/plain");
        const vscodeData = clipboardData.getData("vscode-editor-data");
        if (vscodeData) {
          // A copy from VS Code is a code block of its language: Milkdown's clipboard plugin's.
          const language = (JSON.parse(vscodeData) as { mode?: unknown } | null)?.mode;
          if (text && language) return false;
        }
        const html = clipboardData.getData("text/html");
        if (html.length === 0 && text.length === 0) return false;
        if (html.length > 0 && preProcessedSlice) {
          return pasteKeepingIsolating(view, preProcessedSlice, schema);
        }
        // HTML without the slice ProseMirror parses: Milkdown's clipboard plugin parses it.
        if (html.length > 0) return false;
        const opened = parsePlainText(text);
        if (!opened) return false;
        return pasteKeepingIsolating(view, Slice.maxOpen(opened.content, false), schema);
      },
    },
  });
});
