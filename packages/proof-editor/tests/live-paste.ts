/**
 * The live editor's own reading of Markdown, and what its plain-text paste does to that reading,
 * step by step. tests/task-form-paste.test.ts holds the editor to the trees pmdoc's generator
 * records for the task form's fixtures, and the generator makes those trees with this module
 * (packages/envoy/internal/dispatch/pmdoc/gen): gen/gen.ts reads the head's editor through it and
 * records what each step of a paste changes, and gen/capture-main-live.ts copies it into a
 * checkout of the pinned `main`, so that it reads that checkout's own editor.
 *
 * Nothing here sets the editor's block-id generator: a reading stamps ids of its own
 * (`withLiveReader`), and a caller that compares the ids two pastes stamp sets the generator around
 * both (`setBlockIdGenerator`).
 */
import {
  DOMParser,
  DOMSerializer,
  type Fragment,
  type Node as ProseMirrorNode,
  type Schema,
  type Slice,
} from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import { ParserState } from "@milkdown/transformer";
import { assertCreatable, type BlockSchema } from "../src/block-schema";
import { type DocumentJSON, documentFromJSON } from "../src/document-json";
import { BLOCK_ID_ATTR, withBlockIds } from "../src/editor/schema/block-ids";
import { withoutLeafMarks } from "../src/editor/schema/leaf-marks";
import { withMarksEditor } from "./marks-editor";
import { pastePlainText, withHTMLElementGlobal } from "./paste";

/** A parser `ParserState.create` builds: one remark processor over one schema. */
type Parse = (markdown: string) => ProseMirrorNode;

/** `ParserState.create`'s shape. */
type Create = (schema: Schema, remark: unknown) => Parse;

/** `ParserState.create`, which Milkdown's parser plugin calls as an editor boots, over the editor's
 *  schema and remark processor. It is a field of the class, so a construction can run with it
 *  wrapped and then have it back. */
const parserStates = ParserState as unknown as { create: Create };

/** The live editor's reading of a text: its document, or the refusal of its parse. */
export type LiveReading = { readonly tree: DocumentJSON } | { readonly err: string };

/** The id a reading stamps on the `n`th block its parse leaves without one, in document order: the
 *  ids pmdoc's generator stamps on `pm_json`. */
function stamp(n: number): string {
  return `b-${String(n).padStart(6, "0")}`;
}

/**
 * Runs `run` with the live editor's parse of a text/plain paste and of a suggestion's accept
 * (`parserCtx`), which reads a soft break as a hard break drawn as a space
 * (`hardbreak{isInline: true}`). That parse is the parser Milkdown builds over the editor's remark
 * processor as the editor boots - the one built over the editor's own schema, since
 * tests/marks-editor.ts builds the headless engine's parser for its seed first - read as
 * src/lib.ts's `installSelfHealingParser` and `installCreationGate` read it: `withoutLeafMarks`,
 * then `assertCreatable`, with the parser built again after a parse that throws. The editor stays
 * up while `run` reads, since the parse's typed-block step reads the editor's schema. Each block
 * the parse leaves without an id takes the next of `b-000001`, `b-000002`, … (`withBlockIds`).
 */
export async function withLiveReader<T>(
  blockSchema: BlockSchema,
  run: (read: (markdown: string) => LiveReading) => T | Promise<T>
): Promise<T> {
  const { create } = parserStates;
  const built: { schema: Schema; remark: unknown; parse: Parse }[] = [];
  parserStates.create = (schema, remark) => {
    const parse = create(schema, remark);
    built.push({ schema, remark, parse });
    return parse;
  };
  const answer: { value?: { readonly answered: T } } = {};
  try {
    await withMarksEditor(
      "",
      async ({ view }) => {
        parserStates.create = create;
        const own = built.filter(({ schema }) => schema === view.state.schema);
        if (own.length !== 1) {
          throw new Error(
            `UNKNOWN: the live editor built ${own.length} parsers over its schema, not the one parserCtx holds`
          );
        }
        const [{ schema, remark }] = own;
        let { parse } = own[0];
        const read = (markdown: string): LiveReading => {
          let parsed: ProseMirrorNode;
          try {
            parsed = parse(markdown);
          } catch (error) {
            parse = create(schema, remark);
            return { err: String(error) };
          }
          const doc = withoutLeafMarks(parsed);
          try {
            assertCreatable(blockSchema, doc.content);
          } catch (error) {
            return { err: String(error) };
          }
          let stamped = 0;
          return { tree: withBlockIds(doc, () => stamp(++stamped)).toJSON() as DocumentJSON };
        };
        answer.value = { answered: await run(read) };
      },
      { blockSchema }
    );
  } finally {
    parserStates.create = create;
  }
  if (answer.value === undefined) throw new Error("UNKNOWN: the live editor read nothing");
  return answer.value.answered;
}

