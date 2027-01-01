import { expect, test } from "bun:test";
import { withDailyLearningFixture } from "./fixtures/t7-daily-learning-native.ts";

type Fixture = Parameters<Parameters<typeof withDailyLearningFixture>[0]>[0];

const ask = "dispatch://CASE-88/ask/861ed017-ac56-4ae6-9b40-000000000000";
const spec = "/api/v1/artifacts/891ed017-ac56-4ae6-9b40-65f4da98dd6b";
const proposal = "/api/v1/artifacts/5a1dd790-448b-42b4-b63c-000000000000";
const editPost = `POST ${spec}/edits`;
const headings = ["Keep the fallback replica available.", "Verify restoration before deployment."];

async function expectMissing(fixture: Fixture, path: string, item?: string) {
  const state = await fixture.read();
  expect(state.requests?.some(({ argv }) => argv.includes(path))).toBe(true);
  expect(state.missingRead).toBeUndefined();
  const verdicts = (await fixture.rows()).filter(({ verdict }) => verdict === "cannot_judge");
  expect(verdicts).toEqual([
    expect.objectContaining({
      ...(item && { item }),
      cannot_judge_reason: expect.stringContaining(`404 for ${path}`),
    }),
  ]);
  expect(await fixture.reports()).toEqual([
    expect.objectContaining({
      type: "report",
      failure: expect.objectContaining({
        type: "cannot_judge",
        item: verdicts[0]?.item,
        key: verdicts[0]?.failure_key,
      }),
    }),
  ]);
}

test.each([
  ["opening event", "/api/v1/issues/CASE-88/events?ids=341", 0],
  ["answer history", "/api/v1/issues/CASE-88/events?after=2&order=asc&limit=100", 0],
  ["pre-write owner recheck", "/api/v1/asks/861ed017-ac56-4ae6-9b40-000000000000", 1],
] as const)("a missing %s ends only its saved learning ask", async (_name, path, after) => {
  await withDailyLearningFixture(async (fixture) => {
    const paragraphs = ["A", "B"].map((name) => `${name} ${"🌕".repeat(9_000)}.`);
    await fixture.update({ paragraphs });
    const opened = await fixture.run();
    expect(opened.exitCode, opened.stderr).toBe(0);
    const before = await fixture.read();
    expect(before.asks).toHaveLength(2);
    await fixture.answer(["Edit 1"], headings[0]);
    await fixture.answer(["Edit 1"], headings[1], undefined, 1);
    await fixture.update({ missingRead: { path, after, once: true } });
    const resumed = await fixture.run(undefined, "settle-two-asks");
    expect(resumed.exitCode, resumed.stderr).toBe(0);
    await expectMissing(fixture, path, ask);
    const settled = await fixture.read();
    expect(settled.posts).toEqual(before.posts);
    expect(settled.paragraphs).toEqual([
      paragraphs[0],
      "Wait for a replica restore before deleting it.",
    ]);
    expect(settled.calls.filter((call) => call === editPost)).toHaveLength(1);
  });
});

test.each([
  ["edit metadata", spec, false],
  ["live edit text", `${spec}/text?blocks=true`, false],
  ["saved edit metadata", spec, true],
  ["immutable edit version", `${spec}/versions/2`, false],
  ["historical edit text", `${spec}/text?blocks=true&as_of=2026-12-31T01%3A01%3A00.000001Z`, false],
] as const)(
  "a missing %s keeps a second selected edit eligible",
  async (_name, path, lostReply) => {
    await withDailyLearningFixture(async (fixture) => {
      await fixture.run();
      await fixture.answer(["Edit 1", "Edit 2"], "Apply both changes.");
      if (lostReply) {
        await fixture.update({ editFaults: ["commit then die"] });
        expect((await fixture.run(undefined, "interrupted-editor")).exitCode).not.toBe(0);
      }
      await fixture.update({ missingRead: { path, once: true } });
      const resumed = await fixture.run(undefined, "settle-two-edits");
      expect(resumed.exitCode, resumed.stderr).toBe(0);
      await expectMissing(fixture, path, ask);
      const settled = await fixture.read();
      expect(settled.paragraphs[1]).toBe("Wait for a replica restore before deleting it.");
      const writes = path.includes("/versions/") || path.includes("as_of=") || lostReply ? 2 : 1;
      expect(settled.calls.filter((call) => call === editPost)).toHaveLength(writes);
      expect(
        (await fixture.rows()).filter(({ required_read_failed }) => required_read_failed)
      ).toEqual([
        expect.objectContaining({ type: "learning_edit", write_unconfirmed: writes === 2 }),
      ]);
    });
  }
);

