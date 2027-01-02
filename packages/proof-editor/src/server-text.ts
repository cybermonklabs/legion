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
import { blockIdOf } from "./editor/schema/block-ids.js";
import { createHeadlessProof, type HeadlessProofEditor } from "./lib-headless.js";
import { labelKey, PieceReader, refusalReason, STAND_IN } from "./piece-reader.js";
import { firstMisread, withoutUnwrittenMarks } from "./read-back.js";
import { type Escapes, ServerWriting } from "./server-writing.js";
import { utf8Offsets } from "./utf8-offsets.js";
import { withNamedBlocks } from "./written-blocks.js";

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

type NamesOf = (blocks: readonly ProseMirrorNode[]) => ReadonlyMap<ProseMirrorNode, string>;

const NO_NAMES: ReadonlyMap<ProseMirrorNode, string> = new Map();

const pathsIn: NamesOf = (blocks) => {
  const paths = new Map<ProseMirrorNode, string>();
  const note = (node: ProseMirrorNode, path: string) => {
    paths.set(node, path);
    if (node.isTextblock) return;
    node.forEach((child, _offset, index) => {
      note(child, `${path}.${index}`);
    });
  };
  for (const [index, block] of blocks.entries()) note(block, `/${index}`);
  return paths;
};

function isEmptyParagraph(block: ProseMirrorNode): boolean {
  return block.type.name === "paragraph" && block.childCount === 0;
}

function couldOpenFrontMatter(
  [first]: readonly ProseMirrorNode[],
  place: Place,
  written: string
): boolean {
  if (first.type.name !== "hr" || place === "inside") return false;
  return place === "opening" || /\n---[ \t]*(?:\n|$)/.test(written);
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
  readonly markdown: string;
  readonly counts: TextCounts;
}

type WrittenRun = Extract<Writing, { kind: "written" }>;
type SpelledRun = Pick<WrittenRun, "kind" | "markdown" | "starts" | "offsets">;

interface RunInPlace {
  readonly blocks: readonly ProseMirrorNode[];
  readonly place: Place;
  readonly lead: number;
  readonly nameOf: (block: ProseMirrorNode) => string | undefined;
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
      const { blocks, counts } = reading;
      const { markdown, place, footnotes } = piece;
      const written = this.#written({ blocks, place, footnotes }, pathsIn, { markdown, counts });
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

  #written(run: Run, namesOf?: NamesOf, source?: Source): Writing {
    try {
      return this.#write(run, namesOf, source);
    } catch (error) {
      return { kind: "refused", reason: refusalReason(error) };
    }
  }

  #write(run: Run, namesOf: NamesOf = () => NO_NAMES, source?: Source): Writing {
    const { place, footnotes, before, everyEscape, readBack } = run;
    const blocks = run.blocks.map(withoutUnwrittenMarks);
    const names = namesOf(blocks);
    const nameOf = (block: ProseMirrorNode) => blockIdOf(block) ?? names.get(block);
    const nothing = blocks.length === 0;
    if (nothing || (place !== "whole" && blocks.length === 1 && isEmptyParagraph(blocks[0]))) {
      const starts = blocks.map(() => 0);
      const offsets = blocks.flatMap((block): BlockOffset[] => {
        const id = nameOf(block);
        return id === undefined ? [] : [{ id, type: block.type.name, from: 0, to: 0 }];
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
    const around = this.#documentOf([...lead, ...blocks, ...definitions]);
    const spell = (escapes: Escapes) =>
      this.#spelled(escapes, around, { blocks, place, nameOf, lead: lead.length });
    const answer = (spelled: SpelledRun): WrittenRun =>
      spelled.markdown === source?.markdown
        ? { ...spelled, same: true, counts: source.counts }
        : { ...spelled, ...this.#readBack(run, blocks, spelled.markdown) };
    const first = answer(spell(everyEscape ? "every" : "fewest"));
    if (first.same || everyEscape) return first;
    const tried = spell("each tried");
    return tried.markdown === first.markdown ? first : answer(tried);
  }

  #spelled(
    escapes: Escapes,
    around: ProseMirrorNode,
    { blocks, place, nameOf, lead }: RunInPlace
  ): SpelledRun {
    const written = this.#writing.withEscapes(escapes, () => this.editor.serializeMarkdown(around));
    const text = couldOpenFrontMatter(blocks, place, written) ? `***${written.slice(3)}` : written;
    const traced = this.#writing.trace.blocksIn(text);
    const tops = traced.filter(({ atTop }) => atTop).slice(lead, lead + blocks.length);
    const from = tops[0].from;
    const to = tops[tops.length - 1].to;
    const markdown = text.slice(from, to + 1);
    const bytes = utf8Offsets(markdown);
    const offsets = traced.flatMap((written): BlockOffset[] => {
      const id = nameOf(written.block);
      if (id === undefined || written.from < from || written.to > to) return [];
      const type = written.block.type.name;
      return [{ id, type, from: bytes(written.from - from), to: bytes(written.to - from) }];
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
