/**
 * The Markdown engine behind one seam of plain JSON requests and answers.
 *
 * `createEngineHost` answers requests over `createHeadlessEngine` (./headless-engine.ts): a read of
 * Markdown into a ProseMirror document, a write of a document into Markdown, and the install of a
 * block schema. The Go server runs it as one bundle in V8 (./engine-bundle.ts,
 * packages/envoy/internal/dispatch/mdengine), through the parser and writer the browser uses.
 *
 * Each answer also says where each block stands in the Markdown, in UTF-8 byte offsets, which is how
 * Go indexes the text. A read takes a block's place from the mdast node the parse built it from. A
 * write takes it from where mdast-util-to-markdown puts the block's output while it writes, never
 * from a parse of what it wrote.
 */

import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";
import { type AskBlock, readAskBlocks } from "./ask-block-reader.js";
import type { BlockSchema } from "./block-schema.js";
import { setInlineCodeFenceWidth } from "./code-span-lines.js";
import { appendContentRun, type ContentRun } from "./container-content-starts.js";
import {
  leadingMark,
  literalDisplay,
  readDisplaySpans,
  utf8Offsets,
  utf8Width,
} from "./display-read.js";
import { type DocumentJSON, documentFromJSON } from "./document-json.js";
import { blockIdOf } from "./editor/schema/block-ids.js";
import { countElements, type ElementBudget } from "./element-budget.js";
import { EarlyElementStop, refusedPadding, waitingRefusal, weighing } from "./element-stop.js";
import type { EngineReadOptions } from "./engine-read-options.js";
import { createHeadlessEngine, type HeadlessEngine } from "./headless-engine.js";
import { joinSplitReferences } from "./inline-attention.js";
import type { RawHtml, SoftBreaks } from "./lib-headless.js";
import { TYPED_BLOCK_OPENING } from "./paragraph-lines.js";
import type { MarkdownParsedSpec } from "./proof-schema.js";
import { withoutCommentsMeasured } from "./raw-html.js";
import { closeUnchecked, type ParserStackLike, readRefusal, setWithin } from "./server-checks.js";
import { refusesTypedNesting } from "./strict-typed-refusals.js";
import { contentRunsOf, type DirectiveFacts } from "./syntax-facts.js";
import { type TableCodePipe, tableCodePipes } from "./table-code-pipes.js";
import {
  closingFenceOf,
  MisplacedDisplayBlock,
  markdownSource,
  openingLineOf,
} from "./typed-block-drawing.js";
import { PastTheCeiling, underTheLimits, writingCeiling } from "./writing-ceiling.js";

/** What the host throws to end a syntax-only read once the remark steps have left their tree. */
const SYNTAX_READ = Symbol("syntax read");

/** How a read reads typed blocks: `'strict'` refuses what the document service refuses,
 *  `'readOnly'` draws a refused directive as its lines and drops server attributes, `'live'`
 *  makes the same drawing with those attributes kept, and `'none'` reads with no block schema
 *  (`HeadlessProofOptions` of ./lib-headless.ts says what each reads as). */
export type TypedBlocks = "strict" | "readOnly" | "live" | "none";

/** What a read reads a document as. `mintIds: false` mints no block id, so a block keeps only the
 *  id its Markdown names. `inline` and `stored` are the document service's inline and
 *  stored-version reads (./engine-read-options.ts). `elements` is the read's share of its write's
 *  element budget (./element-budget.ts): the read weighs the syntax tree against it before it
 *  builds the document, refuses with the kind `elements` and the byte offset that passed it, and
 *  otherwise answers the weight. A strict read with a budget folds the parser's committed block
 *  and line facts before its inline facts, keeping a parse-guard stop separate from the completed
 *  tree's weight; its guard holds the nodes it counts, beside the ones the write's earlier reads
 *  counted, against twice the write's limit, and it answers its own count (`guardNodes`). A stop
 *  preserves earlier block or typed nesting refusals, and inline nesting in the text read before
 *  it, and names its own offset rather than weighing the incomplete tree (./element-stop.ts). */
export interface ReadPolicy extends EngineReadOptions {
  readonly softBreaks: SoftBreaks | "inline";
  readonly rawHtml: RawHtml;
  readonly typedBlocks: TypedBlocks;
  readonly mintIds: boolean;
  readonly syntaxOnly?: boolean;
  /** The typed block whose children the markdown's top-level blocks are (./server-checks.ts). */
  readonly within?: string;
  readonly elements?: ElementBudget;
}

export type EngineRequest =
  | {
      readonly op: "read";
      readonly markdown: string;
      readonly policy: ReadPolicy;
      readonly syntax?: boolean;
    }
  | {
      readonly op: "write";
      readonly doc: DocumentJSON;
      readonly ceiling?: number;
      readonly cap?: number;
      readonly inlineCodeFenceWidth?: number;
    }
  | {
      readonly op: "writeAttributes";
      readonly name: string;
      readonly attributes: readonly WrittenAttribute[];
    }
  | { readonly op: "install"; readonly blockSchema: BlockSchema }
  | { readonly op: "withoutHTMLComments"; readonly value: string }
  | { readonly op: "tableCodePipes"; readonly doc: DocumentJSON };

/** Where the block at `path` (the child indices from the document down to it) stands in the
 *  Markdown, in UTF-8 byte offsets. A write's span of a typed block also holds the attributes its
 *  opening line wrote (`openerAttributes`). */
export interface BlockSpan {
  readonly path: number[];
  readonly from: number;
  readonly to: number;
  readonly attributes?: readonly WrittenAttribute[];
}

/** An attribute a typed block's opening line wrote: its name, and its value as the line holds it
 *  before quoting and escaping. */
export interface WrittenAttribute {
  readonly name: string;
  readonly value: string;
}

/** An mdast node of the tree a read's remark plugins left, with its place in UTF-8 byte offsets,
 *  or -1 for both where the node carries no position. */
export interface SyntaxNode {
  type: string;
  from: number;
  to: number;
  children?: SyntaxNode[];
  [field: string]: unknown;
}

export type EngineAnswer =
  | {
      readonly doc: unknown;
      readonly blocks: BlockSpan[];
      readonly syntax?: SyntaxNode;
      readonly askBlocks?: AskBlock[];
      readonly elements?: number;
      readonly guardNodes?: number;
    }
  | { readonly markdown: string; readonly blocks: BlockSpan[] }
  | { readonly attributes: string }
  | { readonly value: string; readonly scanWork: number }
  | { readonly tableCodePipes: TableCodePipe[] }
  | Record<string, never>
  | {
      readonly refusal: {
        readonly message: string;
        readonly line?: number;
        readonly kind?: string;
      };
    }
  | { readonly error: { readonly message: string; readonly stack: string } };

export interface EngineHost {
  /** Settles once the engine is built for the block schema installed last; a call before then
   *  answers an error. */
  readonly ready: Promise<void>;
  call(request: EngineRequest): EngineAnswer;
}

/** One assembly of the engine for each option set a request can name, by `assemblyKey`. A write
 *  goes through the strict assembly that mints ids, whose schema holds every typed block. The live
 *  reading is the display of a stored version, which mints no id, so it has that one assembly. */
const ASSEMBLIES: readonly (readonly [TypedBlocks, boolean])[] = [
  ["strict", true],
  ["strict", false],
  ["readOnly", true],
  ["readOnly", false],
  ["live", false],
  ["none", true],
  ["none", false],
];

