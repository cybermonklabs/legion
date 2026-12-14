// counts.ts - the counts a comparison prints, kept apart from the comparison so that a production
// run can add them up a chunk at a time and across invocations.
//
// compare.ts sorts each input into a RecordResult: per field, its kind (a, b, c, pending spelling),
// `equal` or `uncompared`, with the difference's closed label in a counts-only run, and, where
// both parsers' trees at the base are there (--browser), the stored-text classes recognized on
// them. A RecordResult holds no text, tree, id or hash: every string in it is a field name, a kind
// or a closed label. Counts adds results under an input class and prints the tables; its JSON is
// a production checkpoint's counts.
import {
  AUTOLINK_BREAK_CLASS,
  type AutolinkEnds,
  QUOTE_MARKER_LINE_CLASS,
} from "./autolink-ends.ts";
import { BLOCK_CUT_CLASS, type BlockCuts, TRAILING_CODE_LINES_CLASS } from "./block-cuts.ts";
import { CLOSING_TAG_ITEM_CLASS, type ClosingTagItem } from "./closing-tag-item.ts";
import {
  CRLF_CLASS,
  CRLF_POSITIONS,
  type CrlfPosition,
  LONE_CR_FACTS,
  LONE_CR_LABEL,
  type LoneCrFact,
} from "./crlf-positions.ts";
import {
  DATA_DISPATCH_CLASS,
  DATA_PROOF_CLASS,
  type DataProof,
  type DataProofResult,
  PROOF_KINDS,
} from "./data-proof.ts";
import { FEFF_UNDERSCORE_CLASS, type FeffUnderscore } from "./feff-underscore.ts";
import {
  HTML_AFTER_BREAK_CLASS,
  HTML_BLOCK_LINE_CLASS,
  type HtmlAfterBreak,
} from "./html-after-break.ts";
import {
  HTML_TAG_ALONE_CLASS,
  type ReplacementConsequence,
  type TagAlone,
} from "./html-paragraph.ts";
import { HTML_SLASH_CLASS, SLASH_POSITIONS, type SlashPosition } from "./html-slash.ts";
import { type HeadAnswer, MAIN_REFUSAL_CLASSES, type MainAnswer } from "./main-refusals.ts";
import { BOUNDARY_MARKS, type BoundaryRange } from "./nel-boundary.ts";
import { RENDERING_LIMIT_CLASS } from "./rendering-limit.ts";
import { SNIPPET_FENCE_CLASS, type SnippetFence } from "./snippet-fence.ts";
import { TABLE_ROW_LINE_CLASS, type TableRowLine } from "./table-row-line.ts";

/** a, b and c are the spec's kinds; "pending" is a spelling difference counted apart from (a) and
 *  (c) until the pending kind (a) rule is approved (compare.ts, pendingSpelling). */
export type Kind = "a" | "b" | "c" | "pending";
export type OutcomeKind = Kind | "equal" | "uncompared";

export interface RecordResult {
  /** A text input, not a tree. */
  text: boolean;
  /** A document-edit operation, not a text or a tree. */
  operation?: true;
  /** Each field compared: its name, its outcome and, for a difference of a counts-only run, the
   *  difference's closed label. */
  outcomes: [string, OutcomeKind, string?][];
  controlledOutcomes?: [string, OutcomeKind | "not run", string?][];
  /** The U+0085 boundary ranges of pmdoc's tree and the base engine's tree. */
  nel?: { pmdoc: BoundaryRange[]; engine: BoundaryRange[] };
  /** The hard-break HTML class, where either tree holds a value in it. */
  html?: HtmlAfterBreak;
  htmlBlockLine?: HtmlAfterBreak;
  brReplacement?: ReplacementConsequence;
  /** The two autolink paragraph-end classes in each tree. */
  autolink?: { pmdoc: AutolinkEnds; engine: AutolinkEnds };
  /** "A paragraph read as HTML or as text": a paragraph of one inline-HTML tag alone. */
  tagAlone?: TagAlone;
  /** "A paragraph read as code, a table, a list, a quote or a heading": a line right after a
   *  table's last row. */
  tableRowLine?: TableRowLine;
  /** Written data-proof tags and written data-dispatch="ask" tags, read as inline HTML or as
   *  marks, and whether the head's writing keeps them. */
  dataProof?: DataProofResult;
  dataDispatch?: DataProofResult;
  /** A written data-dispatch tag of a kind the schema has no mark for: a defect, counted apart. */
  dispatchUnknown?: true;
  /** A U+FEFF right before an underscore run, read as text or as emphasis. */
  feffUnderscore?: FeffUnderscore;
  /** A list item whose first line is a closing HTML tag followed by another block. */
  closingTagItem?: ClosingTagItem;
  /** Positions placed by the head's native HTML parser, never a text scan's matches. */
  htmlSlash?: SlashPosition[];
  /** The positions where pmdoc's read at the base, and where the base engine's tree, keeps a CR
   *  the candidate reads as its LF form (crlf-positions.ts, crlfPresence). */
  crlf?: { pmdoc: CrlfPosition[]; engine: CrlfPosition[] };
  /** A text with a lone CR whose LF form both sides answered: the facts of it in the lone-CR
   *  class (crlf-positions.ts, loneCrFact). */
  loneCr?: LoneCrFact[];
  /** Each class main refuses by its own words: [class, field, main's answer, the head's]. */
  mainRefusals?: [string, string, MainAnswer, HeadAnswer][];
  /** A text within the store's 1 MiB bound: whether each revision's rendering is over it. */
  rendering?: { base?: boolean; head: boolean };
  /** A text the head stores as other bytes it reads back: each class main refuses those bytes
   *  with, and whether main refused the original text with it too. */
  mixedBuild?: [string, boolean][];
  /** A code block main's code reader misses and the head's reads, with its search hits. */
  snippetFence?: SnippetFence;
  blockCuts?: BlockCuts;
}

