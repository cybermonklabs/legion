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
  /** The parsed text, as `markdownSource` returns it, which the tree's offsets count into. */
  source: string;
  /** Whether `node` may stay a typed block; a refused one is drawn as text. */
  accepts(node: MdastNode): boolean;
  /** The block schema by whose parents a typed block is placed (`placedIn`), or none. */
  placement: BlockSchema | undefined;
};

type ParseRule = { parseMarkdown?: { match(node: MdastNode): boolean } };

const CLOSING_FENCE = /^[ \t>]*(:{3,})[ \t]*$/;

/**
 * The text a parse's tree offsets count into: the file without one leading U+FEFF, which
 * micromark drops before it counts the offsets the tree carries.
 */
export function markdownSource(file: { toString(): string }): string {
  const text = file.toString();
  return text.startsWith("\ufeff") ? text.slice(1) : text;
}

/** The paragraph remark makes of a directive's `[label]`, which its opening line already shows. */
function isLabel(node: MdastNode): boolean {
  return node.type === "paragraph" && node.data?.directiveLabel === true;
}

function defaultAttrs(type: NodeType): Record<string, unknown> {
  return Object.fromEntries(
    Object.entries(type.spec.attrs ?? {}).map(([key, attr]) => [key, attr.default ?? null])
  );
}

/**
 * The block's children as Milkdown's ParserState would add them: each an empty node of the type
 * it matches, and a mark node's children in its place, since the mark's runner opens the mark,
 * runs its children into the same parent and closes it. Undefined when a child matches no node,
 * or matches text, which this check does not model.
 */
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

/** The node or mark type of `schema` whose parse rule takes the mdast node `node`. */
function parseTarget(schema: Schema, node: MdastNode): NodeType | MarkType | undefined {
  return [...Object.values(schema.nodes), ...Object.values(schema.marks)].find((candidate) =>
    (candidate.spec as ParseRule).parseMarkdown?.match(node)
  );
}

/**
 * Whether Milkdown can build the typed block `name` around `children`. Milkdown builds a node
 * with `NodeType.createAndFill`, and a null there is the `createNodeInParserFail` it logs while
 * it drops the block with all its text. Children that cannot stand in leave the block as it was.
 */
function fitsContentRule(schema: Schema, name: string, children: MdastNode[]): boolean {
  const type = schema.nodes[name];
  if (type === undefined) return true;
  const content = placeholders(schema, children);
  return content === undefined || type.createAndFill(defaultAttrs(type), content) !== null;
}

/**
 * Where `node` ends in the source. A node a remark plugin made without a position, such as a
 * block-level mark span, ends where its last child does.
 */
function sourceEnd(node: MdastNode): number | undefined {
  const end = node.position?.end?.offset;
  if (end !== undefined) return end;
  const last = node.children?.at(-1);
  return last === undefined ? undefined : sourceEnd(last);
}

/** Where the container directive `node` starts and ends in the source. */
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

/** The container directive `node`'s opening line as written in `source`, from its first colon,
 *  where micromark starts the directive past any indentation, to the line's "\r" or "\n", as
 *  micromark ends lines, or to the end of the source. */
export function openingLineOf(node: MdastNode, source: string): string {
  const { start } = directiveSpan(node);
  let end = start;
  while (end < source.length && source[end] !== "\n" && source[end] !== "\r") end++;
  return source.slice(start, end);
}

/**
 * The colon run of the container directive `node`'s closing fence in `source`, or undefined where
 * the source leaves the directive unclosed; `opening` is the directive's opening line
 * (`openingLineOf`). Lines end at a "\r" or a "\n", as micromark ends them. The closing fence is
 * the directive's last source line when that line holds only container prefixes and a colon run
 * at least as long as the opening one, and only counts when it lies past the end of the last kept
 * child: an unclosed directive ends where its content ends, and that content may itself end in a
 * nested directive's own closing fence. A drawn directive shows its fence by this rule
 * (`drawDirective`), and the strict reader refuses a typed block standing directly in the
 * document that it finds unclosed (./strict-typed-refusals.ts).
 */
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

/**
 * A directive drawn as its source: the opening fence line, its content (label paragraph dropped,
 * since the opening line already shows the label) and, when the source closes it, the closing
 * fence (`closingFenceOf`).
 */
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
 * A container directive, its content first: a nested directive drawn as text may leave content
 * this block's rule refuses, so the block is kept typed only when `accepts` takes it and its
 * processed content fits, and drawn otherwise. Its content is decided as standing in it, so a
 * block whose type names this one as a parent stays typed there.
 */
function decideDirective(node: MdastNode, decision: TypedBlockDecision): MdastNode[] {
  const children = decideTypedBlocks(node.children ?? [], decision, node.name);
  if (decision.accepts(node) && fitsContentRule(decision.schema, node.name ?? "", children)) {
    return [{ ...node, children }];
  }
  return drawDirective(node, children, decision.source);
}

/**
 * `nodes` with each container directive, at any depth, decided innermost first: kept a typed
 * block when `accepts` takes it and its processed content fits its ProseMirror content rule, or
 * drawn in place as its literal fence lines around its formatted content, so a drawn block's
 * lines are checked against its parent's rule in turn. `holder` is the directive block the nodes
 * stand in, directly or through a mark node, whose children Milkdown runs into the block around
 * it, and undefined for the document and for any other block; the decision places blocks by it
 * (`placedIn`). The parse's nodes are left as they are, so a directive drawn later reads its own
 * children rather than the paragraphs drawn in their place.
 */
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

/**
 * `nodes`, standing in a directive block named `holder` (undefined for anything else), each typed
 * block among them that may not stand there (`standsIn`) drawn as text, where the decision places
 * blocks (`placement`). Milkdown can build such a block nowhere else: at the document's top the
 * parse refuses the whole body, and in a quote, a list item or a footnote it drops the block that
 * holds it with every word in it. A block drawn so leaves the blocks it held to stand where it
 * stood, so they are placed again there.
 */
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

/** The parse step that decides each container directive (`decideTypedBlocks`), `accepts` being
 *  the block schema's take on one; with a `placement` schema, a typed block whose type names its
 *  parents stays typed only in a block of one of them (`placedIn`). */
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

/**
 * The headless engine's default-mode content-rule step, run after `remarkTypedBlocks` (which has
 * already thrown for every directive the block schema refuses) and after the mark plugins, so a
 * block-level mark span is a mark node by the time its blocks are checked. Milkdown drops a
 * typed block whose content breaks its content rule, silently and with all its text; checked
 * against the ProseMirror `schema` the parse builds with, such a block is drawn instead as its
 * literal fence lines around its formatted content, so every word of it stays in the document.
 */
export function remarkUnfitTypedBlocks(schema: Schema) {
  return remarkDecideTypedBlocks(schema, () => true);
}
