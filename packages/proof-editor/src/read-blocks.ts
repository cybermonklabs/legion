import type { NodeType, Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { NodeSchema, RemarkParser } from "@milkdown/transformer";
import { blockIdOf } from "./editor/schema/block-ids.js";
import type { MarkdownParsedSpec } from "./proof-schema.js";
import type { MdastNode } from "./typed-block-drawing.js";

type ReaderState = Parameters<NodeSchema["parseMarkdown"]["runner"]>[0];

interface OpenedBlock {
  readonly type: string;
  readonly node: MdastNode;
  readonly blocks: OpenedBlock[];
}

export interface ReadBlock {
  readonly path: string;
  readonly type: string;
  readonly id: string | null;
  readonly node?: MdastNode;
}

export class BlockRecord {
  #top: OpenedBlock[] = [];
  #within: OpenedBlock[] = [];
  #records = false;
  readonly #inspect: (tree: MdastNode) => void;
  #given: MdastNode | undefined;
  #remark: RemarkParser | undefined;

  constructor(inspect: (tree: MdastNode) => void) {
    this.#inspect = inspect;
  }

  readonly wrapSpec = <Spec extends MarkdownParsedSpec>(spec: Spec): Spec => {
    const read = (spec as Partial<NodeSchema>).parseMarkdown;
    if (read === undefined) return spec;
    const runner: typeof read.runner = (state, node, type) => {
      if (!this.#records || !type.isBlock || node.type === "root") {
        read.runner(state, node, type);
        return;
      }
      const above = this.#within;
      read.runner(this.#recording(state, node as MdastNode), node, type);
      this.#within = above;
    };
    return { ...spec, parseMarkdown: { ...read, runner } };
  };

  readonly wrapRemark = (remark: RemarkParser): RemarkParser => {
    this.#remark = remark;
    const parse = (markdown: string) => {
      this.#records = true;
      this.#top = [];
      this.#within = this.#top;
      if (this.#given !== undefined) return this.#given;
      const tree = remark.parse(markdown) as MdastNode;
      this.#inspect(tree);
      return tree;
    };
    const runSync = (...args: Parameters<RemarkParser["runSync"]>) => remark.runSync(...args);
    return { parse, runSync } as unknown as RemarkParser;
  };

  readonly withoutRecord = (remark: RemarkParser): RemarkParser => {
    const parse = (markdown: string) => {
      this.#records = false;
      return remark.parse(markdown);
    };
    const runSync = (...args: Parameters<RemarkParser["runSync"]>) => remark.runSync(...args);
    return { parse, runSync } as unknown as RemarkParser;
  };

  treeOf(markdown: string): MdastNode {
    return (this.#remark as RemarkParser).parse(markdown) as MdastNode;
  }

  insteadOfTheText<Result>(tree: MdastNode, read: () => Result): Result {
    this.#given = tree;
    try {
      return read();
    } finally {
      this.#given = undefined;
    }
  }

  #recording(state: ReaderState, node: MdastNode): ReaderState {
    const add = (type: NodeType): void => {
      const opened = { type: type.name, node, blocks: [] };
      this.#within.push(opened);
      this.#within = opened.blocks;
    };
    return Object.create(state, {
      openNode: {
        value: (...args: Parameters<ReaderState["openNode"]>) => {
          add(args[0]);
          return state.openNode(...args);
        },
      },
      addNode: {
        value: (...args: Parameters<ReaderState["addNode"]>) => {
          add(args[0]);
          return state.addNode(...args);
        },
      },
    });
  }

  blocksOf(tops: readonly ProseMirrorNode[], skipped = 0): ReadBlock[] {
    const blocks: ReadBlock[] = [];
    const walk = (children: readonly ProseMirrorNode[], opened: OpenedBlock[], above: string) => {
      let next = 0;
      for (const [index, child] of children.entries()) {
        if (child.isInline) continue;
        const own = opened[next]?.type === child.type.name ? opened[next++] : undefined;
        const path = `${above}${index}`;
        blocks.push({ path, type: child.type.name, id: blockIdOf(child), node: own?.node });
        walk(child.children, own?.blocks ?? [], `${path}.`);
      }
    };
    walk(tops, this.#top.slice(skipped), "");
    return blocks;
  }
}
