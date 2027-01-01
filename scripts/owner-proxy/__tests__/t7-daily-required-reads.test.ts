import { expect, test } from "bun:test";
import { dailyBatches } from "../../../skills/owner-proxy/scripts/lib/learning-daily-batches.ts";
import { withDailyLearningFixture } from "./fixtures/t7-daily-learning-native.ts";

const first = { id: 12, at: "2026-12-29T23:00:00Z", text: "Keep the fallback replica available." };
const missingOpening = "/api/v1/issues/CASE-88/events?after=0&order=asc&limit=100";

test.each([200, 404] as const)(
  "a saved learning ask returning HTTP %s settles independently of new work",
  async (status) => {
    await withDailyLearningFixture(async (fixture) => {
      await fixture.update({ events: [first] });
      const kickoff = await fixture.run();
      expect(kickoff.exitCode, kickoff.stderr).toBe(0);
      const [ask] = (await fixture.read()).asks;
      if (!ask) throw new Error("Expected a saved learning ask");
      await fixture.answer(["Edit 1"], "Apply the first edit.");
      const path = `/api/v1/asks/${ask.id}`;
      const before = (await fixture.read()).requests?.length ?? 0;
      const independent = "Keep a separate restore point in the other project.";
      await fixture.update({
        ...(status === 404 && { missingRead: { path } }),
        events: [
          first,
          { id: 13, at: "2026-12-30T23:00:00Z", text: independent, project: "OTHER" },
        ],
        modelFault: "empty",
      });
      const result = await fixture.run("2026-12-31", "saved-ask-read", "2026-12-31T01:01:30Z");
      expect(result.exitCode, result.stderr).toBe(0);
      const state = await fixture.read();
      expect(state.requests?.slice(before).some(({ argv }) => argv.at(-1) === path)).toBe(true);
      expect(state.modelInputs?.at(-1)).toContain(independent);
      expect(state.edits).toHaveLength(status === 200 ? 1 : 0);
      const rows = await fixture.rows();
      const verdicts = rows.filter(({ verdict }) => verdict === "cannot_judge");
      const reports = rows.filter(({ failure_type }) => failure_type === "cannot_judge");
      if (status === 404) {
        expect(verdicts).toEqual([
          expect.objectContaining({
            item: `dispatch://CASE-88/ask/${ask.id}`,
            required_read: path,
          }),
        ]);
        expect(reports).toEqual([
          expect.objectContaining({ failure_key: verdicts[0]?.failure_key }),
        ]);
      } else {
        expect(verdicts).toEqual([]);
        expect(reports).toEqual([]);
      }
    });
  }
);

test("a missing own-ask opening log releases the next cursor and keeps another decision", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ events: [first], faults: ["commit then die"] });
    expect((await fixture.run()).exitCode).not.toBe(0);
    const saved = await fixture.read();
    if (!saved.asks[0]) throw new Error("Expected an interrupted learning ask create");
    expect(saved.posts).toHaveLength(1);
    const independent = "Check a different restore point before deployment.";
    await fixture.update({
      modelFault: "empty",
      missingRead: { path: missingOpening },
      events: [first, { id: 14, at: "2026-12-30T23:01:00Z", text: independent }],
    });
    const result = await fixture.run("2026-12-31", "next-day");
    expect(result.exitCode, result.stderr).toBe(0);
    const resumed = await fixture.read();
    expect(
      resumed.requests
        ?.slice(saved.requests?.length)
        .some(({ argv }) => argv.at(-1) === missingOpening)
    ).toBe(true);
    expect(resumed.posts).toEqual(saved.posts);
    expect(resumed.modelInputs?.at(-1)).toEqual([independent]);
    const rows = await fixture.rows();
    expect(rows).toContainEqual(
      expect.objectContaining({
        type: "learning_day",
        day: "2026-12-31",
        source_cursor: 14,
      })
    );
    const verdicts = rows.filter(({ verdict }) => verdict === "cannot_judge");
    expect(verdicts).toEqual([
      expect.objectContaining({ item: "dispatch://CASE-88", required_read: missingOpening }),
    ]);
    expect(rows.filter(({ failure_type }) => failure_type === "cannot_judge")).toEqual([
      expect.objectContaining({ failure_key: verdicts[0]?.failure_key }),
    ]);
  });
});

test("a required qualification read answers cannot judge instead of returning limits", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const edits = [
      {
        artifact: "891ed017-ac56-4ae6-9b40-65f4da98dd6b",
        project: "CASE",
        document: "spec-service.md",
        slug: "spec-service-md",
        block: null,
        old: null,
        text: "Keep independent backups.",
        source: "dispatch://CASE-24",
        words: `owner-proxy:${"b".repeat(64)}`,
      },
    ];
    const owner = "owner@example.test";
    const day = "2026-12-30";
    const issue = "CASE-88";
    const [batch] = dailyBatches({ day, issue, edits, drafts: [], sourceIds: [] }, owner, []) ?? [];
    if (!batch) throw new Error("Expected a learning batch");
    await fixture.record({
      type: "learning_day",
      item: "dispatch://owner-proxy/daily-learning",
      mode: "shadow",
      state: "final",
      day,
      arrived: `${day}T00:10:00.000Z`,
      revision: day,
      learning_owner: owner,
      learning_issue: issue,
      edits,
      draft_edits: [],
    });
    await fixture.record({
      type: "learning_batch",
      state: "asking",
      batch_key: batch.write.key,
      learning_issue: issue,
    });
    const item = "dispatch://CASE-24/ask/91465b29-8b2e-482b-b73f-e510c48a1bd7";
    expect(await fixture.qualify(item)).toEqual({ generated: [], disagreements: {} });
    const before = (await fixture.read()).requests?.length ?? 0;
    await fixture.update({ missingRead: { path: missingOpening, once: true } });
    const judged = await fixture.qualifyThroughJudge(item);
    const reads = (await fixture.read()).requests?.slice(before) ?? [];
    expect(reads.some(({ argv }) => argv.at(-1) === missingOpening)).toBe(true);
    expect(judged.exitCode, judged.stderr).toBe(0);
    expect(judged.decisionRequest).toBe(false);
    expect(
      (await fixture.rows()).filter(({ type, item: ref }) => type === "verdict" && ref === item)
    ).toEqual([
      expect.objectContaining({
        verdict: "cannot_judge",
        cannot_judge_reason: `Dispatch answered 404 for ${missingOpening}`,
      }),
    ]);
  });
});
