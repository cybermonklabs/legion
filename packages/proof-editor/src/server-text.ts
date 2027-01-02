import type {
  BlockOffset,
  TextContext,
  TextCounts,
  TextPiece,
  TextPlace,
  TextReading,
  TextRun,
  TextWriting,
} from "@legion/contracts/dispatch-editor-text";
import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { BlockSchema } from "./block-schema.js";
import { BLOCK_ID_ATTR, blockIdOf, isIdentifiedBlock } from "./editor/schema/block-ids.js";
import { createHeadlessProof, type HeadlessProofEditor } from "./lib-headless.js";
import { labelKey, PieceReader, refusalReason, STAND_IN } from "./piece-reader.js";
import { asWritten, firstMisread } from "./read-back.js";
import { ServerWriting } from "./server-writing.js";
import { utf8Offsets } from "./utf8-offsets.js";
import { placesOfBlocks, withNamedBlocks } from "./written-blocks.js";

export type Piece = TextPiece;
export type Place = TextPlace;
export type Reading = TextReading<ProseMirrorNode>;
export type Run = TextRun<ProseMirrorNode>;
export type Writing = TextWriting<ProseMirrorNode>;

export interface ServerText {
  readonly editor: HeadlessProofEditor;
  readPieces(pieces: readonly Piece[]): readonly Reading[];
  writeRuns(runs: readonly Run[]): readonly Writing[];
  countsOf(markdown: string, place: Place): TextCounts;
}

function endedOnce(markdown: string): string {
  let end = markdown.length;
  while (markdown[end - 1] === "\n") end--;
  return end === 0 ? "" : `${markdown.slice(0, end)}\n`;
}

function labelsBeside(blocks: readonly ProseMirrorNode[], labels: readonly string[] = []) {
  const held = new Set<string>();
  const note = (node: ProseMirrorNode) => {
    if (node.type.name === "footnote_definition") held.add(labelKey(node.attrs.label));
    return !node.isTextblock;
  };
  for (const block of blocks) {
    note(block);
    block.descendants(note);
  }
  return labels.filter((label) => {
    const key = labelKey(label);
    if (held.has(key)) return false;
    held.add(key);
    return true;
  });
}

function namedByPath(block: ProseMirrorNode, path: string): ProseMirrorNode {
  const { type, attrs, marks } = block;
  const named = isIdentifiedBlock(block)
    ? { ...attrs, [BLOCK_ID_ATTR]: blockIdOf(block) ?? path }
    : attrs;
  const content = block.isTextblock
    ? block.content
    : block.children.map((child, index) => namedByPath(child, `${path}.${index}`));
  return type.create(named, content, marks);
}

function isEmptyParagraph(block: ProseMirrorNode): boolean {
  return block.type.name === "paragraph" && block.childCount === 0;
}

function couldOpenFrontMatter(
  blocks: readonly ProseMirrorNode[],
  place: Place,
  written: string
): boolean {
  if (blocks[0].type.name !== "hr" || place === "inside") return false;
  const holdsAContainer = blocks.some(
    ({ type }) => !type.isLeaf && !type.isTextblock && type.name !== "table"
  );
  return place === "opening" || holdsAContainer || /\n---[ \t]*(?:\n|$)/.test(written);
}

function checkContext(
  { place, footnotes = [] }: TextContext,
  before: readonly unknown[] = []
): void {
  if (place !== "inside" && before.length > 0) {
    throw new TypeError("no block stands before the start of the document");
  }
  if (place === "whole" && footnotes.length > 0) {
    throw new TypeError("a whole document has no footnotes outside it");
  }
}

function lacksTypedId({ source }: Reading): boolean {
  return source.some(({ attributes, id }) => attributes !== undefined && id === null);
}

interface Source {
  readonly markdown: string | undefined;
  readonly counts: TextCounts;
}

type WrittenRun = Extract<Writing, { kind: "written" }>;
type SpelledRun = Pick<WrittenRun, "kind" | "markdown" | "starts" | "offsets">;

interface RunInPlace {
  readonly blocks: readonly ProseMirrorNode[];
  readonly place: Place;
  readonly lead: number;
}

class ServerTextEditor implements ServerText {
  readonly editor: HeadlessProofEditor;
  readonly #writing: ServerWriting;
  readonly #reader: PieceReader;

  constructor(editor: HeadlessProofEditor, writing: ServerWriting, reader: PieceReader) {
    this.editor = editor;
    this.#writing = writing;
    this.#reader = reader;
  }

  readPieces(pieces: readonly Piece[]): readonly Reading[] {
    return pieces.map((piece) => {
      checkContext(piece);
      const reading = this.#reader.read(this.editor, piece);
      if (!piece.writeBack || reading.kind !== "answered" || lacksTypedId(reading)) return reading;
      const { blocks, counts, links } = reading;
      const { place, footnotes } = piece;
      const markdown = links ? undefined : endedOnce(piece.markdown);
      const written = this.#written({ blocks, place, footnotes }, { markdown, counts });
      return { ...reading, written };
    });
  }

  countsOf(markdown: string, place: Place): TextCounts {
    return this.#reader.countsOf(markdown, place);
  }

