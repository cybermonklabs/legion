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
    expect((await fixture.read()).asks).toEqual(pending.asks);
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "learning_edit",
        state: "applied",
        block: "d4176b19-2a0a-46d8-94cc-000000000000",
        version: 2,
      })
    );
  });
});

test.each([
  ["missing", null],
  ["file", "file:/private-report.jsonl"],
] as const)(
  "daily learning rejects a %s issue destination before reading sources",
  async (_name, learningTo) => {
    await withDailyLearningFixture(
      async (fixture) => {
        const disabled = await fixture.run();
        expect(disabled.exitCode, disabled.stderr || disabled.stdout).toBe(0);
        expect(JSON.parse(disabled.stdout)).toMatchObject({ state: "off" });
        expect((await fixture.read()).calls).toEqual([]);
      },
      "off",
      false,
      true,
      { learningTo }
    );
    await withDailyLearningFixture(
      async (fixture) => {
        const result = await fixture.run();
        expect(result.exitCode).toBe(1);
        expect(result.stderr).toBe("");
        expect(JSON.parse(result.stdout)).toEqual({
          error: expect.stringMatching(
            /\/proxy\.yaml: learning: propose requires learning_to to name a Dispatch issue$/
          ),
        });
        expect((await fixture.read()).calls).toEqual([]);
      },
      "propose",
      false,
      true,
      { learningTo }
    );
  }
);

test("daily learning opens on learning_to when report_to names another issue", async () => {
  await withDailyLearningFixture(
    async (fixture) => {
      const result = await fixture.run();
      expect(result.exitCode, result.stderr).toBe(0);
      const state = await fixture.read();
      expect(state.asks).toEqual([
        expect.objectContaining({ issue_key: "CASE-88", artifact_id: null }),
      ]);
      expect(state.calls).toContain("POST /api/v1/issues/CASE-88/asks");
      expect(state.calls).not.toContain("POST /api/v1/issues/CASE-99/asks");
      expect(state.calls.filter((call) => call.startsWith("POST "))).toHaveLength(1);
    },
    "propose",
    false,
    true,
    { learningTo: "CASE-88", reportTo: "dispatch://CASE-99" }
  );
});

test("daily learning reads the recorded issue receipt and direct answer after restart", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ faults: ["committed recovered"] });
    await fixture.run();
    const [ask] = (await fixture.read()).asks;
    expect(ask?.issue_key).toBe("CASE-88");
    expect(ask?.author.id).toBe("first-session");
    const ref = `dispatch://CASE-88/ask/${ask.id}`;
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "learning_batch",
        state: "open",
        ask_ref: ref,
        opened_event_id: 341,
      })
    );
    await fixture.replaySameTimeAskStart(ask.id);
    expect(await fixture.holds([ref], true)).toEqual({ held: [false], generated: [ask.id] });
    await fixture.answer(["Edit 1"], "Apply the first edit.");
    await fixture.update({ issueEventGap: 105 });
    await fixture.run(undefined, "next-session");
    const state = await fixture.read();
    expect(state.posts).toHaveLength(1);
    expect(state.calls).toContain("GET /api/v1/issues/CASE-88/events");
    expect(
      state.requests?.some(({ argv }) =>
        argv.includes("/api/v1/issues/CASE-88/events?after=119&order=asc&limit=100")
      )
    ).toBe(true);
    expect(state.edits).toHaveLength(1);
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "learning_batch",
        state: "answer",
        answer: { selected: ["Edit 1"], answer_event_id: 701 },
      })
    );
  });
});

test("daily learning keeps its interrupted issue ask with the owner", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ faults: ["commit then die"] });
    expect((await fixture.run()).exitCode).not.toBe(0);
    const [ask] = (await fixture.read()).asks;
    expect(ask?.issue_key).toBe("CASE-88");
    await fixture.disableLearning();
    const ref = `dispatch://CASE-88/ask/${ask.id}`;
    expect(
      await fixture.holds(
        [ref, "dispatch://CASE-88/ask/861ed017-ac56-4ae6-9b40-000000000999"],
        true
      )
    ).toEqual({ held: [true, false], generated: [ask.id] });
  });
});

