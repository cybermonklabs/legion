// compare.ts - every difference between two dumps of one input set, sorted by kind.
//
//   bun compare.ts --stage 1|2 --root <tree> --inputs <inputs.jsonl> --reference <dump.jsonl>
//       --candidate <dump.jsonl> [--browser <dump.jsonl>] [--counts-only] [--report <file>]
//       [--require-kind a|b|c] [--results-out <file>]
//       [--ops-inputs <file> --ops-reference <dump> [--ops-candidate <dump>]]
//
// The reference is pmdoc's dump at the base (dump_test.go); the candidate is the engine's dump
// (stage 1, engine-dump.ts) or pmdoc's dump at the head (stage 2). The three files hold one line
// per input in one order. Each field of each input is equal, uncompared (one side gives no answer
// there: the engine has no such fact, a revision lacks the call) or a difference of one kind:
//
//   (a) the spelling difference: the Markdown differs only where the candidate writes a backslash
//       escape and the reference a character reference for the same character, and both read
//       back as the same tree;
//   (b) a change a requirement of the spec makes, through one of the named rules below
//       (RULES), each citing one requirement;
//   (c) every other difference, in a class named by its field and the shape of the difference.
//
// The report prints the count of each kind for each input class and field, and each class of
// kinds (b) and (c) with its count and its smallest example. With --counts-only it prints counts
// alone, per input class, field, kind and difference label, each name drawn from the closed
// vocabulary of closed.ts, so that no text, id, example, message or word of an input is printed:
// the inputs may be stored texts. --browser names the base engine's dump of the same inputs: the
// report then counts the inputs whose strong, emphasis or strikethrough range has U+0085 right
// outside an edge and punctuation or whitespace right inside it (nel-boundary.ts), the inputs
// whose inline HTML after a hard break holds a later line opening with a list or block marker
// (html-after-break.ts) and the inputs of the two autolink paragraph-end classes
// (autolink-ends.ts), in pmdoc's tree or in that engine's, and the line-ending census
// (crlf-positions.ts) counts that engine's tree beside pmdoc's reads. --root names the tree
// whose editor schema gives attribute defaults (canonical.ts) and the vocabulary. --require-kind
// fails the run where that kind counts nothing: the negative control requires (c).
import { parseArgs } from "node:util";
import { autolinkEnds } from "./autolink-ends.ts";
import { type BlockCutRecord, compareBlockCuts } from "./block-cuts.ts";
import { canonicalTree, dropMintedIds, stableJSON, treeDifference } from "./canonical.ts";
import {
  closedField,
  closedInputClass,
  closedLabel,
  closedRefusal,
  vocabularyOf,
} from "./closed.ts";
import { closingTagListItem } from "./closing-tag-item.ts";
import { Counts, type Kind, type RecordResult } from "./counts.ts";
import {
  CRLF_POSITIONS,
  type CrlfPosition,
  crlfClass,
  crlfPlaces,
  crlfPresence,
  holdsLoneCR,
  LONE_CR_CLASS,
  LONE_CR_FACTS,
  loneCrFact,
} from "./crlf-positions.ts";
import { tagClasses } from "./data-proof.ts";
import { createParityEngine, type JSONNode, readBlockSchema } from "./engine.ts";
import { feffUnderscore } from "./feff-underscore.ts";
import { htmlAfterBreak, htmlBlockLine } from "./html-after-break.ts";
import { holdsStandaloneBR, type ReplacementConsequence, tagAlone } from "./html-paragraph.ts";
import { htmlSlashPositions } from "./html-slash.ts";
import { jsonlWriter, records } from "./jsonl.ts";
import { type FieldAnswer, mainRefusals, mixedBuild } from "./main-refusals.ts";
import { nelBoundaryRanges } from "./nel-boundary.ts";
import { renderingOverLimit, STORE_LIMIT } from "./rendering-limit.ts";
import { serve } from "./serve.ts";
import { snippetFence } from "./snippet-fence.ts";
import { tableRowLine } from "./table-row-line.ts";

const { values } = parseArgs({
  options: {
    stage: { type: "string", default: "1" },
    root: { type: "string" },
    inputs: { type: "string" },
    reference: { type: "string" },
    candidate: { type: "string" },
    browser: { type: "string" },
    "counts-only": { type: "boolean", default: false },
    report: { type: "string" },
    "require-kind": { type: "string" },
    "results-out": { type: "string" },
    "ops-inputs": { type: "string" },
    "ops-reference": { type: "string" },
    "ops-candidate": { type: "string" },
    "replacement-reference": { type: "string" },
    "replacement-candidate": { type: "string" },
    "spec-reference": { type: "string" },
    "spec-candidate": { type: "string" },
    "cut-reference": { type: "string" },
    "cut-candidate": { type: "string" },
    "docs-reference": { type: "string" },
    "docs-candidate": { type: "string" },
    mixed: { type: "string" },
    serve: { type: "boolean", default: false },
  },
});
if (
  !values.root ||
  (values.serve ? !values["counts-only"] : !values.inputs || !values.reference || !values.candidate)
) {
  console.error(
    "usage: bun compare.ts --stage 1|2 --root <tree> --inputs <f> --reference <f> --candidate <f>\n" +
      "       bun compare.ts --stage 1|2 --root <tree> --counts-only --serve"
  );
  process.exit(2);
}
const stage = values.stage === "2" ? 2 : 1;
const countsOnly = values["counts-only"];
const { schema } = await createParityEngine(values.root, "headless");
const vocabulary = vocabularyOf(schema);
const blockSchema = readBlockSchema(values.root as string);
const typedBlocks = new Set<string>(
  blockSchema !== null &&
    typeof blockSchema === "object" &&
    "types" in blockSchema &&
    Array.isArray(blockSchema.types)
    ? blockSchema.types.flatMap((type: unknown) =>
        type !== null && typeof type === "object" && "name" in type && typeof type.name === "string"
          ? [type.name]
          : []
      )
    : []
);
const replacementReference = values["replacement-reference"]
  ? records<EditRecord>(values["replacement-reference"]).next().value
  : undefined;
const replacementCandidate = values["replacement-candidate"]
  ? records<EditRecord>(values["replacement-candidate"]).next().value
  : undefined;

interface Refusal {
  classes?: string[];
  types?: string[];
  message: string;
  panic?: boolean;
}
interface Read {
  tree?: JSONNode;
  refusal?: Refusal;
  unsupported?: string;
}
interface Fact {
  value?: unknown;
  refusal?: Refusal;
  unsupported?: string;
}
interface Write {
  markdown?: string;
  refusal?: Refusal;
  facts?: Record<string, Fact>;
  read_back?: Read;
  rewrites_same?: boolean;
}
interface DumpRecord {
  id: string;
  source: string;
  reads?: Record<string, Read>;
  facts?: Record<string, Fact>;
  write?: Write;
  decode?: Refusal;
}
interface ControlledDocsRecord {
  id: string;
  rebuild_tree?: Read;
  rebuild_markdown?: Fact;
  approval_carry?: Fact;
}
/** Facts a class finds its texts by (html-slash.ts, LITERAL_DISPLAY, LONE_CR_CLASS), not a
 *  caller's answer: never compared. */
const CLASS_FACTS = new Set(["html_ranges", "display_blocks_alone", "lone_cr_lf_form"]);
interface Input {
  id: string;
  source: string;
  md?: string;
  tree?: JSONNode;
  op?: unknown;
}

/** One field's outcome. Its kind (counts.ts) is a, b, c or "pending": a spelling difference that
 *  meets every condition of the pending kind (a) rule (pendingSpelling), counted apart from (a)
 *  and (c) until that rule is approved. */
type Outcome = { equal: true } | { uncompared: string } | { kind: Kind; class: string };
const EQUAL: Outcome = { equal: true };

/** A block id either side's dump minted (dump_test.go, engine.ts), held as one id. */
const MINTED = /(?:parity|engine)-minted-\d{6}/g;

function canonical(tree: JSONNode, options: { dropIds?: boolean; dropMarker?: boolean } = {}) {
  return canonicalTree(JSON.parse(JSON.stringify(tree).replace(MINTED, "minted")), schema, options);
}

