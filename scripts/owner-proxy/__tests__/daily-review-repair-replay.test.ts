import { expect, test } from "bun:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  dailyReviewRepairDelivery,
  type ReviewRepairDelivery,
  repairDailyReviewAct,
} from "../../../skills/owner-proxy/scripts/lib/daily-review-repair.ts";
import { reportUnattributedRepair } from "../../../skills/owner-proxy/scripts/lib/daily-review-repair-journal.ts";
import { processReviewComment } from "../../../skills/owner-proxy/scripts/lib/daily-review-worker.ts";
import { scheduledDailyWork } from "../../../skills/owner-proxy/scripts/lib/daily-schedule.ts";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { claimReportPost } from "../../../skills/owner-proxy/scripts/lib/report-post-budget.ts";
import {
  appendRunReport,
  runReportPath,
} from "../../../skills/owner-proxy/scripts/lib/run-report-file.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const issue = "FIX-10";
const askId = "4dbcfc25-3f8a-4a4f-98d6-bafa8941e2fd";
const askPath = `/api/v1/asks/${askId}`;
const issuePath = `/api/v1/issues/${issue}`;
const ownerReportPath = "/api/v1/issues/FIX-11/comments";
const artifactId = "ae65ed3b-dfeb-4424-a68f-d021ba8eb994";
const artifactPath = `/api/v1/artifacts/${artifactId}`;
const priorReviewId = "ce921c8f-b620-4438-b641-4289e3d183c8";
const repairedReviewId = "aada3d5a-3e5f-4765-90d7-b54eca51c9dd";
const noticeId = "70ce5da6-1154-424c-97f3-53e35f6d21de";
const item = `dispatch://${issue}/ask/${askId}`;
const document = "dispatch://FIX/artifact/review-md";
const commentId = "33374420-fdf3-4ba2-8ac0-b62fd842d91c";
const owner = "owner@example.test";
const session = "repair-session";
const replacementSession = "replacement-worker";
const token = "repair-token";
const answeredAt = "2026-12-10T11:04:59.142043Z";
const correctedAt = "2026-12-11T03:05:00.512Z";
const publishedAt = "2026-12-11T03:00:00Z";
const repairedAt = "2026-12-11T03:06:00.581991Z";
const fixtureCredential = "isolated-repair-credential";
const previous = {
  user: owner,
  at: answeredAt,
  text: null as string | null,
  selected: ["blue"],
  act: { session: "original-session", token_id: "original-token" },
};
const original: ProxyEntry = {
  id: "01KAA000000000000000000001",
  at: answeredAt,
  type: "confirmed",
  actor: `person:${owner}`,
  session: previous.act.session,
  judge_session: previous.act.session,
  token_id: previous.act.token_id,
  kind: "questions",
  item,
  project: "FIX",
  revision: null,
  mode: "decide",
  source_event_id: 80,
  read_back: { answer: previous },
};
const correction: ProxyEntry = {
  ...original,
  id: "01KAA000000000000000000002",
  at: correctedAt,
  type: "owner_answer",
  trigger: "correction",
  source: "daily_review",
  feedback: "disagree",
  corrects: original.id,
  answer_event_id: commentId,
  answered_at: correctedAt,
  link: `${document}/comment/${commentId}`,
  answer: "Select: green",
};

type Operation = "repair" | "notice";
type Loss =
  | "before apply"
  | "after apply"
  | "in flight"
  | "committed before readback"
  | "native refusal";
type InvalidProof = "unreadable" | "mismatched" | "different token";
type Scenario = {
  operation: Operation;
  loss: Loss;
  invalid?: InvalidProof;
  replacementWorker?: boolean;
  approval?: boolean;
  artifact?: boolean;
  unattested?: boolean;
  exhaustedBudget?: boolean;
  transportReceipt?: "created" | "replayed";
  readback?: "recovers" | "expires";
};
type Write = {
  operation: Operation;
  key: string | null;
  actor: string | null;
  path: string;
  keyedOutcome: boolean;
  body: Record<string, unknown>;
};

