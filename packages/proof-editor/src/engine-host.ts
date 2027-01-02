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
import { type Piece, pieceOfEdit, pieceOfUpload, type Range } from "./engine-piece.js";
import { createHeadlessProof, type HeadlessProofEditor } from "./lib-headless.js";

export interface UploadPart {
  readonly markdown: string;
  readonly opens: boolean;
  readonly footnotes?: readonly string[];
  readonly whole?: boolean;
}

export interface ChangedBlock {
  readonly block: DocumentJSON;
  readonly markdown: string;
  readonly from: number;
  readonly to: number;
  readonly with: string;
  readonly footnotes?: readonly string[];
  readonly uncut?: boolean;
  readonly pieceOnly?: boolean;
}

export interface EditPart extends UploadPart {
  readonly find?: string;
  readonly from?: number;
  readonly to?: number;
  readonly with: string;
}

export type EngineRequest =
  | { readonly op: "read"; readonly markdown: string }
  | { readonly op: "write"; readonly doc: DocumentJSON }
  | { readonly op: "upload"; readonly parts: readonly UploadPart[] }
  | { readonly op: "edit"; readonly parts: readonly EditPart[] }
  | { readonly op: "edit blocks"; readonly blocks: readonly ChangedBlock[] }
  | { readonly op: "upload blocks"; readonly blocks: readonly ChangedBlock[] };

export interface WrittenPart {
  readonly markdown: string;
  readonly lines: readonly number[];
  readonly content: readonly unknown[];
  readonly open: boolean;
  readonly same: boolean;
}

export interface WrittenBlock extends WrittenPart {
  readonly piece?: {
    readonly start: number;
    readonly inner: Range;
    readonly written: Range;
  };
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

const LEAF = "\ufffc";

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

export function findText(
  doc: ProseMirrorNode,
  quote: string
): { readonly from: number; readonly to: number }[] {
  const found: { from: number; to: number }[] = [];
  doc.descendants((node, position) => {
    if (!node.isTextblock) return true;
    const text = node.textBetween(0, node.content.size, undefined, LEAF);
    for (let at = text.indexOf(quote); at >= 0; at = text.indexOf(quote, at + 1)) {
      found.push({ from: position + 1 + at, to: position + 1 + at + quote.length });
    }
    return false;
  });
  return found;
}

function placeOf(doc: ProseMirrorNode, part: EditPart): { from: number; to: number } {
  if (part.from !== undefined && part.to !== undefined) return { from: part.from, to: part.to };
  const places = findText(doc, part.find ?? "");
  const place = places[0];
  if (place === undefined || places.length !== 1) {
    throw new Error(`the quote stands ${places.length} times in its block`);
  }
  return place;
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
  #ids = 0;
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
      blockId: () => `e-${(host as EngineHost).#nextId()}`,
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

  #nextId(): number {
    this.#ids += 1;
    return this.#ids;
  }

  read(markdown: string): ProseMirrorNode {
    return this.#engine.parseMarkdown(markdown);
  }

  write(doc: ProseMirrorNode): { markdown: string; lines: number[] } {
    const written = this.#engine.serializeMarkdown(doc);
    return { markdown: written.replace(/\n$/, ""), lines: this.#lines };
  }

  #readPart(part: UploadPart): { blocks: ProseMirrorNode[]; open: boolean } {
    if (part.whole) return { blocks: childrenOf(this.read(part.markdown)), open: false };
    const notes = part.footnotes ?? [];
    const before = !part.opens && /^(?:---|\ufeff)/.test(part.markdown);
    const after = [...notes.map((label) => `[^${label}]: ${LAST}`), LAST];
    const all = childrenOf(
      this.read([...(before ? [LAST] : []), part.markdown, ...after].join("\n\n"))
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

  edit(part: EditPart, step: (name: string) => void): WrittenPart {
    const { blocks } = this.#readPart(part);
    step("read");
    const doc = this.#docOf(blocks);
    const place = placeOf(doc, part);
    const marks = marksCovering(doc, place.from, place.to);
    const words = this.read(`${LAST} ${part.with} ${LAST}`).child(0);
    const inserted: ProseMirrorNode[] = [];
    words.content.cut(2, words.content.size - 2).forEach((node) => {
      inserted.push(node.mark(marks.reduce((set, mark) => mark.addToSet(set), node.marks)));
    });
    const edited = doc.replace(place.from, place.to, new Slice(Fragment.fromArray(inserted), 0, 0));
    step("edit");
    return this.#finish(part, childrenOf(edited), undefined, step);
  }

  #line(markdown: string, notes: readonly string[] = []): ProseMirrorNode | undefined {
    const definitions = notes.map((label) => `[^${label}]: ${LAST}`);
    const read = this.read([markdown, ...definitions].join("\n\n"));
    const line = read.firstChild;
    const alone = read.childCount === 1 + notes.length && line?.type.name === "paragraph";
    return alone ? (line ?? undefined) : undefined;
  }

  #inline(given: ChangedBlock): Fragment {
    const words = this.#line(`${LAST} ${given.with} ${LAST}`, given.footnotes);
    if (words === undefined) throw new Error("the text is not one line of words");
    return words.content.cut(2, words.content.size - 2);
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

  #pieceWritten(piece: Piece, paragraph: ProseMirrorNode, own: string): WrittenBlock {
    const from = piece.starts ? 0 : 2;
    const inner = paragraph.content.cut(from, paragraph.content.size - (piece.ends ? 0 : 2));
    return {
      markdown: own,
      lines: [],
      content: inner.content.map((node) => node.toJSON()),
      open: false,
      same: true,
      piece: { start: piece.start, inner: piece.inner, written: piece.written },
    };
  }

