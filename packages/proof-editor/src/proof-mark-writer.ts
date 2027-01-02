import type { Info, State } from "mdast-util-to-markdown";
import {
  proofMarkHandler as forkProofMarkHandler,
  type MdastNode,
  type ProofMarkNode,
} from "proof-sdk-upstream/src/formats/remark-proof-marks";

const CLOSE = "</span>";

export function endsInAnEscape(written: string): boolean {
  let at = written.length;
  while (at > 0 && written.charCodeAt(at - 1) === 92) at--;
  return (written.length - at) % 2 === 1;
}

export function writeSpanMark(
  emptySpan: string,
  node: { readonly children?: readonly unknown[] },
  state: State,
  info: Info
): string {
  if (!emptySpan.endsWith(CLOSE)) {
    throw new Error(`the mark's renderer wrote ${JSON.stringify(emptySpan)}, not a span`);
  }
  const tracker = state.createTracker(info);
  const opened = tracker.move(emptySpan.slice(0, -CLOSE.length));
  let words = state.containerPhrasing(node as never, {
    ...tracker.current(),
    before: info.before,
    after: info.after,
  });
  if (endsInAnEscape(words)) words += "\\";
  return opened + tracker.move(words) + tracker.move(CLOSE);
}

export function spanMarkPeek(): string {
  return "<";
}

function withoutAsks(nodes: MdastNode[]): MdastNode[] {
  let rebuilt: MdastNode[] | undefined;
  for (let index = 0; index < nodes.length; index++) {
    const node = nodes[index];
    if (node.type === "dispatchMark") {
      rebuilt ??= nodes.slice(0, index);
      for (const word of withoutAsks(node.children ?? [])) rebuilt.push(word);
      continue;
    }
    let kept = node;
    if (node.type !== "proofMark" && node.children) {
      const children = withoutAsks(node.children);
      if (children !== node.children) {
        kept = { ...node, children };
        rebuilt ??= nodes.slice(0, index);
      }
    }
    rebuilt?.push(kept);
  }
  return rebuilt ?? nodes;
}

export function proofMarkHandler(
  node: ProofMarkNode,
  _parent: unknown,
  state: State,
  info: Info
): string {
  const emptySpan = forkProofMarkHandler.call(undefined, { ...node, children: [] });
  const children = node.children ?? [];
  const words = withoutAsks(children);
  const written = words === children ? node : { ...node, children: words };
  return writeSpanMark(emptySpan, written, state, info);
}
proofMarkHandler.peek = spanMarkPeek;
