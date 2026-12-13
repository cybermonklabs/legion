/**
 * The refusals of the document service's typed-block write rules
 * (packages/envoy/internal/dispatch/pmdoc/refusals.go) that the strict reader mirrors, so that the
 * editor refuses before a save what the service refuses on it, and the place of the service's
 * typed nesting bound among them.
 *
 * A typed block standing directly in the document that its source leaves unclosed
 * (`typedDirectiveRefusal`): micromark ends such a block at the end of the document
 * (./directive-container.ts), where the service refuses it whatever it holds. Go makes a typed
 * block only of an opening line its block parser reads as one (`TYPED_BLOCK_OPENING`), so a
 * container written without braces, a bare `:::name`, is no typed block to it, and Go refuses that
 * line as a malformed directive before any check of its closing: such a container keeps the answer
 * it had. A typed block left unclosed inside a list item, a quote or another typed block ends with
 * what holds it, and every closed typed block reads as it did.
 *
 * A footnote definition inside a typed block (`typedDefinitionRefusal`): the service refuses such
 * a definition where a list item stands around it, inside the typed block or outside it, and
 * otherwise where it holds a block other than a paragraph: a list, a quote, a code block, a table,
 * a typed block or any other. A definition holding paragraphs alone, with no list item around it,
 * and every definition outside a typed block, read as they did.
 *
 * Go names the first refusal it meets in document order, a node before its children. So a
 * document whose first refusal is such a definition is refused with the definition's reason: the
 * strict reader judges the other refusals only over what comes before it (`treeBefore`), the
 * typed blocks around it and the blocks before it, never over what it holds or what follows it.
 *
 * Go refuses a typed block's opening inside `maxDirectiveNesting` typed blocks
 * (./directive-container.ts) before all of these, wherever that opening stands: it refuses the
 * opening while goldmark parses (`nestingGuard` and `nestingRefusal` in
 * packages/envoy/internal/dispatch/pmdoc/nesting.go), before it walks the tree for any refusal of
 * refusals.go. The strict reader's paragraph-line pass judges only what comes before an unclosed
 * typed block or a refused definition, so where either stands the strict reader first searches
 * the whole document for a paragraph line that pass refuses for the bound
 * (`typedNestingBoundRefusal`) and gives that refusal before any other. The search finds only a
 * three-colon opening read as a paragraph line. An opening of four or more colons gets the pass's
 * malformed-directive reason, so the search passes over it; an opening that micromark reads as a
 * setext heading, with a `---` line under it, is no paragraph, so the search never reads it. With
 * either of those openings and an unclosed typed block or a refused definition, the strict reader
 * can give that block's or that definition's refusal where Go gives the bound's. The search leaves
 * both cases so because the two readers read those lines differently even in a document that
 * holds neither an unclosed typed block nor a refused definition.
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
 * The first footnote definition of `tree`, in document order, that stands inside a typed block (a
 * container directive) and that a list item stands around or that holds a block other than a
 * paragraph, with Go's reason for it, or undefined where the service refuses none. The strict
 * reader looks for it before the content-rule step draws any typed block as its lines, so a
 * definition is judged inside the typed block it was written in, as Go judges the tree goldmark
 * read.
 */
export function firstRefusedTypedDefinition(tree: MdastNode): RefusedTypedDefinition | undefined {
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
  return firstRefusedParagraphLine(
    tree,
    markdownSource(file),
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
