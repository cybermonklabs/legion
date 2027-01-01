import { expect, test } from "bun:test";
import {
  readDispatchAskFeedback,
  readDispatchFeedback,
} from "../../../skills/owner-proxy/scripts/lib/dispatch-feedback.ts";
import type { DispatchRead } from "../../../skills/owner-proxy/scripts/lib/dispatch-feedback-read.ts";

const askId = "01930000-0000-7000-8000-000000000001";
const threadId = "01930000-0000-7000-8000-000000000002";
const reviewId = "01930000-0000-7000-8000-000000000003";
const artifactId = "01930000-0000-7000-8000-000000000004";
const ref = `/issues/TEST-1/asks/${askId}`;
const at = (second: number) => `2026-12-20T12:00:${String(second).padStart(2, "0")}Z`;

type Answer = {
  user: string;
  selected: string[];
  text: string | null;
  at: string;
  act?: Record<string, unknown>;
};

function answer(second: number, act?: Record<string, unknown>): Answer {
  return { user: "alice", selected: ["Ship"], text: null, at: at(second), act };
}

function answerRow(eventId: number, value: Answer, documentOwned = false) {
  return {
    kind: "answer",
    ask_id: askId,
    ref: documentOwned ? `/projects/TEST/documents/spec?ask=${askId}` : ref,
    at: value.at,
    question: "Ship this?",
    ask_kind: "decision",
    ask_state: "answered",
    edited_at: null,
    owner: documentOwned
      ? { document: { project: "TEST", slug: "spec", name: "spec.md" } }
      : { issue: { key: "TEST-1", title: "Release" } },
    event_id: eventId,
    current: eventId === 25,
    answer: value,
  };
}

type AnswerEvent = {
  id: number;
  seq: number;
  type: string;
  created_at: string;
  issue_key?: string;
  artifact_id?: string;
  project: string;
  actor: { id: string; kind: string; proven?: boolean; act?: Record<string, unknown> };
  payload: { id: string; answer: Answer; previous_answer?: Answer };
};

function independentAnswerEvent(id: number, value: Answer): AnswerEvent {
  return {
    id,
    seq: id,
    type: "ask.answered",
    created_at: value.at,
    issue_key: "TEST-1",
    project: "TEST",
    actor: { id: value.user, kind: "user", proven: true, act: value.act },
    payload: { id: askId, answer: value },
  };
}

function changeEvent(id: number, second: number, previous?: Answer): AnswerEvent {
  return {
    id,
    seq: id,
    type: "ask.answered",
    created_at: at(second),
    issue_key: "TEST-1",
    project: "TEST",
    actor: { id: "alice", kind: "user", proven: true },
    payload: {
      id: askId,
      answer: { ...answer(second), selected: ["Hold"] },
      previous_answer: previous,
    },
  };
}

function offsetPage(url: URL, rows: readonly unknown[]) {
  const limit = Number(url.searchParams.get("limit") ?? 50);
  const offset = Number(url.searchParams.get("offset") ?? 0);
  return { rows: rows.slice(offset, offset + limit), limit, offset, total: rows.length };
}

function reader({
  answers = [],
  agreements = [],
  events = [],
  reviews = [],
  dismissed = [],
  nextDismissed,
}: {
  answers?: readonly unknown[];
  agreements?: readonly unknown[];
  events?: readonly AnswerEvent[];
  reviews?: readonly unknown[];
  dismissed?: readonly unknown[];
  nextDismissed?: { cursor: string; rows: readonly unknown[] };
}) {
  return async (path: string): Promise<unknown> => {
    const url = new URL(path, "https://dispatch.example");
    switch (url.pathname) {
      case "/api/v1/me/answers":
        return offsetPage(url, answers);
      case `/api/v2/asks/${askId}/my-answers`: {
        const { rows, ...page } = offsetPage(url, answers);
        return { ...page, items: rows };
      }
      case "/api/v1/me/agreements":
        return offsetPage(url, agreements);
      case "/api/v1/me/reviews":
        return offsetPage(url, reviews);
      case "/api/v1/me/replies": {
        if (url.searchParams.get("state") !== "dismissed") throw new Error(`Wrong state: ${path}`);
        const cursor = url.searchParams.get("cursor");
        if (cursor !== null) {
          if (nextDismissed?.cursor !== cursor) throw new Error(`Wrong cursor: ${path}`);
          return {
            rows: nextDismissed.rows,
            total: nextDismissed.rows.length,
            limit: 200,
            offset: 0,
            as_of: at(59),
          };
        }
        return {
          rows: dismissed,
          total: dismissed.length,
          limit: 200,
          offset: 0,
          as_of: at(59),
          next_cursor: nextDismissed?.cursor,
        };
      }
      case `/api/v1/asks/${askId}`:
        return { ask: { id: askId, issue_key: null, artifact_id: artifactId } };
      case "/api/v1/issues/TEST-1/events":
      case `/api/v1/artifacts/${artifactId}/events`: {
        const ids = url.searchParams.get("ids")?.split(",").map(Number) ?? [];
        return events.filter(
          (event) =>
            ids.includes(event.id) &&
            (event.artifact_id === undefined
              ? url.pathname === `/api/v1/issues/${event.issue_key}/events`
              : url.pathname === `/api/v1/artifacts/${event.artifact_id}/events`)
        );
      }
      default:
        throw new Error(`Unexpected read: ${path}`);
    }
  };
}

