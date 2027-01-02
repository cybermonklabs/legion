import { closeSync, existsSync, openSync } from "node:fs";
import { join } from "node:path";
import { parseScriptArgs } from "./args.ts";
import { lines, writeRow } from "./lines.ts";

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
  page?: string | null;
  refusal: string;
  stored: DocumentNode | null;
  editor: Reading | null;
}

export interface Side {
  id: string;
  md: string;
  doc?: DocumentNode;
  editor: Reading | null;
  shown: Reading | null;
  parsed: DocumentNode | null;
  parseRefusal: string;
  stored: DocumentNode | null;
  refusal: string;
  refusesOwnText: boolean;
  editorRefused: boolean;
  text: string | null;
  textRefusal: string;
  textStored: DocumentNode | null;
  textEditor: Reading | null;
  written: Written | null;
  display: DocumentNode | null;
  version: DocumentNode | null;
  panics: string[];
  unprinted: string[];
}

export interface Pair {
  head: Side;
  base?: Side;
}

export interface Verdict {
  state: "NEW" | "HELD" | "FOUND";
  kind: string;
  before?: string;
}

function marksComment({ type }: Mark): boolean {
  return type.startsWith("proof") || type === "dispatchAsk";
}

function sorted(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(sorted);
  if (value === null || typeof value !== "object") return value;
  const entries = Object.entries(value).filter(([, held]) => held !== null && held !== undefined);
  entries.sort(([a], [b]) => (a < b ? -1 : 1));
  return Object.fromEntries(entries.map(([name, held]) => [name, sorted(held)]));
}

function canonical(node: DocumentNode, source: string, spacing: boolean): object {
  const { blockId, ...attrs } = node.attrs ?? {};
  if (typeof blockId === "string" && source.includes(blockId)) attrs.blockId = blockId;
  if (!spacing) delete attrs.spread;
  const marks = (node.marks ?? []).map((mark) => JSON.stringify(sorted(mark))).sort();
  return {
    type: node.type,
    text: node.text,
    attrs: sorted(attrs),
    marks,
    content: (node.content ?? []).map((child) => canonical(child, source, spacing)),
  };
}

function same(a: DocumentNode, b: DocumentNode, source: string, spacing = true): boolean {
  const [one, other] = [a, b].map((node) => JSON.stringify(canonical(node, source, spacing)));
  return one === other;
}

function breaksAtEnd({ content = [] }: DocumentNode): number {
  const breaks = [...content].reverse().findIndex(({ type }) => type !== "hardbreak");
  return breaks < 0 ? content.length : breaks;
}

function mayBeMissing(parent: DocumentNode, index: number): boolean {
  const { content = [], attrs } = parent;
  const block = content[index];
  const empty = block.type === "paragraph" && breaksAtEnd(block) === (block.content ?? []).length;
  const holdsCheckbox = index === 0 && typeof attrs?.checked === "boolean";
  return empty && content.length > 1 && !holdsCheckbox;
}

function keepsAllButEmptyEnds(sent: DocumentNode, back: DocumentNode, source: string): boolean {
  if (same(sent, back, source, false)) return true;
  const { content = [], ...own } = sent;
  const { content: kept = [], ...ownBack } = back;
  if (!same(own, ownBack, source, false)) return false;
  if (sent.type === "paragraph" || sent.type === "heading") {
    const lost = breaksAtEnd(sent) - breaksAtEnd(back);
    return lost > 0 && same({ ...sent, content: content.slice(0, -lost) }, back, source);
  }
  let at = 0;
  for (const [index, block] of content.entries()) {
    if (at < kept.length && keepsAllButEmptyEnds(block, kept[at], source)) at++;
    else if (!mayBeMissing(sent, index)) return false;
  }
  return at === kept.length;
}

const delimiterRow = /^\|?\s*:?-+:?\s*(?:\|\s*:?-+:?\s*)+\|?$/;

function cellsOf(row: string): number {
  const ends = [...row.matchAll(/\\[\\|]|\|/g)].filter(([found]) => found === "|");
  const outer = [0, row.length - 1].filter((at) => ends.some(({ index }) => index === at));
  return Math.max(1, ends.length + 1 - new Set(outer).size);
}

class ShortRows {
  readonly #left = new Map<string, number>();

