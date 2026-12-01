/**
 * Proof Editor — standalone library entry point.
 *
 * Constructs the Milkdown editor + Proof's mark/collab plugin stack WITHOUT
 * the app shell singleton in src/editor/index.ts (ProofEditorImpl) and
 * without any of its ../bridge, ../agent, ../analytics, ../ui imports for
 * auth/websocket/dialogs/analytics.
 *
 * The host owns the Y.Doc and its transport (e.g. HocuspocusProvider); this
 * factory only binds to what it is given via `opts.ydoc` / `opts.awareness`.
 * Mark-affecting user actions (Comment/Suggest/Ask on the selection bar,
 * Reply/Resolve/Accept/Reject on the mark popover) are reported through
 * `opts.onMarkAction` instead of being applied unconditionally — see
 * ./dispatch-action-bar.ts and ./dispatch-popover-hook.ts for the two
 * distinct interception mechanisms this required.
 *
 * Construction and collab-wiring below is adapted from src/editor/index.ts's
 * `ProofEditorImpl.init()` (plugin `.use()` chain) and `initFromShare()`'s
 * collab activation + `installCollabCursorsWhenReady()` — copied, not
 * imported, so this file has zero dependency on the ProofEditorImpl class or
 * any app-shell singleton.
 */

import { BLOCK_ID_DOM_ATTR, blockIdOf, blockIdPlugins } from './editor/schema/block-ids';
import { withoutLeafMarks } from './editor/schema/leaf-marks';
import { documentFromJSON, type DocumentJSON } from './document-json';
import {
  assertCreatable,
  blockSchemaPlugins,
  creatableDomParser,
  type BlockSchema,
  type HostBlockRenderer,
} from './block-schema';
import { createTypedBlockCommands, type TypedBlockCommands } from './typed-block-commands';
import {
  Editor,
  InitReady,
  rootCtx,
  defaultValueCtx,
  editorViewCtx,
  parserCtx,
  remarkCtx,
  remarkPluginsCtx,
  schemaCtx,
  serializerCtx,
  remarkStringifyOptionsCtx,
  prosePluginsCtx,
} from '@milkdown/core';
import { ParserState } from '@milkdown/transformer';
import { commonmark, remarkPreserveEmptyLinePlugin } from '@milkdown/preset-commonmark';
import { gfm } from '@milkdown/preset-gfm';
import { history } from '@milkdown/plugin-history';
import { collab, collabServiceCtx, type CollabService } from '@milkdown/plugin-collab';
import { listener } from '@milkdown/plugin-listener';
import { cursor } from '@milkdown/plugin-cursor';
import { clipboard, pasteDefaultAttrsCtx } from '@milkdown/plugin-clipboard';
import { nord } from '@milkdown/theme-nord';
import { yCursorPluginKey, ySyncPluginKey } from 'y-prosemirror';
import { collabCursorPlugin } from './collab-cursor-plugin';
import type { Awareness } from 'y-protocols/awareness';
import type * as Y from 'yjs';
import type { EditorView } from '@milkdown/kit/prose/view';
import type { Node as ProseMirrorNode } from '@milkdown/kit/prose/model';
import type { Root } from '@milkdown/kit/transformer';
import type { Ctx, MilkdownPlugin } from '@milkdown/ctx';
import type { Transformer } from 'unified';

import { proofMarkPlugins } from 'proof-sdk-upstream/src/editor/schema/proof-marks';
import { codeBlockExtPlugins } from 'proof-sdk-upstream/src/editor/schema/code-block-ext';
import { frontmatterSchema } from 'proof-sdk-upstream/src/editor/schema/frontmatter';
import { libraryRemarkFrontmatterPlugin } from './lib-remark-frontmatter-plugin';
import { libraryRemarkDirectivePlugin } from './lib-remark-directive-plugin';
import { libraryRemarkHtmlBlockPlugin, libraryRemarkHtmlFlowPlugin } from './html-blocks';
import { libraryRemarkNestedLinksPlugin } from './nested-links';
import { libraryRemarkKeepAddressesWholePlugin } from './whole-addresses';
import { libraryRemarkWholeEmailLinksPlugin } from './whole-email-links';
import { LOAD, typedEmailLinksKey, typedEmailLinksPlugin } from './typed-email-links';
import { typedLeafMarksPlugin } from './typed-leaf-marks';
import { redoKey } from './redo-key';
import { liveTypedBlocksRemarkPlugin } from './read-only-directives';
import { brokenAskInputGuards, keepUnselectedAskBlocks, relaxAskContentCheck } from './ask-content';
import { remarkProofMarksPlugin } from 'proof-sdk-upstream/src/editor/schema/remark-proof-marks-plugin';
import { proofMarkHandler } from 'proof-sdk-upstream/src/formats/remark-proof-marks';

