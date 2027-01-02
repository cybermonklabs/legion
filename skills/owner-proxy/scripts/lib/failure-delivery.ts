import {
  captureCommand,
  dispatchApiAnswer,
  dispatchCreateKey,
  dispatchKeyedRuntime,
  Unreadable,
} from "./commands.ts";
import {
  type DispatchCreateAttempt,
  type DispatchCreateRecovery,
  isDispatchCreateExpired,
  isDispatchCreateReplayable,
  proxySession,
  recoverDispatchCreate,
  savedDispatchCreateAttempts,
  supersedeDispatchCreate,
} from "./dispatch-create-attempt.ts";
import {
  type CreateBody,
  commentIssuePath,
  savedDispatchCreateKeys,
  savedDispatchCreateResumeKey,
} from "./dispatch-create-journal.ts";
import { matchesDispatchCreateActor } from "./dispatch-create-outcome.ts";
import { requireDispatchKeySession } from "./dispatch-key-credential.ts";
import { proxyDispatchKeyedPost, readDispatchProxyLogin } from "./dispatch-keyed-post.ts";
import type { ReportDelivery } from "./failure-report.ts";
import { field, stringField } from "./json.ts";
import { artifactCreatePath, readCompleteDispatchList } from "./record-doc.ts";
import { assertReportDestination, REPORT_ISSUE } from "./report-destination.ts";
import { dispatchCreateStore } from "./run-report-file.ts";
import { checkWakeDeadline, WakeDeadlineExceeded } from "./wake-deadline.ts";

export class DispatchCreateUnknown extends Error {
  override name = "DispatchCreateUnknown";

