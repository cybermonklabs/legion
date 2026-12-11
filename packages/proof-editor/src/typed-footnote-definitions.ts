/**
 * The document service's refusal of a footnote definition inside a typed block
 * (`typedDefinitionRefusal` in packages/envoy/internal/dispatch/pmdoc/refusals.go), which the
 * strict reader gives too, so that the editor refuses before a save what the service refuses on
 * it. The service refuses such a definition where a list item stands around it, inside the typed
 * block or outside it, and otherwise where it holds a block other than a paragraph: a list, a
 * quote, a code block, a table, a typed block or any other. A definition holding paragraphs alone,
 * with no list item around it, and every definition outside a typed block, read as they did.
 */

import type { MdastNode } from "./typed-block-drawing.js";

/** Go's reason for a definition a list item stands around (`typedDefinitionInItem`). */
const TYPED_DEFINITION_IN_ITEM =
  "a footnote definition inside a typed block with a list item around it, whose spacing the browser editor reads otherwise";

/** Go's reason for a definition holding a block other than a paragraph
 *  (`typedDefinitionHoldingBlock`). */
const TYPED_DEFINITION_HOLDING_BLOCK =
  "a footnote definition inside a typed block holding a block other than a paragraph: the browser editor reads a list there with other spacing, and the definition's other blocks are refused with it until they are shown to read alike";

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
