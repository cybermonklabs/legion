import { expect, test } from "bun:test";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  type DailyPlan,
  dailyBatches,
} from "../../../skills/owner-proxy/scripts/lib/learning-daily-batches.ts";
import { proposalKey } from "../../../skills/owner-proxy/scripts/lib/learning-daily-proposals.ts";
import { withDailyLearningFixture } from "./fixtures/t7-daily-learning-native.ts";

const original = "Restore from backup after switching traffic.";
const firstEdit = "Restore from backup before switching traffic.";
const untouched = "Keep the last healthy replica.";
const secondEdit = "Wait for a replica restore before deleting it.";
const unselected = "Leave the spare replica running.";

test.each([
  ["a direct replacement applies only its ticks", "changed owner answer", [firstEdit, secondEdit]],
  ["an unjoined replacement authorizes no edits", "unjoined replacement", [original, untouched]],
] as const)("daily learning after a token answer %s", async (_name, replacement, expected) => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ paragraphs: [original, untouched, unselected] });
    expect((await fixture.run()).exitCode).toBe(0);
    expect((await fixture.read()).asks[0]?.options.map(({ label }) => label)).toEqual([
      "Edit 1",
      "Edit 2",
      "Edit 3",
    ]);
    await fixture.answer(["Edit 1"], "Token answer", "delegated answer");
    expect((await fixture.run("2026-12-31", "token-reader")).exitCode).toBe(0);
    expect((await fixture.read()).edits).toEqual([]);

    await fixture.answer(["Edit 1", "Edit 2"], "Owner answer", replacement);
    if (replacement === "changed owner answer") {
      await fixture.update({ faults: ["before post"] });
      expect((await fixture.run("2026-12-31", "interrupted-edit")).exitCode).not.toBe(0);
      const interrupted = await fixture.read();
      expect(interrupted.edits).toEqual([]);
      expect(interrupted.calls.filter((call) => /^POST .*\/edits$/.test(call))).toEqual([]);
    }
    const result = await fixture.run("2026-12-31", "replacement-reader");
    expect(result.exitCode, result.stderr).toBe(0);
    expect((await fixture.read()).paragraphs).toEqual([...expected, unselected]);
  });
});

test("daily learning checks the latest owner selection before each edit POST", async () => {
  await withDailyLearningFixture(async (fixture) => {
    expect((await fixture.run()).exitCode).toBe(0);
    await fixture.answer(["Edit 1", "Edit 2"], "Apply both edits");
    await fixture.update({ withdrawAfterFirstEdit: ["Edit 1"] });
    const result = await fixture.run("2026-12-31", "selection-recheck");
    expect(result.exitCode, result.stderr).toBe(0);
    const state = await fixture.read();
    const [ask] = state.asks;
    expect(state.answers?.[ask.id]?.answer.selected).toEqual(["Edit 1"]);
    expect(state.calls.filter((call) => /^POST .*\/edits$/.test(call))).toHaveLength(1);
    expect(state.paragraphs).toEqual([firstEdit, untouched]);
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({ type: "learning_edit", state: "applied", version: 2 })
    );
  });
});

test("daily learning offers the deselected edit as a separate revert and applies a newly selected tick", async () => {
  await withDailyLearningFixture(async (fixture) => {
    expect((await fixture.run()).exitCode).toBe(0);
    await fixture.answer(["Edit 1"], "Apply the first edit");
    expect((await fixture.run("2026-12-31", "initial-answer")).exitCode).toBe(0);
    expect((await fixture.read()).paragraphs).toEqual([firstEdit, untouched]);

    await fixture.answer(["Edit 2"], "Change which edit applies", "changed owner answer");
    const reconsidered = await fixture.run("2027-01-01", "revised-answer");
    expect(reconsidered.exitCode, reconsidered.stderr).toBe(0);
    const offered = await fixture.read();
    expect(offered.paragraphs).toEqual([firstEdit, secondEdit]);
    expect(offered.asks).toHaveLength(2);
    expect(offered.asks[1]?.options).toMatchObject([
      {
        label: "Edit 1",
        description: expect.stringContaining(
          `Revert this previously applied edit.\n\nDocument spec-service.md in CASE\nSlug: spec-service-md\nTarget: dispatch://CASE/artifact/891ed017-ac56-4ae6-9b40-65f4da98dd6b@v2#b-d4176b19-2a0a-46d8-94cc-000000000000\n\nOld: "${firstEdit}"\nNew: "${original}"`
        ),
      },
    ]);

    await fixture.answer(["Edit 1"], "Restore the original wording", undefined, 1);
    const reverted = await fixture.run("2027-01-01", "revert-answer", "2027-01-01T00:11:00Z");
    expect(reverted.exitCode, reverted.stderr).toBe(0);
    const final = await fixture.read();
    expect(final.paragraphs).toEqual([original, secondEdit]);
    expect(final.edits).toHaveLength(3);
    expect(final.asks).toHaveLength(2);
  });
});

