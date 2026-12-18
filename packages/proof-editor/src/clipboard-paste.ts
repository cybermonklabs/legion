import { editorViewOptionsCtx, parserCtx, schemaCtx } from "@milkdown/core";
import { isTextOnlySlice } from "@milkdown/kit/prose";
import {
  type Attrs,
  DOMParser,
  DOMSerializer,
  Fragment,
  Mark,
  type NodeType,
  type Node as ProseMirrorNode,
  type ResolvedPos,
  type Schema,
  Slice,
} from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import {
  type __Area,
  __clipCells,
  __insertCells,
  __pastedCells,
  CellSelection,
  cellAround,
  selectedRect,
  type TableRect,
  tableNodeTypes,
} from "@milkdown/kit/prose/tables";
import { Transform } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { htmlTableCells } from "./clipboard-html";
import { prefersPlainText } from "./composition-paste";
import { BLOCK_ID_ATTR, blockIdOf } from "./editor/schema/block-ids";
import { cellsWithoutCopiedMarks, withoutCopiedMarks } from "./record-mark-copies";
import type { CellAlignment } from "./table-cell-alignment";

/**
 * What a paste into the editor means, beyond what `@milkdown/plugin-clipboard` does: a paste keeps
 * the caret's typed block and table cell whole, a paste onto table cells is a grid, a pasted table
 * cell with no alignment of its own keeps the alignment of the cell it replaces, and a pasted soft
 * line break is a hard break. `@milkdown/plugin-clipboard` stays installed, unpatched, for what it
 * alone does (the cleanup of a Google Docs paste's HTML, a copy from VS Code, HTML pasted without a
 * slice, and the text a copy writes), and this plugin runs before it.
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
 * Both read a paste that prefers plain text - Shift+Ctrl+V, or the decision a paste put off to a
 * later task carries (`prefersPlainText`, ./composition-paste.ts) - as a clipboard with no HTML, as
 * prosemirror-view's own parse reads it: the table handler reads its tab-separated text and the
 * other parses its markdown. The grid keeps the block ids its clipboard HTML carries, which the
 * block-id plugin decided on that HTML (./editor/schema/block-ids-plugin.ts): the table handler
 * reads the HTML through the view's `transformPastedHTML` props, as prosemirror-view reads it,
 * and each cell and its paragraph keep the id the copy gave them. The marks of the record a copy
 * does not keep leave the text a paste brings before it is inserted (./record-mark-copies.ts):
 * the plain text's own parse and each grid's cells are decided here.
 *
 * Every parse goes through what the editor installs after its plugins: plain text through
 * `parserCtx`, read again at each paste, so `installSelfHealingParser`, `withoutLeafMarks`,
 * `withoutRefusedMarks` and the creation gate of `src/lib.ts` read it; and HTML through
 * `DOMParser.fromSchema`, which answers the schema's cached parser that the creation gate puts
 * there.
 */

/** `@milkdown/plugin-clipboard`'s own way to put a slice in the document, which that module does
 *  not export: an unmarked text alone takes the marks at the caret, anything else is the slice.
 *  A record mark the text takes there is arriving text too, which the copied-mark rule decides
 *  (./record-mark-copies.ts), so a copy pasted over a comment's words does not take the comment.
 *  A closed slice of whole blocks, which ProseMirror's copy of a selected block writes
 *  (`data-pm-slice="0 0 …"`), goes in as its blocks, so a whole paragraph of one plain run is
 *  pasted as that paragraph, with its id, and not as text inside the paragraph at the caret. */
function dispatchPasteSlice(view: EditorView, slice: Slice): boolean {
  const closed =
    slice.openStart === 0 && slice.openEnd === 0 && slice.content.firstChild?.isBlock === true;
  const node = closed ? false : isTextOnlySlice(slice);
  if (node) {
    const tr = view.state.tr;
    const { selection } = tr;
    const marks =
      tr.storedMarks ??
      (selection.empty
        ? selection.$from.marks()
        : (selection.$from.marksAcross(selection.$to) ?? Mark.none));
    const taken = new Slice(Fragment.from(node.mark(marks)), 0, 0);
    const text = withoutCopiedMarks(view, taken, false).content.firstChild ?? node;
    view.dispatch(tr.replaceSelectionWith(text, false));
    return true;
  }
  try {
    view.dispatch(view.state.tr.replaceSelection(slice));
    return true;
  } catch {
    return false;
  }
}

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

