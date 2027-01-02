import type { Node as ProseMirrorNode, Schema } from "@milkdown/prose/model";
import { ParserState, SerializerState } from "@milkdown/transformer";
import remarkParse from "remark-parse";
import type { Options as RemarkStringifyOptions } from "remark-stringify";
import remarkStringify from "remark-stringify";
import { unified } from "unified";
import { autolinkHandlers } from "./autolink-address.js";
import type { BlockSchema, HostBlockRenderer } from "./block-schema.js";
import { dispatchMarkHandler } from "./dispatch-marks.js";
import { mintBlockId, type TypedBlockIdGenerator, withBlockIds } from "./editor/schema/block-ids";
import { withoutLeafMarks } from "./editor/schema/leaf-marks";
import { withoutRefusedMarks } from "./editor/schema/refused-marks";
import { nonInterruptingSublistJoin } from "./empty-list-paragraph.js";
import { hardBreakHandlers } from "./hard-break-before-html.js";
import type { RawHtml, SoftBreaks } from "./markdown-policies.js";
import { proofMarkHandler } from "./proof-mark-writer.js";
import {
  createProofSchema,
  type MarkdownParsedSpec,
  type ProofSchemaOptions,
} from "./proof-schema.js";
import { applyParseRemarkPlugins, applySerializerRemarkPlugins } from "./remark-plugins.js";
import { remarkWithoutEmptyTexts } from "./without-empty-texts.js";

export type { RawHtml, SoftBreaks } from "./markdown-policies.js";

export interface HeadlessProofEditor {
  schema: Schema;
  parseMarkdown(markdown: string, softBreaks?: SoftBreaks, rawHtml?: RawHtml): ProseMirrorNode;
  serializeMarkdown(doc: ProseMirrorNode): string;
}

export interface HeadlessProofOptions {
  blockId?: TypedBlockIdGenerator;
  blockSchema?: BlockSchema;
  renderBlock?: HostBlockRenderer;
  readOnly?: boolean;
  writing?: (editor: RemarkStringifyOptions) => RemarkStringifyOptions;
  wrapSpec?: ProofSchemaOptions["wrapSpec"];
  placedBlocksAtTop?: boolean;
}

let markOpens = 0;

export function milkdownMarkOpens(): number {
  return markOpens;
}

const markCountingStates = new WeakSet<object>();

function countMarkOpens(state: unknown): void {
  if (typeof state !== "object" || state === null || markCountingStates.has(state)) return;
  markCountingStates.add(state);
  const parserState = state as { openMark: (...args: unknown[]) => unknown };
  const openMark = parserState.openMark;
  parserState.openMark = (...args: unknown[]) => {
    markOpens++;
    return openMark(...args);
  };
}

function withCountedRunner<Spec extends MarkdownParsedSpec>(spec: Spec): Spec {
  const parse = spec.parseMarkdown;
  if (parse === undefined) return spec;
  const { runner } = parse;
  return {
    ...spec,
    parseMarkdown: {
      ...parse,
      runner(this: unknown, ...args: Parameters<typeof runner>) {
        countMarkOpens(args[0]);
        return runner.apply(this, args);
      },
    },
  };
}

export async function createHeadlessProof(
  options: HeadlessProofOptions = {}
): Promise<HeadlessProofEditor> {
  const { wrapSpec = (spec) => spec } = options;
  const schema = createProofSchema({
    blockSchema: options.blockSchema,
    renderBlock: options.renderBlock,
    placedBlocksAtTop: options.placedBlocksAtTop,
    wrapSpec: (spec) => wrapSpec(withCountedRunner(spec)),
  });

  const buildParser = (
    softBreaks: SoftBreaks,
    rawHtml: RawHtml
  ): ((markdown: string) => ProseMirrorNode) => {
    const parseProcessor = applyParseRemarkPlugins(unified().use(remarkParse), {
      rawHtml,
      softBreaks,
      typedBlocks: options.readOnly
        ? { mode: "readOnly", blockSchema: options.blockSchema, getSchema: () => schema }
        : options.blockSchema
          ? { mode: "strict", blockSchema: options.blockSchema, getSchema: () => schema }
          : { mode: "none" },
    });
    return ParserState.create(schema as never, parseProcessor as never) as unknown as (
      markdown: string
    ) => ProseMirrorNode;
  };

  const parsers = new Map<`${SoftBreaks} ${RawHtml}`, (markdown: string) => ProseMirrorNode>();
  const mint = options.blockId ?? mintBlockId;
  const parseMarkdown = (
    markdown: string,
    softBreaks: SoftBreaks = "space",
    rawHtml: RawHtml = "refuse"
  ): ProseMirrorNode => {
    const policy = `${softBreaks} ${rawHtml}` as const;
    let parse = parsers.get(policy);
    if (parse === undefined) {
      parse = buildParser(softBreaks, rawHtml);
      parsers.set(policy, parse);
    }
    try {
      return withoutLeafMarks(withoutRefusedMarks(withBlockIds(parse(markdown), mint)));
    } catch (error) {
      parsers.delete(policy);
      throw error;
    }
  };

  const { writing = (editor) => editor } = options;
  const serializeProcessor = applySerializerRemarkPlugins(unified())
    .use(
      remarkStringify,
      writing({
        handlers: {
          proofMark: proofMarkHandler,
          dispatchMark: dispatchMarkHandler,
          ...hardBreakHandlers,
          ...autolinkHandlers,
        },
        join: [nonInterruptingSublistJoin],
      } as RemarkStringifyOptions)
    )
    .use(remarkWithoutEmptyTexts);
  const buildSerializer = () =>
    SerializerState.create(schema as never, serializeProcessor as never) as unknown as (
      doc: ProseMirrorNode
    ) => string;
  let serialize = buildSerializer();
  const serializeMarkdown = (doc: ProseMirrorNode): string => {
    try {
      return serialize(doc);
    } catch (error) {
      serialize = buildSerializer();
      throw error;
    }
  };

  return { schema, parseMarkdown, serializeMarkdown };
}

export type {
  BlockAttributeKind,
  BlockAttributeSchema,
  BlockSchema,
  BlockTypeSchema,
  HostBlockRenderer,
} from "./block-schema.js";
export type { BlockIdGenerator } from "./editor/schema/block-ids";
export {
  BLOCK_ID_ATTR,
  blockIdOf,
  isIdentifiedBlock,
  withBlockIds,
} from "./editor/schema/block-ids";

export default createHeadlessProof;
