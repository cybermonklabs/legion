/**
 * Keeps the annotation handlers' wrappers and non-code bytes, but writes their code descendants
 * through remark's standard handler. The legacy inline renderers emit an html node verbatim, so
 * a temporary html leaf can carry that handler's output without adding another inline renderer.
 */

import {
  type MdastNode,
  type ProofMarkNode,
  proofMarkHandler,
} from "proof-sdk-upstream/src/formats/remark-proof-marks";
import type { Options } from "remark-stringify";
import { dispatchMarkHandler } from "./dispatch-marks";

type Handler = NonNullable<NonNullable<Options["handlers"]>["inlineCode"]>;
type State = Parameters<Handler>[2];
type Info = Parameters<Handler>[3];

function withSerializedCode(node: MdastNode, state: State, info: Info): MdastNode {
  if (node.children === undefined) return node;
  let children: MdastNode[] | undefined;
  for (const [index, child] of node.children.entries()) {
    const written =
      child.type === "inlineCode"
        ? { type: "html", value: state.handle(child as never, node as never, state, info) }
        : withSerializedCode(child, state, info);
    if (written !== child) children ??= node.children.slice(0, index);
    children?.push(written);
  }
  return children === undefined ? node : { ...node, children };
}

// Each invocation owns its substitutions. The outer phrasing writer can render again with new
// code-span markers when the document holds its first markers, so the input tree must stay intact.
const proofMark: Handler = (node, _parent, state, info) =>
  proofMarkHandler(withSerializedCode(node as MdastNode, state, info) as ProofMarkNode);
const dispatchMark: Handler = (node, _parent, state, info) =>
  dispatchMarkHandler(withSerializedCode(node as MdastNode, state, info));

export const annotationCodeSpanHandlers = { proofMark, dispatchMark };
