import { Fragment, Mark, type Node as ProseMirrorNode, Slice } from "@milkdown/prose/model";
import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";
import type { Options as RemarkStringifyOptions } from "remark-stringify";
import type { BlockSchema } from "./block-schema.js";
import { type DocumentJSON, documentFromJSON } from "./document-json.js";
import { BLOCK_ID_NODES } from "./editor/schema/block-ids.js";
import { createHeadlessProof, type HeadlessProofEditor } from "./lib-headless.js";

type Counts = Readonly<Record<string, number>>;

export interface Inside {
  readonly starts: boolean;
  readonly ends: boolean;
  readonly nested: boolean;
  readonly cell: boolean;
  readonly markdown: string;
  readonly block?: DocumentJSON;
  readonly signs: Counts;
  readonly slashed?: Counts;
  readonly elsewhere?: Counts;
  readonly brought?: readonly string[];
  readonly marks: readonly string[];
}

interface Place {
  readonly opens?: boolean;
  readonly footnotes?: readonly string[];
  readonly whole?: boolean;
  readonly inside?: Inside;
}

export interface UploadPart extends Place {
  readonly markdown: string;
}

export interface Change {
  readonly from: number;
  readonly to: number;
  readonly with: string;
}

export interface ChangedBlock {
  readonly block: DocumentJSON;
  readonly changes: readonly Change[];
  readonly footnotes?: readonly string[];
  readonly inside?: Inside;
}

export type EngineRequest = { readonly ids?: readonly string[] } & EngineOperation;

type EngineOperation =
  | { readonly op: "read"; readonly markdown: string }
  | { readonly op: "write"; readonly doc: DocumentJSON }
  | { readonly op: "upload"; readonly parts: readonly UploadPart[] }
  | { readonly op: "edit blocks"; readonly blocks: readonly ChangedBlock[] };

type Refusal =
  | "border"
  | "stored"
  | "written"
  | "closing sign"
  | "angle"
  | "address"
  | "escape"
  | "pair";

export interface WrittenPart {
  readonly markdown: string;
  readonly lines: readonly number[];
  readonly content: readonly unknown[];
  readonly open: boolean;
  readonly same: boolean;
  readonly why?: Refusal;
}

export type Steps = Record<string, number>;

type Step = (name: string) => void;

interface Settled {
  readonly blocks: readonly ProseMirrorNode[];
  readonly markdown: string;
  readonly lines: readonly number[];
  readonly same: boolean;
}

interface Held {
  readonly text: string;
  readonly nodes: readonly ProseMirrorNode[];
  readonly size: number;
}

interface Stretch extends Inside {
  readonly before: Held;
  readonly after: Held;
  readonly line: ProseMirrorNode;
}

interface Read {
  readonly blocks: readonly ProseMirrorNode[];
  readonly open: boolean;
}

interface Asked {
  readonly part: Place;
  readonly texts: readonly string[];
}

type Reading<T> = Generator<Asked, T, readonly Read[]>;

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

const NOTHING: WrittenPart = { markdown: "", lines: [], content: [], open: false, same: false };

const refused = (why: Refusal): WrittenPart => ({ ...NOTHING, why });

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

const plainBlocks = (blocks: readonly ProseMirrorNode[]) =>
  blocks.map((block) => withPlainSpaces(withEvenRows(block)));

const isParagraph = (block: ProseMirrorNode | undefined) => block?.type.name === "paragraph";

function withCodeOnOneLine(textblock: ProseMirrorNode): ProseMirrorNode {
  const nodes = childrenOf(textblock).map((node) =>
    isCode(node) && /[\r\n]/.test(node.text ?? "")
      ? node.type.schema.text((node.text ?? "").replace(/\r\n?|\n/g, " "), node.marks)
      : node
  );
  return textblock.copy(Fragment.fromArray(nodes));
}

function withoutLastBreaks(textblock: ProseMirrorNode): ProseMirrorNode {
  const nodes = childrenOf(textblock);
  for (let last = nodes.at(-1); last !== undefined; last = nodes.at(-1)) {
    if (last.type.name !== "hardbreak" && !isBlank(last)) break;
    nodes.pop();
  }
  return textblock.copy(Fragment.fromArray(nodes));
}

