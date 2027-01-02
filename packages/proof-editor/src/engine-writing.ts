import { defaultHandlers, type Handle, type Info, type State } from "mdast-util-to-markdown";
import type { Options as RemarkStringifyOptions } from "remark-stringify";
import type { BlockSchema } from "./block-schema.js";
import { BLOCK_ID_NODES } from "./editor/schema/block-ids.js";
import { createHeadlessProof, type HeadlessProofEditor } from "./lib-headless.js";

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

const DELIMITERS: Record<string, string> = { left: ":---", center: ":---:", right: "---:" };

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

const LONE_RETURN = /\r(?!\n)/g;

const withLineFeeds = (write: WriterHandle): Handle => {
  const literal: WriterHandle = (node, parent, state, info) =>
    write({ ...node, value: node.value?.replace(LONE_RETURN, "\n") }, parent, state, info);
  return Object.assign(literal, write) as unknown as Handle;
};

const writeCodeSpan = Object.assign(
  (node: MdastNode, parent: MdastNode | undefined, state: State, info: Info): string => {
    const write = defaultHandlers.inlineCode as unknown as WriterHandle;
    const written = write(node, parent, state, info);
    return state.stack.includes("tableCell") ? written.replaceAll("|", "\\|") : written;
  },
  { peek: defaultHandlers.inlineCode.peek }
);

const writeFrontmatter: WriterHandle = ({ value }) => (value ? `---\n${value}\n---` : "---\n---");

const bareInWords = (text: string) =>
  text.replace(/(?<=[\p{L}\p{N}])(?:\\_)+(?=[\p{L}\p{N}])/gu, (escaped) =>
    escaped.replaceAll("\\", "")
  );

export type Escapes = "every" | "fewest" | "each tried";

export interface EngineWriting {
  readonly editor: HeadlessProofEditor;
  readonly topLines: () => number[];
  readonly withEscapes: <Result>(escapes: Escapes, write: () => Result) => Result;
}

export async function createEngineWriting(
  blockSchema: BlockSchema,
  nextId: () => string
): Promise<EngineWriting> {
  let written: number[] = [];
  const root: WriterHandle = (node, parent, state, info) => {
    const handle = state.handle as unknown as WriterHandle;
    const lines: number[] = [];
    let loneReturns = 0;
    const traced: WriterHandle = (child, within, at, where) => {
      if (within !== node) return handle(child, within, at, where);
      lines.push((where as Info).now.line - 1 - loneReturns);
      const text = handle(child, within, at, where);
      loneReturns += text.match(LONE_RETURN)?.length ?? 0;
      return text;
    };
    state.handle = Object.assign(traced, handle) as unknown as State["handle"];
    try {
      const text = (defaultHandlers.root as unknown as WriterHandle)(node, parent, state, info);
      return text.replace(/^\ufeff/, "&#xFEFF;");
    } finally {
      state.handle = handle as unknown as State["handle"];
      written = lines;
    }
  };
  const editor = await createHeadlessProof({
    blockId: (type) => (BLOCK_ID_NODES.some((name) => name === type.name) ? null : nextId()),
    blockSchema,
    writing: {
      bullet: "-",
      handlers: {
        root: root as unknown as Handle,
        break: writeBreak as unknown as Handle,
        code: withLineFeeds(defaultHandlers.code as unknown as WriterHandle),
        delete: writeStruck as unknown as Handle,
        emphasis: besideStars(defaultHandlers.emphasis as unknown as Handle, "*"),
        html: withLineFeeds(defaultHandlers.html as unknown as WriterHandle),
        inlineCode: withLineFeeds(writeCodeSpan),
        link: writeLink as unknown as Handle,
        strong: besideStars(defaultHandlers.strong as unknown as Handle, "**"),
        text: ((node: MdastNode, _: unknown, state: State, info: Info) =>
          bareInWords(state.safe(node.value ?? "", info)).replaceAll(
            "\r",
            "&#xD;"
          )) as unknown as Handle,
        table: ((node: MdastNode, _: unknown, state: State, info: Info) =>
          writeTable(node, state, info)) as unknown as Handle,
        yaml: withLineFeeds(writeFrontmatter),
      },
    } as RemarkStringifyOptions,
  });
  return { editor, topLines: () => written, withEscapes: (_, write) => write() };
}
