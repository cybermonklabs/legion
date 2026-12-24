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

function applyAt(tr: Transaction, at: number, command: Command): boolean {
  const selection = TextSelection.create(tr.doc, at + 1);
  const made = capture(command, EditorState.create({ doc: tr.doc, selection }));
  if (!made) return false;
  for (const step of made.steps) tr.step(step);
  return true;
}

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

function markTask(tr: Transaction): boolean {
  const { $head } = tr.selection;
  const item = $head.node(-1);
  if (item.type !== tr.doc.type.schema.nodes.list_item || item.attrs.checked != null) return false;
  tr.setNodeMarkup($head.before(-1), undefined, { ...item.attrs, checked: false });
  return true;
}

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

export function insertBlockTransaction(
  ctx: Ctx,
  state: EditorState,
  block: InsertBlock
): Transaction | undefined {
  const $head = caretParagraph(state);
  if (!$head || slashQuery($head) === undefined) return;
  const at = $head.before();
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
      made =
        mayMakeTask(state) &&
        wrapAt(tr, at, presetCommand(ctx, block), nodes.bullet_list) &&
        markTask(tr);
      break;
    case "numbered-list":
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
  // caret - the editor following the reader's own caret, not the page holding their place.
  return made ? tr.scrollIntoView() : undefined;
}
