import { typedBlockIdAttribute } from "@legion/contracts/dispatch-block-ref";
import type { SourceBlock, TextPiece, TextRefusal } from "@legion/contracts/dispatch-editor-text";
import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import { withBlockIds } from "../editor/schema/block-ids.js";
import { withoutUnwrittenMarks } from "../read-back.js";
import type { Reading } from "../server-text.js";
import { putTogether } from "./broken-blocks.js";
import { timestampProblem } from "./go-errors.js";
import type { Cause } from "./messages.js";
import { quoted } from "./quoted.js";
import { readerRefusal, tooManyElements, tooMuchPadding } from "./reader-refusals.js";
import { idsIn } from "./removal.js";
import { EditRefused, invalidOp, type Run } from "./run.js";
import {
  contentRefusal,
  outsideSchema,
  shapeRefusal,
  typedBlockOf,
  typedContentRefusal,
} from "./shape.js";
import { eachBlock, footnotesOf } from "./writing.js";

type Nodes = readonly ProseMirrorNode[];
export type SentPiece = Pick<TextPiece, "markdown" | "place" | "footnotes">;
type Answered = Exclude<Reading, { kind: "refused" }>;

interface Where {
  readonly parent?: string;
  readonly opensDocument: boolean;
  readonly footnotes?: readonly string[];
}

const NOT_A_DOCUMENT = "markdown is not a Proof document";

export function notADocument(field: string | undefined, refusal: Cause): EditRefused {
  if (refusal.wraps === "document too large to store") {
    return new EditRefused({ kind: "error", ...refusal });
  }
  const message = `${NOT_A_DOCUMENT}: ${refusal.message}`;
  const cause: Cause = { wraps: NOT_A_DOCUMENT, message };
  return field === undefined
    ? new EditRefused({ kind: "error", ...cause })
    : invalidOp(field, message, cause);
}

export function repeatedId(id: string): string {
  return `block id ${quoted(id)} would name two blocks; give one of them another id, or omit {${typedBlockIdAttribute(id)}} to have one minted`;
}

export function footnotesFor(run: Run): readonly string[] {
  return [...footnotesOf(run, run.doc), ...run.labels];
}

export type Refuse = (refusal: Cause, refused: Partial<TextRefusal>) => Error;

export function refusedIn(reading: Reading): TextRefusal | undefined {
  return "refused" in reading ? reading.refused : undefined;
}

export function spend(run: Run, piece: SentPiece, reading: Reading, refuse: Refuse): Answered {
  const refused = refusedIn(reading);
  if (refused !== undefined) throw refuse(readerRefusal(run, piece, refused), refused);
  const { limits } = run.request;
  const { elements, cells } = reading.counts;
  if (run.spent.cells + cells > limits.cells) throw refuse(tooMuchPadding(run, piece), {});
  if (run.spent.elements + elements > limits.elements) {
    throw refuse(tooManyElements(run, piece), {});
  }
  run.spent.cells += cells;
  run.spent.elements += elements;
  run.spent.tables += reading.source.filter(({ type }) => type === "table").length;
  return reading as Answered;
}

export function readSent(
  run: Run,
  {
    markdown,
    place,
    footnotes = footnotesFor(run),
  }: Omit<SentPiece, "footnotes"> & Pick<Where, "footnotes">,
  refuse: Refuse
): Answered {
  const piece = { markdown, place, footnotes };
  const [reading] = run.text.readPieces([{ ...piece, source: "sent" }]);
  return spend(run, piece, reading, refuse);
}

function wrongTimestamp(run: Run, source: readonly SourceBlock[]): Cause | undefined {
  for (const { type, attributes = {} } of source) {
    const declared = typedBlockOf(run.schema.nodes[type])?.attributes ?? {};
    for (const [name, value] of Object.entries(attributes)) {
      const problem = declared[name]?.kind === "timestamp" && timestampProblem(value);
      if (!problem) continue;
      return outsideSchema(
        `typed block ${quoted(type)} attribute ${quoted(name)}: must be an RFC 3339 timestamp: ${problem}`
      );
    }
  }
  return undefined;
}

