/**
 * The refusals of the document service's typed-block write rules
 * (packages/envoy/internal/dispatch/pmdoc/refusals.go) that the strict reader mirrors, so that the
 * editor refuses before a save what the service refuses on it.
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
 */

import { TYPED_BLOCK_OPENING } from "./paragraph-lines.js";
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

/**
 * Throws Go's reason for the first footnote definition of `tree`, in document order, that stands
 * inside a typed block (a container directive) and that a list item stands around or that holds a
 * block other than a paragraph. The strict reader runs it after `remarkTypedBlocks`, whose
 * refusals come first, and before the content-rule step draws any typed block as its lines, so a
 * definition is judged inside the typed block it was written in, as Go judges the tree goldmark
 * read.
 */
export function refuseTypedFootnoteDefinitions(tree: MdastNode): void {
  const visit = (node: MdastNode, typed: boolean, inItem: boolean): void => {
    if (typed && node.type === "footnoteDefinition") {
      const refusal = refusalOf(node, inItem);
      if (refusal !== undefined) throw new Error(refusal);
    }
    const innerTyped = typed || node.type === "containerDirective";
    const innerItem = inItem || node.type === "listItem";
    for (const child of node.children ?? []) visit(child, innerTyped, innerItem);
  };
  visit(tree, false, false);
}