/** `node` without the marks pmdoc's writer does not write (dump_test.go writes through Render,
 *  which strips them; engine-dump.ts strips the same). */
function writtenMarksOnly(node: JSONNode): JSONNode {
  const written: Record<string, true> = {
    link: true,
    strong: true,
    emphasis: true,
    strike_through: true,
    inlineCode: true,
  };
  const out: JSONNode = { ...node };
  if (node.marks) out.marks = node.marks.filter((mark) => written[mark.type]);
  if (node.content) out.content = node.content.map(writtenMarksOnly);
  return out;
}

// ---------------------------------------------------------------------------------------------
// Readings: a textblock as a reader reads it, for the rules about marks beside characters.

interface Reading {
  text: string;
  marks: [string, number, number][];
}

const DELIMITER_MARKS: Record<string, true> = {
  strong: true,
  emphasis: true,
  strike_through: true,
};

/** Each textblock of `tree` in document order: its text in code points (a hard break a line
 *  feed, any other inline leaf U+FFFC), and each mark's ranges, adjacent runs joined. */
function readings(tree: JSONNode): { blocks: string; readings: Reading[] } {
  const out: Reading[] = [];
  const shape: string[] = [];
  const walk = (node: JSONNode) => {
    const inline = (node.content ?? []).some((child) => child.type === "text" || !child.content);
    if (!inline || node.content === undefined) {
      shape.push(node.type);
      for (const child of node.content ?? []) walk(child);
      return;
    }
    shape.push(`${node.type}()`);
    let text = "";
    const open = new Map<string, number>();
    const marks: [string, number, number][] = [];
    for (const child of node.content) {
      const at = [...text].length;
      const held = new Set(
        (child.marks ?? []).map((mark) =>
          mark.type === "link" ? `link ${String(mark.attrs?.href)}` : mark.type
        )
      );
      for (const [name, start] of open) {
        if (!held.has(name)) {
          marks.push([name, start, at]);
          open.delete(name);
        }
      }
      for (const name of held) if (!open.has(name)) open.set(name, at);
      text +=
        child.type === "text" ? (child.text ?? "") : child.type === "hardbreak" ? "\n" : "\uFFFC";
    }
    const end = [...text].length;
    for (const [name, start] of open) marks.push([name, start, end]);
    marks.sort((a, b) => (a[0] < b[0] ? -1 : a[0] > b[0] ? 1 : a[1] - b[1]));
    out.push({ text, marks });
  };
  walk(tree);
  return { blocks: shape.join(" "), readings: out };
}

// ---------------------------------------------------------------------------------------------
// The rules of kind (b). Each names one requirement of the spec and is the only way a
// difference is of kind (b).

const R3_SPACES = /^[\t\u00a0\u3000\ufeff]|[\t\u00a0\u3000\ufeff]$/u;
const ASTRAL = /^[\u{10000}-\u{10ffff}]|[\u{10000}-\u{10ffff}]$/u;
const LETTER = /\p{L}/u;
const PUNCTUATION = /^[\p{P}\p{S}]|[\p{P}\p{S}]$/u;
const DELIMITERS_ONLY = /^[*_~`\\]+$/;
/** A hard break (a backslash or two spaces before the line feed), then a line opening `</ `
 *  and a letter. */
const LATER_LINE_CLOSER = /(?:\\| {2,})\r?\n[ \t]*<\/ [A-Za-z]/;

function delimiterMarks(node: JSONNode): string[] {
  return (node.marks ?? [])
    .filter((mark) => DELIMITER_MARKS[mark.type])
    .map((mark) => stableJSON(mark));
}

/** The requirement whose writer repair keeps `tree`'s marks: the first of R4, R3, R1, R5 and R2
 *  whose shape a paragraph of the tree holds, or undefined. */
function writerRequirement(tree: JSONNode): string | undefined {
  const found = new Set<string>();
  const walk = (node: JSONNode) => {
    const children = node.content ?? [];
    children.forEach((child, index) => {
      if (child.type !== "text") return;
      const marks = delimiterMarks(child);
      if (marks.length === 0) return;
      const text = child.text ?? "";
      const before = children[index - 1];
      const after = children[index + 1];
      if (index === 0 && text.startsWith(" ")) found.add("R4 leading spaces stay with their mark");
      if (R3_SPACES.test(text)) found.add("R3 U+0009, U+00A0, U+3000 or U+FEFF at a mark's edge");
      const beforeText = before?.type === "text" ? (before.text ?? "") : "";
      const afterText = after?.type === "text" ? (after.text ?? "") : "";
      const letterBefore = LETTER.test([...beforeText].at(-1) ?? "");
      const letterAfter = LETTER.test([...afterText][0] ?? "");
      if (
        ASTRAL.test(text) ||
        ASTRAL.test([...beforeText].at(-1) ?? "") ||
        ASTRAL.test([...afterText][0] ?? "") ||
        (PUNCTUATION.test([...text][0] ?? "") &&
          letterBefore &&
          delimiterMarks(before ?? { type: "" }).length === 0)
      ) {
        found.add(
          "R1 a run that starts or ends with punctuation or an astral symbol beside a letter"
        );
      }
      const neighbourMarks = [before, after].filter((other) => other?.type === "text");
      const touching = neighbourMarks.some((other) => {
        const otherMarks = delimiterMarks(other as JSONNode);
        return otherMarks.length > 0 && stableJSON(otherMarks) !== stableJSON(marks);
      });
      if (touching || DELIMITERS_ONLY.test(text)) {
        found.add("R5 touching or nested marks, or a mark over a delimiter alone");
      }
      const underscore = (child.marks ?? []).some((mark) => mark.attrs?.marker === "_");
      const strike = (child.marks ?? []).some((mark) => mark.type === "strike_through");
      if ((underscore && (letterBefore || letterAfter)) || (strike && PUNCTUATION.test(text))) {
        found.add("R2 a mark held with _ inside a word, or a strikethrough beside punctuation");
      }
    });
    for (const child of children) walk(child);
  };
  walk(tree);
  for (const prefix of ["R4", "R3", "R1", "R5", "R2"]) {
    const rule = [...found].find((name) => name.startsWith(prefix));
    if (rule) return rule;
  }
  return undefined;
}

/** The kind (b) rule a writing difference falls under, given the tree written and both sides'
 *  read-backs, each canonical with ids and markers dropped; undefined where none does. */
function writerRule(
  written: JSONNode,
  reference?: JSONNode,
  candidate?: JSONNode
): string | undefined {
  if (!candidate) return undefined;
  const target = stableJSON(written);
  const candidateKeeps = stableJSON(candidate) === target;
  const referenceKeeps = reference !== undefined && stableJSON(reference) === target;
  // R2: the writer writes no character as a reference its reader decodes as U+FFFD.
  const replaced =
    reference !== undefined &&
    readings(reference).readings.some((reading) => reading.text.includes("\uFFFD")) &&
    !readings(written).readings.some((reading) => reading.text.includes("\uFFFD"));
  const fffd = "R2 no character written as a reference that reads as U+FFFD";
  if (candidateKeeps && !referenceKeeps) {
    if (replaced) return fffd;
    const requirement = writerRequirement(written);
    return requirement ? `writer keeps what the base loses: ${requirement}` : undefined;
  }
  return undefined;
}

/** The kind (b) rule under which a write's refusal at the base is gone: the base's writer
 *  misreads the tree (its read-back check refuses it) and the candidate's writing reads back as
 *  the tree, where one of the writer rules names the base's loss. */
function writeCheckRule(reference: DumpRecord, candidate: DumpRecord): string | undefined {
  const tree = candidate.reads?.parse?.tree;
  const back = candidate.write?.read_back?.tree;
  if (!tree || !back) return undefined;
  const options = { dropIds: true, dropMarker: true };
  const rule = writerRule(
    canonical(writtenMarksOnly(tree), options),
    reference.write?.read_back?.tree
      ? canonical(reference.write.read_back.tree, options)
      : undefined,
    canonical(back, options)
  );
  return rule ? `the write's read-back check passes: ${rule}` : undefined;
}

/** R7: a later line `</ tag` after a hard break is text, where the base refuses it or reads it
 *  otherwise. */
