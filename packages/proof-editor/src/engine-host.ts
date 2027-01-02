import {
  Fragment,
  type Mark,
  type NodeType,
  type Node as ProseMirrorNode,
  Slice,
} from "@milkdown/prose/model";
import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";
import type { Options as RemarkStringifyOptions } from "remark-stringify";
import type { BlockSchema } from "./block-schema.js";
import { type DocumentJSON, documentFromJSON } from "./document-json.js";
import { BLOCK_ID_NODES } from "./editor/schema/block-ids.js";
import {
  type Cut,
  cellOfEdit,
  cellOfUpload,
  cutsOf,
  type Inside,
  type Piece,
  pieceInside,
  pieceOfEdit,
  pieceOfUpload,
  type Range,
  textblocksOf,
} from "./engine-piece.js";
import { createHeadlessProof, type HeadlessProofEditor } from "./lib-headless.js";

export interface UploadPart {
  readonly markdown: string;
  readonly opens: boolean;
  readonly footnotes?: readonly string[];
  readonly whole?: boolean;
}

export interface Change extends Range {
  readonly with: string;
}

export interface ChangedBlock {
  readonly block: DocumentJSON;
  readonly markdown: string;
  readonly changes: readonly Change[];
  readonly footnotes?: readonly string[];
  readonly uncut?: boolean;
  readonly pieceOnly?: boolean;
  readonly inside?: Inside;
}

export type EngineRequest = { readonly ids?: readonly string[] } & EngineOperation;

type EngineOperation =
  | { readonly op: "read"; readonly markdown: string }
  | { readonly op: "write"; readonly doc: DocumentJSON }
  | { readonly op: "upload"; readonly parts: readonly UploadPart[] }
  | { readonly op: "edit blocks"; readonly blocks: readonly ChangedBlock[] }
  | { readonly op: "upload blocks"; readonly blocks: readonly ChangedBlock[] };

export interface WrittenPart {
  readonly markdown: string;
  readonly lines: readonly number[];
  readonly content: readonly unknown[];
  readonly open: boolean;
  readonly same: boolean;
}

export interface WrittenPiece {
  readonly start: number;
  readonly inner: Range;
  readonly written: Range;
  readonly markdown: string;
  readonly content: readonly unknown[];
}

export interface WrittenBlock extends WrittenPart {
  readonly pieces?: readonly WrittenPiece[];
}

export type Steps = Record<string, number>;

interface MdastNode {
  readonly type: string;
  readonly value?: string;
  readonly children?: readonly MdastNode[];
  readonly align?: readonly (string | null)[];
}

type WriterHandle = (
  node: MdastNode,
  parent: MdastNode | undefined,
  state: State,
  info: Info
) => string;

export const clock = (): number => {
  const scope = globalThis as { engineClock?: () => number; performance?: { now(): number } };
  return scope.engineClock?.() ?? scope.performance?.now() ?? 0;
};

const DELIMITERS: Record<string, string> = { left: ":---", center: ":---:", right: "---:" };

const LAST = "z";

const CELL = `| ${LAST} |\n| --- |\n| `;

function writeTable(node: MdastNode, state: State, info: Info): string {
  const leaveTable = state.enter("table" as never);
  const rows = (node.children ?? []).map((row) => {
    const leaveRow = state.enter("tableRow" as never);
    const cells = (row.children ?? []).map((cell) =>
      (state.handle as unknown as WriterHandle)(cell, row, state, info)
    );
    leaveRow();
    return cells;
  });
  leaveTable();
  const width = Math.max(...rows.map((cells) => cells.length));
  const line = (cells: readonly string[]) =>
    `| ${Array.from({ length: width }, (_, column) => cells[column] ?? "").join(" | ")} |`;
  const delimiters = Array.from(
    { length: width },
    (_, column) => DELIMITERS[node.align?.[column] ?? ""] ?? "---"
  );
  return [line(rows[0] ?? []), line(delimiters), ...rows.slice(1).map(line)].join("\n");
}

