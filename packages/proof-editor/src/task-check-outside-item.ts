import type { CompileContext, Extension, Handle, Token } from "mdast-util-from-markdown";
import { gfmTaskListItemFromMarkdown } from "mdast-util-gfm-task-list-item";
import type { Processor } from "unified";

type EnteredNode = Parameters<CompileContext["enter"]>[0];
type LinkReference = Extract<EnteredNode, { type: "linkReference" }>;
type Paragraph = Extract<EnteredNode, { type: "paragraph" }>;

const GFM_EXITS = gfmTaskListItemFromMarkdown().exit ?? {};

function opensItemsFirstBlock(context: CompileContext): boolean {
  const { stack } = context;
  const parent = stack[stack.length - 2];
  return parent?.type === "listItem" && parent.children[0] === stack[stack.length - 1];
}

function valueExit(gfm: Handle | undefined): Handle {
  return function exitTaskCheckValue(this: CompileContext, token: Token): undefined {
    if (opensItemsFirstBlock(this)) {
      gfm?.call(this, token);
      return;
    }
    this.config.enter.data.call(this, token);
    this.config.exit.data.call(this, token);
  };
}

function definedNames(node: EnteredNode, names = new Set<string>()): Set<string> {
  if (node.type === "definition") names.add(node.identifier);
  if ("children" in node) for (const child of node.children) definedNames(child, names);
  return names;
}

function readAsText(paragraph: Paragraph, reference: LinkReference): void {
  const value = `[${reference.label}]`;
  const next = paragraph.children[1];
  if (next?.type !== "text") {
    paragraph.children[0] = { type: "text", value, position: reference.position };
    return;
  }
  next.value = value + next.value;
  if (next.position && reference.position) next.position.start = reference.position.start;
  paragraph.children.shift();
}

export function taskCheckOutsideItemFromMarkdown(): Extension {
  const outside: { paragraph: Paragraph; reference: LinkReference }[] = [];
  return {
    enter: {
      taskListCheck(this: CompileContext, token: Token): undefined {
        if (opensItemsFirstBlock(this)) return;
        const label = this.sliceSerialize(token).slice(1, -1);
        const reference: LinkReference = {
          type: "linkReference",
          children: [],
          label,
          identifier: label.toLowerCase(),
          referenceType: "shortcut",
        };
        outside.push({ paragraph: this.stack[this.stack.length - 1] as Paragraph, reference });
        this.enter(reference, token);
      },
    },
    exit: {
      taskListCheck(this: CompileContext, token: Token): undefined {
        if (this.stack[this.stack.length - 1].type === "linkReference") this.exit(token);
      },
      taskListCheckValueChecked: valueExit(GFM_EXITS.taskListCheckValueChecked),
      taskListCheckValueUnchecked: valueExit(GFM_EXITS.taskListCheckValueUnchecked),
    },
    transforms: [
      (tree) => {
        if (outside.length === 0) return;
        const names = definedNames(tree);
        for (const { paragraph, reference } of outside.splice(0)) {
          if (!names.has(reference.identifier)) readAsText(paragraph, reference);
        }
      },
    ],
  };
}

export function remarkTaskCheckOutsideItem(this: Processor): void {
  const data = this.data();
  if (!data.fromMarkdownExtensions) data.fromMarkdownExtensions = [];
  data.fromMarkdownExtensions.push(taskCheckOutsideItemFromMarkdown());
}
