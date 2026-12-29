import type { CompileContext, Extension, Handle, Token } from "mdast-util-from-markdown";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import type { Processor } from "unified";

const GFM_EXITS = gfmTaskListItemFromMarkdown().exit ?? {};

function opensItemsFirstBlock(context: CompileContext): boolean {
  const { stack } = context;
  const parent = stack[stack.length - 2];
  return parent?.type === "listItem" && parent.children[0] === stack[stack.length - 1];
}

function valueExit(gfm: Handle | undefined): Handle {
  return function exitTaskCheckValue(this: CompileContext, token: Token): undefined {
    if (gfm !== undefined && opensItemsFirstBlock(this)) gfm.call(this, token);
  };
}

function exitTaskCheck(this: CompileContext, token: Token): undefined {
  if (opensItemsFirstBlock(this)) return;
  this.config.enter.data.call(this, token);
  this.config.exit.data.call(this, token);
}

export function taskCheckOutsideItemFromMarkdown(): Extension {
  return {
    exit: {
      taskListCheck: exitTaskCheck,
      taskListCheckValueChecked: valueExit(GFM_EXITS.taskListCheckValueChecked),
      taskListCheckValueUnchecked: valueExit(GFM_EXITS.taskListCheckValueUnchecked),
    },
  };
}

export function remarkTaskCheckOutsideItem(this: Processor): void {
  const data = this.data();
  if (!data.fromMarkdownExtensions) data.fromMarkdownExtensions = [];
  data.fromMarkdownExtensions.push(taskCheckOutsideItemFromMarkdown());
}