const sources = {
  owner: "alice",
  proxySenders: [
    ...[11, 21, 24, 32, 81].map((eventId) => ({
      eventId,
      tokenId: "proxy-token",
      session: "proxy-session",
    })),
    { eventId: 13, tokenId: "other-proxy-token", session: "other-proxy-session" },
    { eventId: 14, tokenId: "other-proxy-token", session: "other-proxy-session" },
  ],
  coverSession: "cover-session",
};
const proxyAct = { token_id: "proxy-token", session: "proxy-session" };

test("feedback attributes the owner, the cover and each paired proxy sender", async () => {
  const name = "shared name";
  const rows = [
    answerRow(11, answer(1, { ...proxyAct, token_name: name })),
    answerRow(12, answer(2, { token_id: "proxy-token", token_name: name })),
    answerRow(13, answer(3, { token_id: "other-proxy-token", session: "proxy-session" })),
    answerRow(14, answer(4, { token_id: "other-proxy-token", session: "other-proxy-session" })),
    answerRow(15, answer(5, { ...proxyAct, session: "cover-session" })),
    answerRow(16, answer(6, { token_id: "different-token", token_name: name })),
    {
      ...answerRow(17, answer(7)),
      through_token: { session: "proxy-session", token_name: name, scopes: ["approve"] },
    },
    answerRow(18, answer(8, { session: "cover-session", session_proven: true })),
    answerRow(19, answer(9, { session: "proxy-session" })),
    answerRow(20, answer(10)),
    answerRow(32, { ...answer(11, proxyAct), user: "another-person" }),
  ];
  const agreements = rows.map((row) => ({
    ask_id: askId,
    answer_event_id: row.event_id,
    answer_at: row.answer.at,
    agreed_at: row.answer.at,
    current: row.event_id === 32,
  }));
  const delegatedMark = {
    ...agreements[0],
    through_token: { session: "proxy-session", token_name: name },
  };
  const feedback = await readDispatchFeedback(
    reader({
      answers: [...rows].reverse(),
      agreements: [delegatedMark, ...agreements.slice(1)],
      events: rows.map((row) => {
        const event = independentAnswerEvent(row.event_id, row.answer);
        if ("through_token" in row) event.actor.act = row.through_token;
        return event;
      }),
    }),
    sources
  );
  const labels = feedback
    .filter((row) => row.kind === "agreement")
    .map((row) => [row.originalAnswerEventId, row.original.actor, row.actor]);
  expect(labels).toContainEqual([11, "proxy", "other"]);
  expect(labels).toContainEqual([12, "other", "owner"]);
  expect(labels).toContainEqual([13, "other", "owner"]);
  expect(labels).toContainEqual([14, "proxy", "owner"]);
  expect(labels).toContainEqual([15, "other", "owner"]);
  expect(labels).toContainEqual([16, "other", "owner"]);
  expect(labels).toContainEqual([17, "other", "owner"]);
  expect(labels).toContainEqual([18, "cover", "owner"]);
  expect(labels).toContainEqual([19, "other", "owner"]);
  expect(labels).toContainEqual([20, "owner", "owner"]);
  expect(labels).toContainEqual([32, "other", "other"]);
});

