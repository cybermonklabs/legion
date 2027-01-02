import type { DispatchGet } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import { graphRecordFormat } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  type MarkedEntries,
  readMarkedEntries,
} from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import {
  appendDayRecord,
  type RecordDeps,
  readRecordDocument,
  recordName,
  recordSlug,
} from "../../../skills/owner-proxy/scripts/lib/record-doc.ts";
import { type GraphEntry, parseGraphEntry, recordedEntry, renderGraphEntry } from "./entry.ts";

const SECTION = "graph_items";
const CODEC = {
  section: SECTION,
  parse: (value: unknown) => recordedEntry(parseGraphEntry(value)),
  render: renderGraphEntry,
};

export type RecordEntries = MarkedEntries<GraphEntry>;

export function readRecordEntries(markdown: string): RecordEntries {
  return readMarkedEntries(
    markdown,
    SECTION,
    parseGraphEntry,
    (raw) => graphRecordFormat(raw) !== "typed"
  );
}

export function appendRecordEntry(deps: RecordDeps, project: string, entry: GraphEntry) {
  return appendDayRecord(deps, project, entry, CODEC);
}

export async function readDayRecord(
  get: DispatchGet,
  project: string,
  day: string
): Promise<RecordEntries | null> {
  const doc = await readRecordDocument(
    get,
    project,
    recordSlug(day),
    `${recordName(day)} of project ${project}`
  );
  return doc === null ? null : readRecordEntries(doc.markdown);
}
