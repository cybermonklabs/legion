import type {
  GraphAct,
  GraphEntry,
} from "../../skills/owner-proxy/scripts/kinds/graph-items/entry.ts";
import { graphAskPath } from "../../skills/owner-proxy/scripts/lib/ask-marker.ts";
import { type DispatchGet, listOk } from "../../skills/owner-proxy/scripts/lib/commands.ts";
import { stringField } from "../../skills/owner-proxy/scripts/lib/json.ts";
import { attempt, type Findings } from "./findings.ts";
import { inside } from "./window.ts";

function writes(act: GraphAct): boolean {
  return act.type !== "ask" || act.tracked_by !== null;
}

function unchanged(entry: GraphEntry): boolean {
  return entry.sha_after !== null && entry.sha_after === entry.revision;
}

export function faultWritesWithoutCommit(
  entries: readonly GraphEntry[],
  committed: ReadonlySet<string>,
  from: Date,
  to: Date,
  findings: Findings
): void {
  for (const e of entries) {
    if (e.mode !== "decide" || e.state !== "final" || e.act === null || !inside(e.at, from, to)) {
      continue;
    }
    if (writes(e.act) && !unchanged(e) && !committed.has(e.id)) {
      findings.faults.push(
        `entry ${e.id} on ${e.item} (${e.at}) records a ${e.act.type} write and no commit names it`
      );
    }
  }
}

export function linksOf(entry: GraphEntry): string[] {
  const act = entry.act;
  const links = [...entry.evidence];
  if (act?.type === "close") links.push(act.evidence.source);
  if (act?.type === "link") links.push(...act.urls);
  if (act?.type === "hand_on") links.push(act.url, act.tracked_by);
  if (act?.type === "ask" && act.tracked_by !== null) links.push(act.tracked_by);
  return [...new Set(links.filter((link) => link !== ""))];
}

export async function checkAsk(
  entry: GraphEntry,
  act: Extract<GraphAct, { type: "ask" }>,
  get: DispatchGet,
  findings: Findings
): Promise<void> {
  const about = `ask entry ${entry.id} on ${entry.item}`;
  const markers = act.question
    .split(/\r?\n/)
    .map((line) => graphAskPath(line))
    .filter((path): path is string => path !== null);
  if (markers.length !== 1) {
    findings.faults.push(`${about}: its question has ${markers.length} marker lines, not one`);
  } else if (markers[0] !== entry.item) {
    findings.faults.push(`${about}: its marker line names ${markers[0]}`);
  }
  const path = `/api/v1/asks/open?project=${encodeURIComponent(act.project)}&as_of=${encodeURIComponent(entry.at)}`;
  const open = await attempt(findings, () => listOk(get, path, "asks"));
  if (open === null) return;
  if (act.ask_id !== null && !open.some((row) => stringField(row, "id") === act.ask_id)) {
    findings.unknown.push(
      `${about}: the asks open in ${act.project} as of ${entry.at} do not hold its own ask ${act.ask_id}, so another open ask on the record cannot be ruled out`
    );
  }
  for (const row of open) {
    const id = stringField(row, "id");
    const names = stringField(row, "question")
      .split(/\r?\n/)
      .some((line) => graphAskPath(line) === entry.item);
    if (id !== act.ask_id && names) {
      findings.faults.push(`${about}: ask ${id} on the same record was open when it was made`);
    }
  }
}
