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
 *   request names, the run's or a captured one (replay-memory.ts `writeVersion`).
 * - `second-request`: an approval request past its refusals and the settled answer, with no
 *   run-opened request naming its documents and a captured open request naming one.
 * - `renewal`: a request that renews, leaves standing or refuses a run-opened approval request.
 * - `option-ids`: a memory-served read holding a run-opened approval ask with its options,
 *   at the case's cut as at none; no write is marked.
 * - `spec-writer`: a write that reaches the served checkout's declared spec-writer check:
 *   a filing under a parent, an issue update, or an upload or edit of the issue's primary spec
 *   or Verification document (`specWriterHolds`). A checkout declaring no check carries no mark.
 */
import { rolePlayed } from "./dispatch-model";
import { parsedJson } from "./json-text";
import { isJson, type Json } from "./replay-values";
import { APPROVAL_PATHS, type ApprovalPath } from "./scored-runs-contracts";

/** The paths one request met, which the stand-in names on its line (`namedPaths`). */
export type MetPaths = Set<ApprovalPath>;

/** The paths of `met`, each once, in the order of APPROVAL_PATHS. */
export function namedPaths(met: ReadonlySet<ApprovalPath>): ApprovalPath[] {
  return APPROVAL_PATHS.filter((path) => met.has(path));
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
