import { expect, test } from "bun:test";
import { dispatchCreateKey } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import { withDailyLearningFixture } from "./fixtures/t7-daily-learning-native.ts";

const owner = "owner@example.test";
const day = "2026-12-31";
const ordinary = { id: 12, at: "2026-12-29T23:00:00Z", text: "Keep a local recovery copy." };
const second = { id: 13, at: "2026-12-30T22:00:00Z", text: "Verify the healthy replica." };
const recoveryPath = "/api/v1/issues/CASE-88/events?after=0&order=asc&limit=100";

function answer(text: string, id: string) {
  return {
    at: "2026-12-30T23:15:00Z",
    user: owner,
    text,
    selected: [],
    id,
  };
}

async function recordLearningDay(
  record: (fields: Record<string, unknown>) => Promise<void>,
  previousDay: string
) {
  await record({
    type: "learning_day",
    day: previousDay,
    item: "dispatch://owner-proxy/daily-learning",
    mode: "shadow",
    state: "final",
    arrived: `${previousDay}T00:10:00Z`,
    revision: previousDay,
    learning_owner: owner,
    learning_issue: "CASE-88",
    source_cursor: 12,
    edits: [
      {
        artifact: "891ed017-ac56-4ae6-9b40-65f4da98dd6b",
        slug: "spec-service-md",
        project: "CASE",
        document: "spec-service.md",
        block: null,
        old: null,
        text: ordinary.text,
        words: dispatchCreateKey("learning-words", ordinary.text, "[]"),
        source: "dispatch://CASE-24/comment/331ed017-ac56-4ae6-9b40-65f4da98dd6b",
      },
    ],
  });
}

test("a recorded open learning ask stays with the owner", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const askId = "d65c14d0-9348-4886-ac01-93218eb3cecf";
    const ask = `dispatch://CASE-88/ask/${askId}`;
    const independent = "dispatch://CASE-88/ask/8e4177b6-027d-4d7c-b2f4-f4a1ec48befe";
    await fixture.record({
      type: "learning_batch",
      state: "open",
      batch_key: dispatchCreateKey("learning-daily-ask", owner, day, "0"),
      learning_issue: "CASE-88",
      ask_id: askId,
      ask_ref: ask,
      opened_event_id: 341,
    });

    expect((await fixture.holds([ask, independent], false, "wake")).held).toEqual([true, false]);
    expect((await fixture.read()).requests ?? []).toEqual([]);
  });
});

test("a missing opening log keeps the lost-response ask held across restart", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const previousDay = "2026-12-30";
    const key = dispatchCreateKey("learning-daily-ask", owner, previousDay, "0");
    await recordLearningDay(fixture.record, previousDay);
    await fixture.record({
      type: "learning_batch",
      state: "asking",
      session: "fixture-contract",
      actor: "agent:fixture-contract",
      batch_key: key,
      learning_issue: "CASE-88",
    });
    await fixture.update({ faults: ["committed recovered"] });
    const post = await fixture.request("/api/v1/issues/CASE-88/asks", {
      key,
      body: {
        asked_of: owner,
        question: `Which edits should be applied?\n\nOwner proxy request key: ${key}`,
        options: [{ label: "Edit 1", description: ordinary.text }],
        multiple: true,
      },
    });
    expect(post.body).toEqual({ status: "committed_no_receipt" });
    const original = await fixture.read();
    expect(original.posts).toHaveLength(1);
    expect(original.asks).toHaveLength(1);
    const ask = original.asks[0];
    const unrelatedId = "8e4177b6-027d-4d7c-b2f4-f4a1ec48befe";
    const genuine = "Check the verified replica before deleting any copy.";
    const own = answer("An answer to the proxy's generated selection.", "own-answer");
    const human = answer(genuine, "human-answer");
    await fixture.update({
      missingRead: { path: recoveryPath },
      answers: { [ask.id]: { answer: own } },
      modelFault: "empty",
      events: [
        { ...ordinary, privateProject: true },
        {
          id: 13,
          at: own.at,
          text: own.text,
          type: "ask.answered",
          issue: "CASE-88",
          privateProject: true,
          payload: { ...ask, answer: own },
        },
        {
          id: 14,
          at: human.at,
          text: human.text,
          type: "ask.answered",
          issue: "CASE-88",
          privateProject: true,
          payload: {
            ...ask,
            id: unrelatedId,
            project: undefined,
            author: { kind: "user", proven: true, id: "colleague@example.test" },
            answer: human,
          },
        },
      ],
    });
    const run = await fixture.run(day, "recovery", `${day}T02:00:00Z`);
    expect(run.exitCode, run.stderr).toBe(0);
    const current = await fixture.read();
    expect(current.modelInputs).toEqual([[genuine]]);
    const ownRef = `dispatch://CASE-88/ask/${ask.id}`;
    const humanRef = `dispatch://CASE-88/ask/${unrelatedId}`;
    const verdicts = (await fixture.rows()).filter(({ verdict }) => verdict === "cannot_judge");
    const { held } = await fixture.holds([
      ownRef,
      humanRef,
      `dispatch://CASE-24/ask/${unrelatedId}`,
    ]);
    expect(held).toEqual([true, false, false]);
    expect(verdicts).toEqual([
      expect.objectContaining({ item: "dispatch://CASE-88", required_read: recoveryPath }),
    ]);
    expect(current.posts.filter((key) => key === original.posts[0])).toHaveLength(1);
  });
});

