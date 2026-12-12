// compare.ts - every difference between two dumps of one input set, sorted by kind.
//
//   bun compare.ts --stage 1|2 --root <tree> --inputs <inputs.jsonl> --reference <dump.jsonl>
//       --candidate <dump.jsonl> [--browser <dump.jsonl>] [--counts-only] [--report <file>]
//       [--require-kind a|b|c]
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
// (autolink-ends.ts), in pmdoc's tree or in that engine's. --root names the tree whose editor
// schema gives attribute defaults (canonical.ts) and the vocabulary. --require-kind fails the run
// where that kind counts nothing: the negative control requires (c).
import { parseArgs } from "node:util";
import { AUTOLINK_BREAK_CLASS, autolinkEnds, QUOTE_MARKER_LINE_CLASS } from "./autolink-ends.ts";
import { canonicalTree, stableJSON, treeDifference } from "./canonical.ts";
import {
  closedField,
  closedInputClass,
  closedLabel,
  closedRefusal,
  vocabularyOf,
} from "./closed.ts";
import { createParityEngine, type JSONNode } from "./engine.ts";
import { HTML_AFTER_BREAK_CLASS, htmlAfterBreak } from "./html-after-break.ts";
import { jsonlWriter, records } from "./jsonl.ts";
import { BOUNDARY_MARKS, nelBoundaryRanges } from "./nel-boundary.ts";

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
  },
});
if (!values.root || !values.inputs || !values.reference || !values.candidate) {
  console.error(
    "usage: bun compare.ts --stage 1|2 --root <tree> --inputs <f> --reference <f> --candidate <f>"
  );
  process.exit(2);
}
const stage = values.stage === "2" ? 2 : 1;
const countsOnly = values["counts-only"];
const { schema } = await createParityEngine(values.root, "headless");
const vocabulary = vocabularyOf(schema);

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
interface Input {
  id: string;
  source: string;
  md?: string;
  tree?: JSONNode;
  expect?: { reading?: unknown; readsBack?: unknown };
}

/** The kinds, and "pending": a spelling difference that meets every condition of the pending
 *  kind (a) rule (pendingSpelling), counted apart from (a) and (c) until that rule is approved. */
type Kind = "a" | "b" | "c" | "pending";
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

/** `reading` less each strong, emphasis or strikethrough range whose delimiter run stands right
 *  beside U+000B or U+0085: a character just outside or just inside either end. */
