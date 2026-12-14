/**
 * Typed-block refusals shared by the strict reader and the document service's engine read
 * (./server-checks.ts). The service must reject invalid content before a typed-block drawing
 * replaces it with display text.
 *
 * A typed block left unclosed at document level is refused (`unclosedTypedBlock`), even though
 * the directive tokenizer can end it at the document's end. Only `TYPED_BLOCK_OPENING` counts
 * as a typed opener here. A bare `:::name` receives the malformed-directive refusal instead.
 *
 * A footnote definition inside a typed block is refused when a list item surrounds it, or
 * when it holds anything other than paragraphs (`firstRefusedTypedDefinition`).
 *
 * The nesting-bound check precedes the other refusals (`typedNestingBoundRefusal`). The
 * paragraph-line pass searches for its own bound reason, skipping other refused lines.
 * Four-colon openings receive the malformed-directive reason in that pass, and setext headings
 * are not paragraphs, so neither is selected by this search.
 *
 * Other refusals follow document order, a node before its children. `treeBefore` excludes a
 * refused definition and everything after it, so an earlier refusal wins without inspecting
 * the definition's content.
 */

import { unsupportedDirectiveReason } from "./block-schema.js";
import { maxDirectiveNesting } from "./directive-container.js";
import { firstRefusedParagraphLine, TYPED_BLOCK_OPENING } from "./paragraph-lines.js";
import {
  closingFenceOf,
  type MdastNode,
  markdownSource,
  openingLineOf,
} from "./typed-block-drawing.js";

/** Go's reason for a definition a list item stands around (`typedDefinitionInItem`). */
const TYPED_DEFINITION_IN_ITEM =
  "a footnote definition inside a typed block with a list item around it, whose spacing the browser editor reads otherwise";

/** Go's reason for a definition holding a block other than a paragraph
 *  (`typedDefinitionHoldingBlock`). */
const TYPED_DEFINITION_HOLDING_BLOCK =
  "a footnote definition inside a typed block holding a block other than a paragraph: the browser editor reads a list there with other spacing, and the definition's other blocks are refused with it until they are shown to read alike";

/** A typed block standing directly in the document that its source leaves unclosed. */
interface UnclosedTypedBlock {
  /** Its index among the children of the document's root. */
  readonly index: number;
  /** Go's reason for it. */
  readonly reason: string;
}

/**
 * The first child of `tree`, the document's root, that is a typed block with no closing line in
 * the parsed `file`, and Go's reason for it, or undefined where every typed block standing
 * directly in the document closes. A typed block here is a container directive whose opening
 * line, as written, is one Go reads as a typed block's (`TYPED_BLOCK_OPENING`). Whether it closes
 * is decided by `closingFenceOf`, the rule by which a drawn typed block shows its closing line. Go
 * checks this first of a typed block's refusals, and its `%q` of a typed block's name, which holds
 * only letters, digits, `_` and `-`, is the name's JSON string.
 */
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

/** Why the service refuses `definition`, which stands inside a typed block, as Go checks it: a list
 *  item around it first, then its children. */
function refusalOf(definition: MdastNode, inItem: boolean): string | undefined {
  if (inItem) return TYPED_DEFINITION_IN_ITEM;
  return definition.children?.some((child) => child.type !== "paragraph")
    ? TYPED_DEFINITION_HOLDING_BLOCK
    : undefined;
}

/** The first footnote definition the service refuses, as `firstRefusedTypedDefinition` finds it. */
interface RefusedTypedDefinition {
  /** Go's reason for it. */
  readonly reason: string;
  /** Where it stands: the index of each node on the way down to it, from a child of the tree's
   *  root to the definition itself, among the children of the node above that node. */
  readonly path: readonly number[];
}

/**
 * A definition must be checked inside its enclosing typed block before the content-rule step
 * can replace that block with its source lines for display. The walk keeps its ancestor state
 * and visits children in document order, so the first refusal has the same order as the tree.
 * `tree` is the tree remark parsed from `markdown`.
 */
