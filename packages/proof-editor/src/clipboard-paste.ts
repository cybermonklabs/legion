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
import { marksPaste } from "./authored-tracker";
import { htmlTableCells } from "./clipboard-html";
import { BLOCK_ID_ATTR, blockIdOf } from "./editor/schema/block-ids";
import { pastedBlockIdKeeps } from "./editor/schema/block-ids-plugin";
import { withKeptIds } from "./editor/schema/kept-block-ids";
import { withoutImageLinkMarks } from "./editor/schema/linked-image";
import { cellsWithoutCopiedMarks, withoutCopiedMarks } from "./record-mark-copies";
import type { CellAlignment } from "./table-cell-alignment";
import { arrivingIn, pasteEventOf, prefersPlainPaste } from "./transfers";

function pasteTextNode(view: EditorView, node: ProseMirrorNode): boolean {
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

function pasteKeepingOwnMarks(view: EditorView, slice: Slice): boolean {
  const { content, openStart, openEnd } = slice;
  const node =
    openStart === 0 && openEnd === 0 && content.childCount === 1 ? content.firstChild : null;
  if (node === null || marksPaste(view.state, slice)) return false;
  view.dispatch(
    view.state.tr
      .replaceSelectionWith(node, false)
      .scrollIntoView()
      .setMeta("paste", true)
      .setMeta("uiEvent", "paste")
  );
  return true;
}

function dispatchPasteSlice(view: EditorView, slice: Slice): boolean {
  const closed =
    slice.openStart === 0 && slice.openEnd === 0 && slice.content.firstChild?.isBlock === true;
  const node = closed ? false : isTextOnlySlice(slice);
  if (node) return pasteTextNode(view, node);
  try {
    view.dispatch(view.state.tr.replaceSelection(slice));
    return true;
  } catch {
    return false;
  }
}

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

function firstParagraphId(fragment: Fragment): string | null {
  let first: ProseMirrorNode | null = null;
  fragment.descendants((node) => {
    if (first === null && node.isTextblock) first = node;
    return first === null;
  });
  return first === null ? null : blockIdOf(first);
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
  const node = isTextOnlySlice(slice);
  if (node) return pasteTextNode(view, node);
  view.dispatch(view.state.tr.replaceSelection(inlineSlice(slice.content, schema)));
  return true;
}

function pasteKeepingIsolating(view: EditorView, slice: Slice, schema: Schema): boolean {
  return splitsIsolatingAncestor(view.state, slice)
    ? pasteFlattened(view, slice, schema)
    : dispatchPasteSlice(view, slice);
}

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

function gridCells(rows: Fragment | readonly ProseMirrorNode[]): __Area | null {
  return __pastedCells(new Slice(Fragment.from(rows), 0, 0));
}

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
        const paragraphId = firstParagraphId(cell.content);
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

function copiedCells(html: string, schema: Schema, keeps: (id: string) => boolean): __Area | null {
  const copied = htmlTableCells(html, schema);
  if (copied === null) return null;
  const { cell, row } = tableNodeTypes(schema);
  const rows = copied.map((cells) =>
    row.create(
      null,
      cells.map(({ attrs, content }) =>
        fitCell(
          cell,
          withoutImageLinkMarks(inlineSlice(content, schema), schema),
          attrs,
          firstParagraphId(content)
        )
      )
    )
  );
  return gridCells(withKeptIds(Fragment.from(rows), keeps));
}

function htmlLineCells(slice: Slice, schema: Schema): __Area | null {
  const { cell, row } = tableNodeTypes(schema);
  const cells = textLines(slice.content).map((line) =>
    fitCell(cell, new Slice(line.content, 0, 0), undefined, line.block && blockIdOf(line.block))
  );
  return cells.length === 0 ? null : gridCells([row.create(null, cells)]);
}

function selectionCells(
  html: string,
  text: string,
  slice: Slice,
  schema: Schema,
  keeps: (id: string) => boolean
): __Area | null {
  if (html.length > 0) return copiedCells(html, schema, keeps) ?? htmlLineCells(slice, schema);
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
  const html = arrivingIn(view)?.plain === true ? "" : event.clipboardData.getData("text/html");
  if (selection instanceof CellSelection) {
    const rect = selectedRect(state);
    const keeps = pastedBlockIdKeeps(view);
    const pasted = selectionCells(html, text, slice, schema, keeps) ??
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
  const cells = copiedCells(html, schema, pastedBlockIdKeeps(view));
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

function pasteCarrying(view: EditorView, type: "text/html" | "text/plain", data: string): boolean {
  const event = pasteEventOf(view, [[type, data]]);
  view.dispatchEvent(event);
  return event.defaultPrevented;
}

/**
 * The editor's own paste: a grid onto table cells, Markdown from plain text, and a paste that
 * keeps an isolating block whole. A `pasteHTML` or `pasteText` call on the view that passes no
 * clipboard data goes in as the paste event that carries its HTML or its text, so that it is
 * classified, parsed and decided as a person's paste of the same clipboard is (./transfers.ts).
 */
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
    view(view) {
      const { pasteHTML, pasteText } = view;
      view.pasteHTML = (html, event) =>
        event?.clipboardData
          ? pasteHTML.call(view, html, event)
          : pasteCarrying(view, "text/html", html);
      view.pasteText = (text, event) =>
        event?.clipboardData
          ? pasteText.call(view, text, event)
          : pasteCarrying(view, "text/plain", text);
      return {
        destroy() {
          view.pasteHTML = pasteHTML;
          view.pasteText = pasteText;
        },
      };
    },
    props: {
      handlePaste: (view, event, preProcessedSlice) => {
        const editable = view.props.editable?.(view.state);
        const { clipboardData } = event;
        if (!editable || !clipboardData) return false;
        if (view.state.selection.$from.node().type.spec.code) {
          return prefersPlainPaste(view) && preProcessedSlice
            ? pasteKeepingOwnMarks(view, preProcessedSlice)
            : false;
        }
        const text = clipboardData.getData("text/plain");
        const vscodeData = clipboardData.getData("vscode-editor-data");
        if (vscodeData) {
          const language = (JSON.parse(vscodeData) as { mode?: unknown } | null)?.mode;
          if (text && language) return false;
        }
        const html = arrivingIn(view)?.plain === true ? "" : clipboardData.getData("text/html");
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
