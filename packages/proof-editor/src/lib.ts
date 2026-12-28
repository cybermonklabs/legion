import {
  defaultValueCtx,
  Editor,
  editorViewCtx,
  parserCtx,
  prosePluginsCtx,
  remarkCtx,
  remarkStringifyOptionsCtx,
  rootCtx,
  schemaCtx,
  serializerCtx,
} from "@milkdown/core";
import type { Ctx, MilkdownPlugin } from "@milkdown/ctx";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { clipboard } from "@milkdown/plugin-clipboard";
import {
  type CollabService,
  collab,
  collabServiceCtx,
  type YSyncOpts,
} from "@milkdown/plugin-collab";
import { cursor } from "@milkdown/plugin-cursor";
import { history } from "@milkdown/plugin-history";
import { listener } from "@milkdown/plugin-listener";
import {
  commonmark,
  linkSchema,
  remarkAddOrderInListPlugin,
  remarkHtmlTransformer,
  remarkInlineLinkPlugin,
  remarkLineBreak,
  remarkMarker,
  remarkPreserveEmptyLinePlugin,
} from "@milkdown/preset-commonmark";
import { remarkGFMPlugin, tableEditingPlugin } from "@milkdown/preset-gfm";
import { nord } from "@milkdown/theme-nord";
import { ParserState } from "@milkdown/transformer";
import { setCurrentActor } from "proof-sdk-upstream/src/editor/actor";
import {
  agentCursorCtx,
  agentCursorPlugin,
} from "proof-sdk-upstream/src/editor/plugins/agent-cursor";
import { arrowCommentPlugin } from "proof-sdk-upstream/src/editor/plugins/arrow-comment";
import {
  collabCursorBuilder,
  collabSelectionBuilder,
} from "proof-sdk-upstream/src/editor/plugins/collab-cursors";
import { findHighlightsPlugin } from "proof-sdk-upstream/src/editor/plugins/find-highlights";
import type { HeatMapMode } from "proof-sdk-upstream/src/editor/plugins/heatmap-decorations";
import {
  heatmapCtx,
  heatmapPlugin,
} from "proof-sdk-upstream/src/editor/plugins/heatmap-decorations";
import { markPopoverPlugin } from "proof-sdk-upstream/src/editor/plugins/mark-popover";
import { markdownLinkClickPlugin } from "proof-sdk-upstream/src/editor/plugins/markdown-link-click";
import {
  applyRemoteMarks as applyRemoteMarksMutation,
  marksPlugins,
  type StoredMark,
  setDefaultMarkdownParser,
} from "proof-sdk-upstream/src/editor/plugins/marks";
import { placeholderPlugin } from "proof-sdk-upstream/src/editor/plugins/placeholder";
import { suggestionsPlugins } from "proof-sdk-upstream/src/editor/plugins/suggestions";
import { tableKeyboardPlugin } from "proof-sdk-upstream/src/editor/plugins/table-keyboard";
import { taskCheckboxesPlugin } from "proof-sdk-upstream/src/editor/plugins/task-checkboxes";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { yCursorPluginKey, ySyncPluginKey } from "y-prosemirror";
import type { Awareness } from "y-protocols/awareness";
import * as Y from "yjs";
import { relaxAskContentCheck } from "./ask-content";
import { brokenAskInputGuards, keepUnselectedAskBlocks } from "./ask-content-plugin";
import { authoredTrackerPlugin } from "./authored-tracker";
import { autolinkHandlers } from "./autolink-address";
import {
  assertCreatable,
  type BlockSchema,
  creatableDomParser,
  type HostBlockRenderer,
} from "./block-schema";
import { caretAfterTypingPlugin } from "./caret-after-typing";
import { caretBeforeEnterPlugin } from "./caret-before-enter";
import { caretOnFocusPlugin } from "./caret-on-focus";
import { caretThroughTheirChangesPlugin } from "./caret-through-their-changes";
import { cellLineWidthsPlugin } from "./cell-line-widths-plugin";
import { clipboardPastePlugin } from "./clipboard-paste";
import type { CodeHighlighter } from "./code-highlighting";
import { codeHighlightingPlugin } from "./code-highlighting-plugin";
import { collabCursorPlugin } from "./collab-cursor-plugin";
import { copySelectionPlugin } from "./copy-selection";
import type { ProofEditorAccess } from "./dispatch-action-bar";
import {
  commentOnSelection,
  defineSelection,
  dispatchActionBarPlugin,
  setAccess,
} from "./dispatch-action-bar";
import { dispatchMarkEventsPlugin } from "./dispatch-mark-events";
import type { MarkAction, RecordMarkPlacement, SelectionBarActionKind } from "./dispatch-marks";
import { dispatchMarkHandler } from "./dispatch-marks";
import { registerPopoverHookInstance } from "./dispatch-popover-hook";
import type { BlockMark, ChangeDecorations } from "./display-decorations";
import { type DocumentJSON, documentFromJSON } from "./document-json";
import { type DocumentLoadOptions, loadDocument } from "./document-load";
import { BLOCK_ID_DOM_ATTR, blockIdOf } from "./editor/schema/block-ids";
import { blockIdPlugins } from "./editor/schema/block-ids-plugin";
import { withoutLeafMarks } from "./editor/schema/leaf-marks";
import { withoutRefusedMarks } from "./editor/schema/refused-marks";
import {
  setChangeDecorations as applyChangeDecorations,
  editorChangeDecorationsPlugin,
} from "./editor-change-decorations";
import {
  setBlockMarks as applyBlockMarks,
  editorHighlightsPlugin,
  pulseHighlight,
  setActiveHighlights,
} from "./editor-highlights";
import { menuKeyDown } from "./editor-menu";
import { nonInterruptingSublistJoin } from "./empty-list-paragraph";
import {
  type EditorInsertHost,
  fileIntakePlugin,
  insertPendingPicture,
  type PendingPicture,
  type RetryPlace,
  removePendingPicture,
  resolvePendingPicture,
  setEditorInsertHost,
} from "./file-insertion";
import { firstTextTimingPlugin } from "./first-text-timing";
import { saveInputBeforeTeardown } from "./flush-input";
import { foldAnchor } from "./fold-anchor";
import { hardBreakHandlers } from "./hard-break-before-html";
import { insertMenuPlugin } from "./insert-menu";
import { linkBoxPlugin } from "./link-box";
import { type LinkPreviewDrawer, linkPreviewsPlugin } from "./link-previews";
import { configureListTab, listTabPlugin } from "./list-tab";
import { mermaidCodeBlockPlugin } from "./mermaid-code-block-view";
import type { MermaidDrawer } from "./mermaid-svg";
import {
  blockSchemaPlugins,
  codeBlockSchemaExt,
  configureDispatchLinks,
  dispatchMarkPlugins,
  frontmatterSchema,
  milkdownRemarkPlugins,
  proofMarkPlugins,
  sublistOnMarkerLineSchema,
} from "./milkdown-plugins";
import { nestingRoomPlugin } from "./nesting-room";
import { outlinerActionsPlugin, outlinerGfm } from "./outliner-actions";
import { outlinerControlsPlugin } from "./outliner-controls";
import { outlinerFoldsPlugin, revealFoldsAt } from "./outliner-folds";
import {
  afterTheComposition,
  buildTheDocumentInBatches,
  endOfTask,
  type ProsemirrorMapping,
  readThePage,
} from "./progressive-build";
import { proofMarkHandler } from "./proof-mark-writer";
import { recordMarkHistoryPlugin } from "./record-mark-history";
import type { RemarkOutcome, RetypeOutcome } from "./record-mark-retype";
import {
  remarkRecordMark,
  removeRecordMark,
  retypeMark as retypeRecordMark,
} from "./record-mark-retype";
import {
  setReferences as applyReferences,
  referenceDecorationsPlugin,
} from "./reference-decorations";
import type { EditorReferencePicker, ReferenceInsertion } from "./reference-picker";
import {
  insertReference as applyReferenceInsertion,
  setReferencePicker as applyReferencePicker,
  referencePickerPlugin,
} from "./reference-picker";
import type { EditorReferences } from "./reference-titles";
import { applyParseRemarkPlugins } from "./remark-plugins";
import { type ScrollerLabels, scrollerNamesPlugin } from "./scroller-names";
import {
  connectWithLocalUndo,
  connectWithSharedUndo,
  releaseSharedUndo,
  sharedUndoBatchPlugin,
  startSharedUndo,
  withLocalUndoKeys,
  withSharedUndoKeys,
} from "./shared-undo";
import {
  liveTableCellSchemas,
  noneInHeaderCells,
  withNullAlignmentsAsNone,
} from "./table-cell-alignment";
import { proofTableEditingPlugin } from "./table-editing";
import { tableMenuPlugin } from "./table-menu";
import { relaxTableContentCheck, tableRepairPlugin } from "./table-repair";
import { taskFormCommentPlugin } from "./task-form-comment-plugin";
import { trailingNewlineInputPlugin } from "./trailing-newline-input";
import { createTypedBlockCommands, type TypedBlockCommands } from "./typed-block-commands";
import { keepTheEditableInItsBox } from "./view-container";
import { wholeTextInputPlugin } from "./whole-text-input";

