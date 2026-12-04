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

import { type BlockIdGenerator, mintBlockId, withBlockIds } from './editor/schema/block-ids';
import { withoutLeafMarks } from './editor/schema/leaf-marks';
import {
  remarkTypedBlocks,
  type BlockSchema,
  type HostBlockRenderer,
} from './block-schema.js';
import { type Schema, type Node as ProseMirrorNode } from '@milkdown/prose/model';
import { ParserState, SerializerState } from '@milkdown/transformer';
import { createProofSchema, type MarkdownParsedSpec } from './proof-schema.js';
import type { RawHtml, SoftBreaks } from './markdown-policies.js';
import remarkFrontmatter from 'remark-frontmatter';
import remarkGfm from 'remark-gfm';
import remarkParse from 'remark-parse';
import remarkStringify from 'remark-stringify';
import type { Options as RemarkStringifyOptions } from 'remark-stringify';
import { unified } from 'unified';

import { remarkProofMarks, proofMarkHandler } from 'proof-sdk-upstream/src/formats/remark-proof-marks';
import { remarkDispatchMarks, dispatchMarkHandler } from './dispatch-marks.js';
import remarkInlineLinks from 'remark-inline-links';
import { remarkSoftBreakAsLine, remarkSoftBreakAsSpace } from './dispatch-soft-breaks.js';
import { remarkHoistNestedLinks } from './nested-links.js';
import { remarkKeepAddressesWhole } from './whole-addresses.js';
import { remarkWithoutEmptyTexts } from './without-empty-texts.js';
import { remarkContainerDirectives } from './lib-remark-directive-plugin.js';
import { remarkHtmlBlockParagraphs, remarkStrictHtmlFlow } from './html-blocks.js';
import { remarkReadOnlyDirectives } from './read-only-directives.js';
import { remarkUnfitTypedBlocks } from './typed-block-drawing.js';
import { remarkRawHtmlAsText } from './raw-html.js';

export type { RawHtml, SoftBreaks } from './markdown-policies.js';