const AUTOLINK_END_HEADINGS: Record<string, string> = {
  [AUTOLINK_BREAK_CLASS]: "a paragraph whose last inline is a hard break written after an autolink",
  [QUOTE_MARKER_LINE_CLASS]:
    "a quote paragraph that ends after an autolink, then a line of the quote marker alone",
};

type Row = Record<Kind | "uncompared", number>;
interface Shape {
  texts: number;
  pmdoc: number;
  engine: number;
}
interface Presence {
  texts: number;
  pmdocOnly: number;
  engineOnly: number;
  both: number;
}
interface Boundary extends Presence {
  shapes: Record<string, Shape>;
}
interface HardBreakHtml extends Presence {
  differs: number;
  indentationAlone: number;
}

const READING_COLUMNS: Record<DataProof, string> = {
  pmdocHtmlEngineMark: "main HTML, engine mark",
  bothMark: "both mark",
  bothHtml: "both HTML",
  other: "other",
};
const TAG_COLUMNS = ["texts", ...Object.values(READING_COLUMNS)];

const presence = (): Presence => ({ texts: 0, pmdocOnly: 0, engineOnly: 0, both: 0 });

/** Counts a text held by one tree, the other or both. */
function countPresence(counts: Presence, inPmdoc: boolean, inEngine: boolean) {
  counts.texts++;
  if (inPmdoc && inEngine) counts.both++;
  else if (inPmdoc) counts.pmdocOnly++;
  else counts.engineOnly++;
}

const byKey = <T>(entries: Record<string, T>) =>
  Object.entries(entries).sort(([a], [b]) => (a < b ? -1 : 1));

export class Counts {
  texts = 0;
  trees = 0;
  operations = 0;
  /** Whether any result held the trees of both parsers at the base. */
  browser = false;
  totals: Record<OutcomeKind, number> = { a: 0, b: 0, c: 0, pending: 0, equal: 0, uncompared: 0 };
  table: Record<string, Row> = {};
  labels: Record<string, number> = {};
  boundaries: Record<string, Boundary> = {};
  html: Record<string, HardBreakHtml> = {};
  htmlBlockLines: Record<string, HardBreakHtml> = {};
  tagAlone: Record<string, Record<TagAlone | "texts", number>> = {};
  brReplacements: Record<string, Partial<Record<ReplacementConsequence, number>>> = {};
  tableRowLine: Record<string, Record<TableRowLine | "texts", number>> = {};
  /** Per tag class (data-proof.ts), per input class: the texts by reading and kind, and whether
   *  the head's writing kept a tag. */
  tags: Record<string, Record<string, Record<string, number>>> = {};
  tagOutcomes: Record<string, number> = {};
  dispatchUnknown: Record<string, number> = {};
  feff: Record<string, Record<FeffUnderscore | "texts", number>> = {};
  closingTagItem: Record<string, Record<ClosingTagItem | "texts", number>> = {};
  htmlSlash: Record<string, number> = {};
  htmlSlashOutcomes: Record<string, number> = {};
  crlf: Record<string, Presence> = {};
  crlfOutcomes: Record<string, number> = {};
  loneCr: Record<string, { texts: number; inClass: number }> = {};
  mainRefusalTexts: Record<string, number> = {};
  mainRefusalFields: Record<string, number> = {};
  rendering: Record<
    string,
    { texts: number; base: number; head: number; headOnly: number; baseMissing: number }
  > = {};
  mixedRewritten: Record<string, number> = {};
  mixedRefusals: Record<string, { texts: number; originalRead: number; originalRefused: number }> =
    {};
  snippetFence: Record<
    string,
    {
      texts: number;
      inClass: number;
      afterHtml: number;
      hits: number;
      framing: number;
      other: number;
      outsideHits: number;
      outsideDiffer: number;
    }
  > = {};
  blockCuts: Record<string, BlockCuts & { texts: number; trailingWhitespaceTexts: number }> = {};
  autolink: Record<string, Record<string, Presence>> = {
    [AUTOLINK_BREAK_CLASS]: {},
    [QUOTE_MARKER_LINE_CLASS]: {},
  };

