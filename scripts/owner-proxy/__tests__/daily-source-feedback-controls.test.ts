import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { recordDailyFeedback } from "../../../skills/owner-proxy/scripts/lib/daily-feedback.ts";
import { dailyFeedbackCounts } from "../../../skills/owner-proxy/scripts/lib/daily-inbox-feedback.ts";
import { reconcileModeHolds } from "../../../skills/owner-proxy/scripts/lib/daily-mode-holds.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const owner = "owner@example.test";
const askId = "01930000-0000-7000-8000-000000000031";
const item = `dispatch://FIX-1/ask/${askId}`;
const config = {
  owner: { email: owner, github: "example-owner" },
  kinds: { questions: "decide" },
  projects: {},
} as ProxyConfig;
const target = { kind: "questions", project: "FIX", mode: "decide", revision: null, item };
const repairedAt = "2026-11-05T06:00:00.123456Z";
const nativeId = `${askId}:${repairedAt}`;
const repairEvent = 743;
const repairAct = { session: "repair-worker", token_id: "repair-token", session_proven: true };
const previous = { user: owner, selected: ["Green"], text: null, at: repairedAt, act: repairAct };
const changedAt = "2026-11-05T07:00:00Z";
const answer = { user: owner, selected: ["Blue"], text: null, at: changedAt };
const now = new Date("2026-11-05T10:00:00Z");
const common = { at: "2026-11-04T04:00:00Z", session: "parent", actor: "agent:parent" };

const delivery = {
  async readComments() {
    throw new Error("This fixture has no published review");
  },
  async readAsk() {
    return undefined;
  },
  async openAsk() {
    return { id: "hold-ask", link: "dispatch://FIX-1/ask/hold-ask" };
  },
  async postReport() {
    throw new Error("This fixture has no report destination");
  },
};

test("an unattributed confirmed ask leaves the exact Inbox count available", async () => {
  const unattributed = newEntry({
    ...common,
    ...target,
    type: "confirmed",
    item: "dispatch://FIX-2/ask/01930000-0000-7000-8000-000000000032",
    judge_session: "older-judge",
    token_id: "older-token",
  });
  const valid = newEntry({
    ...common,
    ...target,
    type: "confirmed",
    judge_session: repairAct.session,
    token_id: repairAct.token_id,
    source_event_id: repairEvent,
  });
  const result = await dailyFeedbackCounts(
    config,
    [unattributed, valid],
    new Date("2026-11-05T03:00:00Z"),
    now,
    async (_config, path) => {
      if (path === `/api/v2/asks/${askId}/my-answers?limit=200&offset=0`)
        return {
          items: [
            {
              kind: "answer",
              event_id: repairEvent,
              ask_id: askId,
              ask_kind: "question",
              ask_state: "answered",
              edited_at: null,
              question: "Which option?",
              ref: `/issues/FIX-1/asks/${askId}`,
              at: repairedAt,
              owner: { issue: { key: "FIX-1", title: "Repaired question" } },
              answer: previous,
              current: true,
            },
          ],
          offset: 0,
          total: 1,
          limit: 200,
        };
      if (path === `/api/v1/me/agreements?ask=${askId}&limit=200&offset=0`)
        return {
          rows: [
            {
              ask_id: askId,
              answer_event_id: repairEvent,
              answer_at: repairedAt,
              agreed_at: changedAt,
            },
          ],
          offset: 0,
          total: 1,
          limit: 200,
        };
      throw new Error(`Unexpected Inbox read ${path}`);
    }
  );
  expect(result).toEqual({ agreements: 1, disagreements: 0, unattributed: 1 });
});

async function withRepairedAnswer(
  check: (fixture: Awaited<ReturnType<typeof repairedAnswer>>) => Promise<void>
) {
  const directory = await mkdtemp(join(tmpdir(), "daily-source-feedback-"));
  try {
    await check(await repairedAnswer(directory));
  } finally {
    await rm(directory, { recursive: true });
  }
}

