import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type * as TypeScript from "typescript";
import type { CaseSpec, MdNode, TextPlan } from "./cases.ts";
import { markerLinesUnderWords } from "./named.ts";

export interface CensusSource {
  readonly path: string;
  readonly status: "included" | "rejected";
  readonly reason?: string;
  readonly sha256?: string;
  readonly occurrences?: number;
  readonly texts?: number;
  readonly role?: string;
}

export interface CensusText {
  readonly id: string;
  readonly text: string;
  readonly sources: readonly { readonly path: string; readonly labels: readonly string[] }[];
}

/** A source text that held CR, by the id it had as written and the id of the LF text the census presses, with how many CRs went. */
export interface Normalized {
  readonly from: string;
  readonly to: string;
  readonly crs: number;
}

export interface FrozenCensus {
  readonly schema: "newline-key-census-set1-v192";
  readonly definition: string;
  readonly sizes: { readonly texts: number; readonly carets: number };
  readonly textsSha256: string;
  readonly sources: readonly CensusSource[];
  readonly normalized: readonly Normalized[];
  readonly texts: readonly CensusText[];
}

/** A textarea's value holds only LF line breaks: HTML turns each CRLF and then each lone CR into LF. The census presses that form. */
export function lfText(text: string): string {
  return text.replace(/\r\n?/g, "\n");
}

export function crCount(text: string): number {
  return text.match(/\r/g)?.length ?? 0;
}

export function sha256(value: string | Uint8Array): string {
  return createHash("sha256").update(value).digest("hex");
}

export function textHash(texts: readonly { readonly id: string; readonly text: string }[]): string {
  const hash = createHash("sha256");
  for (const { id, text } of texts) hash.update(`${JSON.stringify([id, text])}\n`);
  return hash.digest("hex");
}

export function readCountShapes(): { label: string; text: string }[] {
  return [4, 8].flatMap((k) => {
    const repeat = (unit: string) => Array.from({ length: k }, () => unit).join("\n");
    const tail = "\n- Last x";
    return [
      ["outline", Array.from({ length: k }, (_, i) => `- Topic ${i}\n  - `).join("\n") + tail],
      ["alternating", `- a\n${repeat("  - - \n  b")}${tail}`],
      ["f5", `   - a\n    -\n${repeat("      - - \n      b")}${tail}`],
      ["quoted", `> - a x\n${repeat(">   - -\n>    a")}\n>* a\n\t- 1.\n>     + a\n>         +`],
      ["nested-marker", `- a\n${repeat("  - - \n    - -\n  b")}${tail}`],
      ["numbered-marker", `- a\n${repeat("  - - \n    1. 1.\n  b")}${tail}`],
      ["quote-in-chain", `- a\n${repeat("  - - \n    > - -\n  b")}${tail}`],
      ["quote-in-chain-numbered", `- a\n${repeat("  - - \n    > 1. 1.\n  b")}${tail}`],
    ].map(([label, text]) => ({ label: `${label}/K${k}`, text }));
  });
}

export function frozenSet(): { corpus: FrozenCensus; path: string; sha256: string } {
  const path = join(import.meta.dir, "key-census-set1.json.gz");
  const raw = readFileSync(path);
  const corpus: FrozenCensus = JSON.parse(new TextDecoder().decode(Bun.gunzipSync(raw)));
  if (corpus.schema !== "newline-key-census-set1-v192" || !Array.isArray(corpus.texts)) throw new Error("unsupported set 1 corpus");
  const texts: readonly CensusText[] = corpus.texts;
  if (texts.some(({ id, text, sources }) => typeof id !== "string" || typeof text !== "string" || !Array.isArray(sources) || sources.length === 0)) {
    throw new Error("set 1 has an invalid text or missing source labels");
  }
  if (new Set(texts.map(({ text }) => text)).size !== texts.length || new Set(texts.map(({ id }) => id)).size !== texts.length) {
    throw new Error("set 1 contains duplicate texts or identifiers");
  }
  const ids = new Set(texts.map(({ id }) => id));
  if (texts.some(({ text }) => text.includes("\r")) || !Array.isArray(corpus.normalized) ||
      corpus.normalized.some(({ from, to, crs }) => typeof from !== "string" || !ids.has(to) || !Number.isInteger(crs) || crs < 1)) {
    throw new Error("set 1 holds a CR or a normalization record that names no LF text");
  }
  if (texts.length === 0 || texts.length !== corpus.sizes.texts || texts.reduce((n, { text }) => n + text.length + 1, 0) !== corpus.sizes.carets || textHash(texts) !== corpus.textsSha256) {
    throw new Error("set 1 sizes or text SHA-256 differ from its frozen manifest");
  }
  const canonical = corpus.sources.filter(({ role }) => role === "canonical");
  if (canonical.length !== 1 || canonical[0].occurrences !== 240) throw new Error("set 1 does not account for the 240 canonical contracts");
  for (const shape of readCountShapes()) {
    if (!texts.some(({ text, sources }) => text === shape.text && sources.some(({ path }) => path === `read-count-shapes/${shape.label}`))) {
      throw new Error(`set 1 is missing read-count shape ${shape.label}`);
    }
  }
  return { corpus, path, sha256: sha256(raw) };
}

