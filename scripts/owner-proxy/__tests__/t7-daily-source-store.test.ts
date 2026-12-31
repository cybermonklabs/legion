import { expect, test } from "bun:test";
import {
  assertDailySourceCoverage,
  dailySourceThrough,
  readDailySourceStore,
} from "../../../skills/owner-proxy/scripts/lib/learning-daily-store.ts";
import {
  proxyAnswerEvents,
  verifiedOwnerActor,
} from "../../../skills/owner-proxy/scripts/lib/learning-daily-store-identity.ts";
import { nativeDailyWords } from "../../../skills/owner-proxy/scripts/lib/learning-daily-store-native.ts";

const bounds = {
  owner: "owner@example.test",
  from: new Date("2026-12-30T00:00:00.000Z"),
  to: new Date("2026-12-31T00:00:00.000Z"),
  after: 10,
  head: 14,
};
const ask = "231ed017-ac56-4ae6-9b40-000000000013";
const row = {
  event_id: "13",
  issued_at: "2026-12-30 00:00:01.002",
  type: "ask.answered",
  project: "CASE",
  issue_key: "CASE-4",
  artifact_id: "",
  actor_kind: "user",
  actor_id: "owner@example.test",
  id: ask,
  body: "",
  question: "Which option should this project use?",
  answer: "Preserve the verified copy.",
  chose: ["Preserve"],
  review_artifact: "",
};
const directActor = { kind: "user", id: "owner@example.test", proven: true };
const event = {
  id: 13,
  created_at: "2026-12-30T00:00:01.002811Z",
  type: "ask.answered",
  project: "CASE",
  issue_key: "CASE-4",
  actor: directActor,
  payload: { id: ask },
};

function decode(rows: object[], { code = 0, stderr = "" } = {}) {
  return readDailySourceStore(bounds, async (argv, { stdin }) => {
    expect(argv).toEqual([
      "tq",
      "sql",
      "--format",
      "JSONEachRow",
      "--param",
      "owner=owner@example.test",
      "--param",
      "from=2026-12-30 00:00:00.000",
      "--param",
      "to=2026-12-31 00:00:00.000",
      "--param",
      "after=10",
      "--param",
      "head=14",
      "-",
    ]);
    expect(stdin).toContain("('comment.created', 'ask.answered', 'artifact.changes_requested')");
    return {
      code,
      timedOut: false,
      stdout: rows.map((value) => JSON.stringify(value)).join("\n"),
      stderr,
    };
  });
}

test("reconciles duplicate store deliveries with one exact native event", async () => {
  const stored = await decode([row, row]);
  expect(stored.size).toBe(1);
  expect(() => assertDailySourceCoverage(stored, [event], bounds)).not.toThrow();
});

test.each([
  { event_id: "9007199254740993" },
  { event_id: "15" },
  { actor_id: "other@example.test" },
  { issued_at: "2026-12-31 00:00:00.001" },
  { chose: "Preserve" },
])("rejects a malformed or out-of-capture store row %j", async (bad) => {
  await expect(decode([{ ...row, ...bad }])).rejects.toThrow();
});

test("detects a partial store read and a row tied to a different native issue", async () => {
  const empty = await decode([]);
  expect(() => assertDailySourceCoverage(empty, [event], bounds)).toThrow();
  expect(() => assertDailySourceCoverage(empty, [], bounds)).not.toThrow();
  const stored = await decode([row]);
  expect(() =>
    assertDailySourceCoverage(stored, [{ ...event, issue_key: "CASE-9" }], bounds)
  ).toThrow();
  expect(() => assertDailySourceCoverage(stored, [], bounds)).toThrow();
});

test("requires the source at the cutoff and defers the next native microsecond", async () => {
  const boundary = { ...event, created_at: "2026-12-31T00:00:00.000000Z" };
  const deferred = { ...boundary, id: 14, created_at: "2026-12-31T00:00:00.000001Z" };
  const boundaryRow = { ...row, issued_at: "2026-12-31 00:00:00.000" };
  const stored = await decode([boundaryRow, { ...boundaryRow, event_id: "14" }]);

  expect(dailySourceThrough([boundary, deferred], bounds.to, 14, 10)).toBe(13);
  expect(() => assertDailySourceCoverage(stored, [boundary, deferred], bounds)).not.toThrow();
  expect(() => assertDailySourceCoverage(new Map(), [boundary, deferred], bounds)).toThrow();
  const settledRows = new Map(stored);
  settledRows.delete(14);
  expect(() => assertDailySourceCoverage(settledRows, [boundary, deferred], bounds)).not.toThrow();
  expect(() => assertDailySourceCoverage(stored, [boundary], bounds)).toThrow();
});

