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

type Parse = (markdown: string) => ProseMirrorNode;

type Create = (schema: Schema, remark: unknown) => Parse;

const parserStates = ParserState as unknown as { create: Create };

export type LiveReading = { readonly tree: DocumentJSON } | { readonly err: string };

function stamp(n: number): string {
  return `b-${String(n).padStart(6, "0")}`;
}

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

interface PasteStages {
  readonly hardBreaks: readonly DocumentJSON[];
  readonly dom: {
    readonly openStart: number;
    readonly openEnd: number;
    readonly content: readonly DocumentJSON[];
  };
  readonly placed: DocumentJSON;
}

export type PasteOutcome =
  | { readonly stages: PasteStages }
  | { readonly refused: string; readonly unchanged: boolean };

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

export interface PasteDifference {
  readonly transform: string;
  readonly path: string;
  readonly before: unknown;
  readonly after: unknown;
}

const EDITORS_OWN = "(the editor's own)";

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

function collectBlockIds(node: DocumentJSON, into: Set<unknown>): void {
  const id = node.attrs?.[BLOCK_ID_ATTR];
  if (id !== undefined && id !== null) into.add(id);
  for (const child of node.content ?? []) collectBlockIds(child, into);
}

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
