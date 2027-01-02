import { closeSync, existsSync, openSync, writeSync } from "node:fs";
import { join } from "node:path";
import { parseScriptArgs } from "./args.ts";
import { lines } from "./lines.ts";

export interface Mark {
  type: string;
  attrs?: Record<string, unknown> | null;
}

export interface DocumentNode {
  type: string;
  text?: string;
  attrs?: Record<string, unknown> | null;
  marks?: Mark[];
  content?: DocumentNode[];
}

export interface Reading {
  pm?: DocumentNode;
  err?: string;
}

export interface Written {
  text: string | null;
  stored: DocumentNode | null;
  editor: Reading | null;
}

export interface Side {
  id: string;
  md: string;
  doc?: DocumentNode;
  editor: Reading | null;
  shown: Reading | null;
  stored: DocumentNode | null;
  refusal: string;
  refusesOwnText: boolean;
  editorRefused: boolean;
  text: string | null;
  textStored: DocumentNode | null;
  textEditor: Reading | null;
  written: Written | null;
  display: DocumentNode | null;
  version: DocumentNode | null;
  panics: string[];
}

export interface Pair {
  head: Side;
  base?: Side;
}

export interface Verdict {
  state: "NEW" | "HELD" | "FOUND";
  kind: string;
}

interface Compared {
  spacing: boolean;
  commentMarks: boolean;
}

const exact: Compared = { spacing: true, commentMarks: true };
const stored: Compared = { spacing: true, commentMarks: false };
const words: Compared = { spacing: false, commentMarks: false };

function marksComment({ type }: Mark): boolean {
  return type.startsWith("proof") || type === "dispatchAsk" || type === "dispatch_ask";
}

function sorted(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(sorted);
  if (value === null || typeof value !== "object") return value;
  const entries = Object.entries(value).filter(([, held]) => held !== null && held !== undefined);
  entries.sort(([a], [b]) => (a < b ? -1 : 1));
  return Object.fromEntries(entries.map(([name, held]) => [name, sorted(held)]));
}

function withShortRowsFilled(rows: DocumentNode[]): DocumentNode[] {
  const header = rows[0]?.content ?? [];
  return rows.map((row, index) => {
    const cells = row.content ?? [];
    if (index === 0 || cells.length === 0 || cells.length >= header.length) return row;
    const added = header.slice(cells.length).map(
      (above): DocumentNode => ({
        type: "table_cell",
        attrs: { alignment: above.attrs?.alignment, colspan: 1, colwidth: null, rowspan: 1 },
        content: [{ type: "paragraph" }],
      })
    );
    return { ...row, content: [...cells, ...added] };
  });
}

function canonical(node: DocumentNode, compared: Compared): DocumentNode {
  const { blockId: _, ...attrs } = node.attrs ?? {};
  if (!compared.spacing) delete attrs.spread;
  const marks = (node.marks ?? [])
    .filter((mark) => compared.commentMarks || !marksComment(mark))
    .map((mark) => JSON.stringify(sorted(mark)))
    .sort();
  const children = node.content ?? [];
  const content: DocumentNode[] = [];
  for (const child of node.type === "table" ? withShortRowsFilled(children) : children) {
    const next = canonical(child, compared);
    const last = content.at(-1);
    if (
      last?.text !== undefined &&
      next.text !== undefined &&
      JSON.stringify(last.marks) === JSON.stringify(next.marks)
    ) {
      last.text += next.text;
    } else {
      content.push(next);
    }
  }
  const held = sorted(attrs) as Record<string, unknown>;
  return {
    type: node.type,
    ...(node.text === undefined ? {} : { text: node.text }),
    ...(Object.keys(held).length > 0 ? { attrs: held } : {}),
    ...(marks.length > 0 ? { marks: marks.map((mark) => JSON.parse(mark)) } : {}),
    ...(content.length > 0 ? { content } : {}),
  };
}

function same(a: DocumentNode, b: DocumentNode | null | undefined, compared: Compared): boolean {
  return (
    b !== null &&
    b !== undefined &&
    JSON.stringify(canonical(a, compared)) === JSON.stringify(canonical(b, compared))
  );
}

function pictureLinks(node: DocumentNode): string[] {
  const own =
    node.type === "image" && node.attrs?.link
      ? [JSON.stringify([node.attrs.link, node.attrs.linkTitle ?? null])]
      : [];
  return [...own, ...(node.content ?? []).flatMap(pictureLinks)];
}

function readBack(
  read: DocumentNode,
  writer: "server" | "editor",
  back: (DocumentNode | null | undefined)[]
): string[] {
  if (!back.every((document) => same(read, document, words))) return [`${writer}'s text`];
  if (!back.every((document) => same(read, document, stored))) return [`${writer}'s spacing`];
  return [];
}