function lessMarksBesideControls(reading: Reading): Reading {
  const points = [...reading.text];
  const control = (index: number) => points[index] === "\u000b" || points[index] === "\u0085";
  return {
    text: reading.text,
    marks: reading.marks.filter(
      ([name, from, to]) =>
        !DELIMITER_MARKS[name] ||
        !(control(from - 1) || control(from) || control(to - 1) || control(to))
    ),
  };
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
  if (!candidateKeeps) {
    // R2: the writer writes U+000B and U+0085 themselves, so the character survives where the
    // mark whose delimiter run stands beside it cannot; every other mark and all text stay.
    const want = readings(written);
    const have = readings(candidate);
    const less = want.readings.map(lessMarksBesideControls);
    if (
      want.blocks === have.blocks &&
      stableJSON(less) === stableJSON(have.readings) &&
      stableJSON(less) !== stableJSON(want.readings)
    ) {
      return replaced ? fffd : "R2 U+000B or U+0085 written as itself, the mark beside it lost";
    }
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

interface Token {
  kind: "escape" | "reference" | "literal";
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

function compareReads(
  input: Input,
  reference?: Read,
  candidate?: Read,
  writeCheck?: string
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
    return {
      kind: "c",
      class: `the candidate refuses (${refusalClass(candidate.refusal)}), the base reads`,
    };
  }
  const left = canonical(reference.tree as JSONNode);
  const right = canonical(candidate.tree as JSONNode);
  const shape = treeDifference(left, right);
  if (shape === undefined) return EQUAL;
  if (rule) return { kind: "b", class: rule };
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
function compareDisplayJSON(input: Input, reference?: Fact, candidate?: Read): Outcome {
  if (!reference) return { uncompared: "the base gives no answer" };
  const tree = reference.value as JSONNode | null;
  if (tree === null || tree === undefined) {
    return candidate?.tree && (candidate.tree.content ?? []).length > 0
      ? { kind: "c", class: "the base writes no display JSON" }
      : EQUAL;
  }
  return compareReads(input, { tree }, candidate);
}

/** Two revisions' display JSON (stage 2): the trees, and then their encoding. */
function compareDisplayJSONs(input: Input, reference?: Fact, candidate?: Fact): Outcome {
  if (!reference) return { uncompared: "the base gives no answer" };
  if (!candidate) return { uncompared: "the head gives no answer" };
  const left = reference.value as JSONNode | null | undefined;
  const right = candidate.value as JSONNode | null | undefined;
  if (!left || !right) {
    if (!left && !right) return EQUAL;
    return { kind: "c", class: `the ${left ? "candidate" : "base"} writes no display JSON` };
  }
  const trees = compareReads(input, { tree: left }, { tree: right });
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
    if (
      stage === 1 &&
      name === "offsets" &&
      left?.value !== null &&
      typeof left?.value === "object" &&
      "offsets" in left.value &&
      Array.isArray(left.value.offsets)
    ) {
      // The engine answers each identified block's id, type and span, and not the attributes its
      // opening line wrote, so those alone are compared at stage 1.
      left = {
        value: left.value.offsets.map((offset) => {
          const { ID, Type, From, To } = offset;
          return { ID, Type, From, To };
        }),
      };
    }
    outcomes.push([`write:${name}`, compareFacts(left, candidate.facts?.[name])]);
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
  for (const name of [...readNames].sort()) {
    const writeCheck = name.startsWith("written")
      ? writeCheckRule(reference, candidate)
      : undefined;
    outcomes.push([
      `read:${name}`,
      compareReads(input, reference.reads?.[name], candidate.reads?.[name], writeCheck),
    ]);
  }
  const factNames = new Set([
    ...Object.keys(reference.facts ?? {}),
    ...Object.keys(candidate.facts ?? {}),
  ]);
  for (const name of [...factNames].sort()) {
    const field = `fact:${name}`;
    if (stage === 1 && name.startsWith("display_json_")) {
      const mode = name.slice("display_json_".length);
      outcomes.push([
        field,
        compareDisplayJSON(input, reference.facts?.[name], candidate.reads?.[`display_${mode}`]),
      ]);
    } else if (stage === 1 && !candidate.facts?.[name]) {
      outcomes.push([field, { uncompared: "the engine gives no such fact" }]);
    } else if (name.startsWith("display_json_")) {
      outcomes.push([
        field,
        compareDisplayJSONs(input, reference.facts?.[name], candidate.facts?.[name]),
      ]);
    } else {
      outcomes.push([field, compareFacts(reference.facts?.[name], candidate.facts?.[name])]);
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

const totals: Record<Kind | "equal" | "uncompared", number> = {
  a: 0,
  b: 0,
  c: 0,
  pending: 0,
  equal: 0,
  uncompared: 0,
};
const table = new Map<string, Record<Kind | "uncompared", number>>();
const classes = new Map<string, ClassEntry>();
const labels = new Map<string, number>();
const uncomparedReasons = new Map<string, number>();
const report = values.report && !countsOnly ? jsonlWriter(values.report) : undefined;
let texts = 0;
let trees = 0;

/** The U+0085 boundary class of one input class: texts whose pmdoc tree or base engine tree holds
 *  such a range, and the ranges of each mark and isolation in each tree. */
interface Boundary {
  texts: number;
  pmdocOnly: number;
  engineOnly: number;
  both: number;
  shapes: Map<string, { texts: number; pmdoc: number; engine: number }>;
}
const boundaries = new Map<string, Boundary>();

/** The tree a parser read a stored text as: the whole-document read, or where that refuses the
 *  display read, which never refuses. */
function readTree(record: DumpRecord | undefined): JSONNode | undefined {
  return record?.reads?.parse?.tree ?? record?.reads?.display_latest?.tree;
}

function countBoundary(group: string, pmdocTree?: JSONNode, engineTree?: JSONNode) {
  const boundary = boundaries.get(group) ?? {
    texts: 0,
    pmdocOnly: 0,
    engineOnly: 0,
    both: 0,
    shapes: new Map(),
  };
  boundaries.set(group, boundary);
  const pmdoc = pmdocTree ? nelBoundaryRanges(pmdocTree) : [];
  const engine = engineTree ? nelBoundaryRanges(engineTree) : [];
  if (pmdoc.length === 0 && engine.length === 0) return;
  boundary.texts++;
  if (pmdoc.length > 0 && engine.length > 0) boundary.both++;
  else if (pmdoc.length > 0) boundary.pmdocOnly++;
  else boundary.engineOnly++;
  const held = new Set<string>();
  for (const [side, ranges] of [
    ["pmdoc", pmdoc],
    ["engine", engine],
  ] as const) {
    for (const range of ranges) {
      const key = `${range.mark}\t${range.isolation}`;
      const shape = boundary.shapes.get(key) ?? { texts: 0, pmdoc: 0, engine: 0 };
      boundary.shapes.set(key, shape);
      shape[side]++;
      if (!held.has(key)) {
        held.add(key);
        shape.texts++;
      }
    }
  }
}

/** The hard-break HTML class of one input class (html-after-break.ts): texts whose pmdoc tree or
 *  base engine tree holds a value in it, and of those the texts the two read differently. */
interface HardBreakHtml {
  texts: number;
  pmdocOnly: number;
  engineOnly: number;
  both: number;
  differs: number;
  indentationAlone: number;
}
const hardBreakHtml = new Map<string, HardBreakHtml>();

function countHardBreakHtml(group: string, pmdocTree?: JSONNode, engineTree?: JSONNode) {
  const counts = hardBreakHtml.get(group) ?? {
    texts: 0,
    pmdocOnly: 0,
    engineOnly: 0,
    both: 0,
    differs: 0,
    indentationAlone: 0,
  };
  hardBreakHtml.set(group, counts);
  const reading = htmlAfterBreak(pmdocTree, engineTree);
  if (!reading) return;
  counts.texts++;
  if (reading.pmdoc && reading.engine) counts.both++;
  else if (reading.pmdoc) counts.pmdocOnly++;
  else counts.engineOnly++;
  if (reading.differs) counts.differs++;
  if (reading.indentationAlone) counts.indentationAlone++;
}

/** The autolink paragraph-end classes (autolink-ends.ts), each with its heading, and for each
 *  input class the texts the class holds as pmdoc read them, as the base engine read them, or
 *  both. */
const AUTOLINK_END_HEADINGS: Record<string, string> = {
  [AUTOLINK_BREAK_CLASS]: "a paragraph whose last inline is a hard break written after an autolink",
  [QUOTE_MARKER_LINE_CLASS]:
    "a quote paragraph that ends after an autolink, then a line of the quote marker alone",
};
interface TreeClassCounts {
  texts: number;
  pmdocOnly: number;
  engineOnly: number;
  both: number;
}
const autolinkEndCounts = new Map<string, Map<string, TreeClassCounts>>();

function countAutolinkEnds(
  group: string,
  markdown: string,
  pmdocTree?: JSONNode,
  engineTree?: JSONNode
) {
  const pmdoc = autolinkEnds(markdown, pmdocTree);
  const engine = autolinkEnds(markdown, engineTree);
  for (const [name, inPmdoc, inEngine] of [
    [AUTOLINK_BREAK_CLASS, pmdoc.hardBreak, engine.hardBreak],
    [QUOTE_MARKER_LINE_CLASS, pmdoc.markerLine, engine.markerLine],
  ] as const) {
    const byGroup = autolinkEndCounts.get(name) ?? new Map<string, TreeClassCounts>();
    autolinkEndCounts.set(name, byGroup);
    const counts = byGroup.get(group) ?? { texts: 0, pmdocOnly: 0, engineOnly: 0, both: 0 };
    byGroup.set(group, counts);
    if (!inPmdoc && !inEngine) continue;
    counts.texts++;
    if (inPmdoc && inEngine) counts.both++;
    else if (inPmdoc) counts.pmdocOnly++;
    else counts.engineOnly++;
  }
}

const inputs = records<Input>(values.inputs);
const candidates = records<DumpRecord>(values.candidate);
const browsers = values.browser ? records<DumpRecord>(values.browser) : undefined;
for (const reference of records<DumpRecord>(values.reference)) {
  const input = inputs.next().value as Input | undefined;
  const candidate = candidates.next().value as DumpRecord | undefined;
  const browser = browsers?.next().value as DumpRecord | undefined;
  if (
    !input ||
    !candidate ||
    input.id !== reference.id ||
    candidate.id !== reference.id ||
    (browsers && browser?.id !== reference.id)
  ) {
    console.error("compare: the dumps do not follow the inputs line for line");
    process.exit(1);
  }
  if (input.md === undefined) trees++;
  else texts++;
  const group = countsOnly ? closedInputClass(inputClass(input.source)) : inputClass(input.source);
  if (browsers && input.md !== undefined) {
    countBoundary(group, readTree(reference), readTree(browser));
    countHardBreakHtml(group, readTree(reference), readTree(browser));
    countAutolinkEnds(group, input.md, readTree(reference), readTree(browser));
  }
  for (const [answer, outcome] of compareRecord(input, reference, candidate)) {
    const field = countsOnly ? closedField(answer) : answer;
    const key = `${group}\t${field}`;
    const row = table.get(key) ?? { a: 0, b: 0, c: 0, pending: 0, uncompared: 0 };
    table.set(key, row);
    if ("equal" in outcome) {
      totals.equal++;
      continue;
    }
    if ("uncompared" in outcome) {
      totals.uncompared++;
      row.uncompared++;
      uncomparedReasons.set(
        `${field}: ${outcome.uncompared}`,
        (uncomparedReasons.get(`${field}: ${outcome.uncompared}`) ?? 0) + 1
      );
      continue;
    }
    totals[outcome.kind]++;
    row[outcome.kind]++;
    if (countsOnly) {
      const label = closedLabel(outcome.class, outcome.kind, vocabulary);
      const labelKey = `${key}\t${outcome.kind}\t${label}`;
      labels.set(labelKey, (labels.get(labelKey) ?? 0) + 1);
      continue;
    }
    const name = `(${outcome.kind}) ${field} | ${outcome.class}`;
    const entry = classes.get(name) ?? { count: 0 };
    entry.count++;
    const text = input.md ?? JSON.stringify(input.tree);
    if (!entry.example || text.length < entry.example.size) {
      entry.example = { size: text.length, id: input.id, source: input.source, input: text, field };
    }
    classes.set(name, entry);
    report?.write({
      id: input.id,
      source: input.source,
      field,
      kind: outcome.kind,
      class: outcome.class,
    });
  }
}
report?.close();

const byKey = <T>(entries: Iterable<[string, T]>) =>
  [...entries].sort(([a], [b]) => (a < b ? -1 : 1));
const lines: string[] = [];
lines.push(
  `engine-parity compare: stage ${stage}, ${texts + trees} inputs (${texts} texts, ${trees} trees)`
);
lines.push(
  `kinds: a=${totals.a} b=${totals.b} c=${totals.c}; pending spelling=${totals.pending}; ` +
    `fields equal=${totals.equal}, uncompared=${totals.uncompared}`
);
lines.push("", "input class\tfield\ta\tb\tc\tpending spelling\tuncompared");
for (const [key, row] of byKey(table)) {
  if (row.a + row.b + row.c + row.pending + row.uncompared === 0) continue;
  lines.push(`${key}\t${row.a}\t${row.b}\t${row.c}\t${row.pending}\t${row.uncompared}`);
}
if (countsOnly) {
  lines.push("", "input class\tfield\tkind\tdifference\tcount");
  for (const [key, count] of byKey(labels)) lines.push(`${key}\t${count}`);
}
if (browsers) {
  lines.push(
    "",
    "U+0085 outside a strong, emphasis or strikethrough edge, punctuation or whitespace inside it",
    "input class\ttexts\tin pmdoc's tree alone\tin the engine's tree alone\tin both"
  );
  for (const [group, boundary] of byKey(boundaries)) {
    lines.push(
      `${group}\t${boundary.texts}\t${boundary.pmdocOnly}\t${boundary.engineOnly}\t${boundary.both}`
    );
  }
  lines.push("", "input class\tmark\tranges\ttexts\tpmdoc's ranges\tthe engine's ranges");
  for (const [group, boundary] of byKey(boundaries)) {
    for (const mark of BOUNDARY_MARKS) {
      for (const isolation of ["isolated", "overlapping"]) {
        const shape = boundary.shapes.get(`${mark}\t${isolation}`) ?? {
          texts: 0,
          pmdoc: 0,
          engine: 0,
        };
        lines.push(
          `${group}\t${mark}\t${isolation}\t${shape.texts}\t${shape.pmdoc}\t${shape.engine}`
        );
      }
    }
  }
  lines.push(
    "",
    `${HTML_AFTER_BREAK_CLASS}: inline HTML after a hard break, a later line of its value ` +
      "opening with a list or block marker",
    "input class\ttexts\tin pmdoc's tree alone\tin the engine's tree alone\tin both\t" +
      "read differently\tindentation alone differs"
  );
  for (const [group, counts] of byKey(hardBreakHtml)) {
    lines.push(
      `${group}\t${counts.texts}\t${counts.pmdocOnly}\t${counts.engineOnly}\t${counts.both}\t` +
        `${counts.differs}\t${counts.indentationAlone}`
    );
  }
  for (const name of [AUTOLINK_BREAK_CLASS, QUOTE_MARKER_LINE_CLASS]) {
    lines.push(
      "",
      `${name}: ${AUTOLINK_END_HEADINGS[name]}`,
      "input class\ttexts\tin pmdoc's tree alone\tin the engine's tree alone\tin both"
    );
    for (const [group, counts] of byKey(autolinkEndCounts.get(name) ?? new Map())) {
      lines.push(
        `${group}\t${counts.texts}\t${counts.pmdocOnly}\t${counts.engineOnly}\t${counts.both}`
      );
    }
  }
}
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
  console.log(`required kind (${required}): ${totals[required]}`);
  if (totals[required] === 0) process.exit(1);
}
