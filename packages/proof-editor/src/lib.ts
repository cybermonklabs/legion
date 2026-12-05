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
import { collab, collabServiceCtx, type CollabService, type YSyncOpts } from '@milkdown/plugin-collab';
import { listener } from '@milkdown/plugin-listener';
import { cursor } from '@milkdown/plugin-cursor';
import { clipboard, pasteDefaultAttrsCtx } from '@milkdown/plugin-clipboard';
import { nord } from '@milkdown/theme-nord';
import { yCursorPluginKey, ySyncPluginKey } from 'y-prosemirror';
import { collabCursorPlugin } from './collab-cursor-plugin';
import {
  afterTheComposition,
  buildTheDocumentInBatches,
  endOfTask,
  type ProsemirrorMapping,
  readThePage,
} from './progressive-build';
import { keepTheEditableInItsBox } from './view-container';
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
import { caretAfterTypingPlugin } from './caret-after-typing';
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
import { configureListTab, listTabPlugin } from './list-tab';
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
export { BLOCK_ID_ATTR, BLOCK_ID_DOM_ATTR, blockIdOf, isIdentifiedBlock } from './editor/schema/block-ids';
export { createTypedBlockCommands } from './typed-block-commands';
export type {
  TypedBlockAttributeValue,
  TypedBlockAttributes,
  TypedBlockCommandContext,
  TypedBlockCommands,
  TypedBlockMenuItem,
} from './typed-block-commands';

/** How `focusMark` and `focusBlock` bring their target into view. The scroll does not animate:
 *  a script scroll during a smooth one cuts it short, and the host corrects the landing as the
 *  page paints under it (a diagram drawing above the target, a block the browser had skipped
 *  painting at its own height instead of its estimate — `features/doc/refocus-when-settled.ts`
 *  in Dispatch). Over a document of 400,000 characters an animated scroll was still being cut
 *  short and restarted when the reader gave up: the link never landed. */
const FOCUS_SCROLL: ScrollIntoViewOptions = { behavior: 'auto', block: 'center' };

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
   *  `block[]` pointer to one of its own blocks whose type the attribute does not allow, and the
   *  commands and a paste refuse a typed block naming something of another issue than its own
   *  (`otherIssueRefusal`). */
  documentRef?: string;
  /** The host's Mermaid renderer, which draws each mermaid code block's diagram. Without one a
   *  document's mermaid blocks show their source. */
  drawMermaid?: MermaidDrawer;
  /**
   * The host's own node views and plugins, installed on the view before the document is built.
   *
   * A host that installs them afterwards pays for the whole document twice: `view.setProps`
   * with a new `nodeViews` map re-runs ProseMirror's view update over every node of the
   * document, which destroys each node view the build made and creates the host's in its
   * place. For Dispatch's typed blocks over a 406,319-character document, on a phone at 4x CPU
   * throttling, that one task was 1,218 ms - longer than any batch of the build it followed.
   * Installed here, the build creates each node view once, inside the batch that builds its
   * block, where the batches' own budget bounds it.
   *
   * The document is empty when this is called, so a node view installed here draws nothing yet
   * and a plugin added here sees the build as it happens.
   */
  beforeBuild?: (view: EditorView) => void;
  /**
   * Optional hook that hands a host each batch of the build as it lands, for a host that draws
   * the document itself and wants its own draw to give way block by block.
   *
   * It is called in the batch's own task, with the `data-block-id` of every block that batch is
   * about to build, and what it answers - where it answers anything - is called in that same
   * task once those blocks are in the editor. Nothing is painted between the two, so a host
   * that takes its copies of those blocks off the page in the second half shows no frame
   * holding one of them twice and none holding it nowhere.
   *
   * The editor's root is shown in the task its first batch lands in, and its blocks take edits
   * that reach the Yjs document from that moment (`./progressive-build.ts`), so what this hands
   * the host is a document the reader is already reading and writing.
   */
  onBatch?: (building: readonly string[]) => (() => void) | undefined;
  /**
   * What the build awaits between two of its batches, called with how many batches it has
   * placed so far (`./progressive-build.ts`). Without it the build hands the thread back with a
   * timer between batches (`endOfTask`). A test passes its own to hold the build at a batch of
   * its choosing, and no batch is placed until what it answers settles.
   */
  betweenBatches?: (batchesDone: number) => Promise<void>;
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
  /**
   * Shows the editor's root, for a root still hidden.
   *
   * A document of blocks shows itself: the root is shown in the task the build's first batch
   * lands in, so the reader has the editor's own first block while the rest is built
   * (`./progressive-build.ts`). What is left for this is a document of no blocks at all, whose
   * build has nothing to show - a past version, which is drawn with `setMarkdown` after the
   * build (`features/doc/VersionView.tsx` in Dispatch) - and the host's own last word at the
   * end of a build, which costs nothing for a root already shown.
   */
  reveal(): void;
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
    // No write while the reader composes (`afterTheComposition`): the install tries again once
    // the composition has ended, with the same attempt, so a long composition does not use up
    // the frames the binding's mapping is given to arrive in.
    if (view.composing) {
      void afterTheComposition(view).then(() => attemptInstall(attempt));
      return;
    }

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
      // Made over what the reader did that ProseMirror has not read yet (`readThePage`).
      readThePage(view);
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

