import type { Fragment, Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, type Transaction } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { ySyncPluginKey } from "y-prosemirror";

import type { DocumentJSON } from "./document-json";
import { BLOCK_ID_ATTR } from "./editor/schema/block-ids";
import { STRUCTURAL_CARRY_TR_META } from "./structural-carry-plugin";

/**
 * Holds every edit the editor `view` makes of its own to the block `heldBlock` names, while its
 * host holds the editor to that block (a row of Dispatch's issue outline edits its node's block of
 * the document in the document's whole editor): a ProseMirror plugin whose `filterTransaction`
 * refuses a transaction of the editor's own that changes anything outside that block - a join with
 * the block beside it, a split into two, a block made around it or beside it - or changes the
 * block's own type or attributes - a heading lowered a level, a paragraph made a heading, a quote,
 * a list or a code block - or puts a line break in a heading of it, or leaves the selection
 * outside it. The editor's keymap, its input rules, a paste, a drop and every change the browser
 * makes to the page that the editor reads back reach the document as such a transaction, so none
 * of them needs a guard of its own: a refused one changes nothing, and the editor draws the page
 * again from its document.
 *
 * A block holds blocks of its own too - a typed block its paragraphs, a decision its heading and
 * its words, a list its items - and the same rule holds inside it, in two halves. Its paragraphs
 * are its words, which an edit may split and join: Enter in a typed block makes a paragraph
 * inside it, a paste of two paragraphs puts both in, Backspace at a paragraph's start joins it to
 * the paragraph before it, and a list's item sinks into the item before it. Every other block
 * inside it is its structure, which an edit of words never changes: each block inside it the
 * transaction leaves standing - its content kept, wherever the transaction puts it - is still a
 * block of the type and the attributes it was, its id aside, which the editor mints for a block
 * a split or a sink makes or moves (`ownAttributes`). So a decision's heading lowered a level or
 * made a paragraph, a paragraph made a heading, and a paragraph joined to the heading before it
 * are each refused, as they are for the block itself; a block deleted whole with the words a
 * selection held is not standing, and keeps nothing.
 *
 * A heading stores as one line of markdown, and measured in Chromium, two lines pasted at the
 * start of a decision's `## ` heading stored it as a heading of two lines, `Two\`, `lines...` and
 * `---` under them. A heading's `id` is no attribute the reader edits: Milkdown derives it from the
 * heading's words (`syncHeadingIdPlugin`), and writes it in a transaction of its own after every
 * change of them, to each heading whose name that change moves.
 *
 * Every transaction the collaboration brings applies, wherever it lands, each marked with
 * y-prosemirror's `ySyncPluginKey`: what y-prosemirror draws from the room - a collaborator's
 * edit, the span of a mark set there - and the editor's projection of the room's `marks` map
 * (`./roots.ts`'s `bindRemoteMarks`, through `proof-sdk-upstream`'s `applyRemoteMarks`, which
 * marks its transaction as y-prosemirror marks its own), which carries the marks' records and
 * takes the spans of the suggestions the room has accepted or rejected out of the text. The
 * block's place is mapped through each transaction, and found again by its id where one moved it
 * elsewhere. Dispatch's outline makes the row's editor with its own history
 * (`features/issue-page/StagedDocument.tsx`'s `ROW_EDITOR_UNDO`), so Mod-z is answered first by
 * Milkdown's own history, as a local transaction this filter checks like any other: two rows of
 * one document share one editor, so an undo that would take back an earlier row's edit, outside
 * this row's block, is refused. A transaction that changes neither the document nor the
 * selection - a decoration drawn, a mark stored for the next letter - leaves the document as it
 * was, and applies. So does the structural carry's write (`STRUCTURAL_CARRY_TR_META`,
 * `./structural-carry-plugin.ts`), which brings back text of the reader's own that another
 * person's structural edit - a header-row delete, a Tab, a list's new type - took from its block.
 *
 * The plugin goes on at once. A change of the editor's plugins makes ProseMirror make each
 * plugin's view again (Dispatch's `features/issue-page/useNodeEditing.ts`). The collaborators'
 * cursors go on later in the same way, keeping every plugin the editor holds
 * (`installCollabCursorsWhenReady` in `./lib.ts`). While `heldBlock` names no block, or the
 * document holds no block of its id, no edit of the editor's own goes in. Answers what lets the
 * hold go.
 *
 * A hold let go leaves its plugin on the editor, refusing nothing and looking for no block, as no
 * plugin did. Taking it off would change the editor's plugins again: ProseMirror then makes every
 * plugin's view again (`prosemirror-view`'s `updatePluginViews`), and y-prosemirror's view, made
 * with no mapping, draws the whole document again from the room in one transaction
 * (`sync-plugin.js`'s `_forceRerender`), as read in both libraries' sources. Dispatch's outline
 * lets go of its hold as it goes (`useNodeEditing.ts`), on an editor the page is about to destroy,
 * where taking the plugin off drew the whole document - a spec of some 160 rows - again for
 * nothing.
 *
 * A change of the document an edit of the reader's makes is reported once the editor has taken
 * it (`onOwnEdit`), with the held block as the edit left it, as `Node.toJSON` writes it. An edit
 * of the reader's is their typing, a paste, an undo, what the editor appends to one of them
 * (ProseMirror's `appendedTransaction`), such as a block id stamped on a block the edit made, and
 * a transaction kept out of the undo history (`addToHistory: false`) that starts from a document
 * such an edit made. Milkdown writes a heading's `id` that way, in a transaction of its own after
 * a change of the heading's words that moves its `id` (`syncHeadingIdPlugin`), dispatched from its
 * plugin's view before this plugin's view hears of the change, so the document the editor has
 * taken by then is the one with the `id`: such an edit of a heading, a decision's `## ` heading
 * among them, is reported through it. An edit that leaves the `id` as it was - of the words' case
 * alone, or of the spaces at their ends - writes none, and is reported itself. A transaction
 * the collaboration brings is not the reader's, nor one appended to it, nor the `id` Milkdown
 * writes after it, which starts from the collaboration's document. The hold notes each document
 * such an edit makes, and its plugin's view reports the document the editor takes where it is
 * one of them: a plugin's state may be worked out for a state the editor never takes, which
 * leaves a note nobody reads. The report goes through this plugin, as a plugin of its own would
 * change the editor's plugins (above). A hold let go reports nothing.
 */
