// `main`'s own drawing of one revision's plugins as a reference run records it (`MainReference`),
// and how a run of the same plugins on the head's web is judged against it: each case row by row
// (`referenceProblems`, `reloadChanges`), every row of the page (`pageProblems`), and the pairs
// whose words no rule compares, which the run's log prints (`unjudgedWords`, `reportLines`).
import type { Wire } from "./live-conversation-browser";
import type { Check, Report, Result } from "./live-conversation-check";
import { blocks, type Fields, fields, text } from "./live-conversation-runtime";

/**
 * One row taken for a case: its index among the drawn rows, its place among those that are no
 * Send's (`place`), the style it is drawn in (its `data-testid`), the source heading an event row
 * names, whether it is the case's own native row, its words as drawn, whitespace aside, at most
 * `keptWords` characters of them (`drawnWords`), the id and the time of the frame they are read
 * against (`frameId`, `frameAt`), and digests of its words as drawn (`drawn`) and of that frame's
 * words (`frame`), with whether those are the frame's words (`own`), where the observation holds
 * that frame.
 */
export type DrawnRow = {
  index: number;
  place: number;
  style: string;
  source: string | null;
  native: boolean;
  drawnWords: string;
  frameId?: string;
  frameAt?: number;
  words: { drawn: string; frame?: string; own?: boolean };
};

/** The source headings an older plugin's compaction row names, Claude Code's and Oh My Pi's: the
 *  model writes its summary anew each run. */
const compactionHeadings: readonly string[] = [
  "Claude Code compaction:",
  "Oh My Pi compaction summary:",
];

/** Whether `main` drew a row under a compaction's heading. */
function compactionRow({ source }: Pick<DrawnRow, "source">): boolean {
  return source !== null && compactionHeadings.includes(source);
}

/**
 * What differs between a case as the head's web drew it (`observed`) and as `main`'s own web drew
 * that case of the same plugins (`recorded`, from a `MainReference`). A case `main` drew must be
 * drawn as many times as `main` drew it, each row paired with `main`'s row of the same order: at
 * its place (`placed`, all but a Send, which stands at its journal place), with its frame in the
 * same order among the case's rows, in its style, under its source heading, with its words. Words
 * compare across the runs only where both frames hold the same words; where they differ, a row
 * must hold its own frame's words exactly where `main`'s row held its own, except a model's
 * (`modelWords`). A compaction's summary, which `main`'s row names by its heading, is not
 * compared at all. Where `main`'s row passed the case's own check, the head's must too. A case
 * `main` drew no row of must have none, and no frame where `main`'s stack carried none. A row
 * that is not the person's and that the head's web draws as an event row on purpose (`restyled`)
 * keeps its count, place and frame order and is judged by that event check alone.
 */
export function referenceProblems(
  observed: Result,
  recorded: Result,
  { restyled, modelWords, placed }: { restyled: boolean; modelWords: boolean; placed: boolean }
): string[] {
  const failures: string[] = [];
  if (recorded.count === 0) {
    if (observed.count > 0) {
      failures.push(`${observed.count} matching rendered rows, where main's web draws none`);
    }
    if (observed.transport && !recorded.transport) {
      failures.push("a frame of this row crossed the transport, where main's stack carried none");
    }
    return failures;
  }
  if (!observed.transport) failures.push("no matching frame");
  if (observed.count !== recorded.count) {
    failures.push(
      `${observed.count} matching rendered rows, where main's web draws ${recorded.count}`
    );
  }
  // Other events can share a case's heading, each under its own identity, as `main` drew them.
  if (observed.wireKeys.length > Math.max(1, recorded.wireKeys.length)) {
    failures.push("duplicate wire identities");
  }
  if (observed.count === 0) return failures;
  if (restyled ? !observed.source : recorded.source && !observed.source) {
    failures.push("wrong frame shape, source or rendered content");
  }
  const reordered = frameOrderChanges(observed.rows, recorded.rows);
  for (const [at, mine] of observed.rows.entries()) {
    const main = recorded.rows[at];
    if (main === undefined) break;
    const which = recorded.count > 1 ? `row ${at + 1} of ${recorded.count}: ` : "";
    if (placed && mine.place !== main.place) {
      failures.push(`${which}drawn at ${mine.place}, where main's web draws it at ${main.place}`);
    }
    if (reordered.has(at)) {
      failures.push(
        `${which}drawn in another order among the case's rows than main's web draws it`
      );
    }
    if (restyled) continue;
    if (mine.style !== main.style) {
      failures.push(`${which}drawn as ${mine.style}, where main's web draws ${main.style}`);
    }
    if (mine.source !== main.source) {
      failures.push(
        `${which}drawn under ${mine.source ?? "no source heading"}, where main's web draws it under ${main.source ?? "none"}`
      );
    }
    if (!compactionRow(main) && otherWords(mine.words, main.words, modelWords)) {
      failures.push(`${which}drawn in other words than main's web draws`);
    }
  }
  return failures;
}