function bareSpaces(textblock: ProseMirrorNode): ProseMirrorNode {
  const bare = withoutLastBreaks(withSpaces(withCodeOnOneLine(textblock), () => false));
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

const ROUNDS = 4;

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

const besideStars = (write: Handle, sign: string): Handle =>
  Object.assign(
    (node: MdastNode, parent: unknown, state: State, info: Info): string => {
      const written = (write as unknown as WriterHandle)(node, parent as MdastNode, state, info);
      const words = written.slice(sign.length, -sign.length);
      if (!info.before.endsWith("*") || !/^[\p{P}\p{S}]/u.test(words)) return written;
      if (/[\p{L}\p{N}]/u.test(info.after)) {
        state.attentionEncodeSurroundingInfo = { before: false, after: true };
      }
      const other = "_".repeat(sign.length);
      return other + words + other;
    },
    { peek: () => "*" }
  ) as unknown as Handle;

const writeLink = Object.assign(
  (node: MdastNode, parent: unknown, state: State, info: Info): string => {
    const write = () =>
      (defaultHandlers.link as unknown as WriterHandle)(node, parent as MdastNode, state, info);
    const written = write();
    if (!/^<(?:[^<>:]*@[^<>]*_|[^<>]*\\)/.test(written)) return written;
    const { options } = state;
    state.options = { ...options, resourceLink: true };
    try {
      return write();
    } finally {
      state.options = options;
    }
  },
  { peek: defaultHandlers.link.peek }
);

const writeBreak = (node: MdastNode, parent: MdastNode, state: State, info: Info): string => {
  const written = (defaultHandlers.break as unknown as WriterHandle)(node, parent, state, info);
  const next = parent.children?.[parent.children.indexOf(node) + 1];
  return written.endsWith("\n") && next?.type === "html" ? `${written} ` : written;
};

const bareInWords = (text: string) =>
  text.replace(/(?<=[\p{L}\p{N}])(?:\\_)+(?=[\p{L}\p{N}])/gu, (escaped) =>
    escaped.replaceAll("\\", "")
  );

const held = (text: string, { before, after }: Stretch) => before.text + text + after.text;

const CELL_EDGES = ["| ", " |\n| --- |\n|  |"] as const;

function lineOf([block, ...others]: readonly ProseMirrorNode[], { cell }: Inside) {
  const row = block?.type.name === "table" && block.childCount === 2 ? block.firstChild : null;
  const line = cell ? row?.childCount === 1 && row.firstChild?.firstChild : block;
  return others.length === 0 && line && isParagraph(line) ? line : undefined;
}

const blankBesideLetters = (text: string, { starts, ends }: Inside) =>
  (starts || /^ \S/.test(text)) && (ends || /\S $/.test(text));

const blankAtEnds = (text: string, { starts, ends, cell }: Inside) =>
  (starts ? !(cell && /^(?:\s|$)/.test(text)) : /^ \S/.test(text)) &&
  (ends ? !(cell && /(?:\s|^)$/.test(text)) : /\S $/.test(text));

const holdsEnds = (line: ProseMirrorNode, { before, after }: Stretch) =>
  [
    [line.firstChild, before.nodes[0]],
    [line.lastChild, after.nodes[0]],
  ].every(([node, by]) => !by || (node && Mark.sameSet(node.marks, by.marks)));

const SIGNS: Record<string, readonly string[]> = {
  strong: ["*", "_"],
  emphasis: ["*", "_"],
  strike_through: ["~"],
};

const isMarker = (side: string) => /^[*_~n]$/.test(side);

const sideOf = (char: string) => {
  if (char.length > 1) return "a";
  if (/\s/.test(char)) return " ";
  if (/\d/.test(char)) return "0";
  if (char === "") return "n";
  if (/[*_~]/.test(char)) return char;
  return /[\p{P}\p{S}]/u.test(char) ? "." : "a";
};

const isWord = (side: string) => side === "a" || side === "0";

const reaches = (near: string, far: string) => isWord(near) || (near !== " " && !isWord(far));

const inWord = ([before, sign, after]: readonly string[]) =>
  sign === "_" && isWord(before ?? "") && isWord(after ?? "");

const pairsToward = (sign: string, near: string, far: string) =>
  !inWord([...sign]) && (isMarker(near) || reaches(near, far));

const opens = (sign: string) => pairsToward(sign, sign.slice(-1), sign.slice(0, 1));

const closes = (sign: string) => pairsToward(sign, sign.slice(0, 1), sign.slice(-1));

const signsOf = (line: ProseMirrorNode) =>
  childrenOf(line).flatMap((node) =>
    !node.isText || isCode(node)
      ? []
      : [...(node.text ?? "").matchAll(/(?<=(^|.))([*_~])(?=(.|$))/gsu)].map(
          ([, before = "", sign = "", after = ""]) => sideOf(before) + sign + sideOf(after)
        )
  );

const hasSign = (mark: Mark) => mark.type.name in SIGNS;

const isLinked = (node: ProseMirrorNode) => node.marks.some((mark) => mark.type.name === "link");

interface Turning {
  readonly sign: string;
  readonly as: string;
}

function withoutCode(text: string, line: ProseMirrorNode): string {
  const codes = childrenOf(line).flatMap((node) => (isCode(node) ? [`\`${node.text}\``] : []));
  return [...new Set(codes)].reduce((rest, code) => {
    const around = rest.split(code);
    const count = codes.filter((one) => one === code).length;
    return around.length === count + 1 ? around.join("``") : rest;
  }, text);
}

function turningSigns(text: string, line: ProseMirrorNode): Turning[] {
  const own = withoutCode(text, line);
  return [...own.matchAll(/\\[!-/:-@[-`{-~]|([*_~])\1*/g)].flatMap(({ 0: run, 1: sign, index }) => {
    if (sign === undefined) return [];
    const as = sideOf(own[index - 1] ?? " ") + sign + sideOf(own[index + run.length] ?? " ");
    return opens(as) && closes(as) ? [{ sign, as: run + as }] : [];
  });
}

function turnedBefore(inside: Stretch): Set<string> {
  const text = withBareSigns(inside.markdown);
  const [sign, other] = ["*", "_"].filter((one) => text.includes(one));
  if (sign === undefined || other !== undefined || text.includes("&")) return new Set();
  const nodes = childrenOf(inside.line);
  const marks = nodes.flatMap((node, at) => {
    const last = nodes[at - 1];
    const [mark, second] = node.marks.filter(
      (one) => hasSign(one) && !(last && one.isInSet(last.marks))
    );
    const ended = last?.marks.some((one) => !one.isInSet(node.marks));
    if (mark === undefined || second !== undefined || ended || isLinked(node)) return [];
    const run = { strong: 2, emphasis: 1 }[mark.type.name] ?? 0;
    const before = last?.text?.slice(-1);
    const after = isCode(node) ? "." : node.text?.slice(0, 1);
    if (run === 0 || !before || !after) return [];
    return [sign.repeat(run) + sideOf(before) + sign + sideOf(after)];
  });
  return new Set(marks);
}

const escapesOf = (text: string, sign: string) =>
  (text.match(/\\[!-/:-@[-`{-~]/g) ?? []).filter((escaped) => escaped[1] === sign).length;

const PLAIN_ADDRESS =
  /^\(?(?:https?:\/\/|www\.|[-\w.+]+@)[-a-z\d]+(?:\.[-a-z\d]+)+(?:\/[-\w./~%#?=&+]*)?\)?[.,;:]?$/i;

const addressesArePlain = (text: string) =>
  (text.match(/\S*(?:https?:\/\/|www\.|@)\S*/gi) ?? []).every(
    (word) => PLAIN_ADDRESS.test(word) || /^(?:<[^<>]*>|[^<>@]*\]\([^()]*\))[.,;:]?$/.test(word)
  );

const withBareSigns = (text: string) =>
  text.replace(/\\[!-/:-@[-`{-~]/g, "").replace(/(?<=[\p{L}\p{N}])_+(?=[\p{L}\p{N}])/gu, "");

const mayPair = (sign: string) => (sign[1] === "<" ? /[ai!/?]$/.test(sign) : !inWord([...sign]));

const isSlashed = (sign: string) => mayPair(sign) && !/^;|&$/.test(sign);

function standingBare({ signs, slashed = {}, elsewhere = {} }: Inside): string[] {
  const sum = (counts: Counts, sign: string, counted: (one: string) => boolean) =>
    Object.keys(counts).reduce(
      (all, one) => (one[1] === sign && counted(one) ? all + (counts[one] ?? 0) : all),
      0
    );
  const bare = new Map<string, boolean>();
  return Object.keys(signs).filter((one) => {
    const sign = one[1] as string;
    if (!bare.has(sign)) {
      const inCode = sum(elsewhere, sign, isSlashed);
      const escaped = sum(slashed, sign, isSlashed) - inCode - (elsewhere[sign] ?? 0);
      bare.set(sign, escaped < sum(signs, sign, mayPair));
    }
    return mayPair(one) && bare.get(sign);
  });
}

const isAll = (line: ProseMirrorNode, mark: Mark) =>
  childrenOf(line).every((node) => mark.isInSet(node.marks));

function pairsOutside(
  line: ProseMirrorNode,
  written: string,
  given: string | undefined,
  inside: Stretch
): Refusal | undefined {
  const run = inside.before.nodes.flatMap(({ marks }) => marks);
  if (run.some((mark) => isAll(inside.line, mark) && !isAll(line, mark))) return "closing sign";
  const around = run.map((mark) => mark.type.name);
  const { brought = [] } = inside;
  const stored = standingBare(inside);
  const stand = (sign: string, all: readonly string[] = [...stored, ...brought]) =>
    all.filter((one) => one[1] === sign);
  const before = turnedBefore(inside);
  const turning = [written, given ?? ""].flatMap((text) => turningSigns(text, line));
  const ofMark = (marks: readonly string[], sign: string) =>
    marks.some((mark) => SIGNS[mark]?.includes(sign));
  const closing = turning.some(
    ({ sign, as }) =>
      stand(sign, brought).some(opens) ||
      (!before.has(as) && (stand(sign, stored).some(opens) || ofMark(around, sign)))
  );
  if (closing) return "closing sign";
  if (`${written}${given}`.includes(">") && stand("<").some(mayPair)) return "angle";
  if (given === undefined) return undefined;
  if (stand("[").length > 0 && !addressesArePlain(given)) return "address";
  const bare = (sign: string) => escapesOf(bareInWords(written), sign) > escapesOf(given, sign);
  if (["`", "<", "("].some(bare)) return "escape";
  const pairs = signsOf(line).some((one) => {
    const sign = one[1] as string;
    if (!bare(sign) || (!opens(one) && !closes(one))) return false;
    return (
      ofMark(inside.marks, sign) ||
      (opens(one) && stand(sign).some(closes)) ||
      (closes(one) && stand(sign).some(opens))
    );
  });
  return pairs ? "pair" : undefined;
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
  #table: ProseMirrorNode | undefined;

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
          break: writeBreak as unknown as Handle,
          delete: writeStruck as unknown as Handle,
          emphasis: besideStars(defaultHandlers.emphasis as unknown as Handle, "*"),
          link: writeLink as unknown as Handle,
          strong: besideStars(defaultHandlers.strong as unknown as Handle, "**"),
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

  #readPart(part: Place, markdown: string): Read {
    if (part.whole) return { blocks: childrenOf(this.read(markdown)), open: false };
    const notes = part.footnotes ?? [];
    const before = !part.opens && /^(?:---|\ufeff)/.test(markdown);
    const after = [...notes.map((label) => `[^${label}]: ${LAST}`), LAST];
    const all = childrenOf(this.read([...(before ? [LAST] : []), markdown, ...after].join("\n\n")));
    const own = all.length - after.length;
    const closed =
      own >= (before ? 1 : 0) &&
      all.slice(own).every((block, index) => {
        const kind = index < notes.length ? "footnote_definition" : "paragraph";
        return block.type.name === kind && block.textContent === LAST;
      });
    return { blocks: all.slice(before ? 1 : 0, own), open: !closed };
  }

  #readTexts(part: Place, texts: readonly string[]): readonly Read[] {
    if (texts.length > 1) {
      const taken = this.#taken;
      const { blocks, open } = this.#readPart(part, [LAST, ...texts].join("\n\n"));
      const lines = blocks.slice(1);
      if (!open && lines.length === texts.length && lines.every(isParagraph)) {
        return lines.map((line) => ({ blocks: [line], open }));
      }
      this.#taken = taken;
    }
    return texts.map((text) => this.#readPart(part, text));
  }

  #readAsked(asked: readonly Asked[]): (readonly Read[])[] {
    const notes = ({ part }: Asked) => (part.footnotes ?? []).join("\n");
    const read = new Map<Asked, readonly Read[]>();
    for (const one of asked) {
      if (read.has(one)) continue;
      const same = asked.filter((other) => notes(other) === notes(one));
      const all = [
        ...this.#readTexts(
          one.part,
          same.flatMap(({ texts }) => texts)
        ),
      ];
      for (const other of same) read.set(other, all.splice(0, other.texts.length));
    }
    return asked.map((one) => read.get(one) ?? []);
  }

  #together<T>(readings: readonly Reading<T>[]): T[] {
    const steps = readings.map((reading) => reading.next());
    for (;;) {
      const asking = steps.flatMap((one, index) => (one.done ? [] : [index]));
      if (asking.length === 0) return steps.map((one) => one.value as T);
      const read = this.#readAsked(asking.map((index) => steps[index]?.value as Asked));
      asking.forEach((index, at) => {
        steps[index] = (readings[index] as Reading<T>).next(read[at] as readonly Read[]);
      });
    }
  }

  #answers<P extends Place>(
    parts: readonly P[],
    answer: (part: P) => Reading<WrittenPart>
  ): WrittenPart[] {
    const stretches = this.#together(parts.filter(({ inside }) => inside).map(answer));
    return parts.map((part) => {
      const one = part.inside ? stretches.shift() : this.#together([answer(part)])[0];
      return one as WrittenPart;
    });
  }

  #docOf(blocks: readonly ProseMirrorNode[]): ProseMirrorNode {
    return this.#engine.schema.topNodeType.create(null, blocks as ProseMirrorNode[]);
  }

  *#settled(
    part: Place,
    blocks: readonly ProseMirrorNode[],
    given: string | undefined,
    step: Step
  ): Reading<Settled> {
    const write = (own: readonly ProseMirrorNode[]) => ({
      blocks: own,
      ...this.write(this.#docOf(own)),
    });
    const first = write(blocks);
    step("write");
    if (first.markdown === given) return { ...first, same: true };
    let on = first;
    for (let round = 0; round < ROUNDS; round++) {
      const [back] = (yield { part, texts: [on.markdown] }) as [Read];
      const read = plainBlocks(back.blocks);
      if (back.open || !eachSame(on.blocks, read, sameButForSpaces)) break;
      if (eachSame(on.blocks, read, sameTree)) return { ...on, same: true };
      const again = write(read);
      if (again.markdown === on.markdown) return { ...again, same: true };
      on = again;
    }
    return { ...first, same: false };
  }

  #letterIn(marks: readonly Mark[]): readonly [string, string] {
    if (marks.length === 0) return [LAST, LAST];
    const { schema } = this.#engine;
    const line = schema.nodes.paragraph?.create(null, schema.text(LAST + LAST, marks));
    const { markdown } = this.write(this.#docOf([line as ProseMirrorNode]));
    const at = markdown.indexOf(LAST + LAST) + LAST.length;
    return [markdown.slice(0, at), markdown.slice(at)];
  }

  #stretch(inside: Inside, block: ProseMirrorNode): Stretch {
    const { starts, ends, cell } = inside;
    const hold = (atEnd: boolean, beside: ProseMirrorNode | null, side: 0 | 1): Held => {
      const edge = cell ? CELL_EDGES[side] : "";
      if (atEnd) return { text: edge, nodes: [], size: 0 };
      const marks = beside?.marks ?? [];
      const letter = this.#letterIn(marks)[side];
      const node = this.#engine.schema.text(LAST, marks);
      return { text: side === 0 ? edge + letter : letter + edge, nodes: [node], size: 1 };
    };
    return {
      ...inside,
      line: block,
      before: hold(starts, block.firstChild, 0),
      after: hold(ends, block.lastChild, 1),
    };
  }

  *#refusal(part: Place, inside: Stretch, block: ProseMirrorNode): Reading<Refusal | undefined> {
    const text = held(inside.markdown, inside);
    if (
      !blankAtEnds(inside.markdown, inside) ||
      (inside.nested && inside.markdown.includes("\n")) ||
      [inside.before, inside.after].some(({ nodes }) => nodes.some((node) => node.marks.length > 1))
    ) {
      return "border";
    }
    const own = this.#heldBlock(block, inside);
    const [{ blocks, open }] = (yield { part, texts: [text] }) as [Read];
    return !open && eachSame([own], plainBlocks(blocks), sameButForSpaces) ? undefined : "stored";
  }

  #heldBlock(line: ProseMirrorNode, { before, after, cell }: Stretch): ProseMirrorNode {
    const [first, last] = [before, after].map(({ nodes }) => Fragment.from(nodes));
    const own = line.copy((first as Fragment).append(line.content).append(last as Fragment));
    if (!cell) return own;
    this.#table ??= this.read(CELL_EDGES.join(LAST)).child(0);
    const table = this.#table;
    const row = table.child(0);
    const heading = row.copy(Fragment.from(row.child(0).copy(Fragment.from(own))));
    return table.copy(table.content.replaceChild(0, heading));
  }

  *#finish(
    part: Place & { readonly inside?: Stretch },
    blocks: readonly ProseMirrorNode[],
    given: string | undefined,
    step: Step
  ): Reading<WrittenPart> {
    if (blocks.length === 0) return { ...NOTHING, same: true };
    const { inside } = part;
    const settled = yield* this.#settled(part, blocks, given, step);
    step("read back");
    const { lines, markdown, same } = settled;
    if (inside === undefined) {
      const content = settled.blocks.map((block) => block.toJSON());
      return { markdown, lines, content, open: false, same };
    }
    const line = lineOf(settled.blocks, inside);
    if (!same || line === undefined) return refused("written");
    const { before, after } = inside;
    const own = markdown.slice(before.text.length, markdown.length - after.text.length);
    if (
      !holdsEnds(line, inside) ||
      held(own, inside) !== markdown ||
      (inside.nested && own.includes("\n"))
    ) {
      return refused("written");
    }
    if (!blankBesideLetters(own, inside)) return refused("border");
    const pairs = pairsOutside(line, markdown, given, inside);
    if (pairs !== undefined) return refused(pairs);
    const content = [line.cut(before.size, line.content.size - after.size).toJSON()];
    return { markdown: own, lines, content, open: false, same };
  }

  *#upload(part: UploadPart, step: Step): Reading<WrittenPart> {
    let inside: Stretch | undefined;
    let text = part.markdown;
    if (part.inside !== undefined) {
      if (part.inside.block === undefined) return refused("stored");
      const { nested, starts, cell } = part.inside;
      if (nested && starts && !cell && /^\s/.test(text)) return refused("border");
      if (nested && text.includes("\n")) return refused("written");
      const block = documentFromJSON(this.#engine.schema, part.inside.block);
      inside = this.#stretch(part.inside, block);
      text = held(text, inside);
      const why = yield* this.#refusal(part, inside, block);
      if (why !== undefined) return refused(why);
    }
    step("read the stored text");
    const [{ blocks, open }] = (yield { part, texts: [text] }) as [Read];
    step("read");
    if (open) return { ...NOTHING, open };
    return yield* this.#finish({ ...part, inside }, plainBlocks(blocks), text, step);
  }

  *#inserted(doc: ProseMirrorNode, given: ChangedBlock): Reading<Fragment[]> {
    const texts = given.changes.map((change) => `${LAST} ${change.with} ${LAST}`);
    const read = yield { part: { footnotes: given.footnotes }, texts };
    const lines = read.flatMap(({ blocks, open }) => (open ? [] : blocks));
    if (lines.length !== texts.length || !lines.every(isParagraph)) {
      throw new Error("the text is not one line of words");
    }
    return lines.map((line, index) => {
      const { from, to } = given.changes[index] as Change;
      const marks = marksCovering(doc, from, to);
      return Fragment.fromArray(
        line.content
          .cut(2, line.content.size - 2)
          .content.map((node) =>
            node.isText
              ? node.mark(marks.reduce((set, mark) => mark.addToSet(set), node.marks))
              : node
          )
      );
    });
  }

  *#editBlock(given: ChangedBlock, step: Step): Reading<WrittenPart> {
    const { footnotes } = given;
    const block = documentFromJSON(this.#engine.schema, given.block);
    const doc = this.#docOf([block]);
    step("take");
    const inside = given.inside && this.#stretch(given.inside, block);
    if (inside !== undefined) {
      const why = yield* this.#refusal({ footnotes, inside }, inside, block);
      if (why !== undefined) return refused(why);
      step("read the stored text");
    }
    const inserted = yield* this.#inserted(doc, given);
    step("read");
    const edited = given.changes.reduceRight(
      (whole, { from, to }, index) =>
        whole.replace(from, to, new Slice(inserted[index] as Fragment, 0, 0)),
      doc
    );
    const changed = inside ? this.#docOf([this.#heldBlock(edited.child(0), inside)]) : edited;
    const blocks = childrenOf(withPlainSpaces(changed));
    return yield* this.#finish({ footnotes, inside }, blocks, undefined, step);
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
        return { parts: this.#answers(request.parts, (part) => this.#upload(part, step)), steps };
      case "edit blocks":
        return { parts: this.#answers(request.blocks, (one) => this.#editBlock(one, step)), steps };
    }
  }
}
