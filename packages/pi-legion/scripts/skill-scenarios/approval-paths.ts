/**
 * The paths on which the Dispatch replay stand-in answers otherwise than Dispatch and keeps the
 * difference (README.md, "Nor does it do these as Dispatch does"), and how it marks a request that
 * meets one, so a run that meets one is seen: the request's line of `dispatch-writes.jsonl` or
 * `dispatch-reads.jsonl` names each path it met (`approvalPaths`, APPROVAL_PATHS), each
 * owner-cases run's row lists the requests that met each (owner-cases-score.ts), and each arm's
 * line counts the runs that met each. A mark is a record alone: no answer changes for it. The
 * stand-in marks a request it answered alone, a refusal of Dispatch's it answers among them, and
 * at the place in its order where Dispatch's own handling of the request meets the path, so a
 * request it refuses, or answers as not captured or not answered, before that place carries none:
 *
 * - `version-under-request`: a write that stores a new version of a document an open approval
 *   request names, the run's or a captured one (replay-memory.ts `writeVersion`). Dispatch moves
 *   that request to the new version and rewords its question (docs.MoveApprovalAsk); the stand-in
 *   leaves it naming the version it asked about.
 * - `second-request`: an approval request on a document an open approval request names already,
 *   the run's or a captured one, past the request's refusals and the answer of a request whose
 *   every document stands approved (approval-request.ts). Dispatch renews the newest such request
 *   among every ask of the issue (docs.OpenApprovalAskForDocuments); the stand-in renews the run's
 *   own alone, and opens a second ask beside a captured one.
 * - `renewal`: such a request whose open request is the run's own, which the stand-in renews,
 *   leaves standing or refuses 409 APPROVAL_WAITS_ON_HUMAN by its own rules of the summary, the
 *   wording and whom the request waits on, not by Dispatch's (api/reviews.go renewApprovalAsk).
 * - `option-ids`: a read the run's writes serve whose answer holds an approval ask the run opened
 *   (`readPaths`, dispatch-replay.ts): an issue's read of its open asks, the asks of an issue the
 *   run filed, or any other. Dispatch's read gives each of the ask's options the block id of its
 *   part once the index reaches the ask (api/ask_rows.go attachAskPartIDs, queueAskDetails); the
 *   stand-in gives none (issue-entries.ts APPROVAL_ASK_OPTIONS). No write is marked: Dispatch reads
 *   the part ids for a read alone, and an /api/v1 write's answer, an approval request's among
 *   them, carries none. A read at the case's cut is marked as one at none, since the stand-in
 *   answers what the run wrote at the cut as the live Dispatch the run stands in for would.
 * - `spec-writer`: a write that reaches Dispatch's check of who writes the spec or the
 *   Verification document of an issue Legion runs (api/spec_writer.go refuseSpecWriter), which
 *   stands on the writer the request's credential proves, which no capture holds, so the stand-in
 *   does not make it (replay-writes.ts): a filing under a parent (issue_create.go); an issue update
 *   (issue_patch.go refuseSpecWriterOfIssueWrite); and an upload or an edit of the issue's spec or
 *   its Verification document (`specWriterHolds`,
 *   refuseSpecWriterOfDocument). The other routes that make the check, an ask's edit and its close,
 *   a suggestion's accept or reject and a status change, are none the stand-in answers, and an
 *   approval request makes no such check.
 */
import { capturedEventObjects } from "./captured-lookups";
import { rolePlayed } from "./dispatch-model";
import { approvalDocuments } from "./issue-entries";
import { parsedJson } from "./json-text";
import { isJson, type Json } from "./replay-values";
import { APPROVAL_PATHS, type ApprovalPath } from "./scored-runs-contracts";

/** The paths one request met, which the stand-in names on its line (`namedPaths`). */
export type MetPaths = Set<ApprovalPath>;

/** The paths of `met`, each once, in the order of APPROVAL_PATHS. */
export function namedPaths(met: ReadonlySet<ApprovalPath>): ApprovalPath[] {
  return APPROVAL_PATHS.filter((path) => met.has(path));
}

/** Captured open approval asks, including events pages. An explicit ask read takes precedence
 *  over its historical event row; repeated pages name one ask, at their newest captured event. */
export function capturedApprovalAsks(
  reads: readonly { readonly path: string; readonly status: number; readonly body?: string }[]
): Json[] {
  const byPath = new Map(reads.map((read) => [read.path, read]));
  const asks = new Map(
    capturedEventObjects(
      byPath.keys(),
      (path) => {
        const read = byPath.get(path);
        return read?.status === 200 && read.body !== undefined ? parsedJson(read.body) : undefined;
      },
      "ask"
    ).map((ask) => [String(ask.id), ask])
  );
  for (const read of reads) {
    if (read.status !== 200 || read.body === undefined) continue;
    const route = read.path.split("?")[0] ?? "";
    if (!/^\/api\/v1\/(?:issues\/[^/]+(?:\/asks)?|asks\/[^/]+)$/.test(route)) continue;
    const body = parsedJson(read.body);
    const listed = Array.isArray(body)
      ? body
      : isJson(body)
        ? (body.open_asks ?? body.threads ?? [body.ask])
        : [];
    if (!Array.isArray(listed)) continue;
    for (const ask of listed) {
      if (isJson(ask) && typeof ask.id === "string") asks.set(ask.id, ask);
    }
  }
  return [...asks.values()].filter((ask) => ask.kind === "approval" && ask.state === "open");
}

/** Whether an open approval ask names any of `documents`, or a document's approval reads as
 *  awaiting a request. `asks` includes the captured asks and those the run opened. */
export function underOpenRequest(
  asks: readonly Json[],
  documents: readonly { readonly artifact: Json; readonly approval: Json | undefined }[]
): boolean {
  return (
    documents.some((doc) => doc.approval?.state === "awaiting") ||
    asks.some(
      (ask) =>
        ask.kind === "approval" &&
        ask.state === "open" &&
        approvalDocuments(ask).some((listed) =>
          documents.some((doc) => doc.artifact.id === listed.artifact_id)
        )
    )
  );
}

/** Whether Dispatch's check of who writes an issue's spec or Verification document holds
 *  `artifact`, an issue's document (specWriterDocumentName): the issue's spec, or a document that
 *  plays its Verification document, by its role or, for one that carries none, its slug. */
export function specWriterHolds(artifact: Json): boolean {
  return artifact.primary === true || rolePlayed(artifact) === "verification";
}

/** The paths a read the run's writes served met, `body` its answer: `option-ids` where it holds,
 *  at any depth, an ask of `opened`, the ids of the approval asks the run opened, with its
 *  options; none where the run opened none. */
export function readPaths(body: string | Uint8Array, opened: ReadonlySet<unknown>): ApprovalPath[] {
  return opened.size > 0 && typeof body === "string" && holdsAsk(parsedJson(body), opened)
    ? ["option-ids"]
    : [];
}

function holdsAsk(value: unknown, opened: ReadonlySet<unknown>): boolean {
  if (Array.isArray(value)) return value.some((each) => holdsAsk(each, opened));
  if (!isJson(value)) return false;
  if (opened.has(value.id) && Array.isArray(value.options) && value.options.length > 0) return true;
  return Object.values(value).some((each) => holdsAsk(each, opened));
}