async function exercise({
  operation,
  loss,
  invalid,
  replacementWorker,
  approval,
  artifact,
  unattested,
  exhaustedBudget,
  transportReceipt,
  readback,
}: Scenario) {
  const rootPath = artifact ? artifactPath : issuePath;
  const rootRef = artifact ? `dispatch://FIX/artifact/${artifactId}` : `dispatch://${issue}`;
  const target = `${rootRef}/ask/${askId}`;
  const answerPath = approval
    ? `/api/v2/asks/${askId}/approval-review-corrections`
    : `${askPath}/answer`;
  const priorAnswer = approval
    ? { ...previous, selected: ["Approve"], text: "Initial approval" }
    : previous;
  const documents = [{ artifact_id: artifactId, version: 7 }];
  const priorAsk = {
    id: askId,
    issue_key: artifact ? null : issue,
    artifact_id: artifact ? artifactId : null,
    kind: approval ? "approval" : "question",
    state: "answered",
    edited_at: null,
    author: { kind: "user", id: "asker@example.test", proven: true },
    options: [{ label: "blue" }, { label: "green" }],
    ...(approval && { approval: { documents } }),
    answer: priorAnswer,
  };
  const priorReview = {
    ...documents[0],
    id: priorReviewId,
    ask_id: askId,
    state: "approved",
    reason: priorAnswer.text,
    created_at: answeredAt,
    actor: { kind: "user", id: owner, proven: true, act: priorAnswer.act },
  };
  const act: ProxyEntry = {
    ...original,
    item: target,
    ...(approval && {
      kind: "approvals",
      revision: { documents },
      read_back: { ask: priorAsk, answer: priorAnswer, reviews: [priorReview] },
    }),
  };
  const reason = "Add a rollback step.";
  const feedback: ProxyEntry = {
    ...correction,
    item: target,
    kind: act.kind,
    revision: act.revision,
    ...(approval && {
      answer: `Select: changes_requested\n\n${reason}`,
      owner_answer: { replacement: { kind: "approval", action: "changes_requested", reason } },
    }),
  };
  const dir = await mkdtemp(join(tmpdir(), "owner-repair-replay-"));
  const configPath = join(dir, "config.yaml");
  const ledgerPath = join(dir, "ledger.md");
  const ledger = openLedger(ledgerPath);
  const writes: Write[] = [];
  const repairs: (typeof previous)[] = [];
  const notices: Record<string, unknown>[] = [];
  const ownerNotices: string[] = [];
  let readbackReads = 0;
  const appliedKeys = new Map<string, Write>();
  let awaiting: Write | undefined;
  let committed: Write | undefined;
  let faultRaised = false;
  let failRead = false;
  let changeProof = false;
  let tokenId = token;
  let currentSession = session;
  const apply = (write: Write) => {
    if (write.key) appliedKeys.set(write.key, write);
    if (write.operation === "repair") {
      if (!write.actor) throw new Error("Missing repair sender");
      repairs.push({
        user: owner,
        at: repairedAt,
        text: String(approval ? write.body.reason : write.body.text),
        selected: approval ? ["Request changes"] : ["green"],
        act: { session: write.actor, token_id: tokenId },
      });
    } else {
      notices.push({
        id: noticeId,
        issue_key: priorAsk.issue_key,
        artifact_id: priorAsk.artifact_id,
        ask_id: write.body.ask_id,
        body: write.body.body,
        author: { kind: "session", id: write.actor, proven: true },
        created_at: repairedAt,
        deleted_at: null,
      });
    }
  };
  const outage = () => new Response(null, { status: 503 });
  const keyedConflict = (code: "KEY_COMMITTED" | "KEY_IN_FLIGHT", key: string | null) =>
    Response.json(
      { code, error: code },
      { status: 409, headers: key ? { "Idempotency-Key": key } : {} }
    );
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      const path = url.pathname;
      const answer = repairs.at(-1) ?? priorAnswer;
      if (path === ownerReportPath && request.method === "POST") {
        ownerNotices.push(await request.text());
        return Response.json({ id: "owner-notice" }, { status: 201 });
      }
      if (path === "/auth/whoami") {
        if (request.headers.get("Authorization") !== `Bearer ${fixtureCredential}`)
          return new Response(null, { status: 403 });
        return Response.json({ kind: "user", login: owner, session, token_id: tokenId });
      }
      if (path === askPath) {
        if (operation === "repair") readbackReads++;
        if (operation === "repair" && failRead) return outage();
        return Response.json({ ask: { ...priorAsk, answer } });
      }
      if (artifact && path === artifactPath)
        return Response.json({
          id: artifactId,
          issue_key: null,
          project: "FIX",
          slug: "project-md",
        });
      if (approval && path === `${artifactPath}/reviews`)
        return Response.json([
          repairs.length
            ? {
                ...priorReview,
                id: repairedReviewId,
                state: "changes_requested",
                reason: answer.text,
                created_at: answer.at,
                actor: { ...priorReview.actor, act: answer.act },
              }
            : priorReview,
        ]);
      if (path === `${rootPath}/events`) {
        const eventActor = changeProof && operation === "repair" ? priorAnswer.act : answer.act;
        return Response.json(
          repairs.map(() => ({
            id: 81,
            seq: 2,
            issue_key: priorAsk.issue_key,
            artifact_id: priorAsk.artifact_id,
            project: "FIX",
            type: "ask.answered",
            created_at: repairedAt,
            actor: { kind: "user", id: owner, proven: true, act: eventActor },
            payload: {
              id: askId,
              kind: priorAsk.kind,
              state: "answered",
              previous_answer: priorAnswer,
              answer,
            },
          }))
        );
      }
      if (path === `${rootPath}/comments` && request.method === "GET") {
        if (operation === "notice") {
          readbackReads++;
          if (failRead) return readback ? Response.json([{ id: noticeId }]) : outage();
        }
        return Response.json(
          changeProof && operation === "notice"
            ? notices.map((row) => ({ ...row, author: { kind: "session", id: "another-session" } }))
            : notices
        );
      }
      if (request.method !== "POST" || (path !== answerPath && path !== `${rootPath}/comments`))
        return new Response(null, { status: 404 });
      const stage = path === answerPath ? "repair" : "notice";
      const body = (await request.json()) as Write["body"];
      const write: Write = {
        operation: stage,
        key: request.headers.get("Idempotency-Key"),
        path,
        keyedOutcome: request.headers.get("Fixture-Keyed-Outcome") === "1",
        actor:
          stage === "repair"
            ? url.searchParams.get("session")
            : request.headers.get("Fixture-Session"),
        body,
      };
      writes.push(write);
      if (
        write.actor !== (stage === "repair" || operation === "notice" ? session : currentSession) ||
        (stage === "repair" &&
          request.headers.get("Authorization") !== `Bearer ${fixtureCredential}`) ||
        (stage === "repair" &&
          approval &&
          JSON.stringify(body.actor) !== JSON.stringify({ kind: "session", id: session })) ||
        (stage === "notice" &&
          (body.ask_id !== askId ||
            JSON.stringify(body.actor) !== JSON.stringify({ kind: "session", id: write.actor }) ||
            JSON.stringify(body.mentions) !== '[{"target":"person:asker@example.test"}]'))
      )
        return new Response(null, { status: 403 });
      if (write.key && awaiting?.key === write.key)
        return keyedConflict("KEY_IN_FLIGHT", write.key);
      if (committed?.key && committed.key === write.key)
        return keyedConflict("KEY_COMMITTED", write.key);
      const prior = write.key && appliedKeys.get(write.key);
      if (prior) {
        if (JSON.stringify(prior) !== JSON.stringify(write))
          return new Response(null, { status: 422 });
        return Response.json({}, { status: stage === "notice" ? 201 : 200 });
      }
      if (
        stage === "repair" &&
        (body.expected_answer_at !== answer.at || body.expected_edited_at !== null)
      )
        return new Response(null, { status: 409 });
      if (stage === operation && !faultRaised) {
        faultRaised = true;
        if (loss === "native refusal") {
          return Response.json({ code: "FORBIDDEN" }, { status: 403 });
        }
        if (readback) {
          awaiting = write;
          failRead = true;
        } else if (loss === "after apply") {
          apply(write);
          failRead = true;
        } else if (loss === "in flight") {
          awaiting = write;
          if (write.key) return keyedConflict("KEY_IN_FLIGHT", write.key);
        } else if (loss === "committed before readback") {
          committed = write;
          if (transportReceipt && write.key) {
            return Response.json(
              { id: "transport-receipt", source_event_id: 999 },
              {
                status: 201,
                headers: {
                  "Idempotency-Key": write.key,
                  ...(transportReceipt === "replayed" && { "Idempotency-Replayed": "?1" }),
                },
              }
            );
          }
          return keyedConflict("KEY_COMMITTED", write.key);
        }
        return outage();
      }
      apply(write);
      return Response.json({}, { status: stage === "notice" ? 201 : 200 });
    },
  });
  const env = {
    ...(unattested
      ? { DISPATCH_URL: server.url.origin, OWNER_PROXY_ISOLATED_DISPATCH_ATTESTATION: undefined }
      : attestDispatchFixture(dir, server.url.origin)),
    DISPATCH_PUBLIC_URL: "https://dispatch.example",
    DISPATCH_SESSION_ID: undefined,
    DISPATCH_TOKEN: undefined,
    XDG_STATE_HOME: dir,
    OMP_SESSION_ID: session,
    PATH: `${dir}:${process.env.PATH}`,
  };
  const priorEnv = Object.fromEntries(Object.keys(env).map((name) => [name, process.env[name]]));
  try {
    for (const [name, value] of Object.entries(env)) {
      if (value === undefined) delete process.env[name];
      else process.env[name] = value;
    }
    await writeFile(
      join(dir, "agent-secrets"),
      `#!/bin/sh
[ "$1" = --grant ] && [ "$2" = fixture-grant ] || exit 74
shift 2
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done
[ "$#" -gt 1 ] || exit 74
shift
OWNER_PROXY_ACT_CREDENTIAL=${Bun.$.escape(fixtureCredential)} exec "$@"
`,
      { mode: 0o700 }
    );
    await writeFile(
      join(dir, "dispatch"),
      `#!${process.execPath}
const [command, ...args] = process.argv.slice(2);
const option = (name) => args.includes(name) ? args[args.indexOf(name) + 1] : undefined;
if (command === 'comment' && option('--ref') === 'dispatch://FIX-11') {
  const response = await fetch(new URL(${JSON.stringify(ownerReportPath)}, process.env.DISPATCH_URL), {
    method: 'POST',
    body: await Bun.stdin.text(),
  });
  if (!response.ok) process.exit(76);
  console.log(await response.text());
  process.exit(0);
}
if (command !== 'api' || !option('--path')?.startsWith('/api/')) process.exit(74);
const method = option('--method') ?? 'GET';
const key = option('--idempotency-key');
const typed = args.includes('--keyed-outcome');
if (typed && (method !== 'POST' || !key || option('--body-file') !== '-')) process.exit(75);
const target = new URL(option('--path'), process.env.DISPATCH_URL);
if (typed && target.searchParams.has('session') &&
    (target.searchParams.get('session') !== process.env.DISPATCH_SESSION_ID ||
     !process.env.DISPATCH_TOKEN || process.env.OWNER_PROXY_ACT_CREDENTIAL)) process.exit(77);
const response = await fetch(target, {
  method,
  headers: {
    'Fixture-Session': typed ? process.env.DISPATCH_SESSION_ID : process.env.OMP_SESSION_ID,
    ...(typed && { 'Fixture-Keyed-Outcome': '1' }),
    ...(process.env.DISPATCH_TOKEN && { Authorization: 'Bearer ' + process.env.DISPATCH_TOKEN }),
    ...(key && { 'Idempotency-Key': key }),
  },
  ...(method === 'POST' && { body: await Bun.stdin.text() }),
});
if (typed && response.status === 409 && response.headers.get('Idempotency-Key') === key) {
  const { code } = await response.json();
  if (code === 'KEY_COMMITTED' || code === 'KEY_IN_FLIGHT') {
    console.log(JSON.stringify({ status: code === 'KEY_COMMITTED' ? 'committed_no_receipt' : 'in_flight' }));
    process.exit(0);
  }
  process.exit(76);
}
if (typed && response.ok) {
  const status = response.headers.get('Idempotency-Replayed') === '?1' ? 'replayed' : 'created';
  console.log(JSON.stringify({ status, receipt: await response.json() }));
  process.exit(0);
}
if (typed && response.status === 403 && (await response.clone().json().catch(() => null))?.code === 'FORBIDDEN') {
  console.log(JSON.stringify({ status: 'refused', code: 'FORBIDDEN' }));
  process.exit(1);
}
if (!response.ok) {
  console.error('dispatch: status: ' + response.status);
  process.exit(1);
}
console.log(await response.text());
`,
      { mode: 0o700 }
    );
    await writeFile(
      configPath,
      `owner: {email: ${owner}, github: example-owner}
ledger: ${ledgerPath}
model: test-model
kinds: {approvals: decide, questions: decide, code_owner_reviews: off, deployments: off}
credentials: {dispatch: FIXTURE_OWNER}
${readback ? "report_to: dispatch://FIX-11\nreport_project: FIX" : ""}
`
    );
    const config = loadConfig(configPath);
    const start = newEntry({ type: "start", kind: "proxy", session, actor: `agent:${session}` });
    await ledger.append(act);
    const publication = await ledger.append(
      newEntry({
        type: "daily_review",
        kind: "proxy",
        session,
        actor: `agent:${session}`,
        state: "sent",
        document,
        at: publishedAt,
        entry_ids: [act.id],
        sections: { "review-block": act.id },
      })
    );
    const work = readback
      ? await ledger.append(
          newEntry({
            type: "review_comment",
            kind: act.kind,
            session: "feedback-capture",
            actor: `person:${owner}`,
            entry_id: act.id,
            review_id: publication.id,
            block: "review-block",
            answer_event_id: commentId,
            answered_at: correctedAt,
            answer: feedback.answer,
            link: feedback.link,
          })
        )
      : undefined;
    await ledger.append(work ? { ...feedback, comment_entry_id: work.id } : feedback);
    await ledger.append(start);
    await ledger.append(
      newEntry({
        type: "grant_status",
        kind: "proxy",
        session,
        actor: `agent:${session}`,
        start_id: start.id,
        config_at: config.changed_at,
        write_grants: { FIXTURE_OWNER: "fixture-grant" },
      })
    );
    const review = {
      async readComments() {
        return [
          {
            id: commentId,
            block: "review-block",
            by: owner,
            at: correctedAt,
            link: String(feedback.link),
            body: String(feedback.answer),
          },
        ];
      },
    };
    if (work) {
      const runWorker = (now: Date) => {
        const reopened = openLedger(ledgerPath);
        return processReviewComment({
          config,
          id: work.id,
          ledger: reopened,
          now,
          session: currentSession,
          delivery: dailyReviewRepairDelivery(config, review, reopened),
        });
      };
      async function scheduled(now: Date) {
        const records = await ledger.readDays();
        return scheduledDailyWork({ config, records, now }).some(
          (entry) => entry.entry_id === work?.id
        );
      }
      const firstWrites: Operation[] = operation === "repair" ? ["repair"] : ["repair", "notice"];
      expect(await runWorker(new Date())).toMatchObject({ state: "unknown" });
      expect(writes.map((write) => write.operation)).toEqual(firstWrites);
      expect(ownerNotices).toEqual([expect.stringContaining("write_unknown")]);
      const started = (await ledger.readDays()).find(
        (row) => row.type === "review_repair_attempt" && row.stage === "repair"
      );
      if (!started || !awaiting) throw new Error("The first repair did not reach the fixture");
      const expiresAt = new Date(Date.parse(started.at) + 86_400_000);
      const justBefore = new Date(expiresAt.getTime() - 1);

      process.env.OMP_SESSION_ID = currentSession = replacementSession;
      failRead = readback === "expires";
      expect(await scheduled(justBefore)).toBe(true);
      const beforeRetry = readbackReads;
      expect(await runWorker(justBefore)).toMatchObject({ state: "unknown" });
      expect(readbackReads).toBeGreaterThan(beforeRetry);
      expect(writes.map((write) => write.operation)).toEqual(firstWrites);
      expect(ownerNotices).toHaveLength(1);

      apply(awaiting);
      failRead = false;
      const stopAt = readback === "recovers" ? justBefore : expiresAt;
      const beforeStop = readbackReads;
      expect(await runWorker(stopAt)).toMatchObject({
        state: readback === "recovers" ? "confirmed" : "unknown",
      });
      if (readback === "expires") expect(readbackReads).toBe(beforeStop);
      expect(await scheduled(stopAt)).toBe(false);
      expect(await runWorker(new Date(expiresAt.getTime() + 1))).toEqual({ state: "settled" });
      expect(writes.map((write) => write.operation)).toEqual(
        readback === "recovers" ? ["repair", "notice"] : firstWrites
      );
      expect(ownerNotices).toHaveLength(1);
      const terminal = (await ledger.readDays()).filter(
        (row) => row.type === "review_comment_done" && row.comment_entry_id === work.id
      );
      expect(terminal).toMatchObject([
        { state: readback === "recovers" ? "confirmed" : "unknown", at: stopAt.toISOString() },
      ]);
      return;
    }
    const run = () => {
      const reopened = openLedger(ledgerPath);
      return repairDailyReviewAct(
        config,
        act,
        feedback,
        reopened,
        dailyReviewRepairDelivery(config, review, reopened)
      );
    };
    if (exhaustedBudget) {
      const realNow = Date.now;
      const nextWindow = realNow() + 5 * 60_000;
      Date.now = () => nextWindow;
      try {
        for (let post = 0; post < 3; post++) {
          expect(await claimReportPost({ destination: rootRef })).toMatchObject({ sent: true });
        }
      } finally {
        Date.now = realNow;
      }
      expect(await claimReportPost({ destination: rootRef })).toMatchObject({ sent: false });
    }
    const first = await run();
    if (unattested) {
      expect(writes).toEqual([]);
      expect(first.state).not.toBe("confirmed");
      return;
    }
    if (loss === "native refusal") {
      const replay = await run();
      expect(writes.map((write) => write.operation)).toEqual(
        operation === "repair" ? ["repair"] : ["repair", "notice"]
      );
      expect(first).toEqual({ state: "refused", reason: expect.stringContaining("FORBIDDEN") });
      expect(replay).toEqual(first);
      expect(notices).toEqual([]);
      expect(repairs).toHaveLength(operation === "repair" ? 0 : 1);
      return;
    }
    expect(first.state).toBe("unknown");
    expect(writes.map((write) => write.operation)).toEqual(
      operation === "repair" ? ["repair"] : ["repair", "notice"]
    );
    if (approval || artifact) {
      expect(writes.filter((write) => write.operation === operation)).toMatchObject([
        { path: approval ? answerPath : `${rootPath}/comments`, keyedOutcome: true },
      ]);
    }
    const journal = () =>
      ledger.readDays().then((rows) => rows.filter((row) => row.type === "review_repair_attempt"));
    expect(
      (await journal())
        .filter((row) => row.stage !== "committed" && row.stage !== "absence_verified")
        .map((row) => row.stage)
        .sort()
    ).toEqual(
      operation === "repair" ? ["repair", "sending"] : ["notice", "repair", "repaired", "sending"]
    );
    expect((await journal()).filter((row) => row.stage === "absence_verified")).toHaveLength(
      loss === "before apply" ? 1 : 0
    );
    failRead = invalid === "unreadable";
    changeProof = invalid === "mismatched";
    if (replacementWorker) process.env.OMP_SESSION_ID = currentSession = replacementSession;
    if (invalid === "different token") tokenId = "another-token";
    let result = await run();
    if (invalid) {
      expect(result.state).toBe("unknown");
      expect(writes.filter((write) => write.operation === operation)).toHaveLength(1);
      expect((await journal()).some((row) => row.stage === "done")).toBe(false);
      if (operation === "repair") expect(notices).toHaveLength(0);
      return;
    }
    if (loss === "committed before readback") {
      expect(writes.filter((write) => write.operation === operation)).toHaveLength(1);
      expect(result).toMatchObject({ state: "unknown", committedUnattributed: true });
      const [commit] = (await journal()).filter((row) => row.stage === "committed");
      expect(commit).toMatchObject({ attempt_id: committed?.key, session });
      const report = {
        type: "report",
        kind: "proxy",
        state: "committed_unattributed",
        failure_type: "dispatch_committed_unattributed",
        failure_item: target,
        failure_key: `owner-proxy:dispatch-committed-unattributed:review-repair:${committed?.key}`,
        write_operation: "review_repair",
      };
      const diagnostic = (await ledger.readDays()).filter(
        (row) => row.failure_type === report.failure_type
      );
      expect(diagnostic).toHaveLength(1);
      expect(diagnostic[0]).toMatchObject(report);
      const localReports = (await readFile(runReportPath(), "utf8"))
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line))
        .filter((row) => row.failure_type === report.failure_type);
      expect(localReports).toHaveLength(1);
      expect(localReports[0]).toMatchObject({
        ...report,
        at: diagnostic[0]?.at,
        failure_key: diagnostic[0]?.failure_key,
      });
      if (!transportReceipt) {
        process.env.XDG_STATE_HOME = configPath;
        try {
          expect(await run()).toMatchObject({
            state: "unknown",
            committedUnattributed: true,
            reason: expect.stringContaining("Could not record the repair diagnostic"),
          });
          expect(writes.filter((write) => write.operation === operation)).toHaveLength(1);
        } finally {
          process.env.XDG_STATE_HOME = dir;
        }
      }
      if (!committed) throw new Error("The original keyed request did not commit");
      apply(committed);
      changeProof = true;
      expect(await run()).toMatchObject({ state: "unknown", committedUnattributed: true });
      expect(writes.filter((write) => write.operation === operation)).toHaveLength(1);
      expect(
        (await ledger.readDays()).filter((row) => row.failure_key === report.failure_key)
      ).toHaveLength(1);
      const local = await readFile(runReportPath(), "utf8");
      expect(
        local
          .trim()
          .split("\n")
          .filter((line) => JSON.parse(line).failure_key === report.failure_key)
      ).toHaveLength(1);
      changeProof = false;
      result = await run();
    }
    if (loss === "in flight") {
      expect(result.state).toBe("unknown");
      expect(writes.filter((write) => write.operation === operation)).toHaveLength(1);
      expect(operation === "repair" ? repairs : notices).toHaveLength(0);
      if (!awaiting) throw new Error("The original request did not reach the server");
      apply(awaiting);
      awaiting = undefined;
      result = await run();
    }
    expect(result).toMatchObject({
      state: "confirmed",
      repair: {
        decision: approval ? `Request changes, ${reason}` : "green",
        link: `${server.url.origin}${rootPath}/events?ids=81`,
        source_event_id: 81,
      },
      notice: { id: noticeId, link: `${rootRef}/comment/${noticeId}` },
    });
    expect(await run()).toEqual(result);
    expect(repairs).toHaveLength(1);
    expect(notices).toHaveLength(1);
    const attribution = "Written by the owner's proxy, an agent that acts for the owner.";
    const body = repairs[0]?.text ?? "";
    expect(body.endsWith(`\n\n${attribution}`)).toBe(true);
    expect(body.split(attribution)).toHaveLength(2);
    const rows = await journal();
    for (const stage of ["repair", "notice"] as const) {
      const attempts = writes.filter((write) => write.operation === stage);
      const checkpoints = rows.filter((row) => row.stage === stage);
      expect(checkpoints).toHaveLength(1);
      const retries = stage === operation && loss === "before apply" ? 2 : 1;
      expect(attempts).toHaveLength(retries);
      for (const write of attempts) {
        expect(write.key).toBe(checkpoints[0]?.id);
        expect(write.actor).toBe(
          replacementWorker && operation === "repair" && stage === "notice"
            ? replacementSession
            : session
        );
        expect(write.body).toEqual(attempts[0]?.body);
      }
    }
    if (loss === "committed before readback")
      expect(writes.every((write) => write.keyedOutcome)).toBe(true);
    expect(rows.filter((row) => row.stage === "sending")).toHaveLength(1);
    expect(rows.filter((row) => row.stage === "repaired")).toHaveLength(1);
    expect(rows.filter((row) => row.stage === "done")).toHaveLength(1);
  } finally {
    for (const [name, value] of Object.entries(priorEnv)) {
      if (value === undefined) delete process.env[name];
      else process.env[name] = value;
    }
    server.stop(true);
    await rm(dir, { recursive: true, force: true });
  }
}

