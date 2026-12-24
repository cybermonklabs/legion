import {
  Fragment,
  MarkType,
  NodeType,
  type Node as ProseMirrorNode,
  type Schema,
} from "@milkdown/prose/model";
import { readsContentShape } from "./content-shapes";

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
  /** Whether the parse is a write's, which takes in no content shape (`remarkDecideTypedBlocks`). */
  written: boolean;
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
  const targets = [...Object.values(schema.nodes), ...Object.values(schema.marks)];
  const nodes: ProseMirrorNode[] = [];
  for (const child of children) {
    const target = targets.find((candidate) =>
      (candidate.spec as ParseRule).parseMarkdown?.match(child)
    );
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

/**
 * Whether a read that is no write keeps the typed block `name` around `children`: their
 * placeholders follow the wider rule of a content shape the type has (`readsContentShape`), which
 * the parse runner builds where Milkdown's `createAndFill` cannot.
 */
function readsAsContentShape(schema: Schema, name: string, children: MdastNode[]): boolean {
  const type = schema.nodes[name];
  const content = type === undefined ? undefined : placeholders(schema, children);
  return (
    type !== undefined && content !== undefined && readsContentShape(type, Fragment.from(content))
  );
}

function decideDirective(node: MdastNode, decision: TypedBlockDecision): MdastNode[] {
  const children = decideTypedBlocks(node.children ?? [], decision);
  const name = node.name ?? "";
  if (
    decision.accepts(node) &&
    (fitsContentRule(decision.schema, name, children) ||
      (!decision.written && readsAsContentShape(decision.schema, name, children)))
  ) {
    return [{ ...node, children }];
  }
  return drawDirective(node, children, decision.source);
}

function decideTypedBlocks(nodes: MdastNode[], decision: TypedBlockDecision): MdastNode[] {
  return nodes.flatMap((node) => {
    if (node.type === "containerDirective") return decideDirective(node, decision);
    if (node.children === undefined) return [node];
    return [{ ...node, children: decideTypedBlocks(node.children, decision) }];
  });
}

/**
 * The decision of every container directive of a parse (`decideTypedBlocks`). `written` marks the
 * parse of a write, a paste or a suggestion's accept, which keeps a block typed only where it fits
 * its own rule, so no write takes in a content shape the editor may not create.
 */
export function remarkDecideTypedBlocks(
  schema: Schema,
  accepts: (node: MdastNode) => boolean,
  written = false
) {
  return (tree: MdastNode, file: { toString(): string }): void => {
    if (tree.children !== undefined) {
      tree.children = decideTypedBlocks(tree.children, {
        schema,
        source: markdownSource(file),
        accepts,
        written,
      });
    }
  };
}

export function remarkUnfitTypedBlocks(schema: Schema) {
  return remarkDecideTypedBlocks(schema, () => true);
}
