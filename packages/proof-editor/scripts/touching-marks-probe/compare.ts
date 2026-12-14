#!/usr/bin/env bun
/**
 * Holds each writing to its tree's reading, per writer, reader and label, and exits 1 when the
 * head fails the check.
 *
 *   bun scripts/touching-marks-probe/compare.ts <out> <head-label> [<base-label>]
 *
 * Run it in packages/proof-editor.
 *
 * The expected reading is the tree the head's headless engine builds (js-<head-label>-*.json,
 * `built`): its paragraph's text, a hard break as a line feed, another inline node as <type>, and
 * each mark's type over each run of consecutive nodes that hold it, in UTF-16 code units. A
 * writing reads back where a reader's paragraph reads exactly so, text and every mark. Trees whose
 * text holds U+000B or U+0085 are counted apart, because the check lets a mark beside those
 * characters be lost.
 *
 * Prints, per writer and reader: the failing trees at each label (all, and without U+000B and
 * U+0085); the head's failures without U+000B and U+0085 by kind and by shape; how many of the
 * head's failures with U+000B or U+0085 the check excuses, and each it refuses, with its writing
 * and both readers' readings; and the head's failures outside the check's exceptions. Per writer,
 * it prints how many trees read back in both readers at each label, in all and per shape
 * (params.shape). Given a base label, it also prints the trees that fail at the head and pass at
 * the base (regressions) and the reverse (fixed); how many of the regressions that hold U+000B or
 * U+0085 keep their text, and each that changes it; and, per writer, the trees that read back in
 * both readers at the base and not at the head. Writes <out>/failures-<head-label>.json, the
 * head's failures without U+000B and U+0085 per writer and reader.
 *
 * The check fails when, at the head, a writing reads back wrong outside the exceptions, or when a
 * tree that reads back in both readers at the base reads back wrong in either reader at the head.
 * The exceptions:
 * - a tree whose text holds U+000B or U+0085, where each U+000B and U+0085 reads back as itself,
 *   no U+FFFD appears, and the only differences are marks whose delimiter run stands right beside
 *   a U+000B or U+0085: such a mark may be lost, with its delimiter characters read as text
 *   (looseMarksOnly says how this is checked);
 * - for the live and headless writers only, a reading whose only difference is a U+0020 that a
 *   mark covers at its start or end in the expected reading and leaves out in this one, where
 *   Milkdown's serializer puts it.
 */
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import {
  type Block,
  type DocNode,
  type ProbeTree,
  readJson,
  readWritings,
  WRITERS,
  type Writer,
  writingKey,
} from "./probe-files";

type Mark = [type: string, start: number, end: number];
interface Paragraph {
  readonly text: string;
  readonly marks: readonly Mark[];
}
/** A paragraph's reading, or why there is none: `none`, `err:<error>` or `blocks:<the document>`. */
type Reading = Paragraph | string;
type ReaderDoc = DocNode | { readonly err: string } | null;

const BLOCKS = new Map<Block, readonly string[]>([
  [null, []],
  ["list_item", ["bullet_list", "list_item"]],
  ["blockquote", ["blockquote"]],
]);

const [outArg, headArg, base, ...extra] = process.argv.slice(2);
if (outArg === undefined || headArg === undefined || extra.length > 0) {
  console.error(
    "usage: bun scripts/touching-marks-probe/compare.ts <out> <head-label> [<base-label>]"
  );
  process.exit(2);
}
const out: string = outArg;
const head: string = headArg;
const trees = readJson<ProbeTree[]>(join(out, "trees.json"));
const allmd = readJson<(string | null)[]>(join(out, "allmd.json"));
const index = readJson<{ readonly [key: string]: number }>(join(out, "allmd-index.json"));
const labels = [
  ...new Set(Object.keys(index).map((key) => key.slice(key.indexOf("-") + 1))),
].sort();
for (const label of [head, base]) {
  if (label !== undefined && !labels.includes(label)) {
    console.error(`${label} is no label of ${join(out, "allmd-index.json")}: ${labels.join(", ")}`);
    process.exit(2);
  }
}