test("both feedback reads require the confirmed source receipt as well as the sender pair", async () => {
  const confirmed = { ...answer(1, proxyAct), id: "confirmed-answer" };
  const different = { ...answer(2, proxyAct), id: "42" };
  const legacy = answer(3, proxyAct);
  const read = reader({
    answers: [answerRow(41, confirmed), answerRow(42, different), answerRow(43, legacy)],
    agreements: [41, 42, 43].map((id) => ({
      ask_id: askId,
      answer_event_id: id,
      agreed_at: at(4),
    })),
    events: [independentAnswerEvent(42, different), independentAnswerEvent(43, legacy)],
  });
  const receipt = {
    owner: "alice",
    proxySenders: [
      { session: "proxy-session", tokenId: "proxy-token", eventId: 41 },
      { session: "proxy-session", tokenId: "proxy-token", sourceId: "42" },
      { session: "proxy-session", tokenId: "proxy-token", eventId: 43 },
    ],
  };
  const results = [
    await readDispatchFeedback(read, receipt),
    await readDispatchAskFeedback(read, receipt, [askId]),
  ];
  for (const rows of results) {
    expect(rows).toMatchObject([
      { kind: "agreement", originalAnswerEventId: 41, original: { actor: "proxy" } },
      { kind: "agreement", originalAnswerEventId: 42, original: { actor: "other" } },
      { kind: "agreement", originalAnswerEventId: 43, original: { actor: "proxy" } },
    ]);
  }
});

test.each([
  { token_id: "approver-token" },
  { token_id: "proxy-token", session: "owner-api-session" },
])("both readers withhold owner credit for delegated acts through %p", async (delegatedAct) => {
  const original = answer(1, proxyAct);
  const agreements = [
    { ask_id: askId, answer_event_id: 11, agreed_at: at(2), through_token: delegatedAct },
  ];
  for (const getFeedback of [
    (read: DispatchRead) => readDispatchFeedback(read, sources),
    (read: DispatchRead) => readDispatchAskFeedback(read, sources, [askId]),
  ]) {
    expect(
      await getFeedback(reader({ answers: [answerRow(11, original)], agreements }))
    ).toMatchObject([
      {
        kind: "agreement",
        originalAnswerEventId: 11,
        original: { actor: "proxy" },
        actor: "other",
      },
    ]);
    expect(
      await getFeedback(
        reader({
          answers: [answerRow(11, original)],
          agreements: [{ ...agreements[0], through_token: { token_name: "older token label" } }],
        })
      )
    ).toMatchObject([{ kind: "agreement", original: { actor: "proxy" }, actor: "other" }]);
    expect(
      await getFeedback(
        reader({
          answers: [answerRow(11, original)],
          agreements: [{ ...agreements[0], through_token: proxyAct }],
        })
      )
    ).toMatchObject([{ kind: "agreement", original: { actor: "proxy" }, actor: "other" }]);
  }
});

test.each([false, true])(
  "a cover agreement uses the recorded session proof (%p)",
  async (proven) => {
    const read = reader({
      answers: [answerRow(11, answer(1, proxyAct))],
      agreements: [
        {
          ask_id: askId,
          answer_event_id: 11,
          agreed_at: at(2),
          through_token: { session: "cover-session", session_proven: proven },
        },
      ],
    });
    const expected = [{ kind: "agreement", actor: proven ? "cover" : "other" }];
    expect(await readDispatchFeedback(read, sources)).toMatchObject(expected);
    expect(await readDispatchAskFeedback(read, sources, [askId])).toMatchObject(expected);
  }
);

test("an answer from a different session sharing the proxy token gives no owner credit", async () => {
  const original = answer(1, proxyAct);
  const otherAct = { token_id: proxyAct.token_id, session: "another-session" };
  const change = changeEvent(25, 3, original);
  change.actor.act = otherAct;
  change.payload.answer.act = otherAct;
  const read = reader({
    answers: [answerRow(11, original), answerRow(25, change.payload.answer)],
    events: [change],
  });
  expect(await readDispatchFeedback(read, sources)).toEqual([]);
  expect(await readDispatchAskFeedback(read, sources, [askId])).toEqual([]);
});