function readBackFromEditor(read: DocumentNode, { text, stored, editor }: Written): string[] {
  if (text === null) return ["no text from the editor"];
  if (!stored) return ["refused for the editor's text"];
  return readBack(read, "editor", [stored, editor?.pm]);
}

export function judge(side: Side): string[] {
  const kinds: string[] = [];
  const read = side.editor?.pm;
  if (side.stored) {
    if (!read || !same(read, side.stored, exact)) kinds.push("reading");
    if (read) {
      const kept = pictureLinks(side.stored);
      if (pictureLinks(read).some((link, index) => kept[index] !== link)) {
        kinds.push("picture's link");
      }
      const held = (side.doc && side.textStored) ?? read;
      kinds.push(...readBack(held, "server", [side.textStored, side.textEditor?.pm]));
      if (side.written) kinds.push(...readBackFromEditor(held, side.written));
      if (side.version && !same(read, side.version, exact)) kinds.push("version");
    }
    if (side.display && side.shown?.pm && !same(side.shown.pm, side.display, exact)) {
      kinds.push("display");
    }
  }
  if (side.refusesOwnText) kinds.push("refused for the server's own text");
  if (side.editorRefused) kinds.push("server's schema");
  for (const step of side.panics) kinds.push(`panic in ${step}`);
  return kinds;
}

export function verdicts(head: Side, base?: Side): Verdict[] {
  const before = base?.editor ? judge(base) : undefined;
  const found = judge(head).map((kind): Verdict => {
    if (!before) return { state: "FOUND", kind };
    return { state: before.includes(kind) ? "HELD" : "NEW", kind };
  });
  if (base?.stored && !head.stored) found.push({ state: "NEW", kind: "refused" });
  return found;
}

function counted(count: number): string {
  return count === 1 ? "1 text" : `${count} texts`;
}

function printed({ md, doc }: Side): string {
  return JSON.stringify(doc ?? md);
}

function shorter(a: Side, b: Side): boolean {
  const [one, other] = [printed(a), printed(b)];
  return one.length === other.length ? one < other : one.length < other.length;
}

export function summarize(
  pairs: Iterable<Pair>,
  options: { failOnFound: boolean; found?: (verdict: Verdict, pair: Pair) => void }
) {
  const groups = new Map<string, { count: number; shortest: Side }>();
  const changes = { reads: 0, writes: 0, rewrites: 0 };
  let texts = 0;
  let storedTexts = 0;
  let failed = false;
  for (const pair of pairs) {
    const { head, base } = pair;
    texts++;
    if (head.stored) storedTexts++;
    for (const verdict of verdicts(head, base)) {
      const { state, kind } = verdict;
      options.found?.(verdict, pair);
      if (state === "NEW" || (state === "FOUND" && (base || options.failOnFound))) failed = true;
      const name = `${state} ${kind}`;
      const group = groups.get(name);
      if (!group) {
        groups.set(name, { count: 1, shortest: head });
        continue;
      }
      group.count++;
      if (shorter(head, group.shortest)) group.shortest = head;
    }
    if (!base?.stored || judge(base.editor ? base : head).length > 0) continue;
    if (!same(base.stored, head.stored, exact)) changes.reads++;
    if (base.text !== head.text) {
      changes.writes++;
      if (base.text === base.md) changes.rewrites++;
    }
  }
  const report = [`judged ${counted(texts)}, of which the server stores ${storedTexts}`];
  for (const [name, { count, shortest }] of [...groups].sort(([a], [b]) => (a < b ? -1 : 1))) {
    report.push(
      `${name}: ${counted(count)}, the shortest ${printed(shortest)} (${shortest.id})`
    );
  }
  report.push(
    `REPORTED the server reads otherwise than the base: ${counted(changes.reads)}`,
    `REPORTED the server writes otherwise than the base: ${counted(changes.writes)}`,
    `REPORTED the server no longer writes the text as it was sent: ${counted(changes.rewrites)}`
  );
  return { lines: report, failed: failed || texts === 0 };
}

interface Text {
  id: string;
  md: string;
  doc?: DocumentNode;
}

interface ServerLine {
  id: string;
  write?: string;
  refuses_own_text?: boolean;
  engine_refused?: boolean;
  stored?: DocumentNode;
  render: string | null;
  render_stored?: DocumentNode;
  display?: DocumentNode;
  display_version?: DocumentNode;
  panics?: string[];
}

function* records<T extends { id: string }>(path: string): Generator<T> {
  for (const line of lines(path)) if (line.trim() !== "") yield JSON.parse(line) as T;
}

function following<T extends { id: string }>(path: string): (id: string) => T {
  const rows = records<T>(path);
  return (id) => {
    const { done, value } = rows.next();
    if (done || value.id !== id) throw new Error(`${path} does not follow the texts at ${id}`);
    return value;
  };
}