export function auditInputs(ts: typeof TypeScript): { texts: { id: string; text: string }[]; source: { path: string; sha256: string } } {
  const path = join(import.meta.dir, "reader-equivalence.ts");
  const raw = readFileSync(path, "utf8");
  const file = ts.createSourceFile(path, raw, ts.ScriptTarget.Latest, true, ts.ScriptKind.TS);
  const functions = file.statements.filter((node): node is TypeScript.FunctionDeclaration => ts.isFunctionDeclaration(node) && node.name?.text === "auditTexts");
  const constants = file.statements.filter((node) => ts.isVariableStatement(node) && node.declarationList.declarations.some((decl) => ts.isIdentifier(decl.name) && decl.name.text === "AUDIT_TEXTS"));
  if (functions.length !== 1 || constants.length !== 1) throw new Error("reader-equivalence.ts no longer exposes one auditTexts function and AUDIT_TEXTS constant");
  // Reuse the exact generator without importing reader-equivalence's executable main or maintaining a second random sequence.
  const javascript = ts.transpileModule(`${constants[0].getText(file)}\n${functions[0].getText(file)}`, { compilerOptions: { target: ts.ScriptTarget.ESNext } }).outputText;
  const texts = new Function(`${javascript}\nreturn auditTexts();`)() as { id: string; text: string }[];
  if (texts.length !== 51_864 || texts.some(({ id }, index) => id !== `audit/${index}`)) throw new Error("the audit generator did not retain its 51,864 ordered entries");
  return { source: { path, sha256: sha256(raw) }, texts };
}

/** Plan v194's set-2 input: the reviewer's probe-data texts, `reviewer-posted-probe-texts.json` of the reviewer's posted census
 *  supplement archive (`reviewer-census-supplement-v192.tar.gz`, sha256 a22bb449c7880208c16acc23ea1462e238ea53b67e3a298a6a68113afca424c0),
 *  byte for byte. An entry whose LF form is one of the 149 posted texts, which plan v194 put in set 1 (the set-1 texts of `setOneSource`), is left out here. */
export const REVIEWER_PROBE_DATA = {
  entries: 56_421,
  file: "key-census-reviewer-probe-texts.json",
  inSetOne: 158,
  lfTexts: 40_813,
  setOneSource: "l2760-census-reviewer/reviewer-tierA-posted.json",
  setOneTexts: 149,
  sha256: "2dce24281d1f222b9e56b5fbd3bd71679e8cf98eca11da22a94ab3cdff6f205a",
} as const;

/** A set-2 input as written: `from` is its id as written, `id` the id of its LF form, and `text` may hold CR. */
export interface CensusEntry {
  readonly from: string;
  readonly id: string;
  readonly text: string;
}

export interface ReviewerInputs {
  readonly texts: readonly CensusEntry[];
  readonly inSetOne: readonly Normalized[];
  readonly source: { readonly path: string; readonly sha256: string; readonly entries: number; readonly inSetOne: number };
}