test("uses every question send window when Dispatch cannot prove the writer", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const previousDay = "2026-12-30";
    const firstAt = `${previousDay}T00:10:00.000Z`;
    const latestAt = `${previousDay}T00:30:00.000Z`;
    await recordLearningDay(fixture.record, previousDay);
    const key = dispatchCreateKey("learning-daily-ask", owner, previousDay, "0");
    for (const [session, at] of [
      ["question-writer", firstAt],
      ["retry-writer", latestAt],
    ]) {
      await fixture.record({
        type: "learning_batch",
        state: "asking",
        session,
        actor: `agent:${session}`,
        at,
        batch_key: key,
        learning_issue: "CASE-88",
        request_key: key,
        request_key_since: firstAt,
      });
    }

    const insideAt = `${previousDay}T00:40:00.000000Z`;
    const unknown = { kind: "session", id: "b55ffbd8-990c-4cd7-a7b9-4f9280ec30de", proven: false };
    const candidates = [
      {
        id: "76330a69-2bb1-435c-b9c4-98064184f31f",
        createdAt: insideAt,
        author: unknown,
        text: "Confirm the selection on the pending recovery question.",
      },
      {
        id: "8e4177b6-027d-4d7c-b2f4-f4a1ec48befe",
        createdAt: insideAt,
        author: { kind: "user", id: "colleague@example.test", proven: true },
        text: "Keep a verified replica before switching traffic.",
      },
      {
        id: "ae67885b-25e7-46f3-89d2-105417a3a91f",
        createdAt: `${previousDay}T00:45:41.000000Z`,
        author: unknown,
        text: "Restore the verified backup before deleting any copy.",
      },
      {
        id: "e038dc4c-87f4-44bd-b3f7-da5664347fee",
        createdAt: "2026-12-29T23:10:00.000000Z",
        author: unknown,
        text: "Keep one copy of the previous month's backup.",
      },
      {
        id: "3f67353b-6979-4d04-ae60-c41ae9b06bf4",
        createdAt: "2026-12-29T23:54:20.000000Z",
        author: unknown,
        text: "Select the backup at the oldest possible send time.",
      },
    ];
    const events = candidates.map(({ id, createdAt, author, text }, index) => {
      const ownerAnswer = answer(text, `b${index + 2}`);
      return {
        id: index + 13,
        at: ownerAnswer.at,
        text,
        type: "ask.answered" as const,
        issue: "CASE-88",
        privateProject: true,
        payload: {
          id,
          kind: "question",
          project: "CASE",
          issue_key: "CASE-88",
          artifact_id: null,
          created_at: createdAt,
          author,
          asked_of: owner,
          options: [],
          question: "Which backup should be kept?",
          answer: ownerAnswer,
        },
      };
    });
    await fixture.update({
      events: [{ ...ordinary, privateProject: true }, ...events],
      missingRead: { path: recoveryPath },
      modelInputs: [],
      modelFault: "empty",
    });
    const next = await fixture.run(day, "next-day-reader", `${day}T02:00:00Z`);
    expect(next.exitCode, next.stderr).toBe(0);
    const refs = candidates.map(({ id }) => `dispatch://CASE-88/ask/${id}`);
    const wake = await fixture.holds(refs, false, "wake");
    const judge = await fixture.holds(refs, false, "judge");
    expect({
      wakeHolds: wake.held,
      judgeHolds: judge.held,
      ownerWords: (await fixture.read()).modelInputs?.flat().sort(),
    }).toEqual({
      wakeHolds: [true, false, false, false, true],
      judgeHolds: [true, false, false, false, true],
      ownerWords: [
        "Keep a verified replica before switching traffic.",
        "Keep one copy of the previous month's backup.",
        "Restore the verified backup before deleting any copy.",
      ],
    });
  });
});