export { TextSelection } from "@milkdown/kit/prose/state";
export type {
  EditorView,
  NodeView,
  NodeViewConstructor,
  ViewMutationRecord,
} from "@milkdown/kit/prose/view";
export type { StoredMark } from "proof-sdk-upstream/src/editor/plugins/marks";
export type { Doc as YDoc } from "yjs";
export { holdEditsToBlock } from "./block-edit-hold";
export type {
  BlockAttributeKind,
  BlockAttributeSchema,
  BlockSchema,
  BlockTypeSchema,
  HostBlockRenderer,
} from "./block-schema";
export type { CodeHighlighter, CodeToken } from "./code-highlighting";
export type { ProofEditorAccess } from "./dispatch-action-bar";
export type {
  MarkAction,
  PopoverActionKind,
  RecordMarkPlacement,
  SelectionBarActionKind,
} from "./dispatch-marks";
export { DOMSerializer, type ProseMirrorNode } from "./display";
export type {
  BlockMark,
  BlockWidget,
  ChangeDecorations,
  TextDecoration,
} from "./display-decorations";
export type { DocumentJSON, DocumentMarkJSON } from "./document-json";
export {
  BLOCK_ID_ATTR,
  BLOCK_ID_DOM_ATTR,
  blockIdOf,
  isIdentifiedBlock,
} from "./editor/schema/block-ids";
export type {
  EditorInsertHost,
  FileInsertion,
  PendingPicture,
  RetryPlace,
} from "./file-insertion";
export type { LinkPreviewDrawer } from "./link-previews";
export { createProofDoc } from "./proof-doc";
export type {
  RemarkOutcome,
  RemarkRefusal,
  RetypedMark,
  RetypeOutcome,
  RetypeRefusal,
} from "./record-mark-retype";
export type {
  EditorReferencePicker,
  ReferenceInsertion,
  ReferencePickerCaret,
} from "./reference-picker";
export type {
  EditorReferences,
  OfferedReference,
  ReferenceCandidate,
  ReferenceTarget,
} from "./reference-titles";
export type { ScrollerLabels } from "./scroller-names";
export type {
  TypedBlockAttributes,
  TypedBlockAttributeValue,
  TypedBlockCommandContext,
  TypedBlockCommands,
  TypedBlockMenuItem,
} from "./typed-block-commands";
export { createTypedBlockCommands } from "./typed-block-commands";
export {
  type AnchoredBlock,
  type AnchoredBlockHost,
  AnchoredBlockView,
  type AskStateOf,
  askBlockEditingPlugin,
  editingAskBlockPos,
  portalSlot,
  readingsInOpenAsks,
  readingsInOpenAsksPlugin,
  SlottedBlockView,
} from "./typed-block-views";

