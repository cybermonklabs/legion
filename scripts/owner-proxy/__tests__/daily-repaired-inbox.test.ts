import { expect, test } from "bun:test";
import type { DispatchRead } from "../../../skills/owner-proxy/scripts/kinds/dispatch/transport.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { dailyFeedbackCounts } from "../../../skills/owner-proxy/scripts/lib/daily-inbox-feedback.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";

const owner = "owner@example.test";
const askId = "01930000-0000-7000-8000-000000000031";
const issue = "FIX-1";
const item = `dispatch://${issue}/ask/${askId}`;
const ref = `/issues/${issue}/asks/${askId}`;
const repairedAt = "2026-11-05T10:15:00.123456Z";
const agreedAt = "2026-11-05T11:15:00Z";
const changedAt = "2026-11-05T12:15:00Z";
const from = new Date("2026-11-05T03:00:00Z");
const to = new Date("2026-11-06T03:00:00Z");
const repairedEventId = 743;
const changedEventId = 744;
const session = "repair-worker";
const tokenId = "01930000-0000-7000-8000-000000000032";
const config = {
  owner: { email: owner, github: "example-owner" },
  kinds: { questions: "shadow", approvals: "shadow" },
  projects: {},
} as ProxyConfig;
const zero = { agreements: 0, disagreements: 0 };

function repairRows(authority: "owner" | "session" = "owner") {
  const fields = {
    type: "review_repair_attempt",
    repair_of: "01KAA000000000000000000001",
    correction_id: "01KAA000000000000000000002",
    kind: "questions",
    state: "final",
    project: "FIX",
    mode: "decide",
    revision: null,
    item,
  };
  const attempt = newEntry({
    ...fields,
    at: "2026-11-05T10:14:00Z",
    stage: "repair",
    actor: `agent:${session}`,
    session,
    write_request: { source: "dispatch", path: `/api/v1/asks/${askId}/answer`, authority },
  });
  const repaired = newEntry({
    ...fields,
    at: repairedAt,
    stage: "repaired",
    attempt_id: attempt.id,
    actor: "agent:recovery-worker",
    session: "recovery-worker",
    judge_session: session,
    token_id: tokenId,
    receipt: {
      id: `${askId}:${repairedAt}`,
      at: repairedAt,
      link: item,
      decision: "Green",
      source_event_id: repairedEventId,
    },
  });
  return { attempt, repaired };
}

function inbox({
  eventId = repairedEventId,
  act = { session, token_id: tokenId, session_proven: true } as object | null,
  replaced = false,
  historyAskId = askId,
  presentInHistory = true,
} = {}): DispatchRead {
  const answer = { user: owner, at: repairedAt, selected: ["Green"], text: null, act };
  const newer = { user: owner, at: changedAt, selected: ["Blue"], text: null };
  const row = (id: number, saved: typeof answer | typeof newer, current: boolean) => ({
    kind: "answer",
    event_id: id,
    ask_id: askId,
    ask_kind: "question",
    ask_state: "answered",
    edited_at: null,
    question: "Which option?",
    ref,
    at: saved.at,
    owner: { issue: { key: issue, title: "Repaired question" } },
    answer: saved,
    current,
  });
  const original = row(eventId, answer, !replaced);
  const items = replaced ? [row(changedEventId, newer, true), original] : [original];
  const rows = [
    { ask_id: askId, answer_event_id: eventId, answer_at: repairedAt, agreed_at: agreedAt },
  ];
  return async (_config, path) => {
    if (path === `/api/v2/me/answers?session=${session}&token_id=${tokenId}&limit=200&offset=0`) {
      const history = presentInHistory ? [{ ...original, ask_id: historyAskId }] : [];
      return { items: history, limit: 200, offset: 0, total: history.length };
    }
    if (path === `/api/v2/asks/${askId}/my-answers?limit=200&offset=0`) {
      return { items, limit: 200, offset: 0, total: items.length };
    }
    if (path === `/api/v1/me/agreements?ask=${askId}&limit=200&offset=0`) {
      return { rows, limit: 200, offset: 0, total: rows.length };
    }
    if (path === `/api/v1/issues/${issue}/events?ids=${changedEventId}` && replaced) {
      return [
        {
          id: changedEventId,
          type: "ask.answered",
          actor: { kind: "user", id: owner, proven: true },
          payload: { id: askId, answer: newer, previous_answer: answer },
        },
      ];
    }
    if (path === `/api/v1/issues/${issue}/events?ids=${eventId}` && act === null) {
      return [
        {
          id: eventId,
          type: "ask.answered",
          actor: { kind: "user", id: owner, proven: true },
          payload: { id: askId, answer },
        },
      ];
    }
    throw new Error(`Unexpected Inbox read ${path}`);
  };
}

test("the same Inbox plus one counts once for a confirmed act and for its repair checkpoint", async () => {
  const { attempt, repaired } = repairRows();
  const confirmed = newEntry({ ...repaired, type: "confirmed", source_event_id: repairedEventId });
  const read = inbox();
  const one = { agreements: 1, disagreements: 0, feedbackEventIds: [repairedEventId] };
  expect(await dailyFeedbackCounts(config, [confirmed], from, to, read)).toEqual(one);
  const replayed = newEntry({ ...repaired, id: "01KAA000000000000000000003" });
  expect(await dailyFeedbackCounts(config, [attempt, repaired, replayed], from, to, read)).toEqual(
    one
  );
});

test("an owner replacement supersedes the repaired answer's plus one", async () => {
  const { attempt, repaired } = repairRows();
  expect(
    await dailyFeedbackCounts(config, [attempt, repaired], from, to, inbox({ replaced: true }))
  ).toEqual({ agreements: 0, disagreements: 1, feedbackEventIds: [changedEventId] });
});

test.each([
  ["a different ask", { historyAskId: "01930000-0000-7000-8000-000000000033" }],
  ["a different source event", { eventId: 745 }],
  ["a different token", { act: { session, token_id: "another-token", session_proven: true } }],
  ["a different session", { act: { session: "another-worker", token_id: tokenId } }],
  ["absent source attribution", { act: null }],
  ["an event absent from filtered history", { presentInHistory: false }],
] as const)("repair feedback ignores %s", async (_label, options) => {
  const { attempt, repaired } = repairRows();
  expect(await dailyFeedbackCounts(config, [attempt, repaired], from, to, inbox(options))).toEqual(
    zero
  );
});

test("a session-authorized follow-up cannot count as a repaired owner answer", async () => {
  const { attempt, repaired } = repairRows("session");
  expect(await dailyFeedbackCounts(config, [attempt, repaired], from, to, inbox())).toEqual(zero);
});

test("a repair checkpoint needs its saved sending token", async () => {
  const { attempt, repaired } = repairRows();
  delete repaired.token_id;
  expect(await dailyFeedbackCounts(config, [attempt, repaired], from, to, inbox())).toEqual(zero);
});
