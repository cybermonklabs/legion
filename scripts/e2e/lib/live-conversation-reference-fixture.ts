// `main`'s drawing read back from `main`'s view's reports as `main-view.json` holds them
// (`MainReference`), of sessions other than those the head's view of a test draws: a recording of
// `main`'s view, and the reports of a `checkPhase` run on `main`'s view of the test's own rows.
import type { Check, Result } from "./live-conversation-check";
import {
  type DrawnRow,
  PAGE_ROWS,
  type PageRecord,
  type PageRow,
  type RecordedPage,
  type ReferenceCase,
} from "./live-conversation-reference";
import { blocks, type Fields, fields, text } from "./live-conversation-runtime";

/**
 * A case's observation (`Result`) as a report holds it, or undefined where the report holds none,
 * or holds it without each row taken for the case.
 */
function recordedResult(value: unknown): Result | undefined {
  const { count, index, source, misses, transport, wireKeys, rows } = fields(value);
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
  return {
    count,
    index,
    source,
    ...(Array.isArray(misses) && misses.length > 0 && { misses: misses.map(text) }),
    transport,
    wireKeys: wireKeys.map(text),
    rows: drawn,
  };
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
 * `main`'s drawing, read from the reports `main`'s view recorded of a phase (`cases`) of sessions
 * other than those the head's view draws. The head's view takes each recorded case in the order
 * its own cases come, by phase, kind and operation, never by a row's id.
 */
export class MainReference {
  /** The reports' frames are other sessions', whose ids differ from those the head's view draws. */
  readonly sameFrames = false;
  private readonly cases = new Map<string, Fields[]>();
  private readonly taken = new Map<string, number>();
  private readonly pages = new Map<string, (RecordedPage | undefined)[]>();
  private readonly pagesTaken = new Map<string, number>();

  constructor(cases: readonly unknown[]) {
    for (const item of blocks([...cases])) {
      if (item.kind === PAGE_ROWS) {
        const phase = text(item.phase);
        this.pages.set(phase, [...(this.pages.get(phase) ?? []), recordedPages(item.page)]);
        continue;
      }
      // A report a phase adds after its cases observes no case.
      if (item.witness === undefined && item.beforeReload === undefined) continue;
      const key = JSON.stringify([text(item.phase), text(item.kind), text(item.operation)]);
      const items = this.cases.get(key);
      if (items) items.push(item);
      else this.cases.set(key, [item]);
    }
  }

  /** `main`'s drawing of the next case of `phase` with `check`'s kind and operation, or why the
   *  report holds none. */
  take(phase: string, check: Pick<Check, "kind" | "operation">): ReferenceCase | string {
    const key = JSON.stringify([phase, check.kind, check.operation]);
    const at = this.taken.get(key) ?? 0;
    this.taken.set(key, at + 1);
    const item = this.cases.get(key)?.[at];
    if (item === undefined) return "main's view recorded no such case";
    const beforeReload = recordedResult(item.beforeReload);
    const afterReload = recordedResult(item.afterReload);
    if (item.witness === undefined || !beforeReload || !afterReload) {
      return "main's view recorded no drawing of this case";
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
   *  records no more of that phase's pages, or a page without each of its rows. */
  takePage(phase: string): RecordedPage | undefined {
    const at = this.pagesTaken.get(phase) ?? 0;
    this.pagesTaken.set(phase, at + 1);
    return this.pages.get(phase)?.[at];
  }
}