const FOCUS_SCROLL: ScrollIntoViewOptions = { behavior: "auto", block: "center" };

export interface ProofEditorUser {
  name: string;
  color: string;
}

export interface CreateProofEditorOptions {
  ydoc: Y.Doc;
  awareness?: Awareness | null;
  user: ProofEditorUser;
  access?: ProofEditorAccess;
  undo?: "shared" | "local";
  onMarkAction?: (action: MarkAction) => void | Promise<void>;
  onDefine?: () => void;
  onQuoteReply?: (view: EditorView, selection: Range) => void;
  onMarkClick?: (markId: string) => void;
  onMarkHover?: (markId: string | null) => void;
  heatMapMode?: HeatMapMode;
  blockSchema?: BlockSchema;
  renderBlock?: HostBlockRenderer;
  documentRef?: string;
  drawMermaid?: MermaidDrawer;
  highlightCode?: CodeHighlighter;
  drawLinkPreview?: LinkPreviewDrawer;
  beforeBuild?: (view: EditorView) => void;
  onBatch?: (building: readonly string[]) => (() => void) | undefined;
  betweenBatches?: (batchesDone: number) => Promise<void>;
  proofMarks?: boolean;
  scrollerLabels?: ScrollerLabels;
  firstTextTiming?: string;
  onFirstText?: (hasWords: boolean) => void;
}

export interface ProofEditorHandle extends TypedBlockCommands {
  view: EditorView;
  getMarkdown(): string;
  setMarkdown(markdown: string, options?: DocumentLoadOptions): void;
  setDocumentJSON(tree: DocumentJSON): void;
  markOffsets(): Map<string, number>;
  setAccess(access: ProofEditorAccess): void;
  applyRemoteMarks(
    metadata: Record<string, StoredMark>,
    options?: { hydrateAnchors?: boolean }
  ): void;
  removeMark(markId: string): void;
  retypeMark(markId: string, kind: SelectionBarActionKind): RetypeOutcome;
  remarkMark(
    markId: string,
    kind: SelectionBarActionKind,
    quote: string,
    placement: RecordMarkPlacement | null
  ): RemarkOutcome;
  commentOnSelection(): boolean;
  defineSelection(): boolean;
  focusMark(markId: string, options?: { reveal?: boolean }): boolean;
  focusBlock(blockId: string, options?: { reveal?: boolean }): boolean;
  setActiveMarks(markIds: readonly string[]): void;
  setActiveBlocks(blockIds: readonly string[]): void;
  setBlockMarks(marks: readonly BlockMark[]): void;
  setChangeDecorations(decorations: ChangeDecorations): void;
  setReferences(references: EditorReferences | null): void;
  setReferencePicker(picker: EditorReferencePicker | null): void;
  insertReference(insertion: ReferenceInsertion): boolean;
  setInsertHost(host: EditorInsertHost | null): void;
  resolvePendingPicture(address: string, markdown: string): boolean;
  removePendingPicture(address: string): RetryPlace | undefined;
  insertPendingPicture(place: RetryPlace, picture: PendingPicture): boolean;
  blockIdAtSelection(): string | null;
  quoteSourceSnapshot(
    from: number,
    to: number,
    selectedContent?: { from: number; to: number }
  ): string | undefined;
  reveal(): void;
  destroy(): Promise<void>;
}