function childrenOf(node: ProseMirrorNode): ProseMirrorNode[] {
  const children: ProseMirrorNode[] = [];
  node.forEach((child) => {
    children.push(child);
  });
  return children;
}

function evenRows(rows: readonly ProseMirrorNode[]): ProseMirrorNode[] {
  const headings = childrenOf(rows[0] as ProseMirrorNode);
  return rows.map((row) => {
    if (row.childCount >= headings.length) return row;
    const missing = headings.slice(row.childCount).map(({ attrs: { alignment } }) => {
      return row.type.schema.nodes.table_cell?.createAndFill({ alignment }) as ProseMirrorNode;
    });
    return row.copy(row.content.append(Fragment.from(missing)));
  });
}

function withEvenRows(node: ProseMirrorNode): ProseMirrorNode {
  if (node.isLeaf || node.isTextblock) return node;
  const own = childrenOf(node).map(withEvenRows);
  const children = node.type.name === "table" ? evenRows(own) : own;
  const same = children.every((child, index) => child === node.child(index));
  return same ? node : node.copy(Fragment.from(children));
}

function sameAttributes(left: ProseMirrorNode, right: ProseMirrorNode): boolean {
  for (const name of Object.keys(left.type.spec.attrs ?? {})) {
    if (name === "blockId") continue;
    const a = left.attrs[name];
    const b = right.attrs[name];
    if (a !== b && JSON.stringify(a ?? null) !== JSON.stringify(b ?? null)) return false;
  }
  return true;
}

export function sameTree(left: ProseMirrorNode, right: ProseMirrorNode): boolean {
  if (left.type !== right.type || left.text !== right.text) return false;
  if (left.childCount !== right.childCount || !sameAttributes(left, right)) return false;
  if (left.marks.length !== right.marks.length) return false;
  if (!left.marks.every((mark, index) => mark.eq(right.marks[index] as typeof mark))) return false;
  for (let index = 0; index < left.childCount; index++) {
    if (!sameTree(left.child(index), right.child(index))) return false;
  }
  return true;
}

const NO_PIECE: WrittenBlock = {
  markdown: "",
  lines: [],
  content: [],
  open: false,
  same: false,
};

const LEAVES_SPACES = ["strong", "emphasis", "strike_through", "link"];

const isCode = (node: ProseMirrorNode) =>
  node.isText && node.marks.some((mark) => mark.type.name === "inlineCode");

const isBlank = (node: ProseMirrorNode) =>
  node.isText && !isCode(node) && !/\S/.test(node.text ?? "");

type KeepsMark = (nodes: readonly ProseMirrorNode[], at: number, mark: Mark) => boolean;

function withSpaces(textblock: ProseMirrorNode, keeps: KeepsMark): ProseMirrorNode {
  const nodes: ProseMirrorNode[] = [];
  textblock.forEach((node) => {
    const text = node.text ?? "";
    const words = text.trim();
    const marked = node.marks.some((mark) => LEAVES_SPACES.includes(mark.type.name));
    if (!marked || isCode(node) || words.length === text.length || words === "") {
      nodes.push(node);
      return;
    }
    const from = text.length - text.trimStart().length;
    for (const part of [text.slice(0, from), words, text.slice(from + words.length)]) {
      if (part !== "") nodes.push(node.type.schema.text(part, node.marks));
    }
  });
  const plain = nodes.map((node, at) =>
    isBlank(node)
      ? node.mark(
          node.marks.filter(
            (mark) => !LEAVES_SPACES.includes(mark.type.name) || keeps(nodes, at, mark)
          )
        )
      : node
  );
  return plain.every((node, at) => node === nodes[at])
    ? textblock
    : textblock.copy(Fragment.fromArray(plain));
}

const marksBothSides: KeepsMark = (nodes, at, mark) =>
  [-1, 1].every((step) => {
    for (let beside = at + step; ; beside += step) {
      const node = nodes[beside];
      if (node === undefined || !mark.isInSet(node.marks)) return false;
      if (!isBlank(node)) return true;
    }
  });

const plainSpaces = (textblock: ProseMirrorNode) => withSpaces(textblock, marksBothSides);