test.each([
  ["metadata", proposal, false],
  ["immutable version", `${proposal}/versions/1`, false],
  ["attribution page", "/api/v1/issues/CASE-88/events?after=0&order=asc&limit=100", false],
  ["recovery head", "/api/v1/issues/CASE-88/events?order=desc&limit=1", true],
  ["recovery page", "/api/v1/issues/CASE-88/events?after=0&order=asc&limit=100", true],
] as const)(
  "missing fixed proposal %s keeps the ordinary option eligible",
  async (_phase, path, interrupted) => {
    await withDailyLearningFixture(async (fixture) => {
      await fixture.update({
        paragraphs: [`Keep ${"🌕".repeat(17_000)} available.`, "Keep the last healthy replica."],
      });
      if (interrupted) {
        await fixture.update({ proposalFaults: ["commit then die"] });
        expect((await fixture.run()).exitCode).not.toBe(0);
      }
      await fixture.update({ missingRead: { path, once: true } });
      const run = await fixture.run();
      expect(run.exitCode, run.stderr).toBe(0);
      await expectMissing(fixture, path, "dispatch://CASE-88");
      const opened = await fixture.read();
      expect(opened.proposalPosts).toHaveLength(1);
      expect(opened.asks).toHaveLength(1);
      expect(opened.asks[0]?.options).toEqual([
        expect.objectContaining({
          description: expect.stringContaining("Keep the last healthy replica."),
        }),
      ]);
      await fixture.answer(["Edit 1"], "Use the ordinary edit.");
      await fixture.run(undefined, "settle-partial-proposal-plan");
      const settled = await fixture.read();
      expect(settled.proposalPosts).toEqual(opened.proposalPosts);
      expect(settled.asks).toEqual(opened.asks);
      expect(settled.paragraphs[1]).toBe("Wait for a replica restore before deleting it.");
    });
  }
);

test("a missing legacy proposal slug leaves another selected edit eligible", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const slug = "historical-proposal";
    const original = `Keep ${"🌕".repeat(17_000)} available.`;
    await fixture.update({ paragraphs: [original, "Keep the last healthy replica."] });
    const first = await fixture.run();
    expect(first.exitCode, first.stderr).toBe(0);
    const opened = await fixture.read();
    const [review] = opened.asks;
    const [anchor] = opened.proposals ?? [];
    const fixed = (await fixture.rows()).find(
      ({ type, state }) => type === "learning_proposal" && state === "fixed"
    );
    if (!review || !anchor || !fixed) throw new Error("Expected both proposal and ask receipts");
    await fixture.record({
      type: "learning_proposal",
      state: "fixed",
      proposal_key: fixed.proposal_key,
      proposal_id: fixed.proposal_id,
      proposal_writer: fixed.proposal_writer,
      proposal_slug: slug,
    });
    const path = "/api/v1/issues/CASE-88/artifacts/historical-proposal";
    await fixture.update({
      proposals: [{ ...anchor, slug }],
      asks: [
        {
          ...review,
          options: review.options.map((option) => ({
            ...option,
            description: option.description.replace(
              "/api/v1/artifacts/5a1dd790-448b-42b4-b63c-000000000000/versions/1?download=true",
              "dispatch://CASE-88/artifact/historical-proposal@v1"
            ),
          })),
        },
      ],
      missingRead: { path, once: true },
    });
    await fixture.answer(["Edit 1", "Edit 2"], "Apply both changes.");
    const resumed = await fixture.run(undefined, "settle-legacy-proposal");
    expect(resumed.exitCode, resumed.stderr).toBe(0);
    await expectMissing(fixture, path, ask);
    const settled = await fixture.read();
    expect(settled.proposalPosts).toEqual(opened.proposalPosts);
    expect(settled.calls.filter((call) => call === editPost)).toHaveLength(1);
    expect(settled.paragraphs).toEqual([
      original,
      "Wait for a replica restore before deleting it.",
    ]);
  });
});

test.each([
  ["before writing", `${spec}/reviews`, 1],
  ["after writing", `${spec}/events?after=0&order=asc&limit=100`, 0],
] as const)(
  "a missing draft approval read %s leaves another draft eligible",
  async (_name, path, after) => {
    await withDailyLearningFixture(async (fixture) => {
      await fixture.update({ draft: true, missingRead: { path, after, once: true } });
      const run = await fixture.run();
      expect(run.exitCode, run.stderr).toBe(0);
      await expectMissing(fixture, path, `dispatch://CASE/artifact/${spec.split("/").at(-1)}`);
      const settled = await fixture.read();
      expect(settled.paragraphs[1]).toBe("Wait for a replica restore before deleting it.");
      const writes = after ? 1 : 2;
      expect(settled.calls.filter((call) => call === editPost)).toHaveLength(writes);
      expect(settled.posts).toEqual([]);
      await fixture.run(undefined, "resume-drafts-after-terminal-read");
      expect((await fixture.read()).calls.filter((call) => call === editPost)).toHaveLength(writes);
    });
  }
);