function assemblyKey(typedBlocks: TypedBlocks, mintIds: boolean): string {
  return `${typedBlocks} ${mintIds}`;
}

/**
 * Answers engine requests for `blockSchema` until an `install` request replaces it.
 *
 * `createHeadlessEngine` is asynchronous and a call is not, so every assembly is built as soon as a
 * schema is installed, once, and `ready` settles when they are: through microtasks alone, so a host
 * that runs no event loop (V8 under Go) settles it with a microtask checkpoint.
 */
export function createEngineHost(blockSchema: BlockSchema): EngineHost {
  const tracer = new Tracer();
  let currentSchema = blockSchema;
  let assemblies: Map<string, HeadlessEngine> | undefined;
  let failure: unknown;
  let generation = 0;
  let ready: Promise<void> = Promise.resolve();
  /** The block schema installed last, whose first typed block an attributes write writes. */
  let installed = blockSchema;

  const install = (schema: BlockSchema): void => {
    currentSchema = schema;
    generation += 1;
    const built = generation;
    installed = schema;
    assemblies = undefined;
    failure = undefined;
    ready = Promise.all(
      ASSEMBLIES.map(async ([typedBlocks, mintIds]) => {
        const engine = await createHeadlessEngine({
          blockId: mintIds ? undefined : null,
          blockSchema: typedBlocks === "none" ? undefined : schema,
          readOnly: typedBlocks === "readOnly",
          typedBlocks: typedBlocks === "live" ? "live" : undefined,
          serverChecks: typedBlocks === "strict",
          inlineBound: typedBlocks === "readOnly" || typedBlocks === "live",
          displayRecovery: false,
          wrapSpec: tracer.wrapSpec,
          wrapHandlers: tracer.wrapHandlers,
        });
        return [assemblyKey(typedBlocks, mintIds), engine] as const;
      })
    ).then((pairs) => {
      if (built === generation) assemblies = new Map(pairs);
    });
    // A failed build answers every later call; `ready` still rejects for a caller that awaits it.
    ready.catch((error: unknown) => {
      if (built === generation) failure = error;
    });
  };

  const assembly = (typedBlocks: TypedBlocks, mintIds: boolean): HeadlessEngine => {
    if (assemblies === undefined) {
      if (failure !== undefined) throw failure;
      throw new Error("the Markdown engine is not built yet: await `ready` after an install");
    }
    const engine = assemblies.get(assemblyKey(typedBlocks, mintIds));
    if (engine === undefined) {
      throw new Error(
        `no engine reads typed blocks as ${JSON.stringify(typedBlocks)} with mintIds ${mintIds}`
      );
    }
    return engine;
  };

  /** `count` says whether a strict read with an element budget counts what its parse makes while
   *  it parses (./element-stop.ts); the read of a stopped read's first lines does not. */
  const read = (
    markdown: string,
    policy: ReadPolicy,
    syntax: boolean,
    count = true,
    whole = true
  ): EngineAnswer => {
    const engine = assembly(policy.typedBlocks, policy.mintIds);
    const trace = new ReadTrace(
      markdown,
      syntax || policy.syntaxOnly === true,
      policy.typedBlocks === "strict",
      policy.syntaxOnly === true,
      policy.elements
    );
    const parse = ():
      | { doc: ProseMirrorNode }
      | { answer: EngineAnswer }
      | { stop: EarlyElementStop }
      | { misplaced: MisplacedDisplayBlock } => {
      tracer.read = trace;
      setWithin(policy.within);
      try {
        // The assembly of the policy's `mintIds` mints or keeps ids itself (`blockId: null`), so
        // the parse's own `mintIds` stays at its default.
        return {
          doc: engine.parseMarkdown(markdown, policy.softBreaks, policy.rawHtml, true, {
            inline: policy.inline,
            stored: policy.stored,
            displayHTML: policy.displayHTML,
            displayMisplaced: policy.displayMisplaced,
          }),
        };
      } catch (error) {
        if (error instanceof MisplacedDisplayBlock) {
          try {
            trace.enterRoot(error.tree as MdastNode);
          } catch (refusal) {
            return { answer: refusalOrError(refusal, false) };
          }
          return { misplaced: error };
        }
        if (error instanceof EarlyElementStop) return { stop: error };
        if (error === SYNTAX_READ && trace.syntax !== undefined) {
          return {
            answer: {
              doc: { type: "doc", content: [{ type: "paragraph" }] },
              blocks: [],
              syntax: trace.syntax,
              askBlocks: readAskBlocks(trace.syntax, currentSchema),
            },
          };
        }
        // The refusal a weighed read kept for after its weight is the one it gives, unless the
        // weight or a table's padding is refused: a step after the check that refused it met a
        // tree no read had reached before.
        const waiting = waitingRefusal();
        const weightRefused =
          error instanceof Error &&
          "kind" in error &&
          (error.kind === "elements" || error.kind === "tablePadding");
        if (waiting !== undefined && !weightRefused) {
          return { answer: refusalOrError(waiting, true) };
        }
        return {
          answer: refusalOrError(
            error,
            policy.typedBlocks === "strict" && trace.root === undefined
          ),
        };
      } finally {
        tracer.read = undefined;
        setWithin(undefined);
      }
    };
    const budget = policy.elements;
    const weighed =
      budget === undefined || policy.typedBlocks !== "strict"
        ? { result: parse(), nodes: undefined, stopped: undefined }
        : weighing(
            budget,
            Math.max(utf16Offset(markdown, budget.server) - leadingMark(markdown), 0),
            count,
            parse
          );
    const parsed = weighed.result;
    const { stopped } = weighed;
    if (stopped !== undefined) {
      // The parse read on past its stop as the stop's nesting read would; only a misplaced typed
      // block, which leaves that read to the display recovery, still needs the read itself.
      if ("misplaced" in parsed) return pastTheStop(markdown, policy, stopped);
      const refused = "answer" in parsed ? nestingRefusal(parsed.answer, stopped) : undefined;
      return (
        refused ??
        stoppedAt(
          markdown,
          lineStartPast(markdown, stopped.at + leadingMark(markdown), stopped.linesPast)
        )
      );
    }
    if ("answer" in parsed) return parsed.answer;
    if ("stop" in parsed) return pastTheStop(markdown, policy, parsed.stop);
    if ("misplaced" in parsed) {
      return whole
        ? readDisplaySpans(
            markdown,
            policy,
            syntax,
            parsed.misplaced,
            read,
            currentSchema,
            shiftDisplaySyntax
          )
        : literalDisplay(markdown, policy, syntax);
    }
    const doc = parsed.doc;
    const blocks = trace.blocks();
    const json =
      !whole && trace.root?.children?.length === 0 ? { type: "doc", content: [] } : doc.toJSON();
    const elements =
      trace.elements === undefined
        ? {}
        : weighed.nodes === undefined
          ? { elements: trace.elements }
          : { elements: trace.elements, guardNodes: weighed.nodes };
    // A read that asks for the syntax tree also answers the question blocks it declares, by the
    // one ask-block reader (./ask-block-reader.ts).
    return trace.syntax === undefined
      ? { doc: json, blocks, ...elements }
      : {
          doc: json,
          blocks,
          syntax: trace.syntax,
          askBlocks: readAskBlocks(trace.syntax, currentSchema),
          ...elements,
        };
  };

  /** `answer` where it is the nesting refusal a read after `stop` gives in place of the stop's own
   *  refusal: a block's, a typed block's, or for an inline stop, the inline nesting refusal. */
  const nestingRefusal = (
    answer: EngineAnswer,
    stop: EarlyElementStop
  ): EngineAnswer | undefined => {
    if (!("refusal" in answer)) return undefined;
    const { kind, message } = answer.refusal;
    return kind === "nesting" ||
      refusesTypedNesting(message) ||
      (stop.phase === "inline" && kind === "inlineNesting")
      ? answer
      : undefined;
  };

  /** The refusal of a read stopped at its element guard, at `at`, that no nesting refusal comes
   *  before. */
  const stoppedAt = (markdown: string, at: number): EngineAnswer => ({
    refusal: {
      message: JSON.stringify({ at: utf8Offsets(markdown)(at), stopped: true }),
      kind: "elements",
    },
  });

  /** The answer of a read whose parse stopped at its element guard. `stop` names its places as
   *  the parse counts them, past the byte order mark `markdown` may start with (`leadingMark`). */
  const pastTheStop = (
    markdown: string,
    policy: ReadPolicy,
    stop: EarlyElementStop
  ): EngineAnswer => {
    const mark = leadingMark(markdown);
    const { blockRefusalAt } = stop;
    if (blockRefusalAt !== undefined) {
      const line = lineBreaks(markdown.slice(0, blockRefusalAt + mark)) + 1;
      return {
        refusal: {
          message: `line ${line}: a block opens past the block bound`,
          line,
          kind: "nesting",
        },
      };
    }
    const at = lineStartPast(markdown, stop.at + mark, stop.linesPast);
    // Only native openers can make a nesting refusal; ordinary lines need no second parse. An
    // inline guard stops before later inline nesting, but every block has already been read.
    if (stop.typedBlocks || stop.inlineNesting) {
      const lineFeed = markdown.indexOf("\n", at);
      const carriageReturn = markdown.indexOf("\r", at);
      const lineEnd = Math.min(
        lineFeed < 0 ? markdown.length : lineFeed,
        carriageReturn < 0 ? markdown.length : carriageReturn
      );
      const source =
        stop.phase === "block"
          ? markdown.slice(0, lineEnd)
          : stop.typedBlocks || stop.reReadWhole
            ? markdown
            : markdown.slice(0, at);
      const refused = nestingRefusal(
        read(source, { ...policy, elements: undefined }, false, false),
        stop
      );
      if (refused !== undefined) return refused;
    }
    return stoppedAt(markdown, at);
  };

  /** The construction ceiling bounds each writing in UTF-16 units. The byte cap excludes a second
   *  writing before its read-back; it does not replace the Go caller's check of the kept writing. */
  const write = (
    json: DocumentJSON,
    ceiling?: number,
    cap?: number,
    inlineCodeFenceWidth?: number
  ): EngineAnswer => {
    const engine = assembly("strict", true);
    // The tolerant rebuild every reader of another reader's document uses (./document-json.ts):
    // `Node.fromJSON` refuses attributes both readers write, such as an image's null title.
    const doc = documentFromJSON(engine.schema, json);
    const trace = new WriteTrace(doc, undefined, ceiling, inlineCodeFenceWidth);
    tracer.write = trace;
    let markdown: string;
    try {
      markdown = underTheLimits(cap, json, () => engine.serializeMarkdown(doc, "server"));
    } catch (error) {
      if (error instanceof PastTheCeiling) {
        return { refusal: { message: error.message, kind: "ceiling" } };
      }
      throw error;
    } finally {
      tracer.write = undefined;
    }
    return { markdown, blocks: trace.blocks(markdown) };
  };

  /**
   * The attributes between the braces of a typed block opener named `name`, as the serializer
   * writes `attributes` there in their order, raw: no default added and no name left out. One
   * synthetic typed block of the installed schema is written, and its directive node's name and
   * attributes are replaced just before mdast-util-directive's handler writes its opening line.
   */
  const writeAttributes = (name: string, attributes: readonly WrittenAttribute[]): EngineAnswer => {
    const engine = assembly("strict", true);
    const type = installed.types[0];
    if (type === undefined) throw new Error("the installed block schema holds no typed block");
    const doc = documentFromJSON(engine.schema, {
      type: "doc",
      content: [
        {
          type: type.name,
          attrs: { blockId: "a" },
          content: [{ type: "paragraph", content: [{ type: "text", text: "a" }] }],
        },
      ],
    });
    // No prototype, so an attribute named like an Object member is written as any other.
    const written: Record<string, string> = Object.create(null);
    for (const attribute of attributes) written[attribute.name] = attribute.value;
    const trace = new WriteTrace(doc, { name, attributes: written });
    tracer.write = trace;
    try {
      engine.serializeMarkdown(doc, "server");
    } finally {
      tracer.write = undefined;
    }
    const opener = trace.opener;
    const open = opener?.indexOf("{") ?? -1;
    if (opener === undefined || open < 0 || !opener.endsWith("}")) {
      throw new Error(
        `the writer wrote no attributes on the opening line ${JSON.stringify(opener)}`
      );
    }
    return { attributes: opener.slice(open + 1, -1) };
  };

  install(blockSchema);
  return {
    get ready() {
      return ready;
    },
    call(request) {
      const op: unknown = request.op;
      try {
        switch (request.op) {
          case "read":
            return read(request.markdown, request.policy, request.syntax === true);
          case "write":
            return write(request.doc, request.ceiling, request.cap, request.inlineCodeFenceWidth);
          case "writeAttributes":
            return writeAttributes(request.name, request.attributes);
          case "install":
            install(request.blockSchema);
            return {};
          case "withoutHTMLComments":
            return withoutCommentsMeasured(request.value);
          case "tableCodePipes":
            return {
              tableCodePipes: tableCodePipes(
                documentFromJSON(assembly("strict", true).schema, request.doc)
              ),
            };
          default:
            throw new Error(`unknown engine request ${JSON.stringify(op)}`);
        }
      } catch (error) {
        return errorAnswer(error);
      }
    },
  };
}