import { authoredTrackerPlugin } from 'proof-sdk-upstream/src/editor/plugins/authored-tracker';
import { heatmapPlugin, heatmapCtx } from 'proof-sdk-upstream/src/editor/plugins/heatmap-decorations';
import type { HeatMapMode } from 'proof-sdk-upstream/src/editor/plugins/heatmap-decorations';
import { agentCursorPlugin, agentCursorCtx } from 'proof-sdk-upstream/src/editor/plugins/agent-cursor';
import { setCurrentActor } from 'proof-sdk-upstream/src/editor/actor';
import { suggestionsPlugins } from 'proof-sdk-upstream/src/editor/plugins/suggestions';
import { markPopoverPlugin } from 'proof-sdk-upstream/src/editor/plugins/mark-popover';
import { arrowCommentPlugin } from 'proof-sdk-upstream/src/editor/plugins/arrow-comment';
import { findHighlightsPlugin } from 'proof-sdk-upstream/src/editor/plugins/find-highlights';
import { markdownLinkClickPlugin } from 'proof-sdk-upstream/src/editor/plugins/markdown-link-click';
import { mermaidCodeBlockPlugin } from './mermaid-code-block-view';
import type { MermaidDrawer } from './mermaid-svg';
import { taskCheckboxesPlugin } from 'proof-sdk-upstream/src/editor/plugins/task-checkboxes';
import { tableKeyboardPlugin } from 'proof-sdk-upstream/src/editor/plugins/table-keyboard';
import { placeholderPlugin } from 'proof-sdk-upstream/src/editor/plugins/placeholder';
import { collabCursorBuilder, collabSelectionBuilder } from 'proof-sdk-upstream/src/editor/plugins/collab-cursors';
import {
  marksPlugins,
  setDefaultMarkdownParser,
  applyRemoteMarks as applyRemoteMarksMutation,
  type StoredMark,
} from 'proof-sdk-upstream/src/editor/plugins/marks';

import { dispatchMarkPlugins, remarkDispatchMarksPlugin, dispatchMarkHandler } from './dispatch-marks';
import type { MarkAction, RecordMarkPlacement, SelectionBarActionKind } from './dispatch-marks';
import { commentOnSelection, dispatchActionBarPlugin, setAccess } from './dispatch-action-bar';
import type { ProofEditorAccess } from './dispatch-action-bar';
import { registerPopoverHookInstance } from './dispatch-popover-hook';
import { dispatchMarkEventsPlugin } from './dispatch-mark-events';
import { remarkSoftBreakAsSpace } from './dispatch-soft-breaks';
import { configureDispatchLinks, dispatchLinkSchema, withDispatchLinkSchema } from './dispatch-links';
import { trailingNewlineInputPlugin } from './trailing-newline-input';
import { recordMarkHistoryPlugin } from './record-mark-history';
import {
  editorHighlightsPlugin,
  pulseHighlight,
  setActiveHighlights,
  setBlockMarks as applyBlockMarks,
} from './editor-highlights';
import type { BlockMark } from './editor-highlights';
import {
  editorChangeDecorationsPlugin,
  setChangeDecorations as applyChangeDecorations,
} from './editor-change-decorations';
import type { ChangeDecorations } from './editor-change-decorations';
import {
  referenceDecorationsPlugin,
  setReferences as applyReferences,
} from './reference-decorations';
import type { EditorReferences } from './reference-decorations';
import {
  insertReference as applyReferenceInsertion,
  referencePickerPlugin,
  setReferencePicker as applyReferencePicker,
} from './reference-picker';
import type { EditorReferencePicker, ReferenceInsertion } from './reference-picker';
import { removeRecordMark, remarkRecordMark, retypeMark as retypeRecordMark } from './record-mark-retype';
import type { RemarkOutcome, RetypeOutcome } from './record-mark-retype';

export type { MarkAction, RecordMarkPlacement, SelectionBarActionKind, PopoverActionKind } from './dispatch-marks';
export type { ProofEditorAccess } from './dispatch-action-bar';
export type { RemarkOutcome, RemarkRefusal, RetypedMark, RetypeRefusal, RetypeOutcome } from './record-mark-retype';
export type { BlockWidget, ChangeDecorations, TextDecoration } from './editor-change-decorations';
export type { EditorReferences, OfferedReference, ReferenceCandidate, ReferenceTarget } from './reference-decorations';
export type { EditorReferencePicker, ReferenceInsertion, ReferencePickerCaret } from './reference-picker';
export type { BlockMark } from './editor-highlights';
export type { DocumentJSON, DocumentMarkJSON } from './document-json';
export type {
  BlockAttributeKind,
  BlockAttributeSchema,
  BlockSchema,
  BlockTypeSchema,
  HostBlockRenderer,
} from './block-schema';
export type { StoredMark } from 'proof-sdk-upstream/src/editor/plugins/marks';
export { BLOCK_ID_ATTR, BLOCK_ID_DOM_ATTR, blockIdOf, isIdentifiedBlock, setBlockIdGenerator } from './editor/schema/block-ids';
export { createTypedBlockCommands } from './typed-block-commands';
export type {
  TypedBlockAttributeValue,
  TypedBlockAttributes,
  TypedBlockCommandContext,
  TypedBlockCommands,
  TypedBlockMenuItem,
} from './typed-block-commands';

export interface ProofEditorUser {
  name: string;
  color: string;
}

