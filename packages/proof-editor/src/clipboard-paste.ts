import {
  editorViewOptionsCtx,
  parserCtx,
  remarkCtx,
  schemaCtx,
  serializerCtx,
} from "@milkdown/core";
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
  type TableRect,
  tableNodeTypes,
} from "@milkdown/kit/prose/tables";
import { ReplaceStep, Transform } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { htmlTableCells } from "./clipboard-html";
import { uuidV4 } from "./editor/schema/uuid";
import {
  classifyHtmlSlice,
  factAt,
  htmlSliceSeeds,
  incomingAtomsKey,
  parsedHtmlSeeds,
  recordHtmlSlice,
  recordIncomingHtml,
  type Seed,
} from "./html-atom-facts";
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
 * Every parse goes through what the editor installs after its plugins: plain text through
 * `parserCtx`, read again at each paste, so `installSelfHealingParser`, `withoutLeafMarks` and the
 * creation gate of `src/lib.ts` read it; and HTML through `DOMParser.fromSchema`, which answers the
 * schema's cached parser that the creation gate puts there.
 */

const htmlSourceMime = "application/x-legion-html-source";
interface ClipboardSource {
  readonly handle: string;
  readonly owner: EditorView;
  readonly source: Slice;
  readonly seeds: readonly Seed[];
  readonly html: string;
  readonly text: string;
}

// Only the most recent copy operation can own the system clipboard in this session.
let clipboardSource: ClipboardSource | undefined;

function selectedHtml(state: EditorState): { node: ProseMirrorNode; pos: number }[] {
  const originals: { node: ProseMirrorNode; pos: number }[] = [];
  const { selection } = state;
  if (selection instanceof CellSelection) {
    selection.forEachCell((cell, at) => {
      cell.descendants((node, pos) => {
        if (node.type.name === "html") originals.push({ node, pos: at + 1 + pos });
      });
    });
  } else {
    state.doc.nodesBetween(selection.from, selection.to, (node, pos) => {
      if (
        node.type.name === "html" &&
        pos >= selection.from &&
        pos + node.nodeSize <= selection.to
      ) {
        originals.push({ node, pos });
      }
    });
  }
  return originals;
}

function copyHtmlSeeds(
  state: EditorState,
  originals: readonly { node: ProseMirrorNode; pos: number }[],
  source: Slice
): readonly Seed[] | undefined {
  const selected: ProseMirrorNode[] = [];
  source.content.descendants((node) => {
    if (node.type.name === "html") selected.push(node);
  });
  // The selected source coordinates establish this relation before native serialization.
  if (
    originals.length !== selected.length ||
    originals.some(({ node }, index) => node !== selected[index])
  )
    return;
  return selected.map((node, index): Seed => {
    const fact = factAt(state, originals[index]!.pos);
    return { node, fact: fact ? { role: fact.role, token: {} } : null };
  });
}

function copyHtmlSource(view: EditorView, event: ClipboardEvent): boolean {
  const cut = event.type === "cut";
  if ((cut && !view.editable) || view.state.selection.empty) return false;
  clipboardSource = undefined;
  const data = event.clipboardData;
  if (!data) return false;
  const originals = selectedHtml(view.state);
  // Without a fact to carry, prosemirror-view's own copy takes the selection's slice, once.
  if (!originals.some(({ pos }) => factAt(view.state, pos))) return false;
  const selected = view.state.selection.content();
  const seeds = copyHtmlSeeds(view.state, originals, selected);
  const serialized = view.serializeForClipboard(selected);
  const emitted: ProseMirrorNode[] = [];
  serialized.slice.content.descendants((node) => {
    if (node.type.name === "html") emitted.push(node);
  });
  const corresponds =
    seeds !== undefined &&
    emitted.length === seeds.length &&
    emitted.every((node, index) => node === seeds[index]!.node);
  const html = serialized.dom.innerHTML;
  const text = serialized.text;
  event.preventDefault();
  data.clearData();
  data.setData("text/html", html);
  data.setData("text/plain", text);
  if (corresponds) {
    const handle = uuidV4();
    data.setData(htmlSourceMime, handle);
    clipboardSource = { handle, owner: view, source: serialized.slice, seeds, html, text };
  }
  if (cut) {
    // Reveal the caret left by Cut, rather than restoring the reader's page place.
    view.dispatch(view.state.tr.deleteSelection().scrollIntoView().setMeta("uiEvent", "cut"));
  }
  return true;
}

function copiedHtmlSlice(slice: Slice, data: DataTransfer | null): Slice {
  const source = clipboardSource;
  if (!source || !data) return slice;
  if (source.owner.isDestroyed) {
    clipboardSource = undefined;
    return slice;
  }
  if (
    data.getData(htmlSourceMime) !== source.handle ||
    data.getData("text/html") !== source.html ||
    data.getData("text/plain") !== source.text
  )
    return slice;
  const captured: ProseMirrorNode[] = [];
  source.source.content.descendants((node) => {
    if (node.type.name === "html") captured.push(node);
  });
  const parsed: ProseMirrorNode[] = [];
  slice.content.descendants((node) => {
    if (node.type.name === "html") parsed.push(node);
  });
  if (
    captured.length !== source.seeds.length ||
    parsed.length !== captured.length ||
    parsed.some(
      (node, index) =>
        captured[index] !== source.seeds[index]!.node ||
        node.type.name !== captured[index]!.type.name ||
        node.attrs.value !== captured[index]!.attrs.value
    )
  )
    return slice;
  // The validated operation and payload prove lineage; these are the parser's new nodes.
  return recordHtmlSlice(
    slice,
    parsed.map((node, index) => ({
      node,
      fact: source.seeds[index]!.fact,
    }))
  );
}

