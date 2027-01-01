import { expect, test } from "bun:test";
import { dailyBatches } from "../../../skills/owner-proxy/scripts/lib/learning-daily-batches.ts";
import type { DailyEdit } from "../../../skills/owner-proxy/scripts/lib/learning-daily-documents.ts";
import { withDailyLearningFixture } from "./fixtures/t7-daily-learning-native.ts";

const day = "2026-12-30";
const owner = "owner@example.test";
const issue = "CASE-88";
const artifact = "891ed017-ac56-4ae6-9b40-65f4da98dd6b";
const issueEvents = `/api/v1/issues/${issue}/events`;
const eventHead = `${issueEvents}?order=desc&limit=1`;
const firstPage = `${issueEvents}?after=0&order=asc&limit=100`;
const askList = `/api/v1/artifacts/${artifact}/asks?state=all`;
const edit: DailyEdit = {
  artifact,
  project: "CASE",
  document: "spec-service.md",
  slug: "spec-service-md",
  block: null,
  old: null,
  text: "Keep independent backups.",
  source: "dispatch://CASE-24",
  words: `owner-proxy:${"b".repeat(64)}`,
};

type Fixture = Parameters<Parameters<typeof withDailyLearningFixture>[0]>[0];

async function seedPlan(fixture: Fixture, plannedEdit: DailyEdit, destination?: string) {
  await fixture.record({
    type: "learning_day",
    day,
    item: "dispatch://owner-proxy/daily-learning",
    mode: "shadow",
    state: "final",
    arrived: `${day}T00:10:00.000Z`,
    revision: day,
    learning_owner: owner,
    ...(destination && { learning_issue: destination }),
    edits: [plannedEdit],
    draft_edits: [],
  });
}

function terminalNotice(verdict: Record<string, unknown> | undefined) {
  return expect.objectContaining({
    type: "report",
    failure: expect.objectContaining({
      type: "cannot_judge",
      key: verdict?.failure_key,
      item: verdict?.item,
      message: verdict?.cannot_judge_reason,
    }),
  });
}

test("a saved legacy ask whose list row omits its opening event gets a terminal read", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const [batch] =
      dailyBatches({ day, edits: [edit], drafts: [], sourceIds: [] }, owner, []) ?? [];
    if (!batch) throw new Error("Expected a legacy learning batch");
    const id = "861ed017-ac56-4ae6-9b40-000000000003";
    const author = { kind: "session", id: "previous-writer", proven: true };
    const ask = {
      id,
      author,
      kind: "question",
      asked_of: owner,
      issue_key: null,
      artifact_id: artifact,
      question: batch.question,
      options: batch.options,
      created_at: `${day}T00:09:00.100001Z`,
      seq: 2,
      state: "open",
      answer: null,
    };
    await fixture.update({ asks: [ask], events: [], modelFault: "empty" });
    await seedPlan(fixture, edit);
    await fixture.record({
      type: "learning_batch",
      state: "asking",
      batch_key: batch.write.key,
      session: author.id,
    });
    await fixture.record({
      type: "learning_batch",
      state: "receipt",
      batch_key: batch.write.key,
      ask_id: id,
      opened_event_id: null,
    });
    const result = await fixture.run("2026-12-31", "legacy-receipt-reader");
    expect(result.exitCode, result.stderr).toBe(0);
    const state = await fixture.read();
    expect(state.requests?.some(({ argv }) => argv.at(-1) === askList)).toBe(true);
    expect(state.posts).toEqual([]);
    const verdicts = (await fixture.rows()).filter(({ verdict }) => verdict === "cannot_judge");
    expect(verdicts).toEqual([
      expect.objectContaining({
        item: `dispatch://CASE/artifact/${artifact}/ask/${id}`,
        revision: batch.write.key,
        required_read: askList,
      }),
    ]);
    expect(await fixture.reports()).toEqual([terminalNotice(verdicts[0])]);
  });
});