export interface CreateProofEditorOptions {
  /** Host-owned Yjs document. Must contain (or will lazily grow) an XmlFragment
   *  named 'prosemirror' — see CollabService#bindDoc, which calls
   *  `doc.getXmlFragment('prosemirror')` for us. */
  ydoc: Y.Doc;
  /** Host-owned awareness instance (e.g. from HocuspocusProvider#awareness).
   *  Pass null/undefined to run without collaborative cursors. */
  awareness?: Awareness | null;
  /** Local user identity for cursor labels. */
  user: ProofEditorUser;
  /** What the reader may do with the document: `'edit'` it, `'comment'` on it alone - the
   *  selection bar offers Comment alone, for a selection that holds text, which writes no mark
   *  and reports a `quote-comment` action, for a host whose server anchors the comment by its
   *  quote - or only `'read'` it. Defaults to `'edit'`. */
  access?: ProofEditorAccess;
  /** Fired for every mark-affecting user action: Comment/Suggest/Ask on the
   *  selection bar (the editor has already applied the mark locally with a
   *  fresh markId over [from,to]; a rejected promise removes it), Comment on
   *  a document with `'comment'` access (`quote-comment`: no mark is
   *  written), and
   *  Reply/Resolve/Unresolve/Accept/Reject/Delete on the mark popover (no
   *  local mutation is applied for these — the host's server is expected to
   *  mutate and the change arrives back through the shared Y.Doc). */
  onMarkAction?: (action: MarkAction) => void | Promise<void>;
  /** Margin mode: report clicks and hover on mark spans and register neither
   *  the mark popover nor the arrow-comment plugin; the host renders threads
   *  itself. */
  onMarkClick?: (markId: string) => void;
  onMarkHover?: (markId: string | null) => void;
  /** Heatmap rendering mode. Defaults to 'background'. */
  heatMapMode?: HeatMapMode;
  /** Typed block schema fetched from the document service before editor construction. */
  blockSchema?: BlockSchema;
  /** Renders a host-owned typed block node when the schema declares `render: "host"`. */
  renderBlock?: HostBlockRenderer;
  /** The open document's unversioned Dispatch reference (`dispatch://<ISSUE>/spec`, or
   *  `dispatch://<ISSUE or PROJECT>/artifact/<slug>`), so the typed-block commands refuse a
   *  `block[]` pointer to one of its own blocks whose type the attribute does not allow. */
  documentRef?: string;
  /** The host's Mermaid renderer, which draws each mermaid code block's diagram. Without one a
   *  document's mermaid blocks show their source. */
  drawMermaid?: MermaidDrawer;
  /** Whether the editor writes Proof's marks of its own. Defaults to true. Turned off, it
   *  offers no mark action - neither the selection bar's Comment, Suggest and Ask, nor the mark
   *  popover's actions, nor the " ->" comment shortcut, nor the popover hook - and records no
   *  authorship (`proofAuthored`) on what a person types, so no selection is offered one, no
   *  mark is written from one, `commentOnSelection` answers false and `getMarkdown` carries no
   *  mark the editor wrote: for a host whose text takes no comment, suggestion or ask - a field
   *  it saves as markdown. */
  proofMarks?: boolean;
}

/**
 * The host's whole hold on one editor.
 *
 * Every write on it answers a destroyed handle by doing nothing and reporting that it did: a
 * host writes from effects, and React runs a child's cleanup after the parent's, so a write can
 * arrive after the teardown (INFRA-2409). The reads are the exception, and `getMarkdown` is the
 * one that throws after teardown, since its serializer lives in the editor's ctx, which
 * `destroy` empties.
 */
