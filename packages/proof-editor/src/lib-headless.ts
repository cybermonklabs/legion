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

import { Editor, editorViewCtx, marksCtx, nodesCtx, remarkStringifyOptionsCtx } from '@milkdown/core';
import { schema as commonmarkSchema, linkSchema } from '@milkdown/preset-commonmark';
import { type BlockIdGenerator, blockIdSchemas, mintBlockId, withBlockIds } from './editor/schema/block-ids';
import { withoutLeafMarks } from './editor/schema/leaf-marks';
import {
  blockSchemaPlugins,
  remarkTypedBlocks,
  type BlockSchema,
  type HostBlockRenderer,
} from './block-schema.js';
import { configureDispatchLinks } from './dispatch-links.js';
import { schema as gfmSchema } from '@milkdown/preset-gfm';
import { Schema, type Node as ProseMirrorNode } from '@milkdown/prose/model';
import { ParserState, SerializerState } from '@milkdown/transformer';
import remarkFrontmatter from 'remark-frontmatter';
import remarkGfm from 'remark-gfm';
import remarkParse from 'remark-parse';
import remarkStringify from 'remark-stringify';
import type { Options as RemarkStringifyOptions } from 'remark-stringify';
import { unified } from 'unified';

import { codeBlockExtPlugins } from 'proof-sdk-upstream/src/editor/schema/code-block-ext.js';
import { frontmatterSchema } from 'proof-sdk-upstream/src/editor/schema/frontmatter.js';
import { proofMarkPlugins } from 'proof-sdk-upstream/src/editor/schema/proof-marks.js';
import { remarkProofMarks, proofMarkHandler } from 'proof-sdk-upstream/src/formats/remark-proof-marks.js';
import { dispatchMarkPlugins, remarkDispatchMarks, dispatchMarkHandler } from './dispatch-marks.js';
import remarkInlineLinks from 'remark-inline-links';
import { remarkSoftBreakAsLine, remarkSoftBreakAsSpace } from './dispatch-soft-breaks.js';
import { remarkHoistNestedLinks } from './nested-links.js';
import { linkedImageSchemas, remarkLinkedImages } from './editor/schema/linked-image';
import { remarkKeepAddressesWhole } from './whole-addresses.js';
import { remarkWithoutEmptyTexts } from './without-empty-texts.js';
import { remarkContainerDirectives } from './lib-remark-directive-plugin.js';
import { remarkHtmlBlockParagraphs, remarkStrictHtmlFlow } from './html-blocks.js';
import { remarkReadOnlyDirectives } from './read-only-directives.js';
import { remarkUnfitTypedBlocks } from './typed-block-drawing.js';
import { relaxAskContentCheck } from './ask-content.js';
import { remarkRawHtmlAsText } from './raw-html.js';

/**
 * What a single newline inside a paragraph (a CommonMark soft break) becomes. `'space'`, the
 * default, is what a document means by it: agents hard-wrap Markdown at a column, and the
 * lines are one paragraph (`remarkSoftBreakAsSpace`). `'line'` keeps it as a line break, for
 * text whose author meant the lines as lines: a model's streamed turn in the live view, where
 * `First, check the config.\nThen, verify the credentials.` is two lines, and joining them
 * reads as the one run-on line the document default would make of it.
 */
export type SoftBreaks = 'space' | 'line';

/**
 * What raw HTML in the source becomes. Neither policy throws over it and neither draws it as
 * HTML: the schema has no node for a block of raw HTML, so the parse draws that block as a
 * paragraph of the same characters (`remarkHtmlBlockParagraphs`, ./html-blocks.ts), and an
 * inline tag-shaped span stays the commonmark preset's `html` atom, whose DOM is a span of its
 * own value as text. The two differ in the HTML comment alone. `'refuse'`, the default, is what
 * a document means by it: a comment is kept as the characters its author wrote, which is how a
 * document writes one back byte for byte. `'text'` is what a comment, message or reply body
 * means by it: an HTML comment draws as nothing, as GitHub draws it (`remarkRawHtmlAsText`), so
 * the `<!-- legion: … -->` footer an agent appends is not read back to a reader, while every
 * other raw HTML still reads as the literal text its author typed.
 */
