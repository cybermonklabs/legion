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
import { withoutImageLinkMarks } from "./editor/schema/linked-image";
import type { CellAlignment } from "./table-cell-alignment";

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

function gridCells(rows: ProseMirrorNode[]): __Area | null {
  return __pastedCells(new Slice(Fragment.from(rows), 0, 0));
}

function fitCell(cellType: NodeType, slice: Slice, attrs?: Attrs): ProseMirrorNode {
  const cell = cellType.createAndFill(attrs);
  if (!cell) throw new Error(`a ${cellType.name} node cannot be filled`);
  return new Transform(cell).replace(0, cell.content.size, slice).doc;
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
        fitted.push(
          type.create(
            { ...cell.attrs, alignment },
            defaultTypeOf(type).create(null, inlineSlice(cell.content, schema).content),
            cell.marks
          )
        );
      });
      return Fragment.from(fitted);
    }),
  };
}

function copiedCells(html: string, schema: Schema): __Area | null {
  const copied = htmlTableCells(html, schema);
  if (copied === null) return null;
  const { cell, row } = tableNodeTypes(schema);
  return gridCells(
    copied.map((cells) =>
      row.create(
        null,
        cells.map(({ alignment, content }) =>
          fitCell(cell, withoutImageLinkMarks(inlineSlice(content, schema), schema), { alignment })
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
    __insertCells(
      state,
      view.dispatch,
      rect.tableStart,
      rect,
      fitCells(__clipCells(pasted, rect.right - rect.left, rect.bottom - rect.top), rect)
    );
    return true;
  }
  if (cellAround(selection.$from) === null) return false;
  const cells = copiedCells(html, schema);
  if (cells) {
    const rect = selectedRect(state);
    __insertCells(state, view.dispatch, rect.tableStart, rect, fitCells(cells, rect));
    return true;
  }
  const pasted = html.length === 0 ? parsePlainText(text) : slice;
  if (!pasted) return false;
  return pasteFlattened(view, pasted, schema);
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
        if (view.state.selection.$from.node().type.spec.code) return false;
        const text = clipboardData.getData("text/plain");
        const vscodeData = clipboardData.getData("vscode-editor-data");
        if (vscodeData) {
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