async function repairedAnswer(directory: string) {
  const ledger = openLedger(join(directory, "ledger.md"));
  const append = (fields: Record<string, unknown>) =>
    ledger.append(newEntry({ ...common, ...fields }));
  const original = await append({ ...target, type: "confirmed", mode_scope: "project" });
  const correction = await append({
    ...target,
    type: "owner_answer",
    actor: `person:${owner}`,
    trigger: "correction",
    source: "daily_review",
    corrects: original.id,
    answered_at: "2026-11-05T05:00:00Z",
    at: "2026-11-05T05:00:00Z",
    feedback: "disagree",
    answer_event_id: "review-comment",
  });
  const repair = {
    id: nativeId,
    at: repairedAt,
    link: `https://dispatch.example.test/api/v1/issues/FIX-1/events?ids=${repairEvent}`,
    source_event_id: repairEvent,
  };
  const journal = {
    ...target,
    type: "review_repair_attempt",
    repair_of: original.id,
    correction_id: correction.id,
    session: repairAct.session,
  };
  const attempt = await append({
    ...journal,
    stage: "repair",
    at: "2026-11-05T05:30:00Z",
    write_request: { source: "dispatch", path: `/api/v1/asks/${askId}/answer`, authority: "owner" },
  });
  await append({
    ...journal,
    stage: "repaired",
    at: "2026-11-05T06:30:00Z",
    attempt_id: attempt.id,
    receipt: repair,
    judge_session: repairAct.session,
    token_id: repairAct.token_id,
  });
  const repaired = await append({
    type: "review_repaired",
    kind: target.kind,
    at: "2026-11-05T09:00:00Z",
    entry_id: original.id,
    correction_id: correction.id,
    repair,
  });
  const native = (event_id: number, fields: Record<string, unknown> = {}) =>
    append({
      ...target,
      type: "owner_answer",
      at: "2026-11-05T08:00:00Z",
      event_id,
      owner_answer: answer,
      previous_answer: previous,
      ...fields,
    });
  const args = { config, ledger, now, session: "parent", delivery };
  return {
    original,
    correction,
    repaired,
    native,
    read: () => ledger.readDays(),
    feedback: () => recordDailyFeedback(args),
    holds: () => reconcileModeHolds(args),
  };
}

test("a native owner overwrite labels disagreement against the repair row for learning", async () => {
  await withRepairedAnswer(async (f) => {
    await f.native(744);
    await f.feedback();
    await f.feedback();
    const records = await f.read();
    expect(
      records.filter((row) => row.trigger === "correction" && row.source === "dispatch")
    ).toEqual([
      expect.objectContaining({
        answer_event_id: "744",
        answered_at: changedAt,
        corrects: f.repaired.id,
        feedback: "disagree",
        previous_answer: previous,
      }),
    ]);
    expect(records.find((row) => row.id === f.repaired.id)?.entry_id).toBe(f.original.id);
  });
});

test("only a proven native owner overwrite adds a repaired act to the two-overturn hold", async () => {
  await withRepairedAnswer(async (f) => {
    await f.native(740);
    await f.native(750, { previous_answer: { ...previous, at: "2026-11-05T06:45:00Z" } });
    await f.native(751, { previous_answer: { ...previous, id: "a-different-answer" } });
    await f.native(752, { previous_answer: { ...previous, source_event_id: 749 } });
    await f.native(753, {
      previous_answer: { ...previous, act: { ...repairAct, token_id: "other" } },
    });
    await f.native(754, { owner_answer: { ...answer, act: repairAct } });
    await f.feedback();
    await f.holds();
    expect(
      (await f.read()).filter((row) => row.source === "dispatch" && row.trigger === "correction")
    ).toHaveLength(0);
    expect((await f.read()).filter((row) => row.type === "mode_hold")).toHaveLength(0);

    await f.native(744);
    await f.feedback();
    await f.feedback();
    await f.holds();
    await f.holds();
    const records = await f.read();
    const label = records.find((row) => row.answer_event_id === "744");
    expect(records.filter((row) => row.type === "mode_hold")).toEqual([
      expect.objectContaining({
        project: "FIX",
        scope: "project",
        state: "shadow",
        overturn_ids: [f.original.id, f.repaired.id],
        correction_ids: [f.correction.id, label?.id],
      }),
    ]);
  });
});