  static fromJSON(saved: unknown): Counts {
    return Object.assign(new Counts(), saved);
  }

  /** Adds one input's result under its input class `group`. */
  add(group: string, result: RecordResult) {
    if (result.operation) this.operations++;
    else if (result.text) this.texts++;
    else this.trees++;
    for (const [field, kind, label] of result.outcomes) {
      const key = `${group}\t${field}`;
      this.table[key] ??= { a: 0, b: 0, c: 0, pending: 0, uncompared: 0 };
      this.totals[kind]++;
      if (kind === "equal") continue;
      this.table[key][kind]++;
      if (kind !== "uncompared" && label !== undefined) {
        const labelKey = `${key}\t${kind}\t${label}`;
        this.labels[labelKey] = (this.labels[labelKey] ?? 0) + 1;
      }
    }
    if (result.text) {
      for (const position of SLASH_POSITIONS) this.htmlSlash[`${group}\t${position}`] ??= 0;
    }
    for (const position of result.htmlSlash ?? []) {
      const key = `${group}\t${position}`;
      this.htmlSlash[key] = (this.htmlSlash[key] ?? 0) + 1;
      for (const [field, kind] of result.outcomes) {
        const outcome = `${key}\t${field}\t${kind}`;
        this.htmlSlashOutcomes[outcome] = (this.htmlSlashOutcomes[outcome] ?? 0) + 1;
      }
    }
    // Every class of texts gets a row in each position and each lone-CR fact, so one that holds
    // none prints 0.
    if (result.text && !result.operation) {
      for (const position of CRLF_POSITIONS) this.crlf[`${group}\t${position}`] ??= presence();
      for (const fact of LONE_CR_FACTS) {
        this.loneCr[`${group}\t${fact}`] ??= { texts: 0, inClass: 0 };
      }
    }
    for (const position of CRLF_POSITIONS) {
      const inPmdoc = result.crlf?.pmdoc.includes(position) ?? false;
      const inEngine = result.crlf?.engine.includes(position) ?? false;
      if (!inPmdoc && !inEngine) continue;
      const key = `${group}\t${position}`;
      this.crlf[key] ??= presence();
      countPresence(this.crlf[key], inPmdoc, inEngine);
      for (const [field, kind] of result.outcomes) {
        const outcome = `${key}\t${field}\t${kind}`;
        this.crlfOutcomes[outcome] = (this.crlfOutcomes[outcome] ?? 0) + 1;
      }
    }
    for (const fact of result.loneCr ? LONE_CR_FACTS : []) {
      const key = `${group}\t${fact}`;
      this.loneCr[key] ??= { texts: 0, inClass: 0 };
      this.loneCr[key].texts++;
      if (result.loneCr?.includes(fact)) this.loneCr[key].inClass++;
    }
    if (result.blockCuts) {
      this.blockCuts[group] ??= {
        texts: 0,
        trailingWhitespaceTexts: 0,
        blocks: 0,
        bytesOnly: 0,
        treeChanged: 0,
        refusalChanged: 0,
        splitChanged: 0,
        fieldsChanged: 0,
        inPlaceMismatch: 0,
        trailingWhitespaceCodeLines: 0,
      };
      const row = this.blockCuts[group];
      row.texts++;
      if (result.blockCuts.trailingWhitespaceCodeLines > 0) row.trailingWhitespaceTexts++;
      for (const key of Object.keys(result.blockCuts) as (keyof BlockCuts)[])
        row[key] += result.blockCuts[key];
    }
    // Every class of texts gets a row in each refusal class, so a class that holds none prints 0.
    if (result.text && !result.operation) {
      for (const { name } of MAIN_REFUSAL_CLASSES) this.mainRefusalTexts[`${group}\t${name}`] ??= 0;
    }
    const refusalClasses = new Set<string>();
    for (const [name, field, main, head] of result.mainRefusals ?? []) {
      refusalClasses.add(name);
      const key = `${group}\t${name}\t${field}\t${main}\t${head}`;
      this.mainRefusalFields[key] = (this.mainRefusalFields[key] ?? 0) + 1;
    }
    for (const name of refusalClasses) {
      this.mainRefusalTexts[`${group}\t${name}`] =
        (this.mainRefusalTexts[`${group}\t${name}`] ?? 0) + 1;
    }
    if (result.rendering) {
      this.rendering[group] ??= { texts: 0, base: 0, head: 0, headOnly: 0, baseMissing: 0 };
      const row = this.rendering[group];
      row.texts++;
      if (result.rendering.base) row.base++;
      if (result.rendering.head) row.head++;
      if (result.rendering.head && result.rendering.base === false) row.headOnly++;
      if (result.rendering.head && result.rendering.base === undefined) row.baseMissing++;
    }
    if (result.mixedBuild) {
      this.mixedRewritten[group] = (this.mixedRewritten[group] ?? 0) + 1;
      for (const [name, originalRefused] of result.mixedBuild) {
        const key = `${group}\t${name}`;
        this.mixedRefusals[key] ??= { texts: 0, originalRead: 0, originalRefused: 0 };
        const row = this.mixedRefusals[key];
        row.texts++;
        if (originalRefused) row.originalRefused++;
        else row.originalRead++;
      }
    }
    for (const [name, inClass] of [
      [DATA_PROOF_CLASS, result.dataProof],
      [DATA_DISPATCH_CLASS, result.dataDispatch],
      [FEFF_UNDERSCORE_CLASS, result.feffUnderscore],
      [CLOSING_TAG_ITEM_CLASS, result.closingTagItem],
    ] as const) {
      if (!inClass) continue;
      for (const [field, kind] of result.outcomes) {
        const key = `${name}\t${group}\t${field}\t${kind}`;
        this.tagOutcomes[key] = (this.tagOutcomes[key] ?? 0) + 1;
      }
      if (name === DATA_PROOF_CLASS || name === DATA_DISPATCH_CLASS) {
        for (const [field, kind] of result.controlledOutcomes ?? []) {
          const key = `${name}\t${group}\t${field}\t${kind}`;
          this.tagOutcomes[key] = (this.tagOutcomes[key] ?? 0) + 1;
        }
      }
    }
    if (result.snippetFence) {
      this.snippetFence[group] ??= {
        texts: 0,
        inClass: 0,
        afterHtml: 0,
        hits: 0,
        framing: 0,
        other: 0,
        outsideHits: 0,
        outsideDiffer: 0,
      };
      const row = this.snippetFence[group];
      const fence = result.snippetFence;
      row.texts++;
      if (fence.inClass) {
        row.inClass++;
        if (fence.afterHtml) row.afterHtml++;
        row.hits += fence.hits;
        row.framing += fence.framing;
        row.other += fence.other;
      } else {
        row.outsideHits += fence.hits;
        row.outsideDiffer += fence.framing + fence.other;
      }
    }
    if (result.nel) this.addTrees(group, result);
  }