  writeRuns(runs: readonly Run[]): readonly Writing[] {
    return runs.map((run) => {
      checkContext(run, run.before);
      return this.#written(run);
    });
  }

  #written(run: Run, source?: Source): Writing {
    try {
      return this.#write(run, source);
    } catch (error) {
      return { kind: "refused", reason: refusalReason(error) };
    }
  }

  #write(run: Run, source?: Source): Writing {
    const { place, footnotes, before, everyEscape, readBack } = run;
    const blocks = run.blocks.map(asWritten);
    const named =
      source === undefined ? blocks : blocks.map((block, index) => namedByPath(block, `/${index}`));
    const nothing = blocks.length === 0;
    if (nothing || (place !== "whole" && blocks.length === 1 && isEmptyParagraph(blocks[0]))) {
      const starts = blocks.map(() => 0);
      const offsets = named.flatMap((block): BlockOffset[] => {
        const id = blockIdOf(block);
        return id === null ? [] : [{ id, type: block.type.name, from: 0, to: 0 }];
      });
      const counts = this.countsOf("", place);
      const read = readBack ? { read: blocks } : {};
      return { kind: "written", markdown: "", starts, offsets, same: true, counts, ...read };
    }
    const lead = place === "inside" ? this.#standInsBefore(before) : [];
    const beside = labelsBeside(blocks, footnotes);
    const { paragraph, footnote_definition } = this.editor.schema.nodes;
    const definitions = beside.map((label) =>
      footnote_definition.create({ label }, paragraph.create(null, this.#standInText()))
    );
    const around = this.#documentOf([...lead, ...named, ...definitions]);
    const placed = { blocks, place, lead: lead.length };
    const write = () => this.#spelled(around, placed);
    const check = ({ markdown }: SpelledRun) =>
      markdown === source?.markdown
        ? { same: true as const, counts: source.counts }
        : this.#readBack(run, blocks, markdown);
    if (!everyEscape) return this.#writing.withFewestEscapes(write, check);
    const written = this.#writing.withEscapes("every", write);
    return { ...written, ...check(written) };
  }

  #spelled(around: ProseMirrorNode, { blocks, place, lead }: RunInPlace): SpelledRun {
    const written = this.editor.serializeMarkdown(around);
    const text = couldOpenFrontMatter(blocks, place, written) ? `***${written.slice(3)}` : written;
    const traced = this.#writing.trace.blocksIn(text);
    const tops = traced.filter(({ atTop }) => atTop).slice(lead, lead + blocks.length);
    const from = tops[0].from;
    const to = tops[tops.length - 1].to;
    const markdown = `${text.slice(from, to)}\n`;
    const bytes = utf8Offsets(markdown);
    const run = around.children.slice(lead, lead + blocks.length);
    const offsets = placesOfBlocks(run, traced, text).flatMap((placed): BlockOffset[] => {
      const id = blockIdOf(placed.block);
      if (id === null) return [];
      const type = placed.block.type.name;
      return [{ id, type, from: bytes(placed.from - from), to: bytes(placed.to - from) }];
    });
    const starts = tops.map((top) => bytes(top.from - from));
    return { kind: "written", markdown, starts, offsets };
  }

  #readBack(run: Run, blocks: readonly ProseMirrorNode[], markdown: string) {
    let back: ReturnType<PieceReader["blocksOf"]>;
    try {
      back = this.#reader.blocksOf(this.editor, { ...run, markdown, source: "stored" });
    } catch (error) {
      return { same: false as const, unreadable: refusalReason(error) };
    }
    const { blocks: read, counts } = back;
    const misread = firstMisread(this.#documentOf(blocks), this.#documentOf(read));
    const answer = run.readBack ? { counts, read } : { counts };
    return misread === undefined
      ? { same: true as const, ...answer }
      : { same: false as const, misread: misread.reason, ...answer };
  }

  #standInsBefore(before: readonly ProseMirrorNode[] = []): ProseMirrorNode[] {
    const { paragraph, list_item } = this.editor.schema.nodes;
    const standIn = paragraph.create(null, this.#standInText());
    return [
      standIn,
      ...before.map((block) => {
        if (block.type.name === "bullet_list" || block.type.name === "ordered_list") {
          return block.copy(Fragment.from(list_item.create(null, standIn)));
        }
        return isEmptyParagraph(block) ? block : standIn;
      }),
    ];
  }

  #standInText(): ProseMirrorNode {
    return this.editor.schema.text(STAND_IN);
  }

  #documentOf(blocks: readonly ProseMirrorNode[]): ProseMirrorNode {
    return this.editor.schema.topNodeType.create(null, blocks);
  }
}

export async function createServerText(blockSchema: BlockSchema): Promise<ServerText> {
  const writing = new ServerWriting();
  const reader = new PieceReader(blockSchema);
  const editor = await createHeadlessProof({
    blockSchema,
    blockId: "as written",
    placedBlocksAtTop: true,
    wrapSpec: (spec) => withNamedBlocks(reader.wrapSpec(spec)),
    wrapRemark: reader.wrapRemark,
    writing: (settings) => writing.settings(settings),
  });
  editor.parseMarkdown("");
  return new ServerTextEditor(editor, writing, reader);
}