/**
 * The pairs of a case's rows whose frames stand in the reverse order among the case's rows of the
 * one `main`'s frames stand in, by each row's own time (`frameAt`), among the pairs whose frames
 * both observations hold: two rows of one heading the head's web swaps keep `main`'s places and
 * styles, and only their frames show the swap. Two frames of one time in either run, whose order
 * the stream breaks by its own tie, reverse nothing.
 */
function frameOrderChanges(
  mine: readonly { frameAt?: number }[],
  main: readonly { frameAt?: number }[]
): Set<number> {
  const paired = mine.flatMap((row, at) => {
    const theirs = main[at]?.frameAt;
    return row.frameAt === undefined || theirs === undefined
      ? []
      : [{ at, mine: row.frameAt, main: theirs }];
  });
  const reversed = new Set<number>();
  for (const one of paired) {
    for (const other of paired) {
      if ((one.mine - other.mine) * (one.main - other.main) < 0) reversed.add(one.at);
    }
  }
  return reversed;
}

/**
 * Whether a row's words (`mine`) differ from those of `main`'s row of the same order: its drawn
 * words where both frames hold the same words; elsewhere, unless they are a model's
 * (`modelWords`), whether it holds its own frame's words otherwise than `main`'s row holds its
 * own, either way. A row whose frame its observation does not hold, as one the opening replay drew
 * before the live frames began, is compared where the reload's replay holds it.
 */
function otherWords(
  mine: DrawnRow["words"],
  main: DrawnRow["words"],
  modelWords: boolean
): boolean {
  if (mine.frame === undefined || main.frame === undefined) return false;
  return mine.frame === main.frame
    ? mine.drawn !== main.drawn
    : !modelWords && mine.own !== main.own;
}

/** A pair of rows whose words a run against `main`'s drawing does not compare (`unjudgedWords`):
 *  the observation (`when`), the row's order among `main`'s rows of the case, and each run's frame
 *  id and drawn words. */
export type UnjudgedWords = {
  when: string;
  row: number;
  of: number;
  main: { frame?: string; words: string };
  head: { frame?: string; words: string };
};

/**
 * The pairs of a case's rows, in `main`'s order, whose words `referenceProblems` does not compare,
 * as observation `when` drew them: a compaction's, whose summary the model writes anew; one whose
 * frame either observation does not hold; a model's (`modelWords`) whose frames differ, which
 * only its case's own check judges; and one whose frames differ where neither row holds its own
 * frame's words, which leaves nothing of `main`'s row to hold the head's row to. A row the head's
 * web restyles on purpose (`restyled`) is judged by its own event check instead.
 */
export function unjudgedWords(
  when: string,
  observed: Result,
  recorded: Result,
  { restyled, modelWords }: { restyled: boolean; modelWords: boolean }
): UnjudgedWords[] {
  if (restyled) return [];
  return observed.rows.flatMap((mine, at) => {
    const main = recorded.rows[at];
    if (main === undefined) return [];
    if (!compactionRow(main) && !wordsUncompared(mine.words, main.words, modelWords)) return [];
    return [
      {
        when,
        row: at + 1,
        of: recorded.count,
        main: { frame: main.frameId, words: main.drawnWords },
        head: { frame: mine.frameId, words: mine.drawnWords },
      },
    ];
  });
}

/**
 * Whether `otherWords` leaves a pair's words uncompared: one whose frame either observation does
 * not hold, a model's (`modelWords`) whose frames differ, and one whose frames differ where neither
 * row holds its own frame's words.
 */
function wordsUncompared(
  mine: DrawnRow["words"],
  main: DrawnRow["words"],
  modelWords: boolean
): boolean {
  if (mine.frame === undefined || main.frame === undefined) return true;
  return mine.frame !== main.frame && (modelWords || (main.own === false && mine.own === false));
}

