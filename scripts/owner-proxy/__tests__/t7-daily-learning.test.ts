import { expect, test } from "bun:test";
import { withDailyLearningFixture } from "./fixtures/t7-daily-learning-native.ts";

test("daily learning waits for the owner's selection before editing a spec", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const kickoff = await fixture.run();
    expect(kickoff.exitCode, kickoff.stderr).toBe(0);
    const pending = await fixture.read();
    expect(pending.asks).toHaveLength(1);
    expect(pending.asks[0]?.options.map(({ description }) => description)).toEqual([
      expect.stringContaining("Restore from backup after switching traffic."),
      expect.stringContaining("Wait for a replica restore before deleting it."),
    ]);
    expect(pending.edits).toEqual([]);
    await fixture.answer(["Edit 1"], "Edit 2");
    await fixture.update({ days: ["2026-12-31", "2026-12-30"] });
    const resumed = await fixture.run("2026-12-31", "next-session");
    expect(resumed.exitCode, resumed.stderr).toBe(0);
    expect((await fixture.read()).paragraphs).toEqual([
      "Restore from backup before switching traffic.",
      "Keep the last healthy replica.",
    ]);
    expect((await fixture.read()).edits).toEqual([
      {
        op: "replace",
        find: "Restore from backup after switching traffic.",
        with: "Restore from backup before switching traffic.",
      },
    ]);
    expect((await fixture.read()).asks).toHaveLength(1);
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "learning_edit",
        state: "applied",
        block: "d4176b19-2a0a-46d8-94cc-000000000000",
        version: 2,
      })
    );
  });
}, 30_000);

test("daily learning off makes no source reads, model calls, asks or edits", async () => {
  for (const mode of [null, "off"] as const) {
    await withDailyLearningFixture(async (fixture) => {
      const process = await fixture.run();
      expect(process.exitCode, process.stderr).toBe(0);
      expect((await fixture.read()).calls).toEqual([]);
    }, mode);
  }
}, 30_000);

test("daily learning schedules its required review with all verdict sources off", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const result = await fixture.wakeWithDailyReview();
    expect(result.wake).toBeNull();
    expect(result.work).toContainEqual(
      expect.objectContaining({
        reason: "review",
        item: "dispatch://owner-proxy/daily-review",
      })
    );
    expect((await fixture.read()).calls).toEqual([]);
  });
  await withDailyLearningFixture(async (fixture) => {
    expect((await fixture.wakeWithDailyReview()).work).toEqual([]);
    expect((await fixture.read()).calls).toEqual([]);
  }, "off");
});

test("daily learning retries an interrupted create and KEY_IN_FLIGHT with one key", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ faults: ["before post", "in_flight"] });
    const beforePost = await fixture.run();
    expect(beforePost.exitCode).not.toBe(0);
    expect((await fixture.read()).posts).toEqual([]);
    const checkpoint = (await fixture.rows()).find(
      (row) => row.type === "learning_batch" && row.state === "asking"
    );
    expect(checkpoint).toMatchObject({ session: "first-session", batch_key: expect.any(String) });
    const key = String(checkpoint?.batch_key);
    await fixture.run(undefined, "next-session");
    const resumed = await fixture.run(undefined, "last-session");
    expect(resumed.exitCode, resumed.stderr).toBe(0);
    await fixture.run(undefined, "last-session");
    const state = await fixture.read();
    expect(state.posts).toEqual([key, key]);
    expect(state.asks).toHaveLength(1);
    expect(state.asks[0]?.author.id).toBe("last-session");
    expect(state.edits).toEqual([]);
  });
}, 30_000);

test.each(["wrong key", "wrong session", "delegated writer", "wrong receipt", "committed missing"])(
  "daily learning records one unattributed commit for %s",
  async (fault) => {
    await withDailyLearningFixture(async (fixture) => {
      await fixture.update({ faults: [fault] });
      await fixture.run();
      await fixture.run(undefined, "next-session");
      const { posts, edits } = await fixture.read();
      expect(posts).toHaveLength(1);
      expect(edits).toEqual([]);
      const rows = await fixture.rows();
      expect(rows.some(({ type, state }) => type === "learning_batch" && state === "open")).toBe(
        false
      );
      const report = expect.objectContaining({
        type: "report",
        kind: "proxy",
        state: "committed_unattributed",
        failure_type: "dispatch_committed_unattributed",
        failure_key: posts[0],
      });
      expect(rows.filter(({ failure_key }) => failure_key === posts[0])).toEqual([report]);
      expect(
        (await fixture.reports()).filter(({ failure_key }) => failure_key === posts[0])
      ).toEqual([report]);
    });
  },
  30_000
);

