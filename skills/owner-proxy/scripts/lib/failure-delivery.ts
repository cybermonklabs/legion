import { captureCommand, captureKeyedDispatchCreate, dispatchApiAnswer } from "./commands.ts";
import { dispatchCreateAttempt, withDispatchCreateLock } from "./dispatch-create-attempt.ts";
import { DispatchCreateRefused, decodeDispatchCreateOutcome } from "./dispatch-create-outcome.ts";
import type { ReportDelivery } from "./failure-report.ts";
import { field, stringField } from "./json.ts";
import { assertReportDestination } from "./report-destination.ts";

export class DispatchCreateUnknown extends Error {
  override name = "DispatchCreateUnknown";
}

export function normalizeDispatchCommentBody(body: string): string {
  return body.replace(/\r\n?/g, "\n");
}

async function postFailure(path: string, key: string, body: string) {
  const attempt = await dispatchCreateAttempt(path, key, { body });
  if (attempt.refusal) throw new DispatchCreateRefused(attempt.refusal);
  const savedBody = stringField(attempt.body, "body");
  const saved = { attempt, savedBody };
  if (attempt.committed || !attempt.replayable) return { ...saved, outcome: undefined };
  const result = await captureKeyedDispatchCreate(
    path,
    attempt.key,
    { body: savedBody, actor: attempt.actor },
    {
      timeoutMs: 30_000,
      keyedOutcome: true,
      summarizeOmissions: false,
      beforeSpawn: attempt.beforeSpawn,
    }
  );
  if (result.dispatchPostOmitted) {
    if (!(await attempt.hasPost())) return false as const;
    throw new Error("Dispatch omitted a retry of the unconfirmed failure report");
  }
  if (result.dispatchRefusal) throw new Error(result.dispatchRefusal.reason);
  const outcome = decodeDispatchCreateOutcome(result);
  if (outcome.status === "refused") {
    await attempt.recordRefusal(outcome.code);
    throw new DispatchCreateRefused(outcome.code);
  }
  if (outcome.status === "committed_no_receipt") await attempt.recordCommitted();
  if (outcome.status === "uncertain" && result.code === 77) {
    const current = await dispatchCreateAttempt(path, key, { body: savedBody });
    if (current.refusal) throw new DispatchCreateRefused(current.refusal);
    if (current.committed) return { ...saved, attempt: current, outcome: undefined };
  }
  return { ...saved, outcome };
}

export async function sendFailure(delivery: ReportDelivery): Promise<string | false> {
  assertReportDestination({ report_to: delivery.issue });
  const issue = /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)$/.exec(delivery.issue)?.[1];
  if (!issue) throw new Error("A failure report requires a Dispatch issue");
  const path = `/api/v1/issues/${issue}/comments`;
  const key = delivery.key;
  const proposed = normalizeDispatchCommentBody(delivery.body);
  const body = delivery.notice
    ? `${proposed}\n\nOwner proxy notice ${key}.`
    : `${proposed.trimEnd()}\n\n<!-- owner-proxy-report:${key} -->`;
  const posted = await withDispatchCreateLock(path, key, () => postFailure(path, key, body));
  if (posted === false) return false;
  const { attempt, savedBody, outcome } = posted;
  const normalized = normalizeDispatchCommentBody(savedBody);
  const matchesBody = (value: unknown) =>
    typeof value === "string" && normalizeDispatchCommentBody(value) === normalized;
  let detail =
    attempt.committed || outcome?.status === "committed_no_receipt"
      ? "Dispatch committed the failure report without a receipt"
      : "The failure report replay window has expired";
  if (outcome?.status === "created" || outcome?.status === "replayed") {
    const id = stringField(outcome.receipt, "id");
    if (id && matchesBody(field(outcome.receipt, "body"))) return id;
    detail = "Dispatch returned no matching failure report receipt";
  } else if (outcome?.status === "in_flight") {
    throw new Error("Dispatch is still creating the failure report");
  } else if (outcome?.status === "uncertain") {
    detail = outcome.detail;
  }
  const read = await captureCommand(["dispatch", "api", "--path", path], { timeoutMs: 30_000 });
  const history = dispatchApiAnswer(read.code, read.stdout, read.stderr);
  if (history.status === 200 && Array.isArray(history.body)) {
    const matches = history.body.filter((row) => {
      const author = field(row, "author");
      return (
        stringField(row, "issue_key") === issue &&
        field(row, "artifact_id") === null &&
        matchesBody(field(row, "body")) &&
        stringField(author, "kind") === attempt.actor.kind &&
        stringField(author, "id") === attempt.actor.id &&
        field(author, "proven") === true
      );
    });
    const id = stringField(matches[0], "id");
    if (matches.length === 1 && id) return id;
  }
  const error = `Dispatch failure report has no confirmed receipt${detail ? `: ${detail}` : ""}`;
  const current = attempt.replayable
    ? await dispatchCreateAttempt(path, key, { body: savedBody })
    : attempt;
  if (current.refusal) throw new DispatchCreateRefused(current.refusal);
  if (!current.replayable) throw new DispatchCreateUnknown(error);
  throw new Error(error);
}