test("an owner correction supersedes only the agreement on the answer it replaced", async () => {
  const earlier = answer(1, proxyAct);
  const adjacent = { ...answer(3, proxyAct), at: "2026-12-20T12:00:03.123456Z" };
  const original = { ...answer(3, proxyAct), at: "2026-12-20T12:00:03.123457Z" };
  const reopened = changeEvent(22, 2);
  const corrected = changeEvent(25, 6, original);
  const answers = [
    answerRow(25, corrected.payload.answer),
    answerRow(24, original),
    answerRow(23, adjacent),
    answerRow(22, reopened.payload.answer),
    answerRow(21, earlier),
  ];
  const agreeing = (id: number, answerAt: string, agreedAt: string, change: AnswerEvent) => ({
    ask_id: askId,
    answer_event_id: id,
    answer_at: answerAt,
    agreed_at: agreedAt,
    current: false,
    change: { answer_event_id: change.id, at: change.payload.answer.at, by: change.actor },
  });
  const feedback = await readDispatchFeedback(
    reader({
      answers,
      agreements: [
        agreeing(24, original.at, at(4), corrected),
        agreeing(21, earlier.at, "2026-12-20T12:00:01.500Z", reopened),
      ],
      events: [reopened, independentAnswerEvent(24, original), corrected],
    }),
    sources
  );
  expect(feedback.filter((row) => row.kind === "agreement")).toMatchObject([
    { originalAnswerEventId: 21, at: "2026-12-20T12:00:01.500Z", actor: "owner" },
  ]);
  expect(feedback.filter((row) => row.kind === "disagreement")).toMatchObject([
    {
      askId,
      originalAnswerEventId: 24,
      original: { actor: "proxy", at: original.at },
      changedAnswerEventId: 25,
      at: at(6),
      actor: "owner",
      act: null,
      supersededAgreement: { at: at(4), actor: "owner", act: null },
    },
  ]);
});

test("a document ask correction is found without an agreement", async () => {
  const original = answer(2, proxyAct);
  const correction = changeEvent(25, 7, original);
  const feedback = await readDispatchFeedback(
    reader({
      answers: [answerRow(25, correction.payload.answer, true), answerRow(11, original, true)],
      events: [{ ...correction, issue_key: undefined, artifact_id: artifactId }],
    }),
    sources
  );
  expect(feedback).toMatchObject([
    { kind: "disagreement", originalAnswerEventId: 11, changedAnswerEventId: 25, actor: "owner" },
  ]);
});

test("an unchanged saved answer preserves the proxy agreement and the original event for a later change", async () => {
  const original = answer(1, proxyAct);
  const unchanged = changeEvent(24, 3, original);
  unchanged.payload.answer = answer(3);
  const changed = changeEvent(25, 4, unchanged.payload.answer);
  const savedMark = {
    ask_id: askId,
    answer_event_id: 11,
    answer_at: at(1),
    agreed_at: at(2),
    current: false,
  };
  const history = [answerRow(11, original), answerRow(24, unchanged.payload.answer)];
  const before = await readDispatchFeedback(
    reader({ answers: history, agreements: [savedMark], events: [unchanged] }),
    sources
  );
  expect(before).toMatchObject([
    { kind: "agreement", originalAnswerEventId: 11, original: { actor: "proxy" } },
  ]);
  const after = await readDispatchFeedback(
    reader({
      answers: [...history, answerRow(25, changed.payload.answer)],
      agreements: [savedMark],
      events: [unchanged, changed],
    }),
    sources
  );
  expect(after).toMatchObject([
    {
      kind: "disagreement",
      originalAnswerEventId: 11,
      changedAnswerEventId: 25,
      original: { actor: "proxy", answer: { selected: ["Ship"], text: null } },
      answer: { selected: ["Hold"], text: null },
      supersededAgreement: { at: at(2), actor: "owner" },
    },
  ]);
});