export interface ProofEditorHandle extends TypedBlockCommands {
  view: EditorView;
  /** Serialize the current document to markdown via the configured serializer. */
  getMarkdown(): string;
  /** Replace the current document with parsed markdown. An editor with `'edit'` access writes
   *  it, so it throws for content the editor may not create yet; one that takes no edits only
   *  shows it. */
  setMarkdown(markdown: string): void;
  /** Replace the current document with `tree`, a document another reader of the same text has
   *  already built - Dispatch's Go reader of a stored text (`pmdoc.ReadForDisplay`) - as JSON,
   *  so no parser of this editor's runs. Tolerant of the attributes those readers write, where
   *  `Schema.nodeFromJSON` is not (./document-json.ts); throws for a node or mark type this
   *  editor has no schema for, which the host draws in place of the document. */
  setDocumentJSON(tree: DocumentJSON): void;
  /** Top offset of each mark's first span relative to the library root. */
  markOffsets(): Map<string, number>;
  /** Changes what the reader may do with the document (`access`) post-construction. */
  setAccess(access: ProofEditorAccess): void;
  /** Apply mark metadata received from a peer, re-anchoring by quote. Unified
   *  Proof marks (comment/suggestion/flagged/approved) only — see
   *  ./dispatch-marks.ts's module doc for why dispatchAsk marks are outside
   *  this system. */
  applyRemoteMarks(metadata: Record<string, StoredMark>, options?: { hydrateAnchors?: boolean }): void;
  /** Removes the margin composer's provisional record mark - a comment, suggestion or ask - from
   *  every span it covers, text and inline atoms alike. The removal is the composer's own, so it
   *  is never an undo step, and it leaves no tombstone and touches no metadata the way upstream's
   *  `deleteMark` does; it is not for a recorded mark. See ./record-mark-retype.ts. */
  removeMark(markId: string): void;
  /** Replaces a provisional record mark with a fresh one of `kind` over the same text, as the
   *  margin composer's kind switch needs; a refusal names why nothing changed. */
  retypeMark(markId: string, kind: SelectionBarActionKind): RetypeOutcome;
  /** Writes a fresh mark of `kind` over `quote` - the words the composer that owns the provisional
   *  record mark `markId` is anchored to - wherever they are now: under the mark while the
   *  document still holds it, else where those words read, which `placement` - the one the
   *  `MarkAction` for that mark carried - narrows by the text the reader had around them. Answers
   *  it under a new id, as the margin needs when the server refuses a send whose mark the document
   *  has lost; a refusal names why nothing changed. */
  remarkMark(
    markId: string,
    kind: SelectionBarActionKind,
    quote: string,
    placement: RecordMarkPlacement | null
  ): RemarkOutcome;
  /** Starts a comment on the current selection exactly as the selection bar's Comment button
   *  does, `onMarkAction` included, and answers whether it did: false for an empty selection,
   *  while the document is read-only and takes no comments, where the bar offers no Comment, and
   *  in an editor built with `proofMarks: false`, which has no bar. */
  commentOnSelection(): boolean;
  /** Scrolls a mark's anchor into view and pulses it. Works for both the
   *  unified marks system and dispatchAsk marks: both render `data-id`. */
  focusMark(markId: string): void;
  /** Scrolls a block into view by its stable `blockId` and pulses it. */
  focusBlock(blockId: string): void;
  /** Highlights the marks a host has selected without changing the document. */
  setActiveMarks(markIds: readonly string[]): void;
  setActiveBlocks(blockIds: readonly string[]): void;
  /** Draws a host's marks on blocks by their stable `blockId` - a class each, and a title where
   *  it names one - without changing the document. Replaces what the last call drew; an empty
   *  set draws nothing. See ./editor-highlights.ts. */
  setBlockMarks(marks: readonly BlockMark[]): void;
  /** Draws what changed over and beside the document, without changing it: one text entry per
   *  run, naming its top-level block by index and the run by character offsets into that block's
   *  text, or the whole block where it names no range; one widget per piece of text the document
   *  no longer holds, drawn at a character offset inside the block it names, for words that
   *  block lost, before that block where it names no offset or the block holds no text of its
   *  own, and at the end of the document where it names the index past the last block.
   *  Replaces what was drawn before; an empty set draws nothing.
   *  See ./editor-change-decorations.ts. */
  setChangeDecorations(decorations: ChangeDecorations): void;
  /** Draws the references the host's reader finds in the document's own text as their targets'
   *  titles, without changing it: the reader, what each candidate resolves to, and the callback
   *  the editor reports the document's candidate keys to, in one value that replaces the last
   *  one; `null` draws none. See ./reference-decorations.ts. */
  setReferences(references: EditorReferences | null): void;
  /** Hosts the reference picker in the document, in place of the last one; `null` hosts none.
   *  The host is told what stands before the caret and is offered the focused document's keys,
   *  and writes a pick through `insertReference`. See ./reference-picker.ts. */
  setReferencePicker(picker: EditorReferencePicker | null): void;
  /** Writes a pick - the words, and the stretch of the text last reported they replace - as one
   *  transaction, and answers whether it did: an insertion the document has moved under is
   *  refused and changes nothing. See ./reference-picker.ts. */
  insertReference(insertion: ReferenceInsertion): boolean;
  /** The stable id of the block containing the selection head, if any. */
  blockIdAtSelection(): string | null;
  /** Tears the editor and any collab binding down, the ProseMirror view first. Idempotent, and
   *  every write on this handle does nothing afterwards. The promise settles when the editor's
   *  own teardown, which runs after the view's, has finished; a host may ignore it, and a call
   *  after the first answers an already settled one. */
  destroy(): Promise<void>;
}

function installCollabCursorsWhenReady(
  view: EditorView,
  ctx: Ctx,
  collabService: CollabService,
  awareness: Awareness,
  isAlive: () => boolean,
): void {
  const hasCursorPlugin = () => view.state.plugins.some((plugin) => plugin.spec.key === yCursorPluginKey);

  const maxAttempts = 120;
  const attemptInstall = (attempt: number) => {
    if (!isAlive() || hasCursorPlugin()) return;

    let mappingReady = false;
    try {
      // y-prosemirror types ySyncPluginKey as PluginKey<any>; its state carries
      // a ProsemirrorBinding whose `mapping` is a Map<Y type, PM node>.
      const ystate = ySyncPluginKey.getState(view.state);
      const mapping = ystate?.binding?.mapping;
      if (mapping && typeof mapping.size === 'number' && mapping.size > 0) mappingReady = true;
    } catch {
    }

    if (!mappingReady) {
      if (attempt < maxAttempts) requestAnimationFrame(() => attemptInstall(attempt + 1));
      return;
    }

    try {
      collabService.setAwareness(awareness);
    } catch {
      // ignore; cursor plugin can still work with direct awareness reference
    }

    try {
      const cursorPlugin = collabCursorPlugin(awareness);
      const nextPlugins = view.state.plugins.concat(cursorPlugin);
      ctx.set(prosePluginsCtx, nextPlugins);
      view.updateState(view.state.reconfigure({ plugins: nextPlugins }));
    } catch (error) {
      console.warn('[@sjawhar/proof-editor] failed to install yCursor plugin', error);
    }
  };

  attemptInstall(0);
}

