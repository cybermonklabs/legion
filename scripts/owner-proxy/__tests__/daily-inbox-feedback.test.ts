import { expect, test } from "bun:test";
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { dailyFeedbackCounts } from "../../../skills/owner-proxy/scripts/lib/daily-inbox-feedback.ts";
import { renderDailyReport } from "../../../skills/owner-proxy/scripts/lib/daily-report.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";

const answeredAt = "2026-11-05T10:15:00Z";
const agreedAt = "2026-11-05T11:15:00Z";
const from = new Date("2026-11-05T03:00:00Z");
const to = new Date("2026-11-06T03:00:00Z");
const nextCutoff = new Date("2026-11-07T03:00:00Z");
const live = "01930000-0000-7000-8000-000000000021";
const offProject = "01930000-0000-7000-8000-000000000022";
const offKind = "01930000-0000-7000-8000-000000000023";
const directory = mkdtempSync(join(tmpdir(), "inbox-feedback-test-"));
const configPath = join(directory, "proxy.yaml");
writeFileSync(
  configPath,
  `owner: {email: owner@example.test, github: example-owner}
ledger: ${join(directory, "ledger.md")}
report_to: file:owner-notices.jsonl
model: example-model
kinds: {questions: shadow, approvals: off, code_owner_reviews: off, deployments: off}
projects:
  QUIET:
    kinds: {questions: off}
credentials: {dispatch: TEST_READ}
`
);
const config = loadConfig(configPath);

function act(
  id: string,
  project: string,
  kind: string,
  judge: string,
  eventId: number,
  tokenId = `token-${judge}`
) {
  return newEntry({
    type: "confirmed",
    kind,
    project,
    mode: "decide",
    revision: null,
    item: `dispatch://${project}-1/ask/${id}`,
    at: answeredAt,
    actor: "agent:recovery-worker",
    session: "recovery-worker",
    judge_session: judge,
    token_id: tokenId,
    source_event_id: eventId,
    source_id: String(eventId),
    source_id_kind: "event",
  });
}

const records = [
  act(live, "LIVE", "questions", "judge-live", 743),
  act(live, "LIVE", "questions", "judge-second", 746, "other-token"),
  act(offProject, "QUIET", "questions", "judge-quiet", 800),
  act(offKind, "LIVE", "approvals", "judge-off-kind", 801),
];

test("daily counts read the recorded live ask without opening the off kind or project", async () => {
  const paths: string[] = [];
  const historyReads: (string | null)[][] = [];
  const answers = [
    {
      event: 743,
      time: answeredAt,
      act: { session: "judge-live", token_id: "token-judge-live", session_proven: true },
    },
    {
      event: 744,
      time: "2026-11-05T10:16:00Z",
      act: { session: "judge-live", token_id: "other-token", session_proven: true },
    },
    {
      event: 745,
      time: "2026-11-05T10:17:00Z",
      act: { session: "judge-live", session_proven: true },
    },
    {
      event: 747,
      time: "2026-11-05T10:18:00Z",
      act: { session: "judge-live", token_id: "token-judge-live", session_proven: true },
    },
  ].map(({ event, time, act }) => ({
    kind: "answer",
    event_id: event,
    ask_id: live,
    ask_kind: "decision",
    ref: `/issues/LIVE-1/asks/${live}`,
    at: time,
    owner: { issue: { key: "LIVE-1" } },
    answer: { user: config.owner.email, selected: [], text: "The recorded answer", at: time, act },
  }));
  const result = await dailyFeedbackCounts(config, records, from, to, async (_config, path) => {
    const url = new URL(path, "https://dispatch.example.test");
    if (url.pathname === "/api/v2/me/answers") {
      const { searchParams } = url;
      const session = searchParams.get("session");
      const tokenId = searchParams.get("token_id");
      const offset = searchParams.get("offset");
      historyReads.push([session, tokenId, searchParams.get("limit"), offset]);
      if (session === "judge-live" && tokenId === "token-judge-live") {
        if (offset === "0") return { offset: 0, total: 2, limit: 200, items: [answers[3]] };
        if (offset === "1") return { offset: 1, total: 2, limit: 200, items: [answers[0]] };
      }
      if (session === "judge-second" && tokenId === "other-token" && offset === "0") {
        return { offset: 0, total: 0, limit: 200, items: [] };
      }
      throw new Error(`Unqualified proxy answer history: ${path}`);
    }
    paths.push(url.pathname);
    if (url.pathname === `/api/v2/asks/${live}/my-answers`) {
      return { offset: 0, total: answers.length, limit: 200, items: answers };
    }
    if (url.pathname === "/api/v1/me/agreements" && url.searchParams.get("ask") === live) {
      return {
        offset: 0,
        total: 4,
        limit: 200,
        rows: [743, 744, 745, 747].map((event) => ({
          ask_id: live,
          answer_event_id: event,
          agreed_at: agreedAt,
        })),
      };
    }
    if (url.pathname === "/api/v1/issues/LIVE-1/events") {
      expect(url.searchParams.get("ids")).toBe("744,745,747");
      return answers.slice(1).map(({ event_id, answer }) => ({
        id: event_id,
        type: "ask.answered",
        actor: { id: answer.user, kind: "user", proven: true, act: answer.act },
        payload: { id: live, answer },
      }));
    }
    throw new Error(`Read outside the one live ask: ${path}`);
  });
  expect(historyReads).toEqual([
    ["judge-live", "token-judge-live", "200", "0"],
    ["judge-live", "token-judge-live", "200", "1"],
    ["judge-second", "other-token", "200", "0"],
  ]);
  expect(paths.sort()).toEqual([
    "/api/v1/issues/LIVE-1/events",
    "/api/v1/me/agreements",
    `/api/v2/asks/${live}/my-answers`,
  ]);
  expect(result).toEqual({ agreements: 1, disagreements: 0, feedbackEventIds: [743] });
});

