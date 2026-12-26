import type { BlockSchema } from "@legion/contracts";
import {
  MarkType,
  NodeType,
  type Node as ProseMirrorNode,
  type Schema,
} from "@milkdown/prose/model";

import { standsIn } from "./typed-block-content.js";

export type MdastNode = {
  type: string;
  name?: string;
  value?: string;
  attributes?: Record<string, string>;
  data?: { directiveLabel?: boolean };
  children?: MdastNode[];
  position?: {
    start?: { offset?: number };
    end?: { offset?: number };
  };
};

type TypedBlockDecision = {
  schema: Schema;
  source: string;
  accepts(node: MdastNode): boolean;
  placement: BlockSchema | undefined;
};

type ParseRule = { parseMarkdown?: { match(node: MdastNode): boolean } };

const CLOSING_FENCE = /^[ \t>]*(:{3,})[ \t]*$/;

export function markdownSource(file: { toString(): string }): string {
  const text = file.toString();
  return text.startsWith("\ufeff") ? text.slice(1) : text;
}

function isLabel(node: MdastNode): boolean {
  return node.type === "paragraph" && node.data?.directiveLabel === true;
}

function defaultAttrs(type: NodeType): Record<string, unknown> {
  return Object.fromEntries(
    Object.entries(type.spec.attrs ?? {}).map(([key, attr]) => [key, attr.default ?? null])
  );
}

function placeholders(schema: Schema, children: MdastNode[]): ProseMirrorNode[] | undefined {
  const nodes: ProseMirrorNode[] = [];
  for (const child of children) {
    const target = parseTarget(schema, child);
    if (target instanceof MarkType) {
      const inner = placeholders(schema, child.children ?? []);
      if (inner === undefined) return undefined;
      nodes.push(...inner);
      continue;
    }
    if (!(target instanceof NodeType) || target.isText) return undefined;
    nodes.push(target.create(defaultAttrs(target)));
  }
  return nodes;
}

function parseTarget(schema: Schema, node: MdastNode): NodeType | MarkType | undefined {
  return [...Object.values(schema.nodes), ...Object.values(schema.marks)].find((candidate) =>
    (candidate.spec as ParseRule).parseMarkdown?.match(node)
  );
}

function fitsContentRule(schema: Schema, name: string, children: MdastNode[]): boolean {
  const type = schema.nodes[name];
  if (type === undefined) return true;
  const content = placeholders(schema, children);
  return content === undefined || type.createAndFill(defaultAttrs(type), content) !== null;
}

function sourceEnd(node: MdastNode): number | undefined {
  const end = node.position?.end?.offset;
  if (end !== undefined) return end;
  const last = node.children?.at(-1);
  return last === undefined ? undefined : sourceEnd(last);
}

function directiveSpan(node: MdastNode): { readonly start: number; readonly end: number } {
  const start = node.position?.start?.offset;
  const end = node.position?.end?.offset;
  if (start === undefined || end === undefined) {
    throw new Error(
      `container directive ${JSON.stringify(node.name ?? "")} has no source position`
    );
  }
  return { start, end };
}

export function openingLineOf(node: MdastNode, source: string): string {
  const { start } = directiveSpan(node);
  let end = start;
  while (end < source.length && source[end] !== "\n" && source[end] !== "\r") end++;
  return source.slice(start, end);
}

export function closingFenceOf(
  node: MdastNode,
  source: string,
  opening: string
): string | undefined {
  const { start, end } = directiveSpan(node);
  let openingRun = 0;
  while (opening[openingRun] === ":") openingRun++;
  let lastLineStart = end;
  while (
    lastLineStart > 0 &&
    source[lastLineStart - 1] !== "\n" &&
    source[lastLineStart - 1] !== "\r"
  ) {
    lastLineStart--;
  }
  const kept = node.children?.filter((child) => !isLabel(child)).at(-1);
  const floor = (kept === undefined ? undefined : sourceEnd(kept)) ?? start + opening.length;
  const lastLine = source.slice(lastLineStart, end);
  const fence = CLOSING_FENCE.exec(lastLine);
  return fence !== null &&
    fence[1].length >= openingRun &&
    lastLineStart + lastLine.indexOf(":") >= floor
    ? fence[1]
    : undefined;
}

function drawDirective(node: MdastNode, children: MdastNode[], source: string): MdastNode[] {
  const opening = openingLineOf(node, source);
  const fence = closingFenceOf(node, source, opening);
  const drawn: MdastNode[] = [
    { type: "paragraph", children: [{ type: "text", value: opening }] },
    ...children.filter((child) => !isLabel(child)),
  ];
  if (fence !== undefined) {
    drawn.push({ type: "paragraph", children: [{ type: "text", value: fence }] });
  }
  return drawn;
}

function decideDirective(node: MdastNode, decision: TypedBlockDecision): MdastNode[] {
  const children = decideTypedBlocks(node.children ?? [], decision, node.name);
  if (decision.accepts(node) && fitsContentRule(decision.schema, node.name ?? "", children)) {
    return [{ ...node, children }];
  }
  return drawDirective(node, children, decision.source);
}

function decideTypedBlocks(
  nodes: MdastNode[],
  decision: TypedBlockDecision,
  holder: string | undefined
): MdastNode[] {
  return nodes.flatMap((node) => {
    if (node.type === "containerDirective") {
      return placedIn(decideDirective(node, decision), holder, decision);
    }
    if (node.children === undefined) return [node];
    const through = parseTarget(decision.schema, node) instanceof MarkType ? holder : undefined;
    return [{ ...node, children: decideTypedBlocks(node.children, decision, through) }];
  });
}

function placedIn(
  nodes: MdastNode[],
  holder: string | undefined,
  decision: TypedBlockDecision
): MdastNode[] {
  const { placement } = decision;
  if (placement === undefined) return nodes;
  return nodes.flatMap((node) => {
    if (node.type !== "containerDirective" || standsIn(placement, node.name ?? "", holder)) {
      return [node];
    }
    return placedIn(drawDirective(node, node.children ?? [], decision.source), holder, decision);
  });
}

export function remarkDecideTypedBlocks(
  schema: Schema,
  accepts: (node: MdastNode) => boolean,
  { placement }: { readonly placement?: BlockSchema } = {}
) {
  return (tree: MdastNode, file: { toString(): string }): void => {
    if (tree.children !== undefined) {
      tree.children = decideTypedBlocks(
        tree.children,
        { accepts, placement, schema, source: markdownSource(file) },
        undefined
      );
    }
  };
}

export function remarkUnfitTypedBlocks(schema: Schema) {
  return remarkDecideTypedBlocks(schema, () => true);
}