// A fragment's lines: each textblock's content, with the textblock, and each run of inline nodes
// beside blocks, which parsed HTML leaves unwrapped (text before a list, a Gmail line before a
// div), with none; any other block is read for the lines inside it. A textblock or run holding
// only blank text or line breaks, such as the empty header row ProseMirror's parse gives a pasted
// table, is not a line.
interface TextLine {
  block: ProseMirrorNode | null;
  content: Fragment;
}

function textLines(fragment: Fragment): TextLine[] {
  const lines: TextLine[] = [];
  const addLine = (nodes: readonly ProseMirrorNode[], block: ProseMirrorNode | null) => {
    if (nodes.some((node) => (node.isText ? /\S/.test(node.text ?? "") : !isLineBreak(node)))) {
      lines.push({ block, content: Fragment.from(nodes) });
    }
  };
  let run: ProseMirrorNode[] = [];
  fragment.forEach((node) => {
    if (node.isInline) {
      run.push(node);
      return;
    }
    addLine(run, null);
    run = [];
    if (node.isTextblock) addLine(node.content.content, node);
    else lines.push(...textLines(node.content));
  });
  addLine(run, null);
  return lines;
}

/** The block id of the textblock the first line of `fragment` stands in, which the one line a
 *  cell is flattened to keeps; null where that line is a run of inline nodes beside blocks. */
function firstLineId(fragment: Fragment): string | null {
  const block = textLines(fragment)[0]?.block;
  return block ? blockIdOf(block) : null;
}