function cssEscapeAttrValue(value: string): string {
  if (typeof CSS !== 'undefined' && typeof CSS.escape === 'function') return CSS.escape(value);
  return value.replace(/["\\]/g, '\\$&');
}

/**
 * Replaces `parserCtx`'s value with a self-healing wrapper (LEGION-566). Milkdown's own `parser`
 * plugin builds `parserCtx`'s `ParserState` once, at boot, and never rebuilds it
 * (`@milkdown/core`: `ctx.set(parserCtx, ParserState.create(schema, remark))`); a parse it
 * refuses - a mark span of a kind this schema has no parser for, the same throw
 * `markdown-engine.ts`'s headless parser guards against for the display surfaces - leaves that
 * `ParserState`'s stack open, so every later call through it throws too, for the editor's whole
 * life. `@milkdown/plugin-clipboard` reads `ctx.get(parserCtx)` fresh on every text/plain paste
 * (uncaught), so one refused paste broke every later paste in the same document until a reload;
 * `defaultMarkdownParser` (`proof-sdk-upstream`'s marks plugin) holds whatever function this call
 * passes it, so it heals the same way. The wrapper itself never changes once installed: it
 * rebuilds its own closed-over parser from the schema and remark processor the broken one used,
 * keeps the fresh one for the next call, and rethrows the original error, so the one refused
 * parse still fails exactly as it did before and only the shared state is what recovers. Every
 * document it returns is read through `withoutLeafMarks` first, so no inline leaf of a paste or
 * an editor parse carries a mark (./editor/schema/leaf-marks.ts).
 */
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
    return withoutLeafMarks(parsed);
  });
}

/**
 * Keeps what the editor's parsers write to what an editor of `blockSchema`'s version may create.
 * A markdown parse through `parserCtx` (a text/plain paste, a suggestion's accept) throws for
 * content that holds an element the editor may not create yet, as the parse throws for a
 * directive the schema refuses. The schema's DOM parser, which `DOMParser.fromSchema` keeps in
 * `schema.cached` and every HTML paste and drop reads with, no longer reads such a node or mark,
 * so its content is kept without it. A document the editor reads (the collab sync, a node it
 * already draws) passes through neither, so it keeps every element it holds.
 */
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

/**
 * By typed block, the attributes `blockSchema` gives the document's server (`server`). A paste of
 * text holds each at its default (`pasteDefaultAttrsCtx`, read by the clipboard patch's
 * `parsePlainText`), as an upload of the same text stores it: the server discards them for its
 * own.
 */
function serverAttributes(blockSchema: BlockSchema): Record<string, string[]> {
  return Object.fromEntries(
    blockSchema.types.map((type) => [
      type.name,
      Object.keys(type.attributes).filter((name) => type.attributes[name]?.server === true),
    ]),
  );
}

/** The tags Milkdown's reader takes for an empty line (preset-commonmark's `visitEmptyLine`). */
const EMPTY_LINE_TAGS: Record<string, true> = { '<br />': true, '<br>': true, '<br >': true, '<br/>': true };

type MarkdownTree = { type: string; value?: string; children?: MarkdownTree[] };

/** Empties each paragraph of `tree` whose one child is a `<br>`, at any depth. */
function dropEmptyLineTags(tree: MarkdownTree): void {
  for (const node of tree.children ?? []) {
    const only = node.children?.length === 1 ? node.children[0] : undefined;
    if (node.type === 'paragraph' && only?.type === 'html' && EMPTY_LINE_TAGS[only.value?.trim() ?? ''] === true) {
      node.children = [];
    } else {
      dropEmptyLineTags(node);
    }
  }
}

/**
 * Milkdown's `remarkPreserveEmptyLinePlugin` (preset-commonmark) stays registered, because the
 * paragraph writer writes an empty paragraph as `<br />` only while it is; but its reader drops
 * every `<br>` it finds, so `Hello<br>world` read as `Helloworld` in a paste, an accepted
 * suggestion and `setMarkdown`, where the headless engine and Go's reader keep the tag. This puts
 * in its reader's place, in the plugins remark's processor is built from, one that drops a `<br>`
 * only where it is its paragraph's only child: the empty line the writer wrote. It waits for the
 * same step every `$remark` registers in, after the preset's, and the schema builds the processor
 * after all of them.
 */
const keepLineBreakTags: MilkdownPlugin = (ctx) => async () => {
  await ctx.wait(InitReady);
  const options = ctx.get(remarkPreserveEmptyLinePlugin.options.key);
  ctx.update(remarkPluginsCtx, (plugins) =>
    plugins.map((plugin) =>
      plugin.options === options
        ? { ...plugin, plugin: () => dropEmptyLineTags as unknown as Transformer<Root, Root> }
        : plugin,
    ),
  );
};