function errorAnswer(error: unknown): EngineAnswer {
  if (error instanceof Error) {
    return { error: { message: error.message, stack: error.stack ?? "" } };
  }
  return { error: { message: String(error), stack: "" } };
}

/** The strict reader names the line it refuses as `line <n>: ` then the reason
 *  (./paragraph-lines.ts). */
const REFUSED_LINE = /^line (\d+): /;

/** The strict typed-block step's refusal messages: the directive and attribute refusals
 *  (./block-schema.ts), paragraph-line refusals (./paragraph-lines.ts), and definition and unclosed
 *  block refusals (./strict-typed-refusals.ts). A plain Error with another message is a defect. */
const TYPED_REFUSAL =
  /^(?:(?:unknown )?typed block |a footnote definition inside a typed block |line \d+: )/;

/**
 * A parse's throw as the answer it gives. The parse's documented refusals (`parseMarkdown` of
 * ./lib-headless.ts) are a source the schema has no node for, which Milkdown's parser throws as
 * its `parserMatchError`, and the strict reader's directive refusals, which its typed-block step
 * throws as a plain `Error` whose message is the reason, while the remark plugins run and before
 * the document's runner does (`beforeTheDocument`). Anything else is an error: a built-in error
 * such as a `TypeError` is a defect, not a refusal.
 */
