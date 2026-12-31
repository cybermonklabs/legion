import { expect, test } from "bun:test";
import { dailySourceThrough } from "../../../skills/owner-proxy/scripts/lib/learning-daily-store.ts";
import { dailyRunInput } from "../../../skills/owner-proxy/scripts/lib/learning-run-input.ts";
import { collectDirectSpecEdits } from "../../../skills/owner-proxy/scripts/lib/learning-run-input-owner-edits.ts";

const owner = "owner@example.test";
const anchor = "2026-12-27T00:00:00.000Z";
const lastCut = "2026-12-29T08:50:00.000Z";
const runStartedAt = new Date("2026-12-31T09:07:00.000Z");
const sourceRow = { type: "learning_source", learning_owner: owner, source_from: anchor };
const savedDay = {
  type: "learning_day",
  learning_owner: owner,
  day: "2026-12-29",
  state: "final",
  edits: [],
  source_cursor: 40,
  source_cursor_at: lastCut,
};

test("resumes at the completed cut across a skipped day and leaves the unsettled suffix for the next run", () => {
  const records = [sourceRow, savedDay];
  const run = dailyRunInput(records, owner, runStartedAt);
  expect(run.sourceStart.toISOString()).toBe(anchor);
  expect(run.from.toISOString()).toBe(lastCut);
  expect(run.to.toISOString()).toBe("2026-12-31T08:57:00.000Z");
  expect(run.after).toBe(40);

  const captured = [
    { id: 41, created_at: "2026-12-31T08:57:00Z" },
    { id: 42, created_at: "2026-12-31T08:57:00.000001Z" },
    { id: 43, created_at: "2026-12-31T08:56:59Z" },
  ];
  const through = dailySourceThrough(captured, run.to, 43, run.after);
  const completed = dailyRunInput(records, owner, runStartedAt, {
    head: 43,
    through,
    complete: true,
  });
  expect(completed.checkpoint).toEqual({ id: 41, at: "2026-12-31T08:57:00.000Z" });
});

test("resumes a legacy numeric cursor and leaves a partial or unproved empty read without a completed cut", () => {
  const records = [
    sourceRow,
    {
      type: "learning_day",
      learning_owner: owner,
      day: "2026-12-29",
      state: "final",
      edits: [],
      source_cursor: 40,
    },
  ];
  const partial = dailyRunInput(records, owner, runStartedAt, {
    head: 44,
    through: 43,
    complete: false,
  });
  expect(partial.after).toBe(40);
  expect(partial.from.toISOString()).toBe(anchor);
  expect(partial.checkpoint).toBeUndefined();
  expect(
    dailyRunInput([sourceRow], owner, runStartedAt, { head: 0, through: 0, complete: true })
      .checkpoint
  ).toBeUndefined();
  expect(
    dailyRunInput(records, owner, runStartedAt, { head: 44, through: undefined, complete: true })
      .checkpoint
  ).toBeUndefined();

  const resumed = dailyRunInput(
    [sourceRow, savedDay, { ...records[1], day: "2026-12-30", source_cursor: undefined }],
    owner,
    runStartedAt,
    { head: 40, through: 40, complete: true }
  );
  expect(resumed.from.toISOString()).toBe(lastCut);
  expect(resumed.checkpoint).toEqual({ id: 40, at: "2026-12-31T08:57:00.000Z" });
});

const artifact = "231ed017-ac56-4ae6-9b40-000000000017";
const spec = {
  artifact,
  project: "CASE",
  document: "spec-shipping.md",
  slug: "spec-shipping-md",
  version: 3,
};
const directOwner = { kind: "user", id: owner, proven: true };
const anotherUser = { ...directOwner, id: "another@example.test" };
const proxy = { kind: "session", id: "proxy-session", proven: true };
const delegatedOwner = {
  ...directOwner,
  act: { session: proxy.id, token_id: "proxy-token", session_proven: true },
};
const original = "Switch traffic after the first green check.";
const replacement = "Wait for two green checks — then switch traffic.";
const unchanged = "Record the outcome in the release log.";
const versions = [
  {
    number: 1,
    created_at: "2026-12-28T15:00:00.020817Z",
    authors: [anotherUser],
    markdown: `${original}\n\n${unchanged}\n`,
  },
  {
    number: 2,
    created_at: "2026-12-29T08:46:00.012359Z",
    authors: [directOwner],
    markdown: `${replacement}\n\n${unchanged}\n`,
  },
];
const lateOwnerEdit = {
  id: 41,
  created_at: "2026-12-29T08:46:00.013102Z",
  type: "artifact.version",
  project: spec.project,
  artifact_id: artifact,
  issue_key: null,
  actor: directOwner,
  payload: {
    artifact_id: artifact,
    name: spec.document,
    version: {
      number: 2,
      created_at: versions[1].created_at,
      named: false,
      summary: null,
      authors: [directOwner],
    },
  },
};
const run = dailyRunInput([sourceRow, savedDay], owner, runStartedAt);
const bounds = { ...run, head: 50 };

