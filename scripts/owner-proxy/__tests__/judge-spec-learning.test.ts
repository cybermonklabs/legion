import { expect, test } from "bun:test";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { readJudgeSpecGuidance } from "../../../skills/owner-proxy/scripts/lib/judge-spec-guidance.ts";
import { encodePublicLearningOption } from "../../../skills/owner-proxy/scripts/lib/learning-public-receipt.ts";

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

function capturedSources() {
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
    summary,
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
      `/api/v1/artifacts/${artifact}/events?order=desc&limit=100`,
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
    [`/api/v1/asks/${ask}`, { ask: answer }],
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