/**
 * An editor that has been constructed and has no document in it yet: everything the editor is
 * made of that owes nothing to the document - Milkdown and its presets, the schema's typed
 * blocks, every plugin's view, the host's own node views - is built and standing, and the
 * document's blocks are not.
 *
 * The two phases are available to a host whose document is still arriving over a socket:
 * construction cost 415 ms of the main thread for an 81,294-character document and 493 ms for a
 * 406,319-character one, on a phone at 4x CPU throttling, so such a host can construct while the
 * room's answer is still arriving and bind once it has been applied.
 * `createProofEditor` runs the two back to back, which is how this package's own tests build.
 * Dispatch's `createEditor` (`features/doc/editor.ts`) runs them back to back itself, and hands
 * its caller the construction in between, so a host that tears the editor down or changes its
 * access while the batches run reaches the editor being built.
 *
 * The root is hidden for the whole of the construction, so a host that draws the document itself
 * while the editor builds puts no empty editor on the screen in front of its reader; the first
 * batch of `bind` shows it (`./progressive-build.ts`).
 */
export interface ProofEditorConstruction {
  /** Binds the constructed editor to `opts.ydoc`'s fragment, builds the document into it a
   *  batch of blocks at a time, and answers the handle. Call it once, when the document has
   *  arrived. */
  bind(): Promise<ProofEditorHandle>;
  /** Changes what the reader may do with the document before the binding, for an admission
   *  that lands while the socket is still syncing. The handle's `setAccess` is this same
   *  call. */
  setAccess(access: ProofEditorAccess): void;
  /** Tears down a construction that will never be bound, or one whose binding is still
   *  building, whose build then stops; and shows the root again, unless a later construction
   *  has taken it. The handle's `destroy` is this same call, and answers what that one answers:
   *  the editor's own teardown, which runs after the view's. A caller that must know the view
   *  is gone before it draws again awaits it; one that is only letting go need not. */
  destroy(): Promise<void>;
  /** The editor's view, standing before the binding: a host that holds the editor's own edits
   *  puts its plugin on it here, so that plugin stands from the first batch the binding builds,
   *  and the binding keeps it through its adoption (`bind`). The handle's `view` is this same
   *  view. */
  readonly view: EditorView;
}

/**
 * The editor without its document: the first of the two phases, for the reason
 * `ProofEditorConstruction` gives. What it answers binds the Yjs fragment and builds the
 * document into it.
 */
