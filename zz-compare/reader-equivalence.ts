// The box's reading of a list's Markdown source (`textarea-list-box-reading.ts`) at a checkout,
// compared with the readings of two pinned references, the sequential reader of e8f39140 and the
// reader of 3b38c073, and the checkout's whole-text reads on outlines of growing length:
//
//   bun reader-equivalence.ts --root <checkout> --reference-sequential <file> \
//     --reference-current <file> --out <report.json> [--control raw]
//
// <checkout> holds the reader under test at `SOURCE`, with its dependencies installed. Each
// reference is `REFERENCE_SOURCE`'s bytes at its pinned commit, a file anywhere: the run imports
// it from a copy beside the checkout's own `SOURCE`, and refuses a file whose git blob id is not
// the pinned one, so no other code stands in for a reference.
//
// For each text the run compares what the keys read: `boxBlocks`, every node with its kind,
// fields and place; the lines `isEmptyItemChain` holds; and every line's `sourceLine`, with
// `codeBlanks.columnsAt` read at each offset of the line up to the blanks' end. A reading that
// throws is never equal to another: a reference's throw stops the run, and the checkout's is a
// difference. The sets, each read whole, repeats included:
//
// - `audit`: the 51,864 texts the audit's `chains-fuzz.ts` read with seed 1, regenerated here
//   (`auditTexts`), and `generated`: `generateTexts()` of cases.ts.
// - `known`: the audit's two exceptional texts and the quoted cascade at lengths 1 through 6;
//   `stairs`: the outlines of `FAMILIES` at 10 and 40 units.
// Where the references agree, the checkout must match both. A disagreement requires an explicit
// editor-derived choice; without one the run stops unjudged, never silently picks a reference.
//
// The run also counts the whole texts the checkout's reader reads for each family at 10, 20
// and 40 units. Each count must be above 0. A family whose count rises from 10 to 20 to 40 units
// fails, and so does a throw while the reads are counted; a count that changes otherwise is
// listed as `varying`.
//
// `--control raw` reads two chain texts, `CONTROL_WITNESSES`, with the checkout's `micromarkBlocks`
// in place of its `boxBlocks`, a reading that leaves out the box's empty item, against both
// references' `boxBlocks`, and nothing else: it must find that each reads otherwise. The second
// holds a footnote definition, so it is read through the definitions-off copy below, which must
// still find a reading changed outside the definition.
// `--control line12` reads each text of `LINE12_PINS` with the sequential reference's reader
// (e8f39140), which predates table v36 line 12, against its line-12 pin: it must find that every
// one reads otherwise. The current reference already reads four of them as line 12 does: the
// seed-7 text and quoted cascades 1, 3 and 5, where the two references disagree.
//
// Plan v241 moves the pins of exactly the 30 texts whose box reading the application's reader
// changes alter: 29 by table v36 line 12, which reads a line of markers alone under an item's
// words as a chain whatever stands above it, and `audit/264`, whose empty item after code the box
// now reads where Dispatch's readers read one. `LINE12_PINS` holds those readings, from the
// checkout's reader at the blob it records, each with the model's box reader agreeing on its chain
// lines. Wherever a set reads one of those texts, the checkout must match its pin instead of the
// references; a pin no set reads stays unused and the report lists it. `--write-line12
// <texts.jsonl>` writes that file from the checkout's reader, one `{id, text}` per line, and
// refuses where the model's reader disagrees.
//
// Neither reference reads a footnote definition: both parse without GFM's footnotes, so a
// definition's label line is words to them, where the checkout's reader holds the definition as a
// container of blocks (ruling 9). That reading is the one known difference the run names: a text
// in which the checkout's own parse holds a definition is read with `definitionsOff`, a copy of
// the checkout's reader, staged beside it with every module it imports by a relative path, whose
// parse leaves GFM's footnote extension out (`DEFINITIONS_OFF`), and compared with the references
// as every other text is. So everything else such a text holds is read exactly, and only the
// definitions themselves go unjudged; each set's report counts those texts (`definitions`).
//
// Exit 0: every text reads the same and no family grows. Exit 1: some text reads otherwise, the
// first printed and written with both readings, or some family grows, or the checkout's reader
// throws while counted. Exit 2: the run could not judge, for a bad argument, a reference that is
// not the pinned one or that throws, a failed import, a checkout reader that cannot be staged
// without footnotes, a set that is empty or not wholly compared, a missing line-12 pin file, or a
// family with no whole-text read counted.
import { createHash } from "node:crypto";
import { copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { basename, dirname, join, resolve } from "node:path";
import type { spyOn } from "bun:test";
import { generateTexts } from "./cases.ts";
import { boxMarkerLines } from "./named.ts";

const SOURCE = "packages/dispatch/web/src/features/conversation/textarea-list-box-reading.ts";
const REFERENCE_SOURCE = "packages/dispatch/web/src/features/conversation/textarea-list-source.ts";
const LINE12_PINS = join(import.meta.dir, "reader-equivalence-line12.json");

/** The import of the parser's options in the checkout's reader, which the definitions-off copy
 *  takes from `definitions-off.ts` instead. */
const EXTENSIONS_IMPORT = 'import { TEXTAREA_BLOCK_EXTENSIONS } from "@legion/proof-editor/textarea-block-reading";';

/** `definitions-off.ts`: the checkout's own options without GFM's footnote extension, its syntax
 *  and its tree builder, and how many of each it left out. */
const DEFINITIONS_OFF = `import { TEXTAREA_BLOCK_EXTENSIONS as BOX } from "@legion/proof-editor/textarea-block-reading";
const footnote = (each: any) =>
  each?.document?.[91]?.name === "gfmFootnoteDefinition" || each?.enter?.gfmFootnoteDefinition !== undefined;
export const left = [BOX.extensions ?? [], BOX.mdastExtensions ?? []].map((list) => list.filter(footnote).length);
export const TEXTAREA_BLOCK_EXTENSIONS = {
  ...BOX,
  extensions: BOX.extensions?.filter((each) => !footnote(each)),
  mdastExtensions: BOX.mdastExtensions?.filter((each) => !footnote(each)),
};
`;

const REFERENCES = {
  sequential: {
    blob: "dc1ee17b3f234ad48b50d0fc044267a0950bb700",
    commit: "e8f39140b364326075a801a3c4406358cf9fbea8",
    flag: "--reference-sequential",
  },
  current: {
    blob: "3b6ea64c52eda2bfa676e45a3cb77bc57da5870d",
    commit: "3b38c0733bad81450ac7569ea781d99db5e4c17a",
    flag: "--reference-current",
  },
} as const;
type ReferenceName = keyof typeof REFERENCES;
const REFERENCE_NAMES = ["sequential", "current"] as const satisfies readonly ReferenceName[];
type ReaderName = "head" | ReferenceName;

const AUDIT_TEXTS = 51_864;

const USAGE =
  "usage: bun reader-equivalence.ts --root <checkout> --reference-sequential <file> --reference-current <file> --out <report.json> [--control raw|line12]\n" +
  "       bun reader-equivalence.ts --root <checkout> --write-line12 <texts.jsonl>";
const FLAGS = ["--root", "--reference-sequential", "--reference-current", "--out", "--control", "--write-line12"];

/** A failure that leaves the readings unjudged, which must never read as a verdict on them. */
class SetupError extends Error {}

/** The checkout's reader threw while its whole-text reads were counted: a failure of the reader,
 *  not of the run. */
class HeadThrow extends Error {}

interface Args {
  readonly root: string;
  readonly sequential: string;
  readonly current: string;
  readonly out: string;
  readonly control: "raw" | "line12" | undefined;
}

function parseArgs(argv: readonly string[]): Args | { readonly root: string; readonly write: string } {
  const values = new Map<string, string>();
  for (let index = 0; index < argv.length; index += 2) {
    const flag = argv[index];
    const value = argv[index + 1];
    if (!FLAGS.includes(flag)) throw new SetupError(`unknown argument ${flag}; ${USAGE}`);
    if (value === undefined || value.startsWith("--")) throw new SetupError(`${flag} takes a value; ${USAGE}`);
    if (values.has(flag)) throw new SetupError(`${flag} is given twice; ${USAGE}`);
    values.set(flag, value);
  }
  const required = (flag: string) => {
    const value = values.get(flag);
    if (value === undefined) throw new SetupError(`${flag} is required; ${USAGE}`);
    return resolve(value);
  };
  const write = values.get("--write-line12");
  if (write !== undefined) {
    if (values.size !== 2) throw new SetupError(`--write-line12 takes only --root; ${USAGE}`);
    return { root: required("--root"), write: resolve(write) };
  }
  const control = values.get("--control");
  if (control !== undefined && control !== "raw" && control !== "line12") throw new SetupError(`--control takes raw or line12, not ${control}`);
  return {
    control,
    current: required("--reference-current"),
    out: required("--out"),
    root: required("--root"),
    sequential: required("--reference-sequential"),
  };
}

interface Line {
  readonly start: number;
  readonly codeBlanks?: {
    readonly end: number;
    readonly columns: number;
    readonly columnsAt: (offset: number) => number;
  };
  readonly [fact: string]: unknown;
}

/** What the run reads of a reader. The references export micromark's reading, without the box's
 *  empty items, as `readerBlocks`, and the checkout as `micromarkBlocks`. */
interface Reader {
  boxBlocks(text: string): readonly unknown[];
  micromarkBlocks(text: string): readonly unknown[];
  isEmptyItemChain(text: string, start: number): boolean;
  sourceLine(text: string, offset: number): Line;
}

function message(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

/** The git blob id of the file at `path`, as `git hash-object` gives it. */
function blobId(path: string): string {
  const bytes = readFileSync(path);
  return createHash("sha1").update(`blob ${bytes.length}\0`).update(bytes).digest("hex");
}

async function load(path: string, micromark: "micromarkBlocks" | "readerBlocks"): Promise<Reader> {
  if (!existsSync(path)) throw new SetupError(`no reader source at ${path}`);
  let module: Record<string, unknown>;
  try {
    module = await import(path);
  } catch (error) {
    throw new SetupError(`cannot import ${path}: ${message(error)}`);
  }
  for (const name of ["boxBlocks", micromark, "isEmptyItemChain", "sourceLine"]) {
    if (typeof module[name] !== "function") throw new SetupError(`${path} exports no ${name}`);
  }
  const { boxBlocks, isEmptyItemChain, sourceLine } = module as unknown as Reader;
  return { boxBlocks, isEmptyItemChain, micromarkBlocks: module[micromark] as Reader["micromarkBlocks"], sourceLine };
}

/** The checkout's reader at `headPath` without GFM's footnotes, from a copy in `dir` of it and of
 *  every module it imports by a relative path, transitively, the one that imports the parser's
 *  options (`EXTENSIONS_IMPORT`) taking them from `definitions-off.ts` (`DEFINITIONS_OFF`). */
async function definitionsOff(headPath: string, dir: string): Promise<Reader> {
  const from = dirname(headPath);
  const staged = new Map<string, string>();
  const visit = (name: string) => {
    if (staged.has(name)) return;
    const path = join(from, name);
    if (!existsSync(path)) throw new SetupError(`the checkout's reader imports ./${name}, which is not at ${path}`);
    const source = readFileSync(path, "utf8");
    staged.set(name, source);
    for (const [, imported] of source.matchAll(/from "\.\/([^"/]+)"/g)) visit(imported.endsWith(".ts") ? imported : `${imported}.ts`);
  };
  visit(basename(headPath));
  const holders = [...staged].filter(([, source]) => source.includes(EXTENSIONS_IMPORT));
  if (holders.length !== 1 || holders[0][1].split(EXTENSIONS_IMPORT).length !== 2) {
    throw new SetupError(`the parser's options are not imported exactly once by the checkout's reader (${EXTENSIONS_IMPORT})`);
  }
  mkdirSync(dir);
  for (const [name, source] of staged) {
    writeFileSync(join(dir, name), source.replace(EXTENSIONS_IMPORT, 'import { TEXTAREA_BLOCK_EXTENSIONS } from "./definitions-off";'));
  }
  writeFileSync(join(dir, "definitions-off.ts"), DEFINITIONS_OFF);
  const reader = await load(join(dir, basename(headPath)), "micromarkBlocks");
  const { left } = (await import(join(dir, "definitions-off.ts"))) as { left: readonly number[] };
  if (left.join() !== "1,1") {
    throw new SetupError(`the checkout's parse holds ${left.join(" and ")} footnote syntaxes and tree builders, not one of each, to leave out`);
  }
  return reader;
}

/** Whether `blocks`, a parse's tree, holds a footnote definition at any depth. */
function holdsDefinition(blocks: readonly unknown[]): boolean {
  return blocks.some((block) => {
    const node = block as { readonly type?: string; readonly children?: readonly unknown[] };
    return node.type === "footnoteDefinition" || holdsDefinition(node.children ?? []);
  });
}

interface EditorChoice {
  readonly reference: ReferenceName;
  readonly reading: string;
}

interface Text {
  readonly id: string;
  readonly text: string;
  readonly editor?: EditorChoice;
}

/** The texts the audit of 3b38c073 compared with e8f39140's reading, `chains-fuzz.ts` with
 *  SEED=1 and MIXQ and CRLF unset: its loop read 51,864 texts before its time ran out, and the
 *  generator draws each text from the seed alone, so its first 51,864 texts are those. The
 *  arithmetic is the probe's own, floating-point rounding of the product included, since the
 *  texts are whatever that arithmetic draws. */
function auditTexts(): Text[] {
  let seed = 1;
  const rand = () => {
    seed = (seed * 1103515245 + 12345) % 2147483648;
    return seed / 2147483648;
  };
  const pick = <T>(choices: readonly T[]): T => choices[Math.floor(rand() * choices.length)];
  const quotes = ["", "", "", "> ", ">", "> > ", ">>"];
  const indents = ["", "", "  ", "  ", "    ", "      ", "   ", " ", "\t", "        "];
  const bodies = [
    "- a", "- b", "1. a", "* a", "+ a", "a", "b", "",
    "-", "- ", "*", "+", "1.", "2.", "1)", "- -", "- - ", "* -", "1. -", "- 1.", "-\t", "- - -",
    "- [ ]", "    code", "# h",
  ];
  const texts: Text[] = [];
  for (let index = 0; index < AUDIT_TEXTS; index++) {
    const lines: string[] = [];
    const count = 3 + Math.floor(rand() * 6);
    const quote = rand() < 0.3 ? pick(quotes) : "";
    for (let line = 0; line < count; line++) {
      const indent = pick(indents);
      const body = pick(bodies);
      lines.push(`${quote}${indent}${body}`.replace(/[ \t]+$/, (blanks) => (rand() < 0.5 ? blanks : "")));
    }
    texts.push({ id: `audit/${index}`, text: lines.join("\n") });
  }
  return texts;
}

/** The units whose copies made 3b38c073's reader take a whole-text read per copy, and those that
 *  did not, from the audit's `stair-natural.ts`: a head line, then the unit repeated. The fourth
 *  is the alternating outline of the parse-count row in `textarea-list-source-reading.test.ts`. */
const STAIRS: readonly (readonly [head: string, unit: string])[] = [
  ["- a", "  - -\n   a"], ["- a", "  - -\n  a"], ["- a", "  - -\n    a"], ["- a", "  - - \n  b"], ["- a", "  - \n  b"],
  ["- a", "  -\n  b"], ["- a", "  *\n  b"], ["- a", "  - -\n  - b"], ["- a", "  - - \n  - b"], ["- a", "  - \n    - b\n  - c"],
  ["1. a", "   - -\n    a"], ["1. a", "   - -\n   a"], ["1. a", "   1. 1.\n   a"], ["1. a", "   1.\n   b"],
  ["- a", "  - -\n   a\n"], ["- a", "  - -\n\n   a"], ["> - a", ">   - -\n>    a"], ["- a", "  - -\n   a b c"],
  ["- a", "  * *\n   a"], ["- a", "  - 1.\n   a"], ["- a", "  1. -\n   a"], ["- a", "  - -\n     a"], ["- a", "  - -\n      a"],
];

interface Family {
  readonly id: string;
  readonly text: (units: number, salt: string) => string;
  readonly editor?: EditorChoice;
}

function quotedCascade(units: number, salt = ""): string {
  return `> - a${salt === "" ? "" : ` ${salt}`}\n${Array.from({ length: units }, () => ">   - -\n>    a").join("\n")}\n>* a\n\t- 1.\n>     + a\n>         +`;
}

const QUOTED_TAIL: EditorChoice = {
  reference: "sequential",
  reading: "the tail is words `a +`, with no empty plus child, at every cascade length",
};

/** Each outline carries `salt` in an item's words, so a fresh salt gives a text no reader has
 *  read, without adding a block that changes a lazy tail's reading. */
const FAMILIES: readonly Family[] = [
  ...STAIRS.map(([head, unit]) => ({
    id: `stair ${JSON.stringify(head)} ${JSON.stringify(unit)}`,
    text: (units: number, salt: string) =>
      `${head}\n${Array.from({ length: units }, () => unit).join("\n")}\n- Last ${salt}`,
  })),
  {
    id: "topics",
    text: (units: number, salt: string) =>
      `${Array.from({ length: units }, (_, index) => `- Topic ${index}\n  - `).join("\n")}\n- Last ${salt}`,
  },
  // Each `\t- 1.` goes on lazily with the words of the quoted `* a` above it, and its own blank
  // line would take it out of the quote: the shape of line 5 of the seed-7 text, repeated.
  {
    id: "lazy-quote",
    text: (units: number, salt: string) =>
      `>* a\n${Array.from({ length: units }, () => "\t- 1.\n>* a").join("\n")}\n- Last ${salt}`,
  },
  {
    id: "rejected-prefix",
    text: (units: number, salt: string) =>
      `-\n\n- a\n${Array.from({ length: units }, () => "  - - \n  b").join("\n")}\n- Last ${salt}`,
  },
  {
    id: "indented-lazy-prefix",
    text: (units: number, salt: string) =>
      `   - a\n    -\n${Array.from({ length: units }, () => "      - - \n      b").join("\n")}\n- Last ${salt}`,
  },
  { id: "quoted-cascade-lazy-tail", text: quotedCascade, editor: QUOTED_TAIL },
  ...["- -", "1. 1."].map((inner) => ({
    id: `intervening-marker-content ${JSON.stringify(inner)}`,
    text: (units: number, salt: string) =>
      `- a\n${Array.from({ length: units }, () => `  - - \n    ${inner}\n  b`).join("\n")}\n- Last ${salt}`,
  })),
  ...["- -", "1. 1."].map((inner) => ({
    id: `quote-held-intervening-marker-content ${JSON.stringify(inner)}`,
    text: (units: number, salt: string) =>
      `- a\n${Array.from({ length: units }, () => `  - - \n    > ${inner}\n  b`).join("\n")}\n- Last ${salt}`,
  })),
];

/** Editor-derived choices apply only where the pinned references disagree; agreeing readings
 *  remain required from both references. */
const KNOWN: readonly Text[] = [
  {
    id: "quality-review",
    text: "> - a\n>   > - b\n>       code\n>       -\n>   +\n>     +\n>   \t-\n>     1.",
    editor: { reference: "current", reading: "empty-item depths are 2, 3, 4 and 3" },
  },
  {
    id: "seed-7-mixed-quotes-crlf",
    text: "\t- [ ]\r\n- -\r\n   - 1.\r\n>* a\r\n\t- 1.\r\n>     + a\r\n>         +\r\n        1. -",
    editor: { reference: "sequential", reading: "line 3 stays a chain; line 7 stays words, giving `a + 1. -` at depth 2" },
  },
  ...Array.from({ length: 6 }, (_, index) => ({
    id: `quoted-cascade-lazy-tail/${index + 1}`,
    text: quotedCascade(index + 1),
    editor: QUOTED_TAIL,
  })),
];

/** A line of markers alone under an item's words, which the box reads as an empty item and
 *  Dispatch's readers as a setext underline, so `micromarkBlocks` and `boxBlocks` differ on it;
 *  the second also holds a footnote definition after the list, so it is read without footnotes. */
const CONTROL_WITNESSES: readonly Text[] = [
  { id: "chain-witness", text: "- Alpha\n  - " },
  { id: "chain-witness-beside-definition", text: "- Alpha\n  - \n\n[^1]: - note" },
];

function lineStarts(text: string): number[] {
  const starts = [0];
  for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) starts.push(at + 1);
  return starts;
}

/** `value` with every object's keys in order and nothing undefined, so two readings that hold the
 *  same facts serialize alike whichever path built their nodes. */
function canonical(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(canonical);
  if (value === null || typeof value !== "object") return value;
  const sorted: Record<string, unknown> = {};
  for (const key of Object.keys(value).sort()) {
    const each = (value as Record<string, unknown>)[key];
    if (each !== undefined && typeof each !== "function") sorted[key] = canonical(each);
  }
  return sorted;
}

function lineFacts(line: Line): unknown {
  const { codeBlanks, ...facts } = line;
  return canonical({
    ...facts,
    codeBlanks: codeBlanks && {
      columns: codeBlanks.columns,
      columnsAt: Array.from({ length: Math.max(0, codeBlanks.end - line.start) + 1 }, (_, offset) =>
        codeBlanks.columnsAt(line.start + offset)
      ),
      end: codeBlanks.end,
    },
  });
}

interface Reading {
  readonly blocks: string;
  readonly chains: readonly number[];
  readonly lines: readonly string[];
}
type Facts = Reading | { readonly throws: string };

function factsOf(reader: Reader, text: string, starts: readonly number[], raw: boolean): Facts {
  try {
    const blocks = raw ? reader.micromarkBlocks(text) : reader.boxBlocks(text);
    return {
      blocks: JSON.stringify(canonical(blocks)),
      chains: starts.filter((start) => reader.isEmptyItemChain(text, start)),
      lines: starts.map((start) => JSON.stringify(lineFacts(reader.sourceLine(text, start)))),
    };
  } catch (error) {
    return { throws: message(error) };
  }
}

function sameReading(left: Reading, right: Reading): boolean {
  return (
    left.blocks === right.blocks &&
    left.chains.join() === right.chains.join() &&
    left.lines.every((line, index) => line === right.lines[index])
  );
}

/** The first place, as a path, where `expected` and `actual` hold different values, and those
 *  values. */
function divergence(expected: unknown, actual: unknown, path: string): { path: string; expected: unknown; actual: unknown } {
  const isObject = (value: unknown): value is Record<string, unknown> =>
    value !== null && typeof value === "object" && !Array.isArray(value);
  if (Array.isArray(expected) && Array.isArray(actual)) {
    for (let index = 0; index < Math.max(expected.length, actual.length); index++) {
      if (JSON.stringify(expected[index]) !== JSON.stringify(actual[index])) {
        return divergence(expected[index], actual[index], `${path}[${index}]`);
      }
    }
  } else if (isObject(expected) && isObject(actual)) {
    for (const key of [...new Set([...Object.keys(expected), ...Object.keys(actual)])].sort()) {
      if (JSON.stringify(expected[key]) !== JSON.stringify(actual[key])) {
        return divergence(expected[key], actual[key], `${path}.${key}`);
      }
    }
  }
  return { actual, expected, path };
}

/** What differs first between a reference's reading (`expected`) and the checkout's (`actual`),
 *  with the chain lines each reads, which decide where every later block stands. */
function difference(expected: Reading, actual: Facts, starts: readonly number[]) {
  const lineOf = (start: number) => starts.indexOf(start) + 1;
  if ("throws" in actual) {
    return {
      actual: { throws: actual.throws },
      chainLines: { expected: expected.chains.map(lineOf) },
      expected: { boxBlocks: JSON.parse(expected.blocks) },
      fact: "throws",
    };
  }
  const chainLines = { actual: actual.chains.map(lineOf), expected: expected.chains.map(lineOf) };
  if (expected.blocks !== actual.blocks) {
    const before = JSON.parse(expected.blocks);
    const after = JSON.parse(actual.blocks);
    return { actual: after, chainLines, expected: before, fact: "boxBlocks", first: divergence(before, after, "boxBlocks") };
  }
  if (expected.chains.join() !== actual.chains.join()) {
    return { actual: chainLines.actual, chainLines, expected: chainLines.expected, fact: "isEmptyItemChain" };
  }
  const index = expected.lines.findIndex((line, at) => line !== actual.lines[at]);
  const before = JSON.parse(expected.lines[index]);
  const after = JSON.parse(actual.lines[index]);
  return {
    actual: after,
    chainLines,
    expected: before,
    fact: "sourceLine",
    first: divergence(before, after, `sourceLine(${starts[index]})`),
    line: index + 1,
    start: starts[index],
  };
}

const READING_POLICY =
  "the checkout must match both agreeing references; each disagreement needs an explicit editor-derived choice, recorded in referenceDisagreements";

interface Mismatch {
  readonly corpus: string;
  readonly index: number;
  readonly id: string;
  readonly reference: ReferenceName | "line12";
  readonly text: string;
  readonly fact: string;
}

interface Run {
  readonly readers: Record<ReaderName, Reader>;
  /** The checkout's reader without GFM's footnotes, for a text its own parse reads a definition in. */
  readonly definitionsOff: Reader;
  readonly raw: boolean;
  /** The line-12 pins by text, and the ids of those a set read. */
  readonly line12: ReadonlyMap<string, Line12Pin>;
  readonly used: Set<string>;
  firstDifference: (Mismatch & Record<string, unknown>) | undefined;
  readonly mismatches: Mismatch[];
}

/** A text whose pin plan v241 moved to its line-12 reading. */
interface Line12Pin {
  readonly id: string;
  readonly text: string;
  readonly reading: Reading;
  readonly modelChainLines: readonly number[];
  readonly modelAgrees: true;
}

interface Line12Pins {
  readonly plan: string;
  readonly source: { readonly path: string; readonly blob: string };
  readonly texts: readonly Line12Pin[];
}

const KEPT_MISMATCHES = 20;

/** What one set's comparison found, with each count the report prints. */
interface CorpusResult {
  readonly name: string;
  readonly source: string;
  readonly policy: string;
  readonly texts: number;
  readonly distinct: number;
  readonly compared: Record<ReferenceName | "line12", number>;
  readonly mismatches: Record<ReferenceName | "line12", number>;
  readonly chainLines: Record<ReaderName, number>;
  lines: number;
  textsWithChains: number;
  /** The texts the checkout's parse reads a footnote definition in, read with `definitionsOff`. */
  definitions: number;
  headThrows: number;
  referencesDisagree: number;
  readonly referenceDisagreements: (Text & { readonly editor: EditorChoice })[];
  seconds: number;
}

/** The checkout's whole-text reads of one family at 10, 20 and 40 units. */
interface FamilyWork {
  readonly id: string;
  readonly counts: { readonly 10: number; readonly 20: number; readonly 40: number };
  readonly grows: boolean;
  readonly varies: boolean;
}

interface Work {
  readonly families: readonly FamilyWork[];
  readonly growing: readonly string[];
  readonly varying: readonly string[];
  readonly throwing: readonly { readonly id: string; readonly throws: string }[];
  readonly verdict: "bounded" | "grows" | "throws";
}

/** Reads every entry against both agreeing references, or against its editor-derived choice
 *  where they disagree, retaining counts for repeated texts. */
function compareCorpus(run: Run, name: string, source: string, texts: readonly Text[]): CorpusResult {
  if (texts.length === 0) throw new SetupError(`the ${name} set is empty`);
  const started = performance.now();
  const result: CorpusResult = {
    chainLines: { current: 0, head: 0, sequential: 0 },
    compared: { current: 0, line12: 0, sequential: 0 },
    distinct: new Set(texts.map(({ text }) => text)).size,
    definitions: 0,
    headThrows: 0,
    lines: 0,
    mismatches: { current: 0, line12: 0, sequential: 0 },
    name,
    policy: READING_POLICY,
    referencesDisagree: 0,
    seconds: 0,
    referenceDisagreements: [],
    source,
    texts: texts.length,
    textsWithChains: 0,
  };
  const expected = { current: texts.length, sequential: texts.length };
  // Repeated audit entries keep their IDs and comparisons without rereading identical text.
  const readings = new Map<string, {
    readonly starts: readonly number[];
    readonly references: Record<ReferenceName, Reading>;
    readonly head: Facts;
    readonly definitions: boolean;
  }>();
  for (const [index, { id, text, editor }] of texts.entries()) {
    const pin = run.line12.get(text);
    if (pin !== undefined) {
      run.used.add(pin.id);
      const starts = lineStarts(text);
      const head = factsOf(run.readers.head, text, starts, run.raw);
      result.lines += starts.length;
      if ("throws" in head) result.headThrows++;
      else {
        result.chainLines.head += head.chains.length;
        if (head.chains.length > 0) result.textsWithChains++;
      }
      expected.current--;
      expected.sequential--;
      result.compared.line12++;
      if (!("throws" in head) && sameReading(pin.reading, head)) continue;
      result.mismatches.line12++;
      if (run.mismatches.length === KEPT_MISMATCHES) continue;
      const found = difference(pin.reading, head, starts);
      const mismatch = { corpus: name, fact: found.fact, id, index, reference: "line12" as const, text };
      run.mismatches.push(mismatch);
      run.firstDifference ??= { ...mismatch, ...found };
      continue;
    }
    let reading = readings.get(text);
    if (reading === undefined) {
      const starts = lineStarts(text);
      const references = {} as Record<ReferenceName, Reading>;
      for (const reference of REFERENCE_NAMES) {
        const read = factsOf(run.readers[reference], text, starts, false);
        if ("throws" in read) {
          throw new SetupError(
            `${REFERENCES[reference].flag} throws on ${name} text ${id} ${JSON.stringify(text)}: ${read.throws}`
          );
        }
        references[reference] = read;
      }
      const definitions = holdsDefinition(run.readers.head.micromarkBlocks(text));
      const head = factsOf(definitions ? run.definitionsOff : run.readers.head, text, starts, run.raw);
      reading = { definitions, head, references, starts };
      readings.set(text, reading);
    }
    const { definitions, head, references, starts } = reading;
    if (definitions) result.definitions++;
    for (const reference of REFERENCE_NAMES) {
      result.chainLines[reference] += references[reference].chains.length;
    }
    result.lines += starts.length;
    if ("throws" in head) {
      result.headThrows++;
    } else {
      result.chainLines.head += head.chains.length;
      if (head.chains.length > 0) result.textsWithChains++;
    }
    const agree = sameReading(references.sequential, references.current);
    if (!agree) {
      result.referencesDisagree++;
      if (editor === undefined) {
        throw new SetupError(`${name} text ${id} has disagreeing references and no editor-derived choice: ${JSON.stringify(text)}`);
      }
      result.referenceDisagreements.push({ id, text, editor });
      expected[editor.reference === "current" ? "sequential" : "current"]--;
    }
    for (const reference of REFERENCE_NAMES) {
      if (!agree && reference !== editor?.reference) continue;
      result.compared[reference]++;
      if (!("throws" in head) && sameReading(references[reference], head)) continue;
      result.mismatches[reference]++;
      if (run.mismatches.length === KEPT_MISMATCHES) continue;
      const found = difference(references[reference], head, starts);
      const mismatch = { corpus: name, fact: found.fact, id, index, reference, text };
      run.mismatches.push(mismatch);
      run.firstDifference ??= { ...mismatch, ...found };
    }
    if ((index + 1) % 10_000 === 0) console.log(`PROGRESS ${name} ${index + 1}/${texts.length}`);
  }
  if (REFERENCE_NAMES.some((reference) => result.compared[reference] !== expected[reference])) {
    throw new SetupError(
      `${name}: compared ${JSON.stringify(result.compared)} texts, expected ${JSON.stringify(expected)} after editor choices`
    );
  }
  result.seconds = Math.round((performance.now() - started) / 100) / 10;
  return result;
}

/** How many times the checkout's reader reads a whole text, a read of `fromMarkdown` over more
 *  than half of it, for each family at 10, 20 and 40 units, each on a text it has not read. A
 *  family whose count rises at each step grows with its chain lines, which the N3 decision
 *  refuses; a count that changes otherwise is listed apart, as `varying`. */
async function work(head: Reader, headPath: string): Promise<Work> {
  let tools: {
    readonly markdown: { fromMarkdown: (value: unknown) => unknown };
    readonly spyOn: typeof spyOn;
  };
  try {
    tools = {
      markdown: (await import(Bun.resolveSync("mdast-util-from-markdown", dirname(headPath)))) as {
        fromMarkdown: (value: unknown) => unknown;
      },
      // A literal module, imported here so that its failure reads as a setup error, not a crash.
      spyOn: (await import("bun:test")).spyOn,
    };
  } catch (error) {
    throw new SetupError(`cannot count whole-text reads: ${message(error)}`);
  }
  const reads = (text: string) => {
    const spy = tools.spyOn(tools.markdown, "fromMarkdown");
    let thrown: unknown;
    try {
      head.boxBlocks(text);
    } catch (error) {
      thrown = error;
    }
    const count = spy.mock.calls.filter(([value]) => String(value).length > text.length / 2).length;
    spy.mockRestore();
    if (thrown !== undefined) throw new HeadThrow(message(thrown));
    return count;
  };
  const families: FamilyWork[] = [];
  const throwing: { readonly id: string; readonly throws: string }[] = [];
  // The first outline is read once more, uncounted, before all, so that no count holds work the
  // reader does only on its first use.
  for (const [index, { id, text }] of [FAMILIES[0], ...FAMILIES].entries()) {
    let counts: number[];
    try {
      counts = (index === 0 ? [2] : [10, 20, 40]).map((units) => reads(text(units, crypto.randomUUID())));
    } catch (error) {
      if (!(error instanceof HeadThrow)) throw error;
      throwing.push({ id: index === 0 ? `${id}, first read` : id, throws: error.message });
      continue;
    }
    if (index === 0) continue;
    const [at10, at20, at40] = counts;
    if (Math.min(at10, at20, at40) <= 0) {
      throw new SetupError(`no whole-text read was counted for ${id}: ${at10} at 10 units, ${at20} at 20, ${at40} at 40`);
    }
    const grows = at10 < at20 && at20 < at40;
    families.push({ counts: { 10: at10, 20: at20, 40: at40 }, grows, id, varies: !grows && !(at10 === at20 && at20 === at40) });
  }
  const growing = families.filter(({ grows }) => grows).map(({ id }) => id);
  return {
    families,
    growing,
    throwing,
    varying: families.filter(({ varies }) => varies).map(({ id }) => id),
    verdict: growing.length > 0 ? "grows" : throwing.length > 0 ? "throws" : "bounded",
  };
}

async function main(args: Args) {
  const headPath = `${args.root}/${SOURCE}`;
  if (!existsSync(headPath)) throw new SetupError(`the checkout has no ${SOURCE}: ${headPath}`);
  const pins = Object.fromEntries(
    REFERENCE_NAMES.map((name) => {
      const path = args[name];
      if (!existsSync(path)) throw new SetupError(`no ${REFERENCES[name].flag} file at ${path}`);
      const blob = blobId(path);
      if (blob !== REFERENCES[name].blob) {
        throw new SetupError(
          `${REFERENCES[name].flag} ${path} has blob ${blob}, not ${REFERENCES[name].blob}, ${REFERENCE_SOURCE} at ${REFERENCES[name].commit}`
        );
      }
      return [name, { blob, commit: REFERENCES[name].commit, path }];
    })
  );
  const headBlob = blobId(headPath);
  // Each reference is imported from a copy beside the checkout's own `SOURCE`, so that its bare
  // imports resolve to the modules the checkout's reader uses: the parser and its extensions live
  // in the dispatch package's node_modules, and a reader on another parser build would differ for
  // that alone.
  const copies = mkdtempSync(join(dirname(headPath), ".reader-equivalence-"));
  let readers: Record<ReaderName, Reader>;
  let withoutDefinitions: Reader;
  try {
    for (const name of REFERENCE_NAMES) copyFileSync(args[name], join(copies, `${name}.ts`));
    readers = {
      current: await load(join(copies, "current.ts"), "readerBlocks"),
      head: await load(headPath, "micromarkBlocks"),
      sequential: await load(join(copies, "sequential.ts"), "readerBlocks"),
    };
    withoutDefinitions = await definitionsOff(headPath, join(copies, "definitions-off"));
  } finally {
    rmSync(copies, { force: true, recursive: true });
  }

  if (!existsSync(LINE12_PINS)) throw new SetupError(`no line-12 pin file at ${LINE12_PINS}; write it with --write-line12`);
  const line12Pins = JSON.parse(readFileSync(LINE12_PINS, "utf8")) as Line12Pins;
  // The line12 control reads the pinned texts with the reference that predates line 12 on each.
  const controlReaders = args.control === "line12" ? { ...readers, head: readers.sequential } : readers;
  const run: Run = {
    definitionsOff: withoutDefinitions,
    firstDifference: undefined,
    line12: new Map(line12Pins.texts.map((pin) => [pin.text, pin])),
    mismatches: [],
    raw: args.control === "raw",
    readers: controlReaders,
    used: new Set(),
  };
  let corpora: CorpusResult[];
  let measured: Work | null = null;
  if (run.raw) {
    corpora = [
      compareCorpus(
        run,
        "control-raw-witness",
        "two chain texts, the second beside a footnote definition, read by the checkout's micromarkBlocks in place of its boxBlocks; not the audit or generated set",
        CONTROL_WITNESSES
      ),
    ];
    if (corpora[0].definitions !== 1) {
      throw new SetupError(`the raw control read ${corpora[0].definitions} of its witnesses without footnotes, not the one beside a definition`);
    }
  } else if (args.control === "line12") {
    corpora = [
      compareCorpus(
        run,
        "control-line12-old-reader",
        "the line-12 pinned texts, read by the sequential reference's reader in place of the checkout's",
        line12Pins.texts.map(({ id, text }) => ({ id, text }))
      ),
    ];
  } else {
    measured = await work(readers.head, headPath);
    const audit = auditTexts();
    if (audit.length !== AUDIT_TEXTS) throw new SetupError(`the audit set has ${audit.length} texts, not ${AUDIT_TEXTS}`);
    corpora = [
      compareCorpus(
        run,
        "audit",
        `chains-fuzz.ts of the 3b38c073 audit with SEED=1, MIXQ and CRLF unset: its first ${AUDIT_TEXTS} texts, in order, repeats kept`,
        audit
      ),
      compareCorpus(
        run,
        "generated",
        "generateTexts() of zz-compare/cases.ts: every text, in order",
        generateTexts().map(({ id, text }) => ({ id, text }))
      ),
      compareCorpus(run, "known", "KNOWN: two audit exceptions and quoted cascades at lengths 1 through 6", KNOWN),
      compareCorpus(
        run,
        "stairs",
        "FAMILIES at 10 and 40 units, each with census in an item's words",
        FAMILIES.flatMap(({ id, text, editor }) => [10, 40].map((units) => ({ id: `${id} ×${units}`, text: text(units, "census"), editor })))
      ),
    ];
  }
  const failures = args.control === "line12"
    ? corpora[0].mismatches.line12 === line12Pins.texts.length ? ["reading"] : []
    : run.raw
    ? corpora[0].mismatches.sequential === CONTROL_WITNESSES.length && corpora[0].mismatches.current === CONTROL_WITNESSES.length ? ["reading"] : []
    : [
      ...(corpora.some(({ mismatches }) => mismatches.sequential + mismatches.current + mismatches.line12 > 0) ? ["reading"] : []),
      ...(measured !== null && measured.growing.length > 0 ? ["growth"] : []),
      ...(measured !== null && measured.throwing.length > 0 ? ["throws-while-measured"] : []),
    ];
  return {
    control: args.control ?? null,
    corpora,
    exit: failures.length > 0 ? 1 : 0,
    failures,
    firstDifference: run.firstDifference ?? null,
    head: { blob: headBlob, path: headPath },
    known: run.raw ? null : { inputs: KNOWN, policy: READING_POLICY },
    line12: {
      plan: line12Pins.plan,
      pinned: line12Pins.texts.length,
      read: line12Pins.texts.flatMap(({ id }) => (run.used.has(id) ? [id] : [])),
      source: line12Pins.source,
      unused: line12Pins.texts.flatMap(({ id }) => (run.used.has(id) ? [] : [id])),
    },
    mismatches: run.mismatches,
    references: pins,
    verdict: failures.length > 0 ? "fails" : "equal",
    work: measured,
  };
}

/** Writes `LINE12_PINS` from the checkout's reader at `root`: the facts of each `{id, text}` of
 *  `from`, read as the run reads them, and the model's box reader's chain lines, which must equal
 *  the reader's on every text. The model reads a text in its LF form, as a textarea's value holds
 *  it (plan v196), which keeps every line's index. */
async function writeLine12(root: string, from: string): Promise<number> {
  const headPath = `${root}/${SOURCE}`;
  if (!existsSync(headPath)) throw new SetupError(`the checkout has no ${SOURCE}: ${headPath}`);
  const head = await load(headPath, "micromarkBlocks");
  const tests = join(root, "packages/dispatch/web/src/__tests__");
  const { fromMarkdown } = await import(Bun.resolveSync("mdast-util-from-markdown", tests));
  const { gfm } = await import(Bun.resolveSync("micromark-extension-gfm", tests));
  const { gfmFromMarkdown } = await import(Bun.resolveSync("mdast-util-gfm", tests));
  const parse = (text: string) => fromMarkdown(text, { extensions: [gfm()], mdastExtensions: [gfmFromMarkdown()] });
  const texts = readFileSync(from, "utf8").trim().split("\n").map((line) => JSON.parse(line) as { id: string; text: string });
  const pins = texts.map(({ id, text }) => {
    const starts = lineStarts(text);
    const reading = factsOf(head, text, starts, false);
    if ("throws" in reading) throw new SetupError(`the checkout's reader throws on ${id}: ${reading.throws}`);
    const modelChainLines = [...boxMarkerLines(text.replace(/\r\n/g, "\n"), parse).keys()].sort((a, b) => a - b);
    const readerLines = reading.chains.map((start) => starts.indexOf(start));
    return { id, modelChainLines, readerLines, reading, text };
  });
  const disagreeing = pins.filter(({ modelChainLines, readerLines }) => modelChainLines.join() !== readerLines.join());
  if (disagreeing.length > 0) {
    throw new SetupError(`the model's box reader disagrees on the chain lines of ${disagreeing.map(({ id, modelChainLines, readerLines }) =>
      `${id} (model ${JSON.stringify(modelChainLines)}, reader ${JSON.stringify(readerLines)})`).join(", ")}`);
  }
  const file: Line12Pins = {
    plan: "v241",
    source: { blob: blobId(headPath), path: SOURCE },
    texts: pins.map(({ id, modelChainLines, reading, text }) => ({ id, modelAgrees: true, modelChainLines, reading, text })),
  };
  writeFileSync(LINE12_PINS, `${JSON.stringify(file, null, 1)}\n`);
  return pins.length;
}

const argv = process.argv.slice(2);
const outAt = argv.indexOf("--out");
const out = outAt === -1 || argv[outAt + 1] === undefined ? undefined : resolve(argv[outAt + 1]);
try {
  const parsed = parseArgs(argv);
  if ("write" in parsed) {
    console.log(`LINE12_PINS wrote ${await writeLine12(parsed.root, parsed.write)} texts to ${LINE12_PINS}`);
    process.exit(0);
  }
  const report = await main(parsed);
  console.log(`LINE12 plan=${report.line12.plan} pinned=${report.line12.pinned} read=${report.line12.read.length} source=${report.line12.source.blob} unused=${JSON.stringify(report.line12.unused)}`);
  if (out !== undefined) writeFileSync(out, `${JSON.stringify(report, null, 1)}\n`);
  for (const [name, pin] of Object.entries(report.references)) console.log(`PIN ${name} ${pin.commit} blob ${pin.blob}`);
  console.log(`HEAD ${report.head.path} blob ${report.head.blob}`);
  for (const corpus of report.corpora) {
    const { chainLines, compared, mismatches } = corpus;
    console.log(
      `CORPUS ${corpus.name} texts=${corpus.texts} distinct=${corpus.distinct} compared.sequential=${compared.sequential} compared.current=${compared.current} compared.line12=${compared.line12} lines=${corpus.lines} textsWithChains=${corpus.textsWithChains} chainLines=${chainLines.head}/${chainLines.sequential}/${chainLines.current} headThrows=${corpus.headThrows} referencesDisagree=${corpus.referencesDisagree} definitions=${corpus.definitions} mismatches.sequential=${mismatches.sequential} mismatches.current=${mismatches.current} mismatches.line12=${mismatches.line12} seconds=${corpus.seconds}`
    );
    for (const each of corpus.referenceDisagreements) {
      console.log(`EDITOR_CHOICE ${corpus.name} ${each.id} reference=${each.editor.reference} reading=${JSON.stringify(each.editor.reading)} text=${JSON.stringify(each.text)}`);
    }
  }
  if (report.work !== null) {
    for (const family of report.work.families) {
      const shape = family.grows ? " grows" : family.varies ? " varies" : "";
      console.log(`WORK ${family.id} 10=${family.counts[10]} 20=${family.counts[20]} 40=${family.counts[40]}${shape}`);
    }
    for (const each of report.work.throwing) console.log(`WORK_THROWS ${each.id} ${JSON.stringify(each.throws)}`);
    console.log(
      `N3 verdict=${report.work.verdict} growing=${report.work.growing.length} varying=${report.work.varying.length} throwing=${report.work.throwing.length}`
    );
  }
  if (report.firstDifference !== null) {
    const { expected, actual, ...where } = report.firstDifference;
    console.log(`FIRST_DIFFERENCE ${JSON.stringify(where)}`);
    console.log(`EXPECTED ${JSON.stringify(expected)}`);
    console.log(`ACTUAL ${JSON.stringify(actual)}`);
  }
  console.log(
    `READER_EQUIVALENCE verdict=${report.verdict} failures=${report.failures.join(",") || "none"} control=${report.control ?? "none"} exit=${report.exit}`
  );
  process.exit(report.exit);
} catch (error) {
  const setup = error instanceof SetupError;
  const report = { error: setup ? error.message : String((error as Error)?.stack ?? error), exit: 2, verdict: "setup-error" };
  console.error(`READER_EQUIVALENCE verdict=setup-error exit=2 ${report.error}`);
  try {
    if (out !== undefined) writeFileSync(out, `${JSON.stringify(report, null, 1)}\n`);
  } catch (writeError) {
    console.error(`cannot write ${out}: ${message(writeError)}`);
  }
  process.exit(2);
}