function reading(doc: ReaderDoc | undefined, block: Block): Reading {
  if (doc === null || doc === undefined) return "none";
  if ("err" in doc) return `err:${doc.err}`;
  let node: DocNode = doc;
  for (const type of [...(BLOCKS.get(block) ?? []), "paragraph"]) {
    const content = node.content ?? [];
    const only = content[0];
    if (content.length !== 1 || only === undefined || only.type !== type) {
      return `blocks:${JSON.stringify(doc).slice(0, 300)}`;
    }
    node = only;
  }
  let text = "";
  const marks: Mark[] = [];
  for (const child of node.content ?? []) {
    let value = child.type === "hardbreak" ? "\n" : (child.text ?? "");
    if (child.type !== "text" && child.type !== "hardbreak") value = `<${child.type}>`;
    const start = text.length;
    const end = start + value.length;
    for (const mark of child.marks ?? []) {
      const open = marks.find((m) => m[0] === mark.type && m[2] === start);
      if (open !== undefined) open[2] = end;
      else marks.push([mark.type, start, end]);
    }
    text += value;
  }
  marks.sort((a, b) => a[1] - b[1] || (a[0] < b[0] ? -1 : a[0] > b[0] ? 1 : 0));
  return { text, marks };
}

function same(a: Reading, b: Reading): boolean {
  if (typeof a === "string" || typeof b === "string") return a === b;
  return (
    a.text === b.text &&
    a.marks.length === b.marks.length &&
    a.marks.every((m, i) => {
      const n = b.marks[i];
      return n !== undefined && m[0] === n[0] && m[1] === n[1] && m[2] === n[2];
    })
  );
}

/** Every text of the tree as gen-trees.ts wrote it, joined. */
function treeText(node: DocNode): string {
  return (node.text ?? "") + (node.content ?? []).map(treeText).join("");
}

/** Each reading a reader's file holds, by its place in allmd.json. */
function readings(file: string): Reading[] {
  const docs = readJson<ReaderDoc[]>(join(out, file));
  const result: Reading[] = new Array(docs.length).fill("none");
  for (const offset of Object.values(index)) {
    trees.forEach((tree, i) => {
      result[offset + i] = reading(docs[offset + i], tree.block);
    });
  }
  return result;
}

const built = readWritings(out, head);
if (built.length !== trees.length) {
  throw new Error(`${built.length} writings of ${head} for ${trees.length} trees`);
}
const expected: Paragraph[] = built.map((writings, i) => {
  const want = reading(writings.built, trees[i].block);
  if (typeof want === "string") throw new Error(`${head} built no paragraph of ${writings.name}`);
  return want;
});
const texts = trees.map((tree) => treeText(tree.doc));
const replaced = texts.map((text) => text.includes("\u0085") || text.includes("\u000b"));
const READERS = { engine: readings("engine-read.json"), go: readings("go-read.json") };
type Reader = keyof typeof READERS;

function md(writer: Writer, label: string, i: number): string | null {
  return allmd[index[writingKey(writer, label)] + i] ?? null;
}

function got(writer: Writer, label: string, reader: Reader, i: number): Reading {
  return READERS[reader][index[writingKey(writer, label)] + i] ?? "none";
}

function passes(writer: Writer, label: string, reader: Reader): boolean[] {
  return trees.map(
    (_, i) => md(writer, label, i) !== null && same(got(writer, label, reader, i), expected[i])
  );
}

/**
 * Why the head's writing fails: a reference right after a literal backslash, a surrogate half as
 * a reference (U+FFFD), a mark lost with its delimiters read as text, another text change, or
 * marks only.
 */
