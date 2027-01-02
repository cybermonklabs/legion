import { unsupportedDirectiveReason } from "./block-schema.js";
import { maxDirectiveNesting } from "./directive-container.js";
import { firstRefusedParagraphLine, TYPED_BLOCK_OPENING } from "./paragraph-lines.js";
import {
  closingFenceOf,
  type MdastNode,
  markdownSource,
  openingLineOf,
} from "./typed-block-drawing.js";

const TYPED_DEFINITION_IN_ITEM =
  "a footnote definition inside a typed block with a list item around it, whose spacing the browser editor reads otherwise";

const TYPED_DEFINITION_HOLDING_BLOCK =
  "a footnote definition inside a typed block holding a block other than a paragraph: the browser editor reads a list there with other spacing, and the definition's other blocks are refused with it until they are shown to read alike";

interface UnclosedTypedBlock {
  readonly index: number;
  readonly reason: string;
}

export function unclosedTypedBlock(
  tree: MdastNode,
  file: { toString(): string }
): UnclosedTypedBlock | undefined {
  let source: string | undefined;
  for (const [index, child] of (tree.children ?? []).entries()) {
    if (child.type !== "containerDirective") continue;
    source ??= markdownSource(file);
    const opening = openingLineOf(child, source);
    if (TYPED_BLOCK_OPENING.test(opening) && closingFenceOf(child, source, opening) === undefined) {
      const name = JSON.stringify(child.name ?? "");
      return { index, reason: `typed block ${name} is unclosed at document level` };
    }
  }
  return undefined;
}

export function typedDefinitionRefusal(definition: MdastNode, inItem: boolean): string | undefined {
  if (inItem) return TYPED_DEFINITION_IN_ITEM;
  return definition.children?.some((child) => child.type !== "paragraph")
    ? TYPED_DEFINITION_HOLDING_BLOCK
    : undefined;
}

interface RefusedTypedDefinition {
  readonly reason: string;
  readonly path: readonly number[];
}

export function firstRefusedTypedDefinition(tree: MdastNode): RefusedTypedDefinition | undefined {
  const path: number[] = [];
  const visit = (node: MdastNode, typed: boolean, inItem: boolean): string | undefined => {
    if (typed && node.type === "footnoteDefinition") {
      const refusal = typedDefinitionRefusal(node, inItem);
      if (refusal !== undefined) return refusal;
    }
    const innerTyped = typed || node.type === "containerDirective";
    const innerItem = inItem || node.type === "listItem";
    for (const [index, child] of (node.children ?? []).entries()) {
      path.push(index);
      const refusal = visit(child, innerTyped, innerItem);
      if (refusal !== undefined) return refusal;
      path.pop();
    }
    return undefined;
  };
  const reason = visit(tree, false, false);
  return reason === undefined ? undefined : { reason, path };
}

export function treeBefore(tree: MdastNode, path: readonly number[]): MdastNode {
  const cut = (node: MdastNode, depth: number): MdastNode => {
    const children = node.children ?? [];
    const index = path[depth];
    const kept = children.slice(0, index);
    if (depth + 1 < path.length) kept.push(cut(children[index], depth + 1));
    return { ...node, children: kept };
  };
  return cut(tree, 0);
}

const TYPED_NESTING_BOUND = unsupportedDirectiveReason(":::name{}", maxDirectiveNesting);

export function typedNestingBoundRefusal(
  tree: MdastNode,
  file: { toString(): string }
): string | undefined {
  return firstRefusedParagraphLine(
    tree,
    markdownSource(file),
    unsupportedDirectiveReason,
    (reason) => reason === TYPED_NESTING_BOUND
  );
}