  private addTrees(group: string, result: RecordResult) {
    this.browser = true;
    const nel = result.nel ?? { pmdoc: [], engine: [] };
    this.boundaries[group] ??= { ...presence(), shapes: {} };
    const boundary = this.boundaries[group];
    if (nel.pmdoc.length > 0 || nel.engine.length > 0) {
      countPresence(boundary, nel.pmdoc.length > 0, nel.engine.length > 0);
      const held = new Set<string>();
      for (const [side, ranges] of [
        ["pmdoc", nel.pmdoc],
        ["engine", nel.engine],
      ] as const) {
        for (const range of ranges) {
          const key = `${range.mark}\t${range.isolation}`;
          boundary.shapes[key] ??= { texts: 0, pmdoc: 0, engine: 0 };
          boundary.shapes[key][side]++;
          if (!held.has(key)) {
            held.add(key);
            boundary.shapes[key].texts++;
          }
        }
      }
    }
    for (const [table, html] of [
      [this.html, result.html],
      [this.htmlBlockLines, result.htmlBlockLine],
    ] as const) {
      table[group] ??= { ...presence(), differs: 0, indentationAlone: 0 };
      if (html) {
        countPresence(table[group], html.pmdoc, html.engine);
        if (html.differs) table[group].differs++;
        if (html.indentationAlone) table[group].indentationAlone++;
      }
    }
    for (const [name, flag] of [
      [AUTOLINK_BREAK_CLASS, "hardBreak"],
      [QUOTE_MARKER_LINE_CLASS, "markerLine"],
    ] as const) {
      const byGroup = this.autolink[name] ?? {};
      this.autolink[name] = byGroup;
      byGroup[group] ??= presence();
      const inPmdoc = result.autolink?.pmdoc[flag] ?? false;
      const inEngine = result.autolink?.engine[flag] ?? false;
      if (inPmdoc || inEngine) countPresence(byGroup[group], inPmdoc, inEngine);
    }
    this.tagAlone[group] ??= { texts: 0, refuses: 0, both: 0, engine: 0, pmdoc: 0, other: 0 };
    if (result.tagAlone) {
      this.tagAlone[group].texts++;
      this.tagAlone[group][result.tagAlone]++;
    }
    if (result.brReplacement) {
      this.brReplacements[group] ??= {};
      const table = this.brReplacements[group];
      table[result.brReplacement] = (table[result.brReplacement] ?? 0) + 1;
    }
    this.tableRowLine[group] ??= {
      texts: 0,
      pmdocRow: 0,
      engineRow: 0,
      rows: 0,
      blocks: 0,
      other: 0,
    };
    if (result.tableRowLine) {
      this.tableRowLine[group].texts++;
      this.tableRowLine[group][result.tableRowLine]++;
    }
    for (const [name, tags, kinds] of [
      [DATA_PROOF_CLASS, result.dataProof, PROOF_KINDS],
      [DATA_DISPATCH_CLASS, result.dataDispatch, ["ask"]],
    ] as const) {
      this.tags[name] ??= {};
      const byGroup = this.tags[name];
      byGroup[group] ??= Object.fromEntries(
        [
          ...TAG_COLUMNS,
          ...kinds,
          "main unclosed tag",
          "main closed tag",
          "head keeps a tag",
          "head drops the tag",
        ].map((column) => [column, 0])
      );
      const row = byGroup[group];
      for (const [field, kind] of result.controlledOutcomes ?? []) {
        this.tagOutcomes[`${name}\t${group}\t${field}\t${kind}`] ??= 0;
      }
      if (!tags) continue;
      row.texts = (row.texts ?? 0) + 1;
      const reading = READING_COLUMNS[tags.reading];
      row[reading] = (row[reading] ?? 0) + 1;
      for (const kind of tags.kinds) row[kind] = (row[kind] ?? 0) + 1;
      if (tags.unclosed) row["main unclosed tag"] = (row["main unclosed tag"] ?? 0) + 1;
      if (tags.closed) row["main closed tag"] = (row["main closed tag"] ?? 0) + 1;
      if (tags.headKeepsTag !== undefined) {
        const column = tags.headKeepsTag ? "head keeps a tag" : "head drops the tag";
        row[column] = (row[column] ?? 0) + 1;
      }
    }
    this.dispatchUnknown[group] ??= 0;
    if (result.dispatchUnknown) this.dispatchUnknown[group]++;
    this.feff[group] ??= {
      texts: 0,
      pmdocTextEngineEmphasis: 0,
      bothEmphasis: 0,
      bothText: 0,
      other: 0,
    };
    if (result.feffUnderscore) {
      this.feff[group].texts++;
      this.feff[group][result.feffUnderscore]++;
    }
    this.closingTagItem[group] ??= {
      texts: 0,
      pmdocBlockEngineAbsorbed: 0,
      bothBlock: 0,
      bothAbsorbed: 0,
      other: 0,
    };
    if (result.closingTagItem) {
      this.closingTagItem[group].texts++;
      this.closingTagItem[group][result.closingTagItem]++;
    }
  }