function kind(writer: Writer, reader: Reader, i: number): string {
  const markdown = md(writer, head, i) ?? "";
  const read = got(writer, head, reader, i);
  if (typeof read === "string") return "structure";
  if (/(?<!\\)\\&#/.test(markdown)) return "backslash-ref";
  if (/&#x?D[89AB][0-9A-F]{2};/i.test(markdown)) return "surrogate-ref";
  const want = expected[i].text;
  if (read.text === want) return "marks";
  const strip = (s: string) => s.replace(/[*~_]/g, "");
  return strip(read.text) === strip(want) ? "mark-lost-literal" : "text-other";
}

/**
 * Whether read differs from want only by U+0020 characters that a mark of want covers at its
 * start or end and read's mark of that type leaves out.
 */
function spaceMovedOut(read: Paragraph, want: Paragraph): boolean {
  if (read.text !== want.text) return false;
  const covered = (marks: readonly Mark[]) =>
    new Set(
      marks.flatMap(([type, start, end]) =>
        Array.from({ length: end - start }, (_, k) => `${type} ${start + k}`)
      )
    );
  const have = covered(read.marks);
  const need = covered(want.marks);
  for (const key of have) if (!need.has(key)) return false;
  for (const [type, start, end] of want.marks) {
    let s = start;
    let e = end;
    for (; s < e && !have.has(`${type} ${s}`); s++) if (want.text[s] !== " ") return false;
    for (; e > s && !have.has(`${type} ${e - 1}`); e--) if (want.text[e - 1] !== " ") return false;
    for (let k = s; k < e; k++) if (!have.has(`${type} ${k}`)) return false;
  }
  return true;
}

/** Whether ch is U+000B or U+0085, beside which a mark's delimiter run may fail to read. */
function loose(ch: string | undefined): boolean {
  return ch === "\u000b" || ch === "\u0085";
}

/** The delimiter characters of the run of each kind of mark that may be lost beside them. */
const RUN_CHARS: { readonly [type: string]: string } = {
  strong: "*_",
  emphasis: "*_",
  strike_through: "~",
};

/**
 * Whether read, the reading of a tree whose text holds U+000B or U+0085, differs from want only
 * by marks whose delimiter run stands right beside one of those characters: such a mark may be
 * lost, with its delimiter characters read as text. Every other character reads back as itself
 * (each U+000B and U+0085 among them), no U+FFFD appears, and every other mark keeps its type and
 * range.
 *
 * It tries each alignment of read's text with want's that inserts only `*`, `_` and `~`, and maps
 * read's marks through it, leaving the inserted characters out. The reading passes under an
 * alignment where:
 * - each mark of read is a mark of want, over the same characters, and no two are the same one;
 * - each mark of want that read lacks is a strong, emphasis or strikethrough mark whose start or
 *   end is beside a U+000B or U+0085 (the character before its start, its first, its last or the
 *   one after its end is one);
 * - each inserted character is a delimiter character of such a lost mark's kind, in a gap where
 *   one of that mark's delimiter runs stands: its start, its end, or the start or end of another
 *   mark inside it, where a writer closes and reopens it.
 * The search tries every alignment rather than the first that fits, because the tree's own text
 * can hold a `*`, `_` or `~` next to the ones that read as text.
 */
function looseMarksOnly(read: Paragraph, want: Paragraph): boolean {
  if (read.text.includes("\ufffd")) return false;
  const text = want.text;
  const besideLoose = (gap: number) => loose(text[gap - 1]) || loose(text[gap]);
  const key = ([type, start, end]: Mark) => `${type} ${start} ${end}`;
  const wanted = new Set(want.marks.map(key));
  const bounds = new Set(want.marks.flatMap(([, start, end]) => [start, end]));
  const mayBeLost = ([type, start, end]: Mark) =>
    RUN_CHARS[type] !== undefined && (besideLoose(start) || besideLoose(end));
  // The gaps where a run of a mark that may be lost stands: the only gaps worth an insertion.
  const runGaps = new Set(
    [...bounds].filter((gap) =>
      want.marks.some((mark) => mayBeLost(mark) && mark[1] <= gap && gap <= mark[2])
    )
  );
  // inserted[j]: whether read's character j is inserted rather than one of want's characters.
  const inserted: boolean[] = [];
  const fits = (): boolean => {
    // gap[j]: how many of want's characters read's first j characters hold.
    const gap = [0];
    for (const x of inserted) gap.push((gap[gap.length - 1] ?? 0) + (x ? 0 : 1));
    const kept = read.marks.map(([type, start, end]): Mark => [type, gap[start], gap[end]]);
    const keptKeys = new Set(kept.map(key));
    if (keptKeys.size !== kept.length || !kept.every((mark) => wanted.has(key(mark)))) {
      return false;
    }
    const lost = want.marks.filter((mark) => !keptKeys.has(key(mark)));
    return (
      lost.every(mayBeLost) &&
      inserted.every(
        (x, j) =>
          !x ||
          lost.some(
            ([type, start, end]) =>
              start <= gap[j] && gap[j] <= end && RUN_CHARS[type]?.includes(read.text[j])
          )
      )
    );
  };
  const walk = (i: number, j: number): boolean => {
    if (read.text.length - j < text.length - i) return false;
    if (j === read.text.length) return fits();
    if (read.text[j] === text[i]) {
      inserted.push(false);
      if (walk(i + 1, j + 1)) return true;
      inserted.pop();
    }
    if ("*_~".includes(read.text[j]) && runGaps.has(i)) {
      inserted.push(true);
      if (walk(i, j + 1)) return true;
      inserted.pop();
    }
    return false;
  };
  return walk(0, 0);
}

/** Whether the check allows the head's failing writing of tree i. */
function excused(writer: Writer, reader: Reader, i: number): boolean {
  const read = got(writer, head, reader, i);
  if (typeof read === "string") return false;
  if (replaced[i]) return looseMarksOnly(read, expected[i]);
  return writer !== "go" && spaceMovedOut(read, expected[i]);
}

/** A reading as one line: its text as ascii() prints it, then each mark as type[start,end). */
function show(read: Reading): string {
  if (typeof read === "string") return ascii(read);
  return [ascii(read.text), ...read.marks.map(([type, s, e]) => `${type}[${s},${e})`)].join(" ");
}

/**
 * Python's ascii() of a string or None: the string quoted, each character outside printable ASCII
 * escaped, so that a writing's invisible characters show.
 */
function ascii(s: string | null): string {
  if (s === null) return "None";
  const quote = s.includes("'") && !s.includes('"') ? '"' : "'";
  let body = "";
  for (const ch of s) {
    const code = ch.codePointAt(0) ?? 0;
    if (ch === quote || ch === "\\") body += `\\${ch}`;
    else if (ch === "\t") body += "\\t";
    else if (ch === "\n") body += "\\n";
    else if (ch === "\r") body += "\\r";
    else if (code >= 0x20 && code < 0x7f) body += ch;
    else if (code <= 0xff) body += `\\x${code.toString(16).padStart(2, "0")}`;
    else if (code <= 0xffff) body += `\\u${code.toString(16).padStart(4, "0")}`;
    else body += `\\U${code.toString(16).padStart(8, "0")}`;
  }
  return quote + body + quote;
}

/** A count of each name in first-seen order, printed as Python prints a dict. */
function counts(names: readonly string[]): string {
  const seen = new Map<string, number>();
  for (const name of names) seen.set(name, (seen.get(name) ?? 0) + 1);
  return `{${[...seen].map(([name, n]) => `${ascii(name)}: ${n}`).join(", ")}}`;
}

const range = trees.map((_, i) => i);
const name = (i: number) => trees[i].name;
// The trees of each shape (params.shape), in the order the shapes first appear.
const shapeTrees = new Map<string, number[]>();
for (const i of range) {
  const of = shapeTrees.get(trees[i].params.shape);
  if (of === undefined) shapeTrees.set(trees[i].params.shape, [i]);
  else of.push(i);
}
const failures: { [pair: string]: string[] } = {};
let outside = 0;
let lost = 0;
for (const writer of WRITERS) {
  const result = { engine: new Map<string, boolean[]>(), go: new Map<string, boolean[]>() };
  for (const reader of ["engine", "go"] as const) {
    for (const label of labels) result[reader].set(label, passes(writer, label, reader));
    const at = (label: string) => result[reader].get(label) ?? [];
    const line = labels.map((label) => {
      const fail = range.filter((i) => !at(label)[i]);
      return `${label}: ${fail.length} (${fail.filter((i) => !replaced[i]).length} without U+000B/U+0085)`;
    });
    console.log(`${writer.padEnd(8)} read by ${reader.padEnd(6)} ${line.join("; ")}`);
    const headFail = range.filter((i) => !at(head)[i] && !replaced[i]);
    const kinds = counts(headFail.map((i) => kind(writer, reader, i)));
    const shapes = counts(headFail.map((i) => name(i).split(" ")[0]));
    console.log(`    ${head} failures by kind ${kinds} by shape ${shapes}`);
    failures[`${writer}/${reader}`] = headFail.map(name);
    if (base !== undefined) {
      const regress = range.filter((i) => !at(head)[i] && at(base)[i]);
      const fixed = range.filter((i) => at(head)[i] && !at(base)[i]);
      const plain = regress.filter((i) => !replaced[i]);
      console.log(
        `    regressions against ${base}: ${regress.length} (${plain.length} without U+000B/U+0085), fixed: ${fixed.length}`
      );
      for (const i of plain.slice(0, 10)) {
        console.log(
          `      ${name(i)}: ${head} ${ascii(md(writer, head, i))} | ${base} ${ascii(md(writer, base, i))}`
        );
      }
      const held = regress.filter((i) => replaced[i]);
      const changed = held.filter((i) => {
        const read = got(writer, head, reader, i);
        return typeof read === "string" || read.text !== expected[i].text;
      });
      console.log(
        `    U+000B/U+0085 regressions against ${base}: ${held.length}, text kept in ${held.length - changed.length}`
      );
      for (const i of changed) {
        console.log(
          `      text changed in ${name(i)}: ${head} ${ascii(md(writer, head, i))} | ${base} ${ascii(md(writer, base, i))}`
        );
      }
    }
    const looseFail = range.filter((i) => !at(head)[i] && replaced[i]);
    const refused = looseFail.filter((i) => !excused(writer, reader, i));
    console.log(
      `    ${head} failures with U+000B/U+0085: ${looseFail.length}, excused: ${looseFail.length - refused.length}, refused: ${refused.length}`
    );
    for (const i of refused) {
      console.log(`      refused ${name(i)}: ${ascii(md(writer, head, i))}`);
      console.log(`        input  ${show(expected[i])}`);
      console.log(`        engine ${show(got(writer, head, "engine", i))}`);
      console.log(`        go     ${show(got(writer, head, "go", i))}`);
    }
    const wrong = range.filter((i) => !at(head)[i] && !excused(writer, reader, i));
    console.log(`    ${head} failures outside the exceptions: ${wrong.length}`);
    for (const i of wrong.filter((k) => !replaced[k]).slice(0, 10)) {
      console.log(`      ${name(i)}: ${ascii(md(writer, head, i))}`);
    }
    outside += wrong.length;
  }
  const both = (label: string, i: number) =>
    (result.engine.get(label)?.[i] ?? false) && (result.go.get(label)?.[i] ?? false);
  const exact = labels.map((label) => {
    const read = (of: readonly number[]) =>
      `${of.filter((i) => both(label, i)).length} of ${of.length}`;
    const byShape = [...shapeTrees].map(([shape, of]) => `${shape} ${read(of)}`);
    return `${label}: ${read(range)} (${byShape.join(", ")})`;
  });
  console.log(`${writer.padEnd(8)} trees that read back in both readers: ${exact.join("; ")}`);
  if (base !== undefined) {
    const worse = range.filter((i) => both(base, i) && !both(head, i));
    console.log(
      `${writer.padEnd(8)} reads back in both readers at ${base} and not at ${head}: ${worse.length}`
    );
    for (const i of worse.slice(0, 10)) {
      console.log(`      ${name(i)}: ${head} ${ascii(md(writer, head, i))}`);
    }
    lost += worse.length;
  }
}
writeFileSync(join(out, `failures-${head}.json`), JSON.stringify(failures, null, 1));
const verdict = [`${outside} writings read back wrong at ${head} outside the exceptions`];
if (base !== undefined) {
  verdict.push(`${lost} trees read back in both readers at ${base} and not at ${head}`);
}
const failed = outside > 0 || lost > 0;
console.log(`check ${failed ? "failed" : "passed"}: ${verdict.join("; ")}`);
process.exitCode = failed ? 1 : 0;
