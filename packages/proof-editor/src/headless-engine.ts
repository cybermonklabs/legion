import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import { ParserState, SerializerState } from "@milkdown/transformer";
import type { Handle } from "mdast-util-to-markdown";
import remarkParse from "remark-parse";
import type { Options as RemarkStringifyOptions } from "remark-stringify";
import remarkStringify from "remark-stringify";
import { unified } from "unified";
import { autolinkHandlers, type WriterCaller } from "./autolink-address.js";
import { dispatchMarkHandler } from "./dispatch-marks.js";
import { readDisplaySpans } from "./display-read.js";
import { type DocumentJSON, documentFromJSON } from "./document-json.js";
import { mintBlockId, withBlockIds } from "./editor/schema/block-ids";
import { withoutLeafMarks } from "./editor/schema/leaf-marks";
import { nonInterruptingSublistJoin } from "./empty-list-paragraph.js";
import { applyEngineReadOptions, type EngineReadOptions } from "./engine-read-options.js";
import { hardBreakHandlers } from "./hard-break-before-html.js";
import { imageAltWriter } from "./image-alt.js";
import { attentionHandlers } from "./inline-attention.js";
import type { HeadlessProofEditor, HeadlessProofOptions, SyntaxTree } from "./lib-headless.js";
import type { RawHtml, SoftBreaks } from "./markdown-policies.js";
import { remarkPlainAddresses } from "./plain-addresses.js";
import { proofMarkHandler } from "./proof-mark-writer.js";
import { createProofSchema, type MarkdownParsedSpec } from "./proof-schema.js";
import { applyParseRemarkPlugins, applySerializerRemarkPlugins } from "./remark-plugins.js";
import { MisplacedDisplayBlock } from "./typed-block-drawing.js";
import { remarkWholeCharacterReferences } from "./whole-character-references.js";
import { remarkWithoutEmptyTexts } from "./without-empty-texts.js";

export interface HeadlessEngine extends Omit<HeadlessProofEditor, "serializeMarkdown"> {
  serializeMarkdown(doc: ProseMirrorNode, caller: WriterCaller): string;
}

/** The policies of one read: the soft-break one, the raw-HTML one, whether the typed-block step
 *  runs, and the read options, as the key of what is built for them. */
type ReadPolicy =
  `${SoftBreaks | "inline"} ${RawHtml} ${"typed" | "untyped"} ${"inline" | "blocks"} ${"stored" | "written"} ${"display" | "live"} ${"displayMisplaced" | "import"}`;

