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
}, 50_000);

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
}, 30_000);

test("daily learning retries an interrupted create and KEY_IN_FLIGHT with one key", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ faults: ["before post", "in_flight"] });
    const beforePost = await fixture.run();
    expect(beforePost.exitCode).not.toBe(0);
    expect((await fixture.read()).posts).toEqual([]);
    const checkpoint = (await fixture.rows()).find(
      (row) => row.type === "learning_batch" && row.state === "asking"
    );
    const key = checkpoint?.batch_key;
    if (typeof key !== "string")
      throw new Error("The fixture did not record the ask checkpoint key");
    expect(checkpoint).toMatchObject({ session: "first-session" });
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
}, 50_000);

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
    expect(await fixture.holds([slug, uuid, other], true)).toEqual({
      held: [true, true, false],
      generated: [id],
    });
  });
}, 30_000);

test.each([
  "missing event",
  "delegated event",
  "delegated answer",
  "wrong ticks",
  "changed answer choices",
])(
  "daily learning refuses an unproved owner selection with %s",
  async (fault) => {
    await withDailyLearningFixture(async (fixture) => {
      await fixture.run();
      expect((await fixture.read()).asks).toHaveLength(1);
      await fixture.answer(["Edit 1"], "Apply this.", fault);
      await fixture.run(undefined, "next-session");
      const { calls, edits } = await fixture.read();
      expect(calls.some((call) => call.startsWith("POST ") && call.endsWith("/edits"))).toBe(false);
      expect(edits).toEqual([]);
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

test("daily learning runs on a due day with no review receipt", async () => {
  await withDailyLearningFixture(
    async (fixture) => {
      expect(await fixture.scheduledLearning("2026-12-30T00:00:00Z")).toEqual([
        expect.objectContaining({ reason: "learning", revision: "2026-12-30" }),
      ]);
      const result = await fixture.run();
      expect(result.exitCode, result.stderr).toBe(0);
      expect((await fixture.rows()).filter(({ type }) => type === "daily_review")).toEqual([]);
      expect((await fixture.read()).asks).toHaveLength(1);
    },
    "propose",
    false,
    false
  );
}, 30_000);

test("daily learning consumes decisions only through the captured event ID", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const first = { id: 12, at: "2026-12-29T23:00:00Z", text: "First source decision." };
    const late = {
      id: 13,
      at: "2026-12-29T23:02:00Z",
      type: "message.answered" as const,
      excerpt: "Verify the replacement.",
      text: "Verify the replacement.\n\nThe backup must restore before traffic moves.",
    };
    const comment = {
      id: 14,
      at: "2026-12-29T23:03:00Z",
      type: "comment.answered" as const,
      text: "Keep a verified fallback.",
    };
    const unscoped = {
      id: 15,
      at: "2026-12-29T23:04:00Z",
      type: "message.answered" as const,
      issue: null,
      text: "This reply belongs to a private conversation.",
    };
    await fixture.update({
      events: [first],
      eventsAfterHead: [late, comment, unscoped],
      modelFault: "empty",
    });
    await fixture.run();
    expect((await fixture.read()).modelInputs).toEqual([[first.text]]);
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "learning_day",
        day: "2026-12-30",
        source_cursor: 12,
      })
    );
    const review = "A review decision observed after the first read.";
    await fixture.recordReview(review, "2026-12-29T23:01:00Z", 143);
    await fixture.run("2026-12-31", "next-session");
    const { modelInputs: inputs, modelLinks: links } = await fixture.read();
    expect(inputs).toHaveLength(2);
    expect(inputs?.[1]?.slice().sort()).toEqual([late.text, comment.text, review].sort());
    expect(links?.[1]).toEqual(
      expect.arrayContaining([
        "dispatch://CASE-24/message/331ed017-ac56-4ae6-9b40-000000000013",
        "dispatch://CASE-24/comment/331ed017-ac56-4ae6-9b40-000000000014",
      ])
    );
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "learning_day",
        day: "2026-12-31",
        source_cursor: 15,
      })
    );
    await fixture.run("2027-01-01", "another-session");
    expect((await fixture.read()).modelInputs).toEqual(inputs);
  });
}, 30_000);

