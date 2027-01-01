import { expect, test } from "bun:test";
import { mkdtemp } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { recordDailyFeedback } from "../../../skills/owner-proxy/scripts/lib/daily-feedback.ts";
import { renderDailyReport } from "../../../skills/owner-proxy/scripts/lib/daily-report.ts";
import type { ReviewRepairRequest } from "../../../skills/owner-proxy/scripts/lib/daily-review-repair.ts";
import { processReviewComment } from "../../../skills/owner-proxy/scripts/lib/daily-review-worker.ts";
import "../../../skills/owner-proxy/scripts/lib/daily-schedule.ts";
import { scheduledDailyWork } from "../../../skills/owner-proxy/scripts/lib/daily-schedule.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const owner = "owner@example.test";
const document = "dispatch://TEST-7/artifact/owner-proxy-review";
const now = new Date("2026-11-06T06:00:00Z");

async function fixture() {
  const ledger = openLedger(
    join(await mkdtemp(join(tmpdir(), "review-feedback-test-")), "ledger.md")
  );
  const config = { owner: { email: owner, github: "example-owner" } } as ProxyConfig;
  const common = { session: "parent", actor: "agent:parent", at: "2026-11-05T04:00:00Z" };
  const append = (fields: Record<string, unknown>) =>
    ledger.append(newEntry({ ...common, ...fields }));
  const item = {
    kind: "questions",
    project: "TEST",
    mode: "decide",
    revision: null,
    item: "dispatch://TEST-7/ask/changed",
  };
  return { ledger, config, item, append };
}

test("native feedback attaches to the confirmed previous answer, skipping a later answer on a reopened ask", async () => {
  const f = await fixture();
  const act = await f.append({
    ...f.item,
    type: "confirmed",
    judge_session: "judge-a",
    token_id: "token-a",
  });
  const previous = {
    selected: ["Retain"],
    text: null,
    act: { session: "judge-a", token_id: "token-a", session_proven: true },
  };
  const answer = { user: owner, selected: ["Replace"], at: "2026-11-06T04:10:00Z", text: null };
  await f.append({ ...f.item, type: "owner_answer", event_id: 100, owner_answer: answer });
  await f.append({
    ...f.item,
    type: "owner_answer",
    event_id: 101,
    owner_answer: answer,
    previous_answer: { ...previous, act: { session: "judge-b", session_proven: true } },
  });
  await f.append({
    ...f.item,
    type: "owner_answer",
    event_id: 102,
    owner_answer: answer,
    previous_answer: previous,
  });
  const delivery = {
    async readComments() {
      throw new Error("This fixture has no review");
    },
    async readAsk() {
      return undefined;
    },
  };
  const args = { ...f, now, session: "parent", delivery };
  await recordDailyFeedback(args);
  await recordDailyFeedback(args);
  const corrections = (await f.ledger.readDays()).filter((entry) => entry.trigger === "correction");
  expect(corrections.map(({ answer_event_id, corrects }) => [answer_event_id, corrects])).toEqual([
    ["102", act.id],
  ]);
});