/** The line of the run's log that shows a pair of rows whose words are not compared. */
export function unjudgedLine(
  { phase, kind }: Pick<Report, "phase" | "kind">,
  { when, row, of, main, head }: UnjudgedWords
): string {
  const side = ({ frame, words }: UnjudgedWords["main"]) =>
    `${frame ?? "no frame"} ${JSON.stringify(words)}`;
  return `Words not compared: ${phase} / ${kind}, ${when}, row ${row} of ${of}: main ${side(main)} | head ${side(head)}`;
}

/**
 * The lines of the run's log for a case's report: its verdict, with `expectation` beside it, each
 * failure, and each pair whose words the run did not compare (`unjudgedLine`).
 */
export function reportLines(item: Report, expectation: string): string[] {
  return [
    `${item.verdict ?? "FAIL"} ${item.phase} / ${item.kind}${expectation}`,
    ...item.failures.map((failure) => `  ${failure}`),
    ...(item.wordsNotCompared ?? []).map((pair) => unjudgedLine(item, pair)),
  ];
}

/**
 * Where a case `main` drew changed across the reload otherwise than `main`'s rows did, from the
 * live observation (`before`) to the reload's (`after`): its count, wherever `main`'s stayed the
 * same, and row k by row k each row's place, style, source heading and drawn words, wherever
 * `main`'s row kept them (`recorded`). Only what `main`'s web itself changed may change.
 */
export function reloadChanges(before: Result, after: Result, recorded: ReferenceCase): string[] {
  const { beforeReload: mainBefore, afterReload: mainAfter } = recorded;
  const failures: string[] = [];
  if (mainBefore.count === mainAfter.count && before.count !== after.count) {
    failures.push(
      `reload changed its rows from ${before.count} to ${after.count}, where main's web kept ${mainBefore.count}`
    );
  }
  const kept: [string, (row: DrawnRow) => unknown][] = [
    ["place", (row) => row.place],
    ["style", (row) => row.style],
    ["source heading", (row) => row.source],
    ["drawn words", (row) => row.words.drawn],
  ];
  for (const [at, mainLive] of mainBefore.rows.entries()) {
    const [mainReloaded, mine, mineReloaded] = [
      mainAfter.rows[at],
      before.rows[at],
      after.rows[at],
    ];
    if (mainReloaded === undefined || mine === undefined || mineReloaded === undefined) continue;
    const which = mainAfter.count > 1 ? `row ${at + 1} of ${mainAfter.count}: ` : "";
    for (const [what, of] of kept) {
      if (of(mainLive) === of(mainReloaded) && of(mine) !== of(mineReloaded)) {
        failures.push(
          `${which}reload changed its ${what}, which main's web kept across its reload`
        );
      }
    }
  }
  return failures;
}

/**
 * A case's observation (`Result`) as a report holds it, or undefined where the report holds none,
 * or holds it without each row taken for the case.
 */
function recordedResult(value: unknown): Result | undefined {
  const { count, index, source, transport, wireKeys, rows } = fields(value);
  if (
    typeof count !== "number" ||
    typeof index !== "number" ||
    typeof source !== "boolean" ||
    typeof transport !== "boolean" ||
    !Array.isArray(wireKeys) ||
    !Array.isArray(rows)
  ) {
    return undefined;
  }
  const drawn = rows.flatMap(recordedRow);
  if (drawn.length !== count || rows.length !== count) return undefined;
  return { count, index, source, transport, wireKeys: wireKeys.map(text), rows: drawn };
}

/** A row's word digests (`DrawnRow`'s `words`) as a report holds them, or undefined where it
 *  holds no digest of the row's drawn words. */
function recordedWords(value: unknown): DrawnRow["words"] | undefined {
  const { drawn, frame, own } = fields(value);
  if (typeof drawn !== "string") return undefined;
  return {
    drawn,
    ...(typeof frame === "string" && { frame }),
    ...(typeof own === "boolean" && { own }),
  };
}

/** A row taken for a case (`DrawnRow`) as a report holds it, or none where it holds less. */
function recordedRow(value: unknown): DrawnRow[] {
  const { index, place, style, source, native, drawnWords, frameId, frameAt, words } =
    fields(value);
  const read = recordedWords(words);
  if (
    typeof index !== "number" ||
    typeof place !== "number" ||
    typeof style !== "string" ||
    typeof native !== "boolean" ||
    typeof drawnWords !== "string" ||
    read === undefined
  ) {
    return [];
  }
  if (source !== null && typeof source !== "string") return [];
  return [
    {
      index,
      place,
      style,
      source: typeof source === "string" ? source : null,
      native,
      drawnWords,
      ...(typeof frameId === "string" && { frameId }),
      ...(typeof frameAt === "number" && { frameAt }),
      words: read,
    },
  ];
}

