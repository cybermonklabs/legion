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
import { offRuleAncestor } from "./content-shapes";
import { mayMakeTask } from "./outliner-actions";
import { capture, caretParagraph, slashQuery } from "./table-commands";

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

/** The commonmark preset's command that makes `block`. No preset command makes a divider as
 *  typing `---` does (`dividerAt`). */
function presetCommand(ctx: Ctx, block: Exclude<InsertBlock, "divider">): Command {
  const commands = ctx.get(commandsCtx);
  switch (block) {
    case "bullet-list":
    case "task-list":
      return commands.get(wrapInBulletListCommand.key)();
    case "numbered-list":
      return commands.get(wrapInOrderedListCommand.key)();
    case "quote":
      return commands.get(wrapInBlockquoteCommand.key)();
    case "code-block":
      return commands.get(createCodeBlockCommand.key)();
    default:
      return commands.get(wrapInHeadingCommand.key)(HEADING_LEVELS[block]);
  }
}

/** Adds to `tr` what `command` does with the caret in the paragraph at `at`. */
function applyAt(tr: Transaction, at: number, command: Command): boolean {
  const selection = TextSelection.create(tr.doc, at + 1);
  const made = capture(command, EditorState.create({ doc: tr.doc, selection }));
  if (!made) return false;
  for (const step of made.steps) tr.step(step);
  return true;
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
  if (!applyAt(tr, at, command)) return false;
  const before = tr.doc.resolve(at).nodeBefore;
  if (before?.type === type && canJoin(tr.doc, at) && joins(before)) tr.join(at);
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
 * Whether the insert menu can make `block` on the caret's line, as `insertBlockTransaction`
 * would, without building its transaction: the preset command's own answer when run with no
 * dispatch, for a task list also whether the manifest lets the editor make a task, as typing its
 * box reads it (`mayMakeTask`), and for a divider whether the rule and the line after it fit where
 * the line is. Inside a node off its own content rule (`offRuleAncestor`), where a block made would
 * be declined or the command reads the broken rule, it makes none; a command or `canReplace` that
 * throws makes none either, as the table's check does (`./table-commands.ts`).
 */
export function insertBlockFits(ctx: Ctx, state: EditorState, block: InsertBlock): boolean {
  const $head = caretParagraph(state);
  if (!$head || slashQuery($head) === undefined || offRuleAncestor($head) !== undefined)
    return false;
  if (block === "task-list" && !mayMakeTask(state)) return false;
  try {
    if (block !== "divider") return presetCommand(ctx, block)(state);
    const hr = state.schema.nodes.hr;
    const index = $head.index(-1);
    return (
      hr !== undefined &&
      $head.node(-1).canReplace(index, index + 1, Fragment.fromArray([hr.create(), $head.parent]))
    );
  } catch {
    return false;
  }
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
  const { nodes } = state.schema;
  let made: boolean;
  switch (block) {
    case "divider":
      made = dividerAt(tr, at);
      break;
    case "bullet-list":
      made = wrapAt(tr, at, presetCommand(ctx, block), nodes.bullet_list);
      break;
    case "task-list":
      // Typing `- [ ] `: the bullet list's rule, then the task's, which makes no task where the
      // manifest lets the editor make no list item.
      made =
        mayMakeTask(state) &&
        wrapAt(tr, at, presetCommand(ctx, block), nodes.bullet_list) &&
        markTask(tr);
      break;
    case "numbered-list":
      // Typing `1. ` joins a numbered list before the line only where 1 is its next number.
      made = wrapAt(
        tr,
        at,
        presetCommand(ctx, block),
        nodes.ordered_list,
        (before) => before.childCount + before.attrs.order === 1
      );
      break;
    case "quote":
      made = wrapAt(tr, at, presetCommand(ctx, block), nodes.blockquote);
      break;
    default:
      made = applyAt(tr, at, presetCommand(ctx, block));
  }
  // ProseMirror's own transaction flag: it shows the line where the reader's pick put the
  // caret - the editor following the reader's own caret, not the page holding their place.
  return made ? tr.scrollIntoView() : undefined;
}
