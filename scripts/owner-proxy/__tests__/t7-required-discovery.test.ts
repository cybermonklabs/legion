import { expect, test } from "bun:test";
import { approvalFollowupKey } from "../../../skills/owner-proxy/scripts/lib/learning-daily-followups-native.ts";
import { withDailyLearningFixture } from "./fixtures/t7-daily-learning-native.ts";

type Fixture = Parameters<Parameters<typeof withDailyLearningFixture>[0]>[0];

const project = "CASE";
const artifact = "891ed017-ac56-4ae6-9b40-65f4da98dd6b";
const otherSpec = "891ed017-ac56-4ae6-9b40-65f4da98dd6c";
const artifactRef = `dispatch://${project}/artifact/${artifact}`;
const artifactPath = `/api/v1/artifacts/${artifact}`;
const askId = "8e4177b6-027d-4d7c-b2f4-f4a1ec48befe";
const owner = "owner@example.test";
const first = { id: 12, at: "2026-12-29T23:00:00Z", text: "Keep a local recovery copy." };
const second = { id: 13, at: "2026-12-29T23:01:00Z", text: "Verify the healthy replica." };
const firstId = "331ed017-ac56-4ae6-9b40-65f4da98dd6b";
const secondLink = "dispatch://CASE-24/comment/331ed017-ac56-4ae6-9b40-000000000013";
const sourceItem = "dispatch://owner-proxy/daily-learning";
const commentPath = `/api/v1/comments/${firstId}`;
const messagePath = `/api/v1/issues/CASE-24/messages/${firstId}`;

async function requested(fixture: Fixture, path: string) {
  expect(
    (await fixture.read()).requests?.map(({ argv }) => argv[argv.indexOf("--path") + 1])
  ).toContain(path);
}

async function terminalRead(fixture: Fixture, path: string, item: string) {
  await requested(fixture, path);
  const rows = (await fixture.rows()).filter(({ verdict }) => verdict === "cannot_judge");
  expect(rows).toEqual([
    expect.objectContaining({
      item,
      cannot_judge_reason: expect.stringContaining(`404 for ${path}`),
    }),
  ]);
  expect(
    (await fixture.reports()).filter(
      ({ failure }) => (failure as { type?: string } | undefined)?.type === "cannot_judge"
    )
  ).toEqual([
    expect.objectContaining({
      failure: expect.objectContaining({ item, key: rows[0]?.failure_key }),
    }),
  ]);
}

async function proposedFrom(fixture: Fixture, link: string, day = "2026-12-30", target?: string) {
  expect(
    (await fixture.rows()).find((row) => row.type === "learning_day" && row.day === day)?.edits
  ).toEqual(
    expect.arrayContaining([
      expect.objectContaining({ source: link, ...(target && { artifact: target }) }),
    ])
  );
}

test.each([
  ["head", "/api/v2/events?sort=-id&limit=1"],
  ["ascending page", "/api/v2/events?sort=id&after=12&before=14&limit=100"],
])(
  "a missing discovery %s leaves the cursor while settling an accepted batch",
  async (_name, path) => {
    await withDailyLearningFixture(async (fixture) => {
      await fixture.update({ events: [first] });
      const started = await fixture.run();
      expect(started.exitCode, started.stderr).toBe(0);
      await fixture.answer(["Edit 1"], "Keep the verified wording.");
      await fixture.update({
        events: [first, { ...second, at: "2026-12-30T23:00:00Z" }],
        requests: [],
        missingRead: { path },
      });
      const run = await fixture.run("2026-12-31", "discovery", "2026-12-31T02:00:00Z");
      expect(run.exitCode, run.stderr).toBe(0);
      await terminalRead(fixture, path, sourceItem);
      expect((await fixture.read()).edits).toHaveLength(1);
      expect(
        (await fixture.rows())
          .filter((row) => row.type === "learning_day" && typeof row.source_cursor === "number")
          .map(({ source_cursor }) => source_cursor)
      ).toEqual([12]);
    });
  }
);

