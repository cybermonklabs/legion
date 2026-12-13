/**
 * The per-read options of the one assembly's parse (`parseMarkdown` of ./lib-headless.ts) that
 * the document service reads with beside its policies of soft breaks, raw HTML and typed blocks.
 * Each is a parser of its own, built once and kept, as each pair of those policies is.
 */

/** The part of a unified processor `applyEngineReadOptions` writes: its data, which remark-parse
 *  reads its micromark extensions from when it parses. */
interface ProcessorData {
  data(): unknown;
}

export interface EngineReadOptions {
  /** One textblock's inline Markdown, as an edit's inline text is read: no construct that opens a
   *  block opens, so a leading list marker, heading marker, fence, quote marker or directive is
   *  text. A blank line still ends the paragraph, so the caller refuses text after it rather than
   *  losing it. */
  readonly inline?: boolean;
  /** A stored version's own bytes, under the service's checks: a bare opening line of a declared
   *  typed block reads as that block (./server-checks.ts). */
  readonly stored?: boolean;
  /** Stored-text display for Latest and Version: leaves a block of HTML's terminal line feeds out
   *  of its drawn atom without changing Body reads, strict parses or live editor loads. */
  readonly displayHTML?: boolean;
  /** Server display rereads top-level spans independently when a typed block stands outside its
   *  declared parent; browser imports keep their existing drawing policy. */
  readonly displayMisplaced?: boolean;
}

/** The names of micromark's constructs that open a block, the document's and its extensions'
 *  (the GFM table and footnote definition, the typed block's container, the strict HTML block). */
const BLOCK_CONSTRUCTS = [
  "blockQuote",
  "codeFenced",
  "codeIndented",
  "definition",
  "headingAtx",
  "htmlFlow",
  "htmlFlowStrict",
  "list",
  "setextUnderline",
  "thematicBreak",
  "table",
  "gfmFootnoteDefinition",
  "directiveContainer",
];

/** Registers on `processor` what `options` changes of its parse: for `inline`, a micromark
 *  extension that turns every construct opening a block off by name. It writes the processor's
 *  data before its first parse, where remark-parse reads every extension the plugins add. */
export function applyEngineReadOptions(processor: ProcessorData, options: EngineReadOptions): void {
  if (options.inline !== true) return;
  const data = processor.data() as { micromarkExtensions?: unknown[] };
  data.micromarkExtensions ??= [];
  data.micromarkExtensions.push({ disable: { null: BLOCK_CONSTRUCTS } });
}