  constructor(text: string) {
    let columns = 0;
    for (const line of text.split(/\r\n?|\n/)) {
      const row = line.replace(/^[\s>]+/, "").trimEnd();
      if (row === "") columns = 0;
      else if (columns === 0 && delimiterRow.test(row)) columns = cellsOf(row);
      else if (columns > 0) this.#add(columns, cellsOf(row), 1);
    }
  }

  #add(columns: number, cells: number, count: number): number {
    const key = `${columns}:${cells}`;
    const left = (this.#left.get(key) ?? 0) + count;
    this.#left.set(key, left);
    return left;
  }

  take(columns: number, cells: number): boolean {
    return this.#add(columns, cells, -1) >= 0;
  }
}

function rowsFilled(node: DocumentNode, short: ShortRows): DocumentNode {
  const content = node.content?.map((child) => rowsFilled(child, short));
  if (node.type !== "table" || !content) return { ...node, content };
  const header = content[0]?.content ?? [];
  const rows = content.map((row, index) => {
    const cells = row.content ?? [];
    if (index === 0 || cells.length === 0 || cells.length >= header.length) return row;
    if (!short.take(header.length, cells.length)) return row;
    const added = header.slice(cells.length).map(
      (above): DocumentNode => ({
        type: "table_cell",
        attrs: { alignment: above.attrs?.alignment, colspan: 1, colwidth: null, rowspan: 1 },
        content: [{ type: "paragraph" }],
      })
    );
    return { ...row, content: [...cells, ...added] };
  });
  return { ...node, content: rows };
}

function withoutComments(node: DocumentNode): DocumentNode {
  const content: DocumentNode[] = [];
  for (const child of (node.content ?? []).map(withoutComments)) {
    const last = content.at(-1);
    if (
      last?.text !== undefined &&
      child.text !== undefined &&
      JSON.stringify(sorted(last.marks)) === JSON.stringify(sorted(child.marks))
    ) {
      content[content.length - 1] = { ...last, text: last.text + child.text };
    } else content.push(child);
  }
  return { ...node, marks: (node.marks ?? []).filter((mark) => !marksComment(mark)), content };
}

function pictureLinks(node: DocumentNode): string[] {
  const own =
    node.type === "image" && node.attrs?.link
      ? [JSON.stringify([node.attrs.link, node.attrs.linkTitle ?? null])]
      : [];
  return [...own, ...(node.content ?? []).flatMap(pictureLinks)];
}

function answered(reading: Reading | null): boolean {
  return Boolean(reading?.pm || reading?.err);
}

function readingOf(reading: Reading | null, source: string): DocumentNode | undefined {
  return reading?.pm && rowsFilled(reading.pm, new ShortRows(source));
}

const missing = {
  server: "no answer from the server",
  parse: "no answer from Parse",
  editor: "no answer from the editor",
  version: "no answer from the server's version read",
  display: "no answer from the server's display read",
  writer: "no answer from the server's writer",
  editorOnText: "no answer from the editor on the server's text",
  serverOnEditorText: "no answer on the editor's text",
  editorOnOwnText: "no answer from the editor on its own text",
  base: "no answer from the base's server",
};
const missingAnswers = new Set(Object.values(missing));
const refusedByParse = "refused by Parse";
const refusesDefinitions = /unsupported markdown block LinkReferenceDefinition$/;

function sourceOf(side: Side): string {
  return side.doc ? JSON.stringify(side.doc) : side.md;
}

function documentToWrite(side: Side, other?: Side): DocumentNode | null {
  const source = sourceOf(side);
  const read = readingOf(side.editor, source) ?? side.stored;
  if (!side.doc || !read) return read;
  const sent = withoutComments(read);
  const own = resultsOf(side);
  const others = other ? resultsOf(other) : [];
  return (
    [...own, ...others].find((back) => same(sent, back, source)) ??
    [...own, ...others].find((back) => keepsAllButEmptyEnds(sent, back, source)) ??
    closestResult(sent, [...others, ...own])
  );
}

function resultsOf(side: Side): DocumentNode[] {
  return [side.textStored, side.written?.stored]
    .filter((back) => back != null)
    .map(withoutComments);
}

function closestResult(sent: DocumentNode, results: DocumentNode[]): DocumentNode {
  const before = wordsAndItems(sent);
  let closest = sent;
  let least = Number.POSITIVE_INFINITY;
  for (const back of results) {
    const after = wordsAndItems(back);
    if (after.words !== before.words) continue;
    const changed = before.places.filter((place, index) => place !== after.places[index]).length;
    if (changed < least) [closest, least] = [back, changed];
  }
  return closest;
}