test("a missing descending page leaves the cursor while proposing from a recorded GitHub review", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const path = "/api/v2/events?sort=-id&before=13&limit=100";
    const link = "https://github.com/example/service/pull/21#pullrequestreview-4";
    await fixture.recordReview("Preserve a verified recovery point.", first.at, 4);
    await fixture.update({ events: [first], missingRead: { path } });
    const run = await fixture.run();
    expect(run.exitCode, run.stderr).toBe(0);
    await terminalRead(fixture, path, sourceItem);
    await proposedFrom(fixture, link);
    expect(
      (await fixture.rows()).find(({ type }) => type === "learning_day")?.source_cursor
    ).toBeUndefined();
  });
});

test.each(["comment", "message"] as const)(
  "a missing cited %s thread leaves a same-project citation available to the checker",
  async (kind) => {
    await withDailyLearningFixture(async (fixture) => {
      const path = kind === "comment" ? commentPath : messagePath;
      await fixture.update({
        events: [{ ...first, ...(kind === "message" && { type: "message.answered" }) }, second],
        missingRead: { path },
      });
      const run = await fixture.run();
      expect(run.exitCode, run.stderr).toBe(0);
      await terminalRead(fixture, path, `dispatch://CASE-24/${kind}/${firstId}`);
      await proposedFrom(fixture, secondLink);
      expect((await fixture.read()).modelPhases).toEqual(["find", "check"]);
      expect(
        (await fixture.rows()).find(({ type }) => type === "learning_day")?.source_cursor
      ).toBe(13);
    });
  }
);

test.each(["comment", "message"] as const)(
  "a missing historical %s leaves an independent owner post in the same project",
  async (kind) => {
    await withDailyLearningFixture(async (fixture) => {
      const commentAt = "2026-12-29T23:00:00.000000Z";
      const path = `${kind === "comment" ? commentPath : messagePath}?as_of=${encodeURIComponent(commentAt)}`;
      await fixture.update({
        events: [
          {
            ...first,
            commentAt,
            excerpt: "Keep a local",
            ...(kind === "message" && { type: "message.answered" }),
          },
          second,
        ],
        missingRead: { path },
      });
      const run = await fixture.run();
      expect(run.exitCode, run.stderr).toBe(0);
      await terminalRead(fixture, path, `dispatch://CASE-24/${kind}/${firstId}`);
      await proposedFrom(fixture, secondLink);
      expect((await fixture.read()).modelInputs).toEqual([[second.text]]);
    });
  }
);

test.each([
  ["issue", "CASE-24", "/api/v1/issues/CASE-24/events?ids=12"],
  ["artifact", null, `${artifactPath}/events?ids=12`],
] as const)(
  "a missing cited %s review leaves an independent owner post",
  async (_scope, issue, path) => {
    await withDailyLearningFixture(async (fixture) => {
      const review = {
        ...first,
        type: "artifact.changes_requested" as const,
        issue,
        artifact,
        privateProject: true,
        payload: { artifact_id: artifact, ask_id: null, version: 1, reason: first.text },
      };
      await fixture.update({ events: [review, second], missingRead: { path } });
      const run = await fixture.run();
      expect(run.exitCode, run.stderr).toBe(0);
      await terminalRead(fixture, path, `dispatch://${issue ?? project}/artifact/${artifact}@v1`);
      await proposedFrom(fixture, secondLink);
    });
  }
);

