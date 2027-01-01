import { readFileSync, writeFileSync } from "node:fs";
import { installFixtureCommandSpawn } from "./fixture-command-spawn.ts";

export const feedbackAsk = "01930000-0000-7000-8000-000000000021";

type FixtureInput = { asked_of?: string; body?: string } & Record<string, unknown>;
type FixtureRow = { id: string; body?: string };

interface DispatchState {
  asks: FixtureRow[];
  comments: FixtureRow[];
  markdown?: string;
  documentAuthor?: { kind: "session"; id?: string };
  feedback?: { answer: unknown; agreement: unknown };
  feedbackReads?: number;
  reportWrites?: { key: string; input: FixtureInput; session?: string }[];
  reportReads?: number;
  failReportRead?: boolean;
  failDailyReport?: boolean;
  loseReportReceipt?: boolean;
  commentReceipts?: Record<string, FixtureRow>;
}

function option(args: string[], name: string): string | undefined {
  const index = args.indexOf(name);
  return index < 0 ? undefined : args[index + 1];
}

function json(value: unknown) {
  return { code: 0, stdout: `${JSON.stringify(value)}\n` };
}

function dispatch([command, ...args]: string[], stdin: string, env: NodeJS.ProcessEnv) {
  const file = env.OWNER_PROXY_DAILY_CLI_STATE;
  if (!file) throw new Error("The daily CLI fixture requires a private Dispatch state file");
  const state: DispatchState = JSON.parse(readFileSync(file, "utf8"));
  const save = () => writeFileSync(file, JSON.stringify(state));
  const path = option(args, "--path") ?? "";
  const write = args.includes("--method");
  const session = env.OMP_SESSION_ID;
  const print = (value: unknown, status = "created") =>
    json(args.includes("--keyed-outcome") ? { status, receipt: value } : value);
  if (command === "artifact" || (path === "/api/v1/issues/TEST-7/artifacts" && write)) {
    if (
      state.markdown !== undefined ||
      (command === "artifact" && option(args, "--issue") !== "TEST-7")
    ) {
      return { code: 73 };
    }
    state.markdown = command === "artifact" ? stdin : JSON.parse(stdin).content;
    state.documentAuthor = { kind: "session", id: session };
    save();
    return print({ id: "review-document" });
  }
  if (command === "comment" && option(args, "--ref") === "dispatch://TEST-7") {
    state.comments.push({ id: "failure-comment", body: stdin });
    save();
    return print({ id: "failure-comment" });
  }
  if (
    (path ===
      "/api/v2/me/answers?session=fixture-judge&token_id=fixture-token-id&limit=200&offset=0" ||
      path === `/api/v2/asks/${feedbackAsk}/my-answers?limit=200&offset=0`) &&
    option(args, "--expect-owner") === "owner@example.test"
  ) {
    state.feedbackReads = (state.feedbackReads ?? 0) + 1;
    save();
    return state.feedback
      ? print({ offset: 0, total: 1, limit: 200, items: [state.feedback.answer] })
      : { code: 1, stderr: "fixture exact-ask source unavailable\n" };
  }
  if (
    path.startsWith("/api/v1/me/agreements?") &&
    new URLSearchParams(path.split("?")[1]).get("ask") === feedbackAsk
  ) {
    const rows = state.feedback ? [state.feedback.agreement] : [];
    return print({ offset: 0, total: rows.length, limit: 200, rows });
  }
  if (path.startsWith("/api/v1/issues/TEST-7/artifacts/")) {
    if (!state.markdown) return { code: 1, stdout: "ARTIFACT_NOT_FOUND: no document\n" };
    return print({ id: "review-document", kind: "doc", created_by: state.documentAuthor });
  }
  if (
    path === "/api/v1/artifacts/review-document/text?blocks=true" &&
    state.markdown !== undefined
  ) {
    let pos = 0;
    const blocks = [];
    for (const line of state.markdown.split("\n")) {
      const end = pos + Buffer.byteLength(line);
      if (line) {
        blocks.push({
          id: `mark-${pos}`,
          type: line.startsWith("#") ? "heading" : "paragraph",
          from: pos,
          to: end,
        });
      }
      pos = end + 1;
    }
    return print({ markdown: state.markdown, token: "document-token", blocks });
  }
  if (path !== "/api/v1/issues/TEST-7/asks" && path !== "/api/v1/issues/TEST-7/comments") {
    return { code: 75, stderr: `${path}\n` };
  }
  const isAsk = path.endsWith("/asks");
  const rows = isAsk ? state.asks : state.comments;
  const reportWrites = isAsk ? undefined : state.reportWrites;
  if (!write) {
    if (reportWrites) {
      state.reportReads = (state.reportReads ?? 0) + 1;
      save();
    }
    if (state.failReportRead) {
      state.failReportRead = false;
      save();
      return { code: 1, stderr: "fixture report receipt read unavailable\n" };
    }
    return print(rows);
  }

  const input: FixtureInput = JSON.parse(stdin);
  const key = option(args, "--idempotency-key");
  if (reportWrites) {
    if (!key || !args.includes("--keyed-outcome")) return { code: 76 };
    reportWrites.push({ key, input, session });
    const previous = state.commentReceipts?.[key];
    if (previous) {
      save();
      return print(previous, "replayed");
    }
  }
  const isReport = input.body?.includes("<!-- owner-proxy:daily-report-");
  if (state.failDailyReport && isReport) {
    state.failDailyReport = false;
    save();
    return { code: 1, stderr: "fixture daily report delivery unavailable\n" };
  }
  if (isAsk && input.asked_of !== "owner@example.test") return { code: 74 };
  const row = {
    id: `row-${rows.length}`,
    issue_key: "TEST-7",
    author: { kind: "session", id: session, proven: true },
    ...input,
  };
  rows.push(row);
  if (reportWrites && key) {
    state.commentReceipts ??= {};
    state.commentReceipts[key] = row;
  }
  if (state.loseReportReceipt && isReport) {
    state.loseReportReceipt = false;
    save();
    return { code: 1, stderr: "fixture lost the accepted report receipt\n" };
  }
  save();
  return print(row);
}

