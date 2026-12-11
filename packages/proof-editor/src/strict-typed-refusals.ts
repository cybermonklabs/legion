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
 * refusals.go. The strict reader finds such an opening in its paragraph-line pass, which judges
 * only what comes before an unclosed typed block or a refused definition, so where either stands
 * it first looks for one in the whole document (`typedNestingBoundRefusal`) and gives its refusal
 * before any other.
 */

import { unsupportedDirectiveReason } from "./block-schema.js";
import { maxDirectiveNesting } from "./directive-container.js";
import { lineFeedText, lineNumber } from "./line-feeds.js";
import { paragraphLineReader, TYPED_BLOCK_OPENING } from "./paragraph-lines.js";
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

/** `unsupportedDirectiveReason`'s refusal of `line` inside `directives` typed blocks where it is
 *  the typed nesting bound's (`TYPED_NESTING_BOUND`), and undefined for every other line. */
function nestingBoundReason(line: string, directives: number): string | undefined {
  const reason = unsupportedDirectiveReason(line, directives);
  return reason === TYPED_NESTING_BOUND ? reason : undefined;
}

/** A node of the tree as the paragraph-line pass walks it. */
interface WalkedNode {
  readonly type: string;
  readonly children?: readonly WalkedNode[];
  /** A list item's task state: a boolean where it holds a checkbox
   *  (mdast-util-gfm-task-list-item). */
  readonly checked?: boolean | null;
  readonly position?: {
    readonly start?: { readonly offset?: number };
    readonly end?: { readonly offset?: number };
  };
}

/**
 * The strict reader's refusal of the first typed block's opening, in document order, that stands
 * inside `maxDirectiveNesting` typed blocks anywhere in `tree`, parsed from `file`, as the message
 * its paragraph-line pass throws for it (`line <n>: ` then the reason), or undefined where none
 * stands. Go refuses such an opening while it parses, before it walks the tree for any other
 * refusal, so the strict reader gives this refusal before the refusal of an unclosed typed block
 * or of a footnote definition, whatever stands before the opening.
 *
 * It walks the tree as `rejectUnsupportedDirectiveSyntax` in ./block-schema.ts walks it: the
 * nodes around each paragraph, the root among them, the container directives around it, and a
 * task item's first paragraph as the one that opens with a checkbox. It judges a paragraph with
 * the same reader (`paragraphLineReader`), whose line reason here answers the bound's refusal
 * alone. That reader asks the line reason at the paragraph's count of typed blocks, and at none
 * for the browser's reading, so a paragraph inside fewer typed blocks holds no such refusal and
 * is not read. Its reading of a typed block's opening that continues a paragraph asks no line
 * reason, and it gives a paragraph's first refused line alone, so a paragraph whose first refused
 * line has another reason holds no refusal of the bound here, as the paragraph-line pass meets
 * none in it.
 */
export function typedNestingBoundRefusal(
  tree: WalkedNode,
  file: { toString(): string }
): string | undefined {
  const source = lineFeedText(markdownSource(file));
  const paragraphLineRefusal = paragraphLineReader(source, nestingBoundReason);
  const ancestors: WalkedNode[] = [];
  const visit = (
    node: WalkedNode,
    directives: number,
    opensWithCheckbox: boolean
  ): string | undefined => {
    const start = node.position?.start?.offset;
    const end = node.position?.end?.offset;
    if (
      node.type === "paragraph" &&
      directives >= maxDirectiveNesting &&
      start !== undefined &&
      end !== undefined
    ) {
      const refusal = paragraphLineRefusal({
        start,
        end,
        ancestors,
        opensWithCheckbox,
        directives,
      });
      if (refusal !== undefined && refusal.reason === TYPED_NESTING_BOUND) {
        return `line ${lineNumber(source.text, refusal.offset)}: ${refusal.reason}`;
      }
    }
    const inner = node.type === "containerDirective" ? directives + 1 : directives;
    // A task item's first paragraph holds its checkbox (mdast-util-gfm-task-list-item).
    const checkboxParagraph =
      typeof node.checked === "boolean"
        ? node.children?.find((child) => child.type === "paragraph")
        : undefined;
    ancestors.push(node);
    for (const child of node.children ?? []) {
      const refusal = visit(child, inner, child === checkboxParagraph);
      // Once an opening is refused nothing pops `ancestors`, which nothing reads again.
      if (refusal !== undefined) return refusal;
    }
    ancestors.pop();
    return undefined;
  };
  return visit(tree, 0, false);
}