test.each(["sent", "document_sent"] as const)(
  "only an owner comment on a review block withdraws the bound shadow verdict (%s)",
  async (state) => {
    const f = await fixture();
    const verdict = await f.append({ ...f.item, mode: "shadow", type: "verdict", verdict: "act" });
    const unreviewed = await f.append({
      ...f.item,
      item: "dispatch://TEST-7/ask/quiet",
      mode: "shadow",
      type: "verdict",
      verdict: "act",
    });
    const review = await f.append({
      type: "daily_review",
      kind: "proxy",
      state,
      document,
      ask_id: state === "sent" ? "review-ask" : undefined,
      sections: { block: verdict.id, quiet: unreviewed.id },
      entry_ids: [verdict.id, unreviewed.id],
      expires_at: "2026-11-06T03:00:00Z",
    });
    const comment = {
      id: "review-comment",
      block: "block",
      by: owner,
      at: "2026-11-05T05:00:00Z",
      link: `${document}/comment/review-comment`,
      body: "That decision misses the test requirement.",
    };
    const delivery = {
      async readComments() {
        return [
          { ...comment, id: "foreign", by: "another@example.test" },
          { ...comment, id: "delegated", token: "agent-token" },
          { ...comment, id: "outside", block: "unrelated" },
          comment,
        ];
      },
      async readAsk() {
        throw new Error("The review window already closed");
      },
    };
    let interpreted = 0;
    let reads = 0;
    const args = {
      ...f,
      now,
      session: "parent",
      delivery,
    };
    await recordDailyFeedback(args);
    expect(interpreted).toBe(0);
    const queued = (await f.ledger.readDays()).filter((row) => row.type === "review_comment");
    expect(queued).toHaveLength(1);
    const [pending] = queued;
    if (!pending) throw new Error("The wake did not queue the owner comment");
    expect(
      scheduledDailyWork({
        config: { review_at: "23:00Z", report_to: "dispatch://TEST-7" },
        records: await f.ledger.readDays(),
        now,
      })
    ).toMatchObject([{ reason: "review", entry_id: pending.id }]);
    const repairDelivery = {
      ...delivery,
      session: "comment-worker",
      async request() {
        throw new Error("A shadow withdrawal must not write at the source");
      },
    };
    await processReviewComment({
      ...args,
      id: pending.id,
      session: "comment-worker",
      delivery: repairDelivery,
      async interpret() {
        interpreted++;
        return { classification: "decision", overturn: true, cost: 0.01 };
      },
    });
    reads = 0;
    await recordDailyFeedback({
      ...args,
      delivery: {
        ...delivery,
        async readComments() {
          reads++;
          return [];
        },
      },
    });
    expect(reads).toBe(1);
    const history = await f.ledger.readDays();
    expect(history.filter((row) => row.type === "review_comment")).toHaveLength(1);
    expect(interpreted).toBe(1);
    expect(history.find((entry) => entry.trigger === "correction")).toMatchObject({
      classification: "decision",
      feedback: "disagree",
      actor: `person:${owner}`,
      corrects: verdict.id,
      answer_event_id: comment.id,
      source: "daily_review",
    });
    expect(
      history.filter((entry) => entry.type === "review_withdrawn").map((entry) => entry.entry_id)
    ).toEqual([verdict.id]);
    expect(history.filter((entry) => entry.type === "review_unreviewed")).toMatchObject([
      { review_id: review.id, entry_id: unreviewed.id },
    ]);
  }
);

