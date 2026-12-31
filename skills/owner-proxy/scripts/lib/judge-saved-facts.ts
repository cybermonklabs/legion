import type { ProxyEntry } from "./entry.ts";
import { asObject, field, stringField } from "./json.ts";
import type { JudgedItem } from "./judge-files.ts";
import { DISPATCH_QUESTION_SUBJECT, type DispatchItem, decisionEvidenceCut } from "./judge-packet.ts";
import { latestQuestionRequest, requestMicros, sameRequestArrival } from "./judge-request.ts";
import type { JudgeWork } from "./judge-work.ts";

export function revisionArrival(item: Pick<DispatchItem, "revision"> & { arrived: string | null }) {
  const { arrived, revision } = item;
  if (arrived === null) throw new Error("The Dispatch item's arrival time is unreadable");
  return latestQuestionRequest(arrived, typeof revision === "string" ? revision : null, null);
}

export function validateQuestionFacts(facts: unknown, arrived: string, cut: unknown): void {
  const packet = asObject(facts);
  if (packet?.subject !== DISPATCH_QUESTION_SUBJECT)
    throw new Error("The question facts packet contains an unsealed subject");
  if ("options" in packet || "multiple" in packet)
    throw new Error("The question facts packet contains withheld options");
  if (cut !== decisionEvidenceCut({ arrived }))
    throw new Error("The question facts packet does not use the decision evidence cutoff");
}

function savedFactReads(reads: string): unknown[] {
  return reads
    .trimEnd()
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line) as unknown)
    .filter((record) => field(record, "name") === "owner_proxy_facts")
    .map((record) => field(record, "value"));
}

function savedDispatchRequestMatches(first: ProxyEntry, item: DispatchItem): boolean {
  if (
    (first.revision_arrived !== undefined && !sameRequestArrival(first.revision_arrived, item.arrived)) ||
    (item.kind === "approvals" &&
      (item.request_seq === undefined || first.request_seq !== item.request_seq))
  ) {
    return false;
  }
  try {
    const reads = savedFactReads(stringField(first, "initial_reads"));
    return (
      reads.length > 0 &&
      reads.every((facts) =>
        sameRequestArrival(field(facts, "revision_arrived") ?? first.revision_arrived, item.arrived) &&
        (item.kind === "questions" || field(facts, "request_seq") === item.request_seq)
      )
    );
  } catch {
    return false;
  }
}

export function requireSavedQuestionFacts(
  reads: string,
  item: Pick<DispatchItem, "revision"> & { arrived: string | null },
  packetArrival?: string
): void {
  try {
    const factsReads = savedFactReads(reads);
    if (!factsReads.length) throw new Error("No facts read");
    const earliest = revisionArrival(item);
    const lowerBound = requestMicros(earliest);
    if (lowerBound === undefined) throw new Error("The question's arrival time is unreadable");
    for (const facts of factsReads) {
      const arrived = field(facts, "revision_arrived") ?? packetArrival ?? earliest;
      const at = requestMicros(arrived);
      if (
        typeof arrived !== "string" ||
        at === undefined ||
        at < lowerBound ||
        (packetArrival !== undefined && !sameRequestArrival(arrived, packetArrival))
      ) {
        throw new Error("The saved question has no valid revision arrival");
      }
      validateQuestionFacts(facts, arrived, field(facts, "as_of"));
    }
  } catch {
    throw new Error("The saved first verdict did not use sealed question facts");
  }
}

export function firstVerdictForPacket(latest: ProxyEntry, work: JudgeWork, item?: JudgedItem) {
  const dispatch = item?.kind === "questions" || item?.kind === "approvals" ? item : undefined;
  if (dispatch) {
    work.revision_arrived = dispatch.arrived;
    work.request_seq = dispatch.request_seq;
  }
  if (latest.type !== "verdict_before" || (dispatch && !savedDispatchRequestMatches(latest, dispatch)))
    return;
  if (work.kind === "questions") {
    requireSavedQuestionFacts(stringField(latest, "initial_reads"), work, work.revision_arrived);
  }
  return latest;
}
