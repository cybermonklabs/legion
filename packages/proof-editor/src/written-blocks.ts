import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { NodeSchema } from "@milkdown/transformer";
import type { Handle } from "mdast-util-to-markdown";
import { isIdentifiedBlock } from "./editor/schema/block-ids.js";
import type { MarkdownParsedSpec } from "./proof-schema.js";

type WriterState = Parameters<NodeSchema["toMarkdown"]["runner"]>[0];
type Props = Parameters<WriterState["openNode"]>[2];

const BLOCK = Symbol("block");

const LINE_END = /\r?\n|\r/g;

const WITHOUT_A_PLACE = new Set([
  "list_item",
  "table_header_row",
  "table_row",
  "table_header",
  "table_cell",
]);

interface TracedBlock {
  readonly block: ProseMirrorNode;
  readonly atTop: boolean;
  readonly line: number;
  readonly column: number;
  written: string;
}

export interface WrittenBlock {
  readonly block: ProseMirrorNode;
  readonly atTop: boolean;
  readonly from: number;
  readonly to: number;
}

function namingBlock(state: WriterState, block: ProseMirrorNode): WriterState {
  let named = false;
  const withBlock = (props: Props): Props => {
    if (named) return props;
    named = true;
    return Object.assign({}, props, { [BLOCK]: block });
  };
  return Object.create(state, {
    openNode: {
      value: (type: string, value?: string, props?: Props) =>
        state.openNode(type, value, withBlock(props)),
    },
    addNode: {
      value: (
        type: string,
        children?: Parameters<WriterState["addNode"]>[1],
        value?: string,
        props?: Props
      ) => state.addNode(type, children, value, withBlock(props)),
    },
  });
}

export function withNamedBlocks<Spec extends MarkdownParsedSpec>(spec: Spec): Spec {
  const write = (spec as Partial<NodeSchema>).toMarkdown;
  if (write === undefined) return spec;
  const runner: typeof write.runner = (state, node, ...rest) =>
    write.runner(
      isIdentifiedBlock(node) && !WITHOUT_A_PLACE.has(node.type.name)
        ? namingBlock(state, node)
        : state,
      node,
      ...rest
    );
  return { ...spec, toMarkdown: { ...write, runner } };
}

export class BlockTrace {
  #traced: TracedBlock[] = [];

  root(write: Handle): Handle {
    return (node, parent, state, info) => {
      this.#traced = [];
      const { handle } = state;
      const seen = new Set<unknown>();
      const traced: Handle = (child, within, at, where) => {
        const block = child[BLOCK] as ProseMirrorNode | undefined;
        const placed = within !== undefined && (within.type as string) !== "tableCell";
        if (block === undefined || !placed || seen.has(child)) {
          return handle(child, within, at, where);
        }
        seen.add(child);
        const { line, column } = where.now;
        const entry = { block, atTop: within.type === "root", line, column, written: "" };
        this.#traced.push(entry);
        entry.written = handle(child, within, at, where);
        return entry.written;
      };
      state.handle = Object.assign(traced, handle);
      try {
        return write(node, parent, state, info);
      } finally {
        state.handle = handle;
      }
    };
  }

  topLines(): number[] {
    return this.#traced.filter(({ atTop }) => atTop).map(({ line }) => line - 1);
  }

  blocksIn(markdown: string): WrittenBlock[] {
    const starts = [0];
    const ends: number[] = [];
    for (const end of markdown.matchAll(LINE_END)) {
      ends.push(end.index);
      starts.push(end.index + end[0].length);
    }
    ends.push(markdown.length);
    return this.#traced.map(({ block, atTop, line, column, written }) => {
      const start = starts[line - 1];
      const text = markdown.slice(start, ends[line - 1]);
      const lines = written.split(LINE_END);
      const placed = text.indexOf(lines[0], Math.min(column - 1, text.length));
      const from = start + (placed < 0 ? Math.min(column - 1, text.length) : placed);
      const to = written === "" ? from : ends[line + lines.length - 2];
      return { block, atTop, from, to };
    });
  }
}