function wordsAndItems(document: DocumentNode): { words: string; places: string[] } {
  const places: string[] = [];
  let words = "";
  let lists = 0;
  const checkboxes: unknown[] = [];
  let space = "";
  const walk = ({ type, attrs, text, marks, content }: DocumentNode, parents: string) => {
    const shown = type === "footnote_reference" ? `[^${attrs?.label}]` : text;
    const around = `${parents} ${(marks ?? []).map((mark) => mark.type).sort()}`;
    for (const letter of shown ?? "") {
      if (/\s/.test(letter)) {
        space += `${letter}${around}`;
        continue;
      }
      words += letter;
      places.push(`${space} ${around}`);
      space = "";
    }
    if (type === "hardbreak") space += type;
    if (type === "bullet_list" || type === "ordered_list") lists++;
    if (type === "list_item") checkboxes.push(attrs?.checked ?? null);
    for (const child of content ?? []) walk(child, `${parents}/${type}`);
  };
  walk(document, "");
  return { words: JSON.stringify([lists, checkboxes, words]), places: [...places, space] };
}

export function judge(side: Side, other?: Side): string[] {
  const source = sourceOf(side);
  const kinds = side.doc ? [] : judgeReadings(side, readingOf(side.editor, source));
  if (side.stored) kinds.push(...judgeTexts(side, side.stored, source, other));
  if (side.stored && side.parseRefusal && !refusesDefinitions.test(side.parseRefusal)) {
    kinds.push(refusedByParse);
  }
  if (side.refusesOwnText) kinds.push("refused for the server's own text");
  if (side.editorRefused) kinds.push("server's schema");
  for (const step of side.panics) kinds.push(`panic in ${step}`);
  for (const document of side.unprinted) kinds.push(`unprinted ${document.split(":", 1)[0]}`);
  return kinds;
}

function judgeReadings(side: Side, read: DocumentNode | undefined): string[] {
  const kinds: string[] = [];
  if (!side.stored && !side.refusal) kinds.push(missing.server);
  if (!side.parsed && !side.parseRefusal) kinds.push(missing.parse);
  if (!answered(side.editor) || !answered(side.shown)) kinds.push(missing.editor);
  if (read) {
    const kept = side.stored ? pictureLinks(side.stored) : [];
    if (pictureLinks(read).some((link, index) => kept[index] !== link)) {
      kinds.push("picture's link");
    }
    if (side.parsed && !same(read, side.parsed, side.md)) kinds.push("Parse's reading");
  } else if (side.stored || side.parsed) kinds.push("no reading from the editor");
  if (!side.stored) return kinds;
  if (read && !same(read, side.stored, side.md)) kinds.push("reading");
  if (!side.version) kinds.push(missing.version);
  else if (read && !same(read, side.version, side.md)) kinds.push("version");
  const shown = readingOf(side.shown, side.md);
  if (!side.display) kinds.push(missing.display);
  if (!shown) kinds.push("no display from the editor");
  if (side.display && shown && !same(shown, side.display, side.md)) kinds.push("display");
  return kinds;
}

interface Result {
  writer: "server" | "editor";
  sent: DocumentNode;
  back: (DocumentNode | null | undefined)[];
}

function judgeTexts(side: Side, stored: DocumentNode, source: string, other?: Side): string[] {
  const kinds: string[] = [];
  const results: Result[] = [];
  const held = documentToWrite(side, other) ?? stored;
  if (!side.textStored && !side.textRefusal) kinds.push(missing.writer);
  if (side.text === null) kinds.push("no text from the server");
  else {
    if (!answered(side.textEditor)) kinds.push(missing.editorOnText);
    results.push({
      writer: "server",
      sent: withoutComments(side.editorRefused ? stored : held),
      back: [side.textStored, readingOf(side.textEditor, side.text)],
    });
  }
  if (!side.written) return [...kinds, ...judgeResults(results, 1, source)];
  const { text, page, refusal, stored: writtenStored, editor } = side.written;
  if (page !== undefined && page !== text) kinds.push("page's own text");
  if (!writtenStored && !refusal) kinds.push(missing.serverOnEditorText);
  if (text !== null && !answered(editor)) kinds.push(missing.editorOnOwnText);
  if (text === null) kinds.push("no text from the editor");
  else if (!writtenStored) kinds.push("refused for the editor's text");
  else {
    results.push({
      writer: "editor",
      sent: withoutComments(held),
      back: [writtenStored, readingOf(editor, text)],
    });
  }
  return [...kinds, ...judgeResults(results, 2, source)];
}