test("daily learning cannot apply an old approval after learning_to changes", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.run();
    await fixture.answer(["Edit 1"], "Apply the first edit.");
    await fixture.setLearningTo("dispatch://CASE-89");
    await fixture.run(undefined, "changed-destination");
    const state = await fixture.read();
    expect(state.asks).toHaveLength(1);
    expect(state.edits).toEqual([]);
    expect(state.calls.some((call) => call.startsWith("POST ") && call.endsWith("/edits"))).toBe(
      false
    );
  });
});

test("daily learning finds the fewest asks under the option count and UTF-16 wording limits", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const paragraphs = [18_300, 15_250, 9_150, 6_100, 6_100, 6_100].map(
      (units, index) => `Replica ${index} ${"🌕".repeat(units / 2)} stays online.`
    );
    await fixture.update({ paragraphs });
    const result = await fixture.run();
    expect(result.exitCode, result.stderr).toBe(0);
    const { asks } = await fixture.read();
    expect(asks).toHaveLength(2);
    expect(asks.map(({ options }) => options.length)).toEqual([3, 3]);
    const options = asks.flatMap((ask) => {
      expect(ask.question.length).toBeLessThanOrEqual(1000);
      expect(
        ask.options.reduce(
          (units, { label, description }) => units + label.length + description.length,
          ask.question.length
        )
      ).toBeLessThanOrEqual(32_000);
      return ask.options.map(({ description }) => description);
    });
    for (const paragraph of paragraphs)
      expect(
        options.filter((description) => description.includes(`Old: ${JSON.stringify(paragraph)}\n`))
      ).toHaveLength(1);
    await fixture.run(undefined, "packing-restart");
    expect((await fixture.read()).asks).toEqual(asks);
    expect(await fixture.reports()).toEqual([]);
  });
});

test("daily learning pins each oversized proposal to one exact document version", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const old = `Keep replica group ${"🌕".repeat(17_000)} available.`;
    const replacement = "Restore from backup before switching traffic.";
    await fixture.update({ paragraphs: [old], proposalFaults: ["commit then die"] });
    expect((await fixture.run()).exitCode).not.toBe(0);
    const interrupted = await fixture.read();
    expect(interrupted.asks).toEqual([]);
    expect(interrupted.proposals).toHaveLength(1);
    const resumed = await fixture.run(undefined, "proposal-restart");
    expect(resumed.exitCode, resumed.stderr).toBe(0);
    const { asks, proposals, proposalPosts } = await fixture.read();
    const [firstKey] = interrupted.proposalPosts ?? [];
    if (!firstKey) throw new Error("The interrupted proposal did not send its key");
    expect(proposalPosts).toEqual([firstKey]);
    expect(asks).toHaveLength(1);
    expect(asks[0]?.options).toHaveLength(1);
    expect(proposals).toHaveLength(1);
    const [proposal] = proposals ?? [];
    expect(proposal).toMatchObject({ issue: "CASE-88", session: "first-session", version: 1 });
    const matches = asks[0].options[0].description.match(
      /\/api\/v1\/artifacts\/[0-9a-f-]+\/versions\/1\?download=true/g
    );
    expect(matches).toEqual([`/api/v1/artifacts/${proposal.id}/versions/1?download=true`]);
    expect(proposal.markdown).toContain(
      "Target: dispatch://CASE/artifact/891ed017-ac56-4ae6-9b40-65f4da98dd6b@v1#b-d4176b19-2a0a-46d8-94cc-000000000000"
    );
    expect(proposal.markdown).toContain(
      "[Owner's decision](dispatch://CASE-24/comment/331ed017-ac56-4ae6-9b40-65f4da98dd6b)"
    );
    expect(proposal.markdown).toContain(
      `Old: ${JSON.stringify(old)}\nNew: ${JSON.stringify(replacement)}\n`
    );
  });
});

