import { expect, test } from "bun:test";
import { dailyBatches } from "../../../skills/owner-proxy/scripts/lib/learning-daily-batches.ts";
import { withDailyLearningFixture } from "./fixtures/t7-daily-learning-native.ts";

const original = "Restore from backup after switching traffic.";
const untouched = "Keep the last healthy replica.";
const secondEdit = "Wait for a replica restore before deleting it.";
const owner = "owner@example.test";
const issue = "CASE-88";
const day = "2026-12-31";
const historyPath = "/api/v1/issues/CASE-88/events?after=2&order=asc&limit=100";

type Fixture = Parameters<Parameters<typeof withDailyLearningFixture>[0]>[0];

async function savedLearningAsk(fixture: Fixture, closed = false) {
  const target = {
    artifact: "891ed017-ac56-4ae6-9b40-65f4da98dd6b",
    project: "CASE",
    document: "spec-service.md",
    slug: "spec-service-md",
    baseVersion: 1,
    source: "dispatch://CASE-24/comment/331ed017-ac56-4ae6-9b40-65f4da98dd6b",
    words: `owner-proxy:${"b".repeat(64)}`,
  };
  const plan = {
    day,
    issue,
    edits: [
      {
        ...target,
        block: "d4176b19-2a0a-46d8-94cc-000000000000",
        old: original,
        text: "Restore from backup before switching traffic.",
      },
      {
        ...target,
        block: "d4176b19-2a0a-46d8-94cc-000000000001",
        old: untouched,
        text: secondEdit,
      },
    ],
    drafts: [],
    sourceIds: [],
  };
  const [batch] = dailyBatches(plan, owner, []) ?? [];
  if (!batch) throw new Error("Expected a learning batch");
  await fixture.record({
    type: "learning_day",
    state: "final",
    item: "dispatch://owner-proxy/daily-learning",
    mode: "shadow",
    arrived: `${day}T00:10:00.000Z`,
    revision: day,
    day,
    learning_owner: owner,
    learning_issue: issue,
    edits: plan.edits,
    draft_edits: [],
  });
  const opened = await fixture.request(`/api/v1/issues/${issue}/asks`, {
    key: batch.write.key,
    body: { question: batch.question, options: batch.options, asked_of: owner, multiple: true },
  });
  expect(opened.status).toBe(201);
  const [ask] = (await fixture.read()).asks;
  if (!ask) throw new Error("Expected a saved learning ask");
  const ref = `dispatch://${issue}/ask/${ask.id}`;
  const batchRow = { type: "learning_batch", batch_key: batch.write.key, learning_issue: issue };
  await fixture.record({ ...batchRow, state: "asking", session: "fixture-contract" });
  await fixture.record({
    ...batchRow,
    state: "open",
    ask_id: ask.id,
    ask_ref: ref,
    opened_event_id: 341,
  });
  if (closed) {
    await fixture.answer([], "Leave both paragraphs as written.");
    await fixture.record({
      ...batchRow,
      state: "answer",
      answer: { selected: [], answer_event_id: 701 },
    });
    await fixture.record({ ...batchRow, state: "closed" });
  }
  return { id: ask.id, ref };
}

test("a newer owner answer in the saved ask history leaves the batch eligible", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const ask = await savedLearningAsk(fixture, true);
    const before = await fixture.read();
    const askPath = `/api/v1/asks/${ask.id}`;
    await fixture.answer(["Edit 1"], "Apply the first edit.", "changed owner answer");
    await fixture.update({
      replaceAnswerOnHistoryRead: {
        path: historyPath,
        askId: ask.id,
        answer: {
          user: "owner@example.test",
          text: "Apply only the second edit.",
          selected: ["Edit 2"],
          at: "2026-12-31T01:00:01Z",
        },
      },
    });

    const raced = await fixture.run("2026-12-31", "raced-answer", "2026-12-31T01:00:00.500Z");
    expect(raced.exitCode, raced.stderr).toBe(0);
    const racingState = await fixture.read();
    const routes = (racingState.requests ?? [])
      .slice(before.requests?.length ?? 0)
      .map(({ argv }) => argv.at(-1));
    const askRead = routes.indexOf(askPath);
    expect(askRead).toBeGreaterThanOrEqual(0);
    expect(routes.indexOf(historyPath)).toBeGreaterThan(askRead);
    expect(racingState.answers?.[ask.id]?.answer.selected).toEqual(["Edit 2"]);
    expect(racingState.paragraphs).toEqual([original, untouched]);
    expect(racingState.calls.filter((call) => /^POST .*\/edits$/.test(call))).toEqual([]);
    const racedRows = await fixture.rows();
    expect(racedRows.filter((row) => row.item === ask.ref && row.verdict)).toEqual([]);
    expect(
      racedRows
        .filter(({ type, state }) => type === "learning_batch" && state === "answer")
        .map(({ answer }) => answer)
    ).toEqual([{ selected: [], answer_event_id: 701 }]);
    expect(await fixture.reports()).toEqual([]);
    expect(JSON.parse(raced.stdout)).toMatchObject({ pending: 1, failures: 0 });

    const resumed = await fixture.run("2026-12-31", "new-answer", "2026-12-31T01:01:30Z");
    expect(resumed.exitCode, resumed.stderr).toBe(0);
    const settled = await fixture.read();
    expect(settled.paragraphs, resumed.stdout).toEqual([original, secondEdit]);
    expect(settled.calls.filter((call) => /^POST .*\/edits$/.test(call))).toHaveLength(1);
    expect((await fixture.rows()).filter((row) => row.item === ask.ref && row.verdict)).toEqual([]);
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        state: "answer",
        answer: { selected: ["Edit 2"], answer_event_id: 2701 },
      })
    );
  });
});

test.each(["missing event", "wrong ticks"])(
  "saved learning ask history with %s is terminal",
  async (fault) => {
    await withDailyLearningFixture(async (fixture) => {
      const ask = await savedLearningAsk(fixture);
      await fixture.answer(["Edit 1"], "Apply the first edit.", fault);
      const result = await fixture.run("2026-12-31", "unproved-answer", "2026-12-31T01:01:30Z");
      expect(result.exitCode, result.stderr).toBe(0);
      expect((await fixture.read()).calls.filter((call) => /^POST .*\/edits$/.test(call))).toEqual(
        []
      );
      const rows = await fixture.rows();
      expect(rows.filter((row) => row.item === ask.ref && row.verdict === "cannot_judge")).toEqual([
        expect.objectContaining({ required_read: `${historyPath} answer proof` }),
      ]);
      expect(rows).toContainEqual(
        expect.objectContaining({
          type: "learning_batch",
          state: "refused",
          required_read_failed: true,
        })
      );
      expect(await fixture.reports()).toHaveLength(1);
    });
  }
);