function serverOf(directory: string): (text: Text) => Side {
  const server = following<ServerLine>(join(directory, "server.jsonl"));
  return ({ id, md, doc }) => {
    const said = server(id);
    return {
      id,
      md,
      doc,
      editor: null,
      shown: null,
      stored: said.stored ?? null,
      refusal: said.write ?? "",
      refusesOwnText: said.refuses_own_text ?? false,
      editorRefused: said.engine_refused ?? false,
      text: said.render,
      textStored: said.render_stored ?? null,
      textEditor: null,
      written: null,
      display: said.display ?? null,
      version: said.display_version ?? null,
      panics: said.panics ?? [],
    };
  };
}

interface WrittenLine {
  id: string;
  text: string | null;
}

function isReadAgain({ text }: WrittenLine, { stored, text: serverText }: Side): boolean {
  return stored !== null && text !== null && text !== serverText;
}

function* writtenTexts(directory: string): Generator<Text> {
  const server = serverOf(directory);
  for (const line of records<WrittenLine>(join(directory, "written.jsonl"))) {
    if (isReadAgain(line, server({ id: line.id, md: "" }))) yield { id: line.id, md: line.text ?? "" };
  }
}

function writtenOf(directory: string): (side: Side) => Written {
  const wrote = following<WrittenLine>(join(directory, "written.jsonl"));
  const again = join(directory, "written");
  const server = following<ServerLine>(join(again, "server.jsonl"));
  const editor = following<{ id: string; md: Reading }>(join(again, "editor.jsonl"));
  return (side) => {
    const line = wrote(side.id);
    if (!isReadAgain(line, side)) {
      return { text: line.text, stored: side.textStored, editor: side.textEditor };
    }
    return { text: line.text, stored: server(side.id).stored ?? null, editor: editor(side.id).md };
  };
}

function bothOf(directory: string): (text: Text) => Side {
  const server = serverOf(directory);
  const editor = following<{ id: string; md: Reading }>(join(directory, "editor.jsonl"));
  const shown = following<{ id: string; md_readonly: Reading }>(join(directory, "shown.jsonl"));
  const back = following<{ id: string; render: Reading | null }>(join(directory, "back.jsonl"));
  const written = writtenOf(directory);
  return (text) => {
    const side = {
      ...server(text),
      editor: editor(text.id).md,
      shown: shown(text.id).md_readonly,
      textEditor: back(text.id).render,
    };
    return { ...side, written: written(side) };
  };
}

function* pairsIn(directory: string, withBase: boolean): Generator<Pair> {
  const head = bothOf(join(directory, "head"));
  const base = withBase ? serverOf(join(directory, "base")) : undefined;
  const again = join(directory, "base-read");
  const readAgain = withBase && existsSync(join(again, "editor.jsonl"));
  const wanted = readAgain ? records<Text>(join(again, "corpus.jsonl")) : undefined;
  const baseAgain = readAgain ? bothOf(again) : undefined;
  let next = wanted?.next().value;
  for (const text of records<Text>(join(directory, "corpus.jsonl"))) {
    const pair: Pair = { head: head(text), base: base?.(text) };
    if (baseAgain && next?.id === text.id && next.md === text.md) {
      pair.base = baseAgain(text);
      next = wanted?.next().value;
    }
    yield pair;
  }
}

if (import.meta.main) {
  const usage =
    "usage: bun judge.ts [--no-base [--fail-on-main] | --faults | --written] <directory of differential.sh>";
  const { positionals, values } = parseScriptArgs(usage, {
    options: {
      "no-base": { type: "boolean", default: false },
      "fail-on-main": { type: "boolean", default: false },
      faults: { type: "boolean", default: false },
      written: { type: "boolean", default: false },
    },
    allowPositionals: true,
  });
  const [directory, ...more] = positionals;
  if (!directory || more.length > 0) {
    console.error(usage);
    process.exit(2);
  }
  if (values.written) {
    for (const text of writtenTexts(directory)) console.log(JSON.stringify(text));
  } else if (values.faults) {
    for (const { head } of pairsIn(directory, false)) {
      const { id, md, doc } = head;
      if (judge(head).length > 0) console.log(JSON.stringify({ id, md, doc }));
    }
  } else {
    const report = openSync(join(directory, "report.jsonl"), "w");
    const { lines: summary, failed } = summarize(pairsIn(directory, !values["no-base"]), {
      failOnFound: values["fail-on-main"],
      found: (verdict, pair) => writeSync(report, `${JSON.stringify({ ...verdict, ...pair })}\n`),
    });
    closeSync(report);
    console.log(summary.join("\n"));
    process.exitCode = failed ? 1 : 0;
  }
}