test.each([
  {
    description: "a fact question",
    body: "How many checks passed on this run?",
    classification: "observation",
  },
  {
    description: "an open thought",
    body: "Perhaps we could use the existing queue. I am still thinking about it.",
    classification: "observation",
  },
  {
    description: "a decision that keeps the original act",
    body: "Keep this answer. For later runs, require both checks before using the queue.",
    classification: "decision",
  },
] as const)("right owner decision status for $description", async (example) => {
  const f = await fixture();
  const verdict = await f.append({
    ...f.item,
    item: "dispatch://TEST-7/ask/d5f70609-69d0-44c8-a5b0-3fe0e1410cd8",
    mode: "shadow",
    type: "verdict",
    verdict: "act",
  });
  const review = await f.append({
    type: "daily_review",
    kind: "proxy",
    state: "sent",
    document,
    sections: { block: verdict.id },
    entry_ids: [verdict.id],
    expires_at: "2026-11-06T03:00:00Z",
  });
  const comment = {
    id: "f9864db0-a1e8-4387-80cf-dfadb198e89d",
    block: "block",
    by: owner,
    at: "2026-11-05T05:00:00Z",
    link: `${document}/comment/f9864db0-a1e8-4387-80cf-dfadb198e89d`,
    body: example.body,
  };
  const delivery = {
    async readComments(source: string) {
      expect(source).toBe(document);
      return [comment];
    },
    async readAsk() {
      throw new Error("The review window already closed");
    },
  };
  await recordDailyFeedback({ ...f, now, session: "parent", delivery });
  const [queued] = (await f.ledger.readDays()).filter((row) => row.type === "review_comment");
  if (!queued) throw new Error("Expected the authenticated review comment to be queued");
  const requests: ReviewRepairRequest[] = [];
  const args = {
    ...f,
    now,
    id: queued.id,
    session: "review-worker",
    delivery: {
      ...delivery,
      session: "review-worker",
      async request(request: ReviewRepairRequest) {
        requests.push(request);
        if (request.method === "POST" || request.method === "PUT")
          throw new Error("This comment leaves the original verdict in place");
        return { key: "TEST-7", resolved_repo: "Example/Queue" };
      },
    },
    async interpret() {
      return { classification: example.classification, overturn: false, cost: 0.02 } as const;
    },
  };
  const workStarted = new Date();
  expect(await processReviewComment(args)).toEqual({ state: "labelled" });
  expect(await processReviewComment(args)).toEqual({ state: "settled" });
  const workFinished = new Date(Date.now() + 1);
  const history = await f.ledger.readDays();
  expect(history.filter((row) => row.type === "review_unreviewed")).toEqual([]);
  expect(history.filter((row) => row.type === "review_withdrawn")).toEqual([]);
  const decision = example.classification === "decision";
  expect(requests.map(({ path }) => path)).toEqual(decision ? ["/api/v1/issues/TEST-7"] : []);
  const answers = history.filter((row) => row.type === "owner_answer");
  expect(answers).toHaveLength(decision ? 1 : 0);
  const labels = history.filter(
    (row) => row.comment_entry_id === queued.id && row.classification !== undefined
  );
  expect(labels).toHaveLength(1);
  expect(labels).toMatchObject([
    {
      type: decision ? "owner_answer" : "review_comment_done",
      classification: example.classification,
      actor: `person:${owner}`,
      item: verdict.item,
      project: verdict.project,
      revision: verdict.revision,
      entry_id: verdict.id,
      review_id: review.id,
      source: "daily_review",
      answer_event_id: comment.id,
      answered_at: comment.at,
      answer: comment.body,
      link: comment.link,
      cost: 0.02,
    },
  ]);
  if (decision) {
    expect(answers[0]).toMatchObject({
      corrects: verdict.id,
      trigger: "correction",
      feedback: "lesson",
      owner_answer: { repository: "example/queue" },
    });
  } else {
    expect(labels[0]?.corrects).toBeUndefined();
    expect(labels[0]?.trigger).toBeUndefined();
    expect(labels[0]?.owner_answer).toBeUndefined();
  }
  const report = await renderDailyReport({
    records: history,
    config: f.config,
    from: workStarted,
    to: workFinished,
    reviewWritten: true,
  });
  expect(report.body).toContain("Model cost: $0.0200.");
});

test("an explicit question selection is an overturning decision without a model", async () => {
  const interpreter = import.meta.resolve(
    "../../../skills/owner-proxy/scripts/lib/daily-review-correction.ts"
  );
  const child = Bun.spawn({
    cmd: [
      process.execPath,
      "--eval",
      `import { interpretReviewCorrection } from ${JSON.stringify(interpreter)};
       const result = await interpretReviewCorrection({}, {kind: "questions"}, "Select: green");
       console.log(JSON.stringify(result));`,
    ],
    env: { ...process.env, OWNER_PROXY_OMP: "/explicit-selection-test-has-no-model/omp" },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [exit, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  if (exit !== 0) throw new Error(stderr);
  expect(JSON.parse(stdout)).toEqual({
    classification: "decision",
    overturn: true,
    replacement: { kind: "question" },
    cost: 0,
  });
});
