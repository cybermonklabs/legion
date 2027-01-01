import { expect, test } from "bun:test";
import { mkdtemp, readFile, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { recordDailyFeedback } from "../../../skills/owner-proxy/scripts/lib/daily-feedback.ts";
import { readReviewComments } from "../../../skills/owner-proxy/scripts/lib/daily-review-comments.ts";
import type { ReviewRepairDelivery } from "../../../skills/owner-proxy/scripts/lib/daily-review-repair.ts";
import { processReviewComment } from "../../../skills/owner-proxy/scripts/lib/daily-review-worker.ts";
import { scheduledDailyWork } from "../../../skills/owner-proxy/scripts/lib/daily-schedule.ts";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { type Ledger, openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { runInPrivateJudgeWorker } from "./fixtures/private-judge-environment.ts";

const owner = "owner@example.test";
const asker = "asker@example.test";
const now = new Date("2026-12-13T06:00:00Z");
const publishedAt = "2026-12-11T03:01:00Z";
const expiresAt = "2026-12-12T03:00:00Z";
const commentedAt = "2026-12-13T05:02:00Z";
const repairedAt = "2026-12-13T06:00:01Z";
const revision = "2026-12-10T10:00:00Z";
const document = "dispatch://TEST-1/artifact/owner-proxy-review-md";
const reportID = "e55a4aea-c705-42d9-97bd-74790dd35ccb";
const reportLink = `dispatch://TEST-1/comment/${reportID}`;
const commentID = "0b510237-b217-4b1e-9ef9-d34800e30222";
const noticeID = "46c8a95c-b203-467a-9f63-04f52ab2f81b";
const askID = "9dda000e-592f-4a4b-b424-8311c70cf30c";
const askPath = `/api/v1/asks/${askID}`;
const item = `dispatch://TEST-2/ask/${askID}`;
const noticePath = "/api/v1/issues/TEST-2/comments";
const eventPath = "/api/v1/issues/TEST-2/events";
const answerEventID = 81;
const origin = "https://dispatch.example";
const worker = "correction-worker";
const replacement = "Choose green.";
const originalAnswer = {
  user: owner,
  at: "2026-12-10T10:10:00Z",
  text: "Choose blue.",
  selected: [],
  act: { session: "judge", token_id: "original-token" },
};

interface Fixture {
  ledger: Ledger;
  config: ProxyConfig;
  now: Date;
  session: string;
  append(fields: Record<string, unknown>): Promise<ProxyEntry>;
  act: ProxyEntry;
}

async function withLedger(run: (result: Fixture) => Promise<void>) {
  const dir = await mkdtemp(join(tmpdir(), "daily-late-corrections-"));
  try {
    await run(await fixture(join(dir, "ledger.md")));
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}

async function fixture(path: string): Promise<Fixture> {
  const ledger = openLedger(path);
  const config = {
    owner: { email: owner, github: "example-owner" },
    ledger: path,
    review_at: "23:00Z",
    kinds: { questions: "decide" },
    projects: {},
    shadow_minimum_answers: { questions: 0 },
  } as ProxyConfig;
  const append = (fields: Record<string, unknown>) =>
    ledger.append(
      newEntry({ at: publishedAt, session: "parent", actor: "agent:parent", ...fields })
    );
  const act = await append({
    at: "2026-12-10T10:11:00Z",
    type: "confirmed",
    kind: "questions",
    project: "TEST",
    mode: "decide",
    revision,
    item,
    judge_session: "judge",
    token_id: "original-token",
    source_event_id: 42,
    receipt: { answer: originalAnswer },
  });
  return { ledger, config, now, session: "parent", append, act };
}

function ownerComment(body: string) {
  return { id: commentID, body, author: { kind: "user", id: owner }, created_at: commentedAt };
}

function noReviewAsk(): never {
  throw new Error("An expired review or a report reply must not read any ask for feedback");
}

test.each([
  ["was marked unreviewed", "review_unreviewed"],
  ["already had an acknowledged comment", "review_comment"],
] as const)("reconciles a new owner comment after an expired section %s", (_name, earlierType) =>
  withLedger(async (f) => {
    const review = await f.append({
      type: "daily_review",
      kind: "proxy",
      state: "sent",
      document,
      ask_id: "review-ask",
      sections: { section: f.act.id },
      entry_ids: [f.act.id],
      expires_at: expiresAt,
    });
    const earlierReply = {
      ...ownerComment("The first decision looks fine."),
      id: "earlier-review-comment",
      created_at: "2026-12-11T04:00:00Z",
      anchor: { block_id: "section" },
    };
    const earlier = await f.append({
      type: earlierType,
      kind: "proxy",
      at: expiresAt,
      review_id: review.id,
      entry_id: f.act.id,
      ...(earlierType === "review_comment" && {
        answer_event_id: earlierReply.id,
        answer: earlierReply.body,
        block: "section",
        answered_at: earlierReply.created_at,
        link: `${document}/comment/${earlierReply.id}`,
      }),
    });
    if (earlierType === "review_comment") {
      await f.append({ type: "review_comment_done", kind: "proxy", comment_entry_id: earlier.id });
    }
    const valid = { ...ownerComment(replacement), anchor: { block_id: "section" } };
    const delivery = {
      readAsk: noReviewAsk,
      readComments: (source: string) =>
        readReviewComments(source, async (path) => {
          if (path === "/api/v1/issues/TEST-1/artifacts/owner-proxy-review-md")
            return { id: "review-artifact", created_at: publishedAt };
          if (path !== "/api/v1/artifacts/review-artifact/comments") throw new Error(path);
          return [
            { ...valid, id: "unrelated", anchor: { block_id: "other" } },
            { ...valid, id: "foreign", author: { kind: "user", id: "other@example.test" } },
            {
              ...valid,
              id: "delegated",
              author: { ...valid.author, act: { session: "delegate" } },
            },
            ...(earlierType === "review_comment" ? [earlierReply] : []),
            valid,
            valid,
          ];
        }),
    };
    await recordDailyFeedback({ ...f, delivery });
    await recordDailyFeedback({ ...f, delivery });
    const records = await f.ledger.readDays();
    const queued = records.filter((row) => row.type === "review_comment" && row.id !== earlier.id);
    expect(queued).toHaveLength(1);
    expect(queued).toMatchObject([
      { review_id: review.id, entry_id: f.act.id, answer_event_id: commentID, answer: replacement },
    ]);
    expect(records.filter((row) => row.id === earlier.id)).toEqual([earlier]);
    expect(scheduledDailyWork({ ...f, records })).toMatchObject([
      { reason: "review", entry_id: queued[0]?.id },
    ]);
  })
);

test("rejects review feedback when the source artifact has no publication time", () =>
  withLedger(async (f) => {
    await f.append({
      type: "daily_review",
      kind: "proxy",
      state: "sent",
      document,
      ask_id: "review-ask",
      sections: { section: f.act.id },
      entry_ids: [f.act.id],
      expires_at: expiresAt,
    });
    const candidate = { ...ownerComment(replacement), anchor: { block_id: "section" } };
    const delivery = {
      readAsk: noReviewAsk,
      readComments: (source: string) =>
        readReviewComments(source, async (path) => {
          if (path === "/api/v1/issues/TEST-1/artifacts/owner-proxy-review-md")
            return { id: "review-artifact" };
          if (path === "/api/v1/artifacts/review-artifact/comments") return [candidate];
          throw new Error(`Unexpected request ${path}`);
        }),
    };
    await expect(recordDailyFeedback({ ...f, delivery })).rejects.toThrow(/publication time/i);
    expect((await f.ledger.readDays()).filter((row) => row.type === "review_comment")).toEqual([]);
  }));

async function reportFixture(f: Fixture) {
  const decoy = await f.append({
    ...f.act,
    id: "01KAA000000000000000000003",
    at: "2026-12-10T10:12:00Z",
    source_event_id: 43,
    receipt: { answer: { ...originalAnswer, text: "Choose red." } },
  });
  const report = await f.append({
    type: "daily_report",
    kind: "proxy",
    state: "sent",
    link: reportLink,
    correction_entry_ids: [f.act.id],
  });
  const valid = {
    ...ownerComment(`Correct act ${f.act.id}:\n${replacement}`),
    reply_to: reportID,
    issue_key: "TEST-1",
  };
  const replies: Record<string, unknown>[] = [];
  const readComments = (source: string) =>
    readReviewComments(source, async (path) => {
      if (path !== `/api/v1/comments/${reportID}`) throw new Error(path);
      return {
        comment: {
          id: reportID,
          issue_key: "TEST-1",
          created_at: publishedAt,
          author: { kind: "session", id: "parent" },
          body: `- Confirmed act. Correction prefix: \`Correct act ${f.act.id}:\`.`,
        },
        replies,
      };
    });
  const ingest = () =>
    recordDailyFeedback({ ...f, delivery: { readAsk: noReviewAsk, readComments } });
  return { decoy, report, valid, replies, readComments, ingest };
}

test("only a direct owner reply naming an act in the exact report is queued", () =>
  withLedger(async (f) => {
    const { decoy, report, valid, replies, ingest } = await reportFixture(f);
    replies.push(
      { ...valid, id: "foreign", author: { kind: "user", id: "foreign@example.test" } },
      { ...valid, id: "delegated", author: { ...valid.author, act: { session: "delegate" } } },
      { ...valid, id: "another-thread", reply_to: "different-parent" },
      { ...valid, id: "deleted", deleted_at: commentedAt },
      { ...valid, id: "before-report", created_at: "2026-12-10T15:00:00Z" },
      { ...valid, id: "wrong-act", body: `Correct act ${decoy.id}:\n${replacement}` },
      { ...valid, id: "not-instruction", body: `Someone wrote: ${valid.body}` },
      valid,
      valid
    );
    await ingest();
    await ingest();
    const records = await f.ledger.readDays();
    const queued = records.filter((row) => row.type === "review_comment");
    expect(queued).toHaveLength(1);
    expect(queued).toMatchObject([
      { report_id: report.id, entry_id: f.act.id, answer_event_id: commentID, answer: replacement },
    ]);
  }));

test("a report-only correction repairs the exact confirmed answer and tells its asker", () =>
  withLedger(async (f) => {
    const { valid, replies, readComments, ingest } = await reportFixture(f);
    replies.push(valid);
    await ingest();
    const pending = (await f.ledger.readDays()).find((row) => row.type === "review_comment");
    expect(pending?.entry_id).toBe(f.act.id);
    if (!pending) throw new Error("No correction was scheduled");
    await f.append({
      type: "report",
      kind: "proxy",
      failure_key: `daily-review-repair:${pending.id}`,
    });
    const ask = {
      id: askID,
      issue_key: "TEST-2",
      kind: "question",
      state: "answered",
      edited_at: revision,
      author: { kind: "user", id: asker },
      answer: structuredClone(originalAnswer),
    };
    const operations: string[] = [];
    const notices: Record<string, unknown>[] = [];
    const delivery: ReviewRepairDelivery = {
      session: worker,
      readComments(source) {
        operations.push("revalidate comment");
        expect(source).toBe(reportLink);
        return readComments(source);
      },
      async request({ source, path, body, authority, key }) {
        expect(source).toBe("dispatch");
        if (!body && path === askPath) {
          operations.push("read answer");
          return { ask: structuredClone(ask) };
        }
        if (body && path === `${askPath}/answer`) {
          operations.push("replace answer");
          expect(authority).toBe("owner");
          expect(body).toMatchObject({
            expected_edited_at: revision,
            expected_answer_at: originalAnswer.at,
          });
          expect(body.text).toBe(
            `${replacement}\n\n<!-- owner-proxy-repair:${key} -->\n\nWritten by the owner's proxy, an agent that acts for the owner.`
          );
          const attempt = (await f.ledger.readDays()).find((row) => row.id === key);
          if (!attempt) throw new Error("Repair write was not recorded before it was sent");
          const { id, ...fields } = attempt;
          await f.append({
            ...fields,
            at: now.toISOString(),
            stage: "sending",
            attempt_id: id,
            judge_session: worker,
            token_id: "repair-token",
          });
          ask.answer = {
            ...ask.answer,
            at: repairedAt,
            text: String(body.text),
            act: { session: worker, token_id: "repair-token" },
          };
          return { ask: structuredClone(ask) };
        }
        if (!body && path === `${eventPath}?order=desc&limit=200`) {
          operations.push("find answer event");
          expect(ask.answer.at).toBe(repairedAt);
          return [
            {
              id: answerEventID,
              seq: 9,
              issue_key: "TEST-2",
              project: "TEST",
              type: "ask.answered",
              actor: { kind: "user", id: owner, proven: true, act: { ...ask.answer.act } },
              payload: { ...structuredClone(ask), previous_answer: originalAnswer },
            },
          ];
        }
        if (path === noticePath && !body) return structuredClone(notices);
        if (path === noticePath && body) {
          operations.push("notify asker");
          expect(authority).toBe("session");
          expect(body.ask_id).toBe(askID);
          expect(body.body).toContain(`dispatch://TEST-1/comment/${commentID}`);
          expect(body.mentions).toEqual([{ target: `person:${asker}` }]);
          notices.push({
            id: noticeID,
            created_at: repairedAt,
            ask_id: body.ask_id,
            body: body.body,
            author: { kind: "session", id: worker },
          });
          return notices[0];
        }
        throw new Error(`Unexpected request ${path}`);
      },
    };
    const runWorker = () =>
      processReviewComment({
        ...f,
        id: pending.id,
        session: worker,
        delivery,
        async interpret(_config, target, body) {
          expect(target.id).toBe(f.act.id);
          expect(body).toBe(replacement);
          return {
            classification: "decision",
            overturn: true,
            cost: 0,
            replacement: { kind: "question", text: replacement },
          };
        },
      });
    const priorOrigin = process.env.DISPATCH_PUBLIC_URL;
    process.env.DISPATCH_PUBLIC_URL = origin;
    try {
      expect(await runWorker()).toMatchObject({ state: "confirmed" });
      expect(await runWorker()).toEqual({ state: "settled" });
    } finally {
      if (priorOrigin === undefined) delete process.env.DISPATCH_PUBLIC_URL;
      else process.env.DISPATCH_PUBLIC_URL = priorOrigin;
    }
    expect(operations).toEqual([
      "revalidate comment",
      "revalidate comment",
      "read answer",
      "replace answer",
      "read answer",
      "find answer event",
      "notify asker",
    ]);
    const records = await f.ledger.readDays();
    expect(records.filter((row) => row.type === "owner_answer")).toMatchObject([
      {
        corrects: f.act.id,
        answer_event_id: commentID,
        feedback: "disagree",
        trigger: "correction",
        source: "daily_review",
      },
    ]);
    expect(records.filter((row) => row.type === "review_repaired")).toMatchObject([
      {
        entry_id: f.act.id,
        repair: {
          source_event_id: answerEventID,
          link: `${origin}${eventPath}?ids=${answerEventID}`,
        },
        notice: { id: noticeID },
      },
    ]);
    expect(scheduledDailyWork({ ...f, records })).toEqual([]);
  }));

test("a report reply changed to name another act after queuing cannot authorize a repair", () =>
  withLedger(async (f) => {
    const { decoy, valid, replies, readComments, ingest } = await reportFixture(f);
    replies.push(valid);
    await ingest();
    const pending = (await f.ledger.readDays()).find((row) => row.type === "review_comment");
    expect(pending?.entry_id).toBe(f.act.id);
    if (!pending) throw new Error("No correction was scheduled");
    await f.append({
      type: "report",
      kind: "proxy",
      failure_key: `daily-review-repair:${pending.id}`,
    });
    replies[0] = { ...valid, body: `Correct act ${decoy.id}:\n${replacement}` };
    const result = await processReviewComment({
      ...f,
      id: pending.id,
      session: worker,
      delivery: {
        session: worker,
        readComments,
        async request() {
          throw new Error("A changed correction must not reach the act source");
        },
      },
      async interpret() {
        throw new Error("A changed correction must not be interpreted");
      },
    });
    expect(result).toMatchObject({ state: "refused" });
    expect((await f.ledger.readDays()).filter((row) => row.trigger === "correction")).toEqual([]);
  }));

async function queuedReview(f: Fixture, act = f.act) {
  const review = await f.append({
    type: "daily_review",
    kind: "proxy",
    state: "sent",
    document,
    sections: { section: act.id },
    entry_ids: [act.id],
  });
  const comment = {
    id: commentID,
    by: owner,
    block: "section",
    at: commentedAt,
    link: `${document}/comment/${commentID}`,
    body: replacement,
  };
  const work = await f.append({
    type: "review_comment",
    kind: act.kind,
    review_id: review.id,
    entry_id: act.id,
    answer_event_id: comment.id,
    answered_at: comment.at,
    block: comment.block,
    answer: comment.body,
    link: comment.link,
  });
  return { work, comment };
}

test.each(["decision", "observation"] as const)(
  "a late review %s follows a ledger row committed during interpretation",
  (classification) =>
    withLedger(async (f) => {
      const { work, comment } = await queuedReview(f);
      const competingAt = new Date(f.now.getTime() + 1).toISOString();
      const began = Date.now();
      const result = await processReviewComment({
        ...f,
        id: work.id,
        session: worker,
        delivery: {
          session: worker,
          async readComments() {
            return [comment];
          },
          async request() {
            return { key: "TEST-2", resolved_repo: "example/issuing-repo" };
          },
        },
        async interpret() {
          await f.append({
            type: "review_comment_done",
            kind: f.act.kind,
            item: f.act.item,
            revision: f.act.revision,
            mode: f.act.mode,
            at: competingAt,
            session: "other-worker",
            comment_entry_id: "other-work",
            state: "final",
          });
          return { classification, overturn: false, cost: 0 };
        },
      });
      const finished = Date.now();
      expect(result).toEqual({ state: "labelled" });
      const rows = await f.ledger.readDays();
      const labels = rows.filter(
        (row) => row.item === f.act.item && row.comment_entry_id !== undefined
      );
      expect(labels).toMatchObject([
        { session: "other-worker", at: competingAt },
        {
          session: worker,
          type: classification === "decision" ? "owner_answer" : "review_comment_done",
          answered_at: comment.at,
        },
      ]);
      for (const recorded of rows.filter((row) => row.comment_entry_id === work.id)) {
        expect(Date.parse(recorded.at)).toBeGreaterThanOrEqual(began);
        expect(Date.parse(recorded.at)).toBeLessThanOrEqual(finished);
      }
    })
);

test("a failed correction worker keeps its default failure report private", async () => {
  const dir = await mkdtemp(join(memoryRoot(), "correction-failure-"));
  try {
    await writeFile(join(dir, "outbound"), "");
    for (const executable of ["cat", "flock"]) {
      const path = Bun.which(executable);
      if (!path) throw new Error(`Missing ${executable} for the isolated correction worker`);
      await symlink(path, join(dir, executable));
    }
    const dispatch = `#!/bin/sh
{ printf 'dispatch %s\\n' "$*"; cat; printf '\\n'; } >> "$XDG_STATE_HOME/outbound"
printf '%s\\n' '{"id":"unexpected-inbox-ask"}'
`;
    const envoy = `#!/bin/sh
printf 'envoy %s\\n' "$*" >> "$XDG_STATE_HOME/outbound"
`;
    await writeFile(join(dir, "dispatch"), dispatch, { mode: 0o700 });
    await writeFile(join(dir, "envoy"), envoy, { mode: 0o700 });
    const ledgerPath = join(dir, "ledger.md");
    const f = await fixture(ledgerPath);
    f.config.ledger = "dispatch://PRIVATE-9/artifact/proxy-ledger-md";
    const { work } = await queuedReview(f);
    const ledgerModule = new URL(
      "../../../skills/owner-proxy/scripts/lib/ledger.ts",
      import.meta.url
    ).pathname;
    const workerModule = new URL(
      "../../../skills/owner-proxy/scripts/lib/daily-review-worker.ts",
      import.meta.url
    ).pathname;
    const { result, sources } = await runInPrivateJudgeWorker<{
      result: unknown;
      sources: string[];
    }>(
      `import { openLedger } from ${JSON.stringify(ledgerModule)};
import { processReviewComment } from ${JSON.stringify(workerModule)};

const { ledgerPath, config, now, id, session } = workerData;
const sources = [];
const result = await processReviewComment({
  ledger: openLedger(ledgerPath),
  config,
  now,
  id,
  session,
  delivery: {
    session,
    async readComments(source) {
      sources.push(source);
      return [];
    },
    async request() {
      throw new Error("An unverified owner comment cannot authorize a repair");
    },
  },
});
parentPort.postMessage({ result, sources });`,
      { PATH: dir, TMPDIR: dir, OMP_SESSION_ID: worker, XDG_STATE_HOME: dir },
      { ledgerPath, config: f.config, now: f.now, id: work.id, session: worker }
    );
    expect(sources).toEqual([document]);
    expect(result).toMatchObject({ state: "refused" });
    expect(await readFile(join(dir, "outbound"), "utf8")).toBe("");
    const file = join(dir, "legion", "owner-proxy", "reports.jsonl");
    const key = `daily-review-repair:${work.id}`;
    const records = (await readFile(file, "utf8"))
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    expect(records).toEqual([
      expect.objectContaining({
        type: "report",
        owner: "example-owner",
        failure: expect.objectContaining({ key, type: "source_unreadable", session: worker }),
      }),
    ]);
    expect((await f.ledger.readDays()).find((row) => row.failure_key === key)).toMatchObject({
      type: "report",
      delivery_route: "local",
    });
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

const projectAsk = `dispatch://TEST/artifact/project-guide-md/ask/${askID}`;
const pull = "https://github.com/Example/Native/pull/45";
const issueMeta = "/api/v1/issues/TEST-2";
const projectMeta = "/api/v1/projects";

test.each([
  { name: "native GitHub repository", item: pull, paths: [], repository: "example/native" },
  {
    name: "issue repository",
    item,
    resolved: "Example/Issue-Repo",
    paths: [issueMeta],
    repository: "example/issue-repo",
  },
  {
    name: "project default for an issue with no binding",
    item,
    resolved: null,
    paths: [issueMeta, projectMeta],
    repository: "example/project-default",
  },
  {
    name: "project default for a project document",
    item: projectAsk,
    paths: [projectMeta],
    repository: "example/project-default",
  },
  { name: "unreadable issue binding", item, paths: [issueMeta] },
  { name: "malformed issue binding", item, resolved: 17, paths: [issueMeta] },
])("records the correction learning scope for $name", ({ item, paths, repository, ...input }) =>
  withLedger(async (f) => {
    const act = await f.append({
      ...f.act,
      id: undefined,
      item,
      ...(item === pull && { kind: "code_owner_reviews", revision: "a".repeat(40) }),
    });
    const { work, comment } = await queuedReview(f, act);
    const reads: string[] = [];
    const result = await processReviewComment({
      ...f,
      id: work.id,
      session: worker,
      delivery: {
        session: worker,
        async readComments(source) {
          expect(source).toBe(document);
          return [comment];
        },
        async request({ source, path, body }) {
          expect(source).toBe("dispatch");
          expect(body).toBeUndefined();
          reads.push(path);
          if (path === issueMeta && "resolved" in input) {
            return { key: "TEST-2", resolved_repo: input.resolved };
          }
          if (path === projectMeta)
            return [{ key: "TEST", default_repo: "Example/Project-Default" }];
          throw new Error(`Metadata unavailable at ${path}`);
        },
      },
      async interpret() {
        return { classification: "decision", overturn: false, cost: 0 };
      },
    });
    expect(result).toEqual({ state: "labelled" });
    const label = (await f.ledger.readDays()).find(
      (row) => row.type === "owner_answer" && row.comment_entry_id === work.id
    );
    expect(label).toMatchObject({ type: "owner_answer", corrects: act.id, feedback: "lesson" });
    expect(label?.owner_answer).toEqual(repository ? { repository } : undefined);
    expect(reads).toEqual([...paths]);
  })
);