function exactReads() {
  return {
    async readVersion(path: string) {
      if (path === `/api/v1/artifacts/${artifact}/versions/1`) return versions[0];
      if (path === `/api/v1/artifacts/${artifact}/versions/2`) return versions[1];
      throw new Error(`Unexpected native version read: ${path}`);
    },
    async readSnapshot(id: string, asOf: string) {
      const version = versions.find(({ created_at }) => created_at === asOf);
      if (id !== artifact || !version)
        throw new Error(`Unexpected exact snapshot read: ${id} at ${asOf}`);
      return {
        version: version.number,
        markdown: version.markdown,
        paragraphs: new Map([
          ["traffic", version.number === 1 ? original : replacement],
          ["log", unchanged],
        ]),
      };
    },
  };
}

function unexpectedFailure(_project: string, _ref: string, failure: unknown): never {
  throw failure;
}

test("reads a late direct owner edit from both exact versions and protects only its changed block", async () => {
  const earlyAndAlreadyRead = { ...lateOwnerEdit, id: 40 };
  const afterTheCut = { ...lateOwnerEdit, id: 42, created_at: "2026-12-31T08:57:00.000001Z" };
  const afterTheHead = { ...lateOwnerEdit, id: 51 };
  const result = await collectDirectSpecEdits(
    [earlyAndAlreadyRead, lateOwnerEdit, afterTheCut, afterTheHead],
    [spec],
    owner,
    bounds,
    unexpectedFailure,
    exactReads()
  );
  expect([...result.protectedBlocks]).toEqual([[artifact, new Set(["traffic"])]]);
  expect(result.words).toEqual([
    expect.objectContaining({
      link: "dispatch://CASE/artifact/spec-shipping-md#b-traffic@v2",
      project: "CASE",
      eventId: 41,
      at: "2026-12-29T08:46:00.013102Z",
      text: "Wait for two green checks — then switch traffic.",
      specEdit: {
        artifact,
        beforeVersion: 1,
        afterVersion: 2,
        blocks: [
          {
            block: "traffic",
            before: "Switch traffic after the first green check.",
            after: "Wait for two green checks — then switch traffic.",
          },
        ],
      },
    }),
  ]);

  const atTheCut = { ...lateOwnerEdit, created_at: "2026-12-31T08:57:00Z" };
  const boundary = await collectDirectSpecEdits(
    [atTheCut, afterTheCut],
    [spec],
    owner,
    bounds,
    unexpectedFailure,
    exactReads()
  );
  expect(boundary.words.map(({ eventId, at }) => ({ eventId, at }))).toEqual([
    { eventId: 41, at: "2026-12-31T08:57:00Z" },
  ]);
  expect([...boundary.protectedBlocks]).toEqual([[artifact, new Set(["traffic"])]]);
});

test("does not attribute proxy, delegated, other-user, unverified or jointly authored edits to the owner", async () => {
  const events = [
    ...[proxy, delegatedOwner, anotherUser, { ...directOwner, proven: false }].map(
      (actor, index) => ({
        ...lateOwnerEdit,
        id: 41 + index,
        actor,
      })
    ),
    ...[[proxy], [delegatedOwner], [directOwner, anotherUser]].map((authors, index) => ({
      ...lateOwnerEdit,
      id: 45 + index,
      payload: { ...lateOwnerEdit.payload, version: { ...lateOwnerEdit.payload.version, authors } },
    })),
  ];
  const noRead = async () => {
    throw new Error("A non-owner edit triggered a document read");
  };
  const result = await collectDirectSpecEdits(events, [spec], owner, bounds, unexpectedFailure, {
    readVersion: noRead,
    readSnapshot: noRead,
  });
  expect(result.words).toEqual([]);
  expect(result.protectedBlocks.size).toBe(0);
});

test.each(["different immutable text", "no addressable blocks"])(
  "reports an unreadable edit with %s",
  async (fault) => {
    const failures: string[] = [];
    const reads = exactReads();
    const result = await collectDirectSpecEdits(
      [lateOwnerEdit],
      [spec],
      owner,
      bounds,
      (_project, ref) => {
        failures.push(ref);
      },
      {
        ...reads,
        async readSnapshot(id, asOf) {
          const snapshot = await reads.readSnapshot(id, asOf);
          if (fault === "no addressable blocks") return { ...snapshot, paragraphs: new Map() };
          return asOf === versions[0].created_at
            ? { ...snapshot, markdown: "An unrelated snapshot.\n" }
            : snapshot;
        },
      }
    );
    expect(result.words).toEqual([]);
    expect(result.protectedBlocks.size).toBe(0);
    expect(failures).toEqual(["dispatch://CASE/artifact/spec-shipping-md@v2"]);
  }
);