test("keeps an authorization failure distinct from a jointly confirmed empty window", async () => {
  await expect(decode([], { code: 2, stderr: "Unauthorized" })).rejects.toThrow();
  const empty = await decode([], { stderr: "tq: warning: last load from synthetic-host" });
  expect(() => assertDailySourceCoverage(empty, [], bounds)).not.toThrow();
});

test("admits a direct answer and excludes the proxy's exact receipt, a delegated actor and a learning ask", async () => {
  const samples = { asks: new Set<string>(), selected: new Set<string>(), lessons: new Map() };
  const answers = proxyAnswerEvents([
    {
      type: "confirmed",
      kind: "questions",
      judge_session: "proxy",
      token_id: "synthetic-token",
      source_id_kind: "event",
      source_id: "13",
      source_event_id: 13,
    },
    { type: "confirmed", kind: "code_owner_reviews", source_id_kind: "review", source_id: "14" },
  ]);
  const excluded = { ask: () => false, seen: new Set<string>(), answers };
  const directAnswer = {
    ...event,
    id: 14,
    payload: {
      id: ask,
      kind: "question",
      created_at: "2026-12-30T00:00:00Z",
      answer: { user: bounds.owner, text: "Preserve the verified copy.", at: event.created_at },
    },
  };
  const ref = `dispatch://CASE-4/ask/${ask}`;
  expect(await nativeDailyWords(directAnswer, bounds.owner, [], samples, excluded)).toMatchObject({
    eventId: 14,
    link: ref,
    text: "Preserve the verified copy.",
    at: event.created_at,
  });
  expect(
    await nativeDailyWords({ ...directAnswer, id: 13 }, bounds.owner, [], samples, excluded)
  ).toBeUndefined();
  expect(
    await nativeDailyWords(
      { ...directAnswer, actor: { ...directActor, act: { session: "proxy" } } },
      bounds.owner,
      [],
      samples,
      excluded
    )
  ).toBeUndefined();
  expect(
    await nativeDailyWords(directAnswer, bounds.owner, [], samples, {
      ...excluded,
      ask: (link) => link === ref,
    })
  ).toBeUndefined();
  expect(verifiedOwnerActor({ ...directActor, proven: false }, bounds.owner)).toBe(false);
});

test("uses the native standalone review reason and leaves a linked review to the ask answer", async () => {
  const artifact = "231ed017-ac56-4ae6-9b40-000000000017";
  const review = {
    ...event,
    type: "artifact.changes_requested",
    payload: {
      artifact_id: artifact,
      ask_id: null,
      reason: "Verify the rollback first.",
      version: 2,
    },
  };
  const samples = { asks: new Set<string>(), selected: new Set<string>(), lessons: new Map() };
  const excluded = { ask: () => false, seen: new Set<string>(), answers: new Set<number>() };
  const stored = await decode([
    {
      ...row,
      type: review.type,
      id: "",
      review_artifact: artifact,
      body: "Unverified store wording.",
      question: "",
      answer: "",
      chose: [],
    },
  ]);
  expect(() => assertDailySourceCoverage(stored, [review], bounds)).not.toThrow();
  expect(await nativeDailyWords(review, bounds.owner, [], samples, excluded)).toMatchObject({
    link: `dispatch://CASE-4/artifact/${artifact}@v2`,
    eventId: 13,
    text: "Verify the rollback first.",
  });
  expect(
    await nativeDailyWords(
      { ...review, payload: { ...review.payload, ask_id: ask } },
      bounds.owner,
      [],
      samples,
      excluded
    )
  ).toBeUndefined();
  expect(
    await nativeDailyWords({ ...review, artifact_id: ask }, bounds.owner, [], samples, excluded)
  ).toBeUndefined();
});

test("keeps the cursor before the first deferred event even if a higher ID was written before midnight", () => {
  const prefix = { ...event, id: 11 };
  const deferred = { ...event, id: 12, created_at: "2026-12-31T00:00:00.000001Z" };
  expect(dailySourceThrough([event, deferred, prefix], bounds.to, 13, 10)).toBe(11);
  expect(dailySourceThrough([event, prefix], bounds.to, 13, 10)).toBe(13);
  expect(dailySourceThrough([deferred], bounds.to, 12, undefined)).toBeUndefined();
});