function broker(args: string[], stdin: string, env: NodeJS.ProcessEnv) {
  const fixture = env.OWNER_PROXY_DAILY_CLI_BROKER;
  if (fixture === "wake") {
    if (args[0] === "self") return json({ grants: [], pending_requests: [] });
    if (args[0] === "DATADOG_HOST_INTAKE=DD_API_KEY") return { code: 0 };
  }
  const separator = args.indexOf("--");
  if (
    !fixture ||
    args[0] !== "TEST_READ=DISPATCH_TOKEN" ||
    separator < 0 ||
    args[separator + 1] !== "dispatch"
  ) {
    return { code: 74 };
  }
  const command = args.slice(separator + 2);
  if (fixture === "wake") {
    const path = option(command, "--path");
    if (path === "/auth/whoami") return json({ event_head: "0" });
    if (path?.startsWith("/api/v1/events/log?") || path?.startsWith("/api/v1/inbox?"))
      return json([]);
  }
  return dispatch(command, stdin, env);
}

if (process.env.OWNER_PROXY_DAILY_CLI_STATE) {
  installFixtureCommandSpawn({ dispatch, "agent-secrets": broker });
  const at = process.env.OWNER_PROXY_DAILY_CLI_TIME;
  if (at) {
    const NativeDate = Date;
    const now = NativeDate.parse(at);
    globalThis.Date = new Proxy(NativeDate, {
      construct(target, args, newTarget) {
        return Reflect.construct(target, args.length ? args : [now], newTarget);
      },
      apply() {
        return new NativeDate(now).toString();
      },
      get(target, key, receiver) {
        return key === "now" ? () => now : Reflect.get(target, key, receiver);
      },
    });
  }
}