test.each(["committed missing", "wrong session"])(
  "a confirmed ask write gets a terminal read for %s after scanning the issue log",
  async (fault) => {
    await withDailyLearningFixture(async (fixture) => {
      const missing = fault === "committed missing";
      await fixture.update({ faults: [fault], issueEventGap: missing ? 110 : 0 });
      await seedPlan(fixture, edit, issue);
      const result = await fixture.run();
      expect(result.exitCode, result.stderr).toBe(0);
      const before = await fixture.read();
      expect(before.posts).toHaveLength(1);
      expect(before.asks).toHaveLength(missing ? 0 : 1);
      const rows = await fixture.rows();
      expect(rows.filter(({ failure_key }) => failure_key === before.posts[0])).toEqual([
        expect.objectContaining({
          state: "committed_unattributed",
          failure_type: "dispatch_committed_unattributed",
          write_operation: "learning_daily_ask",
        }),
      ]);
      const verdicts = rows.filter(({ verdict }) => verdict === "cannot_judge");
      expect(verdicts).toEqual([
        expect.objectContaining({ item: `dispatch://${issue}`, revision: before.posts[0] }),
      ]);
      expect(verdicts[0]?.required_read).toContain(issueEvents);
      expect(before.requests?.some(({ argv }) => argv.at(-1) === eventHead)).toBe(true);
      expect(before.requests?.some(({ argv }) => argv.at(-1) === firstPage)).toBe(true);
      if (missing)
        expect(
          before.requests?.some(
            ({ argv }) => argv.at(-1) === `${issueEvents}?after=119&order=asc&limit=100`
          )
        ).toBe(true);
      const resumed = await fixture.run(undefined, "committed-ask-restart");
      expect(resumed.exitCode, resumed.stderr).toBe(0);
      expect((await fixture.read()).posts).toEqual(before.posts);
      expect((await fixture.rows()).filter(({ verdict }) => verdict === "cannot_judge")).toEqual(
        verdicts
      );
      expect(await fixture.reports()).toEqual([terminalNotice(verdicts[0])]);
    });
  }
);

test("a confirmed proposal write without its creator proof gets a terminal read", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ missingProposalCreator: true });
    const longEdit = { ...edit, text: `Keep replica group ${"🌕".repeat(17_000)} available.` };
    await seedPlan(fixture, longEdit, issue);
    const result = await fixture.run();
    expect(result.exitCode, result.stderr).toBe(0);
    const before = await fixture.read();
    expect(before.proposalPosts).toHaveLength(1);
    expect(before.proposals).toHaveLength(1);
    expect(before.asks).toEqual([]);
    const rows = await fixture.rows();
    const key = before.proposalPosts?.[0];
    expect(rows).toContainEqual(
      expect.objectContaining({ type: "learning_proposal", proposal_key: key, state: "receipt" })
    );
    expect(rows.filter(({ failure_key }) => failure_key === key)).toEqual([
      expect.objectContaining({
        state: "committed_unattributed",
        failure_type: "dispatch_committed_unattributed",
        write_operation: "learning_daily_proposal",
      }),
    ]);
    const verdicts = rows.filter(({ verdict }) => verdict === "cannot_judge");
    expect(verdicts).toEqual([
      expect.objectContaining({ item: `dispatch://${issue}`, revision: key }),
    ]);
    expect(verdicts[0]?.required_read).toContain(issueEvents);
    expect(before.requests?.some(({ argv }) => argv.at(-1) === eventHead)).toBe(true);
    expect(before.requests?.some(({ argv }) => argv.at(-1) === firstPage)).toBe(true);
    const resumed = await fixture.run(undefined, "committed-proposal-restart");
    expect(resumed.exitCode, resumed.stderr).toBe(0);
    expect((await fixture.read()).proposalPosts).toEqual(before.proposalPosts);
    expect((await fixture.rows()).filter(({ verdict }) => verdict === "cannot_judge")).toEqual(
      verdicts
    );
    expect(await fixture.reports()).toEqual([terminalNotice(verdicts[0])]);
  });
});

test("a confirmed reply without IDs recovers the ask with a proven opening", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ faults: ["null receipt"] });
    await seedPlan(fixture, edit, issue);
    const result = await fixture.run();
    expect(result.exitCode, result.stderr).toBe(0);
    const state = await fixture.read();
    expect(state.posts).toHaveLength(1);
    expect(state.asks).toHaveLength(1);
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({ type: "learning_batch", state: "open", ask_id: state.asks[0]?.id })
    );
    expect(await fixture.reports()).toEqual([]);
  });
});

test("an uncertain ask write can retry after a complete read proves absence", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ faults: ["in_flight"] });
    await seedPlan(fixture, edit, issue);
    const attempt = await fixture.run();
    expect(attempt.exitCode, attempt.stderr).toBe(0);
    const interrupted = await fixture.read();
    expect(interrupted.posts).toHaveLength(1);
    expect(interrupted.asks).toHaveLength(0);
    const resumed = await fixture.run(undefined, "uncertain-ask-restart");
    expect(resumed.exitCode, resumed.stderr).toBe(0);
    const state = await fixture.read();
    expect(state.posts).toEqual([...interrupted.posts, interrupted.posts[0]]);
    expect(state.asks).toHaveLength(1);
    expect(
      state.requests
        ?.slice(interrupted.requests?.length)
        .some(({ argv }) => argv.at(-1) === eventHead)
    ).toBe(true);
    expect(await fixture.reports()).toEqual([]);
  });
});