  /** The printed tables: the kinds and the table of input class and field, then in a counts-only
   *  run the difference labels, then where the base engine's trees were there the stored-text
   *  classes. */
  lines(stage: number, countsOnly: boolean): string[] {
    const { totals } = this;
    const lines = [
      `engine-parity compare: stage ${stage}, ${this.texts + this.trees + this.operations} inputs ` +
        `(${this.texts} texts, ${this.trees} trees` +
        `${this.operations > 0 ? `, ${this.operations} operations` : ""})`,
      `kinds: a=${totals.a} b=${totals.b} c=${totals.c}; pending spelling=${totals.pending}; ` +
        `fields equal=${totals.equal}, uncompared=${totals.uncompared}`,
      "",
      "input class\tfield\ta\tb\tc\tpending spelling\tuncompared",
    ];
    for (const [key, row] of byKey(this.table)) {
      if (row.a + row.b + row.c + row.pending + row.uncompared === 0) continue;
      lines.push(`${key}\t${row.a}\t${row.b}\t${row.c}\t${row.pending}\t${row.uncompared}`);
    }
    if (countsOnly) {
      lines.push("", "input class\tfield\tkind\tdifference\tcount");
      for (const [key, count] of byKey(this.labels)) lines.push(`${key}\t${count}`);
    }
    if (Object.keys(this.mainRefusalTexts).length > 0) {
      lines.push(
        "",
        "main-refusal classes: the texts main refuses, by main's own refusal words",
        ...MAIN_REFUSAL_CLASSES.map(({ name, heading }) => `${name}: ${heading}`),
        "input class\tclass\ttexts"
      );
      for (const [key, texts] of byKey(this.mainRefusalTexts)) lines.push(`${key}\t${texts}`);
      lines.push("", "input class\tclass\tfield\tmain\thead\ttexts");
      for (const [key, texts] of byKey(this.mainRefusalFields)) lines.push(`${key}\t${texts}`);
    }
    if (Object.keys(this.rendering).length > 0) {
      lines.push(
        "",
        `${RENDERING_LIMIT_CLASS}: stored texts within the 1 MiB bound whose rendering is over it`,
        "input class\ttexts the head renders\tmain's rendering over\tthe head's rendering over\t" +
          "the head's alone\tmain did not render but the head's is over"
      );
      for (const [group, row] of byKey(this.rendering)) {
        lines.push(
          `${group}\t${row.texts}\t${row.base}\t${row.head}\t${row.headOnly}\t${row.baseMissing}`
        );
      }
    }
    if (Object.keys(this.mixedRewritten).length > 0) {
      lines.push(
        "",
        "mixed build: main reading the bytes the head stores a text as, where those differ and the head reads them back",
        "input class\ttexts the head stores otherwise"
      );
      for (const [group, texts] of byKey(this.mixedRewritten)) lines.push(`${group}\t${texts}`);
      lines.push(
        "",
        "input class\tclass main refuses the head's bytes with\ttexts\tmain read the original\tmain refused the original"
      );
      for (const [key, row] of byKey(this.mixedRefusals)) {
        lines.push(`${key}\t${row.texts}\t${row.originalRead}\t${row.originalRefused}`);
      }
    }
    if (Object.keys(this.snippetFence).length > 0) {
      lines.push(
        "",
        `${SNIPPET_FENCE_CLASS}: a code block the head's code reader reads and main's misses, and its search snippets`,
        "input class\ttexts compared\tin the class\tafter a line opening with <\thits\t" +
          "differ by framing alone\tdiffer otherwise\thits outside the class\tdiffering outside the class"
      );
      for (const [group, row] of byKey(this.snippetFence)) {
        lines.push(
          `${group}\t${row.texts}\t${row.inClass}\t${row.afterHtml}\t${row.hits}\t${row.framing}\t${row.other}\t${row.outsideHits}\t${row.outsideDiffer}`
        );
      }
    }
    lines.push("", `${HTML_SLASH_CLASS}: texts by position`, "input class\tposition\ttexts");
    for (const [key, texts] of byKey(this.htmlSlash)) lines.push(`${key}\t${texts}`);
    if (Object.keys(this.htmlSlashOutcomes).length > 0) {
      const sides = stage === 2 ? "base and head pmdoc" : "base pmdoc and head engine";
      lines.push(
        "",
        `${HTML_SLASH_CLASS}: field outcomes, ${sides}`,
        "input class\tposition\tfield\tkind\ttexts"
      );
      for (const [key, texts] of byKey(this.htmlSlashOutcomes)) lines.push(`${key}\t${texts}`);
    }
    lines.push(
      "",
      `${CRLF_CLASS}: a CR line ending the base keeps and the candidate reads as its LF form, texts by position`,
      "input class\tposition\ttexts\tin pmdoc's reading alone\tin the base engine's tree alone\tin both"
    );
    for (const [key, counts] of byKey(this.crlf)) {
      lines.push(
        `${key}\t${counts.texts}\t${counts.pmdocOnly}\t${counts.engineOnly}\t${counts.both}`
      );
    }
    if (Object.keys(this.crlfOutcomes).length > 0) {
      const sides = stage === 2 ? "base and head pmdoc" : "base pmdoc and head engine";
      lines.push(
        "",
        `${CRLF_CLASS}: field outcomes, ${sides}`,
        "input class\tposition\tfield\tkind\ttexts"
      );
      for (const [key, texts] of byKey(this.crlfOutcomes)) lines.push(`${key}\t${texts}`);
    }
    lines.push(
      "",
      `${CRLF_CLASS}: ${LONE_CR_LABEL}, texts by fact`,
      "input class\tfact\ttexts with a lone CR\tin the class"
    );
    for (const [key, row] of byKey(this.loneCr)) lines.push(`${key}\t${row.texts}\t${row.inClass}`);
    if (!this.browser) return lines;
    const presenceRow = (group: string, counts: Presence) =>
      `${group}\t${counts.texts}\t${counts.pmdocOnly}\t${counts.engineOnly}\t${counts.both}`;
    const presenceHeading =
      "input class\ttexts\tin pmdoc's tree alone\tin the engine's tree alone\tin both";
    lines.push(
      "",
      "U+0085 outside a strong, emphasis or strikethrough edge, punctuation or whitespace inside it",
      presenceHeading
    );
    for (const [group, boundary] of byKey(this.boundaries))
      lines.push(presenceRow(group, boundary));
    lines.push("", "input class\tmark\tranges\ttexts\tpmdoc's ranges\tthe engine's ranges");
    for (const [group, boundary] of byKey(this.boundaries)) {
      for (const mark of BOUNDARY_MARKS) {
        for (const isolation of ["isolated", "overlapping"]) {
          const shape = boundary.shapes[`${mark}\t${isolation}`] ?? {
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
      `${presenceHeading}\tread differently\tindentation alone differs`
    );
    for (const [group, counts] of byKey(this.html)) {
      lines.push(`${presenceRow(group, counts)}\t${counts.differs}\t${counts.indentationAlone}`);
    }
    lines.push(
      "",
      `${HTML_BLOCK_LINE_CLASS}: inline HTML with a later block-opening line at zero to three columns`,
      `${presenceHeading}\tread differently\tindentation alone differs`
    );
    for (const [group, counts] of byKey(this.htmlBlockLines)) {
      lines.push(`${presenceRow(group, counts)}\t${counts.differs}\t${counts.indentationAlone}`);
    }
    for (const name of [AUTOLINK_BREAK_CLASS, QUOTE_MARKER_LINE_CLASS]) {
      lines.push("", `${name}: ${AUTOLINK_END_HEADINGS[name]}`, presenceHeading);
      for (const [group, counts] of byKey(this.autolink[name] ?? {})) {
        lines.push(presenceRow(group, counts));
      }
    }
    lines.push(
      "",
      `${HTML_TAG_ALONE_CLASS}: a paragraph read as HTML or as text, of one inline-HTML tag alone`,
      "input class\ttexts\tpmdoc refuses, the engine reads HTML\tboth read HTML\t" +
        "the engine reads HTML, pmdoc text\tpmdoc reads HTML, the engine text\tother"
    );
    for (const [group, row] of byKey(this.tagAlone)) {
      lines.push(
        `${group}\t${row.texts}\t${row.refuses}\t${row.both}\t${row.engine}\t${row.pmdoc}\t${row.other}`
      );
    }
    lines.push(
      "",
      "html-tag-alone-paragraph: document-edit replacement consequence",
      "input class\tcaller outcome\ttexts"
    );
    for (const [group, row] of byKey(this.brReplacements)) {
      for (const [outcome, count] of byKey(row)) lines.push(`${group}\t${outcome}\t${count}`);
    }
    lines.push(
      "",
      `${TABLE_ROW_LINE_CLASS}: a line right after a table's last row, read as a row or as code or a list`,
      "input class\ttexts\tpmdoc reads a row, the engine a block\tthe engine reads a row, pmdoc a block\t" +
        "both read a row\tboth read a block\tother"
    );
    for (const [group, row] of byKey(this.tableRowLine)) {
      lines.push(
        `${group}\t${row.texts}\t${row.pmdocRow}\t${row.engineRow}\t${row.rows}\t${row.blocks}\t${row.other}`
      );
    }
    lines.push(
      "",
      `${BLOCK_CUT_CLASS}: final caller trees and head cuts against their in-place content`,
      "input class\ttexts\tblocks\tbytes only\ttree changed\trefusal changed\tsplit changed\thead in-place mismatch\ttyped fields changed"
    );
    for (const [group, row] of byKey(this.blockCuts)) {
      lines.push(
        `${group}\t${row.texts}\t${row.blocks}\t${row.bytesOnly}\t${row.treeChanged}\t${row.refusalChanged}\t${row.splitChanged}\t${row.inPlaceMismatch}\t${row.fieldsChanged}`
      );
    }
    lines.push("", TRAILING_CODE_LINES_CLASS, "input class\ttexts\tcuts");
    for (const [group, row] of byKey(this.blockCuts)) {
      lines.push(`${group}\t${row.trailingWhitespaceTexts}\t${row.trailingWhitespaceCodeLines}`);
    }
    for (const [name, heading] of [
      [
        DATA_PROOF_CLASS,
        "literal data-proof authored, flagged, approved, comment or suggestion tags",
      ],
      [DATA_DISPATCH_CLASS, "literal data-dispatch ask tags"],
    ] as const) {
      const byGroup = this.tags[name] ?? {};
      const columns = Object.keys(Object.values(byGroup)[0] ?? {});
      lines.push("", `${name}: ${heading} in stored text`, ["input class", ...columns].join("\t"));
      for (const [group, row] of byKey(byGroup)) {
        lines.push([group, ...columns.map((column) => row[column] ?? 0)].join("\t"));
      }
      const prefix = `${name}\t`;
      const outcomes = byKey(this.tagOutcomes).filter(([key]) => key.startsWith(prefix));
      for (const controlled of [false, true]) {
        const rows = outcomes.filter(
          ([key]) => key.split("\t")[2]?.startsWith("controlled:") === controlled
        );
        if (rows.length === 0) continue;
        lines.push(
          "",
          controlled
            ? `${name}: controlled-scenario caller outcomes (fixed legacy-version rebuild and approved-version upload applied to each occurrence's text, not its production history)`
            : `${name}: caller outcomes`,
          "input class\tfield\tkind\ttexts"
        );
        for (const [key, texts] of rows) lines.push(`${key.slice(prefix.length)}\t${texts}`);
      }
    }
    lines.push(
      "",
      "data-dispatch tags of a kind with no mark (a defect, no reading class)",
      "input class\ttexts"
    );
    for (const [group, texts] of byKey(this.dispatchUnknown)) lines.push(`${group}\t${texts}`);
    lines.push(
      "",
      `${FEFF_UNDERSCORE_CLASS}: a U+FEFF right before an underscore run in stored text`,
      "input class\ttexts\tmain text, engine emphasis\tboth emphasis\tboth text\tother"
    );
    for (const [group, row] of byKey(this.feff)) {
      lines.push(
        `${group}\t${row.texts}\t${row.pmdocTextEngineEmphasis}\t${row.bothEmphasis}\t${row.bothText}\t${row.other}`
      );
    }
    const feffPrefix = `${FEFF_UNDERSCORE_CLASS}\t`;
    const feffOutcomes = byKey(this.tagOutcomes).filter(([key]) => key.startsWith(feffPrefix));
    if (feffOutcomes.length > 0) {
      lines.push(
        "",
        `${FEFF_UNDERSCORE_CLASS}: caller outcomes`,
        "input class\tfield\tkind\ttexts"
      );
      for (const [key, texts] of feffOutcomes)
        lines.push(`${key.slice(feffPrefix.length)}\t${texts}`);
    }
    lines.push(
      "",
      `${CLOSING_TAG_ITEM_CLASS}: a list item opening with a closing HTML tag followed by another block`,
      "input class\ttexts\tmain keeps block, engine absorbs\tboth keep block\tboth absorb\tother"
    );
    for (const [group, row] of byKey(this.closingTagItem)) {
      lines.push(
        `${group}\t${row.texts}\t${row.pmdocBlockEngineAbsorbed}\t${row.bothBlock}\t${row.bothAbsorbed}\t${row.other}`
      );
    }
    const closingPrefix = `${CLOSING_TAG_ITEM_CLASS}\t`;
    const closingOutcomes = byKey(this.tagOutcomes).filter(([key]) =>
      key.startsWith(closingPrefix)
    );
    if (closingOutcomes.length > 0) {
      lines.push(
        "",
        `${CLOSING_TAG_ITEM_CLASS}: caller outcomes`,
        "input class\tfield\tkind\ttexts"
      );
      for (const [key, texts] of closingOutcomes) {
        lines.push(`${key.slice(closingPrefix.length)}\t${texts}`);
      }
    }
    return lines;
  }
}