/**
 * `tree`, a reading `withLiveReader` stamped, as the editor's parse hands it to a paste: each id
 * the reading stamped on a block the parse left without one (`b-000001`, `b-000002`, … in
 * document order) is null again, and an id the text names, a typed block's `#id`, stays.
 */
export function unstamped(tree: DocumentJSON): DocumentJSON {
  let next = 1;
  const visit = (node: DocumentJSON): DocumentJSON => {
    const copy: DocumentJSON =
      node.attrs?.[BLOCK_ID_ATTR] === stamp(next)
        ? { ...node, attrs: { ...node.attrs, [BLOCK_ID_ATTR]: null } }
        : node;
    if (copy !== node) next += 1;
    return node.content === undefined ? copy : { ...copy, content: node.content.map(visit) };
  };
  return visit(tree);
}

/** What a text/plain paste does to the editor's parse of the text, step by step
 *  (src/clipboard-paste.ts). */
interface PasteStages {
  /** The parse's content as `withHardBreaks` hands it to `DOMSerializer.serializeFragment`. */
  readonly hardBreaks: readonly DocumentJSON[];
  /** The slice `DOMParser.parseSlice` reads back from that DOM. */
  readonly dom: {
    readonly openStart: number;
    readonly openEnd: number;
    readonly content: readonly DocumentJSON[];
  };
  /** The document once that slice, opened by `Slice.maxOpen`, has replaced the empty document's
   *  selection (`replaceSelection`), with the transactions the editor appends to it. */
  readonly placed: DocumentJSON;
}

/** A paste's steps, or the refusal of its parse and whether the document stayed as it was. */
export type PasteOutcome =
  | { readonly stages: PasteStages }
  | { readonly refused: string; readonly unchanged: boolean };

/**
 * Pastes `markdown` as text/plain into an empty live editor built for `blockSchema`, through the
 * editor's own paste handler (tests/paste.ts), and answers each step. Given `parsed`, the parser
 * the editor boots with answers that tree for `markdown`, so that every step after the parse is
 * the editor's own, unchanged: the parser's wrappers, `withHardBreaks`, the DOM round trip,
 * `Slice.maxOpen` and the placing.
 */
export async function pasteStages(
  blockSchema: BlockSchema,
  markdown: string,
  parsed?: DocumentJSON
): Promise<PasteOutcome> {
  const { create } = parserStates;
  if (parsed !== undefined) {
    parserStates.create = (schema, remark) => {
      const parse = create(schema, remark);
      return (text) => (text === markdown ? documentFromJSON(schema, parsed) : parse(text));
    };
  }
  const answer: { outcome?: PasteOutcome } = {};
  try {
    await withMarksEditor(
      "",
      ({ view }) => {
        parserStates.create = create;
        answer.outcome = pasteObserved(view, markdown);
      },
      { blockSchema }
    );
  } finally {
    parserStates.create = create;
  }
  if (answer.outcome === undefined) throw new Error("UNKNOWN: the live editor pasted nothing");
  return answer.outcome;
}

/** Pastes `markdown` into `view` as text/plain, and answers what each step of the paste made. */
function pasteObserved(view: EditorView, markdown: string): PasteOutcome {
  const serialized: Fragment[] = [];
  const read: Slice[] = [];
  const { serializeFragment } = DOMSerializer.prototype;
  const { parseSlice } = DOMParser.prototype;
  DOMSerializer.prototype.serializeFragment = function (
    this: DOMSerializer,
    ...args: Parameters<typeof serializeFragment>
  ) {
    serialized.push(args[0]);
    return serializeFragment.apply(this, args);
  };
  DOMParser.prototype.parseSlice = function (
    this: DOMParser,
    ...args: Parameters<typeof parseSlice>
  ) {
    const slice = parseSlice.apply(this, args);
    read.push(slice);
    return slice;
  };
  const before = view.state.doc;
  try {
    withHTMLElementGlobal(() => pastePlainText(view, markdown));
  } catch (error) {
    return { refused: String(error), unchanged: view.state.doc.eq(before) };
  } finally {
    DOMSerializer.prototype.serializeFragment = serializeFragment;
    DOMParser.prototype.parseSlice = parseSlice;
  }
  // The plain-text parse goes through the DOM and back before anything is placed, so the paste's
  // own round trip is the first of each.
  const [hardBreaks] = serialized;
  const [dom] = read;
  if (hardBreaks === undefined || dom === undefined) {
    throw new Error("UNKNOWN: the paste ran no DOM round trip of its parse");
  }
  return {
    stages: {
      hardBreaks: (hardBreaks.toJSON() as DocumentJSON[] | null) ?? [],
      dom: {
        openStart: dom.openStart,
        openEnd: dom.openEnd,
        content: (dom.content.toJSON() as DocumentJSON[] | null) ?? [],
      },
      placed: view.state.doc.toJSON() as DocumentJSON,
    },
  };
}