export function reviewerInputs(): ReviewerInputs {
  const path = join(import.meta.dir, REVIEWER_PROBE_DATA.file);
  const bytes = readFileSync(path);
  const digest = createHash("sha256").update(bytes).digest("hex");
  if (digest !== REVIEWER_PROBE_DATA.sha256) throw new Error(`${path} has SHA-256 ${digest}, not the reviewer's ${REVIEWER_PROBE_DATA.sha256}`);
  const parsed: unknown = JSON.parse(bytes.toString("utf8"));
  if (typeof parsed !== "object" || parsed === null || !("schema" in parsed) || parsed.schema !== "reviewer-posted-probe-texts/1" || !("texts" in parsed) || !Array.isArray(parsed.texts)) {
    throw new Error(`${path} is not the reviewer's probe-data file`);
  }
  const posted = new Map(frozenSet().corpus.texts.filter(({ sources }) => sources.some(({ path: source }) => source === REVIEWER_PROBE_DATA.setOneSource)).map(({ id, text }) => [text, id]));
  if (posted.size !== REVIEWER_PROBE_DATA.setOneTexts) throw new Error(`set 1 holds ${posted.size} of the reviewer's posted texts, not ${REVIEWER_PROBE_DATA.setOneTexts}`);
  const texts: CensusEntry[] = [];
  const inSetOne: Normalized[] = [];
  let setOneEntries = 0;
  for (const [index, entry] of parsed.texts.entries()) {
    if (typeof entry !== "object" || entry === null || !("text" in entry) || typeof entry.text !== "string") throw new Error(`${path}: text ${index} has no text`);
    const written: string = entry.text;
    const text = lfText(written);
    const from = `reviewer/${sha256(written).slice(0, 20)}`;
    const setOneId = posted.get(text);
    if (setOneId === undefined) texts.push({ from, id: `reviewer/${sha256(text).slice(0, 20)}`, text: written });
    else {
      setOneEntries++;
      if (text !== written) inSetOne.push({ crs: crCount(written), from, to: setOneId });
    }
  }
  const lfTexts = new Set(texts.map(({ id }) => id)).size;
  if (parsed.texts.length !== REVIEWER_PROBE_DATA.entries || setOneEntries !== REVIEWER_PROBE_DATA.inSetOne || lfTexts !== REVIEWER_PROBE_DATA.lfTexts ||
      new Set(texts.map(({ from }) => from)).size !== texts.length) {
    throw new Error(`${path} gives ${parsed.texts.length} entries, ${setOneEntries} in set 1 and ${lfTexts} LF texts, not ${REVIEWER_PROBE_DATA.entries}, ${REVIEWER_PROBE_DATA.inSetOne} and ${REVIEWER_PROBE_DATA.lfTexts}, or repeats a text`);
  }
  return { inSetOne, source: { entries: parsed.texts.length, inSetOne: setOneEntries, path, sha256: digest }, texts };
}

export const SAMPLED_LINES =
  "A list item line is a physical line that GFM, through the checkout's pinned fromMarkdown and GFM extensions, reads as any list item's marker line, or as a line of a paragraph or setext heading held directly by a list item, later paragraphs included; or that the tool's independent markerLinesUnderWords reads as a line of empty-item markers under an item's words, in each text's LF form (CRLF and then each lone CR written as LF, as a textarea's value holds them). Lines are counted once per text. Carets on each line: words-start at every candidate start of the words, which are the offset right after the line's leading quotes and blanks and the offset after each list marker or task box that follows, with the blanks and quotes after it; words-inside at the midpoint from the first and from the last candidate to the line's end; words-end before the LF. A caret that coincides with another on its line is pressed once; repeated input texts are pressed once and their entry ids kept.";

/** One list marker or task box that ends at a blank or the line's end, with the blanks and quotes after it. */
const PREFIX_STEP = /^(?:[-+*]|[0-9]{1,9}[.)]|\[[ xX]\])(?=[ \t]|$)[ \t>]*/;

export interface SampledCaret {
  readonly caret: number;
  readonly line: number;
  readonly places: readonly string[];
}