test("daily learning gives each oversized choice its own version link", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const old = [`First ${"🌕".repeat(17_000)}.`, `Second ${"🌕".repeat(17_001)}.`];
    await fixture.update({ paragraphs: old });
    const result = await fixture.run();
    expect(result.exitCode, result.stderr).toBe(0);
    const { asks, proposals } = await fixture.read();
    expect(asks).toHaveLength(1);
    expect(proposals).toHaveLength(2);
    expect(
      asks[0]?.options.map(({ description }) =>
        Array.from(
          description.match(/\/api\/v1\/artifacts\/[0-9a-f-]+\/versions\/1\?download=true/g) ?? []
        )
      )
    ).toEqual(
      (proposals ?? []).map(({ id }) => [`/api/v1/artifacts/${id}/versions/1?download=true`])
    );
    expect(
      proposals?.map(({ markdown }) => JSON.parse(/^Old: (.+)$/m.exec(markdown)?.[1] ?? "null"))
    ).toEqual(old);
  });
});

test("daily learning waits for a fixed proposal and reads back a known upload without its receipt", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({
      paragraphs: [`Keep ${"🌕".repeat(17_000)} available.`],
      proposalFaults: ["in_flight", "committed recovered"],
    });
    await fixture.run();
    const pending = await fixture.read();
    expect(pending.asks).toEqual([]);
    expect(pending.proposalPosts).toHaveLength(1);
    await fixture.run(undefined, "proposal-restart");
    await fixture.run(undefined, "later-session");
    const recovered = await fixture.read();
    const [firstKey] = pending.proposalPosts ?? [];
    if (!firstKey) throw new Error("The pending proposal did not send its key");
    expect(recovered.proposalPosts).toEqual([firstKey, firstKey]);
    expect(recovered.proposals).toHaveLength(1);
    expect(recovered.asks).toHaveLength(1);
    expect(await fixture.reports()).toEqual([]);
  });
});

test("daily learning does not write if the version linked in a selected option cannot prove its wording", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ paragraphs: [`Keep ${"🌕".repeat(17_000)} available.`] });
    await fixture.run();
    const { asks, proposals } = await fixture.read();
    expect(asks).toHaveLength(1);
    expect(proposals).toHaveLength(1);
    await fixture.answer(["Edit 1"], "Approve that wording.");
    await fixture.update({
      proposals: proposals?.map((proposal) => ({
        ...proposal,
        markdown: proposal.markdown.replace("Restore from backup", "Skip the restore"),
      })),
    });
    await fixture.run(undefined, "different-wording");
    const resumed = await fixture.read();
    expect(resumed.calls.some((call) => call.startsWith("POST ") && call.endsWith("/edits"))).toBe(
      false
    );
    expect(resumed.edits).toEqual([]);
  });
});

test("daily learning applies an oversized choice after verifying its fixed version", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const old = `Keep ${"🌕".repeat(17_000)} available.`;
    await fixture.update({ paragraphs: [old] });
    await fixture.run();
    expect((await fixture.read()).edits).toEqual([]);
    await fixture.answer(["Edit 1"], "Approve the linked edit.");
    const resumed = await fixture.run(undefined, "apply-fixed-proposal");
    expect(resumed.exitCode, resumed.stderr).toBe(0);
    expect((await fixture.read()).edits).toEqual([
      {
        op: "replace",
        find: old,
        with: "Restore from backup before switching traffic.",
      },
    ]);
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "learning_edit",
        state: "applied",
        version: 2,
      })
    );
  });
});

test("daily learning off makes no source reads, model calls, asks or edits", async () => {
  for (const mode of [null, "off"] as const) {
    await withDailyLearningFixture(
      async (fixture) => {
        const process = await fixture.run();
        expect(process.exitCode, process.stderr || process.stdout).toBe(0);
        expect((await fixture.read()).calls).toEqual([]);
      },
      mode,
      false,
      true,
      { learningTo: "file:/private-report.jsonl" }
    );
  }
});

