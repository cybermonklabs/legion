import type { GraphEntry } from "../../skills/owner-proxy/scripts/kinds/graph-items/entry.ts";
import {
  type RecordEntries,
  readDayRecord,
} from "../../skills/owner-proxy/scripts/kinds/graph-items/record.ts";
import { type DispatchGet, Unreadable } from "../../skills/owner-proxy/scripts/lib/commands.ts";
import { recordName } from "../../skills/owner-proxy/scripts/lib/record-doc.ts";
import type { Findings } from "./findings.ts";

export interface Log {
  source: string;
  entries: GraphEntry[];
  bad: { where: string; raw: unknown; why: string }[];
  whole: Set<string>;
  found: number;
  complete: boolean;
}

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

export function noteBadLines(log: Log, findings: Findings): void {
  for (const bad of log.bad) {
    findings.unknown.push(`${bad.where}, is not a graph_items entry: ${bad.why}`);
  }
}