export function holdEditsToBlock(
  view: EditorView,
  heldBlock: () => string | undefined,
  onOwnEdit?: (block: DocumentJSON) => void
): () => void {
  let letGo = false;
  // Each document an edit of the reader's made (above).
  const edited = new WeakSet<ProseMirrorNode>();
  // The last document reported: Milkdown's dispatch of a heading's `id` from its plugin's view
  // runs the plugins' views again inside the update that brought the edit, so both updates find
  // the editor holding the same document.
  let reported: ProseMirrorNode | undefined;
  const plugin: Plugin<number | undefined> = new Plugin<number | undefined>({
    filterTransaction: (transaction, editorState) =>
      letGo ||
      transaction.getMeta(ySyncPluginKey) !== undefined ||
      transaction.getMeta(STRUCTURAL_CARRY_TR_META) === true ||
      (!transaction.docChanged && !transaction.selectionSet) ||
      keepsToBlock(transaction, editorState, heldBlock(), plugin.getState(editorState)),
    // The block's start, as last found: the guess a transaction checks before it searches.
    state: {
      apply: (transaction, start, _, { doc }) => {
        if (letGo) return undefined;
        // A transaction appended to another is read as that one.
        const root: Transaction = transaction.getMeta("appendedTransaction") ?? transaction;
        if (
          root.docChanged &&
          root.getMeta(ySyncPluginKey) === undefined &&
          (root.getMeta("addToHistory") !== false || edited.has(root.before))
        ) {
          edited.add(doc);
        }
        if (!transaction.docChanged) return start;
        return blockStart(
          doc,
          heldBlock(),
          start === undefined ? undefined : transaction.mapping.map(start, 1)
        );
      },
      init: (_, { doc }) => blockStart(doc, heldBlock(), undefined),
    },
    view: () => ({
      update: (editor, before) => {
        const { doc } = editor.state;
        if (letGo || doc === before.doc || doc === reported || !edited.has(doc)) return;
        // The held block, where the plugin's state last found it.
        const start = plugin.getState(editor.state);
        const block = start === undefined ? null : doc.nodeAt(start);
        if (block === null) return;
        reported = doc;
        onOwnEdit?.(block.toJSON());
      },
    }),
  });
  view.updateState(view.state.reconfigure({ plugins: [...view.state.plugins, plugin] }));
  return () => {
    letGo = true;
  };
}

/** Where `blockId`'s block starts in `doc`: at `guess` where that block still stands there, else
 *  wherever the document holds it, and undefined where it holds no such block. */
function blockStart(
  doc: ProseMirrorNode,
  blockId: string | undefined,
  guess: number | undefined
): number | undefined {
  if (blockId === undefined) return undefined;
  if (guess !== undefined && doc.nodeAt(guess)?.attrs[BLOCK_ID_ATTR] === blockId) return guess;
  let found: number | undefined;
  doc.descendants((node, position) => {
    if (found !== undefined) return false;
    if (node.attrs[BLOCK_ID_ATTR] !== blockId) return !node.isTextblock;
    found = position;
    return false;
  });
  return found;
}

/** Whether `transaction`, one of the editor's own in `state`, keeps to `blockId`'s block, found
 *  from `guess`: the block stands after it where the mapping puts it, one node of the type and
 *  attributes it had, with no more line breaks in its headings and each block inside it it left
 *  standing of the type and attributes it had (`innerBlocksKept`); what stands before it and
 *  after it reads as it did; and the selection is inside it. */
