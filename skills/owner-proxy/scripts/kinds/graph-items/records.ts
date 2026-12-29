import { type DispatchGet, getOk, Unreadable } from "../../lib/commands.ts";
import { field, stringField } from "../../lib/json.ts";
import { type RecordDeps, recordName } from "../../lib/record-doc.ts";
import type { GraphEntry } from "./entry.ts";
import { appendRecordEntry, readDayRecord } from "./record.ts";

const DAY_DOC = /^owner-proxy-record-(\d{4}-\d\d-\d\d)\.md$/;

// The kind's own entries across every day document of the records project, the
// documents the engine's Dispatch ledger lists as its days.
export async function readGraphRecords(get: DispatchGet, project: string): Promise<GraphEntry[]> {
  const listed = await getOk(get, `/api/v1/projects/${project}/artifacts?unlinked=true`);
  if (!Array.isArray(listed)) {
    throw new Unreadable(`the artifacts of project ${project} are not a list`);
  }
  const days = listed
    .flatMap((artifact) => {
      const day = DAY_DOC.exec(stringField(artifact, "name"))?.[1];
      return field(artifact, "kind") === "doc" && day !== undefined ? [day] : [];
    })
    .sort();
  const entries: GraphEntry[] = [];
  for (const day of days) {
    const read = await readDayRecord(get, project, day);
    if (read === null) continue;
    const bad = read.bad[0];
    if (bad !== undefined) {
      throw new Unreadable(
        `${recordName(day)} of project ${project}, line ${bad.line}: ${bad.why}`
      );
    }
    entries.push(...read.entries);
  }
  return entries.sort((a, b) => a.at.localeCompare(b.at));
}

export async function appendGraphRecord(
  deps: RecordDeps,
  project: string,
  entry: GraphEntry
): Promise<void> {
  const sent = await appendRecordEntry(deps, project, entry);
  if (!sent.ok) throw new Error(`the graph entry ${entry.id} was not recorded: ${sent.reason}`);
}
