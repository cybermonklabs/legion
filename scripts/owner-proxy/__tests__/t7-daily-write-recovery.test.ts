import { expect, test } from "bun:test";
import { withDailyLearningFixture } from "./fixtures/t7-daily-learning-native.ts";

for (const expired of [false, true]) {
  const day = expired ? "2026-12-31" : "2026-12-30";

  test(`recovers an existing ask with ${expired ? "an expired" : "a retained"} request key`, async () => {
    await withDailyLearningFixture(async (fixture) => {
      await fixture.update({ faults: ["commit then die"] });
      expect((await fixture.run()).exitCode).not.toBe(0);
      const interrupted = await fixture.read();
      expect(interrupted.asks).toHaveLength(1);
      expect(interrupted.posts).toHaveLength(1);
      if (expired) await fixture.update({ keysExpired: true });
      const resumed = await fixture.run(day, "restarted-writer");
      expect(resumed.exitCode, resumed.stderr).toBe(0);
      const recovered = await fixture.read();
      expect(recovered.posts).toEqual(interrupted.posts);
      expect(recovered.asks).toEqual(interrupted.asks);
      expect(await fixture.rows()).toContainEqual(
        expect.objectContaining({
          type: "learning_batch",
          state: "open",
          ask_id: recovered.asks[0]?.id,
        })
      );
    });
  });

  test(`uses a ${expired ? "new" : "retained"} request key only for an absent ask`, async () => {
    await withDailyLearningFixture(async (fixture) => {
      await fixture.update({ faults: ["in_flight"] });
      await fixture.run();
      const interrupted = await fixture.read();
      expect(interrupted.asks).toHaveLength(0);
      expect(interrupted.posts).toHaveLength(1);
      const resumed = await fixture.run(day, "restarted-writer");
      expect(resumed.exitCode, resumed.stderr).toBe(0);
      const delivered = await fixture.read();
      expect(delivered.posts).toHaveLength(2);
      expect(delivered.posts[0] === delivered.posts[1]).toBe(!expired);
      expect(delivered.asks).toHaveLength(1);
      expect(delivered.asks[0]?.question).toEndWith(
        `Owner proxy request key: ${interrupted.posts[0]}`
      );
      expect(await fixture.rows()).toContainEqual(
        expect.objectContaining({
          type: "learning_batch",
          state: "asking",
          batch_key: interrupted.posts[0],
          request_key: delivered.posts[1],
        })
      );
    });
  });
}

test("records a new asking timestamp before a question retry reuses its key", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const firstAt = "2026-12-30T00:10:00.000Z";
    const retryAt = "2026-12-30T00:11:00.000Z";
    const session = "same-question-writer";
    await fixture.update({ faults: ["transport lost"], questionPostAsking: [] });

    const first = await fixture.run(undefined, session, firstAt);
    expect(first.exitCode, first.stderr).toBe(0);
    const interrupted = await fixture.read();
    expect(interrupted.posts).toHaveLength(1);
    expect(interrupted.asks).toEqual([]);
    const [key] = interrupted.posts;
    expect(interrupted.questionPostAsking).toEqual([{ key, timestamps: [firstAt] }]);

    const retry = await fixture.run(undefined, session, retryAt);
    expect(retry.exitCode, retry.stderr).toBe(0);
    const delivered = await fixture.read();
    expect(delivered.posts).toEqual([key, key]);
    expect(delivered.asks).toHaveLength(1);
    expect(delivered.questionPostAsking).toEqual([
      { key, timestamps: [firstAt] },
      { key, timestamps: [firstAt, retryAt] },
    ]);
    const rows = (await fixture.rows()).filter(
      (row) => row.type === "learning_batch" && row.state === "asking" && row.batch_key === key
    );
    expect(rows.map(({ at, request_key }) => ({ at, request_key }))).toEqual([
      { at: firstAt, request_key: key },
      { at: retryAt, request_key: key },
    ]);
  });
});

test("an unreadable opening log leaves the ask pending and records one notice", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ faults: ["in_flight"] });
    await fixture.run();
    const interrupted = await fixture.read();
    expect(interrupted.posts).toHaveLength(1);
    expect(interrupted.asks).toHaveLength(0);
    await fixture.update({ unreadableAsks: "CASE" });
    await fixture.run(undefined, "first-unreadable-read");
    await fixture.run(undefined, "second-unreadable-read");
    expect((await fixture.read()).posts).toEqual(interrupted.posts);
    expect(
      (await fixture.reports()).filter(({ failure_key }) => failure_key === interrupted.posts[0])
    ).toEqual([
      expect.objectContaining({ state: "unknown", write_operation: "learning_daily_ask" }),
    ]);
    await fixture.update({ unreadableAsks: undefined });
    await fixture.run(undefined, "readable-restart");
    expect((await fixture.read()).posts).toEqual([...interrupted.posts, interrupted.posts[0]]);
    expect((await fixture.read()).asks).toHaveLength(1);
  });
});