export async function createProofEditor(
  root: HTMLElement,
  opts: CreateProofEditorOptions,
): Promise<ProofEditorHandle> {
  root.classList.add('proof-editor');
  setCurrentActor(`human:${opts.user.name}`);
  let alive = true;
  const heatMapMode: HeatMapMode = opts.heatMapMode ?? 'background';
  const proofMarks = opts.proofMarks ?? true;

  const builder = Editor.make()
    .config((ctx) => {
      ctx.set(rootCtx, root);
      ctx.set(defaultValueCtx, '');
      configureDispatchLinks(ctx);
      if (opts.blockSchema) ctx.set(pasteDefaultAttrsCtx.key, serverAttributes(opts.blockSchema));
    })
    .config(nord)
    // Before the commonmark preset, so `link` is the first mark the schema ranks. ProseMirror nests
    // a text's marks in the order the schema ranks them, so with `link` first a link whose words
    // hold emphasis, strong, code or strikethrough is drawn as one anchor holding them, rather than
    // an anchor for each run. It is the preset's `linkSchema` with the HTML reading of a Dispatch
    // link's target (./dispatch-links.ts), and it stands in the preset's own place too. Milkdown
    // keeps a plugin used twice at its first place, so the preset registers nothing new and `link`
    // keeps rank 0. Go's markdown writer ranks `link` 0 too (`renderMarkRank` in
    // packages/envoy/internal/dispatch/pmdoc/marks.go), and ProseMirror's own basic schema defines
    // `link` first.
    .use(dispatchLinkSchema)
    .use(withDispatchLinkSchema(commonmark))
    // Right after the preset, whose empty-line reader it replaces.
    .use(keepLineBreakTags)
    // A person's transaction marks the text of its range alone, never an inline node that is not
    // text, such as a footnote reference (./typed-leaf-marks.ts): the room, Go's reader and an
    // upload of the same text hold no such mark, so the editor shows none either. Before the
    // email-link property below, so that it reads each transaction's words in the document with
    // those marks taken off.
    .use(typedLeafMarksPlugin)
    // After the link schema (and `configureDispatchLinks` above): a person's typing reaches no
    // markdown reading, so this keeps the links on email addresses in each person's transaction,
    // over the words its steps touched, by the rule the readers above apply
    // (./typed-email-links.ts); a load (`setMarkdown`, `setDocumentJSON`) and a peer's change are
    // left as they are.
    .use(typedEmailLinksPlugin)
    .use(gfm)
    // After remark-gfm, whose two readers of bare addresses may start an email or a URL inside a
    // `dispatch://` address: each such link is text again, so a paste and `setMarkdown` keep the
    // address whole (./whole-addresses.ts), as the headless engine and Go's reader keep it.
    .use(libraryRemarkKeepAddressesWholePlugin)
    // Then an email link remark-gfm made from a bare address is linked whole, or not at all
    // (./whole-email-links.ts), as in the headless parser and in Go's reader, which hold it to the
    // rule right after they keep a `dispatch://` address whole. Before every other remark
    // transformer of this library, so it reads remark-gfm's tree as Go reads its own: a mark span
    // is still its inline HTML, and no hoisted copy of a label's link, which carries no position,
    // is there yet. The commonmark preset's remark-inline-links runs before it, so a
    // reference-style link reaches it with no position, and the label's text, which keeps its own,
    // tells it from the transform's.
    .use(libraryRemarkWholeEmailLinksPlugin)
    // Frontmatter and typed directives register before their node schemas claim their AST nodes.
    .use(libraryRemarkFrontmatterPlugin)
    .use(libraryRemarkDirectivePlugin)
    .use(libraryRemarkHtmlFlowPlugin)
    .use(frontmatterSchema)
    // `use` flattens its argument twice, so an array of composed schemas — each of them a pair
    // of plugins — is an argument Milkdown accepts but its own signature cannot express.
    .use(codeBlockExtPlugins as unknown as MilkdownPlugin[])
    // Every block carries a stable blockId (see ./editor/schema/block-ids.ts).
    .use(opts.blockSchema ? (blockSchemaPlugins(opts.blockSchema, opts.renderBlock) as unknown as MilkdownPlugin[]) : [])
    .use(blockIdPlugins)
    .use(history)
    // The redo key redoes the last undo, whichever of the two undo histories took it: the undo
    // manager's redo while it took the last undo, ahead of prosemirror-history's (./redo-key.ts).
    .use(redoKey)
    .use(listener)
    .use(collab)
    .use(cursor)
    .use(clipboard)
    .use(pasteDefaultAttrsCtx)
    // Register proof mark schemas, plus this library's own dispatchAsk mark
    .use(proofMarkPlugins as unknown as MilkdownPlugin[])
    .use(dispatchMarkPlugins as unknown as MilkdownPlugin[])
    .use(remarkProofMarksPlugin)
    .use(remarkDispatchMarksPlugin)
    // After the mark plugins, whose own block-level span is a pair of HTML blocks until they have
    // read it: a block of HTML becomes a paragraph holding the same text, which the schema has a
    // node for. Before the fit check below, which reads that paragraph as the block's content.
    .use(libraryRemarkHtmlBlockPlugin)
    // Last of the remark plugins that shape inline content, so the links it splits are every link
    // the tree holds: a link inside a link label (an autolink, the only nesting CommonMark allows)
    // is hoisted beside the runs around it (./nested-links.ts). `$remark` puts it in `remarkCtx`,
    // which is the processor behind both the shared `parserCtx` and the `ParserState`
    // `setMarkdown` builds, and `stringify` runs no transformer, so the editor's output is as it was.
    .use(libraryRemarkNestedLinksPlugin)
    // After the mark plugins, so a block-level mark span is a mark node when the fit check reads it.
    .use(opts.blockSchema ? liveTypedBlocksRemarkPlugin(opts.blockSchema) : [])
    .use(heatmapCtx)
    .use(agentCursorCtx)
    .use(proofMarks ? authoredTrackerPlugin : [])
    .use(heatmapPlugin)
    .use(agentCursorPlugin)
    .use(suggestionsPlugins);

  const marginMode = Boolean(opts.onMarkClick || opts.onMarkHover);
  if (marginMode) {
    builder.use(dispatchMarkEventsPlugin({ onMarkClick: opts.onMarkClick, onMarkHover: opts.onMarkHover }));
  } else if (proofMarks) {
    builder.use(markPopoverPlugin).use(arrowCommentPlugin);
  }
  // This library's own Comment/Suggest/Ask bar replaces upstream's
  // markSelectionBarPlugin, which has no extension point for Ask or a hook
  // for Comment/Suggest.
  if (proofMarks) builder.use(dispatchActionBarPlugin({ by: opts.user.name, onMarkAction: opts.onMarkAction }));

  const editor = await builder
    .use(findHighlightsPlugin)
    .use(taskCheckboxesPlugin)
    .use(mermaidCodeBlockPlugin(opts.drawMermaid))
    .use(markdownLinkClickPlugin)
    // Register unified marks plugin
    .use(marksPlugins)
    // Allow Backspace to delete empty table rows
    .use(tableKeyboardPlugin)
    // Firefox puts text typed over a code block's last line before its newline
    .use(trailingNewlineInputPlugin)
    // The composer's own record-mark writes are never undo steps
    .use(recordMarkHistoryPlugin)
    .use(editorHighlightsPlugin)
    .use(editorChangeDecorationsPlugin)
    .use(referenceDecorationsPlugin)
    .use(referencePickerPlugin)
    .use(placeholderPlugin)
    .use(keepUnselectedAskBlocks) // no read-back edit drops an unselected block of an off-rule ask (./ask-content.ts)
    .config((ctx) => {
      ctx.update(remarkStringifyOptionsCtx, (prev) => ({
        ...prev,
        handlers: {
          ...(prev.handlers ?? {}),
          proofMark: proofMarkHandler,
          dispatchMark: dispatchMarkHandler,
        },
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

  view.setProps(brokenAskInputGuards); // no input throws in an off-rule ask (./ask-content.ts)
  let currentAccess: ProofEditorAccess = opts.access ?? 'edit';
  const applyAccess = (access: ProofEditorAccess) => {
    currentAccess = access;
    setAccess(view, access);
    view.setProps({ editable: () => access === 'edit' });
  };
  applyAccess(currentAccess);

  // --- Collab binding -------------------------------------------------
  // Adapted from ProofEditorImpl's initFromShare() collab-activation block.
  // The awareness/yCursor plugin is intentionally installed *after* first
  // connecting without it: y-prosemirror's cursor plugin can throw (nodeSize
  // on undefined) if it evaluates awareness state before the ySync plugin's
  // mapping is populated.
  editor.action((ctx) => {
    const collabService = ctx.get(collabServiceCtx);
    // Before the shared document renders: an ask two collaborators left off its content rule
    // must not be deleted from it (see ./ask-content.ts).
    relaxAskContentCheck(ctx.get(schemaCtx));
    collabService.bindDoc(opts.ydoc);
    collabService.mergeOptions({
      yCursorOpts: { cursorBuilder: collabCursorBuilder, selectionBuilder: collabSelectionBuilder },
    });
    collabService.connect();

    if (opts.awareness) {
      // Mirrors CollabClient#setLocalUser: yCursorPlugin's cursor builder reads
      // `awareness.getStates().get(clientId).user`.
      opts.awareness.setLocalStateField('user', opts.user);
      installCollabCursorsWhenReady(view, ctx, collabService, opts.awareness, () => alive);
    }
  });

  const unregisterPopoverHook = marginMode || !proofMarks
    ? () => {}
    : registerPopoverHookInstance(view, opts.onMarkAction);

  const typedBlockCommands = createTypedBlockCommands({
    blockSchema: opts.blockSchema,
    documentRef: opts.documentRef,
    getState: () => view.state,
    dispatch: (transaction) => {
      // A menu item a host kept across the teardown runs through here (INFRA-2409).
      if (view.isDestroyed) return;
      view.dispatch(transaction);
    },
  });

  // What `destroy` answers: the editor's own teardown, which runs after the view's and has no
  // other signal. A call before the first destroy, and every call after it, answers this.
  let torndown: Promise<void> = Promise.resolve();

  return {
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
    setMarkdown(markdown: string): void {
      if (view.isDestroyed) return;
      // Markdown import only: soft line breaks become spaces here and in the headless parser,
      // never in the shared parserCtx, whose document of a text/plain paste the clipboard plugin
      // puts in as it reads it, with no round trip through the DOM - a pasted "alpha\nbeta" must
      // keep its line break. Both read through one remark processor, so a `<br>` inside a line
      // stays here as in a paste (`keepLineBreakTags`). The commonmark preset's own
      // remark-inline-links resolves reference-style links here already, as it does in the
      // headless parser for the display surfaces; remarkCtx holds a frozen processor, so calling
      // it yields an unfrozen copy to extend.
      const importParser = ParserState.create(
        editor.ctx.get(schemaCtx),
        editor.ctx.get(remarkCtx)().use(remarkSoftBreakAsSpace),
      );
      // This parser is its own, so the shared parserCtx's rule is applied here too: no inline
      // leaf of an imported document carries a mark (./editor/schema/leaf-marks.ts).
      const parsed = withoutLeafMarks(importParser(markdown));
      if (opts.blockSchema && currentAccess === 'edit')
        assertCreatable(opts.blockSchema, parsed.content);
      const { state } = view;
      // A load, which the email-link property of a person's transaction leaves as it reads it
      // (./typed-email-links.ts).
      view.dispatch(state.tr.replaceWith(0, state.doc.content.size, parsed.content).setMeta(typedEmailLinksKey, LOAD));
    },
    setDocumentJSON(tree: DocumentJSON): void {
      // No parser runs: the tree is a document already, and this only rebuilds it against this
      // editor's own schema (./document-json.ts). It is an import all the same, so the rule
      // every import seam applies holds here too: no inline leaf of the document carries a mark
      // (./editor/schema/leaf-marks.ts).
      const document = withoutLeafMarks(documentFromJSON(editor.ctx.get(schemaCtx), tree));
      const { state } = view;
      // A load, which the email-link property of a person's transaction leaves as it is.
      view.dispatch(state.tr.replaceWith(0, state.doc.content.size, document.content).setMeta(typedEmailLinksKey, LOAD));
    },
    markOffsets(): Map<string, number> {
      const offsets = new Map<string, number>();
      const rootTop = root.getBoundingClientRect().top;
      for (const span of view.dom.querySelectorAll<HTMLElement>('[data-id]')) {
        const id = span.dataset.id;
        if (id && !offsets.has(id)) offsets.set(id, span.getBoundingClientRect().top - rootTop);
      }
      return offsets;
    },
    setAccess(access: ProofEditorAccess): void {
      if (view.isDestroyed) return;
      applyAccess(access);
    },
    applyRemoteMarks(metadata: Record<string, StoredMark>, options?: { hydrateAnchors?: boolean }): void {
      if (view.isDestroyed) return;
      applyRemoteMarksMutation(view, metadata, options);
    },
    removeMark(markId: string): void {
      if (view.isDestroyed) return;
      removeRecordMark(view, markId);
    },
    retypeMark(markId: string, kind: SelectionBarActionKind): RetypeOutcome {
      // A destroyed editor holds no document, so the mark reads nowhere: the same answer as a
      // document that has lost it (INFRA-2409).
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
    focusMark(markId: string): void {
      const escaped = cssEscapeAttrValue(markId);
      const elements = view.dom.querySelectorAll<HTMLElement>(`[data-id="${escaped}"]`);
      if (elements.length === 0) return;
      elements[0].scrollIntoView({ behavior: 'smooth', block: 'center' });
      pulseHighlight(view, 'mark', markId);
    },
    focusBlock(blockId: string): void {
      const escaped = cssEscapeAttrValue(blockId);
      const element = view.dom.querySelector<HTMLElement>(`[${BLOCK_ID_DOM_ATTR}="${escaped}"]`);
      if (element === null) return;
      element.scrollIntoView({ behavior: 'smooth', block: 'center' });
      pulseHighlight(view, 'block', blockId);
    },
    setActiveMarks(markIds: readonly string[]): void {
      setActiveHighlights(view, 'mark', markIds);
    },
    setActiveBlocks(blockIds: readonly string[]): void {
      setActiveHighlights(view, 'block', blockIds);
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
      return applyReferenceInsertion(view.state, (transaction) => view.dispatch(transaction), insertion);
    },
    blockIdAtSelection(): string | null {
      const $head = view.state.selection.$head;
      for (let depth = $head.depth; depth > 0; depth -= 1) {
        const id = blockIdOf($head.node(depth));
        if (id !== null) return id;
      }
      return null;
    },
    destroy(): Promise<void> {
      // Idempotent: a second call would ask a ctx that no longer holds `collabServiceCtx` for it.
      if (!alive) return torndown;
      alive = false;
      unregisterPopoverHook();
      editor.action((ctx) => {
        const collabService = ctx.get(collabServiceCtx);
        collabService.disconnect();
      });
      // The view goes before the ctx. `editor.destroy()` runs every plugin's cleanup first -
      // which removes each `$ctx` slice, the commonmark presets' node and mark attributes among
      // them - and only then destroys the ProseMirror view, so between the two the view is live
      // over an emptied ctx: anything that redraws it there reads a slice that is gone and
      // throws `Context "<slice>" not found, do you forget to inject it?` out of whatever called
      // it, which in Dispatch is a React effect and so the page's error boundary (INFRA-2409).
      // Every `view.isDestroyed` guard in this package and its hosts is written against this
      // order: destroying the view here makes all of them hold before a slice can go.
      view.destroy();
      torndown = editor.destroy().then(() => {});
      return torndown;
    },
  };
}

export default createProofEditor;
