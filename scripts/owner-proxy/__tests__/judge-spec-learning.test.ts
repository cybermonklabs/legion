import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { JudgeReadHttpAnswer } from "../../../skills/owner-proxy/scripts/lib/judge-read-failures.ts";
import { readJudgeSpecGuidance } from "../../../skills/owner-proxy/scripts/lib/judge-spec-guidance.ts";
import { encodePublicLearningOption } from "../../../skills/owner-proxy/scripts/lib/learning-public-receipt.ts";
import { readVisibleVersionBlocks } from "../../../skills/owner-proxy/scripts/lib/learning-version-text.ts";
import {
  privateJudgeEnvironment,
  runInPrivateJudgeWorker,
} from "./fixtures/private-judge-environment.ts";

const artifact = "11111111-1111-4111-8111-111111111111";
const ask = "33333333-3333-4333-8333-333333333333";
const owner = "owner@example.test";
const ref = "dispatch://PROJECT/artifact/spec-queue-md";
const source = "dispatch://PROJECT-2/comment/44444444-4444-4444-8444-444444444444";
const learningAsk = `dispatch://LEARN-1/ask/${ask}`;
const baseAt = "2026-05-11T12:00:00.000Z";
const nativeApprovedAt = "2026-05-12T12:00:00.000Z";
const openedAt = "2026-05-13T11:00:00.000Z";
const answeredAt = "2026-05-13T11:30:00.000Z";
const writtenAt = "2026-05-13T12:00:00.000Z";
const draftAt = "2026-05-14T12:00:00.000Z";
const guidanceAt = "2026-05-15T12:00:00.000Z";
const base = "Café first.\n\nKeep the old queue.\n";
const approved = "Café first.\n\nUse the new queue.\n";
const draft = "Café first.\n\nUse the new queue immediately.\n";
const summary = `Learning edit: ${learningAsk} Edit 1\nWrite key: owner-proxy:${"a".repeat(64)}`;
const modules = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url);
const temporaryDirectory = temporaryDirectories("owner-proxy-spec-learning");
const approvalEvents = `/api/v1/artifacts/${artifact}/events?order=desc&limit=100`;
const config = {
  path: "/fixture/owner-proxy.json",
  owner: { email: owner, github: "fixture-owner" },
  specs: { PROJECT: [ref] },
  learning_to: "LEARN-1",
} satisfies Pick<ProxyConfig, "path" | "owner" | "specs" | "learning_to">;

function blocks(markdown: string) {
  return [
    { id: "first", type: "paragraph", from: 0, to: Buffer.byteLength("Café first.") },
    {
      id: "second",
      type: "paragraph",
      from: Buffer.byteLength("Café first.\n\n"),
      to: Buffer.byteLength(markdown) - 1,
    },
  ];
}

function capturedSources(draftSummary = summary) {
  const writer = { kind: "session", id: "test-writer", proven: true };
  const person = { kind: "user", id: owner, proven: true };
  const baseVersion = { number: 1, created_at: baseAt, markdown: base, blocks: blocks(base) };
  const approvedVersion = {
    number: 2,
    created_at: writtenAt,
    markdown: approved,
    blocks: blocks(approved),
    summary,
  };
  const draftVersion = {
    number: 3,
    created_at: draftAt,
    markdown: draft,
    blocks: blocks(draft),
    summary: draftSummary,
  };
  const opened = {
    id: ask,
    issue_key: "LEARN-1",
    artifact_id: null,
    block_id: null,
    kind: "question",
    author: writer,
    multiple: true,
    asked_of: owner,
    opened_event_id: 20,
    question: `Which project spec edits do you approve for 2026-05-13? Select every edit to apply.\n\nOwner proxy request key: owner-proxy:${"b".repeat(64)}`,
    options: [
      {
        id: "b2",
        label: "Edit 1",
        description: encodePublicLearningOption({
          artifact,
          document: "spec-queue.md",
          project: "PROJECT",
          slug: "spec-queue-md",
          block: "second",
          baseVersion: 1,
          old: "Keep the old queue.",
          text: "Use the new queue.",
          source,
        }),
      },
    ],
  };
  const answer = {
    ...opened,
    state: "answered",
    answer: { user: owner, selected: ["Edit 1"], text: null, at: answeredAt },
  };
  const opening = {
    id: 20,
    seq: 5,
    type: "ask.opened",
    issue_key: "LEARN-1",
    artifact_id: null,
    created_at: openedAt,
    actor: writer,
    payload: opened,
  };
  const selection = {
    ...opening,
    id: 21,
    seq: 6,
    type: "ask.answered",
    actor: person,
    created_at: answeredAt,
    payload: answer,
  };
  const native = {
    id: artifact,
    project: "PROJECT",
    issue_key: null,
    kind: "doc",
    name: "spec-queue.md",
    slug: "spec-queue-md",
    created_at: baseAt,
    versions: [baseVersion, approvedVersion, draftVersion],
  };
  const publicReads = new Map<string, unknown>([
    ["/api/v1/projects/PROJECT/artifacts/spec-queue-md", native],
    [
      approvalEvents,
      [
        {
          seq: 2,
          type: "artifact.approved",
          created_at: nativeApprovedAt,
          payload: {
            artifact_id: artifact,
            version: 1,
            actor: person,
            kind: "person",
            carries_version: null,
          },
        },
      ],
    ],
    [`/api/v1/artifacts/${artifact}/versions/1?blocks=true`, baseVersion],
    [`/api/v1/artifacts/${artifact}/versions/2?blocks=true`, approvedVersion],
    [`/api/v1/artifacts/${artifact}/versions/3?blocks=true`, draftVersion],
  ]);
  const proofReads = new Map<string, unknown>([
    [`/api/v2/asks/${ask}`, { ...answer, ref: learningAsk }],
    ["/api/v1/issues/LEARN-1/events?ids=20", [opening]],
    ["/api/v1/issues/LEARN-1/events?after=5&order=asc&limit=100", [selection]],
    [`/api/v1/artifacts/${artifact}/versions/1`, baseVersion],
    [`/api/v1/artifacts/${artifact}`, native],
    [
      `/api/v1/artifacts/${artifact}/text?blocks=true`,
      { version: 1, markdown: base, blocks: blocks(base), unsettled: false },
    ],
  ]);
  return { publicReads, proofReads };
}