test("a missing cited ask thread leaves an independent owner post", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const path = `/api/v1/asks/${askId}`;
    const ask = {
      ...first,
      type: "ask.answered" as const,
      privateProject: true,
      payload: {
        id: askId,
        kind: "question",
        project,
        issue_key: "CASE-24",
        artifact_id: null,
        created_at: "2026-12-29T22:00:00Z",
        question: "Which recovery copy should we keep?",
        answer: { user: owner, at: first.at, text: first.text, selected: [], id: "answer-a" },
      },
    };
    await fixture.update({ events: [ask, second], missingRead: { path } });
    const run = await fixture.run();
    expect(run.exitCode, run.stderr).toBe(0);
    await terminalRead(fixture, path, `dispatch://CASE-24/ask/${askId}#b-answer-a`);
    await proposedFrom(fixture, secondLink);
  });
});

test.each([
  ["head", `${artifactPath}/events?order=desc&limit=1`],
  ["page", `${artifactPath}/events?after=0&order=asc&limit=100`],
])("a missing approval provenance %s leaves a same-project owner post", async (_name, path) => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.record({
      type: "learning_spec_followup",
      state: "sending",
      write_operation: "learning_daily_approval",
      followup_key: approvalFollowupKey({ artifact, version: 1 }),
      artifact_id: artifact,
      approval_version: 1,
      message: "Review the revised Spec.",
      after_seq: 0,
    });
    const reply = {
      ...first,
      type: "comment.answered" as const,
      ask: askId,
      issue: null,
      artifact,
    };
    await fixture.update({ events: [reply, second], missingRead: { path } });
    const run = await fixture.run();
    expect(run.exitCode, run.stderr).toBe(0);
    await terminalRead(fixture, path, artifactRef);
    await proposedFrom(fixture, secondLink);
    expect((await fixture.read()).modelInputs).toEqual([[second.text]]);
  });
});

test("missing visibility evidence leaves a verified project’s source eligible", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const path = "/api/v2/projects/OTHER/access";
    await fixture.update({
      events: [first, { ...second, project: "OTHER" }],
      missingRead: { path },
      omitStoreProject: "OTHER",
    });
    const run = await fixture.run();
    expect(run.exitCode, run.stderr).toBe(0);
    await terminalRead(fixture, path, "dispatch://OTHER");
    await proposedFrom(fixture, `dispatch://CASE-24/comment/${firstId}`);
    expect((await fixture.read()).modelInputs).toEqual([[first.text]]);
  });
});

test.each([
  ["known event", "/api/v1/issues/CASE-88/events?ids=341"],
  ["scan page", "/api/v1/issues/CASE-88/events?after=0&order=asc&limit=100"],
])(
  "an uncertain ask with a missing %s holds its write while another CASE source advances",
  async (mode, path) => {
    await withDailyLearningFixture(async (fixture) => {
      await fixture.update({ events: [first], faults: ["commit then die"] });
      expect((await fixture.run()).exitCode).not.toBe(0);
      const before = await fixture.read();
      expect(before.posts).toHaveLength(1);
      expect(before.asks).toHaveLength(1);
      const saved = before.asks[0];
      if (mode === "known event") {
        await fixture.record({
          type: "learning_batch",
          state: "receipt",
          batch_key: before.posts[0],
          ask_id: saved.id,
          opened_event_id: 341,
        });
      }
      await fixture.update({
        events: [first, { ...second, at: "2026-12-30T23:00:00Z" }],
        requests: [],
        missingRead: { path },
      });
      const day = "2026-12-31";
      const run = await fixture.run(day, "recovery");
      expect(run.exitCode, run.stderr).toBe(0);
      await terminalRead(
        fixture,
        path,
        mode === "known event" ? `dispatch://CASE-88/ask/${saved.id}` : "dispatch://CASE-88"
      );
      await proposedFrom(fixture, secondLink, day);
      const after = await fixture.read();
      expect(after.posts).toHaveLength(2);
      expect(after.posts.filter((key) => key === before.posts[0])).toHaveLength(1);
      expect(
        (await fixture.rows()).find((row) => row.type === "learning_day" && row.day === day)
          ?.source_cursor
      ).toBe(13);
    });
  }
);