function laterLineRule(input: Input, candidate: Read): string | undefined {
  if (input.md === undefined || !LATER_LINE_CLOSER.test(input.md) || !candidate.tree)
    return undefined;
  let found = false;
  const walk = (node: JSONNode) => {
    (node.content ?? []).forEach((child, index) => {
      const next = node.content?.[index + 1];
      if (
        child.type === "hardbreak" &&
        next?.type === "text" &&
        /^[ \t]*<\/ /.test(next.text ?? "")
      ) {
        found = true;
      }
      walk(child);
    });
  };
  walk(candidate.tree);
  return found ? "R7 a later line `</ tag` after a hard break is text" : undefined;
}

// ---------------------------------------------------------------------------------------------
// Kind (a): a backslash escape against a character reference of the same character.

const NAMED: Record<string, string> = {
  amp: "&",
  lt: "<",
  gt: ">",
  quot: '"',
  apos: "'",
  nbsp: "\u00a0",
};
const ASCII_PUNCTUATION = /[!-/:-@[-`{-~]/;

/** A place of a writing: a backslash escape, a character reference or a character as it is, each
 *  standing for one character (`char`), or an empty link `[]()`, which stands for none: the writer
 *  puts one between two characters that must read apart (packages/proof-editor/src/empty-links.ts),
 *  and escapes every bracket of its text. */
interface Token {
  kind: "escape" | "reference" | "literal" | "empty-link";
  char: string;
  text: string;
}

function tokens(markdown: string): Token[] {
  const out: Token[] = [];
  const reference = /^&(?:#(\d{1,7})|#[xX]([0-9A-Fa-f]{1,6})|([A-Za-z][A-Za-z0-9]{0,31}));/;
  let at = 0;
  while (at < markdown.length) {
    const char = markdown[at] as string;
    const next = markdown[at + 1];
    if (markdown.startsWith("[]()", at)) {
      out.push({ kind: "empty-link", char: "", text: "[]()" });
      at += 4;
      continue;
    }
    if (char === "\\" && next !== undefined && ASCII_PUNCTUATION.test(next)) {
      out.push({ kind: "escape", char: next, text: `\\${next}` });
      at += 2;
      continue;
    }
    const match = char === "&" ? reference.exec(markdown.slice(at, at + 40)) : null;
    if (match) {
      const point = match[1]
        ? Number(match[1])
        : match[2]
          ? Number.parseInt(match[2], 16)
          : undefined;
      const decoded =
        point === undefined
          ? NAMED[match[3] ?? ""]
          : point > 0 && point <= 0x10ffff
            ? String.fromCodePoint(point)
            : "\uFFFD";
      if (decoded !== undefined) {
        out.push({ kind: "reference", char: decoded, text: match[0] });
        at += match[0].length;
        continue;
      }
    }
    const point = String.fromCodePoint(markdown.codePointAt(at) ?? 0);
    out.push({ kind: "literal", char: point, text: point });
    at += point.length;
  }
  return out;
}

/** The kind of a run of tokens one writing holds where the other holds nothing. */
function tokenRunKind(run: Token[]): string {
  if (run.every((token) => token.kind === "literal" && /\s/u.test(token.char))) return "whitespace";
  const kinds = new Set(run.map((token) => token.kind));
  return kinds.size === 1 ? ([...kinds][0] as string) : "mixed";
}

/** How two writings of one tree differ, as the sorted set of their differing places' shapes,
 *  after the writings' common start and end: "escape/reference" for the candidate's backslash
 *  escape against the reference's character reference of the same character (and likewise for
 *  the other pairs of a backslash escape, a character reference and the character itself),
 *  "whitespace" for spaces, tabs and line feeds alone, "+kind" and "-kind" for what the candidate
 *  adds or drops, "rewritten" for any other place, and "too long to align" where the middle the
 *  two writings differ in is too long to diff. */
function spelling(reference: string, candidate: string): string {
  const left = tokens(reference);
  const right = tokens(candidate);
  let start = 0;
  while (start < left.length && start < right.length && left[start]?.text === right[start]?.text)
    start++;
  let end = 0;
  while (
    end < left.length - start &&
    end < right.length - start &&
    left[left.length - 1 - end]?.text === right[right.length - 1 - end]?.text
  ) {
    end++;
  }
  const a = left.slice(start, left.length - end);
  const b = right.slice(start, right.length - end);
  if (a.length * b.length > 4_000_000) return "too long to align";
  // The longest common subsequence of the two middles, by token text.
  const width = b.length + 1;
  const table = new Uint32Array((a.length + 1) * width);
  for (let i = a.length - 1; i >= 0; i--) {
    for (let j = b.length - 1; j >= 0; j--) {
      table[i * width + j] =
        a[i]?.text === b[j]?.text
          ? (table[(i + 1) * width + j + 1] as number) + 1
          : Math.max(table[(i + 1) * width + j] as number, table[i * width + j + 1] as number);
    }
  }
  const shapes = new Set<string>();
  let i = 0;
  let j = 0;
  let dropped: Token[] = [];
  let added: Token[] = [];
  const flush = () => {
    if (dropped.length === 0 && added.length === 0) return;
    if (
      dropped.length === added.length &&
      dropped.every((token, index) => token.char === added[index]?.char)
    ) {
      dropped.forEach((token, index) => {
        shapes.add(`${added[index]?.kind}/${token.kind}`);
      });
    } else if (added.length === 0) {
      shapes.add(`-${tokenRunKind(dropped)}`);
    } else if (dropped.length === 0) {
      shapes.add(`+${tokenRunKind(added)}`);
    } else if (tokenRunKind(dropped) === "whitespace" && tokenRunKind(added) === "whitespace") {
      shapes.add("whitespace");
    } else {
      shapes.add("rewritten");
    }
    dropped = [];
    added = [];
  };
  while (i < a.length || j < b.length) {
    if (i < a.length && j < b.length && a[i]?.text === b[j]?.text) {
      flush();
      i++;
      j++;
    } else if (
      j >= b.length ||
      (i < a.length &&
        (table[(i + 1) * width + j] as number) >= (table[i * width + j + 1] as number))
    ) {
      dropped.push(a[i++] as Token);
    } else {
      added.push(b[j++] as Token);
    }
  }
  flush();
  return [...shapes].sort().join(",");
}

// ---------------------------------------------------------------------------------------------
// Named classes of kind (c): a difference a caller sees, recognized on the two answers.

/** A tree the base's writer of a client-built tree (RenderBuiltTree) refuses as past the document
 *  bound, and the candidate writes within that bound. */
const FITTING_WRITE =
  "refusal ErrRenderTooLarge became none: the candidate's writing fits the document bound";

/** A display read the base made by reading each top-level block alone after its whole read refused
 *  a block, where the candidate draws the whole text literal: the engine rereads spans only where
 *  its whole read meets a misplaced typed block or a refused link definition, and the server draws
 *  any other refusal as the text's literal lines (engine_display.go, readForDisplay). */
const LITERAL_DISPLAY =
  "display: the whole text drawn literal where the base read its blocks alone";

/** A delimiter run beside U+FEFF that the candidate reads as flanking and the base does not: the
 *  editor's parser counts U+FEFF as whitespace (JavaScript's `\s`), goldmark as neither whitespace
 *  nor punctuation, so an `_` run after it opens only for the editor. */
const FEFF_FLANKING =
  "mark: a delimiter run beside U+FEFF the candidate reads as flanking and the base as text";

/** A fenced code block whose info string holds a character reference: the candidate reads a code
 *  block in the decoded language where the base drew the fence's lines as paragraph text, since
 *  main refuses an info string that decodes and draws the refused block literal. */
const REFERENCE_FENCE =
  "node: a fence whose info string holds a character reference, code at the candidate and text at the base";

/** Whether `candidate` marks a run with U+FEFF right outside one of its edges where `reference`
 *  holds that run as text between delimiters, the U+FEFF on the same side; both canonical. */
function feffFlanking(reference: JSONNode, candidate: JSONNode): boolean {
  const held = readings(reference).readings.map((reading) => reading.text);
  return readings(candidate).readings.some(({ text, marks }) => {
    const points = [...text];
    return marks.some(([name, from, to]) => {
      if (!DELIMITER_MARKS[name]) return false;
      const run = points
        .slice(from, to)
        .join("")
        .replace(/[\\^$.*+?()[\]{}|]/g, "\\$&");
      let pattern: RegExp | undefined;
      if (points[from - 1] === "\uFEFF") pattern = new RegExp(`\uFEFF[*_~]+${run}[*_~]+`, "u");
      else if (points[to] === "\uFEFF") pattern = new RegExp(`[*_~]+${run}[*_~]+\uFEFF`, "u");
      return pattern !== undefined && held.some((each) => pattern.test(each));
    });
  });
}

/** A fence line of a textblock's text: container markers, three or more backticks or tildes, and
 *  the first word of the info string. */
const FENCE_LINE = /^(?:[ \t>*+-]|\d+[.)])*(?:`{3,}|~{3,})[ \t]*([^\s`]+)/u;
const CHARACTER_REFERENCE = /&(?:#\d{1,7}|#[xX][0-9A-Fa-f]{1,6}|[A-Za-z][A-Za-z0-9]{1,31});/u;

/** Whether `candidate` holds a code block whose language is the first info word of a fence line
 *  that `reference` holds as text, that word holding a character reference and each reference
 *  read as one character; both canonical. */
function referenceFence(reference: JSONNode, candidate: JSONNode): boolean {
  const languages: string[] = [];
  const walk = (node: JSONNode) => {
    const language = node.attrs?.language;
    if (node.type === "code_block" && typeof language === "string" && language !== "") {
      languages.push(language);
    }
    for (const child of node.content ?? []) walk(child);
  };
  walk(candidate);
  if (languages.length === 0) return false;
  return readings(reference).readings.some(({ text }) =>
    text.split("\n").some((line) => {
      const word = FENCE_LINE.exec(line)?.[1];
      if (word === undefined || !CHARACTER_REFERENCE.test(word)) return false;
      const pieces = word
        .split(CHARACTER_REFERENCE)
        .map((piece) => piece.replace(/[\\^$.*+?()[\]{}|]/g, "\\$&"));
      const decoded = new RegExp(`^${pieces.join(".")}$`, "u");
      return languages.some((language) => decoded.test(language));
    })
  );
}

/** The built-tree write's answers (write:built_tree): FITTING_WRITE where the base refuses with
 *  ErrRenderTooLarge and the candidate writes, its writing `written` within the document bound. */
function compareBuiltTree(reference?: Fact, candidate?: Fact, written?: string): Outcome {
  if (
    reference?.refusal?.classes?.includes("ErrRenderTooLarge") &&
    candidate !== undefined &&
    candidate.refusal === undefined &&
    candidate.unsupported === undefined &&
    written !== undefined &&
    Buffer.byteLength(written, "utf8") <= STORE_LIMIT
  ) {
    return { kind: "c", class: FITTING_WRITE };
  }
  return compareFacts(reference, candidate);
}

/** The tree the server draws a text it cannot read as (engine_display.go, literalDocument): the
 *  text with line feeds alone, U+FFFD for each U+0000 and no leading byte order mark, a paragraph
 *  for each part between blank lines, its lines joined by hard breaks. */
function literalDisplay(markdown: string): JSONNode {
  const text = markdown
    .replace(/\r\n?/g, "\n")
    .replaceAll("\0", "\uFFFD")
    .replace(/^\uFEFF/, "");
  const content: JSONNode[] = [];
  let lines: string[] = [];
  for (const line of [...text.split("\n"), ""]) {
    if (line.replace(/[ \t]/g, "") !== "") {
      lines.push(line);
      continue;
    }
    if (lines.length === 0) continue;
    content.push({
      type: "paragraph",
      content: lines.flatMap((each, index): JSONNode[] => [
        ...(index > 0 ? [{ type: "hardbreak", attrs: { isInline: false } }] : []),
        { type: "text", text: each },
      ]),
    });
    lines = [];
  }
  return { type: "doc", content: content.length > 0 ? content : [{ type: "paragraph" }] };
}

// ---------------------------------------------------------------------------------------------
// The comparison of one input.

/** A refusal's class. In a counts-only report it is the refusal's kind alone (closed.ts,
 *  closedRefusal: sentinel errors, else the Go error type, never the message). Otherwise it is
 *  pmdoc's sentinel errors where it names any, else its message with every quoted part and
 *  number taken out and cut short, so refusals of one rule share a class. */
function refusalClass(refusal: Refusal): string {
  if (countsOnly) return closedRefusal(refusal);
  if (refusal.panic) return "panic";
  if (refusal.classes && refusal.classes.length > 0) return refusal.classes.join("+");
  const general = refusal.message
    .replace(/"[^"]*"|'[^']*'|`[^`]*`|“[^”]*”/g, "…")
    .replace(/\d+/g, "N");
  return general.length > 90 ? `${general.slice(0, 90)}…` : general;
}

function compareRefusals(reference: Refusal, candidate: Refusal): Outcome {
  if (stage === 1) return EQUAL;
  if (refusalClass(reference) === refusalClass(candidate)) return EQUAL;
  return {
    kind: "c",
    class: `refusal ${refusalClass(reference)} became ${refusalClass(candidate)}`,
  };
}

/** `blocksAlone` is whether the base's display read that answers `reference` read the text's
 *  blocks alone (LITERAL_DISPLAY). */
function compareReads(
  input: Input,
  reference?: Read,
  candidate?: Read,
  writeCheck?: string,
  blocksAlone = false
): Outcome {
  if (!reference) return { uncompared: "the base gives no answer" };
  if (!candidate) return { uncompared: `the ${stage === 1 ? "engine" : "head"} gives no answer` };
  if (candidate.unsupported) return { uncompared: candidate.unsupported };
  if (reference.refusal && candidate.refusal)
    return compareRefusals(reference.refusal, candidate.refusal);
  const rule = laterLineRule(input, candidate);
  if (reference.refusal) {
    if (rule) return { kind: "b", class: rule };
    const misread = (reference.refusal.classes ?? []).some(
      (name) => name === "ErrMisreadRendering" || name === "ErrRenderingRefused"
    );
    if (misread && writeCheck) return { kind: "b", class: writeCheck };
    return {
      kind: "c",
      class: `the base refuses (${refusalClass(reference.refusal)}), the candidate reads`,
    };
  }
  if (candidate.refusal) {
    if (blocksAlone) return { kind: "c", class: LITERAL_DISPLAY };
    return {
      kind: "c",
      class: `the candidate refuses (${refusalClass(candidate.refusal)}), the base reads`,
    };
  }
  const left = canonical(reference.tree as JSONNode);
  const right = canonical(candidate.tree as JSONNode);
  const shape = treeDifference(left, right);
  if (shape === undefined) return EQUAL;
  if (
    blocksAlone &&
    input.md !== undefined &&
    stableJSON(right) === stableJSON(canonical(literalDisplay(input.md)))
  ) {
    return { kind: "c", class: LITERAL_DISPLAY };
  }
  if (rule) return { kind: "b", class: rule };
  if (feffFlanking(left, right)) return { kind: "c", class: FEFF_FLANKING };
  if (referenceFence(left, right)) return { kind: "c", class: REFERENCE_FENCE };
  if (input.md?.includes("\r")) {
    const places = crlfPlaces(left, right);
    if (places) return { kind: "c", class: crlfClass(places[0] as CrlfPosition) };
  }
  return { kind: "c", class: shape };
}

function compareFacts(reference?: Fact, candidate?: Fact): Outcome {
  if (!reference) return { uncompared: "the base gives no answer" };
  if (!candidate) return { uncompared: `the ${stage === 1 ? "engine" : "head"} gives no answer` };
  if (candidate.unsupported) return { uncompared: candidate.unsupported };
  if (reference.refusal && candidate.refusal)
    return compareRefusals(reference.refusal, candidate.refusal);
  if (reference.refusal)
    return { kind: "c", class: `the base refuses (${refusalClass(reference.refusal)})` };
  if (candidate.refusal)
    return { kind: "c", class: `the candidate refuses (${refusalClass(candidate.refusal)})` };
  const left = JSON.parse(JSON.stringify(reference.value ?? null).replace(MINTED, "minted"));
  const right = JSON.parse(JSON.stringify(candidate.value ?? null).replace(MINTED, "minted"));
  if (stableJSON(left) === stableJSON(right)) return EQUAL;
  const path = differingPath(left, right);
  const label = path.length > 0 ? `value differs: ${path.join(".")}` : "value differs";
  return { kind: "c", class: label };
}

/** The object keys on the way to the first place two JSON values differ, array indexes passed
 *  over: the field of a source fact that changed. */
function differingPath(left: unknown, right: unknown): string[] {
  if (Array.isArray(left) && Array.isArray(right)) {
    for (let index = 0; index < Math.min(left.length, right.length); index++) {
      if (stableJSON(left[index]) !== stableJSON(right[index])) {
        return differingPath(left[index], right[index]);
      }
    }
    return [];
  }
  if (left === null || right === null || typeof left !== "object" || typeof right !== "object") {
    return [];
  }
  const leftObject = left as Record<string, unknown>;
  const rightObject = right as Record<string, unknown>;
  const keys = [...new Set([...Object.keys(leftObject), ...Object.keys(rightObject)])].sort();
  for (const key of keys) {
    if (stableJSON(leftObject[key]) !== stableJSON(rightObject[key])) {
      return [key, ...differingPath(leftObject[key], rightObject[key])];
    }
  }
  return [];
}

/** The display JSON (pmdoc's DisplayJSON) against the engine's display read of the same mode. */
function compareDisplayJSON(
  input: Input,
  reference: Fact | undefined,
  candidate: Read | undefined,
  blocksAlone: boolean
): Outcome {
  if (!reference) return { uncompared: "the base gives no answer" };
  const tree = reference.value as JSONNode | null;
  if (tree === null || tree === undefined) {
    return candidate?.tree && (candidate.tree.content ?? []).length > 0
      ? { kind: "c", class: "the base writes no display JSON" }
      : EQUAL;
  }
  return compareReads(input, { tree }, candidate, undefined, blocksAlone);
}

/** Two revisions' display JSON (stage 2): the trees, and then their encoding. */
function compareDisplayJSONs(
  input: Input,
  reference: Fact | undefined,
  candidate: Fact | undefined,
  blocksAlone: boolean
): Outcome {
  if (!reference) return { uncompared: "the base gives no answer" };
  if (!candidate) return { uncompared: "the head gives no answer" };
  const left = reference.value as JSONNode | null | undefined;
  const right = candidate.value as JSONNode | null | undefined;
  if (!left || !right) {
    if (!left && !right) return EQUAL;
    return { kind: "c", class: `the ${left ? "candidate" : "base"} writes no display JSON` };
  }
  const trees = compareReads(input, { tree: left }, { tree: right }, undefined, blocksAlone);
  if (!("equal" in trees)) return trees;
  return stableJSON(left) === stableJSON(right)
    ? EQUAL
    : { kind: "c", class: "encoding differs, trees equal" };
}

/** Each identified block's id and type, in order, from a writing's offsets fact: pmdoc's
 *  {offsets: [{ID, Type, ...}]} or the engine's [{ID, Type, ...}]; undefined where the writing
 *  gives none (a refusal, or an engine with no offsets). */
function identifiedBlocks(fact: Fact | undefined): string[] | undefined {
  const value = fact?.value;
  let offsets: unknown = value;
  if (value !== null && typeof value === "object" && "offsets" in value) offsets = value.offsets;
  if (offsets === null || offsets === undefined) return value === undefined ? undefined : [];
  if (!Array.isArray(offsets)) return undefined;
  return offsets.map((offset) => `${String(offset?.ID).replace(MINTED, "minted")} ${offset?.Type}`);
}

/** Whether a spelling difference meets every condition of the pending kind (a) rule: both
 *  writings read back as the same tree, markers and ids included; neither writing, nor its
 *  read-back, is refused; each block the base's writing identifies is identified in the same
 *  order, with its type, in the candidate's offsets; and writing the candidate's read-back again
 *  gives the candidate's bytes. A condition the dumps cannot show (the engine gives no offsets
 *  for a writing that identifies blocks) fails it, so such a difference stays kind (c). */
function pendingSpelling(reference: Write, candidate: Write): boolean {
  const left = reference.read_back?.tree;
  const right = candidate.read_back?.tree;
  if (!left || !right || reference.refusal || candidate.refusal) return false;
  if (stableJSON(canonical(left)) !== stableJSON(canonical(right))) return false;
  if (candidate.rewrites_same !== true) return false;
  const identified = identifiedBlocks(reference.facts?.offsets);
  if (identified === undefined) return false;
  if (identified.length === 0) return true;
  const located = identifiedBlocks(candidate.facts?.offsets);
  return located !== undefined && stableJSON(located) === stableJSON(identified);
}

function compareWrites(written: JSONNode | undefined, reference?: Write, candidate?: Write) {
  const outcomes: [string, Outcome][] = [];
  if (!reference || !candidate) {
    const reason = !reference ? "the base writes nothing" : "the candidate writes nothing";
    outcomes.push(["write:markdown", { uncompared: reason }]);
    return outcomes;
  }
  if (reference.refusal || candidate.refusal) {
    if (reference.refusal && candidate.refusal) {
      outcomes.push(["write:markdown", compareRefusals(reference.refusal, candidate.refusal)]);
    } else {
      const which = reference.refusal
        ? "the base refuses to write"
        : "the candidate refuses to write";
      outcomes.push(["write:markdown", { kind: "c", class: which }]);
    }
    return outcomes;
  }
  const backOptions = { dropIds: true, dropMarker: true };
  const referenceBack = reference.read_back?.tree
    ? canonical(reference.read_back.tree, backOptions)
    : undefined;
  const candidateBack = candidate.read_back?.tree
    ? canonical(candidate.read_back.tree, backOptions)
    : undefined;
  const target = written ? canonical(writtenMarksOnly(written), backOptions) : undefined;
  const rule = target ? writerRule(target, referenceBack, candidateBack) : undefined;
  const backsEqual =
    referenceBack !== undefined &&
    candidateBack !== undefined &&
    stableJSON(referenceBack) === stableJSON(candidateBack);
  const markdownLeft = (reference.markdown ?? "").replace(MINTED, "minted");
  const markdownRight = (candidate.markdown ?? "").replace(MINTED, "minted");
  if (markdownLeft === markdownRight) {
    outcomes.push(["write:markdown", EQUAL]);
  } else if (backsEqual) {
    const shape = spelling(markdownLeft, markdownRight);
    let outcome: Outcome = { kind: "c", class: `spelling, read-backs equal: ${shape}` };
    if (shape === "escape/reference") {
      outcome = { kind: "a", class: "escape where the base writes a character reference" };
    } else if (pendingSpelling(reference, candidate)) {
      outcome = { kind: "pending", class: `spelling under the pending kind (a) rule: ${shape}` };
    }
    outcomes.push(["write:markdown", outcome]);
  } else {
    outcomes.push([
      "write:markdown",
      rule ? { kind: "b", class: rule } : { kind: "c", class: "bytes differ, read-backs differ" },
    ]);
  }
  const backReference = reference.read_back;
  const backCandidate = candidate.read_back;
  if (backReference?.tree && backCandidate?.tree && !backsEqual) {
    const shape = treeDifference(referenceBack as JSONNode, candidateBack as JSONNode) ?? "differs";
    outcomes.push([
      "write:read_back",
      rule ? { kind: "b", class: rule } : { kind: "c", class: shape },
    ]);
  } else if (backReference?.refusal || backCandidate?.refusal) {
    const both = backReference?.refusal && backCandidate?.refusal;
    outcomes.push([
      "write:read_back",
      both
        ? EQUAL
        : {
            kind: "c",
            class: backReference?.refusal
              ? "the base's writing does not read back"
              : "the candidate's writing does not read back",
          },
    ]);
  } else {
    outcomes.push(["write:read_back", EQUAL]);
  }
  const names = new Set([
    ...Object.keys(reference.facts ?? {}),
    ...Object.keys(candidate.facts ?? {}),
  ]);
  for (const name of [...names].sort()) {
    let left = reference.facts?.[name];
    let right = candidate.facts?.[name];
    if (name === "built_tree") {
      outcomes.push([`write:${name}`, compareBuiltTree(left, right, candidate.markdown)]);
      continue;
    }
    if (
      stage === 1 &&
      name === "offsets" &&
      left?.value !== null &&
      typeof left?.value === "object" &&
      "offsets" in left.value &&
      (Array.isArray(left.value.offsets) || left.value.offsets === null)
    ) {
      // Offsets index each side's own writing, so where the bytes differ (a difference
      // write:markdown counts) they are not comparable.
      if (markdownLeft !== markdownRight) {
        outcomes.push([
          `write:${name}`,
          { uncompared: "the writings differ, so their offsets index different bytes" },
        ]);
        continue;
      }
      // The engine answers each identified block's id, type and span, and not the attributes its
      // opening line wrote; it also identifies block types pmdoc's writer never identifies (list
      // items), which the stage-2 run compares through pmdoc's own offsets. So stage 1 compares
      // the id, type and span of the block types the base identifies; pmdoc's null is none.
      const offsets = (left.value.offsets ?? []) as {
        ID: unknown;
        Type: string;
        From: number;
        To: number;
      }[];
      const types = new Set(offsets.map((offset) => offset.Type));
      left = { value: offsets.map(({ ID, Type, From, To }) => ({ ID, Type, From, To })) };
      if (Array.isArray(right?.value)) {
        right = {
          value: (right.value as { Type: string }[]).filter((offset) => types.has(offset.Type)),
        };
      }
    }
    outcomes.push([`write:${name}`, compareFacts(left, right)]);
  }
  return outcomes;
}

function compareRecord(
  input: Input,
  reference: DumpRecord,
  candidate: DumpRecord
): [string, Outcome][] {
  const outcomes: [string, Outcome][] = [];
  if (input.md === undefined) {
    if (reference.decode) {
      outcomes.push([
        "decode",
        candidate.decode
          ? EQUAL
          : {
              kind: "c",
              class: `the base cannot take the tree (${refusalClass(reference.decode)})`,
            },
      ]);
      return outcomes;
    }
    if (candidate.decode) {
      outcomes.push(["decode", { kind: "c", class: "the candidate cannot take the tree" }]);
      return outcomes;
    }
    outcomes.push(...compareWrites(input.tree, reference.write, candidate.write));
    return outcomes;
  }
  const readNames = new Set([
    ...Object.keys(reference.reads ?? {}),
    ...Object.keys(candidate.reads ?? {}),
  ]);
  const alone = reference.facts?.display_blocks_alone?.value as Record<string, boolean> | undefined;
  const blocksAlone = (mode: string) => alone?.[mode] === true;
  for (const name of [...readNames].sort()) {
    const writeCheck = name.startsWith("written")
      ? writeCheckRule(reference, candidate)
      : undefined;
    outcomes.push([
      `read:${name}`,
      compareReads(
        input,
        reference.reads?.[name],
        candidate.reads?.[name],
        writeCheck,
        name.startsWith("display_") && blocksAlone(name.slice("display_".length))
      ),
    ]);
  }
  const factNames = new Set(
    [...Object.keys(reference.facts ?? {}), ...Object.keys(candidate.facts ?? {})].filter(
      (name) => !CLASS_FACTS.has(name)
    )
  );
  for (const name of [...factNames].sort()) {
    const field = `fact:${name}`;
    if (stage === 1 && name.startsWith("display_json_")) {
      const mode = name.slice("display_json_".length);
      outcomes.push([
        field,
        compareDisplayJSON(
          input,
          reference.facts?.[name],
          candidate.reads?.[`display_${mode}`],
          blocksAlone(mode)
        ),
      ]);
    } else if (stage === 1 && !candidate.facts?.[name]) {
      outcomes.push([field, { uncompared: "the engine gives no such fact" }]);
    } else if (name.startsWith("display_json_")) {
      outcomes.push([
        field,
        compareDisplayJSONs(
          input,
          reference.facts?.[name],
          candidate.facts?.[name],
          blocksAlone(name.slice("display_json_".length))
        ),
      ]);
    } else {
      let outcome = compareFacts(reference.facts?.[name], candidate.facts?.[name]);
      // A search snippet's cut follows the whole text's reading, so a snippet of a text whose
      // display trees differ by REFERENCE_FENCE differs by it.
      if (name.includes("snippet") && "kind" in outcome) {
        const left = reference.reads?.display_latest?.tree;
        const right = candidate.reads?.display_latest?.tree;
        if (left && right && referenceFence(canonical(left), canonical(right))) {
          outcome = { kind: "c", class: REFERENCE_FENCE };
        }
      }
      if (
        "kind" in outcome &&
        loneCrFact(
          input.md,
          name,
          reference.facts?.lone_cr_lf_form?.value,
          candidate.facts?.lone_cr_lf_form?.value
        )
      ) {
        outcome = { kind: "c", class: LONE_CR_CLASS };
      }
      outcomes.push([field, outcome]);
    }
  }
  const leftParse = reference.reads?.parse?.tree;
  const rightParse = candidate.reads?.parse?.tree;
  if (
    leftParse &&
    rightParse &&
    stableJSON(canonical(leftParse)) === stableJSON(canonical(rightParse))
  ) {
    outcomes.push(...compareWrites(leftParse, reference.write, candidate.write));
  } else {
    outcomes.push(["write:markdown", { uncompared: "the readings differ or refuse" }]);
  }
  return outcomes;
}

// ---------------------------------------------------------------------------------------------
// The run.

/** The input class an input's source counts under: a test file's inputs count under their
 *  language's test class (collect-inputs.ts writes each file's count to sources.tsv). */
function inputClass(source: string): string {
  const parts = source.split(":");
  return source.startsWith("tests:") ? parts.slice(0, 2).join(":") : source;
}

interface ClassEntry {
  count: number;
  example?: { size: number; id: string; source: string; input: string; field: string };
}

const counts = new Counts();
const classes = new Map<string, ClassEntry>();
const uncomparedReasons = new Map<string, number>();
const report = values.report && !countsOnly ? jsonlWriter(values.report) : undefined;
// --results-out: each input's RecordResult in a counts-only run, one line each in input order, so
// a production run adds them up across chunks (production.ts). It holds no text, tree or id.
const results =
  values["results-out"] && countsOnly ? jsonlWriter(values["results-out"]) : undefined;

/** The tree a parser read a stored text as: the whole-document read, or where that refuses the
 *  display read, which never refuses. */
function readTree(record: DumpRecord | undefined): JSONNode | undefined {
  return record?.reads?.parse?.tree ?? record?.reads?.display_latest?.tree;
}

/** A text's line-ending positions (crlf-positions.ts): where a read of pmdoc at the base keeps a
 *  CR that the candidate's read of the same policy reads as its LF form, and where the base
 *  engine's tree, where given, keeps one that the candidate's tree reads so; undefined where
 *  neither does. */
function lineEndingPositions(
  reference: DumpRecord,
  candidate: DumpRecord,
  baseEngine: DumpRecord | undefined
): { pmdoc: CrlfPosition[]; engine: CrlfPosition[] } | undefined {
  const pmdoc = new Set<CrlfPosition>();
  for (const [name, read] of Object.entries(reference.reads ?? {})) {
    const theirs = candidate.reads?.[name]?.tree;
    if (!read.tree || !theirs) continue;
    for (const position of crlfPresence(canonical(read.tree), canonical(theirs))) {
      pmdoc.add(position);
    }
  }
  const engineTree = readTree(baseEngine);
  const candidateTree = readTree(candidate);
  const engine =
    engineTree && candidateTree
      ? crlfPresence(canonical(engineTree), canonical(candidateTree))
      : [];
  if (pmdoc.size === 0 && engine.length === 0) return undefined;
  return { pmdoc: CRLF_POSITIONS.filter((position) => pmdoc.has(position)), engine };
}

/** The stored-text classes of a text in both parsers' trees at the base, and the head's writing of
 *  it where the head wrote one. */
function treeClasses(
  markdown: string,
  reference: DumpRecord,
  engineTree?: JSONNode,
  headWriting?: string
) {
  const pmdocTree = readTree(reference);
  const blockHtml = reference.reads?.parse?.refusal?.classes?.includes("ErrBlockHTML") ?? false;
  return {
    nel: {
      pmdoc: pmdocTree ? nelBoundaryRanges(pmdocTree) : [],
      engine: engineTree ? nelBoundaryRanges(engineTree) : [],
    },
    html: htmlAfterBreak(pmdocTree, engineTree),
    htmlBlockLine: htmlBlockLine(pmdocTree, engineTree),
    autolink: {
      pmdoc: autolinkEnds(markdown, pmdocTree),
      engine: autolinkEnds(markdown, engineTree),
    },
    tagAlone: tagAlone(blockHtml, pmdocTree, engineTree),
    brReplacement: holdsStandaloneBR(pmdocTree, engineTree)
      ? replacementConsequence(replacementReference?.edit, replacementCandidate?.edit)
      : undefined,
    tableRowLine: tableRowLine(markdown, pmdocTree, engineTree),
    ...tagClasses(pmdocTree, engineTree, headWriting),
    feffUnderscore: feffUnderscore(markdown, pmdocTree, engineTree),
    closingTagItem: closingTagListItem(pmdocTree, engineTree),
  };
}

/** Adds `outcomes`, one input's fields, to `result`, and in a full run to the classes, their
 *  examples and the report. */
function sortOutcomes(input: Input, outcomes: [string, Outcome][], result: RecordResult) {
  for (const [answer, outcome] of outcomes) {
    const field = countsOnly ? closedField(answer) : answer;
    if ("equal" in outcome) {
      result.outcomes.push([field, "equal"]);
      continue;
    }
    if ("uncompared" in outcome) {
      result.outcomes.push([field, "uncompared"]);
      const reason = `${field}: ${outcome.uncompared}`;
      uncomparedReasons.set(reason, (uncomparedReasons.get(reason) ?? 0) + 1);
      continue;
    }
    if (countsOnly) {
      const label = closedLabel(outcome.class, outcome.kind, vocabulary);
      result.outcomes.push([field, outcome.kind, label]);
      continue;
    }
    result.outcomes.push([field, outcome.kind]);
    const name = `(${outcome.kind}) ${field} | ${outcome.class}`;
    const entry = classes.get(name) ?? { count: 0 };
    entry.count++;
    const text = input.md ?? JSON.stringify(input.tree ?? input.op);
    if (!entry.example || text.length < entry.example.size) {
      entry.example = { size: text.length, id: input.id, source: input.source, input: text, field };
    }
    classes.set(name, entry);
    const { id, source } = input;
    report?.write({ id, source, field, kind: outcome.kind, class: outcome.class });
  }
}

/** A document-edit operation's outcome at one revision (ops/docs_dump_test.go). */
interface EditOutcome {
  refusal?: { types?: string[]; field?: string; panic?: boolean };
  tree?: JSONNode;
  markdown?: string;
}
interface EditRecord {
  id: string;
  edit?: EditOutcome;
}

/** What an operation did at one revision: its refusal's Go type and field, or a stored tree. */
function editKind(edit: EditOutcome): string {
  if (!edit.refusal) return "stores a tree";
  if (edit.refusal.panic) return "refuses (panic)";
  return `refuses (${[edit.refusal.types?.[0], edit.refusal.field].filter(Boolean).join(" ")})`;
}

/** An operation is compared by its outcome: its refusal or the tree it stores, and that tree's
 *  rendering. */
function compareEdit(reference?: EditOutcome, candidate?: EditOutcome): [string, Outcome][] {
  if (!reference) return [["edit:outcome", { uncompared: "the base gives no answer" }]];
  if (!candidate) {
    return [["edit:outcome", { uncompared: "the engine has no document-edit operation" }]];
  }
  if (reference.refusal || candidate.refusal) {
    const [left, right] = [editKind(reference), editKind(candidate)];
    const class_ = `the base ${left}, the candidate ${right}`;
    return [["edit:outcome", left === right ? EQUAL : { kind: "c", class: class_ }]];
  }
  const options = { dropIds: true };
  const left = canonicalTree(reference.tree as JSONNode, schema, options);
  const right = canonicalTree(candidate.tree as JSONNode, schema, options);
  const shape = treeDifference(left, right);
  const markdownSame = reference.markdown === candidate.markdown;
  return [
    ["edit:outcome", shape === undefined ? EQUAL : { kind: "c", class: `stored trees: ${shape}` }],
    ["edit:markdown", markdownSame ? EQUAL : { kind: "c", class: "stored renderings differ" }],
  ];
}

function replacementConsequence(left?: EditOutcome, right?: EditOutcome): ReplacementConsequence {
  if (!left || !right) return "uncompared";
  if (left.refusal && right.refusal) return "both-refuse";
  if (left.tree && right.tree) return "both-store";
  if (left.refusal && right.tree?.content?.some((node) => node.type === "paragraph")) {
    return "refusal-to-stored-paragraph";
  }
  if (right.refusal && left.tree?.content?.some((node) => node.type === "paragraph")) {
    return "stored-paragraph-to-refusal";
  }
  return "other";
}

interface DumpFiles {
  inputs: string;
  reference: string;
  candidate: string;
  browser?: string;
  specReference?: string;
  specCandidate?: string;
  cutReference?: string;
  cutCandidate?: string;
  docsReference?: string;
  docsCandidate?: string;
  /** Main's dump of the head's stored bytes of the texts the head stores otherwise
   *  (mixed-inputs.ts), keyed by id: a subset of the inputs, so not read line for line. */
  mixed?: string;
}

function compareSpecExtract(reference?: Fact, candidate?: Fact): Outcome {
  if (
    !reference ||
    !candidate ||
    reference.refusal ||
    candidate.refusal ||
    reference.unsupported ||
    candidate.unsupported
  ) {
    return compareFacts(reference, candidate);
  }
  return reference.value === candidate.value
    ? EQUAL
    : { kind: "c", class: "broker extract text differs" };
}

/** Compares one set of dumps of the same inputs, adding each input's result to the counts and
 *  to `results` where given. */
function compareFiles(files: DumpFiles, results?: ReturnType<typeof jsonlWriter>) {
  const inputs = records<Input>(files.inputs);
  const candidates = records<DumpRecord>(files.candidate);
  const browsers = files.browser ? records<DumpRecord>(files.browser) : undefined;
  const specReferences = files.specReference ? records<DumpRecord>(files.specReference) : undefined;
  const specCandidates = files.specCandidate ? records<DumpRecord>(files.specCandidate) : undefined;
  const cutReferences = files.cutReference
    ? records<BlockCutRecord>(files.cutReference)
    : undefined;
  const cutCandidates = files.cutCandidate
    ? records<BlockCutRecord>(files.cutCandidate)
    : undefined;
  const docsReferences = files.docsReference
    ? records<ControlledDocsRecord>(files.docsReference)
    : undefined;
  const docsCandidates = files.docsCandidate
    ? records<ControlledDocsRecord>(files.docsCandidate)
    : undefined;
  const mixed = files.mixed
    ? new Map([...records<DumpRecord>(files.mixed)].map((record) => [record.id, record]))
    : undefined;
  for (const reference of records<DumpRecord>(files.reference)) {
    const input = inputs.next().value as Input | undefined;
    const candidate = candidates.next().value as DumpRecord | undefined;
    const browser = browsers?.next().value as DumpRecord | undefined;
    const specReference = specReferences?.next().value as DumpRecord | undefined;
    const specCandidate = specCandidates?.next().value as DumpRecord | undefined;
    const cutReference = cutReferences?.next().value as BlockCutRecord | undefined;
    const cutCandidate = cutCandidates?.next().value as BlockCutRecord | undefined;
    const docReference = docsReferences?.next().value as ControlledDocsRecord | undefined;
    const docCandidate = docsCandidates?.next().value as ControlledDocsRecord | undefined;
    if (
      !input ||
      !candidate ||
      input.id !== reference.id ||
      candidate.id !== reference.id ||
      (browsers && browser?.id !== reference.id) ||
      (specReferences && specReference?.id !== reference.id) ||
      (specCandidates && specCandidate?.id !== reference.id) ||
      (cutReferences && cutReference?.id !== reference.id) ||
      (cutCandidates && cutCandidate?.id !== reference.id) ||
      (docsReferences && docReference?.id !== reference.id) ||
      (docsCandidates && docCandidate?.id !== reference.id)
    ) {
      console.error("compare: the dumps do not follow the inputs line for line");
      process.exit(1);
    }
    const group = countsOnly
      ? closedInputClass(inputClass(input.source))
      : inputClass(input.source);
    const result: RecordResult = { text: input.md !== undefined, outcomes: [] };
    // The engine's trees: the base engine's dump where one is given, else at stage 1 the
    // candidate.
    const engine = browsers ? browser : stage === 1 ? candidate : undefined;
    if (engine && input.md !== undefined) {
      Object.assign(
        result,
        treeClasses(input.md, reference, readTree(engine), candidate.write?.markdown)
      );
    }
    if (input.md !== undefined) {
      const fieldsOf = (record: DumpRecord): Record<string, FieldAnswer | undefined> => {
        const answers: Record<string, FieldAnswer | undefined> = {};
        for (const [policy, read] of Object.entries(record.reads ?? {})) {
          answers[countsOnly ? closedField(`read:${policy}`) : `read:${policy}`] = read;
        }
        for (const [name, fact] of Object.entries(record.facts ?? {})) {
          if (CLASS_FACTS.has(name)) continue;
          answers[countsOnly ? closedField(`fact:${name}`) : `fact:${name}`] = fact;
        }
        return answers;
      };
      const refusals = mainRefusals(fieldsOf(reference), fieldsOf(candidate), typedBlocks);
      if (refusals.length > 0) result.mainRefusals = refusals;
      const rendering = renderingOverLimit(
        input.md,
        reference.write?.markdown,
        candidate.write?.markdown
      );
      if (rendering) result.rendering = rendering;
      const mixedRecord = mixed?.get(input.id);
      if (mixedRecord) result.mixedBuild = mixedBuild(fieldsOf(reference), fieldsOf(mixedRecord));
      const fence = snippetFence(
        input.md,
        reference.facts?.code_ranges?.value,
        candidate.facts?.code_ranges?.value,
        reference.facts?.snippet_fence_hits?.value,
        candidate.facts?.snippet_fence_hits?.value
      );
      if (fence) result.snippetFence = fence;
      const slash = htmlSlashPositions(input.md, candidate.facts?.html_ranges?.value);
      if (slash?.length) result.htmlSlash = slash;
      if (input.md.includes("\r")) {
        const crlf = lineEndingPositions(reference, candidate, browser);
        if (crlf) result.crlf = crlf;
      }
    }
    const outcomes = compareRecord(input, reference, candidate);
    // The lone-CR census: a text with a lone CR whose LF form both sides answered, and the facts
    // of it in the class.
    if (
      input.md !== undefined &&
      holdsLoneCR(input.md) &&
      reference.facts?.lone_cr_lf_form?.value &&
      candidate.facts?.lone_cr_lf_form?.value
    ) {
      result.loneCr = LONE_CR_FACTS.filter((name) =>
        outcomes.some(
          ([field, outcome]) =>
            field === `fact:${name}` && "class" in outcome && outcome.class === LONE_CR_CLASS
        )
      );
    }
    if (input.md !== undefined && specReference) {
      outcomes.push([
        "fact:spec_extract",
        specCandidate
          ? compareSpecExtract(specReference.facts?.spec_extract, specCandidate.facts?.spec_extract)
          : { uncompared: "the head's broker extract was not run" },
      ]);
    }
    if (cutReference && cutCandidate) {
      const cuts = compareBlockCuts(cutReference, cutCandidate);
      result.blockCuts = cuts.counts;
      for (const [field, difference] of cuts.fields) {
        outcomes.push([field, difference === undefined ? EQUAL : { kind: "c", class: difference }]);
      }
    }
    if (!docsReferences && !docsCandidates) {
      result.controlledOutcomes = [
        ["controlled:rebuild_tree", "not run"],
        ["controlled:rebuild_markdown", "not run"],
        ["controlled:approval_carry", "not run"],
      ];
    }
    if ((result.dataProof || result.dataDispatch) && (docsReferences || docsCandidates)) {
      const rebuildReference = docReference?.rebuild_tree;
      const rebuildCandidate = docCandidate?.rebuild_tree;
      const controlled: RecordResult = { text: true, outcomes: [] };
      sortOutcomes(
        input,
        [
          [
            "controlled:rebuild_tree",
            compareReads(
              input,
              rebuildReference?.tree
                ? { tree: dropMintedIds(rebuildReference.tree, input.md as string) }
                : rebuildReference,
              rebuildCandidate?.tree
                ? { tree: dropMintedIds(rebuildCandidate.tree, input.md as string) }
                : rebuildCandidate
            ),
          ],
          [
            "controlled:rebuild_markdown",
            compareFacts(docReference?.rebuild_markdown, docCandidate?.rebuild_markdown),
          ],
          [
            "controlled:approval_carry",
            compareFacts(docReference?.approval_carry, docCandidate?.approval_carry),
          ],
        ],
        controlled
      );
      result.controlledOutcomes = controlled.outcomes;
    }
    sortOutcomes(input, outcomes, result);
    counts.add(group, result);
    results?.write(result);
  }
}

// --serve: the production read's long-lived comparison (serve.ts). Each request names one
// chunk's inputs, dumps and results file ({inputs, reference, candidate, browser, resultsOut}).
if (values.serve) {
  await serve((request) => {
    const writer = jsonlWriter(request.resultsOut as string);
    compareFiles(request as unknown as DumpFiles, writer);
    writer.close();
  });
  process.exit(0);
}

compareFiles(
  {
    inputs: values.inputs as string,
    reference: values.reference as string,
    candidate: values.candidate as string,
    browser: values.browser,
    specReference: values["spec-reference"],
    specCandidate: values["spec-candidate"],
    cutReference: values["cut-reference"],
    cutCandidate: values["cut-candidate"],
    docsReference: values["docs-reference"],
    docsCandidate: values["docs-candidate"],
    mixed: values.mixed,
  },
  results
);
if (values["ops-inputs"] && values["ops-reference"]) {
  const opsInputs = records<Input>(values["ops-inputs"]);
  const opsCandidates = values["ops-candidate"]
    ? records<EditRecord>(values["ops-candidate"])
    : undefined;
  for (const reference of records<EditRecord>(values["ops-reference"])) {
    const input = opsInputs.next().value as Input | undefined;
    const candidate = opsCandidates?.next().value as EditRecord | undefined;
    if (!input || input.id !== reference.id || (opsCandidates && candidate?.id !== reference.id)) {
      console.error(
        "compare: the operation dumps do not follow the operation inputs line for line"
      );
      process.exit(1);
    }
    const group = countsOnly
      ? closedInputClass(inputClass(input.source))
      : inputClass(input.source);
    const result: RecordResult = { text: false, operation: true, outcomes: [] };
    sortOutcomes(input, compareEdit(reference.edit, candidate?.edit), result);
    counts.add(group, result);
  }
}
report?.close();
results?.close();

const byKey = <T>(entries: Iterable<[string, T]>) =>
  [...entries].sort(([a], [b]) => (a < b ? -1 : 1));
const lines = counts.lines(stage, countsOnly);
if (!countsOnly) {
  for (const kind of ["b", "c", "a", "pending"] as const) {
    const held = [...classes].filter(([name]) => name.startsWith(`(${kind})`));
    if (held.length === 0) continue;
    const heading =
      kind === "pending" ? "pending kind (a) spelling classes:" : `kind (${kind}) classes:`;
    lines.push("", heading);
    for (const [name, entry] of held.sort(([, x], [, y]) => y.count - x.count)) {
      lines.push(`${String(entry.count).padStart(8)}  ${name}`);
      if (entry.example) {
        const shown =
          entry.example.input.length > 300
            ? `${entry.example.input.slice(0, 300)}…`
            : entry.example.input;
        lines.push(`          example ${entry.example.id}: ${JSON.stringify(shown)}`);
      }
    }
  }
  lines.push("", "uncompared, by field and reason:");
  for (const [reason, count] of byKey(uncomparedReasons)) {
    lines.push(`${String(count).padStart(8)}  ${reason}`);
  }
}
console.log(lines.join("\n"));
const required = values["require-kind"] as Kind | undefined;
if (required) {
  console.log(`required kind (${required}): ${counts.totals[required]}`);
  if (counts.totals[required] === 0) process.exit(1);
}
