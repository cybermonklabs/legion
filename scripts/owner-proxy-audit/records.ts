// The kind's entries, read from the day documents of the records project.
import type { GraphEntry } from "../owner-proxy/graph/entry.ts";
import { type RecordEntries, readDayRecord, recordName } from "../owner-proxy/graph/record-doc.ts";
import { type DispatchGet, Unreadable } from "../owner-proxy/graph/source.ts";
import type { Findings } from "./findings.ts";

export interface Log {
  /** What the entries were read from, as a report names it. */
  source: string;
  entries: GraphEntry[];
  bad: { where: string; raw: unknown; why: string }[];
  /** The days whose document was read with every block of the kind an entry, or that have none. */
  whole: Set<string>;
  /** How many of the days had a document. */
  found: number;
  /** Every day was read whole, so an entry no read found is not in any of them. */
  complete: boolean;
}

/**
 * The kind's entries in the day documents of `project`: a day with no document is a line of the
 * report, and a window with none at all is unknown, never an empty record.
 */
export async function readRecords(
  get: DispatchGet,
  project: string,
  days: readonly string[],
  findings: Findings
): Promise<Log> {
  const span = `of project ${project} from ${days[0]} to ${days.at(-1)}`;
  const log: Log = {
    source: `the record documents ${span}`,
    entries: [],
    bad: [],
    whole: new Set(),
    found: 0,
    complete: false,
  };
  let absent = 0;
  for (const day of days) {
    let read: RecordEntries | null;
    try {
      read = await readDayRecord(get, project, day);
    } catch (error) {
      if (!(error instanceof Unreadable)) throw error;
      findings.unknown.push(error.message);
      continue;
    }
    if (read === null) {
      // A day with no document holds no entry: nothing of it is unread.
      absent += 1;
      log.whole.add(day);
      findings.lines.push(`no record document for ${day}`);
      continue;
    }
    log.found += 1;
    log.entries.push(...read.entries);
    for (const bad of read.bad) {
      log.bad.push({ ...bad, where: `${recordName(day)} of project ${project}, line ${bad.line}` });
    }
    if (read.bad.length === 0) log.whole.add(day);
  }
  if (absent === days.length) findings.unknown.push(`no record document ${span}`);
  log.complete = days.every((day) => log.whole.has(day));
  return log;
}

/** A block of the kind that holds no entry makes its document unreadable, never one entry short. */
export function noteBadLines(log: Log, findings: Findings): void {
  for (const bad of log.bad) {
    findings.unknown.push(`${bad.where}, is not a graph_items entry: ${bad.why}`);
  }
}