test("delegated same-value events carry a later owner correction back to the original receipt", async () => {
  const original = answer(1, proxyAct);
  const delegated = changeEvent(24, 3, original);
  delegated.actor = { id: "alice", kind: "user", proven: true, act: proxyAct };
  delegated.payload.answer = answer(3, proxyAct);
  const repeated = changeEvent(26, 4, delegated.payload.answer);
  repeated.payload.answer = answer(4);
  const changed = changeEvent(25, 5, repeated.payload.answer);
  const read = reader({
    answers: [
      answerRow(11, original),
      answerRow(24, delegated.payload.answer),
      answerRow(26, repeated.payload.answer),
      answerRow(25, changed.payload.answer),
    ],
    agreements: [{ ask_id: askId, answer_event_id: 24, agreed_at: at(4) }],
    events: [delegated, repeated, changed],
  });
  for (const feedback of [
    await readDispatchFeedback(read, sources),
    await readDispatchAskFeedback(read, sources, [askId]),
  ]) {
    expect(feedback).toMatchObject([
      {
        kind: "disagreement",
        originalAnswerEventId: 11,
        changedAnswerEventId: 25,
        original: { actor: "proxy" },
        supersededAgreement: { at: at(4), actor: "owner" },
      },
    ]);
  }
});

test("the owner's first same-value save counts once with or without a plus one", async () => {
  const original = answer(1, proxyAct);
  const delegated = changeEvent(24, 2, original);
  delegated.actor.act = proxyAct;
  delegated.payload.answer = { ...answer(2, proxyAct), text: "\uFEFF" };
  const first = changeEvent(26, 3, delegated.payload.answer);
  first.payload.answer = answer(3);
  const second = changeEvent(27, 4, first.payload.answer);
  second.payload.answer = answer(4);
  const answers = [
    answerRow(11, original),
    answerRow(24, delegated.payload.answer),
    answerRow(26, first.payload.answer),
    answerRow(27, second.payload.answer),
  ];
  const events = [delegated, first, second];
  for (const getFeedback of [
    (read: DispatchRead) => readDispatchFeedback(read, sources),
    (read: DispatchRead) => readDispatchAskFeedback(read, sources, [askId]),
  ]) {
    expect(await getFeedback(reader({ answers: answers.slice(0, 2), events }))).toEqual([]);
    expect(await getFeedback(reader({ answers, events }))).toMatchObject([
      { kind: "agreement", originalAnswerEventId: 11, original: { actor: "proxy" }, at: at(3) },
    ]);
    expect(
      await getFeedback(
        reader({
          answers,
          events,
          agreements: [{ ask_id: askId, answer_event_id: 11, agreed_at: at(5) }],
        })
      )
    ).toMatchObject([
      { kind: "agreement", originalAnswerEventId: 11, original: { actor: "proxy" }, at: at(5) },
    ]);
  }
});

test("later pages keep each dismissal event's actor separate from the reply author", async () => {
  const comment = {
    kind: "comment",
    thread_id: threadId,
    ref: `/issues/TEST-1/comments/${threadId}`,
    subject: "A reply from the proxy",
    dismissed_at: at(10),
    dismissal: { event_id: 81, act: proxyAct },
    reply: {
      id: "01930000-0000-7000-8000-000000000005",
      kind: "reply",
      author: { id: "alice", kind: "user", act: { token_id: "proxy-token" } },
      first_line: "Reply",
      created_at: at(8),
    },
    unread: false,
    unread_count: 0,
    resolved_priority: null,
    priority_from: null,
  };
  const review = {
    id: reviewId,
    artifact_id: artifactId,
    document: { id: artifactId, project: "TEST", slug: "spec", name: "spec.md" },
    ref: "dispatch://TEST-1/artifact/spec@v2",
    version: 2,
    state: "changes_requested",
    kind: "person",
    carries_version: null,
    actor: { id: "alice", kind: "user", proven: true },
    reason: "Add a rollback plan.",
    ask_id: null,
    created_at: at(11),
    content_sha256: null,
    content_sha256_source: null,
  };
  const original = answerRow(11, answer(1, proxyAct));
  const answers = Array.from({ length: 200 }, (_, index) => ({
    ...answerRow(101 + index, answer(2)),
    kind: "reply",
    event_id: undefined,
    answer: undefined,
    reply: { id: `reply-${index}`, body: "Not an answer" },
  }));
  const feedback = await readDispatchFeedback(
    reader({
      answers: [...answers, original],
      agreements: [
        {
          ask_id: askId,
          answer_event_id: 11,
          answer_at: at(1),
          agreed_at: at(12),
          current: true,
        },
      ],
      reviews: [
        review,
        {
          ...review,
          id: "parent-review",
          kind: "parent_owner",
          actor: { id: "an-agent", kind: "session" },
        },
      ],
      dismissed: [comment],
      nextDismissed: {
        cursor: `${at(10)},${threadId}`,
        rows: [
          {
            ...comment,
            kind: "ask",
            thread_id: askId,
            ref,
            dismissed_at: at(9),
            dismissal: { event_id: 80 },
          },
          { ...comment, thread_id: reviewId, dismissed_at: at(8), dismissal: undefined },
        ],
      },
    }),
    sources
  );
  expect(feedback.find((row) => row.kind === "agreement")).toMatchObject({
    originalAnswerEventId: 11,
    original: { actor: "proxy" },
  });
  expect(feedback.filter((row) => row.kind === "direct_review")).toMatchObject([
    {
      reviewId,
      artifactId,
      version: 2,
      at: at(11),
      actor: "owner",
      reason: "Add a rollback plan.",
    },
  ]);
  const dismissals = feedback.filter((row) => row.kind === "dismissal");
  expect(dismissals).toHaveLength(3);
  expect(dismissals).toContainEqual({
    kind: "dismissal",
    threadId,
    threadKind: "comment",
    ref: comment.ref,
    at: at(10),
    actor: "proxy",
    act: proxyAct,
    dismissalEventId: 81,
  });
  expect(dismissals).toContainEqual({
    kind: "dismissal",
    threadId: askId,
    threadKind: "ask",
    ref,
    at: at(9),
    actor: "owner",
    act: null,
    dismissalEventId: 80,
  });
  expect(dismissals.find((row) => row.threadId === reviewId)).toMatchObject({
    actor: "other",
    act: null,
  });
});