/** One case of a `MainReference`: what `main`'s web drew of it live and after the reload, and, for
 *  a post-mode case, how many display-only mode records its journal kept (`displayRecordsWanted`). */
export type ReferenceCase = { beforeReload: Result; afterReload: Result; displayRecords?: number };

/**
 * `main`'s own drawing of one revision's plugins (`revision`), read from the report of a
 * `--baseline --older-dispatch` run of them at `path`. A run of the same plugins on the head's web
 * takes each recorded case in the order its own cases come, by phase, kind and operation, never by
 * a row's id, which differs from run to run.
 */
export class MainReference {
  readonly path: string;
  readonly revision: string;
  private readonly cases = new Map<string, Fields[]>();
  private readonly taken = new Map<string, number>();
  private readonly pages = new Map<string, RecordedPage[]>();
  private readonly pagesTaken = new Map<string, number>();

  constructor(path: string, report: unknown) {
    this.path = path;
    const recorded = fields(report);
    if (recorded.label !== "baseline" || recorded.olderDispatch !== true) {
      throw new Error(`${path} is no report of a --baseline --older-dispatch run`);
    }
    const revision = /^[0-9a-f]{40}(?= |$)/.exec(text(recorded.plugins))?.[0];
    if (revision === undefined) {
      throw new Error(`${path} names no revision its plugins were built from`);
    }
    this.revision = revision;
    for (const item of blocks(recorded.cases)) {
      if (item.kind === PAGE_ROWS) {
        const phase = text(item.phase);
        const page = recordedPages(item.page);
        if (page === undefined) {
          throw new Error(
            `${path} records ${phase}'s page without each row main drew of it: record the reference with this checkout`
          );
        }
        this.pages.set(phase, [...(this.pages.get(phase) ?? []), page]);
        continue;
      }
      // A report a phase adds after its cases observes no case.
      if (item.witness === undefined && item.beforeReload === undefined) continue;
      // An observation recorded without each row `main` drew of it cannot judge a run row by row,
      // so the run refuses the report before its stack starts.
      for (const observed of [item.beforeReload, item.afterReload]) {
        if (observed !== undefined && recordedResult(observed) === undefined) {
          throw new Error(
            `${path} records ${text(item.phase)} / ${text(item.kind)} without each row main drew of it: record the reference with this checkout`
          );
        }
      }
      const key = JSON.stringify([text(item.phase), text(item.kind), text(item.operation)]);
      const items = this.cases.get(key);
      if (items) items.push(item);
      else this.cases.set(key, [item]);
    }
    if (this.cases.size === 0) throw new Error(`${path} records no case`);
    if (this.pages.size === 0) {
      throw new Error(
        `${path} records no rows of any page main drew: record the reference with this checkout`
      );
    }
  }

  /** `main`'s drawing of the next case of `phase` with `check`'s kind and operation, or why the
   *  report holds none. */
  take(phase: string, check: Pick<Check, "kind" | "operation">): ReferenceCase | string {
    const key = JSON.stringify([phase, check.kind, check.operation]);
    const at = this.taken.get(key) ?? 0;
    this.taken.set(key, at + 1);
    const item = this.cases.get(key)?.[at];
    if (item === undefined) return "the reference run recorded no such case";
    const beforeReload = recordedResult(item.beforeReload);
    const afterReload = recordedResult(item.afterReload);
    if (item.witness === undefined || !beforeReload || !afterReload) {
      return "the reference run did not record main's drawing of this case";
    }
    const hook = fields(item.hook);
    return {
      beforeReload,
      afterReload,
      ...(hook.kind === "post-mode context hook" &&
        Array.isArray(hook.displayRecordIds) && { displayRecords: hook.displayRecordIds.length }),
    };
  }

  /** Every row `main`'s web drew of the next page of `phase`, or undefined where the report
   *  records no more of that phase's pages. */
  takePage(phase: string): RecordedPage | undefined {
    const at = this.pagesTaken.get(phase) ?? 0;
    this.pagesTaken.set(phase, at + 1);
    return this.pages.get(phase)?.[at];
  }

  /** How many of the report's cases no case of this run took. */
  untaken(): number {
    let left = 0;
    for (const [key, items] of this.cases) {
      left += Math.max(0, items.length - (this.taken.get(key) ?? 0));
    }
    return left;
  }
}