function readPolicy(
  softBreaks: SoftBreaks | "inline",
  rawHtml: RawHtml,
  typedBlockStep: boolean,
  readOptions: EngineReadOptions
): ReadPolicy {
  return `${softBreaks} ${rawHtml} ${typedBlockStep ? "typed" : "untyped"} ${readOptions.inline === true ? "inline" : "blocks"} ${readOptions.stored === true ? "stored" : "written"} ${readOptions.displayHTML === true ? "display" : "live"} ${readOptions.displayMisplaced === true ? "displayMisplaced" : "import"}`;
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

export async function createHeadlessEngine(
  options: HeadlessProofOptions = {}
): Promise<HeadlessEngine> {
  let currentDoc: ProseMirrorNode | null = null;
  const schema =
    options.schema ??
    (await createProofSchema({
      blockSchema: options.blockSchema,
      renderBlock: options.renderBlock,
      viewDoc: () => currentDoc,
      wrapSpec: (spec) => {
        const counted = withCountedRunner(spec);
        return options.wrapSpec ? options.wrapSpec(counted) : counted;
      },
    }));

  // The parse registers the one list of remark plugins (./remark-plugins.ts), in its order, and it
  // is the only Markdown parse: the live editor's paste, a suggestion's accept and its
  // `setMarkdown` read through an engine of this function as well (./lib.ts), so a body reads
  // there as it reads on every display surface. The schema and plugin list are
  // policy-independent; only the soft-break and raw-HTML steps and the read options
  // (./engine-read-options.ts) differ, so a processor per set of policies is built the first time
  // that set is read with and reused, by the parse into a document and by the read of the syntax
  // tree alike. The typed-block step reads directives as `typedBlocks` and `readOnly` say. The
  // writer's own probes of the syntax read without that step (`typedBlockStep` false), and so
  // without the document service's checks: they ask where a line's paragraph ends, which no
  // typed-block refusal or drawing decides, and a refusal there would stop the writing of a
  // document.
  const buildProcessor = (
    softBreaks: SoftBreaks | "inline",
    rawHtml: RawHtml,
    typedBlockStep: boolean,
    readOptions: EngineReadOptions
  ) => {
    const processor = applyParseRemarkPlugins(unified().use(remarkParse), {
      rawHtml,
      softBreaks,
      displayHTML: readOptions.displayHTML === true,
      displayMisplaced: readOptions.displayMisplaced === true,
      serverChecks:
        typedBlockStep && options.serverChecks === true
          ? { stored: readOptions.stored === true }
          : undefined,
      inlineBound: typedBlockStep && options.inlineBound === true,
      typedBlocks: !typedBlockStep
        ? { mode: "none" }
        : options.typedBlocks === "live"
          ? options.blockSchema
            ? { mode: "live", blockSchema: options.blockSchema, getSchema: () => schema }
            : { mode: "none" }
          : options.readOnly
            ? { mode: "readOnly", blockSchema: options.blockSchema, getSchema: () => schema }
            : options.blockSchema
              ? { mode: "strict", blockSchema: options.blockSchema, getSchema: () => schema }
              : { mode: "none" },
    });
    applyEngineReadOptions(processor, readOptions);
    return processor;
  };

  /** The processors built so far, one per set of policies: each decides what a parse reads, so a
   *  processor built for one set must never serve another. A processor keeps nothing of one
   *  parse for the next, so one that refused a source still serves. */
  const processors = new Map<ReadPolicy, ReturnType<typeof buildProcessor>>();
  const processorOf = (
    softBreaks: SoftBreaks | "inline",
    rawHtml: RawHtml,
    typedBlockStep = true,
    readOptions: EngineReadOptions = {}
  ) => {
    const policy = readPolicy(softBreaks, rawHtml, typedBlockStep, readOptions);
    let processor = processors.get(policy);
    if (processor === undefined) {
      processor = buildProcessor(softBreaks, rawHtml, typedBlockStep, readOptions);
      processors.set(policy, processor);
    }
    return processor;
  };

  /** The syntax tree `processor` reads `markdown` into: what `ParserState` runs before it builds
   *  a document, the source's file being its text, which the steps that read the source take
   *  from it. */
  const syntaxOf = (processor: ReturnType<typeof buildProcessor>, markdown: string): SyntaxTree =>
    processor.runSync(processor.parse(markdown), markdown) as SyntaxTree;

  /** The parsers built so far, one per set of policies, each over that set's processor with the
   *  typed-block step. */
  const parsers = new Map<ReadPolicy, (markdown: string) => ProseMirrorNode>();
  const mint = options.blockId === undefined ? mintBlockId : options.blockId;
  const parseMarkdown = (
    markdown: string,
    softBreaks: SoftBreaks | "inline" = "space",
    rawHtml: RawHtml = "refuse",
    mintIds = true,
    readOptions: EngineReadOptions = {}
  ): ProseMirrorNode => {
    const policy = readPolicy(softBreaks, rawHtml, true, readOptions);
    let parse = parsers.get(policy);
    if (parse === undefined) {
      parse = ParserState.create(
        schema as never,
        processorOf(softBreaks, rawHtml, true, readOptions) as never
      ) as unknown as (markdown: string) => ProseMirrorNode;
      parsers.set(policy, parse);
    }
    try {
      // Beside `withBlockIds`, never inside it: that walk returns its input unchanged when no
      // id was missing (see ./editor/schema/leaf-marks.ts).
      return withoutLeafMarks(
        mint === null || !mintIds ? parse(markdown) : withBlockIds(parse(markdown), mint)
      );
    } catch (error) {
      // A throw leaves this ParserState's stack open, so its next parses would throw too. Drop
      // it; the next parse of this policy builds a fresh one (about 0.03 ms).
      parsers.delete(policy);
      throw error;
    }
  };

  const parseDisplayMarkdown: HeadlessProofEditor["parseMarkdown"] = (
    markdown,
    softBreaks = "space",
    rawHtml = "refuse",
    mintIds = true,
    readOptions = {}
  ) => {
    try {
      return parseMarkdown(markdown, softBreaks, rawHtml, mintIds, readOptions);
    } catch (error) {
      if (
        readOptions.displayMisplaced !== true ||
        options.displayRecovery === false ||
        options.blockSchema === undefined ||
        !(error instanceof MisplacedDisplayBlock)
      ) {
        throw error;
      }
      const answer = readDisplaySpans(
        markdown,
        {
          ...readOptions,
          softBreaks,
          rawHtml,
          mintIds,
          typedBlocks:
            options.typedBlocks === "live" ? "live" : options.readOnly ? "readOnly" : "strict",
        },
        false,
        error,
        (source) => {
          try {
            const doc = parseMarkdown(source, softBreaks, rawHtml, mintIds, readOptions);
            const paragraph = doc.firstChild;
            // The builder fills an empty root too; that is not an authored empty paragraph.
            const drawsNothing =
              doc.childCount === 1 &&
              paragraph?.type.name === "paragraph" &&
              paragraph.content.size === 0 &&
              syntaxOf(processorOf(softBreaks, rawHtml, true, readOptions), source).children
                .length === 0;
            return {
              doc: drawsNothing ? { type: "doc", content: [] } : doc.toJSON(),
              blocks: [],
            };
          } catch (refusal) {
            return {
              refusal: { message: refusal instanceof Error ? refusal.message : String(refusal) },
            };
          }
        },
        options.blockSchema
      );
      if (!("doc" in answer)) throw new Error(JSON.stringify(answer));
      return documentFromJSON(schema, answer.doc as DocumentJSON);
    }
  };

  const parseSyntax = (
    markdown: string,
    softBreaks: SoftBreaks | "inline" = "space",
    rawHtml: RawHtml = "refuse",
    typedBlocks?: "none"
  ): SyntaxTree => syntaxOf(processorOf(softBreaks, rawHtml, typedBlocks !== "none"), markdown);

  const readWriterSyntax = (source: string): SyntaxTree =>
    syntaxOf(processorOf("space", "refuse", false), source);

  const wrapHandlers = options.wrapHandlers ?? ((handlers: Record<string, Handle>) => handlers);
  let writerCaller: WriterCaller;
  const imageAlts = imageAltWriter(readWriterSyntax, () => writerCaller);

  // The list's extensions of the Markdown syntax and of how it is written, in its order, since the
  // writer writes what they read.
  const serializeProcessor = applySerializerRemarkPlugins(unified())
    .use(remarkStringify, {
      handlers: wrapHandlers({
        // Text under a mark span takes the writer's own escapes (./proof-mark-writer.ts).
        proofMark: proofMarkHandler,
        dispatchMark: dispatchMarkHandler,
        // A hard break keeps its line ending before inline HTML. Whether a line of HTML would
        // change its paragraph is read off this engine's own syntax tree, without the typed-block
        // step (./hard-break-before-html.ts).
        ...hardBreakHandlers(readWriterSyntax),
        // An autolink's address is written without escapes (./autolink-address.ts).
        ...autolinkHandlers(readWriterSyntax, () => writerCaller),
        // A server write keeps an image's alt label as the server wrote it before the one engine,
        // where that label reads back (./image-alt.ts).
        ...imageAlts.handlers,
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
    .use(remarkWithoutEmptyTexts, readWriterSyntax)
    // A letter outside the Basic Multilingual Plane beside a run is one character reference
    // (./whole-character-references.ts).
    .use(remarkWholeCharacterReferences)
    // Which label each image's handler writes, chosen by reading its textblock and then the whole
    // writing back (./image-alt.ts).
    .use(imageAlts.remarkImageAlts)
    // Last, so each textblock it reads back is written as the whole writing writes it: plain text
    // that a GFM literal autolink would read as a link stays plain (./plain-addresses.ts).
    .use(remarkPlainAddresses, readWriterSyntax);
  let serializer: ((doc: ProseMirrorNode) => string) | undefined;
  const serializeMarkdown = (doc: ProseMirrorNode, caller: WriterCaller): string => {
    writerCaller = caller;
    currentDoc = doc;
    try {
      serializer ??= SerializerState.create(
        schema as never,
        serializeProcessor as never
      ) as unknown as (doc: ProseMirrorNode) => string;
      return serializer(doc);
    } catch (error) {
      // A throw leaves this SerializerState's stack holding the document's root and the blocks
      // written before it, and Milkdown's `run` clears only its open marks, so its next write would
      // answer those blocks ahead of its own document. Drop it; the next write builds a fresh one.
      serializer = undefined;
      throw error;
    } finally {
      currentDoc = null;
    }
  };

  return {
    schema,
    parseMarkdown: options.displayRecovery === false ? parseMarkdown : parseDisplayMarkdown,
    parseSyntax,
    serializeMarkdown,
  };
}
