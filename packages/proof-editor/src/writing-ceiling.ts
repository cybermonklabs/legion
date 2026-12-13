import { joinSplitReferences } from "./inline-attention.js";

/**
 * What a write given a ceiling throws where the output one of its writings has assembled passes
 * the ceiling (`WritingBound`, ./engine-host.ts). The host answers it as the write's refusal of
 * the kind `ceiling`, as a read answers the element stop it throws (./element-stop.ts). The writer's
 * choice among spellings beside U+0085 (./without-empty-texts.ts) takes a whole writing that passes
 * it as one that does not fit; a standalone trial that passes its own bound refuses the write.
 */
export class PastTheCeiling extends Error {
  constructor(readonly ceiling: number) {
    super(`the writing passed ${ceiling} UTF-16 units of Markdown`);
  }
}

interface Limits {
  readonly cap: number | undefined;
  readonly input: unknown;
  trialCeiling?: number;
}

let active: Limits | undefined;
let inTrial = false;
let referenceCeiling: number | undefined;

/** Serialization and its internal syntax reads are synchronous. Restore the outer limits when a
 *  nested write finishes, including writes that stop at the construction ceiling. */
export function underTheLimits<T>(cap: number | undefined, input: unknown, write: () => T): T {
  const outer = active;
  active = { cap, input };
  try {
    return write();
  } finally {
    active = outer;
  }
}

/** Runs `write`, one textblock written alone as a root paragraph to read which spelling of it
 *  reads back, under the trial's own ceiling (`writingCeiling`). */
export function standaloneTrial<T>(write: () => T): T {
  const outer = inTrial;
  inTrial = true;
  try {
    return write();
  } finally {
    inTrial = outer;
  }
}

/** UTF-16 units a standalone trial may write for each UTF-16 unit of the document's JSON. */
export const TRIAL_UNITS_PER_INPUT_UNIT = 9;

/** UTF-16 units an image alt reference writing may write for each unit of its fitting proposal. */
export const REFERENCE_UNITS_PER_PROPOSED_UNIT = 9;

/**
 * Runs `write`, the escaped image-alt reference that ./image-alt.ts reads beside a plain proposal
 * that already fits the write, under `REFERENCE_UNITS_PER_PROPOSED_UNIT` times that proposal's
 * length. The reference and proposal differ only inside image labels:
 * - the proposal writes each alt unit as at least one unit. The escaper's worst case for an alt
 *   unit is a six-unit character reference such as `&#x20;`; a punctuation escape or a doubled
 *   backslash writes two units. The destination and title are the same in both writings.
 * - a table pads every row to each column's widest cell. A column whose widest cell is an image
 *   grows by at most that cell's factor, so every padded row and its delimiter grow by at most 9x.
 * - an escape adds no line ending, so no container prefix repeats more often in the reference.
 * So the reference is at most 9x the proposal; a reference past this bound does not fit, and the
 * caller does not use it to choose or refuse another writing.
 */
export function referenceTrial<T>(proposedUnits: number, write: () => T): T {
  const outer = referenceCeiling;
  referenceCeiling = REFERENCE_UNITS_PER_PROPOSED_UNIT * proposedUnits;
  try {
    return write();
  } finally {
    referenceCeiling = outer;
  }
}

/**
 * The ceiling of the writing about to start: the write's own, a standalone trial's, or an image
 * alt reference's (`referenceTrial`).
 *
 * Whether a trial's spelling reads back decides which candidate the writer keeps, so a trial must
 * not stop at the document's ceiling: a stopped trial would let a later candidate in. A trial
 * writes one textblock alone, so it has none of what makes a document's writing outgrow its tree:
 * no table pads its rows and no container repeats its prefix on each line. What it writes is:
 * - each UTF-16 unit of the textblock's text at most as a character reference with a backslash
 *   before it (`withReference`, ./inline-attention.ts), `\&#xHHHH;`, nine units, and a split
 *   surrogate pair as one half and the other's reference, nine units for two. The JSON holds that
 *   unit as at least one unit.
 * - code, at most its text and two fences one unit longer than its longest backtick run, plus
 *   two padding spaces: 3n + 4 units for n text units, covered by 9n and the node's JSON structure.
 * - each mark's opening and closing syntax: at most four delimiters, or a link's brackets and
 *   parentheses and its destination/title, or a span's tags and attributes. A string attribute
 *   unit is escaped once, at most as an eight-unit reference or six-unit HTML entity. Fixed syntax
 *   is at most 96 units per mark/node; its JSON type entry alone is at least 16 units (144 at this
 *   factor). A mark split across text nodes is charged once per node carrying it, where the JSON
 *   repeats that mark and its attributes too. Images and footnote references have the same
 *   string-attribute bound and less fixed syntax; a hard break needs two units.
 * - one line ending after the paragraph.
 * So a trial writes at most nine units for each unit of the JSON, and one more.
 * "standalone trials stay within their bound" (../tests/writing-ceiling.test.ts) measures the
 * shapes that come nearest.
 * A trial that passes this bound throws, and the write refuses rather than move to a later
 * candidate.
 */
export function writingCeiling(ceiling: number | undefined): number | undefined {
  if (ceiling === undefined || active === undefined) return ceiling;
  if (!inTrial) return referenceCeiling ?? ceiling;
  active.trialCeiling ??= TRIAL_UNITS_PER_INPUT_UNIT * JSON.stringify(active.input).length + 1;
  return active.trialCeiling;
}

/** Whole-character references are joined after candidate selection, so count their final UTF-8
 *  bytes here rather than the intermediate UTF-16 units the construction ceiling counts. */
export function fitsTheCap(writing: string): boolean {
  if (active?.cap === undefined) return true;
  return new TextEncoder().encode(joinSplitReferences(writing)).length <= active.cap;
}