test.each([
  { operation: "repair", readback: "recovers" },
  { operation: "repair", readback: "expires" },
  { operation: "notice", readback: "expires" },
] as const)(
  "an incomplete $operation readback sends no retry and $readback",
  ({ operation, readback }) => exercise({ operation, loss: "before apply", readback }),
  30_000
);

const scenarios: Scenario[] = [
  { operation: "repair", loss: "before apply" },
  { operation: "repair", loss: "after apply" },
  { operation: "repair", loss: "in flight" },
  { operation: "notice", loss: "before apply" },
  { operation: "notice", loss: "after apply" },
  { operation: "notice", loss: "in flight" },
];

for (const scenario of scenarios) {
  const behavior =
    scenario.loss === "before apply"
      ? "resends its original key after verified absence"
      : `reads back the lost response ${scenario.loss} without a second POST`;
  test(`${scenario.operation} ${behavior}`, () => exercise(scenario), 30_000);
}

const invalidProofs: Scenario[] = [
  { operation: "repair", loss: "after apply", invalid: "unreadable" },
  { operation: "repair", loss: "after apply", invalid: "mismatched" },
  { operation: "repair", loss: "before apply", invalid: "different token" },
  { operation: "notice", loss: "after apply", invalid: "unreadable" },
  { operation: "notice", loss: "after apply", invalid: "mismatched" },
];