test("a deployed server without filtered history does not trigger an unfiltered read", async () => {
  const paths: string[] = [];
  const expected =
    "/api/v2/me/answers?session=judge-live&token_id=token-judge-live&limit=200&offset=0";
  const counts = await dailyFeedbackCounts(config, records, from, to, async (_config, path) => {
    paths.push(path);
    if (path === expected) throw new Error("404 filtered answer history unavailable");
    throw new Error(`Unexpected fallback: ${path}`);
  });
  expect(counts).toEqual({
    agreements: 0,
    disagreements: 0,
    unreadableAskIds: [live],
    readableAskCount: 0,
    feedbackRetryFrom: { [live]: from.toISOString() },
  });
  expect(paths).toEqual([expected]);
});

test("clears saved Inbox retries for disabled kinds and projects without reading Dispatch", async () => {
  const paths: string[] = [];
  const counts = await dailyFeedbackCounts(
    config,
    records.slice(2),
    to,
    nextCutoff,
    async (_config, path) => {
      paths.push(path);
      throw new Error(`Read feedback for a disabled scope: ${path}`);
    },
    [],
    { [offProject]: from.toISOString(), [offKind]: from.toISOString() }
  );
  expect(counts).toEqual({ agreements: 0, disagreements: 0 });
  expect(paths).toEqual([]);
});

function readAgreement(askId: string, eventId: number, judge: string, time: string, path: string) {
  const url = new URL(path, "https://dispatch.example.test");
  const page = { offset: 0, total: 1, limit: 200 };
  const filtered = `/api/v2/me/answers?session=${judge}&token_id=token-${judge}&limit=200&offset=0`;
  if (path === filtered || url.pathname === `/api/v2/asks/${askId}/my-answers`) {
    return {
      ...page,
      items: [
        {
          kind: "answer",
          event_id: eventId,
          ask_id: askId,
          ask_kind: "decision",
          ref: `/issues/LIVE-1/asks/${askId}`,
          at: answeredAt,
          owner: { issue: { key: "LIVE-1" } },
          answer: {
            user: config.owner.email,
            at: answeredAt,
            text: null,
            selected: ["Continue"],
            act: { session: judge, token_id: `token-${judge}`, session_proven: true },
          },
        },
      ],
    };
  }
  if (url.pathname === "/api/v2/me/answers") return { ...page, total: 0, items: [] };
  if (url.pathname === "/api/v1/me/agreements" && url.searchParams.get("ask") === askId) {
    return { ...page, rows: [{ ask_id: askId, answer_event_id: eventId, agreed_at: time }] };
  }
  throw new Error(`Unexpected feedback read: ${path}`);
}

