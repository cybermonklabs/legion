import type { Node as ProseMirrorNode, Schema } from "@milkdown/prose/model";
import { ParserState, type RemarkParser, SerializerState } from "@milkdown/transformer";
import remarkParse from "remark-parse";
import type { Options as RemarkStringifyOptions } from "remark-stringify";
import remarkStringify from "remark-stringify";
import { unified } from "unified";
import type { BlockSchema, HostBlockRenderer } from "./block-schema.js";
import { mintBlockId, type TypedBlockIdGenerator, withBlockIds } from "./editor/schema/block-ids";
import { withoutLeafMarks } from "./editor/schema/leaf-marks";
import { withoutRefusedMarks } from "./editor/schema/refused-marks";
import { lineFeedText } from "./line-feeds.js";
import type { RawHtml, SoftBreaks, TypedBlocks } from "./markdown-policies.js";
import { markdownWriterSettings } from "./markdown-writer.js";
import {
  createProofSchema,
  type MarkdownParsedSpec,
  type ProofSchemaOptions,
} from "./proof-schema.js";
import {
  applyParseRemarkPlugins,
  applySerializerRemarkPlugins,
  type TypedBlocksPolicy,
} from "./remark-plugins.js";

export type { RawHtml, SoftBreaks, TypedBlocks } from "./markdown-policies.js";

export interface HeadlessProofEditor {
  schema: Schema;
  parseMarkdown(
    markdown: string,
    softBreaks?: SoftBreaks,
    rawHtml?: RawHtml,
    typedBlocks?: TypedBlocks
  ): ProseMirrorNode;
  serializeMarkdown(doc: ProseMirrorNode): string;
}

export interface HeadlessProofOptions {
  blockId?: TypedBlockIdGenerator | "as written";
  blockSchema?: BlockSchema;
  renderBlock?: HostBlockRenderer;
  readOnly?: boolean;
  writing?: (editor: typeof markdownWriterSettings) => RemarkStringifyOptions;
  wrapSpec?: ProofSchemaOptions["wrapSpec"];
  wrapRemark?: (own: RemarkParser, typedBlocks: TypedBlocks) => RemarkParser;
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
  const { wrapSpec = (spec) => spec, wrapRemark = (own) => own } = options;
  const schema = createProofSchema({
    blockSchema: options.blockSchema,
    renderBlock: options.renderBlock,
    placedBlocksAtTop: options.placedBlocksAtTop,
    wrapSpec: (spec) => wrapSpec(withCountedRunner(spec)),
  });

  const typedBlocksPolicy = (typedBlocks: TypedBlocks): TypedBlocksPolicy => {
    const { blockSchema } = options;
    const getSchema = () => schema;
    if (typedBlocks !== "refuse") {
      const keepsServerAttributes = typedBlocks === "draw with server attributes";
      return { mode: "readOnly", blockSchema, getSchema, keepsServerAttributes };
    }
    return blockSchema ? { mode: "strict", blockSchema, getSchema } : { mode: "none" };
  };

  const buildParser = (
    softBreaks: SoftBreaks,
    rawHtml: RawHtml,
    typedBlocks: TypedBlocks
  ): ((markdown: string) => ProseMirrorNode) => {
    const parseProcessor = applyParseRemarkPlugins(unified().use(remarkParse), {
      rawHtml,
      softBreaks,
      typedBlocks: typedBlocksPolicy(typedBlocks),
    });
    const remark = wrapRemark(parseProcessor as never, typedBlocks);
    return ParserState.create(schema as never, remark) as unknown as (
      markdown: string
    ) => ProseMirrorNode;
  };

  const parsers = new Map<string, (markdown: string) => ProseMirrorNode>();
  const { blockId = mintBlockId } = options;
  const identified = (doc: ProseMirrorNode) =>
    blockId === "as written" ? doc : withBlockIds(doc, blockId);
  const parseMarkdown = (
    markdown: string,
    softBreaks: SoftBreaks = "space",
    rawHtml: RawHtml = "refuse",
    typedBlocks: TypedBlocks = options.readOnly ? "draw" : "refuse"
  ): ProseMirrorNode => {
    const policy = `${softBreaks}, ${rawHtml}, ${typedBlocks}`;
    let parse = parsers.get(policy);
    if (parse === undefined) {
      parse = buildParser(softBreaks, rawHtml, typedBlocks);
      parsers.set(policy, parse);
    }
    try {
      return withoutLeafMarks(withoutRefusedMarks(identified(parse(lineFeedText(markdown).text))));
    } catch (error) {
      parsers.delete(policy);
      throw error;
    }
  };

  const { writing = (editor): RemarkStringifyOptions => editor } = options;
  const serializeProcessor = applySerializerRemarkPlugins(unified()).use(
    remarkStringify,
    writing(markdownWriterSettings)
  );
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