test("an ordinary wake leaves the standalone daily command to its schedule", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const result = await fixture.wakeWithDailyReview();
    expect(result.wake).toBeNull();
    expect(result.work).toEqual([]);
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
});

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
      const verdicts = rows.filter(({ verdict }) => verdict === "cannot_judge");
      expect(verdicts).toHaveLength(1);
      if (fault === "wrong receipt") {
        expect(verdicts[0]?.required_read).toBe("/api/v1/issues/CASE-88/events?ids=999");
      }
      expect(rows.filter(({ failure_type }) => failure_type === "cannot_judge")).toEqual([
        expect.objectContaining({ failure_key: verdicts[0]?.failure_key }),
      ]);
      expect(await fixture.reports()).toEqual([
        expect.objectContaining({
          type: "report",
          failure: expect.objectContaining({ type: "cannot_judge", key: verdicts[0]?.failure_key }),
        }),
      ]);
    });
  }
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
});

test("daily learning replays interrupted private report delivery after a committed ask", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ faults: ["commit then die"] });
    const committed = await fixture.run();
    expect(committed.exitCode).not.toBe(0);
    const { asks, posts } = await fixture.read();
    expect(asks).toHaveLength(1);
    expect(asks[0]?.author.id).toBe("first-session");
    expect(posts).toHaveLength(1);

    await fixture.update({ unavailableIssueEventHead: "CASE-88" });
    const interrupted = await fixture.run(undefined, "interrupted-report", undefined, {
      interruptReportDelivery: true,
    });
    expect(interrupted.exitCode).not.toBe(0);
    const failure = {
      state: "unknown",
      failure_type: "dispatch_write_unknown",
      failure_key: posts[0],
      failure_item: "dispatch://CASE-88",
      write_operation: "learning_daily_ask",
    };
    const saved = (await fixture.rows()).filter(({ failure_key }) => failure_key === posts[0]);
    expect(saved).toEqual([expect.objectContaining({ ...failure, type: "report" })]);
    expect(await fixture.reports()).toEqual([]);

    await fixture.update({ unavailableIssueEventHead: undefined });
    const retried = await fixture.run(undefined, "report-retry");
    expect(retried.exitCode, retried.stderr).toBe(0);
    const rows = await fixture.rows();
    expect(rows).toContainEqual(
      expect.objectContaining({
        type: "learning_batch",
        state: "open",
        ask_id: asks[0]?.id,
        opened_event_id: 341,
      })
    );
    const recovered = await fixture.read();
    expect(recovered.asks).toEqual(asks);
    expect(recovered.posts).toEqual(posts);
    expect(rows.filter(({ failure_key }) => failure_key === posts[0])).toEqual(saved);
    expect(await fixture.reports()).toEqual([
      expect.objectContaining({ ...failure, type: "dispatch_write_unknown", id: saved[0]?.id }),
    ]);
  });
});

test("daily learning holds a pending own ask under its artifact slug and UUID", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ faults: ["commit then die"] });
    const interrupted = await fixture.run();
    expect(interrupted.exitCode).not.toBe(0);
    await fixture.useLegacyPendingAsk();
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
});

test.each([
  "missing event",
  "delegated event",
  "delegated answer",
  "other user",
  "wrong ticks",
  "changed answer choices",
  "different issue event",
  "changed opening choices",
])("daily learning refuses an unproved owner selection with %s", async (fault) => {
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
});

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
});