  editBlock(given: ChangedBlock, step: (name: string) => void): WrittenBlock {
    const doc = this.#docOf([documentFromJSON(this.#engine.schema, given.block)]);
    step("take");
    const inserted = this.#inline(given);
    step("read");
    const marks = marksCovering(doc, given.from, given.to);
    const marked = Fragment.fromArray(
      inserted.content.map((node) =>
        node.mark(marks.reduce((set, mark) => mark.addToSet(set), node.marks))
      )
    );
    const piece = given.uncut ? undefined : pieceOfEdit(given.markdown, doc, given);
    step("cut");
    if (piece !== undefined) {
      const { textblock, start, inner } = piece;
      const paragraph = this.#cut(
        piece,
        textblock.content
          .cut(inner.from, given.from - start)
          .append(marked)
          .append(textblock.content.cut(given.to - start, inner.to))
      );
      const { markdown } = this.write(this.#docOf([paragraph]));
      step("write");
      const own = this.#own(piece, markdown);
      const back = own === undefined ? undefined : this.#line(markdown, given.footnotes);
      const same = back !== undefined && sameTree(paragraph, back);
      step("read back");
      if (same && own !== undefined) return this.#pieceWritten(piece, paragraph, own);
    }
    const edited = doc.replace(given.from, given.to, new Slice(marked, 0, 0));
    const part = { markdown: "", opens: false, footnotes: given.footnotes };
    return this.#finish(part, childrenOf(edited), undefined, step);
  }

  uploadBlock(given: ChangedBlock, step: (name: string) => void): WrittenBlock {
    const { markdown } = given;
    const doc = this.#docOf([documentFromJSON(this.#engine.schema, given.block)]);
    step("take");
    const piece = given.uncut ? undefined : pieceOfUpload(markdown, doc, given);
    step("cut");
    if (piece !== undefined) {
      const text =
        markdown.slice(piece.written.from, given.from) +
        given.with +
        markdown.slice(given.to, piece.written.to);
      const handed = (piece.starts ? "" : `${LAST} `) + text + (piece.ends ? "" : ` ${LAST}`);
      const paragraph = this.#line(handed, given.footnotes);
      step("read");
      if (paragraph !== undefined) {
        const written = this.write(this.#docOf([paragraph])).markdown;
        step("write");
        const own = written === handed ? this.#own(piece, written) : undefined;
        if (own !== undefined) return this.#pieceWritten(piece, paragraph, own);
      }
    }
    if (given.pieceOnly) return { markdown: "", lines: [], content: [], open: false, same: false };
    const whole = markdown.slice(0, given.from) + given.with + markdown.slice(given.to);
    return this.upload({ markdown: whole, opens: false, footnotes: given.footnotes }, step);
  }

  call(request: EngineRequest, began = clock()): unknown {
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
      case "edit":
        return { parts: request.parts.map((part) => this.edit(part, step)), steps };
      case "edit blocks":
        return { parts: request.blocks.map((block) => this.editBlock(block, step)), steps };
      case "upload blocks":
        return { parts: request.blocks.map((block) => this.uploadBlock(block, step)), steps };
    }
  }
}