function inlineSlice(fragment: Fragment, schema: Schema): Slice {
  const inline: ProseMirrorNode[] = [];
  for (const line of textLines(fragment)) {
    if (inline.length > 0) inline.push(schema.text(" "));
    line.content.forEach((child) => {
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
  return splitsIsolatingAncestor(view.state, slice)
    ? pasteFlattened(view, slice, schema)
    : dispatchPasteSlice(view, slice);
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

/** A cell of `cellType` holding `slice`, its paragraph under `paragraphId` where one is given. */
function fitCell(
  cellType: NodeType,
  slice: Slice,
  attrs?: Attrs,
  paragraphId: string | null = null
): ProseMirrorNode {
  const cell = cellType.createAndFill(attrs);
  if (!cell) throw new Error(`a ${cellType.name} node cannot be filled`);
  const fitted = new Transform(cell).replace(0, cell.content.size, slice).doc;
  const paragraph = fitted.firstChild;
  if (paragraphId === null || paragraph === null || !paragraph.isTextblock) return fitted;
  return fitted.copy(
    fitted.content.replaceChild(
      0,
      paragraph.type.create(
        { ...paragraph.attrs, [BLOCK_ID_ATTR]: paragraphId },
        paragraph.content,
        paragraph.marks
      )
    )
  );
}

// A pasted cell with no alignment of its own (plain text, tab-separated values, or a copied cell
// that carries none) says nothing of how its column aligns, so it takes the alignment of the cell
// it replaces: pasted over a header cell, which Milkdown's keepTableAlignPlugin reads for every
// body cell of its column, it would otherwise take the whole column's alignment away. A cell that
// carries its own keeps it, and a cell the paste adds to the table aligns nowhere ("none").
function pastedAlignment(
  cell: ProseMirrorNode,
  rect: TableRect,
  row: number,
  column: number
): CellAlignment {
  const own = cell.attrs.alignment;
  if (own !== "none" && own !== null) return own;
  const { map, table } = rect;
  if (row >= map.height || column >= map.width) return "none";
  const replaced = table.nodeAt(map.map[row * map.width + column])?.attrs.alignment;
  return replaced === "left" || replaced === "center" || replaced === "right" ? replaced : "none";
}

// Each cell retyped for the row it lands in, its block id and its paragraph's kept: a cell the
// grid repeats to fill a larger selection is a copy, to which the block-id plugin's count rule
// gives a new id in every repetition after the first.
function fitCells(cells: __Area, rect: TableRect): __Area {
  const schema = rect.table.type.schema;
  return {
    ...cells,
    rows: cells.rows.map((row, index) => {
      const type = defaultTypeOf(
        rect.table.child(Math.min(rect.top + index, rect.table.childCount - 1)).type
      );
      const fitted: ProseMirrorNode[] = [];
      row.forEach((cell, _offset, column) => {
        const alignment = pastedAlignment(cell, rect, rect.top + index, rect.left + column);
        const paragraphId = firstLineId(cell.content);
        fitted.push(
          type.create(
            { ...cell.attrs, alignment },
            defaultTypeOf(type).create(
              paragraphId === null ? null : { [BLOCK_ID_ATTR]: paragraphId },
              inlineSlice(cell.content, schema).content
            ),
            cell.marks
          )
        );
      });
      return Fragment.from(fitted);
    }),
  };
}

// The cells of clipboard HTML that is only a copy of cells, as ./clipboard-html.ts reads them, each
// flattened to one line and with the alignment and the block id the copy gave it; or null.
function copiedCells(html: string, schema: Schema): __Area | null {
  const copied = htmlTableCells(html, schema);
  if (copied === null) return null;
  const { cell, row } = tableNodeTypes(schema);
  return gridCells(
    copied.map((cells) =>
      row.create(
        null,
        cells.map(({ alignment, blockId, content }) =>
          fitCell(
            cell,
            inlineSlice(content, schema),
            { alignment, [BLOCK_ID_ATTR]: blockId },
            firstLineId(content)
          )
        )
      )
    )
  );
}

function htmlLineCells(slice: Slice, schema: Schema): __Area | null {
  const { cell, row } = tableNodeTypes(schema);
  const cells = textLines(slice.content).map((line) =>
    fitCell(cell, new Slice(line.content, 0, 0), undefined, line.block && blockIdOf(line.block))
  );
  return cells.length === 0 ? null : gridCells([row.create(null, cells)]);
}

// Cells to paste onto a cell selection, read from the clipboard itself: HTML's copied cells or its
// lines, or plain text's tab-separated values; null leaves the slice to prosemirror-tables.
function selectionCells(html: string, text: string, slice: Slice, schema: Schema): __Area | null {
  if (html.length > 0) return copiedCells(html, schema) ?? htmlLineCells(slice, schema);
  return text.includes("\t") ? tsvCells(text, schema) : null;
}

/** The clipboard HTML of a paste as prosemirror-view's parse reads it, through the view's
 *  `transformPastedHTML` props, so the grid reads the block ids that paste decided. */
function pastedHtml(view: EditorView, raw: string): string {
  let html = raw;
  if (html.length > 0) {
    view.someProp("transformPastedHTML", (transform) => {
      html = transform(html, view);
    });
  }
  return html;
}

/** Whether `event` is a paste that reads its clipboard as plain text: one that prefers it and
 *  holds some, as prosemirror-view's parse reads a paste with no text as its HTML. */
function readsAsText(view: EditorView, event: ClipboardEvent, text: string): boolean {
  return text.length > 0 && prefersPlainText(view, event);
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
  const html = readsAsText(view, event, text)
    ? ""
    : pastedHtml(view, event.clipboardData.getData("text/html"));
  if (selection instanceof CellSelection) {
    const rect = selectedRect(state);
    const pasted = selectionCells(html, text, slice, schema) ??
      __pastedCells(slice) ?? {
        width: 1,
        height: 1,
        rows: [Fragment.from(fitCell(tableNodeTypes(schema).cell, slice))],
      };
    __insertCells(
      state,
      view.dispatch,
      rect.tableStart,
      rect,
      cellsWithoutCopiedMarks(
        view,
        fitCells(__clipCells(pasted, rect.right - rect.left, rect.bottom - rect.top), rect),
        {
          tableStart: rect.tableStart,
          top: rect.top,
          left: rect.left,
          pastedWidth: pasted.width,
          pastedHeight: pasted.height,
        }
      )
    );
    return true;
  }
  if (cellAround(selection.$from) === null) return false;
  const cells = copiedCells(html, schema);
  if (cells) {
    const rect = selectedRect(state);
    __insertCells(
      state,
      view.dispatch,
      rect.tableStart,
      rect,
      cellsWithoutCopiedMarks(view, fitCells(cells, rect), {
        tableStart: rect.tableStart,
        top: rect.top,
        left: rect.left,
        pastedWidth: cells.width,
        pastedHeight: cells.height,
      })
    );
    return true;
  }
  if (html.length > 0) return pasteFlattened(view, slice, schema);
  const parsed = parsePlainText(text);
  if (!parsed) return false;
  return pasteFlattened(view, withoutCopiedMarks(view, parsed, true), schema);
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
        const html = readsAsText(view, event, text) ? "" : clipboardData.getData("text/html");
        if (html.length === 0 && text.length === 0) return false;
        if (html.length > 0 && preProcessedSlice) {
          return pasteKeepingIsolating(view, preProcessedSlice, schema);
        }
        // HTML without the slice ProseMirror parses: Milkdown's clipboard plugin parses it.
        if (html.length > 0) return false;
        const opened = parsePlainText(text);
        if (!opened) return false;
        const pasted = withoutCopiedMarks(view, Slice.maxOpen(opened.content, false), true);
        return pasteKeepingIsolating(view, pasted, schema);
      },
    },
  });
});