function judgeResults(results: Result[], writers: number, source: string): string[] {
  const allowed = results.filter(({ sent, back }) =>
    back.every((document) => document && keepsAllButEmptyEnds(sent, document, source))
  );
  const [first] = allowed.flatMap(({ back }) => back);
  const alike =
    allowed.length === 2 &&
    allowed.every(({ back }) =>
      back.every((document) => first && document && same(first, document, source))
    );
  return results.flatMap((result) => {
    const { writer, sent, back } = result;
    const keeps = (spacing: boolean) =>
      back.every((document) => document && same(sent, document, source, spacing));
    if (keeps(true)) return [];
    if (!allowed.includes(result)) return [`${writer}'s text`];
    if (alike || allowed.length < writers) return [];
    return [keeps(false) ? `${writer}'s spacing` : `${writer}'s text`];
  });
}

function serverAnswered(side: Side): boolean {
  const { doc, stored, refusal, parsed, parseRefusal, unprinted } = side;
  const answers = (stored || refusal) && (doc || parsed || parseRefusal);
  return Boolean(answers && unprinted.length === 0);
}

const answersOnReading: readonly (readonly string[])[] = [
  ["reading", "no reading from the editor"],
  ["display", "no display from the editor"],
  ["Parse's reading", refusedByParse],
];
const answersOnWriting: readonly (readonly string[])[] = [
  ["server's text", "no text from the server"],
  ["editor's text", "no text from the editor", "refused for the editor's text"],
];
const readBack: readonly ((side: Side) => (DocumentNode | null | undefined)[])[] = [
  (side) => [side.textStored, side.textEditor?.pm],
  (side) => [side.written?.stored, side.written?.editor?.pm],
];

function writesAsBefore(writer: number, head: Side, base: Side): boolean {
  const [now, then] = [head, base].map(readBack[writer]);
  return now.every((back, index) => {
    const was = then[index];
    return back && was && same(back, was, head.md);
  });
}

function faultBefore(
  kind: string,
  before: readonly string[],
  head: Side,
  base: Side
): string | undefined {
  if (before.includes(kind) || (kind === refusedByParse && base.parseRefusal)) return kind;
  const question = kind.replace("spacing", "text");
  const others = (answers: typeof answersOnReading) =>
    answers.find((kinds) => kinds.includes(question));
  const writing = others(answersOnWriting);
  const kinds = writing ?? others(answersOnReading) ?? [];
  const was = before.find((other) => kinds.includes(other));
  if (was || !writing) return was;
  const writer = answersOnWriting.indexOf(writing);
  const wrongBeside = before.find((other) => answersOnWriting[1 - writer].includes(other));
  const [sent, sentBefore] = [documentToWrite(head, base), documentToWrite(base, head)];
  const sameSent = sent && sentBefore && same(sent, sentBefore, head.md);
  if (wrongBeside && sameSent && writesAsBefore(writer, head, base)) return wrongBeside;
  if (!before.includes("reading")) return undefined;
  return sameSent ? undefined : "reading";
}

export function verdicts(head: Side, base?: Side): Verdict[] {
  const faults = judge(head, base);
  const before = base?.editor && faults.length > 0 ? judge(base, head) : [];
  const found = faults.map((kind): Verdict => {
    if (!base?.editor || missingAnswers.has(kind)) return { state: "FOUND", kind };
    const was = faultBefore(kind, before, head, base);
    if (!was) return { state: "NEW", kind };
    return was === kind ? { state: "HELD", kind } : { state: "HELD", kind, before: was };
  });
  if (base?.stored && !head.stored && head.refusal) found.push({ state: "NEW", kind: "refused" });
  if (base?.parsed && head.parseRefusal && !found.some(({ kind }) => kind === refusedByParse)) {
    found.push({ state: "NEW", kind: refusedByParse });
  }
  if (base && !serverAnswered(base)) found.push({ state: "FOUND", kind: missing.base });
  return found;
}

function readByAll({
  stored,
  parsed,
  editor,
  shown,
  display,
  version,
  textStored,
  textEditor,
}: Side) {
  const readings = [editor?.pm, shown?.pm, textEditor?.pm];
  return [stored, parsed, display, version, textStored, ...readings].every(Boolean);
}