  constructor(
    message: string,
    readonly destination: string
  ) {
    super(message);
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

const finalCommentPath = "/api/v2/comments";

function failureIssue(destination: string): string {
  assertReportDestination({ report_to: destination });
  const issue = REPORT_ISSUE.exec(destination)?.[1];
  if (!issue) throw new Error("A failure report requires a Dispatch issue");
  return issue;
}

function commentAttemptIssue(attempt: DispatchCreateAttempt): string | undefined {
  if (attempt.endpoint === finalCommentPath) {
    return REPORT_ISSUE.exec(`dispatch://${stringField(attempt.body, "issue")}`)?.[1];
  }
  return commentIssuePath.exec(attempt.endpoint)?.[1];
}

export type SavedFailurePost = "may-create" | "read-only";

export async function failureCreateRoute(
  issue: string,
  key: string,
  resource: "comments" | "artifacts"
) {
  const previousPaths = [`/api/v1/issues/${issue}/${resource}`];
  const path = resource === "comments" ? finalCommentPath : artifactCreatePath({ issue });
  const attempts = await savedDispatchCreateAttempts(
    path,
    { logicalKey: key, previousPaths },
    dispatchCreateStore
  );
  const keys = savedDispatchCreateKeys(path, key, attempts);
  const latest = keys.at(-1) ?? key;
  const saved = attempts?.get(latest);
  const active = attempts?.get(savedDispatchCreateResumeKey(path, key, attempts));
  const firstPostAt = active?.firstPostAt;
  const expired = isDispatchCreateExpired(firstPostAt);
  const started = firstPostAt !== undefined;
  const loginUnproved = started && active?.login === undefined;
  const readBackOnly = Boolean(
    active?.committed || active?.confirmed || active?.refusal || active?.supersededBy
  );
  return { path, previousPaths, latest, saved, expired, started, loginUnproved, readBackOnly };
}

type FailureWriter = Pick<DispatchCreateRecovery, "login" | "post" | "verifySession">;

export async function recoverFailureCreate(
  route: {
    path: string;
    expired: boolean;
    started: boolean;
    loginUnproved: boolean;
    readBackOnly: boolean;
  },
  key: string,
  body: CreateBody,
  recovery: DispatchCreateRecovery,
  prepare: () => Promise<FailureWriter>
) {
  if (route.readBackOnly) {
    return recoverDispatchCreate(route.path, key, body, recovery, dispatchCreateStore);
  }
  let absent = false;
  const historyResult = route.loginUnproved
    ? await recoverDispatchCreate(
        route.path,
        key,
        body,
        {
          ...recovery,
          async readReceipt(attempt) {
            const receipt = await recovery.readReceipt(attempt);
            absent = receipt === "";
            return receipt;
          },
        },
        dispatchCreateStore
      )
    : undefined;
  if (historyResult && (historyResult.status !== "pending" || !absent || !route.expired)) {
    return historyResult;
  }
  let writer: FailureWriter;
  try {
    writer = await prepare();
  } catch (error) {
    if (!route.started || error instanceof WakeDeadlineExceeded) throw error;
    checkWakeDeadline();
    return (
      historyResult ?? recoverDispatchCreate(route.path, key, body, recovery, dispatchCreateStore)
    );
  }
  return recoverDispatchCreate(
    route.path,
    key,
    body,
    { ...recovery, ...writer },
    dispatchCreateStore
  );
}

export async function savedFailurePost(
  destination: string | undefined,
  key: string | undefined,
  resource: "comments" | "artifacts" = "comments",
  options: { followSavedDestination?: boolean } = {}
): Promise<SavedFailurePost | undefined> {
  const issue = destination ? REPORT_ISSUE.exec(destination)?.[1] : undefined;
  if (!issue || !key) return;
  const { path, previousPaths, latest, saved, readBackOnly, loginUnproved } =
    await failureCreateRoute(issue, key, resource);
  if (
    !options.followSavedDestination &&
    resource === "comments" &&
    saved?.path === path &&
    saved.request?.body.issue !== issue &&
    !previousPaths.includes(saved.handoffFrom ?? "")
  )
    return;
  if (saved?.firstPostAt === undefined) {
    return latest !== key && saved?.request ? "may-create" : undefined;
  }
  return readBackOnly || loginUnproved || !isDispatchCreateReplayable(saved.firstPostAt)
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

export interface FailureReceipt {
  receipt: string;
  destination: string;
}

export async function sendFailureWithDestination(
  delivery: ReportDelivery,
  reserveReplacement: () => boolean = () => true
): Promise<FailureReceipt> {
  let issue = failureIssue(delivery.issue);
  const replacementIssue = delivery.replacementIssue && failureIssue(delivery.replacementIssue);
  const options = { runtime: dispatchKeyedRuntime, timeoutMs: 30_000 };
  let observedLogin: string | undefined;
  const getLogin = async () => (observedLogin ??= await readDispatchProxyLogin(options));
  async function prepareComment(): Promise<FailureWriter> {
    const login = await getLogin();
    return {
      login,
      async verifySession(session) {
        requireDispatchKeySession(login, session);
      },
      post: (attempt) =>
        proxyDispatchKeyedPost({
          ...options,
          legacyPaths: commentIssuePath.test(attempt.endpoint) ? [attempt.endpoint] : [],
        })({
          path: attempt.endpoint,
          key: attempt.key,
          body: { ...attempt.body, actor: attempt.actor },
          login: attempt.login,
          beforeSpawn: attempt.beforeSpawn,
        }),
    };
  }
  let receiptIssue: string | undefined;
  let lastReadIssue: string | undefined;
  function matchedReceipt(row: unknown, attempt: DispatchCreateAttempt, issue: string): string {
    const id = stringField(row, "id");
    const author = field(row, "author");
    if (!id) return "";
    if (
      normalizeDispatchCommentBody(stringField(row, "body")) !==
      normalizeDispatchCommentBody(stringField(attempt.body, "body"))
    )
      return "";
    return field(row, "issue_key") === issue &&
      field(row, "artifact_id") === null &&
      field(row, "anchor") == null &&
      field(row, "ask_id") === null &&
      field(row, "reply_to") === null &&
      field(row, "deleted_at") === null &&
      !field(row, "direct_session_id") &&
      matchesDispatchCreateActor(author, attempt.actor.id)
      ? id
      : "";
  }
  async function readReceipt(attempt: DispatchCreateAttempt) {
    const issue = commentAttemptIssue(attempt);
    if (!issue) return null;
    lastReadIssue = issue;
    let history: Record<string, unknown>[];
    try {
      history = await readCompleteDispatchList(
        async (path) => {
          const read = await captureCommand(["dispatch", "api", "--path", path], {
            timeoutMs: 30_000,
          });
          return dispatchApiAnswer(read.code, read.stdout, read.stderr);
        },
        finalCommentPath,
        new URLSearchParams({ issue }),
        200,
        `Dispatch failure comments for ${issue}`,
        (row) =>
          typeof row.body === "string" &&
          (row.issue_key === issue ||
            (row.issue_key === null && stringField(row, "artifact_id").trim().length > 0))
      );
    } catch (error) {
      if (!(error instanceof Unreadable)) throw error;
      checkWakeDeadline();
      return null;
    }
    const body = normalizeDispatchCommentBody(stringField(attempt.body, "body"));
    const matches: string[] = [];
    for (const row of history) {
      if (normalizeDispatchCommentBody(stringField(row, "body")) !== body) continue;
      if (stringField(row, "artifact_id").trim() || stringField(row, "reply_to").trim()) continue;
      if (
        row.artifact_id !== null ||
        row.anchor != null ||
        row.ask_id === undefined ||
        row.reply_to === undefined ||
        row.deleted_at === undefined ||
        !stringField(row.author, "id") ||
        (field(row.author, "proven") !== true &&
          field(field(row.author, "act"), "session_proven") !== true)
      ) {
        return null;
      }
      const receipt = matchedReceipt(row, attempt, issue);
      if (receipt) matches.push(receipt);
    }
    if (matches.length > 1) return null;
    const receipt = matches[0] ?? "";
    if (receipt) receiptIssue = issue;
    return receipt;
  }
  const { prepareBody } = delivery;
  const prepareText =
    prepareBody &&
    (async (owner: string) => {
      const body = await prepareBody(`dispatch://${owner}`);
      return failureCommentBody({ ...delivery, body });
    });
  let key = delivery.key;
  let text = failureCommentBody(delivery);
  let replacementReserved = false;
  const seen = new Set<string>();
  for (;;) {
    checkWakeDeadline();
    if (seen.has(key)) throw new Error("Cyclic Dispatch failure supersession");
    seen.add(key);
    let route = await failureCreateRoute(issue, key, "comments");
    const savedBody = route.saved?.request?.body;
    if (route.saved?.path === finalCommentPath && savedBody) {
      issue = failureIssue(`dispatch://${stringField(savedBody, "issue")}`);
      text = stringField(savedBody, "body");
    } else if (!route.saved && replacementIssue && replacementIssue !== issue) {
      issue = replacementIssue;
      route = await failureCreateRoute(issue, key, "comments");
    }
    if (
      seen.size > 1 &&
      !route.started &&
      !route.readBackOnly &&
      !replacementReserved &&
      !reserveReplacement()
    ) {
      throw new Error("The report resend is queued for a later wake");
    }
    replacementReserved = false;
    if (prepareText && !route.saved?.request && !route.started && !route.readBackOnly) {
      await getLogin();
      text = await prepareText(issue);
    }
    const body = { issue, body: text };
    const recovery: DispatchCreateRecovery = {
      cutover: {
        previousPaths: route.previousPaths,
        finalBody(attempt) {
          const owner = commentAttemptIssue(attempt);
          if (!owner || typeof attempt.body.body !== "string") {
            throw new Error("Invalid saved Dispatch failure comment");
          }
          return { issue: owner, body: attempt.body.body };
        },
      },
      readReceipt,
      directReceipt(row, attempt) {
        const owner = commentAttemptIssue(attempt);
        if (!owner) return "";
        const receipt = matchedReceipt(row, attempt, owner);
        if (receipt) receiptIssue = owner;
        return receipt;
      },
      readConfirmed: true,
      reserveReplacement,
    };
    const result =
      replacementIssue && replacementIssue !== issue && route.expired && !route.readBackOnly
        ? await replaceFailureDestination(
            route,
            key,
            body,
            replacementIssue,
            recovery,
            getLogin,
            prepareText &&
              (async () => {
                if (!reserveReplacement())
                  throw new Error("The report resend is queued for a later wake");
                replacementReserved = true;
                return prepareText(replacementIssue);
              })
          )
        : await recoverFailureCreate(route, key, body, recovery, prepareComment);
    if (result.status === "superseded") {
      if (result.next.path !== finalCommentPath) {
        throw new Error("Invalid saved Dispatch failure replacement path");
      }
      const next = await savedDispatchCreateAttempts(
        result.next.path,
        { logicalKey: result.next.logicalKey, previousPaths: [] },
        dispatchCreateStore
      );
      const saved = next?.get(result.next.logicalKey);
      const savedIssue = stringField(saved?.request?.body, "issue");
      const savedText = saved?.request?.body.body;
      if (typeof savedText !== "string") {
        throw new Error("Invalid saved Dispatch failure replacement");
      }
      issue = failureIssue(`dispatch://${savedIssue}`);
      key = result.next.logicalKey;
      text = savedText;
      continue;
    }
    if (result.status === "sent") {
      if (!receiptIssue) throw new Error("Invalid Dispatch comment receipt destination");
      return { receipt: result.receipt, destination: `dispatch://${receiptIssue}` };
    }
    const detail = "detail" in result ? `: ${result.detail}` : "";
    const error = `Dispatch failure report has no confirmed receipt${detail}`;
    if (result.status === "unknown") {
      const owner = commentIssuePath.exec(result.endpoint)?.[1] ?? lastReadIssue ?? issue;
      const destination = `dispatch://${owner}`;
      if (result.committed) throw new DispatchCreateCommittedUnattributed(error, destination);
      throw new DispatchCreateUnknown(error, destination);
    }
    throw new Error(error);
  }
}

async function replaceFailureDestination(
  route: { path: string; previousPaths: readonly string[] },
  key: string,
  body: { issue: string; body: string },
  replacementIssue: string,
  recovery: DispatchCreateRecovery,
  getLogin: () => Promise<string>,
  prepareReplacement?: () => Promise<string>
) {
  let savedText: string | undefined;
  const result = await recoverDispatchCreate(
    route.path,
    key,
    body,
    {
      ...recovery,
      async readReceipt(attempt) {
        const receipt = await recovery.readReceipt(attempt);
        if (receipt === "" && typeof attempt.body.body === "string") savedText = attempt.body.body;
        return receipt;
      },
    },
    dispatchCreateStore
  );
  if (result.status !== "pending" || savedText === undefined) return result;
  let login: string;
  try {
    login = await getLogin();
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) throw error;
    checkWakeDeadline();
    return result;
  }
  const session = proxySession();
  requireDispatchKeySession(login, session);
  const replacementText = prepareReplacement ? await prepareReplacement() : savedText;
  const replacement = await supersedeDispatchCreate(
    { path: route.path, logicalKey: key, previousPaths: route.previousPaths },
    {
      path: finalCommentPath,
      logicalKey: dispatchCreateKey("failure-comment-supersession", key, replacementIssue),
      body: { issue: replacementIssue, body: replacementText },
      login,
      session,
    },
    recovery.readReceipt,
    dispatchCreateStore
  );
  return replacement.status === "prepared"
    ? ({ status: "superseded", next: replacement.next } as const)
    : replacement;
}

export async function sendFailure(
  delivery: ReportDelivery,
  reserveReplacement?: () => boolean
): Promise<string> {
  const { receipt } = await sendFailureWithDestination(delivery, reserveReplacement);
  return receipt;
}