test("daily learning leaves its event cursor unchanged after a partial read", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const first = { id: 12, at: "2026-12-29T23:00:00Z", text: "Completed source decision." };
    const next = { id: 17, at: "2026-12-30T23:00:00Z", text: "Decision in the short first page." };
    const end = { id: 25, at: "2026-12-30T23:01:00Z", text: "Decision at the captured boundary." };
    await fixture.update({ events: [first], modelFault: "empty" });
    await fixture.run();
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "learning_day",
        day: "2026-12-30",
        source_cursor: 12,
      })
    );
    await fixture.update({ events: [first, next, end], truncateAscendingPage: true });
    await fixture.run("2026-12-31", "paused-reader");
    expect(
      (await fixture.rows()).filter(
        ({ type, day }) => type === "learning_day" && day === "2026-12-31"
      )
    ).toEqual([]);
    expect((await fixture.read()).modelInputs).toEqual([[first.text]]);
    await fixture.update({ truncateAscendingPage: false });
    await fixture.run("2026-12-31", "resumed-reader");
    expect((await fixture.read()).modelInputs).toEqual([[first.text], [next.text, end.text]]);
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "learning_day",
        day: "2026-12-31",
        source_cursor: 25,
      })
    );
  });
}, 30_000);

test("daily learning retains a decision when another project is readable", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const healthy = {
      id: 12,
      at: "2026-12-29T23:00:00Z",
      text: "Verify the replica before moving a service.",
    };
    const deferred = {
      id: 13,
      at: "2026-12-29T23:01:00Z",
      text: "Recover an offline copy before removing it.",
      project: "OTHER",
    };
    await fixture.update({ events: [healthy, deferred], unreadableProject: "OTHER" });
    await fixture.run();
    const first = await fixture.read();
    expect(first.asks).toHaveLength(1);
    expect(first.asks[0]?.options[0]?.description).toContain("in CASE");
    expect(
      (await fixture.rows()).find(({ type }) => type === "learning_day")?.source_cursor
    ).toBeUndefined();
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "report",
        failure_type: "learning_daily_failed",
      })
    );
    await fixture.update({ unreadableProject: undefined });
    await fixture.run("2026-12-31", "recovered-project-reader");
    const second = await fixture.read();
    expect(second.modelInputs).toEqual([[healthy.text], [deferred.text]]);
    expect(second.asks).toHaveLength(2);
    expect(second.asks[1]?.options[0]?.description).toContain("in OTHER");
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "learning_day",
        day: "2026-12-31",
        source_cursor: 13,
      })
    );
  });
}, 30_000);

test("daily learning keeps another project moving when a pending own ask is unreadable", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const first = {
      id: 12,
      at: "2026-12-29T23:00:00Z",
      text: "Keep the fallback replica available.",
    };
    await fixture.update({ events: [first], faults: ["commit then die"] });
    expect((await fixture.run()).exitCode).not.toBe(0);
    const interrupted = await fixture.read();
    expect(interrupted.asks).toHaveLength(1);
    const reply = {
      id: 13,
      at: "2026-12-30T23:00:00Z",
      type: "comment.answered" as const,
      issue: null,
      artifact: "891ed017-ac56-4ae6-9b40-65f4da98dd6b",
      ask: interrupted.asks[0].id,
      text: "Administrative reply on the learning ask.",
    };
    const independent = {
      id: 14,
      at: "2026-12-30T23:01:00Z",
      project: "OTHER",
      text: "Preserve a restore point during upgrades.",
    };
    await fixture.update({ events: [first, reply, independent], unreadableAsks: "CASE" });
    await fixture.run("2026-12-31", "pending-ask-reader");
    const resumed = await fixture.read();
    expect(resumed.posts.slice(0, 2)).toEqual([interrupted.posts[0], interrupted.posts[0]]);
    expect(resumed.modelInputs).toEqual([[first.text], [independent.text]]);
    expect(resumed.asks).toHaveLength(2);
    expect(resumed.asks[1]?.options[0]?.description).toContain("in OTHER");
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "learning_day",
        day: "2026-12-31",
        source_cursor: 12,
      })
    );
  });
}, 30_000);