export async function constructProofEditor(
  root: HTMLElement,
  opts: CreateProofEditorOptions,
): Promise<ProofEditorConstruction> {
  root.classList.add('proof-editor');
  // Hidden from here rather than from the first batch, because a host that draws the document
  // itself may run the construction while the reader is reading that draw: an editor standing
  // empty in front of it for the length of a sync is a second document, blank, above the one
  // they are reading.
  //
  // The hiding is an inline `display` this module sets and removes again, never a value read
  // off the root and written back: a host builds its next editor in the same element, and an
  // effect that re-runs while a construction is still standing hands that element to a second
  // construction hidden. One that remembered what it found would remember `none` and give the
  // reader a hidden editor, however the two finish. Removing the property gives the root back to
  // the stylesheet instead, so every path out - revealed, built, destroyed, or thrown - leaves it
  // visible.
  hide(root);
  const claim = {};
  rootsEditors.set(root, claim);
  try {
    return await theConstruction(root, opts, claim);
  } catch (error) {
    // A root no editor ever stood in is the host's again, unless a later construction has taken
    // it.
    if (holdsRoot(root, claim)) {
      rootsEditors.delete(root);
      show(root);
    }
    throw error;
  }
}

/**
 * The construction each root is the editor of, from the moment `constructProofEditor` hides it
 * until that editor is destroyed. A host builds its next editor in the same element, and the one
 * before it can be torn down after the next has taken the root: a host can destroy a
 * construction only once it holds it, a promise after the construction began. Only the root's
 * own editor shows the root or takes its `data-write-path` away.
 */
const rootsEditors = new WeakMap<HTMLElement, object>();

/** Whether the construction `claim` stands for is still `root`'s editor. */
function holdsRoot(root: HTMLElement, claim: object): boolean {
  return rootsEditors.get(root) === claim;
}

/** Takes the editor's root off the screen, for as long as it holds no document to read. */
function hide(root: HTMLElement): void {
  root.style.setProperty('display', 'none');
}

/** Gives the root back to the stylesheet, which is where its `display` comes from. */
function show(root: HTMLElement): void {
  root.style.removeProperty('display');
}

/** The whole of a construction, under the root `constructProofEditor` has hidden and holds for
 *  it as `claim`. */
