/**
 * Proof Editor — headless (Node/Bun, no DOM) markdown <-> ProseMirror entry
 * point, published alongside ./lib.ts as @sjawhar/proof-editor/headless.
 *
 * Ported from server/milkdown-headless.ts's `buildHeadless()`: the same
 * Milkdown schema plugin list the browser editor uses (commonmark, gfm,
 * frontmatter, code-block-ext, proof marks) plus this library's own
 * dispatchAsk mark (./dispatch-marks.ts), so a document parsed/serialized
 * here uses exactly the same ProseMirror schema as the browser editor. The
 * fallback/warm-up machinery in that file (parseMarkdownWithHtmlFallback,
 * stripStandaloneHtmlLines, the warm/singleton cache) is intentionally not
 * ported — this is a plain factory a host calls once and reuses, mirroring
 * `createProofEditor`'s own shape.
 */

import type { Node as ProseMirrorNode, Schema } from "@milkdown/prose/model";
import { ParserState, SerializerState } from "@milkdown/transformer";
import type { Handle } from "mdast-util-to-markdown";
import remarkParse from "remark-parse";
import type { Options as RemarkStringifyOptions } from "remark-stringify";
import remarkStringify from "remark-stringify";
import { unified } from "unified";
import type { BlockSchema, HostBlockRenderer } from "./block-schema.js";
import { dispatchMarkHandler } from "./dispatch-marks.js";
import { type BlockIdGenerator, mintBlockId, withBlockIds } from "./editor/schema/block-ids";
import { withoutLeafMarks } from "./editor/schema/leaf-marks";
import { nonInterruptingSublistJoin } from "./empty-list-paragraph.js";
import { hardBreakHandlers } from "./hard-break-before-html.js";
import { attentionHandlers } from "./inline-attention.js";
import type { RawHtml, SoftBreaks } from "./markdown-policies.js";
import { proofMarkHandler } from "./proof-mark-writer.js";
import { createProofSchema, type MarkdownParsedSpec } from "./proof-schema.js";
import { applyParseRemarkPlugins, applySerializerRemarkPlugins } from "./remark-plugins.js";
import { remarkWholeCharacterReferences } from "./whole-character-references.js";
import { remarkWithoutEmptyTexts } from "./without-empty-texts.js";

export type { RawHtml, SoftBreaks } from "./markdown-policies.js";

export interface HeadlessProofEditor {
  schema: Schema;
  /**
   * Parses markdown into a document whose every block carries a `blockId`, reading a soft
   * break as `softBreaks` says (`'space'` by default) and raw HTML as `rawHtml` says
   * (`'refuse'` by default).
   *
   * Throws for a source the schema has no node for: a mark span of a kind this schema does not
   * carry. Outside read-only mode, with a `blockSchema`, it also
   * throws for the parser's directive refusals (an unknown typed block, a refused attribute, a
   * paragraph line that opens like a directive), as the pmdoc fixture generators need to match
   * the document service, and draws a typed block whose content breaks its content rule as its
   * literal lines. The live (browser) editor, like read-only mode, draws a refused directive as
   * text too and does not apply the paragraph-line refusals.
   * A throw leaves the parser's own stack mid-document,
   * which would make the next parses of unrelated text throw too, so the parser of that
   * policy is dropped and the next parse through it starts on a fresh one.
   */
  parseMarkdown(markdown: string, softBreaks?: SoftBreaks, rawHtml?: RawHtml): ProseMirrorNode;
  serializeMarkdown(doc: ProseMirrorNode): string;
}

export interface HeadlessProofOptions {
  /** Mints block ids for parsed documents; defaults to random uuids. Fixture
   *  generators and tests pass a deterministic one; `null` mints none, so a parsed block keeps
   *  only the id its markdown names. */
  blockId?: BlockIdGenerator | null;
  /** Typed block schema fetched from the document service before construction. */
  blockSchema?: BlockSchema;
  renderBlock?: HostBlockRenderer;
  /** Wraps each node and mark spec of the schema after this module's own wrapper, and the
   *  writer's handlers, for a host that maps each block to its Markdown (./engine-host.ts). */
  wrapSpec?: <Spec extends MarkdownParsedSpec>(spec: Spec) => Spec;
  wrapHandlers?: (handlers: Record<string, Handle>) => Record<string, Handle>;
  /** Read-only parse, for display: a container directive the block schema refuses is drawn as
   *  its literal fence lines around its formatted content, as is an accepted typed block whose
   *  content breaks its content rule (both through `remarkReadOnlyDirectives`), the
   *  paragraph-line directive refusals are not applied, and a typed block kept typed loses the
   *  block schema's `server` attributes, so they read at their defaults. The live (browser)
   *  editor's typed-block step makes the same drawing decision but keeps those attributes
   *  (`remarkLiveTypedBlocks`). The default, false, with a `blockSchema` keeps the parser's
   *  directive refusals listed at `parseMarkdown`, which the pmdoc fixture generators rely on to
   *  refuse what the document service refuses, and draws a typed block whose content breaks its
   *  content rule as its literal lines through `remarkUnfitTypedBlocks` rather than dropping it.
   *  In both modes the content check (a built node's, not a parse's) of an ask and of a decision
   *  accepts what the document service accepts (`relaxAskContentCheck`). A general read-only
   *  mode, so later read-only rules hang on it too. */
  readOnly?: boolean;
}

