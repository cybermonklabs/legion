import type { SourceBlock } from "@legion/contracts/dispatch-editor-text";
import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { Run } from "./run.js";

const CLOSING_FENCE = /^:{3,}$/;

interface WrittenBlock {
  readonly entry: SourceBlock;
  readonly inside: WrittenBlock[];
}

interface PutTogether {
  readonly blocks: readonly ProseMirrorNode[];
  readonly broken: ReadonlyMap<ProseMirrorNode, readonly SourceBlock[]>;
}

function treeOf(source: readonly SourceBlock[]): readonly WrittenBlock[] {
  const tops: WrittenBlock[] = [];
  const held = new Map<string, WrittenBlock>();
  for (const entry of source) {
    const block = { entry, inside: [] };
    held.set(entry.path, block);
    const holder = held.get(entry.path.replace(/\.?[0-9]+$/, ""));
    (holder?.inside ?? tops).push(block);
  }
  return tops;
}

export function putTogether(
  run: Run,
  nodes: readonly ProseMirrorNode[],
  source: readonly SourceBlock[]
): PutTogether {
  const broken = new Map<ProseMirrorNode, readonly SourceBlock[]>();
  const typedBlock = (opening: string, closing: string) => {
    const markdown = `${opening}\nx\n${closing}`;
    return run.text.readPieces([{ markdown, place: "inside", source: "sent" }])[0].blocks[0];
  };
  const together = (
    drawn: readonly ProseMirrorNode[],
    written: readonly WrittenBlock[]
  ): readonly ProseMirrorNode[] => {
    let at = 0;
    const taken = ({ entry, inside }: WrittenBlock): ProseMirrorNode => {
      const node = drawn[at++];
      if (entry.attributes === undefined || node.type.name === entry.type) {
        const keeps = node.isTextblock || node.isLeaf || node.type.name === "table";
        return keeps ? node : node.copy(Fragment.fromArray([...together(node.children, inside)]));
      }
      const children = inside.map(taken);
      const opening = node.textContent;
      const isClosed = CLOSING_FENCE.test(drawn[at]?.textContent ?? "");
      const closing = isClosed ? drawn[at++].textContent : opening.replace(/[^:].*/s, "");
      const block = typedBlock(opening, closing);
      const whole = block.copy(Fragment.fromArray(children));
      broken.set(
        whole,
        inside.map((child) => child.entry)
      );
      return whole;
    };
    return written.map(taken);
  };
  return { blocks: together(nodes, treeOf(source)), broken };
}