export type RawHtml = 'refuse' | 'text';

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
   *  generators and tests pass a deterministic one. */
  blockId?: BlockIdGenerator;
  /** Typed block schema fetched from the document service before construction. */
  blockSchema?: BlockSchema;
  renderBlock?: HostBlockRenderer;
  /** Read-only parse, for display: a container directive the block schema refuses is drawn as
   *  its literal fence lines around its formatted content, as is an accepted typed block whose
   *  content breaks its content rule (both through `remarkReadOnlyDirectives`), the
   *  paragraph-line directive refusals are not applied, and a typed block kept typed loses the
   *  block schema's `server` attributes, so they read at their defaults. The live (browser)
   *  editor's typed-block step makes the same drawing decision but keeps those attributes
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

type MarkdownParsedSpec = {
  readonly parseMarkdown?: { readonly runner: (...args: never[]) => void };
};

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
  const editor = Editor.make();
  const ctx = editor.ctx;

  // These slices are normally injected by Milkdown's init plugin. We only need enough
  // context for schema plugins to materialize their node/mark specs.
  ctx.inject(nodesCtx, []);
  ctx.inject(marksCtx, []);
  ctx.inject(remarkStringifyOptionsCtx, { handlers: {}, encode: [] } as RemarkStringifyOptions);

  // Some schema serializers reference the editor view (e.g. paragraph serialization
  // checks if the node is the last block). Provide a minimal stub updated per
  // serialization run to avoid ctx lookup errors in headless mode.
  let currentDoc: ProseMirrorNode | null = null;
  ctx.inject(editorViewCtx, {
    state: {
      get doc() {
        return currentDoc;
      },
    },
  } as never);

  const plugins = [
    // First, as the live editor uses it (./lib.ts), so `link` is the first mark the schema ranks.
    // ProseMirror nests a text's marks in the order the schema ranks them, so with `link` first a
    // link whose words hold emphasis, strong, code or strikethrough is one link mark around them,
    // drawn as one anchor, rather than an anchor for each run. Go's markdown writer ranks `link` 0
    // too (`renderMarkRank` in packages/envoy/internal/dispatch/pmdoc/marks.go).
    ...linkSchema,
    ...commonmarkSchema,
    // After commonmark's, whose image and link schemas these two replace in place, so `link` keeps
    // rank 0: the image gains `link` and `linkTitle`, the link around a whole image
    // (./editor/schema/linked-image.ts).
    ...linkedImageSchemas,
    ...gfmSchema,
    // Frontmatter must be registered after commonmark so `---` parses as YAML.
    ...frontmatterSchema,
    ...codeBlockExtPlugins,
    ...(options.blockSchema ? blockSchemaPlugins(options.blockSchema, options.renderBlock) : []),
    ...blockIdSchemas,
    // Some schema nodes reference proof marks (e.g. code_block allows them).
    ...proofMarkPlugins,
    ...dispatchMarkPlugins,
  ].flat();

  // Each plugin runs once, at its first place, as the live editor's `use` keeps a plugin used
  // twice: the preset's own `linkSchema` in `commonmarkSchema` registers nothing new, and `link`
  // keeps rank 0.
  for (const plugin of new Set(plugins)) {
    const runner = plugin(ctx);
    if (typeof runner === 'function') {
      // Schema plugins are async but typically complete synchronously.
      await runner();
    }
  }

  configureDispatchLinks(ctx);
  const nodes = Object.fromEntries(
    (ctx.get(nodesCtx) as [string, MarkdownParsedSpec][]).map(([name, spec]) => [name, withCountedRunner(spec)]),
  );
  const marks = Object.fromEntries(
    (ctx.get(marksCtx) as [string, MarkdownParsedSpec][]).map(([name, spec]) => [name, withCountedRunner(spec)]),
  );
  const schema = new Schema({ nodes: nodes as never, marks: marks as never });
  // An ask or a decision a live document holds off its content rule is built, not refused
  // (./ask-content.ts).
  relaxAskContentCheck(schema);

  // Match the browser editor's GFM features (tables, task lists, strikethrough,
  // autolinks, ...), plus proof span and dispatchAsk span parsing. The schema and plugin list
  // above are policy-independent and built once; only the soft-break and raw-HTML transforms
  // differ, so a parser per pair of policies is built the first time that pair is parsed with
  // and reused.
  const buildParser = (
    softBreaks: SoftBreaks,
    rawHtml: RawHtml,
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
      // After remark-inline-links, so a reference-style link around an image is a link already, and
      // before the hoist below, which splits a label holding another link: a link whose label is one
      // whole image becomes that image, holding the link (./editor/schema/linked-image.ts), as Go's
      // reader reads it.
      .use(remarkLinkedImages)
      // After remark-inline-links, so a reference-style link inside a label is already the link
      // this splits out: a link inside a link label is hoisted beside the runs around it, each of
      // them wrapped in a copy of the label's link, which is the tree Go's reader reads.
      .use(remarkHoistNestedLinks);
    // remark leaves a soft break as a "\n" inside its text node; the policy either joins the
    // lines with a space or splits them around a `break` node, which the commonmark preset's
    // hardbreak parser takes.
    parseProcessor.use(softBreaks === 'line' ? remarkSoftBreakAsLine : remarkSoftBreakAsSpace);
    if (options.readOnly) parseProcessor.use(remarkReadOnlyDirectives, options.blockSchema, schema);
    else if (options.blockSchema) {
      parseProcessor.use(remarkTypedBlocks, options.blockSchema).use(remarkUnfitTypedBlocks, schema);
    }
    return ParserState.create(schema as never, parseProcessor as never) as unknown as (
      markdown: string,
    ) => ProseMirrorNode;
  };

  /** The parsers built so far, one per pair of policies: both decide what a parse reads, so a
   *  parser built for one pair must never serve the other. */
  const parsers = new Map<`${SoftBreaks} ${RawHtml}`, (markdown: string) => ProseMirrorNode>();
  const mint = options.blockId ?? mintBlockId;
  const parseMarkdown = (
    markdown: string,
    softBreaks: SoftBreaks = 'space',
    rawHtml: RawHtml = 'refuse',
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
    // For its writer, as remark-gfm is here for its own: the link of a linked image whose title
    // holds a line ending is written with `&#10;` or `&#13;` in its place
    // (./editor/schema/linked-image.ts). Its transformer runs on a parse alone.
    .use(remarkLinkedImages)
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