test("a moving source head preserves the failed page's first failure and reports the final GET", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const firstUrl = "/api/v2/events?sort=id&after=12&before=14&limit=100";
    const finalUrl = "/api/v2/events?sort=id&after=12&before=15&limit=100";
    const firstAt = "2026-12-30T22:40:00.000Z";
    const finalAt = "2026-12-31T00:10:00.000Z";
    await fixture.record({
      type: "learning_day",
      day: "2026-12-29",
      item: "dispatch://owner-proxy/daily-learning",
      mode: "shadow",
      state: "final",
      arrived: "2026-12-29T23:45:00Z",
      revision: "2026-12-29",
      learning_owner: owner,
      edits: [],
      source_cursor: 12,
      source_cursor_at: "2026-12-29T23:30:00Z",
    });
    await fixture.update({
      events: [ordinary, second],
      missingRead: { path: firstUrl, status: 503 },
    });
    expect((await fixture.run("2026-12-30", "first-page", firstAt)).exitCode).toBe(0);
    expect((await fixture.rows()).filter(({ verdict }) => verdict === "cannot_judge")).toEqual([]);
    await fixture.update({
      events: [ordinary, second, { ...second, id: 14 }],
      missingRead: { path: finalUrl, status: 503 },
    });
    expect((await fixture.run(day, "next-page", finalAt)).exitCode).toBe(0);
    const paths = (await fixture.read()).requests?.map(
      ({ argv }) => argv[argv.indexOf("--path") + 1]
    );
    expect(paths).toEqual(expect.arrayContaining([firstUrl, finalUrl]));
    expect((await fixture.rows()).filter(({ verdict }) => verdict === "cannot_judge")).toEqual([
      expect.objectContaining({
        item: "dispatch://owner-proxy/daily-learning",
        first_failure_at: firstAt,
        last_failure_at: finalAt,
        cannot_judge_reason: expect.stringContaining(finalUrl),
      }),
    ]);
  });
});

test("a terminal source read is durable when the next model interrupts the worker", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const item = "dispatch://owner-proxy/daily-learning";
    await fixture.recordReview(ordinary.text, ordinary.at, 4);
    await fixture.update({
      events: [ordinary],
      missingRead: { path: "/api/v2/events?sort=-id&limit=1" },
      interruptModelPhase: "find",
    });
    expect((await fixture.run()).exitCode).not.toBe(0);
    expect((await fixture.read()).modelPhases).toEqual(["find"]);
    const rows = (await fixture.rows()).filter(({ verdict }) => verdict === "cannot_judge");
    expect(rows).toEqual([expect.objectContaining({ item })]);
    expect(await fixture.reports()).toEqual([
      expect.objectContaining({
        failure: expect.objectContaining({ item, key: rows[0]?.failure_key }),
      }),
    ]);
  });
});