export function firstRefusedTypedDefinition(
  tree: MdastNode,
  markdown: string
): RefusedTypedDefinition | undefined {
  // A definition is refused only inside a container directive, whose node only the directive
  // tokenizer's `:::` fence makes, so markdown with no `:` holds none.
  if (!markdown.includes(":")) return undefined;
  const path: number[] = [];
  const visit = (node: MdastNode, typed: boolean, inItem: boolean): string | undefined => {
    if (typed && node.type === "footnoteDefinition") {
      const refusal = refusalOf(node, inItem);
      if (refusal !== undefined) return refusal;
    }
    const innerTyped = typed || node.type === "containerDirective";
    const innerItem = inItem || node.type === "listItem";
    for (const [index, child] of (node.children ?? []).entries()) {
      path.push(index);
      const refusal = visit(child, innerTyped, innerItem);
      // Once a definition is refused nothing pops `path`, which then leads to that definition.
      if (refusal !== undefined) return refusal;
      path.pop();
    }
    return undefined;
  };
  const reason = visit(tree, false, false);
  return reason === undefined ? undefined : { reason, path };
}

/**
 * A copy of `tree` holding only what comes before the node at `path` (a path as
 * `firstRefusedTypedDefinition` gives it) in document order: each node above that node, holding
 * the children before the one the path goes through and that one cut the same way, and nothing of
 * the node itself or of what follows it. Go names the first refusal it meets in document order, a
 * node before its children, so before the strict reader gives a refused definition's reason it
 * judges the other refusals over this copy: those of the typed blocks around the definition and of
 * every block before it, and none of what the definition holds or what follows it. The tree is cut
 * by each node's place among its parent's children, as micromark orders them, so a node a remark
 * plugin made without a source position is cut where it stands.
 */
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

/** The paragraph-line pass's reason for a typed block's opening inside `maxDirectiveNesting` typed
 *  blocks, in `unsupportedDirectiveReason`'s own words, as it gives them for an opening at the
 *  bound. */
const TYPED_NESTING_BOUND = unsupportedDirectiveReason(":::name{}", maxDirectiveNesting);

/**
 * The strict reader's refusal of the first paragraph line of `tree`, parsed from `file`, in
 * document order, that its paragraph-line pass refuses for the typed nesting bound
 * (`TYPED_NESTING_BOUND`), as that pass's message (`line <n>: ` then the reason), or undefined
 * where the pass refuses no line for the bound. Go refuses an opening past the bound while it
 * parses, before it walks the tree for any other refusal, so the strict reader gives this refusal
 * before the refusal of an unclosed typed block or of a footnote definition, whatever stands
 * before the opening.
 *
 * It finds only a three-colon opening read as a paragraph line. It passes over an opening of four
 * or more colons, which the pass refuses as a malformed directive, and never reads an opening that
 * micromark reads as a setext heading, with a `---` line under it, which is no paragraph. Go
 * refuses both for the bound, so in a document that also holds an unclosed typed block or a
 * refused definition the strict reader can give that block's or that definition's refusal where Go
 * gives the bound's; the module's doc says why both cases are left so.
 *
 * It reads the tree through `firstRefusedParagraphLine` of ./paragraph-lines.ts, as
 * `rejectUnsupportedDirectiveSyntax` in ./block-schema.ts does, with the same line reason
 * (`unsupportedDirectiveReason`), and takes the bound's refusal alone: the walk goes on past a line
 * Go refuses for another reason (a typed block's opening that continues the paragraph, a leaf or a
 * malformed directive) to an opening past the bound on a later line of the same paragraph, since
 * Go refuses that opening while it parses, before it judges any line for another reason. The
 * walk's reader asks the line reason at the paragraph's count of typed blocks, and at none for the
 * browser's reading, so a paragraph inside fewer than `maxDirectiveNesting` typed blocks yields no
 * refusal for the bound.
 */
export function typedNestingBoundRefusal(
  tree: MdastNode,
  file: { toString(): string }
): string | undefined {
  const source = markdownSource(file);
  // The bound is a reason of unsupportedDirectiveReason, which refuses only a line that opens with
  // `:`, so markdown with no `:` holds no opening past it.
  if (!source.includes(":")) return undefined;
  return firstRefusedParagraphLine(
    tree,
    source,
    unsupportedDirectiveReason,
    (reason) => reason === TYPED_NESTING_BOUND
  );
}

/** Whether `message`, a strict read's refusal, is the refusal of a typed block's opening past the
 *  typed nesting bound (`typedNestingBoundRefusal`), which the service gives while it parses. */
export function refusesTypedNesting(message: string): boolean {
  const reason = /^line \d+: (.*)$/s.exec(message)?.[1];
  return reason === TYPED_NESTING_BOUND;
}