test("a failed read stays unknown instead of returning a zero feedback count", async () => {
  const read = reader({});
  const failure = new Error("403: the agreements read was refused");
  await expect(
    readDispatchFeedback(
      (path) => (path.startsWith("/api/v1/me/agreements?") ? Promise.reject(failure) : read(path)),
      sources
    )
  ).rejects.toThrow("403: the agreements read was refused");
  expect(await readDispatchFeedback(read, sources)).toEqual([]);
  const visible = answer(1, { token_id: "proxy-token" });
  const missing = answer(2, { token_id: "proxy-token" });
  const correction = changeEvent(25, 3, missing);
  const incomplete = reader({
    answers: [answerRow(25, correction.payload.answer), answerRow(11, visible)],
    events: [correction],
  });
  await expect(readDispatchFeedback(incomplete, sources)).rejects.toThrow(
    "previous answer for event 25"
  );
});

test("scoped feedback reads one recorded ask and rejects a server without the scoped route", async () => {
  const original = answerRow(11, answer(1, proxyAct));
  const correction = changeEvent(25, 3, original.answer);
  const ownerAnswer = answerRow(25, correction.payload.answer);
  const read = async (path: string) => {
    const url = new URL(path, "https://dispatch.example");
    if (url.pathname === `/api/v2/asks/${askId}/my-answers`) {
      const { rows, ...page } = offsetPage(url, [ownerAnswer]);
      return { ...page, items: rows };
    }
    if (url.pathname === "/api/v1/me/agreements" && url.searchParams.get("ask") === askId) {
      return offsetPage(url, [
        { ask_id: askId, answer_event_id: 11, answer_at: at(1), agreed_at: at(2), current: false },
      ]);
    }
    if (url.pathname === "/api/v1/issues/TEST-1/events" && url.searchParams.get("ids") === "25") {
      return [correction];
    }
    throw new Error(`Unexpected read: ${path}`);
  };
  expect(await readDispatchAskFeedback(read, sources, [askId, askId], [original])).toMatchObject([
    {
      kind: "disagreement",
      originalAnswerEventId: 11,
      changedAnswerEventId: 25,
      original: { actor: "proxy" },
    },
  ]);
  const refused = async (path: string) => {
    if (path.startsWith(`/api/v2/asks/${askId}/my-answers?`)) {
      throw new Error("404: scoped answer route is missing");
    }
    if (path.startsWith(`/api/v1/me/agreements?ask=${askId}&`)) {
      return read(path);
    }
    throw new Error(`An unscoped fallback sent ${path}`);
  };
  await expect(readDispatchAskFeedback(refused, sources, [askId])).rejects.toThrow(
    "404: scoped answer route is missing"
  );
  expect(await readDispatchAskFeedback(refused, sources, [])).toEqual([]);
});
