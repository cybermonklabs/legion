import { captureCommand, captureKeyedDispatchCreate, dispatchApiAnswer } from "./commands.ts";
import { dispatchCreateAttempt } from "./dispatch-create-attempt.ts";
import type { ReportDelivery } from "./failure-report.ts";
import { field, stringField } from "./json.ts";
import { assertReportDestination } from "./report-destination.ts";

export async function sendFailure(delivery: ReportDelivery): Promise<string | false> {
  assertReportDestination({ report_to: delivery.issue });
  const issue = /^dispatch:\/\/([A-Z][A-Z0-9]*-\d+)$/.exec(delivery.issue)?.[1];
  if (!issue) throw new Error("A failure report requires a Dispatch issue");
  const path = `/api/v1/issues/${issue}/comments`;
  const key = delivery.key;
  const body = delivery.notice
    ? `${delivery.body}\n\nOwner proxy notice ${key}.`
    : `${delivery.body.trimEnd()}\n\n<!-- owner-proxy-report:${key} -->`;
  const attempt = await dispatchCreateAttempt(path, key, { body });
  const savedBody = stringField(attempt.body, "body");
  const options = {
    timeoutMs: 30_000,
    keyedOutcome: true as const,
    summarizeOmissions: false,
    beforeSpawn: attempt.beforeSpawn,
  };
  let detail = "The failure report replay window has expired";
  if (attempt.replayable) {
    const result = await captureKeyedDispatchCreate(
      path,
      attempt.key,
      { body: savedBody, actor: attempt.actor },
      options
    );
    if (result.dispatchPostOmitted) {
      if (!(await attempt.hasPost())) return false;
      throw new Error("Dispatch omitted a retry of the unconfirmed failure report");
    }
    const outcome = dispatchApiAnswer(0, result.stdout, "").body;
    const status = stringField(outcome, "status");
    if (result.code === 0) {
      if (status === "created" || status === "replayed") {
        const receipt = field(outcome, "receipt");
        const id = stringField(receipt, "id");
        if (id && stringField(receipt, "body") === savedBody) return id;
      }
      if (status === "in_flight") throw new Error("Dispatch is still creating the failure report");
    }
    detail =
      status === "refused"
        ? stringField(outcome, "code")
        : result.stderr.trim() || status || `Dispatch exited ${result.code}`;
  }
  const read = await captureCommand(["dispatch", "api", "--path", path], { timeoutMs: 30_000 });
  const history = dispatchApiAnswer(read.code, read.stdout, read.stderr);
  if (history.status === 200 && Array.isArray(history.body)) {
    const matches = history.body.filter((row) => stringField(row, "body") === savedBody);
    const id = stringField(matches[0], "id");
    if (matches.length === 1 && id) return id;
  }
  throw new Error(`Dispatch failure report has no confirmed receipt${detail ? `: ${detail}` : ""}`);
}
