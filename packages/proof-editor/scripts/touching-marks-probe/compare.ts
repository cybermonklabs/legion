#!/usr/bin/env bun
/**
 * Holds each writing to its tree's reading, per writer, reader and label, and exits 1 when the
 * head fails the check.
 *
 *   bun compare.ts <out> <head-label> [<base-label>]
 *
 * The expected reading is the tree the head's headless engine builds (js-<head-label>-*.json,
 * `built`): its paragraph's text, a hard break as a line feed, another inline node as <type>, and
 * each mark's type over each run of consecutive nodes that hold it, in UTF-16 code units. A
 * writing reads back where a reader's paragraph reads exactly so, text and every mark. Trees whose
 * text holds U+000B or U+0085 are counted apart, because the check lets their mark be lost.
 *
 * Prints, per writer and reader: the failing trees at each label (all, and without U+000B and
 * U+0085); the head's failures without U+000B and U+0085 by kind and by shape; and the head's
 * failures outside the check's exceptions. Given a base label, it also prints the trees that fail
 * at the head and pass at the base (regressions) and the reverse (fixed); how many of the
 * regressions that hold U+000B or U+0085 keep their text, and each that changes it; and, per
 * writer, the trees that read back in both readers at the base and not at the head. Writes
 * <out>/failures-<head-label>.json, the head's failures without U+000B and U+0085 per writer and
 * reader.
 *
 * The check fails when, at the head, a writing reads back wrong outside the exceptions, or when a
 * tree that reads back in both readers at the base reads back wrong in either reader at the head.
 * The exceptions:
 * - a tree that holds U+000B or U+0085 may lose its marks, so long as each U+000B and U+0085 of
 *   the tree is still in the reading's text and the text holds no U+FFFD;
 * - for the live and headless writers only, a reading whose only difference is a U+0020 that a
 *   mark covers at its start or end in the expected reading and leaves out in this one, where
 *   Milkdown's serializer puts it.
 */
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { type Block, type DocNode, type ProbeTree, readJson, readWritings } from "./probe-files";

type Mark = [type: string, start: number, end: number];
interface Paragraph {
  readonly text: string;
  readonly marks: readonly Mark[];
}
/** A paragraph's reading, or why there is none: `none`, `err:<error>` or `blocks:<the document>`. */
type Reading = Paragraph | string;
type ReaderDoc = DocNode | { readonly err: string } | null;

const WRITERS = ["go", "headless", "live"] as const;
const BLOCKS = new Map<Block, readonly string[]>([
  [null, []],
  ["list_item", ["bullet_list", "list_item"]],
  ["blockquote", ["blockquote"]],
]);

const [outArg, headArg, base, ...extra] = process.argv.slice(2);
if (outArg === undefined || headArg === undefined || extra.length > 0) {
  console.error("usage: bun compare.ts <out> <head-label> [<base-label>]");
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

function md(writer: string, label: string, i: number): string | null {
  return allmd[index[`${writer}-${label}`] + i] ?? null;
}

function got(writer: string, label: string, reader: Reader, i: number): Reading {
  return READERS[reader][index[`${writer}-${label}`] + i] ?? "none";
}

function passes(writer: string, label: string, reader: Reader): boolean[] {
  return trees.map(
    (_, i) => md(writer, label, i) !== null && same(got(writer, label, reader, i), expected[i])
  );
}

/**
 * Why the head's writing fails: a reference right after a literal backslash, a surrogate half as
 * a reference (U+FFFD), a mark lost with its delimiters read as text, another text change, or
 * marks only.
 */
function kind(writer: string, reader: Reader, i: number): string {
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

/** Whether the check allows the head's failing writing of tree i. */
function excused(writer: string, reader: Reader, i: number): boolean {
  const read = got(writer, head, reader, i);
  if (typeof read === "string") return false;
  if (replaced[i]) {
    const count = (text: string, ch: string) => text.split(ch).length - 1;
    return (
      !read.text.includes("\ufffd") &&
      ["\u000b", "\u0085"].every((ch) => count(read.text, ch) >= count(texts[i], ch))
    );
  }
  return writer !== "go" && spaceMovedOut(read, expected[i]);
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
    const wrong = range.filter((i) => !at(head)[i] && !excused(writer, reader, i));
    console.log(`    ${head} failures outside the exceptions: ${wrong.length}`);
    for (const i of wrong.slice(0, 10)) {
      console.log(`      ${name(i)}: ${ascii(md(writer, head, i))}`);
    }
    outside += wrong.length;
  }
  if (base !== undefined) {
    const both = (label: string, i: number) =>
      (result.engine.get(label)?.[i] ?? false) && (result.go.get(label)?.[i] ?? false);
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
