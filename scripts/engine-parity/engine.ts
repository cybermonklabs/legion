// engine.ts - the one module through which the parity run reaches the editor's engine.
//
// Every engine call of the run goes through createParityEngine, so moving from the headless entry
// point to the server's engine host is a change of this file alone. The answers have the host's
// shape: a read is {doc, blocks?, syntax?}, {refusal} or {unsupported}, and a write is
// {markdown, blocks?} or {refusal}. Offsets in `blocks` are UTF-8 byte offsets into the Markdown,
// the unit pmdoc's source facts count in, each block at any depth in document order, with its path
// of child indexes from the document.
//
// With `kind` "auto" the host (packages/proof-editor/src/engine-host.ts, createEngineHost) is used
// where the engine's tree holds it, and the headless entry point (createHeadlessProof) otherwise.
// The headless entry point gives no source facts, so its answers carry no `blocks`, and it has no
// policy that reads no front matter, which it answers as {unsupported}.
import { existsSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import type { Node as ProseMirrorNode, Schema } from "prosemirror-model";

export type SoftBreaks = "space" | "line" | "inline";
export type RawHtml = "refuse" | "text";
export type TypedBlocks = "strict" | "readOnly" | "live" | "none";

export interface ReadPolicy {
  softBreaks: SoftBreaks;
  rawHtml: RawHtml;
  typedBlocks: TypedBlocks;
  mintIds: boolean;
  /** False reads a leading `---` block as ordinary Markdown, as a fragment written after a
   *  document's start is read. Absent means true. */
  frontMatter?: boolean;
  /** Latest and Version trim block HTML's terminal line feeds; Body keeps its own HTML policy. */
  displayHTML?: boolean;
  displayMisplaced?: boolean;
  /** Only the host can return parser-native source places before schema conversion. */
  syntaxOnly?: boolean;
}

const display: ReadPolicy = {
  softBreaks: "space",
  rawHtml: "refuse",
  typedBlocks: "readOnly",
  mintIds: false,
  displayHTML: true,
  displayMisplaced: true,
};
export const DISPLAY_POLICIES: Record<string, ReadPolicy> = {
  display_latest: display,
  display_version: { ...display, typedBlocks: "live" },
  display_body: { ...display, rawHtml: "text", displayHTML: false },
};

export interface JSONMark {
  type: string;
  attrs?: Record<string, unknown>;
}

export interface JSONNode {
  type: string;
  attrs?: Record<string, unknown>;
  content?: JSONNode[];
  text?: string;
  marks?: JSONMark[];
}

export interface BlockSpan {
  path: number[];
  from: number;
  to: number;
}

export type ReadAnswer =
  | { doc: JSONNode; blocks?: BlockSpan[]; syntax?: unknown }
  | { refusal: string }
  | { unsupported: string };

export type WriteAnswer = { markdown: string; blocks?: BlockSpan[] } | { refusal: string };

export interface ParityEngine {
  readonly kind: "host" | "headless";
  /** The editor's schema, for attribute defaults and for building a document from JSON. */
  readonly schema: Schema;
  read(markdown: string, policy: ReadPolicy, syntax?: boolean): ReadAnswer;
  write(doc: JSONNode): WriteAnswer;
}

/** The block schema the document service serves and the editor is built with. */
export function readBlockSchema(root: string): unknown {
  return JSON.parse(
    readFileSync(join(root, "packages/envoy/internal/dispatch/pmdoc/schema/blocks.json"), "utf8")
  );
}

interface HeadlessEditor {
  schema: Schema;
  parseMarkdown(
    markdown: string,
    softBreaks?: SoftBreaks,
    rawHtml?: RawHtml,
    mintIds?: boolean,
    options?: { displayHTML?: boolean; displayMisplaced?: boolean }
  ): ProseMirrorNode;
  serializeMarkdown(doc: ProseMirrorNode): string;
}

type HeadlessFactory = (options: {
  blockSchema?: unknown;
  readOnly?: boolean;
  typedBlocks?: "live";
  blockId?: () => string;
  inlineBound?: boolean;
}) => Promise<HeadlessEditor>;

interface EngineHost {
  readonly ready: Promise<void>;
  call(request: unknown): Record<string, unknown>;
}

/** A host answer as the run's shape: the host's refusal `{message, line?, kind?}` and its error
 *  `{message, stack}` are each their message, so a refusal compares by its words as the headless
 *  entry point's thrown message does. A head before the host's structured refusal answers the
 *  message alone. */
function hostAnswer<Answer>(answer: Record<string, unknown>): Answer | { refusal: string } {
  const message = (value: unknown) =>
    typeof value === "object" && value !== null && "message" in value
      ? String(value.message)
      : String(value);
  if ("error" in answer) return { refusal: `host error: ${message(answer.error)}` };
  if ("refusal" in answer) return { refusal: message(answer.refusal) };
  return answer as Answer;
}

/** `doc` with each block id that `markdown` does not hold renamed, in document order, to the
 *  run's counter: the host mints random ids, which no two runs or readers mint alike, while the
 *  comparison holds every id of that counter as one (compare.ts, MINTED). An id the Markdown
 *  names is kept. */
function renumberMinted(doc: JSONNode, markdown: string): JSONNode {
  let minted = 0;
  const walk = (node: JSONNode): JSONNode => {
    const id = node.attrs?.blockId;
    const attrs =
      typeof id === "string" && !markdown.includes(id)
        ? { ...node.attrs, blockId: `engine-minted-${String(++minted).padStart(6, "0")}` }
        : node.attrs;
    return {
      ...node,
      ...(attrs === undefined ? {} : { attrs }),
      ...(node.content === undefined ? {} : { content: node.content.map(walk) }),
    };
  };
  return walk(doc);
}

export async function createParityEngine(
  tree: string,
  kind: "auto" | "host" | "headless" = "auto"
): Promise<ParityEngine> {
  const root = resolve(tree);
  const blockSchema = readBlockSchema(root);
  // The engine is the tree `root` names - the head under test, which the run picks - so its
  // modules are imported from that path at run time and cannot be static imports of this file.
  const headless = (await import(join(root, "packages/proof-editor/src/lib-headless.ts")))
    .createHeadlessProof as HeadlessFactory;
  // Each read mints its blocks' ids from a counter restarted for it, so two runs answer the same
  // bytes; the dumps drop every id the read text does not hold.
  let minted = 0;
  const blockId = () => `engine-minted-${String(++minted).padStart(6, "0")}`;
  const strict = await headless({ blockSchema, blockId });
  const hostPath = join(root, "packages/proof-editor/src/engine-host.ts");
  if (kind === "host" || (kind === "auto" && existsSync(hostPath))) {
    const host = (await import(hostPath)).createEngineHost(blockSchema) as EngineHost;
    await host.ready;
    return {
      kind: "host",
      schema: strict.schema,
      read(markdown, { frontMatter, ...policy }, syntax) {
        if (frontMatter === false) return { unsupported: "front matter off" };
        const answer = hostAnswer<ReadAnswer>(host.call({ op: "read", markdown, policy, syntax }));
        return "doc" in answer ? { ...answer, doc: renumberMinted(answer.doc, markdown) } : answer;
      },
      write: (doc) => hostAnswer<WriteAnswer>(host.call({ op: "write", doc })),
    };
  }
  const editors: Record<TypedBlocks, HeadlessEditor> = {
    strict,
    readOnly: await headless({ blockSchema, readOnly: true, blockId, inlineBound: true }),
    live: await headless({ blockSchema, typedBlocks: "live", blockId, inlineBound: true }),
    none: await headless({ blockId }),
  };
  // A document to write is built as the editor and the host build one from JSON
  // (documentFromJSON, node by node with each type's create), not with Node.fromJSON, which also
  // checks each attribute's declared type and refuses the null image title the engine's own
  // parse holds.
  const documentFromJSON = (await import(join(root, "packages/proof-editor/src/document-json.ts")))
    .documentFromJSON as (schema: Schema, json: JSONNode) => ProseMirrorNode;
  return {
    kind: "headless",
    schema: strict.schema,
    read(markdown, policy) {
      if (policy.frontMatter === false) return { unsupported: "front matter off" };
      if (policy.syntaxOnly) return { unsupported: "the headless entry gives no syntax tree" };
      minted = 0;
      try {
        const doc = editors[policy.typedBlocks].parseMarkdown(
          markdown,
          policy.softBreaks,
          policy.rawHtml,
          policy.mintIds,
          { displayHTML: policy.displayHTML, displayMisplaced: policy.displayMisplaced }
        );
        return { doc: doc.toJSON() as JSONNode };
      } catch (error) {
        return { refusal: error instanceof Error ? error.message : String(error) };
      }
    },
    write(doc) {
      try {
        return { markdown: strict.serializeMarkdown(documentFromJSON(strict.schema, doc)) };
      } catch (error) {
        return { refusal: error instanceof Error ? error.message : String(error) };
      }
    },
  };
}
