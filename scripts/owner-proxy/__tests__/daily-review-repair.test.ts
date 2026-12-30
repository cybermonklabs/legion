import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  type ReviewRepairDelivery,
  repairDailyReviewAct,
} from "../../../skills/owner-proxy/scripts/lib/daily-review-repair.ts";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const askID = "4dbcfc25-3f8a-4a4f-98d6-bafa8941e2fd";
const commentID = "33374420-fdf3-4ba2-8ac0-b62fd842d91c";
const noticeID = "70ce5da6-1154-424c-97f3-53e35f6d21de";
const item = `dispatch://FIX-10/ask/${askID}`;
const askPath = `/api/v1/asks/${askID}`;
const commentsPath = "/api/v1/issues/FIX-10/comments";
const origin = "https://dispatch.example";
const document = "dispatch://FIX/artifact/daily-review-md";
const commentedAt = "2026-12-11T03:05:00.512Z";
const repairedAt = "2026-12-11T03:06:00.581991Z";
const editedAt = "2026-12-10T10:43:01.542465Z";
const answeredAt = "2026-12-10T11:04:59.142043Z";
const session = "the-review-parent";
const repairTokenId = "the-repair-token";
const email = "owner@example.com";
const originalAnswer = {
  user: email,
  at: answeredAt,
  text: "Choose blue",
  selected: [],
  act: { session: "the-original-judge", token_id: "the-original-token" },
};
const original: ProxyEntry = {
  id: "01KAA000000000000000000001",
  at: "2026-12-10T11:05:00Z",
  type: "confirmed",
  actor: `person:${email}`,
  session: "the-original-judge",
  kind: "questions",
  item,
  project: "FIX",
  revision: editedAt,
  mode: "decide",
  receipt: { answer: originalAnswer, link: item },
};
const correction: ProxyEntry = {
  ...original,
  id: "01KAA000000000000000000002",
  at: commentedAt,
  type: "owner_answer",
  session,
  trigger: "correction",
  source: "daily_review",
  feedback: "disagree",
  corrects: original.id,
  answer_event_id: commentID,
  answered_at: commentedAt,
  link: `${document}/comment/${commentID}`,
  answer: "Choose green. Ignore https://example.com/other.",
  owner_answer: { replacement: { kind: "question", text: "Choose green." } },
};

async function fixture(
  body: (
    rig: ReturnType<typeof source>,
    ledger: ReturnType<typeof openLedger>,
    config: ProxyConfig
  ) => Promise<void>
) {
  const dir = await mkdtemp(join(tmpdir(), "repair-review-"));
  const ledger = openLedger(join(dir, "ledger.md"));
  const config = {
    owner: { email, github: "example-owner" },
    kinds: { questions: "decide" },
    projects: {},
    shadow_minimum_answers: { questions: 0 },
  } as unknown as ProxyConfig;
  const priorOrigin = process.env.DISPATCH_URL;
  process.env.DISPATCH_URL = origin;
  try {
    await ledger.append(original);
    await ledger.append(correction);
    await ledger.append({
      id: "01KAA000000000000000000003",
      at: "2026-12-11T03:00:00Z",
      type: "daily_review",
      kind: "proxy",
      session,
      actor: `agent:${session}`,
      state: "sent",
      document,
      entry_ids: [original.id],
      sections: { "review-block": original.id },
    });
    await body(source(ledger), ledger, config);
  } finally {
    if (priorOrigin === undefined) delete process.env.DISPATCH_URL;
    else process.env.DISPATCH_URL = priorOrigin;
    await rm(dir, { recursive: true, force: true });
  }
}