/**
 * The marks Milkdown's parser state has opened, over every parse in this process: one for each
 * `openMark` call a runner makes, counted on each parser state the first runner call hands it,
 * where this module builds the specs its schema holds, with no patch of Milkdown. A runner that
 * closed a mark by its type and opened again every mark of that type around it would open about
 * the square of a nesting's depth here (`dispatchAskSchema`'s runner, ./dispatch-marks). A parse
 * is synchronous, so a test that reads the count around one reads that parse's opens
 * (tests/dispatch-marks.test.ts).
 */
let markOpens = 0;

export function milkdownMarkOpens(): number {
  return markOpens;
}

const markCountingStates = new WeakSet<object>();

/** Makes `state`'s `openMark` count each call, the first time a runner is handed it: ParserState
 *  holds `openMark` as a property of its own, so the wrapper replaces it on that one state. */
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
  let currentDoc: ProseMirrorNode | null = null;
  const schema = await createProofSchema({
    blockSchema: options.blockSchema,
    renderBlock: options.renderBlock,
    viewDoc: () => currentDoc,
    wrapSpec: (spec) => {
      const counted = withCountedRunner(spec);
      return options.wrapSpec ? options.wrapSpec(counted) : counted;
    },
  });

  // The parse registers the one list of remark plugins the live editor registers too
  // (./remark-plugins.ts), in its order, so a body reads here as it reads in the page. The schema
  // and plugin list above are policy-independent and built once; only the soft-break and raw-HTML
  // steps differ, so a parser per pair of policies is built the first time that pair is parsed
  // with and reused. The typed-block step reads directives as `readOnly` says.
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

  /** The parsers built so far, one per pair of policies: both decide what a parse reads, so a
   *  parser built for one pair must never serve the other. */
  const parsers = new Map<`${SoftBreaks} ${RawHtml}`, (markdown: string) => ProseMirrorNode>();
  const mint = options.blockId === undefined ? mintBlockId : options.blockId;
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
      // Beside `withBlockIds`, never inside it: that walk returns its input unchanged when no
      // id was missing (see ./editor/schema/leaf-marks.ts).
      return withoutLeafMarks(mint === null ? parse(markdown) : withBlockIds(parse(markdown), mint));
    } catch (error) {
      // A throw leaves this ParserState's stack open, so its next parses would throw too. Drop
      // it; the next parse of this policy builds a fresh one (about 0.03 ms).
      parsers.delete(policy);
      throw error;
    }
  };

  const wrapHandlers = options.wrapHandlers ?? ((handlers: Record<string, Handle>) => handlers);
  // The list's extensions of the Markdown syntax and of how it is written, in its order, since the
  // writer writes what they read.
  const serializeProcessor = applySerializerRemarkPlugins(unified())
    .use(remarkStringify, {
      handlers: wrapHandlers({
        // Text under a mark span takes the writer's own escapes (./proof-mark-writer.ts).
        proofMark: proofMarkHandler,
        dispatchMark: dispatchMarkHandler,
        // A hard break keeps its line ending before inline HTML, and after a backslash is two
        // spaces and a line ending, as the Go renderer writes it (./hard-break-before-html.ts).
        ...hardBreakHandlers,
        // Text and the delimiter-run marks, as the live editor writes them: a character beside a
        // run that would keep it from opening or closing is a character reference, and a line
        // ending beside it is as it is (./inline-attention.ts).
        ...attentionHandlers,
      }),
      // A blank line goes between an item's paragraph holding text and a sublist right after it
      // that cannot interrupt it (./empty-list-paragraph.ts).
      join: [nonInterruptingSublistJoin],
    } as RemarkStringifyOptions)
    // After remark-stringify, whose writer it wraps, so a link that opens a marked run is written
    // back as the same words, a mark over no words is written as nothing, and so is a mark whose
    // delimiter run cannot open or close beside U+000B or U+0085 (./without-empty-texts.ts).
    .use(remarkWithoutEmptyTexts)
    // A letter outside the Basic Multilingual Plane beside a run is one character reference
    // (./whole-character-references.ts).
    .use(remarkWholeCharacterReferences);
  const serializer = SerializerState.create(
    schema as never,
    serializeProcessor as never
  ) as unknown as (doc: ProseMirrorNode) => string;
  const serializeMarkdown = (doc: ProseMirrorNode): string => {
    currentDoc = doc;
    return serializer(doc);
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