function refusalOrError(error: unknown, beforeTheDocument: boolean): EngineAnswer {
  const kind =
    error instanceof Error && "kind" in error && typeof error.kind === "string"
      ? error.kind
      : undefined;
  const refused =
    error instanceof Error &&
    (kind !== undefined ||
      ("code" in error && error.code === "parserMatchError") ||
      (beforeTheDocument &&
        Object.getPrototypeOf(error) === Error.prototype &&
        TYPED_REFUSAL.test(error.message)));
  if (!refused) return errorAnswer(error);
  const line = REFUSED_LINE.exec(error.message)?.[1];
  return {
    refusal: {
      message: error.message,
      ...(line === undefined ? {} : { line: Number(line) }),
      ...(kind === undefined ? {} : { kind }),
    },
  };
}

/** The key under which a write tags the mdast node a block wrote with that block's number. A
 *  symbol survives the copies the writer's passes make with object spread
 *  (./without-empty-texts.ts) and is no field mdast-util-to-markdown reads. */
const BLOCK = Symbol("engine block");

/** The part of an mdast node the host reads, and the tag a write gives it. */
type MdastNode = {
  readonly type: string;
  readonly position?: {
    readonly start: { readonly offset?: number };
    readonly end: { readonly offset?: number };
  };
  readonly children?: readonly MdastNode[];
  [BLOCK]?: number;
  readonly [field: string]: unknown;
};

/** The part of Milkdown's `ParserState` the host reads: its stack, whose top element holds the
 *  nodes built so far for the node it builds, and `toDoc`, an own property it replaces. */
type ParserStateLike = {
  size(): number;
  top(): { readonly content: ProseMirrorNode[] } | undefined;
  toDoc: () => ProseMirrorNode;
};

/** The part of Milkdown's `SerializerState` the host reads: its stack of mdast nodes. */
type SerializerStateLike = {
  size(): number;
  top(): { readonly children?: MdastNode[] } | undefined;
};

type Runner = (...args: unknown[]) => unknown;

type TracedSpec = MarkdownParsedSpec & {
  readonly toMarkdown?: { readonly runner: (...args: never[]) => void };
};

/**
 * The wrappers every assembly's specs and writer handlers go through. They do nothing but call
 * what they wrap unless a read or a write of this host is under way, which is then the one `read`
 * or `write` names: a call is synchronous, so one is under way at most.
 */
class Tracer {
  read: ReadTrace | undefined;
  write: WriteTrace | undefined;
  /** The parser states whose `toDoc` hands their document to the read under way. */
  readonly #watched = new WeakSet<object>();