test("daily learning follows up after reverting an inserted paragraph", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const inserted = "Keep one restored replica available for the traffic switch.";
    const block = "d4176b19-2a0a-46d8-94cc-000000000002";
    await fixture.update({ insertParagraph: inserted });
    const opened = await fixture.run();
    expect(opened.exitCode, opened.stderr).toBe(0);
    await fixture.answer(["Edit 1"], "Add the paragraph");
    const added = await fixture.run("2026-12-31", "insert-answer", "2026-12-31T01:01:30Z");
    expect(added.exitCode, added.stderr).toBe(0);
    expect((await fixture.read()).paragraphs).toEqual([original, untouched, inserted]);

    await fixture.update({ modelFault: "empty", noticeIssue: "CASE-99", noticeBlock: block });
    await fixture.answer([], "Withdraw the insertion", "changed owner answer");
    const offered = await fixture.run("2027-01-01", "revised-insert-answer");
    expect(offered.exitCode, offered.stderr).toBe(0);
    expect((await fixture.read()).asks[1]?.options[0]?.description).toContain(
      `Old: "${inserted}"\nNew: ""`
    );

    await fixture.answer(["Edit 1"], "Remove the paragraph", undefined, 1);
    const removed = await fixture.run("2027-01-01", "insert-revert", "2027-01-01T00:11:00Z");
    expect(removed.exitCode, removed.stderr).toBe(0);
    const final = await fixture.read();
    expect(final.paragraphs).toEqual([original, untouched]);
    expect(final.edits).toEqual([
      { op: "insert", after: "end", markdown: inserted },
      { op: "delete", block },
    ]);

    const previous =
      "dispatch://CASE/artifact/spec-service-md#b-d4176b19-2a0a-46d8-94cc-000000000002@v2";
    const references = `/api/v1/references?to=${encodeURIComponent(previous)}`;
    expect(final.requests?.some(({ argv }) => argv.includes(references))).toBe(true);
    expect(final.approvalRequests).toHaveLength(2);
    expect(final.approvalRequests?.at(-1)?.ask).toMatchObject({
      approval: { documents: [{ version: 3, requested_version: 3 }] },
    });
    expect(final.approvalRequests?.at(-1)?.summary.split("\n\n")[0]).toContain(inserted);
    expect(final.notices).toHaveLength(1);
    expect(final.notices?.[0]?.body).toContain(previous);
    expect(final.notices?.[0]).toMatchObject({ issue_key: "CASE-99" });
    expect(JSON.parse(removed.stdout)).toMatchObject({ pending: 0, failures: 0 });
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({ type: "learning_spec_notice_plan", complete: true })
    );
  });
});

test("saved learning proposals keep their original slug or UUID wording across a restart", () => {
  const owner = "owner@example.test";
  const day = "2026-12-30";
  const issue = "CASE-88";
  const id = "11111111-1111-4111-8111-111111111111";
  const plan: DailyPlan = {
    issue,
    day,
    drafts: [],
    sourceIds: [],
    edits: [
      {
        project: "CASE",
        artifact: "891ed017-ac56-4ae6-9b40-65f4da98dd6b",
        document: "spec-service.md",
        slug: "spec-service-md",
        baseVersion: 1,
        block: "paragraph",
        old: "x".repeat(33_000),
        text: firstEdit,
        source: "dispatch://CASE-24",
        words: "Change the traffic migration order.",
      },
    ],
  };
  const prior = newEntry({
    type: "learning_proposal",
    kind: "proxy",
    session: "fixture-writer",
    actor: "agent:fixture-writer",
    proposal_key: proposalKey(owner, day, issue, 0),
    proposal_slug: "saved-proposal",
    proposal_id: id,
    proposal_writer: "fixture-writer",
    state: "fixed",
  });
  const modern = { ...prior, proposal_ref: `/api/v1/artifacts/${id}/versions/1?download=true` };
  expect(
    [prior, modern].map(
      (record) => dailyBatches(plan, owner, [record])?.[0]?.options[0]?.description.split("\n\n")[1]
    )
  ).toEqual([
    "[Exact proposed edit](dispatch://CASE-88/artifact/saved-proposal@v1)",
    "[Exact proposed edit](/api/v1/artifacts/11111111-1111-4111-8111-111111111111/versions/1?download=true)",
  ]);
});