for (const scenario of invalidProofs) {
  test(
    `${scenario.operation} sends nothing again when proof is ${scenario.invalid}`,
    () => exercise(scenario),
    30_000
  );
}

for (const operation of ["repair", "notice"] as const) {
  test(
    `${operation} replays the bound checkpoint when a replacement worker takes over`,
    () => exercise({ operation, loss: "before apply", replacementWorker: true }),
    30_000
  );
}

test(
  "an owner grant without destination attestation sends no repair POST",
  () => exercise({ operation: "repair", loss: "before apply", unattested: true }),
  30_000
);

test(
  "the repair and asker notice send under an exhausted failure-notice budget",
  () => exercise({ operation: "repair", loss: "before apply", exhaustedBudget: true }),
  30_000
);

test(
  "approval repair uses the keyed v2 POST and reads the replacement document review",
  () =>
    exercise({
      operation: "repair",
      loss: "before apply",
      approval: true,
      replacementWorker: true,
    }),
  30_000
);

test(
  "an artifact-backed notice uses a keyed POST scoped to its ask and document",
  () => exercise({ operation: "notice", loss: "before apply", artifact: true }),
  30_000
);

test.each(["repair", "notice"] as const)(
  "a typed Dispatch refusal stays terminal for the %s across retries",
  (operation) => exercise({ operation, loss: "native refusal" }),
  30_000
);