/** One difference a step of a paste makes: the step, where in the tree, and what it held before and
 *  after the step. */
export interface PasteDifference {
  readonly transform: string;
  readonly path: string;
  readonly before: unknown;
  readonly after: unknown;
}

/** A block id of the placed document that the DOM round trip did not carry from the parse. */
const EDITORS_OWN = "(the editor's own)";

/**
 * Each difference each step of a paste made, from `parsed`, the tree the parse handed it, to the
 * document it placed: `withHardBreaks`, then the DOM round trip, then `Slice.maxOpen` and
 * `replaceSelection`, each in document order. A block id that the parse leaves out, and so the DOM
 * round trip does not carry, is the editor's own once the paste is placed - its block-id plugin
 * stamps such a block, and a paste into the empty document's paragraph keeps that paragraph's - so
 * it is written `(the editor's own)` whatever it is, and its arrival is no difference; an id the
 * parse carries, a typed block's `#id`, is compared at each step.
 */
export function pasteDifferences(parsed: DocumentJSON, stages: PasteStages): PasteDifference[] {
  const { hardBreaks, dom, placed } = stages;
  const carried = new Set<unknown>();
  for (const node of dom.content) collectBlockIds(node, carried);
  const steps: [string, readonly DocumentJSON[], readonly DocumentJSON[]][] = [
    ["withHardBreaks", parsed.content ?? [], hardBreaks],
    ["DOMSerializer.serializeFragment, DOMParser.parseSlice", hardBreaks, dom.content],
    ["Slice.maxOpen, replaceSelection", dom.content, editorsOwn(placed, carried).content ?? []],
  ];
  const differences: PasteDifference[] = [];
  for (const [transform, before, after] of steps) {
    compareContent(transform, "content", before, after, differences);
  }
  return differences;
}

/** Adds each block id `node` holds to `into`. */
function collectBlockIds(node: DocumentJSON, into: Set<unknown>): void {
  const id = node.attrs?.[BLOCK_ID_ATTR];
  if (id !== undefined && id !== null) into.add(id);
  for (const child of node.content ?? []) collectBlockIds(child, into);
}

/** `node` with each block id that `carried` does not hold written `(the editor's own)`. */
function editorsOwn(node: DocumentJSON, carried: ReadonlySet<unknown>): DocumentJSON {
  const id = node.attrs?.[BLOCK_ID_ATTR];
  const copy: DocumentJSON =
    id === undefined || id === null || carried.has(id)
      ? node
      : { ...node, attrs: { ...node.attrs, [BLOCK_ID_ATTR]: EDITORS_OWN } };
  return node.content === undefined
    ? copy
    : { ...copy, content: node.content.map((child) => editorsOwn(child, carried)) };
}

/** Adds to `into` each difference between `before` and `after`, two lists of nodes at `path`: the
 *  whole lists where they hold a different number of nodes, else each node's. */
function compareContent(
  transform: string,
  path: string,
  before: readonly DocumentJSON[],
  after: readonly DocumentJSON[],
  into: PasteDifference[]
): void {
  if (before.length !== after.length) {
    into.push({ transform, path, before, after });
    return;
  }
  for (const [index, node] of before.entries()) {
    compareNode(transform, `${path}.${index}`, node, after[index], into);
  }
}

/** Adds to `into` each difference between two nodes at `path`: the whole nodes where their types
 *  differ, else each attribute, the text, the marks and the content that differ. */
function compareNode(
  transform: string,
  path: string,
  before: DocumentJSON,
  after: DocumentJSON,
  into: PasteDifference[]
): void {
  if (before.type !== after.type) {
    into.push({ transform, path, before, after });
    return;
  }
  const names = new Set([...Object.keys(before.attrs ?? {}), ...Object.keys(after.attrs ?? {})]);
  for (const name of [...names].sort()) {
    const was = before.attrs?.[name] ?? null;
    const is = after.attrs?.[name] ?? null;
    if (name === BLOCK_ID_ATTR && was === null && is === EDITORS_OWN) continue;
    if (!Bun.deepEquals(was, is)) {
      into.push({ transform, path: `${path}.attrs.${name}`, before: was, after: is });
    }
  }
  if ((before.text ?? null) !== (after.text ?? null)) {
    into.push({
      transform,
      path: `${path}.text`,
      before: before.text ?? null,
      after: after.text ?? null,
    });
  }
  if (!Bun.deepEquals(before.marks ?? [], after.marks ?? [])) {
    into.push({
      transform,
      path: `${path}.marks`,
      before: before.marks ?? [],
      after: after.marks ?? [],
    });
  }
  compareContent(transform, `${path}.content`, before.content ?? [], after.content ?? [], into);
}