const quoteParagraphSnapshotSeparator = "\xff".repeat(10);
const quoteMarkKinds: Record<string, "formatting" | "record"> = {
  dispatchAsk: "record",
  emphasis: "formatting",
  inlineCode: "formatting",
  link: "formatting",
  proofApproved: "record",
  proofAuthored: "record",
  proofComment: "record",
  proofFlagged: "record",
  proofSuggestion: "record",
  strike_through: "formatting",
  strong: "formatting",
};

interface QuoteParagraphRun {
  text: string;
  marks: string;
  href: string;
  title: string;
}

function quoteParagraphRuns(
  block: ProseMirrorNode,
  from: number,
  to: number
): QuoteParagraphRun[] | undefined {
  const runs: QuoteParagraphRun[] = [];
  const content = block.content.cut(from, to);
  for (let index = 0; index < content.childCount; index++) {
    const node = content.child(index);
    if (node.text === undefined) return undefined;
    const marks: string[] = [];
    for (const { type } of node.marks) {
      switch (quoteMarkKinds[type.name]) {
        case "formatting":
          marks.push(type.name);
          break;
        case "record":
          break;
        default:
          return undefined;
      }
    }
    const link = node.marks.find((mark) => mark.type.name === "link");
    const run = {
      text: node.text.replaceAll("\u0000", "\uFFFD"),
      marks: marks.sort().join(" "),
      href: typeof link?.attrs.href === "string" ? link.attrs.href : "",
      title: typeof link?.attrs.title === "string" ? link.attrs.title : "",
    };
    const previous = runs.at(-1);
    if (
      previous !== undefined &&
      previous.marks === run.marks &&
      previous.href === run.href &&
      previous.title === run.title
    ) {
      previous.text += run.text;
    } else {
      runs.push(run);
    }
  }
  return runs;
}

function quoteParagraphSelection(
  doc: ProseMirrorNode,
  from: number,
  to: number,
  selectedContent?: { from: number; to: number }
) {
  const first = doc.resolve(selectedContent?.from ?? from);
  const last = doc.resolve(selectedContent?.to ?? to);
  const depth = first.depth;
  if (
    depth === 0 ||
    last.depth !== depth ||
    first.parent.type.name !== "paragraph" ||
    last.parent.type.name !== "paragraph" ||
    first.start(depth - 1) !== last.start(depth - 1) ||
    from < first.before() ||
    from >= first.end() ||
    to <= last.start() ||
    to > last.after()
  ) {
    return undefined;
  }
  const parent = first.node(depth - 1);
  const start = first.index(depth - 1);
  const end = last.index(depth - 1);
  if (start >= end) return undefined;

  const blockquotes: string[] = [];
  for (let level = 1; level < depth; level++) {
    const block = first.node(level);
    const id = blockIdOf(block);
    if (block.type.name !== "blockquote" || id === null) return undefined;
    blockquotes.push(id);
  }
  const paragraphs = [];
  for (let index = start; index <= end; index++) {
    const block = parent.child(index);
    const id = blockIdOf(block);
    if (block.type.name !== "paragraph" || id === null) return undefined;
    const startOffset = index === start ? Math.max(0, from - first.start()) : 0;
    const endOffset =
      index === end ? Math.min(to - last.start(), block.content.size) : block.content.size;
    const runs = quoteParagraphRuns(block, startOffset, endOffset);
    if (runs === undefined) return undefined;
    paragraphs.push({ block_id: id, from: startOffset, to: endOffset, runs });
  }
  return { version: 1, blockquotes, paragraphs };
}

function installCollabCursorsWhenReady(
  view: EditorView,
  ctx: Ctx,
  collabService: CollabService,
  awareness: Awareness,
  isAlive: () => boolean
): void {
  const hasCursorPlugin = () =>
    view.state.plugins.some((plugin) => plugin.spec.key === yCursorPluginKey);

  const maxAttempts = 120;
  const attemptInstall = (attempt: number) => {
    if (!isAlive() || hasCursorPlugin()) return;
    if (view.composing) {
      void afterTheComposition(view).then(() => attemptInstall(attempt));
      return;
    }

    let mappingReady = false;
    try {
      const ystate = ySyncPluginKey.getState(view.state);
      const mapping = ystate?.binding?.mapping;
      if (mapping && typeof mapping.size === "number" && mapping.size > 0) mappingReady = true;
    } catch {}

    if (!mappingReady) {
      if (attempt < maxAttempts) requestAnimationFrame(() => attemptInstall(attempt + 1));
      return;
    }

    try {
      collabService.setAwareness(awareness);
    } catch {}

    try {
      const cursorPlugin = collabCursorPlugin(awareness);
      const nextPlugins = view.state.plugins.concat(cursorPlugin);
      ctx.set(prosePluginsCtx, nextPlugins);
      readThePage(view);
      view.updateState(view.state.reconfigure({ plugins: nextPlugins }));
    } catch (error) {
      console.warn("[@sjawhar/proof-editor] failed to install yCursor plugin", error);
    }
  };

  attemptInstall(0);
}