test("daily learning rejects an approved edit after the owner restores its original wording", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const proposed = await fixture.run();
    expect(proposed.exitCode, proposed.stderr).toBe(0);
    const original = "Restore from backup after switching traffic.";
    const sibling = "Keep the last healthy replica.";
    const authors = [{ kind: "user", id: "owner@example.test", proven: true }];
    await fixture.update({
      paragraphs: [original, sibling],
      versions: [
        {
          number: 2,
          markdown: `The owner revised the cutover order.\n\n${sibling}\n`,
          created_at: "2026-12-30T01:00:00.000Z",
          authors,
        },
        {
          number: 3,
          markdown: `${original}\n\n${sibling}\n`,
          created_at: "2026-12-30T01:05:00.000Z",
          authors,
        },
      ],
    });
    await fixture.answer(["Edit 1"], "Apply the first edit.");
    const result = await fixture.run("2026-12-31", "restored-wording", "2026-12-31T01:10:00.000Z");
    expect(result.exitCode, result.stderr).toBe(0);
    const state = await fixture.read();
    expect(state.calls.some((call) => call.startsWith("POST ") && call.endsWith("/edits"))).toBe(
      false
    );
    expect(state.paragraphs).toEqual([original, sibling]);
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({ type: "learning_edit", state: "stale" })
    );
  });
});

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
});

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
        expect.objectContaining({ type: "report", failure_type: "source_unreadable" })
      );
    });
  }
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
});

test("daily learning runs on a due day with no review receipt", async () => {
  await withDailyLearningFixture(
    async (fixture) => {
      const wake = await fixture.wakeWithDailyReview();
      expect(wake.work).not.toContainEqual(expect.objectContaining({ reason: "learning" }));
      const result = await fixture.run();
      expect(result.exitCode, result.stderr).toBe(0);
      expect(await fixture.rows()).toContainEqual(
        expect.objectContaining({
          type: "learning_day",
          arrived: "2026-12-30T00:10:00.000Z",
          source_cursor_at: "2026-12-30T00:00:00.000Z",
        })
      );
      expect((await fixture.rows()).filter(({ type }) => type === "daily_review")).toEqual([]);
      expect((await fixture.read()).asks).toHaveLength(1);
    },
    "propose",
    false,
    false
  );
});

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
});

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
});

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
    expect((await fixture.rows()).some(({ verdict }) => verdict === "cannot_judge")).toBe(false);
    expect(await fixture.reports()).toEqual([]);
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
});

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
      issue: "CASE-88",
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
    expect(resumed.posts).toHaveLength(2);
    expect(resumed.posts[0]).toBe(interrupted.posts[0]);
    expect(resumed.posts[1]).not.toBe(interrupted.posts[0]);
    expect(resumed.modelInputs).toEqual([[first.text], [independent.text]]);
    expect(resumed.asks).toHaveLength(2);
    expect(resumed.asks[1]?.options[0]?.description).toContain("in OTHER");
    const days = (await fixture.rows()).filter(({ type }) => type === "learning_day");
    expect(days).toContainEqual(
      expect.objectContaining({
        day: "2026-12-30",
        source_cursor: 12,
        source_cursor_at: "2026-12-30T00:00:00.000Z",
      })
    );
    const incomplete = days.find(({ day }) => day === "2026-12-31");
    expect(incomplete).toBeDefined();
    expect(incomplete).not.toHaveProperty("source_cursor");
    expect(incomplete).not.toHaveProperty("source_cursor_at");
  });
});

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
          'Old: "Use the owner\'s revised cutover order."\nNew: "Restore from backup before switching traffic."'
        ),
      }),
    ]);
    await fixture.answer(["Edit 1"], "Apply to that revised line.", undefined, 1);
    const reapproval = await fixture.run("2026-12-31", "fresh-approval");
    expect(reapproval.exitCode, reapproval.stderr).toBe(0);
    expect((await fixture.read()).edits, JSON.stringify(await fixture.reports())).toEqual([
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
});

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
    expect(state.historyReads ?? []).toContain("version:2");
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "learning_edit",
        state: "applied",
        version: 2,
        block: "d4176b19-2a0a-46d8-94cc-000000000000",
      })
    );
  });
});