test.each([
  [
    "search",
    "/api/v1/search/results?q=Check+the+decision+in+source+0&kind=comment&kind=ask&limit=20",
  ],
  ["comment hit", "/api/v1/comments/331ed017-ac56-4ae6-9b40-000000000017"],
  ["ask hit", "/api/v1/asks/331ed017-ac56-4ae6-9b40-000000000018"],
])("a missing related %s leaves the cited decision eligible", async (name, path) => {
  await withDailyLearningFixture(async (fixture) => {
    const firstLink = `dispatch://CASE-24/comment/${firstId}`;
    const id = path.slice(path.lastIndexOf("/") + 1);
    const later = { id: 17, at: "2026-12-30T03:00:00Z", text: "Use the verified replica." };
    if (name === "comment hit") {
      await fixture.update({
        events: [first, later],
        searchResults: [{ kind: "comment", id, author: { kind: "user", proven: true, id: owner } }],
      });
    } else if (name === "ask hit") {
      await fixture.update({
        events: [
          first,
          {
            ...later,
            type: "ask.answered",
            payload: {
              id,
              kind: "question",
              question: "Which replica should we use?",
              issue_key: "CASE-24",
              answer: { user: owner, at: later.at, text: later.text, selected: [] },
            },
          },
        ],
        searchResults: [{ kind: "ask", id, ask: { answer: { user: owner } } }],
      });
    } else {
      await fixture.update({ events: [first] });
    }
    await fixture.update({ missingRead: { path, once: true } });
    const run = await fixture.run();
    expect(run.exitCode, run.stderr).toBe(0);
    await requested(fixture, path);
    expect((await fixture.read()).missingRead).toBeUndefined();
    expect((await fixture.rows()).filter(({ verdict }) => verdict === "cannot_judge")).toEqual([]);
    expect(await fixture.reports()).toEqual([]);
    await proposedFrom(fixture, firstLink);
  });
});

test("a missing project Spec list leaves a different project eligible", async () => {
  await withDailyLearningFixture(async (fixture) => {
    const path = "/api/v1/projects/CASE/artifacts?unlinked=true";
    await fixture.update({
      events: [first, { ...second, project: "OTHER" }],
      missingRead: { path },
    });
    const run = await fixture.run();
    expect(run.exitCode, run.stderr).toBe(0);
    await terminalRead(fixture, path, "dispatch://CASE");
    await proposedFrom(fixture, secondLink.replace("CASE-24", "OTHER-24"));
  });
});

test.each([
  ["current", `${artifactPath}/text?blocks=true`],
  ["baseline", `${artifactPath}/text?blocks=true&as_of=2026-12-30T00%3A00%3A00.000Z`],
])("a missing %s Spec snapshot leaves a same-project Spec eligible", async (name, path) => {
  await withDailyLearningFixture(async (fixture) => {
    const baseline = name === "baseline";
    const event = baseline ? { ...second, at: "2026-12-30T23:01:00Z" } : second;
    await fixture.update({ events: [event], otherSpecInCase: true, missingRead: { path } });
    const day = baseline ? "2026-12-31" : "2026-12-30";
    const run = await fixture.run(day);
    expect(run.exitCode, run.stderr).toBe(0);
    await terminalRead(fixture, path, artifactRef);
    await proposedFrom(fixture, secondLink, day, otherSpec);
  });
});

const versionOneVisibleAt = "2026-12-29T21:00:00.000002Z";
const ownerVersion = {
  number: 2,
  markdown: "Restore the verified backup after setting up traffic.\n",
  created_at: "2026-12-30T23:00:00.123456Z",
  authors: [{ kind: "user", id: owner, proven: true }],
};
const historySeed = {
  paragraphs: [ownerVersion.markdown.trimEnd()],
  versions: [
    {
      number: 1,
      markdown: "Restore after switching traffic.\n",
      created_at: "2026-12-29T21:00:00.000001Z",
    },
    ownerVersion,
  ],
  events: [
    second,
    {
      id: 14,
      at: ownerVersion.created_at,
      type: "artifact.version" as const,
      text: ownerVersion.markdown,
      version: 2,
      issue: null,
      artifact,
    },
  ],
  otherSpecInCase: true,
};