const reasons: Record<string, (side: Side) => string | undefined> = {
  refused: (side) => side.refusal,
  [refusedByParse]: (side) => side.parseRefusal,
  "no reading from the editor": (side) => side.editor?.err,
  "no display from the editor": (side) => side.shown?.err,
  "no text from the server": (side) => side.textRefusal,
  "no text from the editor": (side) => side.written?.refusal,
  "refused for the editor's text": (side) => side.written?.refusal,
};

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

interface Group {
  kind: string;
  count: number;
  shortest: Side;
}

function addText(groups: Map<string, Group>, name: string, kind: string, text: Side): void {
  const group = groups.get(name);
  if (!group) {
    groups.set(name, { kind, count: 1, shortest: text });
    return;
  }
  group.count++;
  if (shorter(text, group.shortest)) group.shortest = text;
}

function groupLine(name: string, group?: Group): string {
  if (!group) return `${name}: ${counted(0)}`;
  const { count, shortest } = group;
  return `${name}: ${counted(count)}, the shortest ${printed(shortest)} (${shortest.id})`;
}

const reported = {
  reads: "REPORTED the server reads otherwise than the base",
  writes: "REPORTED the server writes otherwise than the base",
  rewrites: "REPORTED the server no longer writes the text as it was sent",
};

export function summarize(
  pairs: Iterable<Pair>,
  options: { failOnFound: boolean; found?: (verdict: Verdict, pair: Pair) => void }
) {
  const groups = new Map<string, Group>();
  const changes = new Map<string, Group>();
  let texts = 0;
  let storedTexts = 0;
  let readTexts = 0;
  let failed = false;
  for (const pair of pairs) {
    const { head, base } = pair;
    texts++;
    if (head.stored) storedTexts++;
    if (readByAll(head)) readTexts++;
    for (const verdict of verdicts(head, base)) {
      const { state, kind, before } = verdict;
      options.found?.(verdict, pair);
      if (state === "NEW" || missingAnswers.has(kind)) failed = true;
      if (state === "FOUND" && (base || options.failOnFound)) failed = true;
      const name = `${state} ${kind}${before ? `, which was: ${before}` : ""}`;
      addText(groups, name, kind, head);
    }
    if (!base?.stored || judge(base.editor ? base : head).length > 0) continue;
    const changed = (name: string) => addText(changes, name, name, head);
    if (!head.stored || !same(base.stored, head.stored, head.md)) changed(reported.reads);
    if (base.text !== head.text) {
      changed(reported.writes);
      if (base.text === base.md) changed(reported.rewrites);
    }
  }
  const report = [`judged ${counted(texts)}, of which the server stores ${storedTexts}`];
  if (readTexts === 0) report.push("FAILED: no text has a document from each reader");
  for (const [name, group] of [...groups].sort(([a], [b]) => (a < b ? -1 : 1))) {
    report.push(groupLine(name, group));
    const reason = reasons[group.kind]?.(group.shortest);
    if (reason) report.push(`  because: ${reason}`);
  }
  report.push(...Object.values(reported).map((name) => groupLine(name, changes.get(name))));
  return { lines: report, failed: failed || readTexts === 0 };
}

interface Text {
  id: string;
  md: string;
  doc?: DocumentNode;
}

interface ServerLine {
  id: string;
  parse?: string;
  parsed?: DocumentNode;
  write?: string;
  refuses_own_text?: boolean;
  engine_refused?: boolean;
  stored?: DocumentNode;
  render: string | null;
  render_err?: string;
  render_write?: string;
  render_stored?: DocumentNode;
  display?: DocumentNode;
  display_version?: DocumentNode;
  panics?: string[];
  unprinted?: string[];
}

function* records<T extends { id: string }>(path: string): Generator<T> {
  for (const line of lines(path)) if (line.trim() !== "") yield JSON.parse(line) as T;
}

class Answers {
  readonly #ends: (() => void)[] = [];
  readonly #directory: string;

  constructor(directory: string) {
    this.#directory = directory;
  }

  in<T extends { id: string }>(file: string): (id: string) => T {
    const path = join(this.#directory, file);
    const rows = records<T>(path);
    this.#ends.push(() => {
      if (!rows.next().done) throw new Error(`${path} goes on after the last text`);
    });
    return (id) => {
      const { done, value } = rows.next();
      if (done || value.id !== id) throw new Error(`${path} does not follow the texts at ${id}`);
      return value;
    };
  }

  end() {
    for (const end of this.#ends) end();
  }
}