/** `@milkdown/plugin-clipboard`'s own way to put a slice in the document, which that module does
 *  not export: an unmarked text alone takes the marks at the caret, anything else is the slice. */
function dispatchPasteSlice(view: EditorView, slice: Slice): boolean {
  const node = isTextOnlySlice(slice);
  if (node) {
    view.dispatch(view.state.tr.replaceSelectionWith(node, true));
    return true;
  }
  try {
    view.dispatch(
      recordIncomingHtml(view.state.tr, slice, htmlSliceSeeds(slice), (tr) => {
        tr.replaceSelection(slice);
      })
    );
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
  const flattened = recordHtmlSlice(inlineSlice(slice.content, schema), htmlSliceSeeds(slice));
  view.dispatch(
    recordIncomingHtml(view.state.tr, flattened, htmlSliceSeeds(flattened), (tr) => {
      tr.replaceSelection(flattened);
    })
  );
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

function fitCell(cellType: NodeType, slice: Slice, attrs?: Attrs): ProseMirrorNode {
  const cell = cellType.createAndFill(attrs);
  if (!cell) throw new Error(`a ${cellType.name} node cannot be filled`);
  return new Transform(cell).replace(0, cell.content.size, slice).doc;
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

function insertClipboardCells(
  state: EditorState,
  dispatch: (tr: Transaction) => void,
  tableStart: number,
  rect: TableRect,
  cells: __Area
): void {
  const sources = cells.rows.map((row) => {
    const source = new Slice(row, 0, 0);
    const roles: Seed[] = [];
    row.descendants((node) => {
      if (node.type.name === "html") roles.push({ node, fact: { role: "inline", token: {} } });
    });
    return { source, roles };
  });
  __insertCells(
    state,
    (tr) => {
      // The pinned native producer appends one fitted replacement per source row, in order.
      const first = tr.steps.length - sources.length;
      const records = sources.flatMap((source, index) => {
        const step = tr.steps[first + index];
        return step instanceof ReplaceStep && step.slice.content.eq(source.source.content)
          ? [{ ...source, step: first + index }]
          : [];
      });
      tr.setMeta(incomingAtomsKey, [...(tr.getMeta(incomingAtomsKey) ?? []), ...records]);
      dispatch(tr);
    },
    tableStart,
    rect,
    cells
  );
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
    insertClipboardCells(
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
    insertClipboardCells(state, view.dispatch, rect.tableStart, rect, fitCells(cells, rect));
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
  const context = {
    remark: ctx.get(remarkCtx),
    schema,
    serialize: (doc: ProseMirrorNode) => ctx.get(serializerCtx)(doc),
  };
  const parsePlainText = (text: string): Slice | null => {
    const doc = ctx.get(parserCtx)(text);
    if (!doc || typeof doc === "string") return null;
    const dom = DOMSerializer.fromSchema(schema).serializeFragment(withHardBreaks(doc.content));
    const source = parsedHtmlSeeds(doc);
    const spans = Array.from(dom.querySelectorAll('span[data-type="html"]'));
    const findPositions = spans.map((span) => ({
      node: span.parentNode!,
      offset: Array.from(span.parentNode!.childNodes).indexOf(span),
      pos: undefined as number | undefined,
    }));
    const slice = DOMParser.fromSchema(schema).parseSlice(dom, { findPositions });
    const roles: Seed[] = [];
    slice.content.descendants((node, pos) => {
      if (node.type.name !== "html") return;
      const index = findPositions.findIndex((marker) => marker.pos === pos);
      const seed = source[index];
      roles.push({ node, fact: seed?.node.attrs.value === node.attrs.value ? seed.fact : null });
    });
    return recordHtmlSlice(slice, roles);
  };
  ctx.update(editorViewOptionsCtx, (prev) => ({
    ...prev,
    handlePaste: (view, event, slice) => {
      const incoming = slice && copiedHtmlSlice(slice, event.clipboardData);
      return (
        prev.handlePaste?.(view, event, incoming) ||
        pasteIntoTable(
          view,
          event,
          incoming && classifyHtmlSlice(incoming, context),
          parsePlainText
        )
      );
    },
  }));
  const key = new PluginKey("LEGION_CLIPBOARD_PASTE");
  return new Plugin({
    key,
    view(view) {
      return {
        destroy() {
          // Plugin views are recreated during reconfiguration without ending the copy session.
          const source = clipboardSource;
          queueMicrotask(() => {
            if (
              source?.owner === view &&
              clipboardSource === source &&
              (view.isDestroyed || !key.get(view.state))
            ) {
              clipboardSource = undefined;
            }
          });
        },
      };
    },
    props: {
      handleDOMEvents: {
        copy: copyHtmlSource,
        cut: copyHtmlSource,
      },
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
          const incoming = copiedHtmlSlice(preProcessedSlice, clipboardData);
          return pasteKeepingIsolating(view, classifyHtmlSlice(incoming, context), schema);
        }
        // HTML without the slice ProseMirror parses: Milkdown's clipboard plugin parses it.
        if (html.length > 0) return false;
        const opened = parsePlainText(text);
        if (!opened) return false;
        return pasteKeepingIsolating(
          view,
          recordHtmlSlice(Slice.maxOpen(opened.content, false), htmlSliceSeeds(opened)),
          schema
        );
      },
    },
  });
});