test("an unreadable Inbox agreement is recovered after the next cutoff", async () => {
  const scoped = records.slice(0, 1);
  const failed = await dailyFeedbackCounts(config, scoped, from, to, async (_config, path) => {
    if (
      path === "/api/v2/me/answers?session=judge-live&token_id=token-judge-live&limit=200&offset=0"
    ) {
      throw new Error("404 filtered answer history unavailable");
    }
    return readAgreement(live, 743, "judge-live", agreedAt, path);
  });
  expect(failed.feedbackRetryFrom).toEqual({ [live]: "2026-11-05T03:00:00.000Z" });

  const firstReport = await renderDailyReport({
    records: [],
    config,
    from,
    to,
    feedbackCounts: failed,
    reviewWritten: false,
  });
  expect(firstReport.body).toContain("Inbox feedback counts were unavailable.");
  expect(firstReport.body).toContain(`Inbox feedback could not be read for 1 ask (${live}).`);
  expect(firstReport.body).not.toContain("0 agreements");

  const sibling = "01930000-0000-7000-8000-000000000026";
  const withSibling = [...scoped, act(sibling, "LIVE", "questions", "judge-sibling", 883)];
  const read = async (_config: typeof config, path: string) =>
    path.includes("session=judge-sibling") || path.includes(sibling)
      ? readAgreement(sibling, 883, "judge-sibling", agreedAt, path)
      : readAgreement(live, 743, "judge-live", agreedAt, path);
  const sameDay = await dailyFeedbackCounts(config, withSibling, from, to, read);
  expect(sameDay).toEqual({ agreements: 2, disagreements: 0, feedbackEventIds: [743, 883] });

  const recovered = await dailyFeedbackCounts(
    config,
    withSibling,
    to,
    nextCutoff,
    read,
    [],
    failed.feedbackRetryFrom
  );
  expect(recovered).toEqual({
    agreements: 1,
    disagreements: 0,
    feedbackEventIds: [743],
    lateFeedback: [{ kind: "agreement", at: agreedAt }],
  });
  const nextReport = await renderDailyReport({
    records: [],
    config,
    from: to,
    to: nextCutoff,
    feedbackCounts: recovered,
    reviewWritten: false,
  });
  expect(nextReport.body).toContain("Inbox feedback: 1 agreements, 0 disagreements.");
  expect(nextReport.body).toContain(`Late Inbox agreement at ${agreedAt}.`);

  expect(failed.feedbackRetryFrom).toEqual({ [live]: "2026-11-05T03:00:00.000Z" });
  const alreadyReported = await dailyFeedbackCounts(
    config,
    withSibling,
    to,
    nextCutoff,
    read,
    recovered.feedbackEventIds,
    failed.feedbackRetryFrom
  );
  expect(alreadyReported).toEqual({ agreements: 0, disagreements: 0 });
});

test("clears an Inbox retry after a complete read finds no verified original answer", async () => {
  const paths: string[] = [];
  const filtered =
    "/api/v2/me/answers?session=judge-live&token_id=token-judge-live&limit=200&offset=0";
  const result = await dailyFeedbackCounts(
    config,
    records.slice(0, 1),
    to,
    nextCutoff,
    async (_config, path) => {
      paths.push(path);
      if (path !== filtered) throw new Error(`Unexpected feedback read: ${path}`);
      return { offset: 0, total: 0, limit: 200, items: [] };
    },
    [],
    { [live]: from.toISOString() }
  );
  expect(result).toEqual({ agreements: 0, disagreements: 0 });
  expect(paths).toEqual([filtered]);
});

test("an unresolved retry keeps the earliest unreadable window", async () => {
  const retryFrom = { [live]: from.toISOString() };
  const result = await dailyFeedbackCounts(
    config,
    records,
    to,
    nextCutoff,
    async (_config, path) => {
      if (path.includes("session=judge-live")) throw new Error("Filtered history unavailable");
      throw new Error(`Unexpected feedback read: ${path}`);
    },
    [],
    retryFrom
  );
  expect(result.unreadableAskIds).toEqual([live]);
  expect(result.feedbackRetryFrom).toEqual({
    [live]: "2026-11-05T03:00:00.000Z",
  });
});

test.each([
  ["before the retry start", "2026-11-05T02:59:59Z", false],
  ["at the retry start", "2026-11-05T03:00:00Z", true],
  ["at the report cutoff", "2026-11-07T03:00:00Z", false],
] as const)("retry bounds apply to Inbox feedback %s", async (_label, at, included) => {
  const result = await dailyFeedbackCounts(
    config,
    records.slice(0, 1),
    to,
    nextCutoff,
    async (_config, path) => readAgreement(live, 743, "judge-live", at, path),
    [],
    { [live]: from.toISOString() }
  );
  expect(result.feedbackEventIds).toEqual(included ? [743] : undefined);
  expect(result.lateFeedback).toEqual(included ? [{ kind: "agreement", at }] : undefined);
  expect(result.feedbackRetryFrom).toBeUndefined();
});

