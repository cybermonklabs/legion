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
  cutsOf,
  type Piece,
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

function evenRows(table: ProseMirrorNode, rows: readonly ProseMirrorNode[]): ProseMirrorNode[] {
  const width = Math.max(...rows.map((row) => row.childCount));
  const { table_header, table_cell } = table.type.schema.nodes;
  const headings = childrenOf(rows[0] as ProseMirrorNode);
  return rows.map((row, index) => {
    if (row.childCount === width && headings.length === width) return row;
    const cells = Array.from({ length: width }, (_, column) => {
      const cell = row.maybeChild(column);
      const alignment = headings[column]?.attrs.alignment ?? null;
      if (cell !== null) return cell.type.create({ ...cell.attrs, alignment }, cell.content);
      return (index === 0 ? table_header : table_cell)?.createAndFill({ alignment });
    });
    return row.copy(Fragment.from(cells as ProseMirrorNode[]));
  });
}

function withEvenRows(node: ProseMirrorNode): ProseMirrorNode {
  if (node.isLeaf || node.isTextblock) return node;
  const own = childrenOf(node).map(withEvenRows);
  const children = node.type.name === "table" ? evenRows(node, own) : own;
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

  #readPart(part: UploadPart): { blocks: ProseMirrorNode[]; open: boolean } {
    if (part.whole) {
      return { blocks: childrenOf(withEvenRows(this.read(part.markdown))), open: false };
    }
    const notes = part.footnotes ?? [];
    const before = !part.opens && /^(?:---|\ufeff)/.test(part.markdown);
    const after = [...notes.map((label) => `[^${label}]: ${LAST}`), LAST];
    const all = childrenOf(
      withEvenRows(this.read([...(before ? [LAST] : []), part.markdown, ...after].join("\n\n")))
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
    const written = this.write(this.#docOf(blocks));
    step("write");
    let same = written.markdown === given;
    if (!same) {
      const back = this.#readPart({ ...part, markdown: written.markdown });
      same =
        !back.open &&
        back.blocks.length === blocks.length &&
        blocks.every((block, index) => sameTree(block, back.blocks[index] as ProseMirrorNode));
      step("read back");
    }
    return { ...written, content: blocks.map((block) => block.toJSON()), open: false, same };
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
          node.mark(marks.reduce((set, mark) => mark.addToSet(set), node.marks))
        )
      );
      return { ...change, inserted };
    });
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

  #own(piece: Piece, written: string): string | undefined {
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

  #writtenLines(paragraphs: readonly ProseMirrorNode[]): string[] {
    return this.write(this.#docOf(paragraphs)).markdown.split("\n\n");
  }

  editBlock(given: ChangedBlock, step: (name: string) => void): WrittenBlock {
    const { footnotes, markdown } = given;
    const doc = this.#docOf([documentFromJSON(this.#engine.schema, given.block)]);
    step("take");
    const changes = this.#inserted(doc, given);
    step("read");
    const cuts = given.uncut
      ? undefined
      : cutsOf(changes, (change) => pieceOfEdit(markdown, doc, change));
    step("cut");
    if (cuts !== undefined) {
      const paragraphs = cuts.map(({ piece, changes: own }) => {
        const { content } = piece.textblock;
        let edited = Fragment.empty;
        let at = piece.inner.from;
        for (const change of own) {
          edited = edited
            .append(content.cut(at, change.from - piece.start))
            .append(change.inserted);
          at = change.to - piece.start;
        }
        return this.#cut(piece, edited.append(content.cut(at, piece.inner.to)));
      });
      const texts = this.#writtenLines(paragraphs);
      step("write");
      const back = texts.length === cuts.length ? this.#paragraphs(texts, footnotes) : undefined;
      const same = back?.every((line, index) => sameTree(paragraphs[index] as typeof line, line));
      step("read back");
      const written = same ? this.#piecesWritten(cuts, paragraphs, texts) : undefined;
      if (written !== undefined) return written;
    }
    const edited = changes.reduceRight(
      (whole, { from, to, inserted }) => whole.replace(from, to, new Slice(inserted, 0, 0)),
      doc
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
    const cuts = given.uncut
      ? undefined
      : cutsOf(changes, (change) => pieceOfUpload(markdown, doc, textblocks, change));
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
      const texts = cuts.map(({ piece, changes: own }) => {
        const text = changed(own, piece.written.from, piece.written.to);
        return (piece.starts ? "" : `${LAST} `) + text + (piece.ends ? "" : ` ${LAST}`);
      });
      const paragraphs = this.#paragraphs(texts, footnotes);
      step("read");
      if (paragraphs !== undefined) {
        const back = this.#writtenLines(paragraphs);
        step("write");
        const same = back.length === texts.length && texts.every((text, at) => text === back[at]);
        const written = same ? this.#piecesWritten(cuts, paragraphs, texts) : undefined;
        if (written !== undefined) return written;
      }
    }
    if (given.pieceOnly) return { markdown: "", lines: [], content: [], open: false, same: false };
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
