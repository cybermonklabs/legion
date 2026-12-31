import { existsSync } from "node:fs";
import { captureCommand, captureKeyedDispatchCreate, dispatchApiAnswer } from "./commands.ts";
import {
  dispatchCreateAttempt,
  isDispatchCreateReplayable,
  withDispatchCreateLock,
} from "./dispatch-create-attempt.ts";
import { attemptsByKey, type CreateBody } from "./dispatch-create-journal.ts";
import {
  DispatchCreateRefused,
  decodeDispatchCreateOutcome,
  matchesDispatchCreateActor,
} from "./dispatch-create-outcome.ts";
import type { ReportDelivery } from "./failure-report.ts";
import { field, stringField } from "./json.ts";
import { assertReportDestination, REPORT_ISSUE } from "./report-destination.ts";
import { runReportPath, withRunReport } from "./run-report-file.ts";

export class DispatchCreateUnknown extends Error {
  override name = "DispatchCreateUnknown";
}

export class DispatchCreateCommittedUnattributed extends DispatchCreateUnknown {
  override name = "DispatchCreateCommittedUnattributed";
}

export function normalizeDispatchCommentBody(body: string): string {
  return body.replace(/\r\n?/g, "\n");
}

export function failureCommentBody({
  body,
  key,
  notice,
}: Pick<ReportDelivery, "body" | "key" | "notice">): string {
  const proposed = normalizeDispatchCommentBody(body);
  return notice
    ? `${proposed}\n\nOwner proxy notice ${key}.`
    : `${proposed.trimEnd()}\n\n<!-- owner-proxy-report:${key} -->`;
}

export type SavedFailurePost = "may-create" | "read-only";

export async function savedFailurePost(
  destination: string | undefined,
  key: string | undefined,
  resource: "comments" | "artifacts" = "comments"
): Promise<SavedFailurePost | undefined> {
  const issue = destination ? REPORT_ISSUE.exec(destination)?.[1] : undefined;
  const journal = `${runReportPath()}.dispatch-creates.jsonl`;
  if (!issue || !key || !existsSync(journal)) return;
  const path = `/api/v1/issues/${issue}/${resource}`;
  return withRunReport(
    true,
    async (file) => {
      const attempts = await attemptsByKey(file, process.env.DISPATCH_URL ?? "", path);
      const saved = attempts.get(key);
      if (saved?.firstPostAt === undefined) return;
      return saved.committed ||
        saved.confirmed ||
        saved.refusal ||
        !isDispatchCreateReplayable(saved.firstPostAt)
        ? "read-only"
        : "may-create";
    },
    journal
  );
}

export async function hasSavedFailurePost(
  destination: string | undefined,
  key: string | undefined,
  resource: "comments" | "artifacts" = "comments"
): Promise<boolean> {
  return (await savedFailurePost(destination, key, resource)) !== undefined;
}

export async function postFailure(
  path: string,
  key: string,
  body: CreateBody,
  directReceipt: (row: unknown, saved: Record<string, unknown>, session: string) => string,
  readBack: (saved: Record<string, unknown>, session: string) => Promise<string | null>
) {
  const attempt = await dispatchCreateAttempt(path, key, body);
  if (
    "name" in body &&
    (attempt.body.name !== body.name || attempt.body.content !== body.content)
  ) {
    throw new Error(`The full-list document differs from the saved request ${key}`);
  }
  if (attempt.refusal) throw new DispatchCreateRefused(attempt.refusal);
  if (attempt.committed || attempt.confirmed || !attempt.replayable) return { attempt };
  if (attempt.started) {
    const receipt = await readBack(attempt.body, attempt.actor.id);
    if (receipt) {
      await attempt.recordConfirmed();
      return { attempt, receipt };
    }
    if (receipt === null) {
      return {
        attempt,
        outcome: {
          status: "uncertain" as const,
          detail: "The saved report receipt could not be read",
        },
      };
    }
  }
  const result = await captureKeyedDispatchCreate(
    path,
    attempt.key,
    { ...attempt.body, actor: attempt.actor },
    {
      timeoutMs: 30_000,
      keyedOutcome: true,
      beforeSpawn: attempt.beforeSpawn,
    }
  );
  if (result.dispatchRefusal) throw new Error(result.dispatchRefusal.reason);
  const outcome = decodeDispatchCreateOutcome(result);
  if (outcome.status === "refused") {
    await attempt.recordRefusal(outcome.code);
    throw new DispatchCreateRefused(outcome.code);
  }
  if (outcome.status === "created" || outcome.status === "replayed") {
    await attempt.recordCommitted();
    return {
      attempt,
      outcome,
      receipt: directReceipt(outcome.receipt, attempt.body, attempt.actor.id),
    };
  }
  if (outcome.status === "committed_no_receipt") await attempt.recordCommitted();
  if (outcome.status === "uncertain" && result.code === 77) {
    const current = await dispatchCreateAttempt(path, key, body);
    if (current.refusal) throw new DispatchCreateRefused(current.refusal);
    if (current.committed || current.confirmed) return { attempt: current };
  }
  return { attempt, outcome };
}

