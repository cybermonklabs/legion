import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import { blockIdOf } from "../editor/schema/block-ids.js";
import { blockNoun, contentBreak } from "../typed-content.js";
import type { NamedBlock } from "./messages.js";
import { quoted } from "./quoted.js";
import { typedBlockOf } from "./shape.js";

type Nodes = readonly ProseMirrorNode[];

export interface RuleBreak {
  readonly holder: NamedBlock;
  readonly rule: string;
  readonly broken: string;
  readonly reading?: NamedBlock;
}

interface Broken {
  readonly rule: string;
  readonly broke: string;
}

export function namedBlock(node: ProseMirrorNode): NamedBlock {
  return { type: node.type.name, id: blockIdOf(node) ?? "" };
}

export function admitsAfterContent(holder: ProseMirrorNode, { type }: ProseMirrorNode): boolean {
  return typedBlockOf(type)?.parents?.includes(holder.type.name) === true;
}

function withoutAdmitted(holder: ProseMirrorNode, children: Nodes): number {
  let end = children.length;
  while (end > 0 && admitsAfterContent(holder, children[end - 1])) end--;
  return end;
}

function wrongBlock(children: Nodes, fits: (block: ProseMirrorNode) => boolean) {
  const wrong = children.find((child) => !fits(child));
  return wrong && blockNoun(wrong.type.name);
}

function isBlock({ type }: ProseMirrorNode): boolean {
  return type.isInGroup("block");
}

function breakIn(holder: ProseMirrorNode, children: Nodes): Broken | undefined {
  const { type } = holder;
  const typed = typedBlockOf(type);
  const content = children.slice(0, withoutAdmitted(holder, children));
  const found = (rule: string, broke: string | undefined) =>
    broke === undefined ? undefined : { rule, broke };
  const nothing = content.length === 0 ? "nothing" : undefined;
  if (typed !== undefined) {
    const types = Object.values(type.schema.nodes).flatMap((each) => typedBlockOf(each) ?? []);
    const names = content.map((child) => child.type.name);
    return contentBreak({ types }, type.name, names) ?? found(typed.content, nothing);
  }
  if (type.name === "blockquote") return found("block+", nothing ?? wrongBlock(content, isBlock));
  if (type.name !== "list_item") return undefined;
  const [first] = content;
  const beforeItsText =
    first !== undefined && first.type.name !== "paragraph"
      ? `${blockNoun(first.type.name)} before its text`
      : undefined;
  return found("paragraph block*", nothing ?? beforeItsText ?? wrongBlock(content, isBlock));
}

export function introducedBreak(
  parent: ProseMirrorNode,
  before: Nodes,
  written: Nodes,
  after: Nodes
): RuleBreak | undefined {
  const found =
    breakIn(parent, parent.children) === undefined
      ? breakIn(parent, [...before, ...written, ...after])
      : undefined;
  if (found === undefined) return undefined;
  const misfit = { holder: namedBlock(parent), rule: found.rule, broken: found.broke };
  const around = [...before, ...after];
  const end = withoutAdmitted(parent, around);
  if (before.length <= end) return misfit;
  const ahead = breakIn(parent, [...around.slice(0, end), ...written, ...around.slice(end)]);
  return ahead === undefined
    ? { ...misfit, reading: namedBlock(around[end]) }
    : { ...misfit, broken: ahead.broke };
}

export function clauseOf({ rule, broken, reading }: RuleBreak): string {
  if (reading === undefined) return `whose content rule, ${rule}, cannot hold ${broken} there`;
  const noun = blockNoun(reading.type).replace(/^an? /, "");
  return `after its ${noun} ${quoted(reading.id)}, and the ${noun}s it closes with stand last, after its content`;
}