test(
  "a typed commit stays readback-only until the exact answer event can be attributed",
  () => exercise({ operation: "repair", loss: "committed before readback" }),
  30_000
);

test("daily repair preserves an older learning replay's private failure report", async () => {
  const dir = await mkdtemp(join(tmpdir(), "owner-repair-private-report-"));
  const previousState = process.env.XDG_STATE_HOME;
  process.env.XDG_STATE_HOME = dir;
  try {
    const attempt = { ...original, stage: "repair" };
    const failureKey = `owner-proxy:dispatch-committed-unattributed:review-repair:${attempt.id}`;
    const olderReport = {
      type: "dispatch_committed_unattributed",
      at: correctedAt,
      failure_key: failureKey,
      failure_item: item,
      write_operation: "review_repair",
    };
    await appendRunReport(olderReport);

    const ledger = openLedger(join(dir, "ledger.md"));
    await reportUnattributedRepair(ledger, attempt);
    await reportUnattributedRepair(ledger, attempt);

    expect((await readFile(runReportPath(), "utf8")).trim()).toBe(JSON.stringify(olderReport));
    const reports = (await ledger.readDays()).filter((row) => row.failure_key === failureKey);
    expect(reports).toHaveLength(1);
    expect(reports[0]).toMatchObject({
      type: "report",
      kind: "proxy",
      state: "committed_unattributed",
      failure_type: "dispatch_committed_unattributed",
      failure_item: item,
      write_operation: "review_repair",
    });
  } finally {
    if (previousState === undefined) delete process.env.XDG_STATE_HOME;
    else process.env.XDG_STATE_HOME = previousState;
    await rm(dir, { recursive: true, force: true });
  }
});