test("daily learning asks again for a stale approved paragraph and keeps an unselected edit rejected", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.run();
    expect((await fixture.read()).asks[0]?.options).toHaveLength(2);
    await fixture.answer(["Edit 1"], "Only the first edit.");
    await fixture.update({
      paragraphs: ["Use the owner's revised cutover order.", "Keep the last healthy replica."],
    });
    await fixture.run("2026-12-31", "resumed-proposal");
    const { asks, edits } = await fixture.read();
    expect(edits).toEqual([]);
    expect(asks).toHaveLength(2);
    expect(asks[1]?.options).toEqual([
      expect.objectContaining({
        label: "Edit 1",
        description: expect.stringContaining(
          "Old: Use the owner's revised cutover order.\n\nNew: Restore from backup before switching traffic."
        ),
      }),
    ]);
    await fixture.answer(["Edit 1"], "Apply to that revised line.", undefined, 1);
    await fixture.run("2026-12-31", "fresh-approval");
    expect((await fixture.read()).edits).toEqual([
      {
        op: "replace",
        find: "Use the owner's revised cutover order.",
        with: "Restore from backup before switching traffic.",
      },
    ]);
    expect((await fixture.read()).asks).toHaveLength(2);
    const text = "Require restore checks before moving traffic or deleting a replica.";
    await fixture.update({
      events: [
        { id: 12, at: "2026-12-29T23:00:00Z", text },
        { id: 13, at: "2026-12-31T23:00:00Z", text },
      ],
    });
    await fixture.run("2027-01-01", "revisit-rejected-words");
    expect((await fixture.read()).modelInputs).toEqual([[text], [text]]);
    expect((await fixture.read()).asks).toHaveLength(2);
  });
}, 30_000);

test("daily learning verifies its immutable approved version after a later owner edit", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const later = "The owner clarified the cutover after approving the edit.";
    await fixture.run();
    await fixture.answer(["Edit 1"], "Approved.");
    await fixture.update({ laterOwnerText: later });
    await fixture.run(undefined, "next-session");
    const state = await fixture.read();
    expect(state.paragraphs[0]).toBe(later);
    expect(state.versions).toEqual([
      expect.objectContaining({
        number: 2,
        markdown: expect.stringContaining("Restore from backup before switching traffic."),
      }),
      expect.objectContaining({ number: 3, markdown: expect.stringContaining(later) }),
    ]);
    expect(state.historyReads ?? []).toContain("2026-12-31T01:01:00Z");
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "learning_edit",
        state: "applied",
        version: 2,
        block: "d4176b19-2a0a-46d8-94cc-000000000000",
      })
    );
  });
}, 30_000);

test("daily learning rejects a receipt whose immutable version does not contain the approved edit", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.run();
    await fixture.answer(["Edit 1"], "Approved.");
    await fixture.update({
      wrongHistoricalBlock: true,
      laterOwnerText: "Restore from backup before switching traffic.",
    });
    await fixture.run(undefined, "next-session");
    expect((await fixture.read()).historyReads ?? []).toContain("2026-12-31T01:01:00Z");
    const rows = await fixture.rows();
    expect(rows.some(({ type, state }) => type === "learning_edit" && state === "applied")).toBe(
      false
    );
    expect(rows).toContainEqual(
      expect.objectContaining({
        type: "report",
        state: "committed_unattributed",
        write_operation: "learning_daily_edit",
      })
    );
  });
}, 30_000);

test("daily learning leaves its pending own ask with the owner after restart while off", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ faults: ["commit then die"] });
    await fixture.run();
    const [{ id }] = (await fixture.read()).asks;
    await fixture.disableLearning();
    const reply = await fixture.run(undefined, "restarted-disabled");
    expect(JSON.parse(reply.stdout)).toMatchObject({ state: "off" });
    const { held } = await fixture.holds([
      `dispatch://CASE/artifact/spec-service-md/ask/${id}`,
      `dispatch://CASE/artifact/891ed017-ac56-4ae6-9b40-65f4da98dd6b/ask/${id}`,
      "dispatch://CASE/artifact/spec-service-md/ask/861ed017-ac56-4ae6-9b40-000000000999",
    ]);
    expect(held).toEqual([true, true, false]);
    expect((await fixture.read()).posts).toHaveLength(1);
  });
}, 30_000);