export interface HeadlessProofEditor {
  schema: Schema;
  /**
   * Parses markdown into a document whose every block carries a `blockId`, reading a soft
   * break as `softBreaks` says (`'space'` by default) and raw HTML as `rawHtml` says
   * (`'refuse'` by default).
   * In read-only mode, `keepServerAttributes` retains answers recorded in a saved version.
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
  parseMarkdown(
    markdown: string,
    softBreaks?: SoftBreaks,
    rawHtml?: RawHtml,
    keepServerAttributes?: boolean,
  ): ProseMirrorNode;
  serializeMarkdown(doc: ProseMirrorNode): string;
}

export interface HeadlessProofOptions {
  /** Mints block ids for parsed documents; defaults to random uuids. Fixture
   *  generators and tests pass a deterministic one. */
  blockId?: BlockIdGenerator;
  /** Typed block schema fetched from the document service before construction. */
  blockSchema?: BlockSchema;
  renderBlock?: HostBlockRenderer;
  /** Read-only parse, for display: a container directive the block schema refuses is drawn as
   *  its literal fence lines around its formatted content, as is an accepted typed block whose
   *  content breaks its content rule (both through `remarkReadOnlyDirectives`), the
   *  paragraph-line directive refusals are not applied, and a typed block kept typed loses the
   *  block schema's `server` attributes unless `keepServerAttributes` is passed to `parseMarkdown`.
   *  The live (browser) editor's typed-block step makes the same drawing decision but keeps them
   *  (`liveTypedBlocksRemarkPlugin`). The default, false, with a `blockSchema` keeps the parser's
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
  if (typeof state !== 'object' || state === null || markCountingStates.has(state)) return;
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

export async function createHeadlessProof(options: HeadlessProofOptions = {}): Promise<HeadlessProofEditor> {
  let currentDoc: ProseMirrorNode | null = null;
  const schema = await createProofSchema({
    blockSchema: options.blockSchema,
    renderBlock: options.renderBlock,
    viewDoc: () => currentDoc,
    wrapSpec: withCountedRunner,
  });

  // Match the browser editor's GFM features (tables, task lists, strikethrough,
  // autolinks, ...), plus proof span and dispatchAsk span parsing. The schema and plugin list
  // above are policy-independent and built once; a parser per set of policies is built on
  // first use and reused.
  const buildParser = (
    softBreaks: SoftBreaks,
    rawHtml: RawHtml,
    keepServerAttributes: boolean,
  ): ((markdown: string) => ProseMirrorNode) => {
    const parseProcessor = unified()
      .use(remarkParse)
      .use(remarkFrontmatter, ['yaml'])
      .use(remarkGfm)
      // Right after remark-gfm, whose two readers of bare addresses may start an email or a URL
      // inside a `dispatch://` address: each such link is text again, so the address is whole
      // (./whole-addresses.ts), as Go's reader keeps it.
      .use(remarkKeepAddressesWhole)
      .use(remarkContainerDirectives)
      .use(remarkStrictHtmlFlow)
      .use(remarkProofMarks)
      .use(remarkDispatchMarks);
    // Before `remarkHtmlBlockParagraphs`, and after the mark plugins for the same reason it is:
    // under this policy an HTML comment draws as nothing, so its node goes before the wrap that
    // would otherwise leave an empty paragraph standing where the comment was. It is also before
    // the directive steps below, so raw HTML inside a typed block or a refused directive's
    // content is read the same way as raw HTML beside it.
    if (rawHtml === 'text') parseProcessor.use(remarkRawHtmlAsText);
    parseProcessor
      // After the mark plugins, whose own block-level span is a pair of HTML blocks until they
      // have read it, and before the typed-block transforms, which check a block's content
      // against its rule: a block of HTML becomes a paragraph holding the same text, which the
      // schema has a node for.
      .use(remarkHtmlBlockParagraphs)
      // Reference-style links and images (`[text][id]` with `[id]: url` elsewhere in the body)
      // become the inline link or image their definition describes, and the definitions render
      // as nothing, as CommonMark reads them; the schema has no node for an unresolved reference,
      // so without this the parse throws and the whole body falls back to its literal source.
      // The live editor's commonmark preset installs the same plugin on its own import parser.
      .use(remarkInlineLinks)
      // After remark-inline-links, so a reference-style link inside a label is already the link
      // this splits out: a link inside a link label is hoisted beside the runs around it, each of
      // them wrapped in a copy of the label's link, which is the tree Go's reader reads.
      .use(remarkHoistNestedLinks);
    // remark leaves a soft break as a "\n" inside its text node; the policy either joins the
    // lines with a space or splits them around a `break` node, which the commonmark preset's
    // hardbreak parser takes.
    parseProcessor.use(softBreaks === 'line' ? remarkSoftBreakAsLine : remarkSoftBreakAsSpace);
    if (options.readOnly) {
      parseProcessor.use(remarkReadOnlyDirectives, options.blockSchema, schema, { keepServerAttributes });
    } else if (options.blockSchema) {
      parseProcessor.use(remarkTypedBlocks, options.blockSchema).use(remarkUnfitTypedBlocks, schema);
    }
    return ParserState.create(schema as never, parseProcessor as never) as unknown as (
      markdown: string,
    ) => ProseMirrorNode;
  };

  const parsers = new Map<`${SoftBreaks} ${RawHtml} ${boolean}`, (markdown: string) => ProseMirrorNode>();
  const mint = options.blockId ?? mintBlockId;
  const parseMarkdown = (
    markdown: string,
    softBreaks: SoftBreaks = 'space',
    rawHtml: RawHtml = 'refuse',
    keepServerAttributes = false,
  ): ProseMirrorNode => {
    const keepAttributes = options.readOnly === true && keepServerAttributes;
    const policy = `${softBreaks} ${rawHtml} ${keepAttributes}` as const;
    let parse = parsers.get(policy);
    if (parse === undefined) {
      parse = buildParser(softBreaks, rawHtml, keepAttributes);
      parsers.set(policy, parse);
    }
    try {
      // Beside `withBlockIds`, never inside it: that walk returns its input unchanged when no
      // id was missing (see ./editor/schema/leaf-marks.ts).
      return withoutLeafMarks(withBlockIds(parse(markdown), mint));
    } catch (error) {
      // A throw leaves this ParserState's stack open, so its next parses would throw too. Drop
      // it; the next parse of this policy builds a fresh one (about 0.03 ms).
      parsers.delete(policy);
      throw error;
    }
  };

  const serializeProcessor = unified()
    .use(remarkGfm)
    .use(remarkFrontmatter, ['yaml'])
    .use(remarkContainerDirectives)
    .use(remarkStringify, {
      handlers: {
        proofMark: proofMarkHandler,
        dispatchMark: dispatchMarkHandler,
      },
    } as RemarkStringifyOptions)
    // After remark-stringify, whose writer it wraps, so a link that opens a marked run is written
    // back as the same words (./without-empty-texts.ts).
    .use(remarkWithoutEmptyTexts);
  const serializer = SerializerState.create(schema as never, serializeProcessor as never) as unknown as (
    doc: ProseMirrorNode,
  ) => string;
  const serializeMarkdown = (doc: ProseMirrorNode): string => {
    currentDoc = doc;
    return serializer(doc);
  };

  return { schema, parseMarkdown, serializeMarkdown };
}

export { BLOCK_ID_ATTR, blockIdOf, isIdentifiedBlock, withBlockIds } from './editor/schema/block-ids';
export type { BlockIdGenerator } from './editor/schema/block-ids';
export type {
  BlockAttributeKind,
  BlockAttributeSchema,
  BlockSchema,
  BlockTypeSchema,
  HostBlockRenderer,
} from './block-schema.js';

export default createHeadlessProof;
