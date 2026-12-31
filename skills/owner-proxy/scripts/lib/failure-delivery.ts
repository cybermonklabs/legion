import { captureCommand, captureKeyedDispatchCreate, dispatchApiAnswer } from "./commands.ts";
import { dispatchCreateAttempt, withDispatchCreateLock } from "./dispatch-create-attempt.ts";
import type { CreateBody } from "./dispatch-create-journal.ts";
import {
  DispatchCreateRefused,
  decodeDispatchCreateOutcome,
  matchesDispatchCreateActor,
} from "./dispatch-create-outcome.ts";
import type { ReportDelivery } from "./failure-report.ts";
import { field, stringField } from "./json.ts";
import { assertReportDestination, REPORT_ARTIFACT, REPORT_ISSUE } from "./report-destination.ts";

export class DispatchCreateUnknown extends Error {
  override name = "DispatchCreateUnknown";
}

export class DispatchCreateCommittedUnattributed extends DispatchCreateUnknown {
  override name = "DispatchCreateCommittedUnattributed";
}

export function normalizeDispatchCommentBody(body: string): string {
  return body.replace(/\r\n?/g, "\n");
}

async function postFailure(
  path: string,
  key: string,
  body: CreateBody,
  directReceipt: (row: unknown, saved: Record<string, unknown>, session: string) => string
) {
  const attempt = await dispatchCreateAttempt(path, key, body);
  if (attempt.refusal) throw new DispatchCreateRefused(attempt.refusal);
  if (attempt.committed || attempt.confirmed || !attempt.replayable) return { attempt };
  const result = await captureKeyedDispatchCreate(
    path,
    attempt.key,
    { ...attempt.body, actor: attempt.actor },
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
  const receipt = outcome.status === "created" || outcome.status === "replayed"
    ? directReceipt(outcome.receipt, attempt.body, attempt.actor.id)
    : "";
  if (outcome.status === "committed_no_receipt" || receipt) await attempt.recordCommitted();
  if (outcome.status === "uncertain" && result.code === 77) {
    const current = await dispatchCreateAttempt(path, key, body);
    if (current.refusal) throw new DispatchCreateRefused(current.refusal);
    if (current.committed || current.confirmed) return { attempt: current };
  }
  return { attempt, outcome, receipt };
}

export async function sendFailure(delivery: ReportDelivery): Promise<string | false> {
  const issue = delivery.channel === "comment" ? REPORT_ISSUE.exec(delivery.issue)?.[1] : undefined;
  const artifact = delivery.channel === "ask" ? delivery.artifact : undefined;
  assertReportDestination({ report_to: delivery.channel === "comment" ? delivery.issue : "owner Inbox" });
  if (delivery.channel === "ask" ? !artifact || !REPORT_ARTIFACT.test(artifact) : !issue) {
    throw new Error(delivery.channel === "ask"
      ? "Dispatch requires report_inbox_artifact to create the owner's Inbox ask"
      : "A failure report requires a Dispatch issue");
  }
  const path = artifact ? `/api/v1/artifacts/${artifact}/asks` : `/api/v1/issues/${issue}/comments`;
  const { key } = delivery;
  const proposed = normalizeDispatchCommentBody(delivery.body);
  const body = delivery.notice
    ? `${proposed}\n\nOwner proxy notice ${key}.`
    : `${proposed.trimEnd()}\n\n<!-- owner-proxy-report:${key} -->`;
  const request: CreateBody = delivery.channel === "ask"
    ? { kind: "question", question: body, asked_of: delivery.askedOf }
    : { body };
  function matchedReceipt(
    row: unknown, saved: Record<string, unknown>, session: string, readBack: boolean
  ): string {
    const id = stringField(row, "id");
    const author = field(row, "author");
    if (!id) return "";
    if (artifact) {
      return field(row, "issue_key") === null &&
        field(row, "artifact_id") === artifact &&
        field(row, "kind") === "question" &&
        stringField(row, "asked_of").toLowerCase() === saved.asked_of &&
        normalizeDispatchCommentBody(stringField(row, "question")) === saved.question &&
        matchesDispatchCreateActor(author, session) ? id : "";
    }
    if (normalizeDispatchCommentBody(stringField(row, "body")) !==
        normalizeDispatchCommentBody(stringField(saved, "body"))) return "";
    if (!readBack && author === undefined) return id;
    return field(row, "issue_key") === issue && field(row, "artifact_id") === null &&
      matchesDispatchCreateActor(author, session) ? id : "";
  }
  const posted = await withDispatchCreateLock(path, key, () =>
    postFailure(path, key, request, (row, saved, session) => matchedReceipt(row, saved, session, false))
  );
  if (posted === false) return false;
  const { attempt, outcome, receipt } = posted;
  if (receipt) return receipt;
  let detail = attempt.committed || outcome?.status === "committed_no_receipt"
    ? "Dispatch committed the failure report without a receipt"
    : "The failure report replay window has expired";
  if (outcome?.status === "created" || outcome?.status === "replayed") {
    detail = "Dispatch returned no matching failure report receipt";
  } else if (outcome?.status === "in_flight") {
    throw new Error("Dispatch is still creating the failure report");
  } else if (outcome?.status === "uncertain") {
    detail = outcome.detail;
  }
  const read = await captureCommand(["dispatch", "api", "--path", artifact ? `${path}?state=all` : path], {
    timeoutMs: 30_000,
  });
  const history = dispatchApiAnswer(read.code, read.stdout, read.stderr);
  if (history.status === 200 && Array.isArray(history.body)) {
    const matches = history.body
      .map((row) => matchedReceipt(row, attempt.body, attempt.actor.id, true))
      .filter(Boolean);
    const id = matches[0];
    if (matches.length === 1 && id) {
      await attempt.recordConfirmed();
      return id;
    }
  }
  const error = `Dispatch failure report has no confirmed receipt${detail ? `: ${detail}` : ""}`;
  const current = attempt.replayable ? await dispatchCreateAttempt(path, key, request) : attempt;
  if (current.refusal) throw new DispatchCreateRefused(current.refusal);
  if (current.committed) throw new DispatchCreateCommittedUnattributed(error);
  if (!current.replayable) throw new DispatchCreateUnknown(error);
  throw new Error(error);
}
