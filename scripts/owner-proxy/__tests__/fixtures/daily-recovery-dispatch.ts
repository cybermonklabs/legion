import { chmodSync, existsSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { installFixtureCommandSpawn } from "./fixture-command-spawn.ts";

interface FixtureRow {
  id: string;
  issue_key?: string;
  question?: string;
  body?: string;
}

installFixtureCommandSpawn({ dispatch, "agent-secrets": broker });

function broker(args: string[], _stdin: string, env: NodeJS.ProcessEnv) {
  const [command] = args;
  const path = args.at(-1);
  if (command === "self") return { code: 0, stdout: '{"grants":[],"pending_requests":[]}\n' };
  if (command === "DATADOG_HOST_INTAKE=DD_API_KEY") return { code: 0 };
  if (path === "/auth/whoami") return { code: 0, stdout: '{"event_head":"0"}\n' };
  if (path?.startsWith("/api/v1/events/log?")) return { code: 0, stdout: "[]\n" };
  if (path?.startsWith("/api/v1/inbox?")) {
    const inbox = `${env.OWNER_PROXY_FIXTURE_STATE}.inbox`;
    return { code: 0, stdout: existsSync(inbox) ? readFileSync(inbox, "utf8") : "[]\n" };
  }
  return { code: 2 };
}

function dispatch([command, ...args]: string[], stdin: string, env: NodeJS.ProcessEnv) {
  const file = env.OWNER_PROXY_FIXTURE_STATE;
  const attestation = env.OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION;
  if (!file || !attestation) throw new Error("Recovery fixture paths are required");
  const flag = (key: string) => args[args.indexOf(key) + 1] ?? "";
  let stdout = "";
  let stderr = "";
  const printStdout = (...values: string[]) => {
    stdout += values.join(" ") + "\n";
  };
  const printStderr = (...values: string[]) => {
    stderr += values.join(" ") + "\n";
  };
  const result = (code: number) => ({ code, stdout, stderr });
  const state = JSON.parse(readFileSync(file, "utf8"));
  const save = () => {
    const next = file + ".next-" + process.pid;
    writeFileSync(next, JSON.stringify(state));
    renameSync(next, file);
  };
  const path = flag("--path");
  const print = (value: unknown, status = "created") =>
    printStdout(
      JSON.stringify(args.includes("--keyed-outcome") ? { status, receipt: value } : value)
    );
  if (command === "comment" && /^dispatch:\/\/TEST-[78]$/.test(flag("--ref"))) {
    state.failures ??= [];
    state.failures.push({ issue: flag("--ref"), body: stdin });
    save();
    print({ id: "failure-comment" });
    return result(0);
  }
  if (command === "api" && path === "/api/v1/markdown/round-trip") {
    if (flag("--method") !== "POST" || flag("--body-file") !== "-") return result(2);
    const input = JSON.parse(stdin);
    if (input.new_document !== true || input.markdown !== state.reviewRendering?.input)
      return result(2);
    state.reviewRoundTrips = (state.reviewRoundTrips ?? 0) + 1;
    save();
    print({ markdown: state.reviewRendering.canonical });
    return result(0);
  }
  if (
    (command === "artifact" && flag("--issue") === "TEST-7") ||
    (path === "/api/v1/issues/TEST-7/artifacts" && args.includes("--method"))
  ) {
    const input = stdin;
    const { name, content } =
      command === "artifact" ? { name: flag("--name"), content: input } : JSON.parse(input);
    const id = name.replace(/\./g, "-");
    state.documents ??= {};
    state.uploadedReviewMarkdown = content;
    if (state.reviewRendering && state.reviewRendering.input !== content) {
      printStderr("Review upload differs from the recorded renderer input");
      return result(2);
    }
    state.documents[id] = state.reviewRendering?.stored ?? content;
    state.markdown = state.documents[id];
    state.documentAuthors ??= {};
    state.documentAuthors[id] = { kind: "session", id: env.OMP_SESSION_ID };
    state.reviewPublishedAt ??= env.OWNER_PROXY_FIXTURE_TIME;
    save();
    print({ id });
  } else if (command === "api" && path.startsWith("/api/v1/issues/TEST-7/artifacts/")) {
    if (state.failReview) {
      state.failReview = false;
      save();
      printStderr("fixture review publication unavailable");
      return result(1);
    }
    const id = path.split("/").at(-1) ?? "";
    if (!state.documents?.[id]) {
      printStdout("ARTIFACT_NOT_FOUND: no review exists");
      return result(1);
    }
    print({
      id,
      kind: "doc",
      created_at: state.reviewPublishedAt,
      created_by: state.documentAuthors?.[id],
    });
  } else if (command === "api" && /^\/api\/v1\/artifacts\/[^/]+\/text\?blocks=true$/.test(path)) {
    const markdown = state.documents[path.split("/")[4] ?? ""];
    const heading = /^## Review .+$/m.exec(markdown);
    if (!heading) return result(2);
    const from = Buffer.byteLength(markdown.slice(0, heading.index));
    print({
      markdown,
      token: "fixture-token",
      blocks: [
        { id: "review-heading", type: "heading", from, to: from + Buffer.byteLength(heading[0]) },
      ],
    });
  } else if (command === "api" && /^\/api\/v1\/artifacts\/[^/]+\/comments$/.test(path)) {
    if (!state.documents?.[path.split("/")[4] ?? ""]) return result(2);
    print(state.reviewComments ?? []);
  } else if (command === "api" && /^\/api\/v1\/asks\/row-\d+$/.test(path)) {
    const ask = state.asks.find((row: FixtureRow) => row.id === path.split("/").at(-1));
    if (!ask) return result(2);
    print({ ask });
  } else if (command === "api" && /^\/api\/v1\/issues\/TEST-[78]\/(asks|comments)$/.test(path)) {
    const issue = path.split("/")[4] ?? "";
    const isAsk = path.endsWith("/asks");
    const rows: FixtureRow[] = isAsk ? state.asks : state.comments;
    if (state.unavailableIssue === issue) {
      printStdout("ISSUE_NOT_FOUND: no such fixture issue");
      return result(1);
    }
    if (!args.includes("--method")) {
      if (isAsk && state.holdAskReadback === "incomplete") {
        print([{}]);
        return result(0);
      }
      if (isAsk && state.holdAskReadback === "absent") {
        state.holdAskReads ??= [];
        state.holdAskReads.push(issue);
        save();
      }
      if (!isAsk && env.OWNER_PROXY_FIXTURE_CHANGE_ATTESTATION === "1")
        chmodSync(attestation, 0o644);
      if (!isAsk && state.reportWire) {
        state.reportWire.push("GET");
        save();
      }
      if (!isAsk && state.reportRoutes) {
        state.reportRoutes.push(["GET", path]);
        save();
      }
      if (state.failReportRead && path.endsWith("/comments")) {
        delete state.failReportRead;
        save();
        printStderr("fixture could not read comment receipts");
        return result(1);
      }
      const hidden = !isAsk && state.hideOnceReport;
      if (hidden) {
        delete state.hideOnceReport;
        save();
      }
      const scoped = rows
        .filter((row) => (row.issue_key ?? "TEST-7") === issue && row.id !== hidden)
        .map((row) => {
          const text = isAsk ? row.question : row.body;
          return {
            ...row,
            ...(text?.includes(state.hidePublicationWriter ?? "\0") && { author: undefined }),
            ...(isAsk &&
              text?.includes(state.wrongAskRecipient ?? "\0") && {
                asked_of: "other@example.test",
              }),
            ...(!isAsk &&
              text?.includes(state.editReadbackReport ?? "\0") && {
                body: "Edited report\n\n" + state.editReadbackReport,
              }),
          };
        });
      const visible = isAsk ? scoped : scoped.filter((row) => row.id !== state.hideCommittedNotice);
      print(
        isAsk
          ? scoped.filter(
              (row) =>
                !(
                  state.hideReviewAskDay &&
                  row.id === "row-0" &&
                  row.question?.includes(
                    "<!-- owner-proxy:daily-review-" + state.hideReviewAskDay + " -->"
                  )
                ) &&
                !(
                  state.holdFault?.outcome === "committed" &&
                  row.question?.includes(state.holdFault.marker)
                )
            )
          : visible
      );
    } else {
      const input = JSON.parse(stdin);
      const holdFault =
        isAsk && input.question.includes(state.holdFault?.marker ?? "\0")
          ? state.holdFault.outcome
          : undefined;
      if (path.endsWith("/asks")) {
        state.askWrites ??= [];
        state.askWrites.push({ key: flag("--idempotency-key"), question: input.question });
        if (holdFault === "refused") {
          save();
          printStdout(JSON.stringify({ status: "refused", code: "FORBIDDEN" }));
          return result(1);
        }
        if (holdFault === "lost_before_create" && state.askWrites.length === 1) {
          state.holdAskReadback = "incomplete";
          save();
          printStderr("dispatch: status: 503\nfixture lost the ask result before creating it");
          return result(1);
        }
        const previous = state.askReceipts?.[flag("--idempotency-key")];
        if (previous) {
          save();
          print(previous, "replayed");
          return result(0);
        }
      } else {
        const key = flag("--idempotency-key");
        if (!key || !args.includes("--keyed-outcome")) return result(5);
        if (
          input.body?.includes("<!-- owner-proxy-report:") ||
          /\n\nOwner proxy notice [^\n]+\.$/.test(input.body ?? "")
        ) {
          state.failureAttempts ??= [];
          state.failureAttempts.push({ issue: "dispatch://" + issue, key, body: input.body });
          if (state.refuseFailureNotice) {
            save();
            printStdout(JSON.stringify({ status: "refused", code: "FORBIDDEN" }));
            return result(1);
          }
          state.failures ??= [];
          const row = {
            id: "failure-" + state.failures.length,
            issue_key: issue,
            artifact_id: null,
            author: { kind: "session", id: env.OMP_SESSION_ID, proven: true },
            body: input.body,
          };
          state.failures.push({ issue: "dispatch://" + issue, body: input.body });
          save();
          print(row);
          return result(0);
        }
        state.reportWire?.push("POST");
        state.reportRoutes?.push(["POST", path]);
        state.reportWrites ??= [];
        state.reportWrites.push({ key, body: input.body, session: env.OMP_SESSION_ID });
        if (state.refuseNextReport) {
          delete state.refuseNextReport;
          save();
          printStdout(JSON.stringify({ status: "refused", code: "FORBIDDEN" }));
          return result(1);
        }
        const previous = state.reportReceipts?.[key];
        if (previous) {
          save();
          print(previous, "replayed");
          return result(0);
        }
        if (state.failNoticeMarker && input.body?.includes(state.failNoticeMarker)) {
          delete state.failNoticeMarker;
          save();
          printStderr("dispatch: status: 503\nfixture rejected the hold notice before creating it");
          return result(1);
        }
      }
      if (
        path.endsWith("/asks") &&
        state.failReviewAskDay &&
        input.question?.includes("<!-- owner-proxy:daily-review-" + state.failReviewAskDay + " -->")
      ) {
        delete state.failReviewAskDay;
        save();
        printStderr("dispatch: status: 503\nfixture rejected the review ask");
        return result(1);
      }
      if (
        state.failReportDay &&
        input.body?.includes("<!-- owner-proxy:daily-report-" + state.failReportDay + " -->")
      ) {
        delete state.failReportDay;
        save();
        printStderr("fixture rejected the older report");
        return result(1);
      }
      if (path.endsWith("/asks") && input.asked_of !== "owner@example.test") return result(3);
      const row = {
        id: "row-" + rows.length,
        issue_key: issue,
        author: { kind: "session", id: env.OMP_SESSION_ID },
        ...input,
      };
      rows.push(row);
      if (isAsk) {
        state.askReceipts ??= {};
        state.askReceipts[flag("--idempotency-key")] = row;
        if (holdFault === "committed") {
          save();
          printStdout(JSON.stringify({ status: "committed_no_receipt" }));
          return result(0);
        }
        if (state.lostAskResponse) {
          delete state.lostAskResponse;
          save();
          printStderr("dispatch: status: 503\nfixture lost the accepted ask response");
          return result(1);
        }
      }
      if (path.endsWith("/comments")) {
        state.reportReceipts ??= {};
        state.reportReceipts[flag("--idempotency-key")] = row;
        if (state.commitHoldNotice && input.body?.includes(state.commitHoldNotice)) {
          state.hideCommittedNotice = row.id;
          save();
          printStdout(JSON.stringify({ status: "committed_no_receipt" }));
          return result(0);
        }
        const marker = "owner-proxy:daily-report-";
        if (
          state.commitWithoutReportReceipt &&
          input.body?.includes(marker + state.commitWithoutReportReceipt)
        ) {
          delete state.commitWithoutReportReceipt;
          state.failReportRead = true;
          save();
          printStdout(JSON.stringify({ status: "committed_no_receipt" }));
          return result(0);
        }
        if (state.loseReportDay && input.body?.includes(marker + state.loseReportDay)) {
          delete state.loseReportDay;
          if (state.hideLostReportOnce) state.hideOnceReport = row.id;
          save();
          printStderr("dispatch: status: 503\nfixture lost the report receipt");
          return result(1);
        }
      }
      if (
        isAsk &&
        state.askImpostor &&
        input.question?.includes("<!-- owner-proxy:daily-review-")
      ) {
        const author =
          state.askImpostor === "parent"
            ? { kind: "session", id: "00000000-0000-0000-0000-000000000001" }
            : {
                kind: "user",
                id: input.asked_of,
                act: {
                  session: env.OMP_SESSION_ID,
                  session_proven: true,
                  token_id: "personal-token",
                },
              };
        rows.push({ ...row, id: "row-1", author });
      }
      save();
      if (
        path.endsWith("/asks") &&
        state.hideReviewAskDay &&
        row.question.includes("<!-- owner-proxy:daily-review-" + state.hideReviewAskDay + " -->")
      ) {
        if (args.includes("--keyed-outcome")) {
          printStdout(JSON.stringify({ status: "committed_no_receipt" }));
          return result(0);
        }
        printStderr("dispatch: status: 503\nfixture lost the review ask receipt");
        return result(1);
      }
      print(row);
    }
  } else {
    printStderr("Unexpected fixture command", command, path);
    return result(4);
  }
  return result(0);
}