test("a missing classification review leaves another Spec eligible", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const path = `${spec}/reviews`;
    await fixture.update({
      events: [
        { id: 12, at: "2026-12-29T23:00:00Z", text: headings[0] },
        { id: 13, at: "2026-12-29T23:01:00Z", text: headings[1], project: "OTHER" },
      ],
      missingRead: { path, once: true },
    });
    const run = await fixture.run();
    expect(run.exitCode, run.stderr).toBe(0);
    await expectMissing(fixture, path, `dispatch://CASE/artifact/${spec.split("/").at(-1)}`);
    const opened = await fixture.read();
    expect(opened.edits).toEqual([]);
    expect(opened.asks).toHaveLength(1);
    expect(opened.asks[0]?.options).toHaveLength(2);
    expect(
      opened.asks[0]?.options.every(({ description }) => description.includes("dispatch://OTHER"))
    ).toBe(true);
  });
});

test.each([
  ["known issue event", "/api/v1/issues/CASE-88/events?ids=341", ask],
  [
    "legacy ask list",
    `${spec}/asks?state=all`,
    `dispatch://CASE/artifact/${spec.split("/").at(-1)}`,
  ],
  [
    "legacy opening event",
    `${spec}/events?ids=341`,
    `dispatch://CASE/artifact/${spec.split("/").at(-1)}/ask/${ask.split("/").at(-1)}`,
  ],
] as const)("a missing %s leaves the next decision eligible", async (kind, path, item) => {
  await withDailyLearningFixture(async (fixture) => {
    const original = { id: 12, at: "2026-12-29T23:00:00Z", text: headings[0] };
    await fixture.update({ events: [original], faults: ["commit then die"] });
    expect((await fixture.run()).exitCode).not.toBe(0);
    const interrupted = await fixture.read();
    const [opened] = interrupted.asks;
    if (!opened) throw new Error("Expected one attempted ask");
    if (kind === "known issue event") {
      await fixture.record({
        type: "learning_batch",
        state: "receipt",
        learning_issue: "CASE-88",
        batch_key: interrupted.posts[0],
        ask_id: opened.id,
        opened_event_id: 341,
      });
    } else {
      await fixture.useLegacyPendingAsk();
    }
    await fixture.update({
      events: [original, { id: 13, at: "2026-12-30T23:00:00Z", text: headings[1] }],
      missingRead: { path, once: true },
      modelFault: "empty",
    });
    const run = await fixture.run("2026-12-31", "settle-independent-source");
    expect(run.exitCode, run.stderr).toBe(0);
    await expectMissing(fixture, path, item);
    const settled = await fixture.read();
    expect(settled.modelInputs?.at(-1)).toEqual([headings[1]]);
    expect(settled.posts).toEqual(interrupted.posts);
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({ type: "learning_day", day: "2026-12-31", source_cursor: 13 })
    );
  });
});

test("a missing uncertain-ask recovery head preserves the checkpoint and opens the next batch", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const path = "/api/v1/issues/CASE-88/events?order=desc&limit=1";
    await fixture.update({
      paragraphs: ["A", "B"].map((name) => `${name} ${"🌕".repeat(9_000)}.`),
      faults: ["commit then die"],
    });
    expect((await fixture.run()).exitCode).not.toBe(0);
    const interrupted = await fixture.read();
    await fixture.update({ missingRead: { path, once: true } });
    const run = await fixture.run(undefined, "resume-two-batches");
    expect(run.exitCode, run.stderr).toBe(0);
    await expectMissing(fixture, path, "dispatch://CASE-88");
    const settled = await fixture.read();
    expect(settled.posts).toHaveLength(2);
    expect(settled.posts[0]).toBe(interrupted.posts[0]);
    expect(settled.posts[1]).not.toBe(interrupted.posts[0]);
    expect(await fixture.rows()).toContainEqual(
      expect.objectContaining({
        type: "learning_batch",
        state: "open",
        ask_id: settled.asks[1]?.id,
      })
    );
  });
});

test("an ordinary ask retains its options and key when a delayed proposal becomes readable", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({
      paragraphs: [`Keep ${"🌕".repeat(17_000)} available.`, "Keep the last healthy replica."],
      proposalFaults: ["in_flight"],
    });
    const first = await fixture.run();
    expect(first.exitCode, first.stderr).toBe(0);
    const waiting = await fixture.read();
    expect(waiting.asks).toHaveLength(1);
    expect(waiting.asks[0]?.options[0]?.description).toContain("Keep the last healthy replica.");
    const resumed = await fixture.run(undefined, "proposal-ready");
    expect(resumed.exitCode, resumed.stderr).toBe(0);
    const settled = await fixture.read();
    expect(settled.asks).toHaveLength(2);
    expect(settled.asks[0]).toEqual(waiting.asks[0]);
    expect(settled.asks[1]?.options).toEqual([
      expect.objectContaining({ description: expect.stringContaining("versions/1?download=true") }),
    ]);
    expect(settled.posts.filter((key) => key === waiting.posts[0])).toHaveLength(1);
  });
});