  readonly wrapSpec = <Spec extends MarkdownParsedSpec>(spec: Spec): Spec => {
    const { parseMarkdown: parse, toMarkdown: write } = spec as TracedSpec;
    return {
      ...spec,
      ...(parse && { parseMarkdown: { ...parse, runner: this.#parseRunner(parse.runner) } }),
      ...(write && { toMarkdown: { ...write, runner: this.#writeRunner(write.runner) } }),
    } as Spec;
  };

  /** The writer's handlers with a `root` that, during a write, wraps each handler of the state it
   *  is handed (`WriteTrace.watch`). */
  readonly wrapHandlers = (handlers: Record<string, Handle>): Record<string, Handle> => {
    const root = handlers.root ?? defaultHandlers.root;
    return {
      ...handlers,
      root: (node, parent, state, info) => {
        const trace = this.write;
        if (trace === undefined) return root(node, parent, state, info);
        trace.watch(state);
        const written = root(node, parent, state, info);
        trace.written = written;
        return written;
      },
    };
  };

  /** A parse runner that records the block it built from its mdast node: the one node the runner
   *  added to the top element of the parser's stack, which it left as it found it. */
  #parseRunner(runner: (...args: never[]) => void): Runner {
    const run = runner as Runner;
    const tracer = this;
    return function (this: unknown, ...args: unknown[]) {
      const trace = tracer.read;
      if (trace === undefined) return run.apply(this, args);
      const state = args[0] as ParserStateLike;
      const node = args[1] as MdastNode;
      if (node.type === "root") {
        trace.enterRoot(node);
        if (trace.syntaxOnly) throw SYNTAX_READ;
        tracer.#watchDocument(state);
      }
      // A strict server read keeps typed content for the service's tree checks, rather than
      // letting Milkdown drop a block whose children do not fit.
      const unchecked = trace.preserveTyped && node.type === "containerDirective";
      const mutable = state as ParserStateLike & ParserStackLike & { closeNode: () => unknown };
      const close = mutable.closeNode;
      if (unchecked) {
        mutable.closeNode = () => {
          closeUnchecked(mutable);
          return mutable;
        };
      }
      const top = state.top();
      const depth = state.size();
      const count = top?.content.length ?? 0;
      let result: unknown;
      try {
        result = run.apply(this, args);
      } finally {
        if (unchecked) mutable.closeNode = close;
      }
      if (top !== undefined && state.size() === depth && state.top() === top) {
        const built = top.content.length === count + 1 ? top.content[count] : undefined;
        if (built?.isBlock) trace.built.set(built, node);
      }
      return result;
    };
  }

  /** Makes `state` hand the document it builds, before block ids and leaf marks rebuild it, to the
   *  read under way: Milkdown's `ParserState.create` calls the state's own `toDoc` property. */
  #watchDocument(state: ParserStateLike): void {
    if (this.#watched.has(state)) return;
    this.#watched.add(state);
    const toDoc = state.toDoc;
    state.toDoc = () => {
      const trace = this.read;
      const doc = trace?.preserveTyped
        ? closeUnchecked(state as ParserStateLike & ParserStackLike)
        : toDoc();
      if (trace !== undefined) trace.raw = doc;
      return doc;
    };
  }

  /** A writer runner that tags the mdast node a block's runner wrote with the block's path. It
   *  calls the runner itself, between the trace's `enter` and `leave`, rather than handing the
   *  trace a closure to call: the serializer's stack holds this frame and the runner's for each
   *  level of a block's nesting, and a closure and its caller would add two more. */
  #writeRunner(runner: (...args: never[]) => void): Runner {
    const run = runner as Runner;
    const tracer = this;
    return function (this: unknown, ...args: unknown[]) {
      const trace = tracer.write;
      const node = args[1];
      if (trace === undefined || !isBlockNode(node)) return run.apply(this, args);
      const state = args[0] as SerializerStateLike;
      trace.enter(state, node);
      let result: unknown;
      try {
        result = run.apply(this, args);
      } catch (error) {
        trace.abandon();
        throw error;
      }
      trace.leave(state);
      return result;
    };
  }
}

/** Whether a writer runner was handed a block node: a mark's runner is handed the mark. */
function isBlockNode(value: unknown): value is ProseMirrorNode {
  return (
    typeof value === "object" && value !== null && "isBlock" in value && value.isBlock === true
  );
}

/** The UTF-16 offset into `text` of the UTF-8 byte offset `bytes`, or `text`'s length where it
 *  holds fewer bytes. */
function utf16Offset(text: string, bytes: number): number {
  let at = 0;
  for (let index = 0; index < text.length; index += 1) {
    if (at >= bytes) return index;
    at += utf8Width(text, index);
  }
  return text.length;
}

/** The fields of an mdast node a syntax node carries where the node has them, its `value` among
 *  them: a text's, a code block's, a code span's, raw HTML's or front matter's characters. */
const SYNTAX_FIELDS = [
  "depth",
  "ordered",
  "start",
  "spread",
  "checked",
  "lang",
  "meta",
  "url",
  "alt",
  "title",
  "name",
  "attributes",
  "label",
  "identifier",
  "align",
  "value",
] as const;

/** The facts a read exposes in UTF-8 bytes. Only their position fields and arrays of positions
 *  change units: fence widths, flags and leading-column counts are not source offsets. */
const SYNTAX_FACTS = [
  "resource",
  "fence",
  "fenceLines",
  "codeSpan",
  "inlineSource",
  "paragraphContinuation",
  "escapes",
  "marker",
  "label",
  "cellDelimiters",
  "quotePrefixes",
  "valueStarts",
] as const;

const SOURCE_OFFSET_FIELDS: Record<string, true> = {
  start: true,
  end: true,
  labelEnd: true,
  openerEnd: true,
  closerStart: true,
  contentStart: true,
  markerEnd: true,
};

function mapSourceFact(fact: unknown, offset: (index: number) => number, copy: boolean): unknown {
  if (Array.isArray(fact)) {
    const result: unknown[] = copy ? new Array(fact.length) : fact;
    for (let index = 0; index < fact.length; index++) {
      const value = fact[index];
      result[index] =
        typeof value === "number" ? offset(value) : mapSourceFact(value, offset, copy);
    }
    return result;
  }
  if (fact !== null && typeof fact === "object") {
    const fields = fact as Record<string, unknown>;
    const result: Record<string, unknown> = copy ? {} : fields;
    for (const key of Object.keys(fields)) {
      const value = fields[key];
      result[key] =
        typeof value === "number"
          ? SOURCE_OFFSET_FIELDS[key] === true
            ? offset(value)
            : value
          : mapSourceFact(value, offset, copy);
    }
    return result;
  }
  return fact;
}

/** What one read records while it parses. */
class ReadTrace {
  /** The mdast node each block the parse built came from. */
  readonly built = new Map<ProseMirrorNode, MdastNode>();
  /** The document the parse built, before block ids and leaf marks rebuild its nodes. */
  raw: ProseMirrorNode | undefined;
  /** The mdast tree the remark plugins left, once the document's runner is handed it. */
  root: MdastNode | undefined;
  syntax: SyntaxNode | undefined;
  /** What the syntax tree weighs, where the read has an element budget. */
  elements: number | undefined;
  /** The UTF-8 byte offset in the markdown read of a UTF-16 offset the parse names, which counts
   *  past the byte order mark the markdown may start with (`leadingMark`). */
  readonly #bytes: (index: number) => number;

  /** The text the tree's offsets count into (`markdownSource`). */
  readonly #source: string;

  readonly #markdown: string;

  constructor(
    markdown: string,
    readonly wantsSyntax: boolean,
    readonly preserveTyped: boolean,
    readonly syntaxOnly: boolean,
    readonly elementBudget?: ElementBudget
  ) {
    this.#markdown = markdown;
    const bytes = utf8Offsets(markdown);
    const mark = leadingMark(markdown);
    this.#bytes = mark === 0 ? bytes : (index) => bytes(index + mark);
    this.#source = markdownSource({ toString: () => markdown });
  }

  /** Takes the tree the remark plugins left. A read with an element budget weighs it here, before
   *  the document is built from it, and refuses markdown that passes the budget, before the
   *  schema refusal a weighed read kept for after the weight (./element-stop.ts). */
  enterRoot(root: MdastNode): void {
    this.root = root;
    const budget = this.elementBudget;
    if (budget !== undefined) {
      const bytes = new TextEncoder().encode(this.#markdown);
      const count = countElements(root, bytes, budget, (node) => {
        const start = node.position?.start.offset;
        const end = node.position?.end.offset;
        const placed = start !== undefined && end !== undefined;
        return {
          from: placed ? this.#bytes(start) : -1,
          to: placed ? this.#bytes(end) : -1,
        };
      });
      if (count.passedAt >= 0) {
        throw readRefusal(JSON.stringify({ at: count.passedAt }), "elements");
      }
      // The service refuses a table's padding before it walks the tree for its other refusals.
      const padding = refusedPadding();
      if (padding !== undefined) throw readRefusal(JSON.stringify(padding), "tablePadding");
      const waiting = waitingRefusal();
      if (waiting !== undefined) throw waiting;
      this.elements = count.weight;
    }
    if (this.wantsSyntax) this.syntax = this.#syntaxOf(root);
  }

  #syntaxOf(node: MdastNode): SyntaxNode {
    const start = node.position?.start.offset;
    const end = node.position?.end.offset;
    const placed = start !== undefined && end !== undefined;
    const syntax: SyntaxNode = {
      type: node.type,
      from: placed ? this.#bytes(start) : -1,
      to: placed ? this.#bytes(end) : -1,
    };
    // A typed block's opening line in the form the document service writes, and whether a fence
    // of its own closes it (`closingFenceOf`), which its place alone does not say.
    if (node.type === "containerDirective" && placed) {
      const opening = openingLineOf(node, this.#source);
      syntax.typedOpening = TYPED_BLOCK_OPENING.test(opening);
      syntax.closed = closingFenceOf(node, this.#source, opening) !== undefined;
    }
    for (const field of SYNTAX_FIELDS) {
      if (node[field] !== undefined) syntax[field] = node[field];
    }
    const data = node.data as Record<string, unknown> | undefined;
    if (data !== undefined) {
      const held: Record<string, unknown> = {};
      for (const fact of SYNTAX_FACTS) {
        if (data[fact] !== undefined) held[fact] = mapSourceFact(data[fact], this.#bytes, true);
      }
      const runs = contentRunsOf(node, this.#bytes);
      if (runs !== undefined) held.contentRuns = runs;
      const directive = data.directive as DirectiveFacts | undefined;
      if (directive !== undefined) {
        held.directive = {
          opening: mapSourceFact(directive.opening, this.#bytes, true),
          ...(directive.closing === undefined
            ? {}
            : { closing: mapSourceFact(directive.closing, this.#bytes, true) }),
        };
        const columns = data.contentColumns as readonly number[];
        const runs: ContentRun[] = [];
        for (let index = 0; index < directive.contentStarts.length; index++) {
          appendContentRun(
            runs,
            this.#bytes(directive.contentStarts[index] as number),
            columns[index] as number
          );
        }
        held.contentRuns = runs;
      }
      if (data.valueLeads !== undefined) held.valueLeads = data.valueLeads;
      if (Object.keys(held).length > 0) syntax.data = held;
    }
    if (node.children !== undefined) {
      syntax.children = node.children.map((child) => this.#syntaxOf(child));
    }
    return syntax;
  }

  /** Each block of the document built from an mdast node carrying a position, in document order.
   *  Block ids and leaf marks change no node's place, so a path into the raw document is a path
   *  into the answered one. */
  blocks(): BlockSpan[] {
    const raw = this.raw;
    if (raw === undefined) throw new Error("the parse handed the host no document");
    const spans: BlockSpan[] = [];
    const visit = (node: ProseMirrorNode, path: number[]): void => {
      node.forEach((child, _offset, index) => {
        if (!child.isBlock) return;
        const childPath = [...path, index];
        const position = this.built.get(child)?.position;
        const start = position?.start.offset;
        const end = position?.end.offset;
        if (start !== undefined && end !== undefined) {
          spans.push({ path: childPath, from: this.#bytes(start), to: this.#bytes(end) });
        }
        if (!child.isTextblock) visit(child, childPath);
      });
    };
    visit(raw, []);
    return spans;
  }
}

/** A ProseMirror node a writer runner is writing, the block of the document it stands for, and
 *  the top of the serializer's stack its runner began on. */
interface Frame {
  /** The document's node it stands for, undefined where a runner wrote one of its own. */
  readonly source: ProseMirrorNode | undefined;
  readonly path: number[] | undefined;
  /** The first child of `source` a child written next may stand for. */
  cursor: number;
  /** The serializer stack's top element, its size and that element's children, as the runner
   *  found them. */
  readonly top: { readonly children?: MdastNode[] } | undefined;
  readonly depth: number;
  readonly count: number;
}

/**
 * Where a block's output stands in the text the writer's `root` handler wrote. Its output begins
 * `head.length` code units before the end of line `line` (1-based), which ends with `head`, and
 * ends `tail` code units before the end of line `lastLine`. A block's own output runs to the end of
 * its last line (tail 0), after the container markers and indentation that open its first line: the
 * handler's output, whose first line is `head`, is what ends that line.
 */
interface Placement {
  readonly line: number;
  readonly head: string;
  readonly lastLine: number;
  readonly tail: number;
}

/** A line break as mdast-util-to-markdown's position tracker counts one. */
const LINE_ENDING = /\r?\n|\r/g;

function lineBreaks(text: string): number {
  let count = 0;
  for (const _ of text.matchAll(LINE_ENDING)) count += 1;
  return count;
}

/** Where the line `lines` line breaks past offset `at` of `text` starts. */
function lineStartPast(text: string, at: number, lines: number): number {
  if (lines === 0) return at;
  const ending = new RegExp(LINE_ENDING.source, "g");
  ending.lastIndex = at;
  let start = at;
  for (let line = 0; line < lines && ending.exec(text) !== null; line++) start = ending.lastIndex;
  return start;
}

function firstLine(text: string): string {
  const end = /\r|\n/.exec(text)?.index;
  return end === undefined ? text : text.slice(0, end);
}

/** The start and end (before its line ending) of each line of `text`. */
function lineBounds(text: string): { readonly starts: number[]; readonly ends: number[] } {
  const starts = [0];
  const ends: number[] = [];
  for (const ending of text.matchAll(LINE_ENDING)) {
    ends.push(ending.index);
    starts.push(ending.index + ending[0].length);
  }
  ends.push(text.length);
  return { starts, ends };
}

/** A part of a writing that the writer is assembling, in UTF-16 units. */
interface Assembling {
  units: number;
}

/** A table the writer is writing: the part it counts, the column of each of its cells, its rows
 *  with the delimiter row the writer adds, the widest cell written so far in each column, and the
 *  sum of those, which every row is padded to at least. */
interface TableWidths {
  readonly part: Assembling;
  readonly columns: Map<object, number>;
  readonly rows: number;
  readonly widths: number[];
  rowWidth: number;
}

/**
 * The output one writing of a write given a ceiling has assembled, held to the ceiling as it
 * grows. mdast-util-to-markdown builds a writing out of the strings its handlers return, which
 * their containers join, so this counts each piece a container joins as the container takes it:
 * each child of a flow and each blank line between two, which the flow's own tracker moves, and
 * each line an indented block writes behind its container's prefix (`indentLines`). A table pads
 * every row to the widest cell of each column, so it counts its rows times the widest cells
 * written so far, before the padded rows are built. The parts under way are disjoint parts of the
 * writing, so their sum is at most the writing's length, and the writing stops (PastTheCeiling) at
 * the piece that takes the sum past the ceiling, before any container joins past it. A leaf's own
 * text, and the syntax a handler writes around what its container joined, count once a container
 * takes them.
 */
class WritingBound {
  readonly #tables: TableWidths[] = [];
  #units = 0;
  /** The flow whose tracker the writer makes next: a flow makes its own before its first child. */
  #flowWithoutTracker: Assembling | undefined;

  constructor(readonly ceiling: number) {}

  /** Counts what the writer of `state`, one writing, assembles. */
  install(state: State): void {
    const flow = state.containerFlow;
    state.containerFlow = (parent, info) =>
      this.#assembling((part) => {
        this.#flowWithoutTracker = part;
        return flow.call(state, parent, info);
      });
    const createTracker = state.createTracker;
    state.createTracker = (info) => {
      const tracker = createTracker(info);
      const part = this.#flowWithoutTracker;
      if (part !== undefined) {
        this.#flowWithoutTracker = undefined;
        const move = tracker.move;
        tracker.move = (value) => {
          const moved = move(value);
          this.#grow(part, moved.length);
          return moved;
        };
      }
      return tracker;
    };
    const indentLines = state.indentLines;
    state.indentLines = (value, map) =>
      this.#assembling((part) =>
        indentLines(value, (line, index, blank) => {
          const written = map(line, index, blank);
          // Each line after the first follows a line ending, a unit at least.
          this.#grow(part, written.length + (index > 0 ? 1 : 0));
          return written;
        })
      );
    const handlers: Record<string, Handle> = state.handlers;
    const table = handlers.table;
    if (table === undefined) return;
    handlers.table = (node: MdastNode, parent, tableState, info) =>
      this.#assembling((part) => {
        const columns = new Map<object, number>();
        for (const row of node.children ?? []) {
          for (const [column, cell] of (row.children ?? []).entries()) columns.set(cell, column);
        }
        const rows = (node.children?.length ?? 0) + 1;
        this.#tables.push({ part, columns, rows, widths: [], rowWidth: 0 });
        try {
          return table(node, parent, tableState, info);
        } finally {
          this.#tables.pop();
        }
      });
  }

  /** Takes `written`, what the writer wrote of `cell`, a cell of the table it is writing. */
  cell(cell: object, written: string): void {
    const table = this.#tables.at(-1);
    const column = table?.columns.get(cell);
    if (table === undefined || column === undefined) return;
    const width = table.widths[column] ?? 0;
    if (written.length <= width) return;
    table.widths[column] = written.length;
    table.rowWidth += written.length - width;
    this.#grow(table.part, table.rows * table.rowWidth - table.part.units);
  }

  #assembling(write: (part: Assembling) => string): string {
    const part: Assembling = { units: 0 };
    try {
      return write(part);
    } finally {
      this.#units -= part.units;
    }
  }

  #grow(part: Assembling, units: number): void {
    part.units += units;
    this.#units += units;
    if (this.#units > this.ceiling) throw new PastTheCeiling(this.ceiling);
  }
}

/** What one write records while it writes `doc`. */
class WriteTrace {
  /** The path of each tagged block, by its number. */
  readonly #paths: number[][] = [];
  /** Where each tagged block's output stands, by its number. */
  readonly #placed: (Placement | undefined)[] = [];
  /** The attributes each tagged typed block's opening line wrote, by its number. */
  readonly #attributes: (readonly WrittenAttribute[] | undefined)[] = [];
  readonly #frames: Frame[] = [];
  /** How many tables the writer's handlers are inside, whose rows and cells it writes itself. */
  #tables = 0;
  /** What each table cell wrote, by the cell's mdast node. */
  readonly #cellText = new Map<object, string>();
  /** The text the `root` handler wrote. */
  written: string | undefined;
  /** The opening line the first typed block wrote under `opening` (`writeAttributes`). */
  opener: string | undefined;

  /** `opening` replaces the name and attributes of the document's first typed block, as its
   *  directive handler is handed them: an attributes write writes raw attributes so. `ceiling`
   *  holds each writing to that many UTF-16 units (`WritingBound`). */
  constructor(
    readonly doc: ProseMirrorNode,
    readonly opening?: { readonly name: string; readonly attributes: Record<string, string> },
    readonly ceiling?: number,
    readonly inlineCodeFenceWidth?: number
  ) {}

  /**
   * Opens the frame of `node`, whose runner writes it next: the block `node` stands for. A runner
   * may write a node it made in place of a child (./empty-list-paragraph.ts writes a list item
   * without its empty first paragraph), so a child stands for its parent's next child that is the
   * same node, else for the next child of its type.
   */
  enter(state: SerializerStateLike, node: ProseMirrorNode): void {
    const parent = this.#frames.at(-1);
    let source: ProseMirrorNode | undefined;
    let path: number[] | undefined;
    if (parent === undefined) {
      if (node === this.doc) {
        source = node;
        path = [];
      }
    } else if (parent.source !== undefined && parent.path !== undefined) {
      const index = standsFor(parent, node);
      if (index !== undefined) {
        source = parent.source.child(index);
        path = [...parent.path, index];
      }
    }
    const top = state.top();
    this.#frames.push({
      source,
      path,
      cursor: 0,
      top,
      depth: state.size(),
      count: top?.children?.length ?? 0,
    });
  }

  /** Closes the frame the last `enter` opened, once its runner wrote the node, and tags the mdast
   *  node the runner added to the top of the serializer's stack with the frame's block. */
  leave(state: SerializerStateLike): void {
    const frame = this.#frames.pop();
    if (frame === undefined) return;
    const { path, top, depth, count } = frame;
    const children = top?.children;
    if (
      path !== undefined &&
      path.length > 0 &&
      state.size() === depth &&
      state.top() === top &&
      children?.length === count + 1
    ) {
      const written: MdastNode = children[count];
      written[BLOCK] = this.#paths.length;
      this.#paths.push(path);
    }
  }

  /** Closes the frame the last `enter` opened, whose runner threw. */
  abandon(): void {
    this.#frames.pop();
  }

  /** Makes the writer's `state`, which mdast-util-to-markdown makes for one write, place each
   *  tagged node it hands to a handler, and record what each table cell writes. A write given a
   *  ceiling holds the writing to it (`WritingBound`). */
  watch(state: State): void {
    setInlineCodeFenceWidth(state, this.inlineCodeFenceWidth);
    state.handle = this.#placing(state.handle, state.handlers);
    const ceiling = writingCeiling(this.ceiling);
    const bound = ceiling === undefined ? undefined : new WritingBound(ceiling);
    bound?.install(state);
    const phrasing = state.containerPhrasing;
    state.containerPhrasing = (parent, info) => {
      const value = phrasing.call(state, parent, info);
      if (parent.type === "tableCell") {
        if (this.#tables > 0) this.#cellText.set(parent, value);
        bound?.cell(parent, value);
      }
      return value;
    };
  }

  /** `handle`, the writer's dispatch of a node to its type's handler, which places each tagged
   *  node: it calls the handler of a tagged node itself, so each level of a block's nesting stands
   *  on the stack as this frame and the handler's, where a wrapper of each handler would stand
   *  between `handle`'s and the handler's. What it places is read once the handler returned
   *  (`#placeWritten`), so this frame holds no more than the call needs. Every other node, and one
   *  no handler takes, goes to `handle`. The dispatch keeps `handlers` where zwitch, which made
   *  `handle`, keeps them: mdast-util-to-markdown's `containerPhrasing` reads the next node's
   *  handler off `state.handle.handlers` to peek at what it writes. */
  #placing(handle: Handle, handlers: Record<string, Handle>): Handle {
    const placing = (node: MdastNode, parent: Parameters<Handle>[1], state: State, info: Info) => {
      const tag = node?.[BLOCK];
      if (tag === undefined || this.#tables > 0 || !Object.hasOwn(handlers, node.type)) {
        return handle(node, parent, state, info);
      }
      const handler = handlers[node.type] as Handle;
      if (
        this.opening !== undefined &&
        node.type === "containerDirective" &&
        this.opener === undefined
      ) {
        return this.#writeOpening(this.opening, handler, node, parent, state, info);
      }
      const line = info.now.line;
      let value: string;
      if (node.type === "table") {
        this.#tables += 1;
        try {
          value = handler(node, parent, state, info);
        } finally {
          this.#tables -= 1;
        }
        this.#placeTable(node, line, value);
      } else {
        value = handler(node, parent, state, info);
      }
      this.#placeWritten(node, tag, line, value);
      return value;
    };
    return Object.assign(placing, { handlers });
  }

  /** Writes the first typed block of an attributes write with `opening`'s name and attributes, and
   *  keeps the opening line it wrote. */
  #writeOpening(
    opening: { readonly name: string; readonly attributes: Record<string, string> },
    handler: Handle,
    node: MdastNode,
    parent: Parameters<Handle>[1],
    state: State,
    info: Info
  ): string {
    // A copy with the node's own tag, which a spread copies with its other own properties.
    const named = { ...node, name: opening.name, attributes: opening.attributes };
    this.opener = "";
    const value = handler(named, parent, state, info);
    this.opener = firstLine(value);
    return value;
  }

  /** Places `node`, tagged `tag`, whose handler wrote `value` from line `line` on. */
  #placeWritten(node: MdastNode, tag: number, line: number, value: string): void {
    if (node.type === "containerDirective") this.#attributes[tag] = openerAttributes(node);
    let start = line;
    let head = firstLine(value);
    if (node.type === "blockquote") {
      // The listing starts a quote at its first line holding more than its marker, where stored
      // index rows start it: the marker-only lines the writer puts ahead of the quote's first
      // block keep that block apart from the paragraph above the quote. A quote of marker-only
      // lines alone starts at its first.
      const blank = /^(?:>[ \t]*(?:\r\n|\r|\n))+/.exec(value)?.[0] ?? "";
      const rest = firstLine(value.slice(blank.length));
      if (blank !== "" && !/^>[ \t]*$/.test(rest)) {
        start += lineBreaks(blank);
        head = rest;
      }
    }
    this.#placed[tag] = {
      line: start,
      head,
      lastLine: line + lineBreaks(value),
      tail: 0,
    };
  }

  #place(node: MdastNode, placement: Placement): void {
    const tag = node[BLOCK];
    if (tag !== undefined) this.#placed[tag] = placement;
  }

  /**
   * Places the rows and cells of `table` from the table handler's output. The formatter copies
   * each cell's recorded text between its padding and pipes, with the delimiter row after the
   * header. Walking those recorded strings also places a cell whose inline HTML holds a line
   * ending; counting one output line per row would not. This tracks a writing, not a reading of
   * table syntax: a writing that reads back as another tree still has its own block spans.
   */
  #placeTable(table: MdastNode, line: number, value: string): void {
    const bounds = lineBounds(value);
    const lineAt = (offset: number): number => {
      let low = 0;
      let high = bounds.starts.length;
      while (low + 1 < high) {
        const middle = (low + high) >>> 1;
        if ((bounds.starts[middle] ?? value.length) <= offset) low = middle;
        else high = middle;
      }
      return low;
    };
    const placement = (from: number, to: number): Placement => {
      const first = lineAt(from);
      const last = lineAt(to);
      return {
        line: line + first,
        head: value.slice(from, bounds.ends[first]),
        lastLine: line + last,
        tail: (bounds.ends[last] ?? value.length) - to,
      };
    };
    let cursor = 0;
    for (const [index, row] of (table.children ?? []).entries()) {
      const rowStart = cursor;
      for (const cell of row.children ?? []) {
        if (value[cursor] !== "|") {
          throw new Error(`the writer wrote no "|" before a cell at offset ${cursor}`);
        }
        const pipe = cursor++;
        while (value[cursor] === " ") cursor++;
        const written = this.#cellText.get(cell) ?? "";
        let start = Math.min(pipe + 2, cursor);
        let end = start;
        if (written !== "") {
          while (!value.startsWith(written, cursor) && cursor > pipe + 1) cursor--;
          if (!value.startsWith(written, cursor)) {
            throw new Error(
              `the writer's table does not hold its recorded cell at offset ${cursor}`
            );
          }
          start = cursor;
          cursor += written.length;
          end = cursor;
          while (value[cursor] === " ") cursor++;
        }
        const place = placement(start, end);
        this.#place(cell, place);
        for (const block of cell.children ?? []) this.#place(block, place);
      }
      // The formatter pads a short row with empty cells of its own, after the recorded ones.
      while (value[cursor] === "|" || value[cursor] === " ") cursor++;
      this.#place(row, placement(rowStart, cursor));
      if (cursor < value.length && value[cursor] !== "\r" && value[cursor] !== "\n") {
        throw new Error(`the writer's table row does not end at offset ${cursor}`);
      }
      if (value[cursor] === "\r") cursor++;
      if (value[cursor] === "\n") cursor++;
      if (index === 0) {
        // The delimiter row holds no document node and no cell text.
        const end = value.indexOf("\n", cursor);
        cursor = end < 0 ? value.length : end + 1;
      }
    }
  }

  /**
   * Every block of the document, in document order, except unidentified blocks inside tables,
   * with where it stands in `markdown`, which the writer made of the text its `root` handler wrote:
   * with a final line ending, and each split surrogate pair's reference joined
   * (`remarkWholeCharacterReferences`), which changes no line. Table padding can make hundreds of
   * thousands of unidentified cells and paragraphs; no caller needs their spans. An identified
   * descendant is still listed, even under an unidentified row or cell. A block that wrote nothing
   * stands empty where its next sibling begins, else where its previous sibling ends, else where
   * its parent begins.
   */
  blocks(markdown: string): BlockSpan[] {
    const written = this.written;
    if (written === undefined) throw new Error("the writer wrote no document the host saw");
    const before = lineBounds(written);
    const after = lineBounds(markdown);
    const bytes = utf8Offsets(markdown);
    const writtenLine = (line: number) =>
      written.slice(before.starts[line - 1], before.ends[line - 1]);
    // The byte offset in `markdown` of the point `fromLineEnd` code units before the end of line
    // `line` of the written text. Where joining a pair changed the line, the join of the line up
    // to that point says where it went: no pair spans a block's start or a cell's edge, which a
    // container marker, a space or a `|` stands beside.
    const offset = (line: number, fromLineEnd: number): number => {
      if (line < 1 || line > before.ends.length || line > after.ends.length) {
        throw new Error(`the writer tracked line ${line} of a text of ${before.ends.length} lines`);
      }
      const tracked = writtenLine(line);
      const final = markdown.slice(after.starts[line - 1], after.ends[line - 1]);
      let column = tracked.length - fromLineEnd;
      if (tracked !== final) {
        if (joinSplitReferences(tracked) !== final) {
          throw new Error(`the writer's line ${line} is not the line it tracked`);
        }
        column = joinSplitReferences(tracked.slice(0, column)).length;
      }
      return bytes((after.starts[line - 1] ?? 0) + column);
    };
    const spans = new Map<string, Omit<BlockSpan, "path">>();
    this.#placed.forEach((placement, tag) => {
      if (placement === undefined) return;
      if (!writtenLine(placement.line).endsWith(placement.head)) {
        throw new Error(`the writer's line ${placement.line} does not end with its block's text`);
      }
      spans.set(this.#paths[tag]?.join(",") ?? "", {
        from: offset(placement.line, placement.head.length),
        to: offset(placement.lastLine, placement.tail),
        ...(this.#attributes[tag] && { attributes: this.#attributes[tag] }),
      });
    });

    const out: BlockSpan[] = [];
    const visit = (
      node: ProseMirrorNode,
      path: number[],
      at: { from: number },
      insideTable: boolean
    ): void => {
      const children: { node: ProseMirrorNode; path: number[] }[] = [];
      node.forEach((child, _offset, index) => {
        if (child.isBlock) children.push({ node: child, path: [...path, index] });
      });
      const direct = children.map((child) => spans.get(child.path.join(",")));
      let previous: { from: number; to: number } | undefined;
      children.forEach((child, index) => {
        let span = direct[index];
        if (span === undefined) {
          const next = direct.slice(index + 1).find((later) => later !== undefined);
          const place = next?.from ?? previous?.to ?? at.from;
          span = { from: place, to: place };
        }
        if (!insideTable || blockIdOf(child.node) !== null) out.push({ path: child.path, ...span });
        previous = span;
        if (!child.node.isTextblock) {
          visit(child.node, child.path, span, insideTable || child.node.type.name === "table");
        }
      });
    };
    visit(this.doc, [], { from: 0 }, false);
    return out;
  }
}