test("daily learning reads back a committed ask without resending", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ faults: ["committed recovered"] });
    await fixture.run();
    await fixture.run(undefined, "next-session");
    expect((await fixture.read()).posts).toHaveLength(1);
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "learning_batch",
        state: "open",
        opened_event_id: 341,
      })
    );
    expect(await fixture.reports()).toEqual([]);
  });
}, 30_000);

test("daily learning holds a pending own ask under its artifact slug and UUID", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ faults: ["commit then die"] });
    const interrupted = await fixture.run();
    expect(interrupted.exitCode).not.toBe(0);
    const { asks, posts } = await fixture.read();
    expect(asks).toHaveLength(1);
    expect(posts).toHaveLength(1);
    const [{ id }] = asks;
    const slug = `dispatch://CASE/artifact/spec-service-md/ask/${id}`;
    const uuid = `dispatch://CASE/artifact/891ed017-ac56-4ae6-9b40-65f4da98dd6b/ask/${id}`;
    const other =
      "dispatch://CASE/artifact/spec-service-md/ask/861ed017-ac56-4ae6-9b40-000000000999";
    expect(await fixture.holds([slug, uuid, other])).toEqual([true, true, false]);
  });
}, 30_000);

test.each(["missing event", "delegated event", "wrong ticks"])(
  "daily learning refuses an unproved owner selection with %s",
  async (fault) => {
    await withDailyLearningFixture(async (fixture) => {
      await fixture.run();
      expect((await fixture.read()).asks).toHaveLength(1);
      await fixture.answer(["Edit 1"], "Apply this.", fault);
      await fixture.run(undefined, "next-session");
      expect((await fixture.read()).edits).toEqual([]);
      expect(
        (await fixture.rows()).some(
          ({ type, state }) => type === "learning_batch" && state === "answer"
        )
      ).toBe(false);
    });
  },
  30_000
);

test("daily learning leaves a stale approved paragraph alone and applies an independent tick", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.run();
    expect((await fixture.read()).asks).toHaveLength(1);
    await fixture.answer(["Edit 1", "Edit 2"], "Both.");
    await fixture.update({
      paragraphs: ["The owner revised the first paragraph.", "Keep the last healthy replica."],
    });
    await fixture.run(undefined, "next-session");
    expect((await fixture.read()).paragraphs).toEqual([
      "The owner revised the first paragraph.",
      "Wait for a replica restore before deleting it.",
    ]);
    expect((await fixture.read()).edits).toEqual([
      {
        op: "replace",
        find: "Keep the last healthy replica.",
        with: "Wait for a replica restore before deleting it.",
      },
    ]);
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({ type: "learning_edit", state: "stale" })
    );
  });
}, 30_000);

test("daily learning opens a second ask for the ninth edit", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({
      paragraphs: Array.from({ length: 9 }, (_, i) => `Keep replica group ${i} available.`),
    });
    const result = await fixture.run();
    expect(result.exitCode, result.stderr).toBe(0);
    const state = await fixture.read();
    expect(state.asks.map(({ options }) => options.length)).toEqual([8, 1]);
    expect(state.edits).toEqual([]);
  });
}, 30_000);

test.each(["malformed", "duplicate", "extra", "wrong source", "heading", "refusal"])(
  "daily learning leaves spec documents alone after %s model output",
  async (modelFault) => {
    await withDailyLearningFixture(async (fixture) => {
      await fixture.update({ modelFault });
      await fixture.run();
      const { calls, posts, edits } = await fixture.read();
      expect(calls).toContain("model");
      expect(posts).toEqual([]);
      expect(edits).toEqual([]);
      expect(await fixture.rows()).toContainEqual(
        expect.objectContaining({ type: "report", failure_type: "learning_daily_failed" })
      );
    });
  },
  30_000
);

test("daily learning replays legacy receipts without using old lines or publishing to old destinations", async () => {
  await withDailyLearningFixture(
    async (fixture) => {
      await fixture.update({ modelFault: "empty" });
      const before = await fixture.checkLegacy();
      const result = await fixture.run();
      expect(result.exitCode, result.stderr).toBe(0);
      const { edits, posts, calls } = await fixture.read();
      const after = await fixture.checkLegacy();
      expect(after).toEqual(before);
      expect(after.file).toBe("Keep deployments reversible.\n");
      expect(after.instructions).toMatchObject({ principles: { text: after.file } });
      expect(JSON.stringify(after.instructions)).not.toContain(
        "This legacy proposal would change the verdict."
      );
      expect(calls).toContain("model");
      expect(posts).toEqual([]);
      expect(calls.some((call) => call.startsWith("GitHub "))).toBe(false);
      expect(edits).toEqual([]);
    },
    "propose",
    true
  );
}, 30_000);