async function theConstruction(
  root: HTMLElement,
  opts: CreateProofEditorOptions,
  claim: object,
): Promise<ProofEditorConstruction> {
  setCurrentActor(`human:${opts.user.name}`);
  let alive = true;
  const heatMapMode: HeatMapMode = opts.heatMapMode ?? 'background';
  const proofMarks = opts.proofMarks ?? true;

  const builder = Editor.make()
    .config((ctx) => {
      ctx.set(rootCtx, root);
      ctx.set(defaultValueCtx, '');
      configureDispatchLinks(ctx);
      configureListTab(ctx);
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
    // over the textblocks its steps touched, by the rule the readers below apply
    // (`libraryRemarkWholeEmailLinksPlugin`, ./typed-email-links.ts); a load (`setMarkdown`,
    // `setDocumentJSON`) and a peer's change are left as they are.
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
    .use(opts.blockSchema ? (blockSchemaPlugins(opts.blockSchema, opts.renderBlock, opts.documentRef) as unknown as MilkdownPlugin[]) : [])
    .use(blockIdPlugins)
    .use(history)
    // The redo key redoes the last undo, whichever of the two undo histories took it: the undo
    // manager's redo while it took the last undo, ahead of prosemirror-history's. With nothing
    // left to redo, a press of the key changes nothing (./redo-key.ts).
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
    // A character the reader typed leaves their caret after it, whatever the browser left
    .use(caretAfterTypingPlugin)
    // The composer's own record-mark writes are never undo steps
    .use(recordMarkHistoryPlugin)
    .use(editorHighlightsPlugin)
    .use(editorChangeDecorationsPlugin)
    .use(referenceDecorationsPlugin)
    .use(referencePickerPlugin)
    .use(listTabPlugin)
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
  keepTheEditableInItsBox(editor.ctx, view); // a plugin change leaves the editable in its box (./view-container.ts)

  view.setProps(brokenAskInputGuards); // no input throws in an off-rule ask (./ask-content.ts)
  let currentAccess: ProofEditorAccess = opts.access ?? 'edit';
  const applyAccess = (access: ProofEditorAccess) => {
    currentAccess = access;
    setAccess(view, access);
    view.setProps({ editable: () => access === 'edit' });
  };
  applyAccess(currentAccess);

  // The host's own node views and plugins, over the empty document, so every node view of the
  // build is created once, in the batch that builds its block (`beforeBuild`).
  opts.beforeBuild?.(view);

  // --- Collab binding -------------------------------------------------
  // Adapted from ProofEditorImpl's initFromShare() collab-activation block.
  // The awareness/yCursor plugin is intentionally installed *after* first
  // connecting without it: y-prosemirror's cursor plugin can throw (nodeSize
  // on undefined) if it evaluates awareness state before the ySync plugin's
  // mapping is populated.
  const collabService = editor.ctx.get(collabServiceCtx);
  // Before the shared document renders: an ask or a decision two collaborators left off its
  // content rule must not be deleted from it (see ./ask-content.ts).
  relaxAskContentCheck(editor.ctx.get(schemaCtx));
  collabService.bindDoc(opts.ydoc);
  collabService.mergeOptions({
    yCursorOpts: { cursorBuilder: collabCursorBuilder, selectionBuilder: collabSelectionBuilder },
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
      // The editor's own focus scroll, which does move the box carrying the document: it is the
      // Proof editor placing its own selection inside its own DOM, and a host that keeps a
      // reader's place records it as the page's own doing rather than as the reader taking that
      // box over - Dispatch arms its landing correction around this call and, once the correction
      // has run, records the box it moved as the page's own (`focusInEditor` in
      // `features/doc/ProofDocument.tsx`, `thePageLeftIt` after `refocus()` in
      // `features/doc/refocus-when-settled.ts`).
      elements[0].scrollIntoView(FOCUS_SCROLL);
      pulseHighlight(view, 'mark', markId);
    },
    focusBlock(blockId: string): void {
      const escaped = cssEscapeAttrValue(blockId);
      const element = view.dom.querySelector<HTMLElement>(`[${BLOCK_ID_DOM_ATTR}="${escaped}"]`);
      if (element === null) return;
      // The editor's own focus scroll again, for a block.
      element.scrollIntoView(FOCUS_SCROLL);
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
    reveal(): void {
      // A root a later construction has taken is hidden until that one has a document to show.
      if (holdsRoot(root, claim)) show(root);
    },
    destroy(): Promise<void> {
      // Idempotent: a second call would ask a ctx that no longer holds `collabServiceCtx` for it.
      if (!alive) return torndown;
      alive = false;
      // A root this editor never revealed is still hidden, and the host builds its next editor
      // in the same element, which no longer takes this editor's edits. A root a later
      // construction has taken is left to it: that one hid the root itself, and its own build
      // shows it and marks its write path.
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

  const bind = async (): Promise<ProofEditorHandle> => {
    // The document is built a batch of blocks at a time, each batch a task of its own, and the
    // binding adopts the document and the mapping those batches made instead of drawing the
    // whole document itself in one task (./progressive-build.ts). The root has been hidden since
    // the construction, and is shown in the task the first batch lands in: from there the reader
    // has the editor's own first block and every block after it as it is built, and an optional
    // `onBatch` hook lets a host that draws the document itself take its own draw of each batch's
    // blocks off the page in that same task, so no frame holds a block twice.
    // `data-write-path="live"` says the blocks on the screen take edits that reach the Yjs
    // document - through the window onto the blocks already built until the last batch, through
    // the binding after it - so a test or a measurement can tell from the root when the editor's
    // first block is usable.
    try {
      await buildTheDocumentInBatches({
        adopt: (mapping) => {
          // Milkdown's collab service draws the view's plugins from `prosePluginsCtx` as it
          // connects, and a plugin a host put on the view itself - a row of an issue's outline
          // holds every edit to its own block by one (`view` above) - is not in it: it went with
          // the adoption, and the editor took edits that plugin refuses from then on.
          const held = editor.ctx.get(prosePluginsCtx);
          const hosts = view.state.plugins.filter((plugin) => !held.includes(plugin));
          if (hosts.length > 0) editor.ctx.set(prosePluginsCtx, [...held, ...hosts]);
          // `mapping` is `ySyncPlugin`'s own option - the one `initProseMirrorDoc` exists to fill -
          // and Milkdown's `YSyncOpts`, written before y-prosemirror had it, does not name it;
          // CollabService passes the whole object through to the plugin (`#createPlugins`).
          const ySyncOpts: YSyncOpts & { mapping: ProsemirrorMapping } = { mapping };
          collabService.mergeOptions({ ySyncOpts });
          collabService.connect();
        },
        betweenBatches: opts.betweenBatches,
        fragment: opts.ydoc.getXmlFragment('prosemirror'),
        live: () => {
          // Only the root's own editor shows it or marks its write path (`rootsEditors`).
          if (holdsRoot(root, claim)) {
            show(root);
            root.dataset.writePath = 'live';
          }
        },
        onBatch: opts.onBatch,
        schema: editor.ctx.get(schemaCtx),
        view,
      });
    } catch (error) {
      // A build that throws answers no handle, so nothing else would tear the editor down: its
      // view, its popover-hook registration (`registerPopoverHookInstance`, which construction
      // makes before the build), and its `data-write-path` attribute. `destroy()` is idempotent,
      // and while the root is still this editor's it deletes `data-write-path` and shows the
      // root again.
      void handle.destroy();
      throw error;
    }
    // A construction its host destroyed while it built - a teardown, or one let go before its
    // last batch - stops here, and so does one destroyed in the task below. Its build placed no
    // batch after the destroy and adopted nothing, and the awareness and the cursors below are
    // of a connection its host has closed.
    if (!alive) return handle;
    // The third task: the peer cursors. Installing them reconfigures the editor's whole plugin
    // set a second time, over a document that by now holds every block
    // (`installCollabCursorsWhenReady`), and measured at a desktop width on a 986-block
    // document that is 266 ms of main thread. In one task with the host's continuation (which
    // runs when `createProofEditor` resolves) the two hold the page for 465 ms of the build's
    // last second, the longest task of the build, so the task boundary below keeps each its own.
    await endOfTask();
    if (!alive) return handle;

    if (opts.awareness) {
      // Mirrors CollabClient#setLocalUser: yCursorPlugin's cursor builder reads
      // `awareness.getStates().get(clientId).user`.
      opts.awareness.setLocalStateField('user', opts.user);
      installCollabCursorsWhenReady(view, editor.ctx, collabService, opts.awareness, () => alive);
      // The fourth task: the host's continuation, which runs when `createProofEditor` resolves,
      // so it never joins the reconfigure above.
      await endOfTask();
    }

    return handle;
  };

  return {
    bind,
    destroy: () => handle.destroy(),
    setAccess: (access) => handle.setAccess(access),
    view,
  };
}

/**
 * The two phases in one call, for a caller whose document is already in hand.
 *
 * This package's own tests are those callers. The two phases are available apart for a host
 * whose document is still arriving over a socket: it can construct as the socket opens and bind
 * when the room's answer has been applied, so the construction runs beside the sync rather than
 * after it. Like `bind`, this shows no root that no batch showed: for a document of no blocks the
 * host calls `reveal()`.
 */
export async function createProofEditor(
  root: HTMLElement,
  opts: CreateProofEditorOptions,
): Promise<ProofEditorHandle> {
  const construction = await constructProofEditor(root, opts);
  return construction.bind();
}

export default createProofEditor;