function serverOf(answers: Answers, side: string): (text: Text) => Side {
  const server = answers.in<ServerLine>(`${side}/server.jsonl`);
  return ({ id, md, doc }) => {
    const said = server(id);
    return {
      id,
      md,
      doc,
      editor: null,
      shown: null,
      parsed: said.parsed ?? null,
      parseRefusal: said.parse ?? "",
      stored: said.stored ?? null,
      refusal: said.write ?? "",
      refusesOwnText: said.refuses_own_text ?? false,
      editorRefused: said.engine_refused ?? false,
      text: said.render,
      textRefusal: said.render_err ?? said.render_write ?? "",
      textStored: said.render_stored ?? null,
      textEditor: null,
      written: null,
      display: said.display ?? null,
      version: said.display_version ?? null,
      panics: said.panics ?? [],
      unprinted: said.unprinted ?? [],
    };
  };
}

interface WrittenLine {
  id: string;
  text: string | null;
  page?: string | null;
  err?: string;
}

function isReadAgain({ text }: WrittenLine, { stored, text: serverText }: Side): boolean {
  return stored !== null && text !== null && text !== serverText;
}

function* writtenTexts(directory: string): Generator<Text> {
  const answers = new Answers(directory);
  const server = serverOf(answers, ".");
  for (const line of records<WrittenLine>(join(directory, "written.jsonl"))) {
    const { id, text } = line;
    if (isReadAgain(line, server({ id, md: "" }))) yield { id, md: text ?? "" };
  }
  answers.end();
}

function writtenOf(answers: Answers, side: string): (read: Side) => Written {
  const wrote = answers.in<WrittenLine>(`${side}/written.jsonl`);
  const server = answers.in<ServerLine>(`${side}/written/server.jsonl`);
  const editor = answers.in<{ id: string; md: Reading | null }>(`${side}/written/editor.jsonl`);
  return (read) => {
    const line = wrote(read.id);
    if (!isReadAgain(line, read)) {
      return {
        text: line.text,
        page: line.page,
        refusal: line.err ?? read.textRefusal,
        stored: read.textStored,
        editor: read.textEditor,
      };
    }
    const said = server(read.id);
    return {
      text: line.text,
      page: line.page,
      refusal: said.write ?? "",
      stored: said.stored ?? null,
      editor: editor(read.id).md,
    };
  };
}

function bothOf(answers: Answers, side: string): (text: Text) => Side {
  const server = serverOf(answers, side);
  const editor = answers.in<{ id: string; md: Reading | null }>(`${side}/editor.jsonl`);
  const shown = answers.in<{ id: string; md_readonly: Reading | null }>(`${side}/shown.jsonl`);
  const back = answers.in<{ id: string; render: Reading | null }>(`${side}/back.jsonl`);
  const written = writtenOf(answers, side);
  return (text) => {
    const read = {
      ...server(text),
      editor: editor(text.id).md,
      shown: shown(text.id).md_readonly,
      textEditor: back(text.id).render,
    };
    return { ...read, written: written(read) };
  };
}

function* pairsIn(directory: string, withBase: boolean): Generator<Pair> {
  const answers = new Answers(directory);
  const head = bothOf(answers, "head");
  const base = withBase ? serverOf(answers, "base") : undefined;
  const readAgain = withBase && existsSync(join(directory, "base-read", "editor.jsonl"));
  const wanted = readAgain
    ? records<Text>(join(directory, "base-read", "corpus.jsonl"))
    : undefined;
  const baseAgain = readAgain ? bothOf(answers, "base-read") : undefined;
  let next = wanted?.next().value;
  for (const text of records<Text>(join(directory, "corpus.jsonl"))) {
    const pair: Pair = { head: head(text), base: base?.(text) };
    if (baseAgain && next?.id === text.id && next.md === text.md) {
      pair.base = baseAgain(text);
      next = wanted?.next().value;
    }
    yield pair;
  }
  if (next) throw new Error(`the base's second reading does not follow the texts at ${next.id}`);
  answers.end();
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
      if (doc || judge(head).length > 0) console.log(JSON.stringify({ id, md, doc }));
    }
  } else {
    const report = openSync(join(directory, "report.jsonl"), "w");
    const { lines: summary, failed } = summarize(pairsIn(directory, !values["no-base"]), {
      failOnFound: values["fail-on-main"],
      found: (verdict, pair) => writeRow(report, { ...verdict, ...pair }),
    });
    closeSync(report);
    console.log(summary.join("\n"));
    process.exitCode = failed ? 1 : 0;
  }
}