function keepsToBlock(
  transaction: Transaction,
  state: EditorState,
  blockId: string | undefined,
  guess: number | undefined
): boolean {
  const from = blockStart(state.doc, blockId, guess);
  const block = from === undefined ? null : state.doc.nodeAt(from);
  if (from === undefined || block === null) return false;
  const to = from + block.nodeSize;
  // Content put right before the block, or right after it, is outside it.
  const start = transaction.mapping.map(from, 1);
  const end = transaction.mapping.map(to, -1);
  const kept = transaction.doc.nodeAt(start);
  const { selection } = transaction;
  // A transaction of no step on this very document - a selection moved, which most of them are -
  // leaves the block's lines and all that stands around it as they were, so they are not read.
  const unchanged = !transaction.docChanged && transaction.doc === state.doc;
  return (
    kept !== null &&
    start + kept.nodeSize === end &&
    kept.hasMarkup(block.type, attributesAsRead(block, kept), block.marks) &&
    (unchanged ||
      (headingBreaks(kept) <= headingBreaks(block) &&
        innerBlocksKept(transaction, block, from) &&
        sameReading(state.doc.content.cut(0, from), transaction.doc.content.cut(0, start)) &&
        sameReading(state.doc.content.cut(to), transaction.doc.content.cut(end)))) &&
    selection.from > start &&
    selection.to < end
  );
}

/** Whether every block inside `block`, which starts at `from` in the document before
 *  `transaction`, that the transaction leaves standing is still a block of the type and the
 *  attributes it was (`ownAttributes`): the block that holds the place where its content started,
 *  wherever the transaction put that place - the paragraph before it, for a paragraph a join put
 *  there, or the heading a paragraph was made into. A list is the exception: where a lift empties
 *  it (Shift+Tab, `listTabPlugin`), its place stands in the list around it, which can number from
 *  another start or be of the other kind, so a list stands where its place is in any list
 *  (`LIST_TYPES`). A block the transaction deleted whole stands nowhere, and one it made had
 *  nothing to keep (`holdEditsToBlock`). */
function innerBlocksKept(transaction: Transaction, block: ProseMirrorNode, from: number): boolean {
  let kept = true;
  block.descendants((inner, offset) => {
    if (!kept || !inner.isBlock) return false;
    // `offset` counts from the block's content, one past its start, and the inner block's own
    // content starts one past the inner block. That place is gone only where a deletion took it
    // in (`deletedAcross`): one that starts or ends there - the first letter deleted as `# `
    // makes a heading, or the boundary a join takes - leaves it standing.
    const place = transaction.mapping.mapResult(from + 1 + offset + 1, 1);
    if (!place.deletedAcross) {
      const now = transaction.doc.resolve(place.pos).parent;
      kept =
        LIST_TYPES[inner.type.name] === true
          ? LIST_TYPES[now.type.name] === true
          : now.hasMarkup(inner.type, ownAttributes(inner, now), inner.marks);
    }
    return kept && !inner.isTextblock;
  });
  return kept;
}

/** The node types of a list, whose items Tab and Shift+Tab move between lists (`innerBlocksKept`). */
const LIST_TYPES: Readonly<Record<string, true>> = { bullet_list: true, ordered_list: true };

/** `node`'s attributes, but for those no edit of the reader's sets, which read as `other`'s: the
 *  block's id (`BLOCK_ID_ATTR`), which the editor mints for a block a split or a sink makes or
 *  moves, and a heading's `id` (`attributesAsRead`). */
function ownAttributes(node: ProseMirrorNode, other: ProseMirrorNode): ProseMirrorNode["attrs"] {
  const attributes = attributesAsRead(node, other);
  return BLOCK_ID_ATTR in attributes
    ? { ...attributes, [BLOCK_ID_ATTR]: other.attrs[BLOCK_ID_ATTR] }
    : attributes;
}

/** `node`'s attributes, but for a heading's `id`, which reads as `other`'s: Milkdown derives it
 *  from the heading's words (`holdEditsToBlock`). */
function attributesAsRead(node: ProseMirrorNode, other: ProseMirrorNode): ProseMirrorNode["attrs"] {
  return node.type.name === "heading" ? { ...node.attrs, id: other.attrs.id } : node.attrs;
}

/** Whether `before` and `after` hold the same nodes, by type, attributes, marks and text, a
 *  heading's `id` aside (`attributesAsRead`). */
function sameReading(before: Fragment, after: Fragment): boolean {
  if (before.eq(after)) return true;
  if (before.childCount !== after.childCount) return false;
  for (let index = 0; index < before.childCount; index += 1) {
    const was = before.child(index);
    const is = after.child(index);
    if (
      !is.hasMarkup(was.type, attributesAsRead(was, is), was.marks) ||
      (was.isText ? was.text !== is.text : !sameReading(was.content, is.content))
    ) {
      return false;
    }
  }
  return true;
}

/** The line breaks the headings of `node` hold: a hard break reads as one
 *  (`@milkdown/preset-commonmark`'s `leafText`), as a line of text does. */
function headingBreaks(node: ProseMirrorNode): number {
  let breaks = 0;
  const count = (each: ProseMirrorNode): boolean => {
    if (each.type.name !== "heading") return !each.isTextblock;
    breaks += each.textContent.split("\n").length - 1;
    return false;
  };
  if (count(node)) node.descendants(count);
  return breaks;
}