test("an ask receipt with null IDs recovers by its proven writer", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ faults: ["null receipt"] });
    const run = await fixture.run();
    expect(run.exitCode, run.stderr).toBe(0);
    const state = await fixture.read();
    expect(state.posts).toHaveLength(1);
    expect(state.asks).toHaveLength(1);
    const rows = await fixture.rows();
    expect(rows).toContainEqual(
      expect.objectContaining({
        type: "learning_batch",
        state: "receipt",
        ask_id: null,
        opened_event_id: null,
      })
    );
    expect(rows).toContainEqual(
      expect.objectContaining({ type: "learning_batch", state: "open", ask_id: state.asks[0]?.id })
    );
    expect(await fixture.reports()).toEqual([]);
  });
});

const editPost = "POST /api/v1/artifacts/891ed017-ac56-4ae6-9b40-65f4da98dd6b/edits";

test("recovers a committed edit after a lost reply and expired key", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.run();
    await fixture.answer(["Edit 1"], "Apply the first edit.");
    await fixture.update({ editFaults: ["commit then die"] });
    expect((await fixture.run(undefined, "original-editor")).exitCode).not.toBe(0);
    const interrupted = await fixture.read();
    expect(interrupted.edits).toHaveLength(1);
    expect(interrupted.calls.filter((call) => call === editPost)).toHaveLength(1);
    await fixture.update({ keysExpired: true });
    const run = await fixture.run("2026-12-31", "restarted-editor");
    expect(run.exitCode, run.stderr).toBe(0);
    const recovered = await fixture.read();
    expect(recovered.calls.filter((call) => call === editPost)).toHaveLength(1);
    expect(recovered.edits).toEqual(interrupted.edits);
    expect(recovered.approvalRequests).toHaveLength(1);
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({ type: "learning_edit", state: "applied", version: 2 })
    );
  });
});

test("reads back a version before recording a retry precondition refusal as stale", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.run();
    await fixture.answer(["Edit 1"], "Apply the first edit.");
    await fixture.update({ editFaults: ["in_flight", "commit then refuse"] });
    await fixture.run(undefined, "original-editor");
    expect((await fixture.read()).edits).toHaveLength(0);
    const run = await fixture.run(undefined, "restarted-editor", "2026-12-30T00:11:00.000Z");
    expect(run.exitCode, run.stderr).toBe(0);
    const recovered = await fixture.read();
    expect(recovered.calls.filter((call) => call === editPost)).toHaveLength(2);
    expect(recovered.edits).toHaveLength(1);
    expect(recovered.approvalRequests).toHaveLength(1);
    const rows = (await fixture.rows()).filter(({ type }) => type === "learning_edit");
    expect(rows).toContainEqual(expect.objectContaining({ state: "applied", version: 2 }));
    expect(rows.some(({ state }) => state === "stale")).toBe(false);
    const restarted = await fixture.run(undefined, "third-editor", "2026-12-30T00:12:00.000Z");
    expect(restarted.exitCode, restarted.stderr).toBe(0);
    const replay = await fixture.read();
    expect(replay.calls.filter((call) => call === editPost)).toHaveLength(2);
    expect(replay.approvalRequests).toHaveLength(1);
  });
});

test("a proposal without its creator proof waits and recovers the same document", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({
      paragraphs: [`Keep replica group ${"🌕".repeat(17_000)} available.`],
      proposalFaults: ["commit then die"],
    });
    expect((await fixture.run()).exitCode).not.toBe(0);
    const interrupted = await fixture.read();
    expect(interrupted.proposals).toHaveLength(1);
    expect(interrupted.proposalPosts).toHaveLength(1);
    await fixture.update({ missingProposalCreator: true });
    await fixture.run(undefined, "creator-missing");
    const unreadable = await fixture.read();
    expect(unreadable.proposalPosts).toEqual(interrupted.proposalPosts);
    expect(unreadable.asks).toHaveLength(0);
    expect(await fixture.reports()).toEqual([
      expect.objectContaining({ state: "unknown", write_operation: "learning_daily_proposal" }),
    ]);
    await fixture.update({ missingProposalCreator: false });
    const resumed = await fixture.run(undefined, "creator-visible");
    expect(resumed.exitCode, resumed.stderr).toBe(0);
    const recovered = await fixture.read();
    expect(recovered.proposalPosts).toEqual(interrupted.proposalPosts);
    expect(recovered.proposals).toEqual(interrupted.proposals);
    expect(recovered.asks).toHaveLength(1);
  });
});
