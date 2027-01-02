import { captureCommand, captureKeyedDispatchCreate, dispatchApiAnswer } from "./commands.ts";
import {
  type DispatchCreateAttempt,
  isDispatchCreateReplayable,
  recoverDispatchCreate,
  savedDispatchCreateAttempts,
} from "./dispatch-create-attempt.ts";
import { commentIssuePath, savedDispatchCreateKeys } from "./dispatch-create-journal.ts";
import { matchesDispatchCreateActor } from "./dispatch-create-outcome.ts";
import type { ReportDelivery } from "./failure-report.ts";
import { field, stringField } from "./json.ts";
import { assertReportDestination, REPORT_ISSUE } from "./report-destination.ts";
import { dispatchCreateStore } from "./run-report-file.ts";

export class DispatchCreateUnknown extends Error {
  override name = "DispatchCreateUnknown";
  readonly destination: string;

  constructor(message: string, destination: string) {
    super(message);
    this.destination = destination;
  }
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
  if (!issue || !key) return;
  const path = `/api/v1/issues/${issue}/${resource}`;
  const attempts = await savedDispatchCreateAttempts(path, undefined, dispatchCreateStore);
  const latest = savedDispatchCreateKeys(path, key, attempts).at(-1) ?? key;
  const saved = attempts?.get(latest);
  if (saved?.firstPostAt === undefined) {
    return latest !== key && saved?.request ? "may-create" : undefined;
  }
  return saved.committed ||
    saved.confirmed ||
    saved.refusal ||
    !isDispatchCreateReplayable(saved.firstPostAt)
    ? "read-only"
    : "may-create";
}

export async function hasSavedFailurePost(
  destination: string | undefined,
  key: string | undefined,
  resource: "comments" | "artifacts" = "comments"
): Promise<boolean> {
  return (await savedFailurePost(destination, key, resource)) !== undefined;
}

export function postReportCreate(path: string, attempt: DispatchCreateAttempt) {
  return captureKeyedDispatchCreate(
    path,
    attempt.key,
    { ...attempt.body, actor: attempt.actor },
    {
      timeoutMs: 30_000,
      keyedOutcome: true,
      beforeSpawn: attempt.beforeSpawn,
    }
  );
}

export interface FailureReceipt {
  receipt: string;
  destination: string;
}

export async function sendFailureWithDestination(
  delivery: ReportDelivery,
  reserveReplacement: () => boolean = () => true
): Promise<FailureReceipt> {
  function commentPath(destination: string) {
    assertReportDestination({ report_to: destination });
    const issue = REPORT_ISSUE.exec(destination)?.[1];
    if (!issue) throw new Error("A failure report requires a Dispatch issue");
    return `/api/v1/issues/${issue}/comments`;
  }
  const path = commentPath(delivery.issue);
  const writeEndpoint = delivery.replacementIssue && commentPath(delivery.replacementIssue);
  const logicalKey = delivery.key;
  const prepareBody = delivery.prepareBody;
  function matchedReceipt(
    endpoint: string,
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
    return field(row, "issue_key") === commentIssuePath.exec(endpoint)?.[1] &&
      field(row, "artifact_id") === null &&
      matchesDispatchCreateActor(author, session)
      ? id
      : "";
  }
  async function readReceipt({ endpoint, body: saved, actor }: DispatchCreateAttempt) {
    const read = await captureCommand(["dispatch", "api", "--path", endpoint], {
      timeoutMs: 30_000,
    });
    const history = dispatchApiAnswer(read.code, read.stdout, read.stderr);
    if (
      history.status !== 200 ||
      !Array.isArray(history.body) ||
      history.body.some((row) => typeof field(row, "body") !== "string")
    )
      return null;
    const body = normalizeDispatchCommentBody(stringField(saved, "body"));
    if (
      history.body.some(
        (row) =>
          normalizeDispatchCommentBody(stringField(row, "body")) === body &&
          (!stringField(row, "id") ||
            !stringField(row, "issue_key") ||
            field(row, "artifact_id") === undefined ||
            !stringField(field(row, "author"), "id") ||
            field(field(row, "author"), "proven") !== true)
      )
    )
      return null;
    const matches = history.body
      .map((row) => matchedReceipt(endpoint, row, saved, actor.id, true))
      .filter(Boolean);
    return matches.length > 1 ? null : (matches[0] ?? "");
  }
  async function prepare(endpoint: string) {
    const issue = commentIssuePath.exec(endpoint)?.[1];
    if (!issue || !prepareBody) throw new Error("Invalid Dispatch comment preparation");
    const body = await prepareBody(`dispatch://${issue}`);
    return { body: failureCommentBody({ ...delivery, body }) };
  }
  const result = await recoverDispatchCreate(
    path,
    logicalKey,
    { body: failureCommentBody(delivery) },
    {
      readReceipt,
      post: (attempt) => postReportCreate(attempt.endpoint, attempt),
      directReceipt: (row, { endpoint, body, actor }) =>
        matchedReceipt(endpoint, row, body, actor.id, false),
      readConfirmed: true,
      reserveReplacement,
      initialEndpoint: writeEndpoint,
      replacementEndpoint: writeEndpoint,
      prepareInitial: prepareBody && prepare,
      prepareReplacement: prepareBody && prepare,
    },
    dispatchCreateStore
  );
  const detail = "detail" in result ? `: ${result.detail}` : "";
  const error = `Dispatch failure report has no confirmed receipt${detail}`;
  if (result.status === "sent" || result.status === "unknown") {
    const issue = commentIssuePath.exec(result.endpoint)?.[1];
    if (!issue) throw new Error("Invalid Dispatch comment receipt endpoint");
    const destination = `dispatch://${issue}`;
    if (result.status === "sent") return { receipt: result.receipt, destination };
    if (result.committed) throw new DispatchCreateCommittedUnattributed(error, destination);
    throw new DispatchCreateUnknown(error, destination);
  }
  throw new Error(error);
}

export async function sendFailure(
  delivery: ReportDelivery,
  reserveReplacement?: () => boolean
): Promise<string> {
  const { receipt } = await sendFailureWithDestination(delivery, reserveReplacement);
  return receipt;
}