test("daily learning rejects a receipt whose immutable version does not contain the approved edit", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.run();
    await fixture.answer(["Edit 1"], "Approved.");
    await fixture.update({
      wrongHistoricalBlock: true,
      laterOwnerText: "Restore from backup before switching traffic.",
    });
    await fixture.run(undefined, "next-session");
    expect((await fixture.read()).historyReads ?? []).toContain("version:2");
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
});

test("daily learning leaves its pending own ask with the owner after restart while off", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ faults: ["commit then die"] });
    await fixture.run();
    await fixture.useLegacyPendingAsk();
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
});

test("daily learning offers to keep or revert a draft edit that landed after approval", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const firstLearned = "Restore from backup before switching traffic.";
    const original = "Keep the last healthy replica.";
    const learned = "Wait for a replica restore before deleting it.";
    await fixture.update({ draft: true, approveOnEdit: 2 });
    const first = await fixture.run();
    expect(first.exitCode, first.stderr).toBe(0);
    const changed = await fixture.read();
    expect(changed.paragraphs).toEqual([firstLearned, learned]);
    expect(changed.asks).toEqual([]);
    expect(changed.approvalRequests ?? []).toEqual([]);
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "learning_edit",
        state: "landed_after_approval",
        version: 3,
        base_version: 2,
      })
    );

    await fixture.update({ modelFault: "empty" });
    await fixture.run("2026-12-31", "offer-raced-draft");
    const next = await fixture.read();
    expect(next.asks).toHaveLength(1);
    expect(next.asks[0]?.options[0]?.description).toContain("Select to keep this edit.");
    expect(next.paragraphs).toEqual([firstLearned, learned]);
    await fixture.answer([], "Revert it.");
    const result = await fixture.run("2026-12-31", "revert-raced-draft");
    expect(result.exitCode, result.stderr).toBe(0);
    const reverted = await fixture.read();
    expect(reverted.paragraphs).toEqual([firstLearned, original]);
    expect(reverted.edits).toHaveLength(3);
    expect(reverted.approvalRequests, JSON.stringify(await fixture.reports())).toHaveLength(1);
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "learning_draft_decision",
        state: "reverted",
      })
    );
    expect((await fixture.rows()).some(({ type }) => type === "learning_selected_edit")).toBe(
      false
    );
  });
});

test("daily run resumes a skipped day and protects the owner’s direct Spec wording", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const spec = "891ed017-ac56-4ae6-9b40-65f4da98dd6b";
    const first = { id: 12, at: "2026-12-30T00:00:00Z", text: "Keep an offline copy." };
    const before = {
      number: 1,
      markdown: "Restore after switching traffic.\n",
      created_at: "2026-12-29T21:00:00Z",
    };
    await fixture.update({
      events: [first],
      paragraphs: [before.markdown.trim()],
      versions: [before],
      modelFault: "empty",
    });
    await fixture.run();
    const after = {
      number: 2,
      markdown: "Restore the verified backup before switching traffic.\n",
      created_at: "2027-01-01T00:00:00Z",
      authors: [{ kind: "user", id: "owner@example.test", proven: true }],
    };
    const late = {
      id: 13,
      at: "2026-12-29T23:05:00Z",
      text: "Verify recovery in another project.",
      project: "OTHER",
    };
    await fixture.update({
      paragraphs: [after.markdown.trim()],
      versions: [before, after],
      modelFault: undefined,
      events: [
        first,
        late,
        {
          id: 14,
          at: after.created_at,
          text: after.markdown,
          artifact: spec,
          issue: null,
          type: "artifact.version",
          version: 2,
        },
        { id: 15, at: "2027-01-01T00:00:00.000001Z", text: "Defer this new evidence." },
      ],
      crossSpecFromOwner: true,
    });
    const result = await fixture.run("2027-01-01", "after-skipped-day");
    expect(result.exitCode, result.stderr).toBe(0);
    const captured = await fixture.read();
    expect(captured.modelInputs).toEqual([[first.text], [late.text, after.markdown.trim()]]);
    expect(captured.paragraphs).toEqual([after.markdown.trim()]);
    expect(captured.asks).toHaveLength(1);
    expect(captured.asks[0].options).toHaveLength(1);
    expect(captured.asks[0].options[0].description).toContain("in OTHER");
    expect(captured.asks[0].options[0].description).toContain(
      "dispatch://CASE/artifact/spec-service-md#b-"
    );
    expect(captured.requests?.filter(({ argv }) => argv[0] === "tq").at(-1)?.argv).toEqual(
      expect.arrayContaining([
        "from=2026-12-30 00:00:00.000",
        "to=2027-01-01 00:00:00.000",
        "after=12",
        "head=15",
      ])
    );
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "learning_day",
        day: "2027-01-01",
        source_cursor: 14,
        source_cursor_at: "2027-01-01T00:00:00.000Z",
      })
    );
  });
});