/** The kind of the report each phase adds of every row its page draws (`PageRecord`). */
export const PAGE_ROWS = "rows of the page";

/** How many characters of a page row's drawn words a failure names it by. */
const pageWords = 60;

/** A row of the page: its id, its style, the source heading an event row names, its drawn words as
 *  a case's row keeps them (`drawnWords`), whether they are a model's (`model`), the time of its
 *  own frame (`frameAt`), whether the head's web draws it in another style on purpose, as a case
 *  it takes does (`restyled`), and the digests a case's row keeps (`words`). */
export type PageRow = {
  id: string;
  style: string;
  source: string | null;
  drawnWords: string;
  model: boolean;
  frameAt?: number;
  restyled?: boolean;
  words: DrawnRow["words"];
};

/** Every row an observation drew of the page, in order, taken by a case or not: each that is no
 *  Send's (`rows`), and each Send row (`sends`), which stands at its journal place. */
export type PageRecord = { rows: PageRow[]; sends: PageRow[] };

/** What a reference records of one phase's page, live and after the reload. */
export type RecordedPage = { beforeReload: PageRecord; afterReload?: PageRecord };

/**
 * What differs between every row an observation drew of the page (`observed`) and every row
 * `main`'s web drew in the same observation (`recorded`), taken by a case or not: each row that is
 * no Send's is paired with `main`'s of the same order, in its style, under its source heading and
 * in its words, and each Send row with `main`'s Send row of the same order, in its words. Words
 * compare as a case's row's do (`otherWords`), a model's whose frames differ not at all, and each
 * pair's frames stand in the order `main`'s do, by each row's own frame time, as a case's rows'
 * frames do (`frameOrderChanges`). Each row drawn otherwise, more or fewer, is named by its id and
 * first words.
 */
export function pageProblems(observed: PageRecord, recorded: PageRecord): string[] {
  return [
    ...pagePairProblems("row", observed.rows, recorded.rows, true),
    ...pagePairProblems("Send row", observed.sends, recorded.sends, false),
  ];
}

function pagePairProblems(
  what: string,
  mine: readonly PageRow[],
  main: readonly PageRow[],
  styled: boolean
): string[] {
  const named = ({ id, drawnWords }: PageRow) =>
    `${id} ${JSON.stringify(drawnWords.slice(0, pageWords))}`;
  const drawnAs = ({ style, source }: PageRow) =>
    source === null ? style : `${style} under ${source}`;
  const failures: string[] = [];
  const reordered = frameOrderChanges(mine, main);
  for (let at = 0; at < Math.max(mine.length, main.length); at++) {
    const head = mine[at];
    const theirs = main[at];
    const which = `${what} ${at + 1} of the page`;
    if (theirs === undefined) {
      if (head !== undefined) {
        failures.push(`${which}, ${named(head)}, is drawn where main's web draws none`);
      }
      continue;
    }
    if (head === undefined) {
      failures.push(`${which} is not drawn, where main's web draws ${named(theirs)}`);
      continue;
    }
    // A row the head's web restyles on purpose keeps its place and order, and is judged by the
    // event check of the case that takes it.
    const restyled = head.restyled === true;
    const otherwise = [
      ...(styled && !restyled && (head.style !== theirs.style || head.source !== theirs.source)
        ? [`as ${drawnAs(head)}, where main's web draws ${drawnAs(theirs)}`]
        : []),
      ...(!restyled && otherWords(head.words, theirs.words, head.model || theirs.model)
        ? ["in other words than main's web draws"]
        : []),
      ...(reordered.has(at)
        ? ["in another order among the page's rows than main's web draws it"]
        : []),
    ];
    if (otherwise.length > 0) {
      failures.push(
        `${which}, ${named(head)}, is drawn ${otherwise.join(" and ")}, beside main's ${named(theirs)}`
      );
    }
  }
  return failures;
}

/**
 * The pairs of the page's rows, in `main`'s order, whose words `pageProblems` does not compare
 * (`wordsUncompared`), as observation `when` drew them, Send rows apart: each with each run's frame
 * id and drawn words, for a person to judge. A row the head's web restyles on purpose is judged by
 * its case's event check instead.
 */