test.each([
  ["owner version", `${artifactPath}/versions/2`],
  ["previous version", `${artifactPath}/versions/1`],
  ["version 1 visibility", artifactPath],
  [
    "version 1 blocks",
    `${artifactPath}/text?blocks=true&as_of=${encodeURIComponent(versionOneVisibleAt)}`,
  ],
  [
    "owner version blocks",
    `${artifactPath}/text?blocks=true&as_of=${encodeURIComponent(ownerVersion.created_at)}`,
  ],
])("a missing %s leaves an independent Spec proposal", async (_name, path) => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({ ...historySeed, missingRead: { path } });
    const run = await fixture.run("2026-12-30", "historical", "2026-12-30T23:45:00Z");
    expect(run.exitCode, run.stderr).toBe(0);
    await terminalRead(fixture, path, artifactRef);
    await proposedFrom(fixture, secondLink, "2026-12-30", otherSpec);
  });
});

test("a mismatched immutable version snapshot gives one verdict and leaves a sibling Spec eligible", async () => {
  await withDailyLearningFixture(async (fixture) => {
    await fixture.update({
      ...historySeed,
      wrongHistoricalMarkdown: "Different wording from the document.\n",
    });
    const run = await fixture.run("2026-12-30", "historical", "2026-12-30T23:45:00Z");
    expect(run.exitCode, run.stderr).toBe(0);
    await requested(
      fixture,
      `${artifactPath}/text?blocks=true&as_of=${encodeURIComponent(ownerVersion.created_at)}`
    );
    const verdicts = (await fixture.rows()).filter(({ verdict }) => verdict === "cannot_judge");
    expect(verdicts).toEqual([
      expect.objectContaining({
        item: artifactRef,
        required_read: `${artifactPath}/versions/2 historical blocks`,
      }),
    ]);
    expect(await fixture.reports()).toEqual([
      expect.objectContaining({
        failure: expect.objectContaining({ item: artifactRef, key: verdicts[0]?.failure_key }),
      }),
    ]);
    await proposedFrom(fixture, secondLink, "2026-12-30", otherSpec);
  });
});

test.each([
  ["metadata", artifactPath, 0],
  ["current snapshot", `${artifactPath}/text?blocks=true`, 1],
] as const)(
  "a stale edit with missing %s leaves a sibling renewal eligible",
  async (_name, path, after) => {
    await withDailyLearningFixture(async (fixture) => {
      await fixture.update({ events: [first], otherSpecInCase: true });
      const initial = await fixture.run();
      expect(initial.exitCode, initial.stderr).toBe(0);
      expect((await fixture.read()).asks[0]?.options).toHaveLength(4);
      await fixture.answer(["Edit 1", "Edit 3"], "Apply the first change in each document.");
      await fixture.update({
        paragraphs: ["The owner revised the first paragraph.", "Keep the last healthy replica."],
      });
      const settled = await fixture.run("2026-12-30", "settle-stale");
      expect(settled.exitCode, settled.stderr).toBe(0);
      expect(
        (await fixture.rows()).filter(
          ({ type, state }) => type === "learning_edit" && state === "stale"
        )
      ).toHaveLength(2);
      await fixture.update({ requests: [], missingRead: { path, after } });
      const day = "2026-12-31";
      const run = await fixture.run(day, "renew-stale");
      expect(run.exitCode, run.stderr).toBe(0);
      await terminalRead(fixture, path, artifactRef);
      expect(
        (await fixture.rows()).find((row) => row.type === "learning_day" && row.day === day)?.edits
      ).toEqual([expect.objectContaining({ artifact: otherSpec, supersedes: expect.any(String) })]);
    });
  }
);