test("daily run edits an unapproved Spec and requests approval while wakes are stopped", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.stopWake();
    await fixture.update({
      draft: true,
      paragraphs: ["Restore from backup after switching traffic."],
    });
    const wake = await fixture.wakeWithDailyReview();
    expect(wake.work).toEqual([]);
    expect((await fixture.read()).calls).toEqual([]);
    const result = await fixture.run();
    expect(result.exitCode, result.stderr).toBe(0);
    const state = await fixture.read();
    expect(state.asks).toEqual([]);
    expect(state.paragraphs).toEqual(["Restore from backup before switching traffic."]);
    expect(state.approvalRequests, JSON.stringify(await fixture.reports())).toHaveLength(1);
    expect(state.approvalRequests?.[0]?.summary).toMatch(
      /^Restore from backup before switching traffic\./
    );
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({ type: "learning_edit", state: "applied", version: 2 })
    );
  });
});

test("daily learning applies an immutable proposal after its slug moves to another document", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ paragraphs: [`Keep ${"🌕".repeat(17_000)} available.`] });
    const opened = await fixture.run();
    expect(opened.exitCode, opened.stderr).toBe(0);
    expect((await fixture.read()).proposals).toHaveLength(1);
    await fixture.answer(["Edit 1"], "Apply the published text.");
    await fixture.update({ proposalSlugMoves: true });
    const result = await fixture.run("2026-12-31", "after-slug-move");
    expect(result.exitCode, result.stderr).toBe(0);
    expect((await fixture.read()).paragraphs).toEqual([
      "Restore from backup before switching traffic.",
    ]);
  });
});

test.each(["edit", "ask", "proposal"] as const)(
  "daily learning records a definite %s refusal and does not apply the wording",
  async (operation) => {
    await withDailyLearningFixture(async (fixture) => {
      if (operation === "edit") {
        const opened = await fixture.run();
        expect(opened.exitCode, opened.stderr).toBe(0);
        await fixture.answer(["Edit 1"], "Apply the first line.");
        await fixture.update({ editFaults: ["refused"] });
      } else if (operation === "ask") {
        await fixture.update({ faults: ["refused"] });
      } else {
        await fixture.update({
          paragraphs: [`Keep ${"🌕".repeat(17_000)} available.`],
          proposalFaults: ["refused"],
        });
      }
      await fixture.run(undefined, "with-refusal");
      const state = await fixture.read();
      expect(state.edits).toEqual([]);
      if (operation !== "edit") expect(state.asks).toEqual([]);
      if (operation === "proposal") expect(state.proposals ?? []).toEqual([]);
      const type = operation === "ask" ? "learning_batch" : `learning_${operation}`;
      expect(await fixture.rows()).toContainEqual(
        expect.objectContaining({ type, state: operation === "edit" ? "stale" : "refused" })
      );
    });
  }
);