test("a partial Inbox read displays counts, unreadable asks and a late disagreement", async () => {
  const { body } = await renderDailyReport({
    records: [],
    config,
    from: to,
    to: nextCutoff,
    feedbackCounts: {
      agreements: 0,
      disagreements: 1,
      readableAskCount: 1,
      unreadableAskIds: [live, offProject],
      lateFeedback: [{ kind: "disagreement", at: agreedAt }],
    },
    reviewWritten: false,
  });
  expect(body).toContain("Inbox feedback: 0 agreements, 1 disagreements.");
  expect(body).toContain(`Inbox feedback could not be read for 2 asks (${live}, ${offProject}).`);
  expect(body).toContain(`Late Inbox disagreement at ${agreedAt}.`);
});

test("a later plus one does not recount the answer event saved by an earlier daily report", async () => {
  const first = await dailyFeedbackCounts(config, records, from, to, async (_config, path) =>
    readAgreement(live, 743, "judge-live", agreedAt, path)
  );
  expect(first.agreements).toBe(1);
  const completed = newEntry({
    type: "daily_report",
    kind: "proxy",
    state: "local",
    day: "2026-11-06",
    session: "earlier-publisher",
    actor: "agent:earlier-publisher",
    feedback_event_ids: [743],
  });
  const later = await dailyFeedbackCounts(
    config,
    [...records, completed],
    to,
    new Date("2026-11-07T03:00:00Z"),
    async (_config, path) => readAgreement(live, 743, "judge-live", "2026-11-06T11:15:00Z", path)
  );
  expect(later.agreements).toBe(0);
});

test("a failed scoped ask read is reported without dropping feedback on another ask", async () => {
  const readable = "01930000-0000-7000-8000-000000000024";
  const result = await dailyFeedbackCounts(
    config,
    [...records, act(readable, "LIVE", "questions", "judge-readable", 881)],
    from,
    to,
    async (_config, path) => {
      if (path.startsWith(`/api/v2/asks/${live}/my-answers?`))
        throw new Error("the first ask's history is briefly unavailable");
      if (
        new URL(path, "https://dispatch.example.test").searchParams.get("session") === "judge-live"
      )
        return readAgreement(live, 743, "judge-live", agreedAt, path);
      return readAgreement(readable, 881, "judge-readable", agreedAt, path);
    }
  );
  expect(result).toEqual({
    agreements: 1,
    disagreements: 0,
    feedbackEventIds: [881],
    unreadableAskIds: [live],
    readableAskCount: 1,
    feedbackRetryFrom: { [live]: from.toISOString() },
  });
});

test("a failed global page for one ask leaves a sibling with the same sender readable", async () => {
  const sibling = "01930000-0000-7000-8000-000000000025";
  let historyReads = 0;
  const result = await dailyFeedbackCounts(
    config,
    [
      act(live, "LIVE", "questions", "judge-live", 743),
      act(sibling, "LIVE", "questions", "judge-live", 882),
    ],
    from,
    to,
    async (_config, path) => {
      if (path.startsWith("/api/v2/me/answers?") && ++historyReads === 1)
        throw new Error("the first ask's global history read failed");
      return readAgreement(sibling, 882, "judge-live", agreedAt, path);
    }
  );
  expect(historyReads).toBe(2);
  expect(result).toEqual({
    agreements: 1,
    disagreements: 0,
    feedbackEventIds: [882],
    unreadableAskIds: [live],
    readableAskCount: 1,
    feedbackRetryFrom: { [live]: from.toISOString() },
  });
});

test.each(["an empty page before the advertised total", "a page at the wrong offset"] as const)(
  "marks filtered history unreadable after %s",
  async (fault) => {
    const paths: string[] = [];
    const first = "/api/v2/me/answers?session=judge-live&token_id=token-judge-live&limit=200";
    const result = await dailyFeedbackCounts(
      config,
      records.slice(0, 1),
      from,
      to,
      async (_, path) => {
        paths.push(path);
        const firstPage = readAgreement(live, 743, "judge-live", agreedAt, `${first}&offset=0`);
        if (path === `${first}&offset=0`) return { ...firstPage, total: 2 };
        if (path === `${first}&offset=1`)
          return fault === "a page at the wrong offset"
            ? { ...firstPage, total: 2 }
            : { offset: 1, total: 2, limit: 200, items: [] };
        throw new Error(`Read outside filtered history: ${path}`);
      }
    );
    expect(paths).toEqual([`${first}&offset=0`, `${first}&offset=1`]);
    expect(result).toEqual({
      agreements: 0,
      disagreements: 0,
      unreadableAskIds: [live],
      readableAskCount: 0,
      feedbackRetryFrom: { [live]: from.toISOString() },
    });
  }
);