function readFrom(routes: ReadonlyMap<string, unknown>, expectedCut: (path: string) => string) {
  return async (path: string) => {
    const url = new URL(path, "https://fixture.example");
    expect(url.searchParams.getAll("as_of")).toEqual([expectedCut(url.pathname)]);
    url.searchParams.delete("as_of");
    const route = `${url.pathname}${url.search}`;
    if (!routes.has(route)) throw new Error(`Unexpected read ${path}`);
    return routes.get(route);
  };
}

test("Spec guidance advances through a selected learning edit and keeps its exact text after a draft", async () => {
  const { publicReads, proofReads } = capturedSources();
  const result = await readJudgeSpecGuidance(config, "PROJECT", {
    guidanceAt,
    read: readFrom(publicReads, () => guidanceAt),
    proofRead: readFrom(proofReads, (path) => (path.endsWith("/text") ? baseAt : guidanceAt)),
  });
  expect(result).toEqual({
    missing: [],
    specArtifacts: [artifact],
    documents: [
      {
        ref,
        artifact,
        nativeVersion: 1,
        version: 2,
        markdown: approved,
        approvedAt: writtenAt,
        learnedSources: [
          {
            source,
            ask: learningAsk,
            option: "Edit 1",
            version: 2,
            block: "second",
            approvedAt: writtenAt,
          },
        ],
      },
    ],
  });
});

test("Spec guidance reports the configured artifact even without an approved version", async () => {
  const { publicReads } = capturedSources();
  publicReads.set(approvalEvents, []);
  expect(
    await readJudgeSpecGuidance(config, "PROJECT", {
      guidanceAt,
      read: readFrom(publicReads, () => guidanceAt),
    })
  ).toEqual({ documents: [], missing: [ref], specArtifacts: [artifact] });
});

test("an unavailable learning receipt fails the guidance read instead of using the native base", async () => {
  const { publicReads } = capturedSources();
  await expect(
    readJudgeSpecGuidance(config, "PROJECT", {
      guidanceAt,
      read: readFrom(publicReads, () => guidanceAt),
      proofRead: async () => {
        throw new Error("Learning issue history is unavailable");
      },
    })
  ).rejects.toThrow("Learning issue history is unavailable");
});

test("a missing learning receipt leaves the last proven learned Spec version in force", async () => {
  const missingAsk = "55555555-5555-4555-8555-555555555555";
  const receiptPath = `/api/v2/asks/${missingAsk}`;
  const { publicReads, proofReads } = capturedSources(summary.replace(ask, missingAsk));
  const readProof = readFrom(proofReads, (path) => (path.endsWith("/text") ? baseAt : guidanceAt));
  const result = await readJudgeSpecGuidance(config, "PROJECT", {
    guidanceAt,
    read: readFrom(publicReads, () => guidanceAt),
    proofRead: async (path) => {
      if (path === `${receiptPath}?as_of=${encodeURIComponent(guidanceAt)}`)
        throw new JudgeReadHttpAnswer(path, 404);
      return readProof(path);
    },
  });
  expect(result.missing).toEqual([]);
  expect(result.documents).toHaveLength(1);
  expect(result.documents[0]).toMatchObject({
    version: 2,
    markdown: approved,
    approvedAt: writtenAt,
    learnedSources: [{ ask: learningAsk, version: 2 }],
  });
});