function wrongShape({ schema }: Run, blocks: Nodes, parent: string | undefined): Cause | undefined {
  const document = schema.topNodeType.create();
  const holding = (children: Nodes) => schema.topNodeType.create(null, children);
  if (parent === undefined) return shapeRefusal(document, holding(blocks));
  for (const block of blocks) {
    const admitted = typedBlockOf(block.type)?.parents?.includes(parent);
    const misplaced = admitted ? undefined : contentRefusal(holding([block]));
    const refusal = shapeRefusal(block.copy(), block) ?? misplaced;
    if (refusal !== undefined) return refusal;
  }
  return undefined;
}

function withPlaceOfIndentedCode(
  markdown: string,
  refusal: Cause,
  broken: ReadonlyMap<ProseMirrorNode, readonly SourceBlock[]>
): Cause {
  for (const [block, inside] of broken) {
    if (contentRefusal(block)?.message !== refusal.message) continue;
    const typed = typedBlockOf(block.type);
    const wrong = inside.find(({ type }) => type !== "paragraph");
    if (typed?.content !== "paragraph+" || wrong?.type !== "code_block") return refusal;
    const bytes = new TextEncoder().encode(markdown);
    const decoded = (from: number, to?: number) =>
      new TextDecoder().decode(bytes.subarray(from, to));
    if (/^(?:`{3}|~{3})/.test(decoded(wrong.from, wrong.from + 3))) return refusal;
    const line = decoded(0, wrong.from).split("\n").length;
    return { ...refusal, message: `line ${line}: indented code block: ${refusal.message}` };
  }
  return refusal;
}

function wrongContent(blocks: Nodes): Cause | undefined {
  let refusal: Cause | undefined;
  for (const block of blocks) {
    eachBlock(block, (each) => {
      if (typedBlockOf(each.type)?.waits_on_person) return;
      refusal ??= typedContentRefusal(each);
    });
  }
  return refusal;
}

function wrongIds(blocks: Nodes): Cause | undefined {
  const ids = blocks.flatMap(idsIn);
  const repeated = ids.find((id, index) => ids.indexOf(id, index + 1) !== -1);
  return repeated === undefined ? undefined : outsideSchema(repeatedId(repeated));
}

function withoutServerState(block: ProseMirrorNode): ProseMirrorNode {
  if (block.isTextblock || block.isLeaf) return block;
  const declared = Object.entries(typedBlockOf(block.type)?.attributes ?? {});
  const attrs = { ...block.attrs };
  for (const [name, { server }] of declared) if (server) delete attrs[name];
  return block.type.create(attrs, block.children.map(withoutServerState), block.marks);
}

interface ReadFragment {
  readonly blocks: Nodes;
  readonly ids: readonly string[];
}

export function readFragment(
  run: Run,
  markdown: string,
  { parent, opensDocument, footnotes }: Where,
  field: string | undefined
): ReadFragment {
  const reading = readSent(
    run,
    { markdown, place: opensDocument ? "opening" : "inside", ...(footnotes && { footnotes }) },
    (refusal) => notADocument(field, refusal)
  );
  const { blocks, broken } =
    reading.broken.length === 0
      ? { blocks: reading.blocks, broken: new Map() }
      : putTogether(run, reading.blocks, reading.source);
  const misshapen = wrongShape(run, blocks, parent);
  const refusal =
    wrongTimestamp(run, reading.source) ??
    (misshapen && withPlaceOfIndentedCode(markdown, misshapen, broken)) ??
    wrongContent(blocks) ??
    wrongIds(blocks);
  if (refusal !== undefined) throw notADocument(field, refusal);
  const fragment = run.schema.topNodeType.create(
    null,
    blocks.map((block) => withoutServerState(withoutUnwrittenMarks(block)))
  );
  run.read = withBlockIds(fragment, () => run.freshId()).children;
  return { blocks: run.read, ids: blocks.flatMap(idsIn) };
}