function withPlainSpaces(node: ProseMirrorNode): ProseMirrorNode {
  if (node.isLeaf || node.type.spec.code) return node;
  if (node.isTextblock) return plainSpaces(node);
  const children = childrenOf(node).map(withPlainSpaces);
  const same = children.every((child, index) => child === node.child(index));
  return same ? node : node.copy(Fragment.from(children));
}

function withCodeOnOneLine(textblock: ProseMirrorNode): ProseMirrorNode {
  const nodes = childrenOf(textblock).map((node) =>
    isCode(node) && /[\r\n]/.test(node.text ?? "")
      ? node.type.schema.text((node.text ?? "").replace(/\r\n?|\n/g, " "), node.marks)
      : node
  );
  return textblock.copy(Fragment.fromArray(nodes));
}

function bareSpaces(textblock: ProseMirrorNode): ProseMirrorNode {
  const bare = withSpaces(withCodeOnOneLine(textblock), () => false);
  const { firstChild, lastChild, content } = bare;
  const first = firstChild !== null && !isCode(firstChild) ? (firstChild.text ?? "") : "";
  const last = lastChild !== null && !isCode(lastChild) ? (lastChild.text ?? "") : "";
  const from = first.length - first.trimStart().length;
  const to = content.size - (last.length - last.trimEnd().length);
  return bare.copy(content.cut(from, Math.max(from, to)));
}

function sameButForSpaces(left: ProseMirrorNode, right: ProseMirrorNode): boolean {
  if (sameTree(left, right)) return true;
  if (left.type !== right.type || !sameAttributes(left, right) || left.type.spec.code) return false;
  if (left.isTextblock) return sameTree(bareSpaces(left), bareSpaces(right));
  if (left.childCount !== right.childCount) return false;
  return childrenOf(left).every((child, index) => sameButForSpaces(child, right.child(index)));
}

interface Settled<Written> {
  readonly blocks: readonly ProseMirrorNode[];
  readonly written: Written;
}

const ROUNDS = 4;

function settledOn<Written extends { readonly markdown: string }>(
  blocks: readonly ProseMirrorNode[],
  written: Written,
  write: (blocks: readonly ProseMirrorNode[]) => Written,
  read: (written: Written) => readonly ProseMirrorNode[] | undefined
): Settled<Written> | undefined {
  let on: Settled<Written> = { blocks, written };
  for (let round = 0; round < ROUNDS; round++) {
    const back = read(on.written);
    if (back === undefined || !eachSame(on.blocks, back, sameButForSpaces)) return undefined;
    if (eachSame(on.blocks, back, sameTree)) return on;
    const again = write(back);
    if (again.markdown === on.written.markdown) return { blocks: back, written: again };
    on = { blocks: back, written: again };
  }
  return undefined;
}

function eachSame(
  blocks: readonly ProseMirrorNode[],
  others: readonly ProseMirrorNode[],
  same: (left: ProseMirrorNode, right: ProseMirrorNode) => boolean
): boolean {
  return (
    blocks.length === others.length &&
    blocks.every((block, index) => same(block, others[index] as ProseMirrorNode))
  );
}

const letterBeside = (outside: string, inside: string) =>
  /[^\s\p{P}\p{S}]/u.test(outside) && /[\p{P}\p{S}]/u.test(inside);

const writeStruck = Object.assign(
  (node: MdastNode, _: unknown, state: State, info: Info): string => {
    const tracker = state.createTracker(info);
    const before = tracker.move("~~");
    const exit = state.enter("strikethrough" as never);
    const words = state.containerPhrasing(node as never, {
      ...tracker.current(),
      before,
      after: "~",
    });
    exit();
    state.attentionEncodeSurroundingInfo = {
      before: letterBeside(info.before, words.slice(0, 1)),
      after: letterBeside(info.after, words.slice(-1)),
    };
    return `~~${words}~~`;
  },
  { peek: () => "~" }
);

const bareInWords = (text: string) =>
  text.replace(/(?<=[\p{L}\p{N}])(?:\\_)+(?=[\p{L}\p{N}])/gu, (escaped) =>
    escaped.replaceAll("\\", "")
  );