export function sampledCarets(text: string, parse: (text: string) => MdNode): SampledCaret[] {
  const starts = [0];
  for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) starts.push(at + 1);
  const lineOf = (offset: number | undefined) => {
    if (offset === undefined) throw new Error("a GFM node has no source offset");
    let low = 0;
    let high = starts.length - 1;
    while (low < high) {
      const middle = Math.ceil((low + high) / 2);
      if (starts[middle] <= offset) low = middle;
      else high = middle - 1;
    }
    return low;
  };
  const tree = parse(text);
  const lines = new Set<number>();
  const atx = (node: MdNode) => node.type === "heading" && /^#{1,6}(?:[ \t]|\n|$)/.test(text.slice(node.position?.start.offset));
  const visit = (node: MdNode) => {
    if (node.type === "listItem") {
      lines.add(lineOf(node.position?.start.offset));
      for (const child of node.children ?? []) {
        if (child.type !== "paragraph" && (child.type !== "heading" || atx(child))) continue;
        const to = lineOf(Math.max(child.position?.start.offset ?? 0, (child.position?.end?.offset ?? 0) - 1));
        for (let at = lineOf(child.position?.start.offset); at <= to; at++) lines.add(at);
      }
    }
    for (const child of node.children ?? []) visit(child);
  };
  visit(tree);
  for (const { from } of markerLinesUnderWords(text, (source) => (source === text ? tree : parse(source)))) {
    if (starts[lineOf(from)] !== from) throw new Error("the model's marker-only line does not start a physical line");
    lines.add(lineOf(from));
  }
  return [...lines].sort((a, b) => a - b).flatMap((line) => {
    const from = starts[line];
    const end = line + 1 < starts.length ? starts[line + 1] - 1 : text.length;
    const source = text.slice(from, end);
    // A continuation line's words can open with marker-like text (`  2. eggs` under `- Buy milk`), so
    // every container boundary is a candidate start; the first is right after the quotes and blanks.
    let at = /^[ \t>]*/.exec(source)?.[0].length ?? 0;
    const candidates = [from + at];
    for (let step = PREFIX_STEP.exec(source.slice(at)); step !== null; step = PREFIX_STEP.exec(source.slice(at))) {
      at += step[0].length;
      candidates.push(from + at);
    }
    const carets = new Map<number, string[]>();
    const add = (place: string, caret: number) => carets.set(caret, [...(carets.get(caret) ?? []), place]);
    for (const start of candidates) add("words-start", start);
    for (const start of new Set([candidates[0], candidates[candidates.length - 1]])) add("words-inside", start + Math.floor((end - start) / 2));
    add("words-end", end);
    return [...carets].map(([caret, places]) => ({ caret, line: line + 1, places }));
  });
}

export interface SampledSet {
  readonly plans: TextPlan[];
  readonly total: number;
  readonly texts: readonly { readonly id: string; readonly text: string }[];
  readonly carets: ReadonlyMap<string, readonly SampledCaret[]>;
  readonly repeats: ReadonlyMap<string, readonly string[]>;
  readonly normalized: readonly Normalized[];
  readonly errors: readonly { readonly textId: string; readonly text: string; readonly error: string }[];
  readonly entries: { readonly audit: number; readonly generated: number; readonly reviewer: number; readonly distinct: number };
  readonly lines: number;
  readonly source: { readonly path: string; readonly sha256: string };
  readonly reviewer: ReviewerInputs["source"];
}

export function sampledSet(ts: typeof TypeScript, generated: readonly { id: string; text: string }[], parse: (text: string) => MdNode): SampledSet {
  const audit = auditInputs(ts);
  const reviewer = reviewerInputs();
  const first = new Map<string, string>();
  const repeats = new Map<string, string[]>();
  const normalized: Normalized[] = [...reviewer.inSetOne];
  const texts: { id: string; text: string }[] = [];
  const entries: CensusEntry[] = [
    ...audit.texts.map(({ id, text }) => ({ from: id, id, text })),
    ...generated.map((spec) => ({ from: `generated/${spec.id}`, id: `generated/${spec.id}`, text: spec.text })),
    ...reviewer.texts,
  ];
  for (const { from, id, text: written } of entries) {
    const text = lfText(written);
    let kept = first.get(text);
    if (kept === undefined) {
      first.set(text, kept = id);
      texts.push({ id, text });
    } else if (from !== kept) repeats.set(kept, [...(repeats.get(kept) ?? []), from]);
    if (text !== written) normalized.push({ crs: crCount(written), from, to: kept });
  }
  const errors: { textId: string; text: string; error: string }[] = [];
  const carets = new Map<string, readonly SampledCaret[]>();
  let next = 0;
  let lines = 0;
  const plans = texts.map(({ id, text }): TextPlan => {
    let sampled: SampledCaret[] = [];
    try {
      sampled = sampledCarets(text, parse);
    } catch (error) {
      errors.push({ error: error instanceof Error ? error.message : String(error), text, textId: id });
    }
    carets.set(id, sampled);
    lines += new Set(sampled.map(({ line }) => line)).size;
    return {
      cases: sampled.map(({ caret }): CaseSpec => ({ from: { item: 0, name: `at-${caret}` }, id: next++, key: "Enter", scope: "caret", textId: id })),
      items: [],
      spec: { id, kind: "bullet", shape: "census-list-item-lines", text },
    };
  });
  return {
    carets, entries: { audit: audit.texts.length, distinct: texts.length, generated: generated.length, reviewer: reviewer.texts.length }, errors, lines, normalized, plans, repeats,
    reviewer: reviewer.source, source: audit.source, texts, total: next,
  };
}
