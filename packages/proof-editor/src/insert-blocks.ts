import { commandsCtx } from "@milkdown/core";
import type { Ctx } from "@milkdown/kit/ctx";
import { Fragment, type NodeType, type Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import {
  type Command,
  EditorState,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { canJoin } from "@milkdown/kit/prose/transform";
import {
  createCodeBlockCommand,
  wrapInBlockquoteCommand,
  wrapInBulletListCommand,
  wrapInHeadingCommand,
  wrapInOrderedListCommand,
} from "@milkdown/preset-commonmark";
import { caretParagraph, slashQuery } from "./table-commands";

/** The blocks the insert menu makes besides a table. */
export type InsertBlock =
  | "bullet-list"
  | "numbered-list"
  | "task-list"
  | "heading-1"
  | "heading-2"
  | "heading-3"
  | "quote"
  | "code-block"
  | "divider";

const HEADING_LEVELS = { "heading-1": 1, "heading-2": 2, "heading-3": 3 } as const;

/** What `command` does in a document `doc` with the caret at `caret`. */
function commandAt(doc: ProseMirrorNode, caret: number, command: Command): Transaction | undefined {
  let made: Transaction | undefined;
  command(EditorState.create({ doc, selection: TextSelection.create(doc, caret) }), (tr) => {
    made = tr;
  });
  return made;
}

/**
 * Wraps the paragraph at `at` as the commonmark preset's wrap command does, and then joins the
 * wrapper to a block of its type right before it, as the preset's input rule for `- `, `1. ` or
 * `> ` does (prosemirror-inputrules' `wrappingInputRule`), when `joins` takes that block.
 */
function wrapAt(
  tr: Transaction,
  at: number,
  command: Command,
  type: NodeType,
  joins: (before: ProseMirrorNode) => boolean = () => true
): boolean {
  const wrapped = commandAt(tr.doc, at + 1, command);
  if (!wrapped) return false;
  for (const step of wrapped.steps) tr.step(step);
  const before = tr.doc.resolve(at).nodeBefore;
  if (before?.type === type && canJoin(tr.doc, at) && joins(before)) tr.join(at);
  return true;
}

function setTypeAt(tr: Transaction, at: number, command: Command): boolean {
  const set = commandAt(tr.doc, at + 1, command);
  if (!set) return false;
  for (const step of set.steps) tr.step(step);
  return true;
}

/** Makes the caret's list item a task, as gfm's input rule for `[ ] ` does. */
function markTask(tr: Transaction): boolean {
  const { $head } = tr.selection;
  const item = $head.node(-1);
  if (item.type !== tr.doc.type.schema.nodes.list_item || item.attrs.checked != null) return false;
  tr.setNodeMarkup($head.before(-1), undefined, { ...item.attrs, checked: false });
  return true;
}

/** Puts a rule in place of the empty paragraph's start, as the commonmark preset's input rule
 *  for `---` does, which leaves the paragraph after the rule. */
function dividerAt(tr: Transaction, at: number): boolean {
  const hr = tr.doc.type.schema.nodes.hr;
  const $at = tr.doc.resolve(at);
  const paragraph = $at.nodeAfter;
  if (!hr || !paragraph) return false;
  const rule = hr.create();
  const index = $at.index();
  if (!$at.parent.canReplace(index, index + 1, Fragment.fromArray([rule, paragraph]))) return false;
  tr.replaceWith(at, at + 1, rule);
  return true;
}

/**
 * The insert menu's pick of `block` on the caret's line: an empty paragraph, or one holding the
 * menu's slash query with the caret at its end. One transaction clears the query and makes the
 * block as typing its Markdown at the start of an empty line makes it, through the commands the
 * commonmark preset ships and the steps its input rules add to them, so the stored Markdown is
 * the same. It answers undefined where that typing would make no such block.
 */
export function insertBlockTransaction(
  ctx: Ctx,
  state: EditorState,
  block: InsertBlock
): Transaction | undefined {
  const $head = caretParagraph(state);
  if (!$head || slashQuery($head) === undefined) return;
  const at = $head.before();
  // The query is the menu's, not the block's text: the block starts empty.
  const tr = state.tr.delete($head.start(), $head.end());
  const commands = ctx.get(commandsCtx);
  const { nodes } = state.schema;
  let made: boolean;
  switch (block) {
    case "bullet-list":
      made = wrapAt(tr, at, commands.get(wrapInBulletListCommand.key)(), nodes.bullet_list);
      break;
    case "task-list":
      // Typing `- [ ] `: the bullet list's rule, then the task's.
      made =
        wrapAt(tr, at, commands.get(wrapInBulletListCommand.key)(), nodes.bullet_list) &&
        markTask(tr);
      break;
    case "numbered-list":
      // Typing `1. ` joins a numbered list before the line only where 1 is its next number.
      made = wrapAt(
        tr,
        at,
        commands.get(wrapInOrderedListCommand.key)(),
        nodes.ordered_list,
        (before) => before.childCount + before.attrs.order === 1
      );
      break;
    case "quote":
      made = wrapAt(tr, at, commands.get(wrapInBlockquoteCommand.key)(), nodes.blockquote);
      break;
    case "heading-1":
    case "heading-2":
    case "heading-3":
      made = setTypeAt(tr, at, commands.get(wrapInHeadingCommand.key)(HEADING_LEVELS[block]));
      break;
    case "code-block":
      made = setTypeAt(tr, at, commands.get(createCodeBlockCommand.key)());
      break;
    case "divider":
      made = dividerAt(tr, at);
      break;
  }
  return made ? tr.scrollIntoView() : undefined;
}