test.each([
  { route: `/api/v2/asks/${ask}`, status: 410 },
  { route: "/api/v1/issues/LEARN-1/events", status: 404 },
] as const)("learning proof propagates HTTP $status for $route", async ({ route, status }) => {
  const { publicReads, proofReads } = capturedSources();
  const readProof = readFrom(proofReads, () => guidanceAt);
  const failure = new JudgeReadHttpAnswer(route, status);
  await expect(
    readJudgeSpecGuidance(config, "PROJECT", {
      guidanceAt,
      read: readFrom(publicReads, () => guidanceAt),
      proofRead: async (path) => {
        if (new URL(path, "https://fixture.example").pathname === route) throw failure;
        return readProof(path);
      },
    })
  ).rejects.toBe(failure);
});

test("a later approval page shares the retry window until the whole history succeeds", async () => {
  const directory = temporaryDirectory();
  const { publicReads } = capturedSources();
  const firstFailureAt = new Date(Date.now() - 31 * 60_000).toISOString();
  const readName = `Spec guidance ${approvalEvents}`;
  const outcomes = await runInPrivateJudgeWorker<unknown[]>(
    `import { readJudgeSpecGuidance } from ${JSON.stringify(new URL("judge-spec-guidance.ts", modules).href)};
import { JudgeReadHttpFailure, withJudgeRead } from ${JSON.stringify(new URL("judge-read-failures.ts", modules).href)};
const { config, guidanceAt, approvalEvents, firstFailureAt, readName, routes } = workerData;
const work = {
  kind: "questions", project: "PROJECT", mode: "shadow", revision: null, entry_id: null, free_at: null,
  item: "dispatch://PROJECT-2/ask/33333333-3333-4333-8333-333333333333", arrived: guidanceAt,
};
const seed = new Error("Earlier approval history failure");
await withJudgeRead(config, work, readName, () => Promise.reject(seed), () => new Date(firstFailureAt))
  .catch((error) => { if (error !== seed) throw error; });
const outcomes = [];
for (const [before, unavailable] of [[101, true], [102, false], [103, true]]) {
  const read = async (path) => {
    const url = new URL(path, "https://fixture.example");
    if (url.searchParams.get("as_of") !== guidanceAt) throw new Error("Missing guidance cutoff");
    url.searchParams.delete("as_of");
    const route = url.pathname + url.search;
    if (route === approvalEvents)
      return Array.from({ length: 100 }, (_, offset) => ({ seq: before + 99 - offset, type: "comment.created" }));
    if (route === approvalEvents + "&before=" + before) {
      if (unavailable) throw new JudgeReadHttpFailure(route, 503);
      return routes.get(approvalEvents);
    }
    if (!routes.has(route)) throw new Error("Unexpected read " + path);
    return routes.get(route);
  };
  outcomes.push(await readJudgeSpecGuidance(config, "PROJECT", { guidanceAt, work, read }).then(
    (guidance) => guidance.documents[0]?.version,
    (error) => ({ read: error.read, firstFailureAt: error.firstFailureAt, status: error.status })
  ));
}
parentPort.postMessage(outcomes);`,
    privateJudgeEnvironment(directory),
    {
      config: { ...config, path: join(directory, "config.json"), learning_to: undefined },
      guidanceAt,
      approvalEvents,
      firstFailureAt,
      readName,
      routes: publicReads,
    }
  );
  expect(outcomes).toEqual([
    { read: readName, firstFailureAt, status: 503 },
    1,
    { read: undefined, firstFailureAt: undefined, status: 503 },
  ]);
});

test("an immutable Spec snapshot reports a mismatch when the visible blocks differ", async () => {
  const path = `/api/v1/artifacts/${artifact}/text?blocks=true&as_of=${encodeURIComponent(writtenAt)}`;
  const read = async (request: string) => {
    expect(request).toBe(path);
    return { version: 3, markdown: draft, blocks: blocks(draft), unsettled: false };
  };
  const failure = await readVisibleVersionBlocks(read, artifact, 2, {
    number: 2,
    created_at: writtenAt,
    markdown: approved,
  }).catch((error: Error) => error);
  expect(failure).toBeInstanceOf(Error);
  expect(Object.getPrototypeOf(failure).constructor.name).toBe("VersionTextMismatch");
});
