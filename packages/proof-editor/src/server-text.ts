import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { BlockSchema } from "./block-schema.js";
import { blockIdOf } from "./editor/schema/block-ids.js";
import { createHeadlessProof, type HeadlessProofEditor } from "./lib-headless.js";
import type { Counts } from "./markdown-counts.js";
import {
  type Context,
  labelKey,
  type PieceOfText,
  PieceReader,
  type PieceReading,
  type Place,
  refusalReason,
  STAND_IN,
} from "./piece-reader.js";
import { firstMisread, withoutUnwrittenMarks } from "./read-back.js";
import { DisplayReader, type TextForDisplay } from "./server-display.js";
import { type Outline, withOutlineNotes } from "./server-outline.js";
import { ServerWriting } from "./server-writing.js";
import { utf8Offsets } from "./utf8-offsets.js";
import { withNamedBlocks } from "./written-blocks.js";

export interface Run extends Context {
  readonly blocks: readonly ProseMirrorNode[];
  readonly before?: readonly ProseMirrorNode[];
  readonly everyEscape?: boolean;
  readonly readBack?: boolean;
}

export interface BlockOffset {
  readonly id: string;
  readonly type: string;
  readonly from: number;
  readonly to: number;
}

export type { Place } from "./piece-reader.js";

export interface Piece extends PieceOfText {
  readonly writeBack?: boolean;
}

export type Reading = PieceReading & { readonly written?: Writing };

export interface Refusal {
  readonly kind: "refused";
  readonly reason: string;
}

interface WrittenText {
  readonly kind: "written";
  readonly markdown: string;
  readonly starts: readonly number[];
  readonly offsets: readonly BlockOffset[];
  readonly read?: readonly ProseMirrorNode[];
}

export type Writing =
  | Refusal
  | (WrittenText & { readonly same: true })
  | (WrittenText & { readonly same: false; readonly misread: string })
  | (WrittenText & { readonly same: false; readonly unreadable: string });

export interface ServerText {
  readonly editor: HeadlessProofEditor;
  readPieces(pieces: readonly Piece[]): readonly Reading[];
  writeRuns(runs: readonly Run[]): readonly Writing[];
  countsOf(markdown: string, place: Place): Counts;
  displayTrees(texts: readonly TextForDisplay[]): readonly string[];
  displayOutlines(texts: readonly TextForDisplay[]): readonly Outline[];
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

function isEmptyParagraph(block: ProseMirrorNode): boolean {
  return block.type.name === "paragraph" && block.childCount === 0;
}

function checkContext({ place, footnotes = [] }: Context, before: readonly unknown[] = []): void {
  if (place !== "inside" && before.length > 0) {
    throw new TypeError("no block stands before the start of the document");
  }
  if (place === "whole" && footnotes.length > 0) {
    throw new TypeError("a whole document has no footnotes outside it");
  }
}

function lacksTypedId({ source }: PieceReading): boolean {
  return source.some(({ attributes, id }) => attributes !== undefined && id === null);
}

class ServerTextEditor implements ServerText {
  readonly editor: HeadlessProofEditor;
  readonly #writing: ServerWriting;
  readonly #reader: PieceReader;
  readonly #display: DisplayReader;

  constructor(
    editor: HeadlessProofEditor,
    writing: ServerWriting,
    reader: PieceReader,
    display: DisplayReader
  ) {
    this.editor = editor;
    this.#writing = writing;
    this.#reader = reader;
    this.#display = display;
  }

  displayTrees(texts: readonly TextForDisplay[]): readonly string[] {
    return this.#display.trees(this.editor, texts);
  }

  displayOutlines(texts: readonly TextForDisplay[]): readonly Outline[] {
    return this.#display.outlines(this.editor, texts);
  }

  readPieces(pieces: readonly Piece[]): readonly Reading[] {
    return pieces.map((piece) => {
      checkContext(piece);
      const reading = this.#reader.read(this.editor, piece);
      if (!piece.writeBack || reading.kind !== "answered" || lacksTypedId(reading)) return reading;
      const { place, footnotes } = piece;
      const [written] = this.writeRuns([{ blocks: reading.blocks, place, footnotes }]);
      return { ...reading, written };
    });
  }

  countsOf(markdown: string, place: Place): Counts {
    return this.#reader.countsOf(markdown, place);
  }

  writeRuns(runs: readonly Run[]): readonly Writing[] {
    return runs.map((run) => {
      checkContext(run, run.before);
      try {
        return this.#write(run);
      } catch (error) {
        return { kind: "refused", reason: refusalReason(error) };
      }
    });
  }

  #write(run: Run): Writing {
    const { place, footnotes, before, readBack } = run;
    const blocks = run.blocks.map(withoutUnwrittenMarks);
    const nothing = blocks.length === 0;
    if (nothing || (place !== "whole" && blocks.length === 1 && isEmptyParagraph(blocks[0]))) {
      const starts = nothing ? [] : [0];
      const read = readBack ? { read: blocks } : {};
      return { kind: "written", markdown: "", starts, offsets: [], same: true, ...read };
    }
    const lead = place === "inside" ? this.#standInsBefore(before) : [];
    const beside = labelsBeside(blocks, footnotes);
    const { paragraph, footnote_definition } = this.editor.schema.nodes;
    const definitions = beside.map((label) =>
      footnote_definition.create({ label }, paragraph.create(null, this.#standInText()))
    );
    const around = this.#documentOf([...lead, ...blocks, ...definitions]);
    const write = () => this.editor.serializeMarkdown(around);
    const text = run.everyEscape ? this.#writing.withEveryEscape(write) : write();
    const traced = this.#writing.trace.blocksIn(text);
    const tops = traced
      .filter(({ atTop }) => atTop)
      .slice(lead.length, lead.length + blocks.length);
    const from = tops[0].from;
    const to = tops[tops.length - 1].to;
    const markdown = text.slice(from, to + 1);
    const bytes = utf8Offsets(markdown);
    const offsets = traced.flatMap((written): BlockOffset[] => {
      const id = blockIdOf(written.block);
      if (id === null || written.from < from || written.to > to) return [];
      const type = written.block.type.name;
      return [{ id, type, from: bytes(written.from - from), to: bytes(written.to - from) }];
    });
    const written = {
      kind: "written" as const,
      markdown,
      starts: tops.map((top) => bytes(top.from - from)),
      offsets,
    };
    return { ...written, ...this.#readBack(run, blocks, markdown) };
  }

  #readBack(run: Run, blocks: readonly ProseMirrorNode[], markdown: string) {
    let read: readonly ProseMirrorNode[];
    try {
      read = this.#reader.blocksOf(this.editor, { ...run, markdown, source: "stored" });
    } catch (error) {
      return { same: false as const, unreadable: refusalReason(error) };
    }
    const misread = firstMisread(this.#documentOf(blocks), this.#documentOf(read));
    const back = run.readBack ? { read } : {};
    return misread === undefined
      ? { same: true as const, ...back }
      : { same: false as const, misread: misread.reason, ...back };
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
  const display = new DisplayReader(blockSchema);
  const editor = await createHeadlessProof({
    blockSchema,
    blockId: "as written",
    placedBlocksAtTop: true,
    wrapSpec: (spec) => withNamedBlocks(reader.wrapSpec(spec)),
    wrapRemark: (remark, typedBlocks) =>
      typedBlocks === "refuse"
        ? reader.wrapRemark(remark)
        : display.wrapRemark(reader.withoutRecord(withOutlineNotes(remark))),
    writing: (settings) => writing.settings(settings),
  });
  return new ServerTextEditor(editor, writing, reader, display);
}