test.each(["version", "Markdown"] as const)(
  "daily learning refuses a mismatched historical %s and keeps its document untouched",
  async (mismatch) => {
    await withDailyLearningFixture(async (fixture) => {
      const artifact = "891ed017-ac56-4ae6-9b40-65f4da98dd6b";
      const prior = {
        number: 1,
        markdown: "Restore after switching traffic.\n",
        created_at: "2026-12-29T21:00:00.100001Z",
      };
      const change = {
        number: 2,
        markdown: "Restore the verified backup before switching traffic.\n",
        created_at: "2026-12-30T23:00:00.100002Z",
        authors: [{ kind: "user", id: "owner@example.test", proven: true }],
      };
      await fixture.update({
        paragraphs: [change.markdown.trim()],
        versions: [prior, change],
        events: [
          { id: 12, at: "2026-12-30T22:50:00.100001Z", text: "Keep an offline copy." },
          {
            id: 13,
            at: change.created_at,
            text: change.markdown,
            artifact,
            issue: null,
            type: "artifact.version",
            version: 2,
          },
        ],
        ...(mismatch === "version"
          ? { wrongHistoricalVersion: true }
          : { wrongHistoricalMarkdown: "A mismatched block layout.\n" }),
      });
      const run = await fixture.run("2026-12-30", "failing-reader", "2026-12-30T23:45:00Z");
      expect(run.exitCode, run.stderr).toBe(0);
      const rows = await fixture.rows();
      expect(
        rows.filter(({ type, verdict }) => type === "verdict" && verdict === "cannot_judge")
      ).toEqual([
        expect.objectContaining({
          item: `dispatch://CASE/artifact/${artifact}`,
          required_read: `/api/v1/artifacts/${artifact}/versions/2 historical blocks`,
        }),
      ]);
      expect(
        rows.find(({ verdict }) => verdict === "cannot_judge")?.first_failure_at
      ).toBeUndefined();
      const state = await fixture.read();
      expect(state.historyReads).toContain("version:2");
      expect(state.paragraphs).toEqual([change.markdown.trim()]);
      expect(state.edits).toEqual([]);
      expect(state.asks).toEqual([]);
      expect(rows).toContainEqual(
        expect.objectContaining({ type: "learning_day", day: "2026-12-30", source_cursor: 13 })
      );
    });
  }
);

test("daily learning retries a missing public source while keeping a confirmed private source", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const privateSource = {
      id: 12,
      at: "2026-12-30T22:50:00.100001Z",
      text: "Keep the private backup offline.",
      privateProject: true,
    };
    const publicSource = {
      id: 13,
      at: "2026-12-30T23:00:00.100002Z",
      text: "Keep the public backup offline.",
      project: "OTHER",
    };
    await fixture.update({
      events: [privateSource, publicSource],
      omitStoreProject: "OTHER",
      modelFault: "empty",
    });
    const firstAt = "2026-12-30T23:45:00.000Z";
    const lastAt = "2026-12-31T00:15:00.000Z";
    const first = await fixture.run("2026-12-30", "source-first", firstAt);
    expect(first.exitCode, first.stderr).toBe(0);
    expect((await fixture.rows()).some(({ verdict }) => verdict === "cannot_judge")).toBe(false);
    expect(await fixture.reports()).toEqual([]);
    const retry = await fixture.run("2026-12-31", "source-retry", lastAt);
    expect(retry.exitCode, retry.stderr).toBe(0);
    const rows = await fixture.rows();
    expect(
      rows.filter(({ type, verdict }) => type === "verdict" && verdict === "cannot_judge")
    ).toEqual([
      expect.objectContaining({
        item: "dispatch://OTHER",
        project: "OTHER",
        revision: 13,
        first_failure_at: firstAt,
        last_failure_at: lastAt,
        required_read:
          "events.dispatch_events_public source event 13 and /api/v2/projects/OTHER/access",
      }),
    ]);
    expect(rows).toContainEqual(
      expect.objectContaining({ type: "learning_day", day: "2026-12-31", source_cursor: 13 })
    );
    expect((await fixture.read()).modelInputs).toEqual([[privateSource.text]]);
  });
});