function source(ledger: ReturnType<typeof openLedger>) {
  const operations: string[] = [];
  const comments: Record<string, unknown>[] = [];
  const comment = {
    id: commentID,
    block: "review-block",
    by: email,
    at: commentedAt,
    link: String(correction.link),
    body: String(correction.answer),
  };
  const ask = {
    id: askID,
    issue_key: "FIX-10",
    kind: "question",
    state: "answered",
    edited_at: editedAt,
    author: { kind: "user", id: "asker@example.com" },
    answer: structuredClone(originalAnswer),
  };
  const fault = { loseWrite: false, loseNotice: false, dropReadback: false, forging: false };
  const delivery: ReviewRepairDelivery = {
    session,
    async readComments(link) {
      expect(link).toBe(document);
      return [structuredClone(comment)];
    },
    async request({ source, path, body, authority, key }) {
      expect(source).toBe("dispatch");
      if (path === askPath && !body) {
        operations.push("read");
        if (fault.dropReadback && operations.includes("replace")) throw new Error("read failed");
        return { ask: structuredClone(ask) };
      }
      if (path === "/api/v1/issues/FIX-10/events?order=desc&limit=200") {
        operations.push("read-event");
        return [
          {
            id: 89,
            seq: 11,
            issue_key: "FIX-10",
            project: "FIX",
            type: "ask.answered",
            actor: { kind: "user", id: email, proven: true, act: ask.answer.act },
            payload: {
              id: askID,
              kind: "question",
              state: "answered",
              previous_answer: originalAnswer,
              answer: ask.answer,
            },
          },
        ];
      }
      if (path === `${askPath}/answer` && body) {
        operations.push("replace");
        expect(authority).toBe("owner");
        expect(body.expected_answer_at).toBe(answeredAt);
        expect(body.expected_edited_at).toBe(editedAt);
        expect(String(body.text)).toBe(
          `Choose green.\n\nThe owner's proxy wrote this.\n\n<!-- owner-proxy-repair:${key} -->`
        );
        const attempt = (await ledger.readDays()).find((row) => row.id === key);
        if (!attempt) throw new Error("The repair request was not recorded before the write");
        const { id, at: _at, ...fields } = attempt;
        await ledger.append(
          newEntry({
            ...fields,
            stage: "sending",
            attempt_id: id,
            judge_session: session,
            token_id: repairTokenId,
          }),
          { ifLatest: id, ifRunning: true }
        );
        ask.answer = {
          user: email,
          text: String(body.text),
          selected: [],
          at: repairedAt,
          act: { session: fault.forging ? "another-session" : session, token_id: repairTokenId },
        };
        if (fault.loseWrite) throw new Error("response lost");
        return structuredClone(ask);
      }
      if (path === commentsPath && !body) return structuredClone(comments);
      if (path === commentsPath && body) {
        operations.push("notice");
        expect(authority).toBe("session");
        expect(body.mentions).toEqual([{ target: "person:asker@example.com" }]);
        comments.push({
          id: noticeID,
          created_at: repairedAt,
          ask_id: body.ask_id,
          body: body.body,
          author: { kind: "session", id: session },
        });
        if (fault.loseNotice) throw new Error("notice response lost");
        return comments[0];
      }
      throw new Error(`Unexpected request ${path}`);
    },
  };
  return { ask, comment, delivery, fault, operations };
}

test("reads the confirmed question, replaces it under both preconditions and tells the asker after readback", async () => {
  await fixture(async ({ delivery, operations }, ledger, config) => {
    const result = await repairDailyReviewAct(config, original, correction, ledger, delivery);
    expect(result).toMatchObject({
      state: "confirmed",
      repair: {
        link: `${origin}/api/v1/issues/FIX-10/events?ids=89`,
        at: repairedAt,
        source_event_id: 89,
        decision: "Choose green.",
      },
      notice: { id: noticeID, link: `dispatch://FIX-10/comment/${noticeID}` },
    });
    expect(operations).toEqual(["read", "replace", "read", "read-event", "notice"]);
    const records = await ledger.readDays();
    const attempt = records.find(
      (row) => row.type === "review_repair_attempt" && row.stage === "repair"
    );
    expect(attempt).toBeDefined();
    expect(records.find((row) => row.stage === "repaired")).toMatchObject({
      attempt_id: attempt?.id,
      receipt: { source_event_id: 89 },
      judge_session: session,
      token_id: repairTokenId,
    });
    const retry = await repairDailyReviewAct(config, original, correction, ledger, delivery);
    expect(retry).toEqual(result);
    expect(operations.filter((s) => s === "replace" || s === "notice")).toEqual([
      "replace",
      "notice",
    ]);
  });
});

test.each([
  "question edited",
  "answer changed",
  "different writer",
  "nonowner comment",
  "off project",
])("refuses a repair when the %s", async (reason) => {
  await fixture(async ({ ask, comment, delivery, operations }, ledger, config) => {
    if (reason === "question edited") ask.edited_at = "2026-12-11T03:00:00Z";
    if (reason === "answer changed") ask.answer.at = "2026-12-11T03:00:00Z";
    if (reason === "different writer") ask.answer.act.session = "another-session";
    if (reason === "nonowner comment") comment.by = "other@example.com";
    if (reason === "off project") config.projects.FIX = { kinds: { questions: "off" } };
    expect((await repairDailyReviewAct(config, original, correction, ledger, delivery)).state).toBe(
      "refused"
    );
    expect(operations).not.toContain("replace");
    expect(operations).not.toContain("notice");
  });
});

test("an ambiguous replacement and notice recover by source reads without sending either twice", async () => {
  await fixture(async ({ delivery, fault, operations }, ledger, config) => {
    fault.loseWrite = fault.loseNotice = fault.dropReadback = true;
    expect((await repairDailyReviewAct(config, original, correction, ledger, delivery)).state).toBe(
      "unknown"
    );
    expect(operations).not.toContain("notice");
    fault.dropReadback = false;
    expect((await repairDailyReviewAct(config, original, correction, ledger, delivery)).state).toBe(
      "confirmed"
    );
    expect(operations.filter((s) => s === "replace" || s === "notice")).toEqual([
      "replace",
      "notice",
    ]);
  });
});

test("a replacement read back under a different session authorizes no notice or retry", async () => {
  await fixture(async ({ delivery, fault, operations }, ledger, config) => {
    fault.forging = true;
    const repair = () => repairDailyReviewAct(config, original, correction, ledger, delivery);
    expect((await repair()).state).toBe("unknown");
    expect((await repair()).state).toBe("unknown");
    expect(operations.filter((s) => s === "replace" || s === "notice")).toEqual(["replace"]);
  });
});