test.each(["created", "replayed"] as const)(
  "a typed %s repair receipt leaves the checkpoint readback-only",
  (transportReceipt) =>
    exercise({ operation: "repair", loss: "committed before readback", transportReceipt }),
  30_000
);

test.each([
  { interrupted: "repair", applied: false },
  { interrupted: "repair", applied: true },
  { interrupted: "notice", applied: false },
  { interrupted: "notice", applied: true },
])(
  "GitHub $interrupted recovers only the exact comment after a lost response (applied=$applied)",
  async ({ interrupted, applied }) => {
    const dir = await mkdtemp(join(tmpdir(), "owner-repair-github-"));
    const configPath = join(dir, "config.yaml");
    const pull = "https://github.com/example-org/example-repo/pull/43";
    const pullPath = "/repos/example-org/example-repo/pulls/43";
    const commentsPath = "/repos/example-org/example-repo/issues/43/comments";
    const followUp = "Add a rollback step.";
    const head = "1".repeat(40);
    const review = {
      id: 145,
      state: "APPROVED",
      commit_id: head,
      submitted_at: answeredAt,
      user: { login: "example-owner" },
    };
    const act: ProxyEntry = {
      id: original.id,
      at: answeredAt,
      type: "confirmed",
      actor: `person:${owner}`,
      session: original.session,
      kind: "code_owner_reviews",
      item: pull,
      project: "FIX",
      mode: "decide",
      revision: head,
      receipt: { review },
    };
    const feedback: ProxyEntry = {
      ...correction,
      item: pull,
      kind: act.kind,
      revision: head,
      answer: followUp,
      owner_answer: { replacement: { kind: "pull_request", follow_up: followUp } },
    };
    const writes: string[] = [];
    const rows: {
      id: number;
      body: string;
      html_url: string;
      created_at: string;
      user: { login: string };
    }[] = [];
    let hideComment = false;
    let wrongLink = false;
    const delivery: ReviewRepairDelivery = {
      session,
      async readComments() {
        return [
          {
            id: commentId,
            block: "review-block",
            by: owner,
            at: correctedAt,
            link: String(feedback.link),
            body: followUp,
          },
        ];
      },
      async request({ source, path, body, authority }) {
        expect(source).toBe("github");
        if (path === pullPath)
          return {
            html_url: pull,
            merged: true,
            head: { sha: head },
            user: { login: "example-author" },
          };
        if (path === `${pullPath}/reviews/145`) return review;
        if (path === `${commentsPath}?per_page=100&sort=created&direction=desc`) {
          if (hideComment) throw new Error("GitHub comment read unavailable");
          return rows.map((row) =>
            wrongLink && row.id === (interrupted === "repair" ? 271 : 272)
              ? { ...row, html_url: `${pull}#issuecomment-999` }
              : row
          );
        }
        if (path !== commentsPath || !body) throw new Error(`Unexpected ${source} request ${path}`);
        expect(authority).toBe("session");
        const words = String(body.body);
        const stage = words.startsWith("@example-author ") ? "notice" : "repair";
        writes.push(stage);
        const id = stage === "repair" ? 271 : 272;
        if (stage !== interrupted || applied) {
          rows.push({
            id,
            html_url: `${pull}#issuecomment-${id}`,
            body: words,
            created_at: repairedAt,
            user: { login: "example-bot" },
          });
        }
        if (stage === interrupted) {
          hideComment = applied;
          throw new Error("GitHub comment response lost");
        }
        return rows.at(-1);
      },
    };
    try {
      const ledger = openLedger(join(dir, "ledger.md"));
      await writeFile(
        configPath,
        `owner: {email: ${owner}, github: example-owner}
ledger: ledger.md
model: test-model
kinds: {approvals: off, questions: off, code_owner_reviews: decide, deployments: off}
`
      );
      const config = loadConfig(configPath);
      await ledger.append(act);
      await ledger.append(feedback);
      await ledger.append(
        newEntry({
          type: "daily_review",
          kind: "proxy",
          session,
          actor: `agent:${session}`,
          state: "sent",
          document,
          at: publishedAt,
          entry_ids: [act.id],
          sections: { "review-block": act.id },
        })
      );
      const run = () => repairDailyReviewAct(config, act, feedback, ledger, delivery);
      expect(await run()).toMatchObject({ state: "unknown" });
      const firstWrites = interrupted === "repair" ? ["repair"] : ["repair", "notice"];
      expect(writes).toEqual(firstWrites);
      hideComment = false;
      wrongLink = true;
      expect(await run()).toMatchObject({ state: "unknown" });
      expect(writes).toEqual(firstWrites);
      wrongLink = false;
      if (applied) {
        const result = await run();
        expect(result).toMatchObject({
          state: "confirmed",
          repair: { id: "271", link: `${pull}#issuecomment-271` },
          notice: { id: "272", link: `${pull}#issuecomment-272` },
        });
        expect(await run()).toEqual(result);
        expect(writes).toEqual(["repair", "notice"]);
        expect(rows.map((row) => row.id)).toEqual([271, 272]);
      } else {
        expect(await run()).toMatchObject({ state: "unknown" });
        expect(writes).toEqual(firstWrites);
        expect(rows.map((row) => row.id)).toEqual(interrupted === "repair" ? [] : [271]);
      }
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  }
);