function cssEscapeAttrValue(value: string): string {
  if (typeof CSS !== "undefined" && typeof CSS.escape === "function") return CSS.escape(value);
  return value.replace(/["\\]/g, "\\$&");
}

function installSelfHealingParser(ctx: Ctx): void {
  const schema = ctx.get(schemaCtx);
  const remark = ctx.get(remarkCtx);
  let parse = ctx.get(parserCtx);
  ctx.set(parserCtx, (markdown) => {
    let parsed: ProseMirrorNode;
    try {
      parsed = parse(markdown);
    } catch (error) {
      parse = ParserState.create(schema, remark);
      throw error;
    }
    return withoutLeafMarks(withoutRefusedMarks(parsed));
  });
}

function installCreationGate(ctx: Ctx, blockSchema: BlockSchema): void {
  const schema = ctx.get(schemaCtx);
  schema.cached.domParser = creatableDomParser(schema, blockSchema);
  const parse = ctx.get(parserCtx);
  ctx.set(parserCtx, (markdown) => {
    const doc = parse(markdown);
    assertCreatable(blockSchema, doc.content);
    return doc;
  });
}

export interface ProofEditorConstruction {
  bind(): Promise<ProofEditorHandle>;
  setAccess(access: ProofEditorAccess): void;
  destroy(): Promise<void>;
  /** Has the editor take the input its page holds that it has not read yet, an open
   *  composition's text among it, and answers once `saved` says that input is a saved row
   *  (`./flush-input.ts`). A host calls it before it tears the editor down: the teardown would
   *  lose that input. */
  saveInputBeforeTeardown(saved: () => Promise<void>): Promise<void>;
  readonly view: EditorView;
}

export async function constructProofEditor(
  root: HTMLElement,
  opts: CreateProofEditorOptions
): Promise<ProofEditorConstruction> {
  root.classList.add("proof-editor");
  hide(root);
  const claim = {};
  rootsEditors.set(root, claim);
  try {
    return await theConstruction(root, opts, claim);
  } catch (error) {
    if (holdsRoot(root, claim)) {
      rootsEditors.delete(root);
      show(root);
    }
    throw error;
  }
}

const rootsEditors = new WeakMap<HTMLElement, object>();

function holdsRoot(root: HTMLElement, claim: object): boolean {
  return rootsEditors.get(root) === claim;
}

function hide(root: HTMLElement): void {
  root.style.setProperty("display", "none");
}

function show(root: HTMLElement): void {
  root.style.removeProperty("display");
}

const PRESET_REMARK_PLUGINS: ReadonlySet<MilkdownPlugin> = new Set(
  [
    remarkAddOrderInListPlugin,
    remarkInlineLinkPlugin,
    remarkLineBreak,
    remarkHtmlTransformer,
    remarkMarker,
    remarkPreserveEmptyLinePlugin,
    remarkGFMPlugin,
  ].flat()
);

const commonmarkPreset = commonmark.filter((plugin) => !PRESET_REMARK_PLUGINS.has(plugin));

const gfmPreset = outlinerGfm
  .filter((plugin) => !PRESET_REMARK_PLUGINS.has(plugin))
  .map((plugin) => (plugin === tableEditingPlugin ? proofTableEditingPlugin : plugin));

async function theConstruction(
  root: HTMLElement,
  opts: CreateProofEditorOptions,
  claim: object
): Promise<ProofEditorConstruction> {
  setCurrentActor(`human:${opts.user.name}`);
  let alive = true;
  const heatMapMode: HeatMapMode = opts.heatMapMode ?? "background";
  const proofMarks = opts.proofMarks ?? true;
  const sharedUndo = opts.undo === "shared";

  const builder = Editor.make()
    .config((ctx) => {
      ctx.set(rootCtx, root);
      ctx.set(defaultValueCtx, "");
      configureDispatchLinks(ctx);
      configureListTab(ctx);
    })
    .config(nord)
    .use(linkSchema)
    .use(commonmarkPreset)
    .use(clipboardPastePlugin)
    .use(gfmPreset)
    .use(
      milkdownRemarkPlugins({
        rawHtml: "refuse",
        softBreaks: "inline",
        typedBlocks: opts.blockSchema
          ? { mode: "live", blockSchema: opts.blockSchema, written: true }
          : { mode: "none" },
      })
    )
    .use(frontmatterSchema)
    .use(codeBlockSchemaExt)
    .use(
      opts.blockSchema
        ? blockSchemaPlugins(opts.blockSchema, opts.renderBlock, opts.documentRef)
        : []
    )
    .use(blockIdPlugins)
    .use(sublistOnMarkerLineSchema)
    .use(liveTableCellSchemas)
    .use(noneInHeaderCells)
    .use(history)
    .use(listener)
    .use(collab)
    .use(cursor)
    .use(clipboard)
    .use(proofMarkPlugins)
    .use(dispatchMarkPlugins)
    .use(heatmapCtx)
    .use(agentCursorCtx)
    .use(proofMarks ? authoredTrackerPlugin : [])
    .use(heatmapPlugin)
    .use(agentCursorPlugin)
    .use(suggestionsPlugins);

  const marginMode = Boolean(opts.onMarkClick || opts.onMarkHover);
  if (marginMode) {
    builder.use(
      dispatchMarkEventsPlugin({ onMarkClick: opts.onMarkClick, onMarkHover: opts.onMarkHover })
    );
  } else if (proofMarks) {
    builder.use(markPopoverPlugin).use(arrowCommentPlugin);
  }
  if (proofMarks)
    builder.use(
      dispatchActionBarPlugin({
        by: opts.user.name,
        onMarkAction: opts.onMarkAction,
        onDefine: opts.onDefine,
        onQuoteReply: opts.onQuoteReply,
      })
    );

  const editor = await builder
    .use(findHighlightsPlugin)
    .use(taskCheckboxesPlugin)
    .use(taskFormCommentPlugin)
    .use(mermaidCodeBlockPlugin(opts.drawMermaid, opts.scrollerLabels))
    .use(codeHighlightingPlugin(opts.highlightCode))
    .use(copySelectionPlugin)
    .use(scrollerNamesPlugin(opts.scrollerLabels))
    .use(firstTextTimingPlugin(opts.firstTextTiming, opts.onFirstText))
    .use(linkPreviewsPlugin(opts.drawLinkPreview))
    .use(markdownLinkClickPlugin)
    .use(marksPlugins)
    .use(tableKeyboardPlugin)
    .use(wholeTextInputPlugin)
    .use(trailingNewlineInputPlugin)
    .use(caretAfterTypingPlugin)
    .use(caretThroughTheirChangesPlugin(opts.ydoc))
    .use(caretBeforeEnterPlugin)
    .use(caretOnFocusPlugin)
    .use(recordMarkHistoryPlugin)
    .use(editorHighlightsPlugin)
    .use(editorChangeDecorationsPlugin)
    .use(referenceDecorationsPlugin)
    .use(referencePickerPlugin)
    .use(listTabPlugin)
    .use(outlinerFoldsPlugin)
    .use(outlinerActionsPlugin(opts.blockSchema))
    .use(outlinerControlsPlugin)
    .use(placeholderPlugin)
    .use(keepUnselectedAskBlocks)
    .use(tableRepairPlugin)
    .use(tableMenuPlugin)
    .use(cellLineWidthsPlugin)
    .use(nestingRoomPlugin)
    .use(insertMenuPlugin)
    .use(linkBoxPlugin(opts.blockSchema))
    .use(fileIntakePlugin)
    .use(sharedUndo ? sharedUndoBatchPlugin : [])
    .config((ctx) => {
      ctx.update(remarkStringifyOptionsCtx, (prev) => ({
        ...prev,
        handlers: {
          ...(prev.handlers ?? {}),
          proofMark: proofMarkHandler,
          dispatchMark: dispatchMarkHandler,
          ...hardBreakHandlers,
          ...autolinkHandlers,
        },
        join: [...(prev.join ?? []), nonInterruptingSublistJoin],
      }));
      ctx.set(heatmapCtx.key, { mode: heatMapMode });
    })
    .create();

  editor.action((ctx) => {
    installSelfHealingParser(ctx);
    if (opts.blockSchema) installCreationGate(ctx, opts.blockSchema);
    setDefaultMarkdownParser(ctx.get(parserCtx));
  });

  const view = editor.ctx.get(editorViewCtx);
  keepTheEditableInItsBox(editor.ctx, view);

  view.setProps(
    (sharedUndo ? withSharedUndoKeys : withLocalUndoKeys)({
      ...brokenAskInputGuards,
      handleKeyDown(view, event) {
        if (menuKeyDown(view, event)) return true;
        return brokenAskInputGuards.handleKeyDown?.(view, event) ?? false;
      },
    })
  );
  let currentAccess: ProofEditorAccess = opts.access ?? "edit";
  const applyAccess = (access: ProofEditorAccess) => {
    currentAccess = access;
    setAccess(view, access);
    view.setProps({ editable: () => access === "edit" });
  };
  applyAccess(currentAccess);

  opts.beforeBuild?.(view);

  const collabService = editor.ctx.get(collabServiceCtx);
  relaxAskContentCheck(editor.ctx.get(schemaCtx));
  relaxTableContentCheck(editor.ctx.get(schemaCtx));
  collabService.bindDoc(opts.ydoc);
  collabService.mergeOptions({
    yCursorOpts: { cursorBuilder: collabCursorBuilder, selectionBuilder: collabSelectionBuilder },
  });
  const unregisterPopoverHook =
    marginMode || !proofMarks ? () => {} : registerPopoverHookInstance(view, opts.onMarkAction);

  const typedBlockCommands = createTypedBlockCommands({
    blockSchema: opts.blockSchema,
    documentRef: opts.documentRef,
    getState: () => view.state,
    dispatch: (transaction) => {
      if (view.isDestroyed) return;
      view.dispatch(transaction);
    },
  });

  let torndown: Promise<void> = Promise.resolve();

  const handle: ProofEditorHandle = {
    view,
    insertTypedBlock(typeName, attrs) {
      return view.isDestroyed ? false : typedBlockCommands.insertTypedBlock(typeName, attrs);
    },
    retypeBlock(blockId, typeName, attrs) {
      return view.isDestroyed ? false : typedBlockCommands.retypeBlock(blockId, typeName, attrs);
    },
    setBlockAttributes(blockId, attrs) {
      return view.isDestroyed ? false : typedBlockCommands.setBlockAttributes(blockId, attrs);
    },
    blockMenuItems() {
      return view.isDestroyed ? [] : typedBlockCommands.blockMenuItems();
    },
    getMarkdown(): string {
      const serializer = editor.ctx.get(serializerCtx);
      return serializer(view.state.doc);
    },
    setMarkdown(markdown: string, options?: DocumentLoadOptions): void {
      if (view.isDestroyed) return;
      const importParser = ParserState.create(
        editor.ctx.get(schemaCtx),
        applyParseRemarkPlugins(unified().use(remarkParse), {
          rawHtml: "refuse",
          softBreaks: "space",
          typedBlocks: opts.blockSchema
            ? {
                mode: "live",
                blockSchema: opts.blockSchema,
                getSchema: () => editor.ctx.get(schemaCtx),
              }
            : { mode: "none" },
        }) as never
      );
      // This parser is its own, so the shared parserCtx's rules are applied here too: no inline
      // leaf of an imported document carries a mark (./editor/schema/leaf-marks.ts), and it holds
      // no mark Go's reader refuses (./editor/schema/refused-marks.ts).
      const parsed = withoutLeafMarks(withoutRefusedMarks(importParser(markdown)));
      if (opts.blockSchema && currentAccess === "edit")
        assertCreatable(opts.blockSchema, parsed.content);
      loadDocument(editor.ctx, view, parsed.content, options);
    },
    setDocumentJSON(tree: DocumentJSON): void {
      const document = withNullAlignmentsAsNone(
        withoutLeafMarks(withoutRefusedMarks(documentFromJSON(editor.ctx.get(schemaCtx), tree)))
      );
      loadDocument(editor.ctx, view, document.content);
    },
    markOffsets(): Map<string, number> {
      const offsets = new Map<string, number>();
      const rootTop = root.getBoundingClientRect().top;
      for (const span of view.dom.querySelectorAll<HTMLElement>("[data-id]")) {
        const id = span.dataset.id;
        if (id && !offsets.has(id))
          offsets.set(id, foldAnchor(span).getBoundingClientRect().top - rootTop);
      }
      return offsets;
    },
    setAccess(access: ProofEditorAccess): void {
      if (view.isDestroyed) return;
      applyAccess(access);
    },
    applyRemoteMarks(
      metadata: Record<string, StoredMark>,
      options?: { hydrateAnchors?: boolean }
    ): void {
      if (view.isDestroyed) return;
      applyRemoteMarksMutation(view, metadata, options);
    },
    removeMark(markId: string): void {
      if (view.isDestroyed) return;
      removeRecordMark(view, markId);
    },
    retypeMark(markId: string, kind: SelectionBarActionKind): RetypeOutcome {
      if (view.isDestroyed) return { refused: "missing" };
      return retypeRecordMark(view, markId, kind, opts.user.name);
    },
    remarkMark(
      markId: string,
      kind: SelectionBarActionKind,
      quote: string,
      placement: RecordMarkPlacement | null
    ): RemarkOutcome {
      if (view.isDestroyed) return { refused: "gone" };
      return remarkRecordMark(view, markId, kind, opts.user.name, quote, placement);
    },
    commentOnSelection(): boolean {
      if (view.isDestroyed) return false;
      return commentOnSelection(view);
    },
    defineSelection(): boolean {
      if (view.isDestroyed) return false;
      return defineSelection(view);
    },
    focusMark(markId: string, { reveal = true }: { reveal?: boolean } = {}): boolean {
      const escaped = cssEscapeAttrValue(markId);
      const elements = view.dom.querySelectorAll<HTMLElement>(`[data-id="${escaped}"]`);
      if (elements.length === 0) return false;
      if (reveal) revealFoldsAt(view, elements[0]);
      // `features/doc/refocus-when-settled.ts`).
      foldAnchor(elements[0]).scrollIntoView(FOCUS_SCROLL);
      pulseHighlight(view, "mark", markId);
      return true;
    },
    focusBlock(blockId: string, { reveal = true }: { reveal?: boolean } = {}): boolean {
      const escaped = cssEscapeAttrValue(blockId);
      const element = view.dom.querySelector<HTMLElement>(`[${BLOCK_ID_DOM_ATTR}="${escaped}"]`);
      if (element === null) return false;
      if (reveal) revealFoldsAt(view, element);
      // The editor's own focus scroll again, for a block, at its fold where one still hides it.
      foldAnchor(element).scrollIntoView(FOCUS_SCROLL);
      pulseHighlight(view, "block", blockId);
      return true;
    },
    setActiveMarks(markIds: readonly string[]): void {
      setActiveHighlights(view, "mark", markIds);
    },
    setActiveBlocks(blockIds: readonly string[]): void {
      setActiveHighlights(view, "block", blockIds);
    },
    setBlockMarks(marks: readonly BlockMark[]): void {
      applyBlockMarks(view, marks);
    },
    setChangeDecorations(decorations: ChangeDecorations): void {
      applyChangeDecorations(view, decorations);
    },
    setReferences(references: EditorReferences | null): void {
      applyReferences(view, references);
    },
    setReferencePicker(picker: EditorReferencePicker | null): void {
      applyReferencePicker(view, picker);
    },
    insertReference(insertion: ReferenceInsertion): boolean {
      return applyReferenceInsertion(
        view.state,
        (transaction) => view.dispatch(transaction),
        insertion
      );
    },
    setInsertHost(host: EditorInsertHost | null): void {
      if (alive) setEditorInsertHost(view, host);
    },
    resolvePendingPicture(address, markdown) {
      return alive && resolvePendingPicture(view, editor.ctx.get(parserCtx), address, markdown);
    },
    removePendingPicture(address) {
      return alive ? removePendingPicture(view, address) : undefined;
    },
    insertPendingPicture(place, picture) {
      return alive && insertPendingPicture(view, place, picture);
    },
    blockIdAtSelection(): string | null {
      const $head = view.state.selection.$head;
      for (let depth = $head.depth; depth > 0; depth -= 1) {
        const id = blockIdOf($head.node(depth));
        if (id !== null) return id;
      }
      return null;
    },
    quoteSourceSnapshot(from, to, selectedContent) {
      const sync: { doc: Y.Doc; snapshot?: unknown; prevSnapshot?: unknown } | undefined =
        ySyncPluginKey.getState(view.state);
      if (sync === undefined || sync.snapshot != null || sync.prevSnapshot != null) return undefined;
      let bytes = "";
      for (const byte of Y.encodeSnapshot(Y.snapshot(sync.doc))) bytes += String.fromCharCode(byte);
      const selected = quoteParagraphSelection(view.state.doc, from, to, selectedContent);
      if (selected !== undefined) {
        bytes += quoteParagraphSnapshotSeparator;
        for (const byte of new TextEncoder().encode(JSON.stringify(selected))) {
          bytes += String.fromCharCode(byte);
        }
      }
      return btoa(bytes);
    },
    reveal(): void {
      if (holdsRoot(root, claim)) show(root);
    },
    destroy(): Promise<void> {
      if (!alive) return torndown;
      alive = false;
      if (holdsRoot(root, claim)) {
        rootsEditors.delete(root);
        show(root);
        delete root.dataset.writePath;
      }
      unregisterPopoverHook();
      editor.action((ctx) => {
        const collabService = ctx.get(collabServiceCtx);
        collabService.disconnect();
      });
      if (sharedUndo) releaseSharedUndo(view);
      view.destroy();
      torndown = editor.destroy().then(() => {});
      return torndown;
    },
  };

  const bind = async (): Promise<ProofEditorHandle> => {
    const fragment = opts.ydoc.getXmlFragment("prosemirror");
    try {
      await buildTheDocumentInBatches({
        adopt: (mapping) => {
          const held = editor.ctx.get(prosePluginsCtx);
          const hosts = view.state.plugins.filter((plugin) => !held.includes(plugin));
          if (hosts.length > 0) editor.ctx.set(prosePluginsCtx, [...held, ...hosts]);
          const ySyncOpts: YSyncOpts & { mapping: ProsemirrorMapping } = { mapping };
          collabService.mergeOptions({ ySyncOpts });
          if (sharedUndo) connectWithSharedUndo(view, editor.ctx, collabService, fragment);
          else connectWithLocalUndo(collabService, fragment);
        },
        betweenBatches: opts.betweenBatches,
        fragment,
        live: () => {
          if (sharedUndo) startSharedUndo(view, fragment);
          if (holdsRoot(root, claim)) {
            show(root);
            root.dataset.writePath = "live";
          }
        },
        onBatch: opts.onBatch,
        schema: editor.ctx.get(schemaCtx),
        view,
      });
    } catch (error) {
      void handle.destroy();
      throw error;
    }
    if (!alive) return handle;
    await endOfTask();
    if (!alive) return handle;

    if (opts.awareness) {
      opts.awareness.setLocalStateField("user", opts.user);
      installCollabCursorsWhenReady(view, editor.ctx, collabService, opts.awareness, () => alive);
      await endOfTask();
    }

    return handle;
  };

  return {
    bind,
    destroy: () => handle.destroy(),
    saveInputBeforeTeardown: (saved) => saveInputBeforeTeardown(view, saved),
    setAccess: (access) => handle.setAccess(access),
    view,
  };
}

export async function createProofEditor(
  root: HTMLElement,
  opts: CreateProofEditorOptions
): Promise<ProofEditorHandle> {
  const construction = await constructProofEditor(root, opts);
  return construction.bind();
}

export default createProofEditor;