/** The index of the child of `parent`'s document node that `node`, written under it, stands for. */
function standsFor(parent: Frame, node: ProseMirrorNode): number | undefined {
  const source = parent.source;
  if (source === undefined) return undefined;
  let index: number | undefined;
  for (let child = parent.cursor; child < source.childCount; child += 1) {
    if (source.child(child) === node) {
      index = child;
      break;
    }
  }
  if (index === undefined) {
    for (let child = parent.cursor; child < source.childCount; child += 1) {
      if (source.child(child).type === node.type) {
        index = child;
        break;
      }
    }
  }
  if (index !== undefined) parent.cursor = index + 1;
  return index;
}

/** The attributes the directive handler wrote the opening line from, not the ProseMirror attrs:
 *  a typed block's runner has already encoded values, omitted unwritten attributes and supplied
 *  defaults. mdast-util-directive emits `id` first and every other attribute in insertion order,
 *  skipping null and undefined, with the value unchanged before its quoting and escaping. */
function openerAttributes(node: MdastNode): WrittenAttribute[] {
  const attributes = node.attributes as Record<string, string | null | undefined> | undefined;
  if (attributes === undefined) return [];
  const out: WrittenAttribute[] = [];
  const append = (name: string): void => {
    const value = attributes[name];
    if (value !== null && value !== undefined) out.push({ name, value });
  };
  append("id");
  for (const name of Object.keys(attributes)) {
    if (name !== "id") append(name);
  }
  return out;
}

/** Span reads answer source facts in their own bytes. Only offsets move: a compressed content
 *  run's count, stride and column, and a code line's leading-column facts, keep their units. */
function shiftDisplaySyntax(node: SyntaxNode, offset: (index: number) => number): void {
  if (node.from >= 0) node.from = offset(node.from);
  if (node.to >= 0) node.to = offset(node.to);
  const data = node.data as Record<string, unknown> | undefined;
  if (data !== undefined) {
    for (const key of SYNTAX_FACTS) {
      if (data[key] !== undefined) data[key] = mapSourceFact(data[key], offset, false);
    }
    if (data.directive !== undefined) data.directive = mapSourceFact(data.directive, offset, false);
    const runs = data.contentRuns as ContentRun[] | undefined;
    if (runs !== undefined) {
      for (const run of runs) run[0] = offset(run[0]);
    }
  }
  for (const child of node.children ?? []) shiftDisplaySyntax(child, offset);
}