const escapesOf = (text: string) =>
  (bareInWords(text).match(/\\[!-/:-@[-`{-~].{0,2}/g) ?? []).join("\n");

function marksCovering(doc: ProseMirrorNode, from: number, to: number): readonly Mark[] {
  let covering: readonly Mark[] | undefined;
  doc.nodesBetween(from, to, (node) => {
    if (node.isInline) {
      covering = covering?.filter((mark) => mark.isInSet(node.marks)) ?? node.marks;
    }
  });
  return covering ?? [];
}

export class EngineHost {
  #engine: HeadlessProofEditor;
  #ids: readonly string[] = [];
  #taken = 0;
  #lines: number[] = [];

  private constructor(engine: HeadlessProofEditor) {
    this.#engine = engine;
  }

  static async create(blockSchema: BlockSchema): Promise<EngineHost> {
    let host: EngineHost | undefined;
    const root: WriterHandle = (node, parent, state, info) => {
      const handle = state.handle as unknown as WriterHandle;
      const lines: number[] = [];
      const traced: WriterHandle = (child, within, at, where) => {
        if (within === node) lines.push((where as Info).now.line - 1);
        return handle(child, within, at, where);
      };
      state.handle = Object.assign(traced, handle) as unknown as State["handle"];
      try {
        return (defaultHandlers.root as unknown as WriterHandle)(node, parent, state, info);
      } finally {
        state.handle = handle as unknown as State["handle"];
        if (host !== undefined) host.#lines = lines;
      }
    };
    const engine = await createHeadlessProof({
      blockId: (type) =>
        BLOCK_ID_NODES.some((name) => name === type.name) ? null : (host as EngineHost).#nextId(),
      blockSchema,
      writing: {
        bullet: "-",
        handlers: {
          root: root as unknown as Handle,
          delete: writeStruck as unknown as Handle,
          text: ((node: MdastNode, _: unknown, state: State, info: Info) =>
            bareInWords(state.safe(node.value ?? "", info))) as unknown as Handle,
          table: ((node: MdastNode, _: unknown, state: State, info: Info) =>
            writeTable(node, state, info)) as unknown as Handle,
        },
      } as RemarkStringifyOptions,
    });
    host = new EngineHost(engine);
    return host;
  }

  #nextId(): string {
    const id = this.#ids[this.#taken];
    if (id === undefined) {
      throw new Error(`the request brings ${this.#ids.length} block ids, and needs more`);
    }
    this.#taken += 1;
    return id;
  }

  read(markdown: string): ProseMirrorNode {
    return this.#engine.parseMarkdown(markdown);
  }

  write(doc: ProseMirrorNode): { markdown: string; lines: number[] } {
    const written = this.#engine.serializeMarkdown(doc);
    return { markdown: written.replace(/\n$/, ""), lines: this.#lines };
  }

  #readPlain(markdown: string): ProseMirrorNode {
    return withPlainSpaces(withEvenRows(this.read(markdown)));
  }

  #readPart(part: UploadPart): { blocks: ProseMirrorNode[]; open: boolean } {
    if (part.whole) {
      return { blocks: childrenOf(this.#readPlain(part.markdown)), open: false };
    }
    const notes = part.footnotes ?? [];
    const before = !part.opens && /^(?:---|\ufeff)/.test(part.markdown);
    const after = [...notes.map((label) => `[^${label}]: ${LAST}`), LAST];
    const all = childrenOf(
      this.#readPlain([...(before ? [LAST] : []), part.markdown, ...after].join("\n\n"))
    );
    const own = all.length - after.length;
    const closed =
      own >= (before ? 1 : 0) &&
      all.slice(own).every((block, index) => {
        const kind = index < notes.length ? "footnote_definition" : "paragraph";
        return block.type.name === kind && block.textContent === LAST;
      });
    return { blocks: all.slice(before ? 1 : 0, own), open: !closed };
  }

  #docOf(blocks: readonly ProseMirrorNode[]): ProseMirrorNode {
    return this.#engine.schema.topNodeType.create(null, blocks as ProseMirrorNode[]);
  }

  #finish(
    part: UploadPart,
    blocks: readonly ProseMirrorNode[],
    given: string | undefined,
    step: (name: string) => void
  ): WrittenPart {
    if (blocks.length === 0) {
      return { markdown: "", lines: [], content: [], open: false, same: true };
    }
    const write = (own: readonly ProseMirrorNode[]) => this.write(this.#docOf(own));
    const written = write(blocks);
    step("write");
    let settled: Settled<typeof written> | undefined = { blocks, written };
    if (written.markdown !== given) {
      settled = settledOn(blocks, written, write, ({ markdown }) => {
        const back = this.#readPart({ ...part, markdown });
        return back.open ? undefined : back.blocks;
      });
      step("read back");
    }
    const kept = settled ?? { blocks, written };
    const content = kept.blocks.map((block) => block.toJSON());
    return { ...kept.written, content, open: false, same: settled !== undefined };
  }

  upload(part: UploadPart, step: (name: string) => void): WrittenPart {
    const { blocks, open } = this.#readPart(part);
    step("read");
    if (open) return { markdown: "", lines: [], content: [], open, same: false };
    return this.#finish(part, blocks, part.markdown, step);
  }

  #paragraphs(
    texts: readonly string[],
    notes: readonly string[] = []
  ): ProseMirrorNode[] | undefined {
    const definitions = notes.map((label) => `[^${label}]: ${LAST}`);
    const blocks = childrenOf(this.read([...texts, ...definitions].join("\n\n")));
    const lines = blocks.slice(0, texts.length);
    const alone =
      blocks.length === texts.length + definitions.length &&
      lines.every((line) => line.type.name === "paragraph");
    return alone ? lines : undefined;
  }

  #inserted(doc: ProseMirrorNode, given: ChangedBlock): (Change & { inserted: Fragment })[] {
    const texts = given.changes.map((change) => `${LAST} ${change.with} ${LAST}`);
    const lines = this.#paragraphs(texts, given.footnotes);
    if (lines === undefined) throw new Error("the text is not one line of words");
    return lines.map((line, index) => {
      const change = given.changes[index] as Change;
      const marks = marksCovering(doc, change.from, change.to);
      const { content } = line.content.cut(2, line.content.size - 2);
      const inserted = Fragment.fromArray(
        content.map((node) =>
          node.isText
            ? node.mark(marks.reduce((set, mark) => mark.addToSet(set), node.marks))
            : node
        )
      );
      return { ...change, inserted };
    });
  }

  #readPieces(
    pieces: readonly Piece[],
    texts: readonly string[],
    notes: readonly string[] = []
  ): ProseMirrorNode[] | undefined {
    const definitions = notes.map((label) => `[^${label}]: ${LAST}`);
    const blocks = childrenOf(this.read([...texts, ...definitions].join("\n\n")));
    if (blocks.length !== texts.length + definitions.length) return undefined;
    if (pieces.some(({ cell, nested }, at) => nested && !cell && texts[at]?.includes("\n")))
      return undefined;
    const lines: ProseMirrorNode[] = [];
    for (const [index, piece] of pieces.entries()) {
      let block = withPlainSpaces(blocks[index] as ProseMirrorNode);
      if (piece.cell) {
        if (block.type.name !== "table" || block.childCount !== 2) return undefined;
        const row = block.child(1);
        if (row.childCount !== 1 || row.child(0).childCount !== 1) return undefined;
        block = row.child(0).child(0);
      }
      if (block.type.name !== "paragraph") return undefined;
      lines.push(block);
    }
    return lines;
  }

  #textOf(piece: Piece, text: string): string {
    if (piece.cell) return `${CELL}${text} |`;
    return (piece.starts ? "" : `${LAST} `) + text + (piece.ends ? "" : ` ${LAST}`);
  }

  #cut(piece: Piece, content: Fragment): ProseMirrorNode {
    const { schema } = this.#engine;
    const edge = (text: string, wanted: boolean) =>
      wanted ? Fragment.from(schema.text(text)) : Fragment.empty;
    return (schema.nodes.paragraph as NodeType).create(
      null,
      edge(`${LAST} `, !piece.starts)
        .append(content)
        .append(edge(` ${LAST}`, !piece.ends))
    );
  }

  #inCell(paragraph: ProseMirrorNode): ProseMirrorNode {
    const { schema } = this.#engine;
    const inside = (content: ProseMirrorNode, ...names: string[]) =>
      names.reduce((node, name) => (schema.nodes[name] as NodeType).create(null, node), content);
    const heading = paragraph.type.create(null, schema.text(LAST));
    return (schema.nodes.table as NodeType).create(null, [
      inside(heading, "table_header", "table_header_row"),
      inside(paragraph, "table_cell", "table_row"),
    ]);
  }

  #writePieces(pieces: readonly Piece[], paragraphs: readonly ProseMirrorNode[]): string {
    const blocks = paragraphs.map((paragraph, index) =>
      (pieces[index] as Piece).cell ? this.#inCell(paragraph) : paragraph
    );
    return this.write(this.#docOf(blocks)).markdown;
  }

  #own(piece: Piece, written: string): string | undefined {
    if (piece.cell) {
      const own = written.slice(CELL.length, -2);
      return written === `${CELL}${own} |` && !own.includes("\n") ? own : undefined;
    }
    const before = piece.starts ? "" : `${LAST} `;
    const after = piece.ends ? "" : ` ${LAST}`;
    if (!written.startsWith(before) || !written.endsWith(after)) return undefined;
    const own = written.slice(before.length, written.length - after.length);
    return piece.nested && /[\n|]/.test(own) ? undefined : own;
  }

  #piecesWritten(
    cuts: readonly Cut<Change>[],
    paragraphs: readonly ProseMirrorNode[],
    texts: readonly string[]
  ): WrittenBlock | undefined {
    const pieces: WrittenPiece[] = [];
    for (const [index, { piece }] of cuts.entries()) {
      const { content } = paragraphs[index] as ProseMirrorNode;
      const markdown = this.#own(piece, texts[index] as string);
      if (markdown === undefined) return undefined;
      const inner = content.cut(piece.starts ? 0 : 2, content.size - (piece.ends ? 0 : 2));
      pieces.push({
        start: piece.start,
        inner: piece.inner,
        written: piece.written,
        markdown,
        content: inner.content.map((node) => node.toJSON()),
      });
    }
    return { markdown: "", lines: [], content: [], open: false, same: true, pieces };
  }

  #piecesSettled(
    cuts: readonly Cut<Change>[],
    pieces: readonly Piece[],
    paragraphs: readonly ProseMirrorNode[],
    notes: readonly string[] | undefined,
    step: (name: string) => void,
    given?: readonly string[]
  ): WrittenBlock | undefined {
    const write = (own: readonly ProseMirrorNode[]) => {
      const markdown = this.#writePieces(pieces, own);
      return { markdown, texts: markdown.split("\n\n") };
    };
    const first = write(paragraphs);
    const { texts } = first;
    step("write");
    if (texts.length !== cuts.length) return undefined;
    if (given?.every((text, index) => text === texts[index])) {
      return this.#piecesWritten(cuts, paragraphs, texts);
    }
    if (given?.some((text, index) => escapesOf(text) !== escapesOf(texts[index] as string))) {
      return undefined;
    }
    const kept = settledOn(paragraphs, first, write, (written) =>
      written.texts.length === cuts.length
        ? this.#readPieces(pieces, written.texts, notes)
        : undefined
    );
    step("read back");
    return kept === undefined
      ? undefined
      : this.#piecesWritten(cuts, kept.blocks, kept.written.texts);
  }

  #cuts<Own extends Change>(
    { inside, markdown, uncut }: ChangedBlock,
    doc: ProseMirrorNode,
    changes: readonly Own[],
    pieceOf: (change: Range) => Piece | undefined
  ): readonly Cut<Own>[] | undefined {
    if (uncut) return undefined;
    if (inside === undefined) return cutsOf(changes, pieceOf);
    return [{ changes, piece: pieceInside(doc.child(0), markdown, inside) }];
  }

  editBlock(given: ChangedBlock, step: (name: string) => void): WrittenBlock {
    const { footnotes, markdown } = given;
    const doc = this.#docOf([documentFromJSON(this.#engine.schema, given.block)]);
    step("take");
    const changes = this.#inserted(doc, given);
    step("read");
    const cuts = this.#cuts(
      given,
      doc,
      changes,
      (change) => pieceOfEdit(markdown, doc, change) ?? cellOfEdit(markdown, doc, change)
    );
    step("cut");
    if (cuts !== undefined) {
      const pieces = cuts.map(({ piece }) => piece);
      const edited = cuts.map(({ piece, changes: own }) => {
        const { content } = piece.textblock;
        let inside = Fragment.empty;
        let at = piece.inner.from;
        for (const change of own) {
          inside = inside
            .append(content.cut(at, change.from - piece.start))
            .append(change.inserted);
          at = change.to - piece.start;
        }
        return plainSpaces(this.#cut(piece, inside.append(content.cut(at, piece.inner.to))));
      });
      const written = this.#piecesSettled(cuts, pieces, edited, footnotes, step);
      if (written !== undefined) return written;
    }
    if (given.pieceOnly) return NO_PIECE;
    const edited = withPlainSpaces(
      changes.reduceRight(
        (whole, { from, to, inserted }) => whole.replace(from, to, new Slice(inserted, 0, 0)),
        doc
      )
    );
    return this.#finish(
      { markdown: "", opens: false, footnotes },
      childrenOf(edited),
      undefined,
      step
    );
  }

  uploadBlock(given: ChangedBlock, step: (name: string) => void): WrittenBlock {
    const { changes, footnotes, markdown } = given;
    const doc = this.#docOf([documentFromJSON(this.#engine.schema, given.block)]);
    step("take");
    const textblocks = textblocksOf(doc);
    const cuts = this.#cuts(
      given,
      doc,
      changes,
      (change) =>
        pieceOfUpload(markdown, doc, textblocks, change) ?? cellOfUpload(markdown, doc, change)
    );
    step("cut");
    const changed = (own: readonly Change[], from: number, to: number) => {
      let text = "";
      let at = from;
      for (const change of own) {
        text += markdown.slice(at, change.from) + change.with;
        at = change.to;
      }
      return text + markdown.slice(at, to);
    };
    if (cuts !== undefined) {
      const pieces = cuts.map(({ piece }) => piece);
      const texts = cuts.map(({ piece, changes: own }) =>
        this.#textOf(piece, changed(own, piece.written.from, piece.written.to))
      );
      const read = this.#readPieces(pieces, texts, footnotes);
      step("read");
      if (read !== undefined) {
        const written = this.#piecesSettled(cuts, pieces, read, footnotes, step, texts);
        if (written !== undefined) return written;
      }
    }
    if (given.pieceOnly) return NO_PIECE;
    const whole = changed(changes, 0, markdown.length);
    return this.upload({ markdown: whole, opens: false, footnotes }, step);
  }

  call(request: EngineRequest, began = clock()): unknown {
    this.#ids = request.ids ?? [];
    this.#taken = 0;
    const steps: Steps = {};
    let at = began;
    const step = (name: string) => {
      const now = clock();
      steps[name] = (steps[name] ?? 0) + now - at;
      at = now;
    };
    switch (request.op) {
      case "read":
        return { doc: this.read(request.markdown).toJSON(), steps };
      case "write":
        return { ...this.write(documentFromJSON(this.#engine.schema, request.doc)), steps };
      case "upload":
        return { parts: request.parts.map((part) => this.upload(part, step)), steps };
      case "edit blocks":
        return { parts: request.blocks.map((block) => this.editBlock(block, step)), steps };
      case "upload blocks":
        return { parts: request.blocks.map((block) => this.uploadBlock(block, step)), steps };
    }
  }
}