export function pageUnjudgedWords(
  when: string,
  observed: PageRecord,
  recorded: PageRecord
): UnjudgedWords[] {
  const pairs = (which: string, mine: readonly PageRow[], main: readonly PageRow[]) =>
    mine.flatMap((head, at): UnjudgedWords[] => {
      const theirs = main[at];
      if (theirs === undefined || head.restyled === true) return [];
      if (!wordsUncompared(head.words, theirs.words, head.model || theirs.model)) return [];
      const side = ({ id, words, drawnWords }: PageRow) => ({
        ...(words.frame !== undefined && { frame: id }),
        words: drawnWords,
      });
      return [{ when: which, row: at + 1, of: main.length, main: side(theirs), head: side(head) }];
    });
  return [
    ...pairs(when, observed.rows, recorded.rows),
    ...pairs(`${when}, Send rows`, observed.sends, recorded.sends),
  ];
}

/** A row of the page as a report holds it (`PageRow`), or undefined where it holds less. */
function recordedPageRow(value: unknown): PageRow | undefined {
  const { id, style, source, drawnWords, model, frameAt, restyled, words } = fields(value);
  const read = recordedWords(words);
  if (
    typeof id !== "string" ||
    typeof style !== "string" ||
    (source !== null && typeof source !== "string") ||
    typeof drawnWords !== "string" ||
    typeof model !== "boolean" ||
    read === undefined
  ) {
    return undefined;
  }
  return {
    id,
    style,
    source: typeof source === "string" ? source : null,
    drawnWords,
    model,
    ...(typeof frameAt === "number" && { frameAt }),
    ...(restyled === true && { restyled }),
    words: read,
  };
}

/** A page as a report holds it (`PageRecord`), or undefined where it holds less. */
function recordedPage(value: unknown): PageRecord | undefined {
  const { rows, sends } = fields(value);
  if (!Array.isArray(rows) || !Array.isArray(sends)) return undefined;
  const kept = rows.flatMap((row) => recordedPageRow(row) ?? []);
  const keptSends = sends.flatMap((row) => recordedPageRow(row) ?? []);
  return kept.length === rows.length && keptSends.length === sends.length
    ? { rows: kept, sends: keptSends }
    : undefined;
}

/** One phase's page as a report holds it, live and after the reload, or undefined where it holds
 *  less. */
function recordedPages(value: unknown): RecordedPage | undefined {
  const page = fields(value);
  const beforeReload = recordedPage(page.beforeReload);
  if (beforeReload === undefined) return undefined;
  if (page.afterReload === undefined) return { beforeReload };
  const afterReload = recordedPage(page.afterReload);
  return afterReload === undefined ? undefined : { beforeReload, afterReload };
}

/**
 * How many display-only mode records a post-mode case's journal must keep: as many as `main`'s own
 * run of the same plugins kept, where a reference records that (`record`), else none for a
 * baseline's older plugins and three for the head's.
 */
export function displayRecordsWanted(
  baseline: boolean,
  record: ReferenceCase | string | undefined
): number {
  if (typeof record === "object" && record.displayRecords !== undefined) {
    return record.displayRecords;
  }
  return baseline ? 0 : 3;
}

/**
 * The rows no case but its own takes (`assess`'s `compactions`): the own row of each case, by the
 * id this run gives it (`ids`, by case), where `main` drew that case's own row under a compaction's
 * heading (`recorded`). Only `main`'s recorded row names a compaction, never a row of this run, and
 * any other row of this run that quotes a case's words still counts there.
 */
export function mainCompactions(
  ids: readonly (string | undefined)[],
  recorded: readonly (ReferenceCase | string | undefined)[]
): Set<string> {
  return new Set(
    ids.flatMap((id, index) => {
      const record = recorded[index];
      if (id === undefined || typeof record !== "object") return [];
      const compaction = [record.beforeReload, record.afterReload].some(({ rows }) =>
        rows.some((drawn) => drawn.native && compactionRow(drawn))
      );
      return compaction ? [id] : [];
    })
  );
}

/**
 * The rows no case but its own takes in the run that records `main`'s drawing
 * (`--records-reference`): the own row of each case (`ids`, by case) whose own frame, among the
 * page's frames (`wires`), names a compaction's heading first, as an older plugin's compaction
 * frame does in place of a kind.
 */
export function frameCompactions(
  ids: readonly (string | undefined)[],
  wires: readonly Wire[]
): Set<string> {
  const own = new Set(ids.filter((id) => id !== undefined));
  return new Set(
    wires.flatMap(({ frame }) => {
      if (frame.kind !== "message") return [];
      const message = fields(frame.message);
      const id = text(message.id);
      const first = blocks(message.parts)[0];
      const heading = first?.type === "text" ? text(first.text) : "";
      return own.has(id) && compactionHeadings.includes(heading) ? [id] : [];
    })
  );
}