export async function sendFailure(delivery: ReportDelivery): Promise<string> {
  assertReportDestination({ report_to: delivery.issue });
  const issue = REPORT_ISSUE.exec(delivery.issue)?.[1];
  if (!issue) throw new Error("A failure report requires a Dispatch issue");
  const path = `/api/v1/issues/${issue}/comments`;
  const { key } = delivery;
  const request = { body: failureCommentBody(delivery) };
  function matchedReceipt(
    row: unknown,
    saved: Record<string, unknown>,
    session: string,
    readBack: boolean
  ): string {
    const id = stringField(row, "id");
    const author = field(row, "author");
    if (!id) return "";
    if (
      normalizeDispatchCommentBody(stringField(row, "body")) !==
      normalizeDispatchCommentBody(stringField(saved, "body"))
    )
      return "";
    if (!readBack && author === undefined) return id;
    return field(row, "issue_key") === issue &&
      field(row, "artifact_id") === null &&
      matchesDispatchCreateActor(author, session)
      ? id
      : "";
  }
  async function readReceipt(saved: Record<string, unknown>, session: string) {
    const read = await captureCommand(["dispatch", "api", "--path", path], {
      timeoutMs: 30_000,
    });
    const history = dispatchApiAnswer(read.code, read.stdout, read.stderr);
    if (history.status !== 200 || !Array.isArray(history.body)) return null;
    const matches = history.body
      .map((row) => matchedReceipt(row, saved, session, true))
      .filter(Boolean);
    return matches.length > 1 ? null : (matches[0] ?? "");
  }
  const posted = await withDispatchCreateLock(path, key, () =>
    postFailure(
      path,
      key,
      request,
      (row, saved, session) => matchedReceipt(row, saved, session, false),
      readReceipt
    )
  );
  const { attempt, outcome, receipt } = posted;
  if (receipt) return receipt;
  let detail =
    attempt.committed || outcome?.status === "committed_no_receipt"
      ? "Dispatch committed the failure report without a receipt"
      : "The failure report replay window has expired";
  if (outcome?.status === "created" || outcome?.status === "replayed") {
    detail = "Dispatch returned no matching failure report receipt";
  } else if (outcome?.status === "in_flight") {
    throw new Error("Dispatch is still creating the failure report");
  } else if (outcome?.status === "uncertain") {
    detail = outcome.detail;
  }
  const confirmed = await readReceipt(attempt.body, attempt.actor.id);
  if (confirmed) {
    await attempt.recordConfirmed();
    return confirmed;
  }
  const error = `Dispatch failure report has no confirmed receipt${detail ? `: ${detail}` : ""}`;
  const current = attempt.replayable ? await dispatchCreateAttempt(path, key, request) : attempt;
  if (current.refusal) throw new DispatchCreateRefused(current.refusal);
  if (current.committed) throw new DispatchCreateCommittedUnattributed(error);
  if (!current.replayable) throw new DispatchCreateUnknown(error);
  throw new Error(error);
}
