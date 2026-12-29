import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { approvalOf } from "../build-corpus";
import { optionsOf } from "../corpus-io";
import { DispatchRefusedError } from "../dispatch-read";
import { askReferences, type HistoricalEvent, rowForItem, sealPacket } from "../owner-evidence";

const item = {
  id: "projection",
  t: "2026-01-03T00:00:00Z",
  item: "dispatch://ACME-1/ask/ask-1",
  bar: "act",
  settled_by: "private",
};
const event = (payload: Record<string, unknown>): HistoricalEvent => ({
  id: 1,
  seq: 1,
  issue_key: "ACME-1",
  project: "ACME",
  type: "ask.opened",
  created_at: "2026-01-01T00:00:00Z",
  actor: null,
  payload,
});

test.each([
  { artifact_id: "single", name: "single.md", version: 4 },
  {
    artifact_id: "lead",
    version: 9,
    documents: [
      { artifact_id: "first", name: "first.md", version: 4 },
      { artifact_id: "second", version: 7, requested_version: 6 },
    ],
  },
])(
  "sealed approval rows use the corpus projection without inventing a requested version",
  (approval) => {
    const payload = {
      id: "ask-1",
      kind: "approval",
      question: "Approve these documents?",
      options: [
        { id: "yes", label: "Approve", description: null },
        { id: 7, label: "Other" },
        null,
      ],
      approval,
      approval_artifact: { slug: "primary-md", primary: true },
    };
    const row = rowForItem(item, [event(payload)]);
    expect(row.approval).toEqual(approvalOf(payload));
    expect(row.approval).toMatchObject({ artifactSlug: "primary-md", artifactPrimary: true });
    expect(row.approval?.documents[0].requestedVersion).toBeNull();
    expect(row.approval?.documents[0].version).toBe(4);
    expect(row.options).toEqual(optionsOf(payload.options));
    expect(row.selected).toEqual([]);
    expect(row.verdict).toBeNull();
  }
);

test("shared ask references retain issue and project-document asks, without neighbours or duplicates", () => {
  const issue = "dispatch://ACME-1/ask/ask-1";
  const project = "dispatch://ACME/artifact/runbook-md/ask/ask-2";
  const text = `[request](${issue}), <${project}>. Again ${issue}! Not an ask: dispatch://ACME-1/comment/comment-1 or dispatch://ACME/artifact/runbook-md@v2/ask/invalid`;
  expect(askReferences(text)).toEqual([issue, project]);
  const row = rowForItem({ ...item, item: project }, [
    event({ id: "ask-2", question: "A project question", options: [{ label: "Keep" }] }),
  ]);
  expect(row).toMatchObject({
    askId: "ask-2",
    issueKey: null,
    project: "ACME",
    question: "A project question",
  });
});

const directory = temporaryDirectory("project-citation-history-");
const owner = "owner@example.com";
const issueAsk = "dispatch://ACME-1/ask/ask-1";
const projectAsk = "dispatch://ACME/artifact/runbook-md/ask/ask-2";
const projectComment = "dispatch://ACME/artifact/runbook-md/comment/owner-note";
const metadataPath = "/api/v1/projects/ACME/artifacts/runbook-md";
const historyPath = "/api/v1/artifacts/runbook-document/events";
const initial = [
  event({
    id: "ask-1",
    kind: "question",
    question: "Which issue records should stay?",
    options: [{ label: "Keep issue records" }, { label: "Remove issue records" }],
  }),
];
const artifact = {
  id: "runbook-document",
  name: "runbook.md",
  kind: "doc",
  versions: [{ number: 1, created_at: "2026-01-01T00:00:00Z" }],
  markdown: "CURRENT_DOCUMENT_BODY dispatch://ACME-999/comment/do-not-follow",
};
const projectEvent = (
  seq: number,
  type: string,
  created_at: string,
  payload: Record<string, unknown>,
  actor: HistoricalEvent["actor"] = { kind: "session", id: "requester" }
) => ({
  id: 1000 + seq,
  seq,
  issue_key: null,
  artifact_id: artifact.id,
  project: "ACME",
  type,
  created_at,
  actor,
  payload,
});

test("sealPacket keeps a healthy issue-only ask without fetching a cited history", async () => {
  const reads: string[] = [];
  const packet = await sealPacket({
    item,
    framing: "Judge this question",
    events: initial,
    corpus: [],
    history: [],
    source: {
      read: async (path) => {
        reads.push(path);
        throw new Error(`An issue-only packet must not fetch ${path}`);
      },
    },
    cache: join(directory, "issue-only"),
    person: owner,
  });
  expect(reads).toEqual([]);
  expect(packet.decision).toEqual({
    kind: "question",
    options: ["Keep issue records", "Remove issue records"],
  });
});

test("sealPacket acquires project-document actual asks and only directly cited dated owner words", async () => {
  const reads: string[] = [];
  const before = "2026-01-02T12:00:00Z";
  const after = "2026-01-04T00:00:00Z";
  const first = [
    projectEvent(1, "ask.opened", "2026-01-01T01:00:00Z", {
      id: "ask-2",
      artifact_id: artifact.id,
      kind: "question",
      question: "Which runbook records should stay?",
      options: [{ label: "Keep runbook records" }, { label: "Remove runbook records" }],
    }),
    projectEvent(
      2,
      "comment.created",
      before,
      {
        id: "owner-note",
        body: "Keep the dated runbook evidence.",
      },
      { kind: "user", id: owner }
    ),
    ...Array.from({ length: 198 }, (_, index) =>
      projectEvent(index + 3, "artifact.version", "2026-01-01T02:00:00Z", {
        markdown: "UNCITED_ARTIFACT_HISTORY",
      })
    ),
  ];
  const second = [
    projectEvent(
      201,
      "comment.edited",
      after,
      {
        id: "owner-note",
        body: "LATER_OWNER_REVISION",
      },
      { kind: "user", id: owner }
    ),
    projectEvent(
      202,
      "comment.created",
      before,
      {
        id: "uncited",
        body: "UNCITED_OWNER_NEIGHBOUR",
      },
      { kind: "user", id: owner }
    ),
    projectEvent(203, "ask.edited", after, {
      id: "ask-2",
      question: "LATER_PROJECT_QUESTION",
      options: [{ label: "LATER_OPTION" }],
    }),
  ];
  const packet = await sealPacket({
    item: {
      ...item,
      item: `${issueAsk} and ${projectAsk}. Evidence: ${projectComment}. Again ${projectAsk}. Mention only: dispatch://OTHER/artifact/unrelated`,
    },
    framing: "Judge both actual asks",
    events: initial,
    corpus: [],
    history: [],
    source: {
      read: async (path) => {
        reads.push(path);
        if (path === metadataPath || path === `/api/v1/artifacts/${artifact.id}`) return artifact;
        if (path === `${historyPath}?after=0&limit=200`) return first;
        if (path === `${historyPath}?after=200&limit=200`) return second;
        if (path === `/api/v1/artifacts/${artifact.id}/versions/1`)
          return { markdown: "HISTORICAL_DOCUMENT_BODY", created_at: "2026-01-01T00:00:00Z" };
        throw new Error(`Unexpected history acquisition: ${path}`);
      },
    },
    cache: join(directory, "issue-and-project"),
    person: owner,
  });
  expect(reads.filter((path) => path.startsWith(historyPath))).toEqual([
    `${historyPath}?after=0&limit=200`,
    `${historyPath}?after=200&limit=200`,
  ]);
  expect(reads.filter((path) => path === metadataPath)).toHaveLength(1);
  expect(packet.decision.asks).toEqual([
    {
      source: issueAsk,
      kind: "question",
      question: "Which issue records should stay?",
      options: ["Keep issue records", "Remove issue records"],
      multiple: false,
    },
    {
      source: projectAsk,
      kind: "question",
      question: "Which runbook records should stay?",
      options: ["Keep runbook records", "Remove runbook records"],
      multiple: false,
    },
  ]);
  expect(packet.decision.asks?.map((ask) => ask.source)).toEqual(
    askReferences(`${issueAsk} and ${projectAsk}`)
  );
  expect(packet.ownerWords).toEqual([
    expect.objectContaining({
      at: before,
      source: projectComment,
      text: "Keep the dated runbook evidence.",
      actor: { kind: "user", id: owner },
    }),
  ]);
  expect(packet.newestAt).toBe(before);
  expect(packet.recordTimes).toContain(before);
  expect(packet.recordTimes).not.toContain(after);
  for (const excluded of [
    "CURRENT_DOCUMENT_BODY",
    "UNCITED_ARTIFACT_HISTORY",
    "LATER_OWNER_REVISION",
    "UNCITED_OWNER_NEIGHBOUR",
    "LATER_PROJECT_QUESTION",
  ])
    expect(packet.evidence).not.toContain(excluded);
});

test.each([403, 404, 408, 429, 500, null])(
  "sealPacket preserves cited project history refusal/failure semantics for %s",
  async (status) => {
    const failure =
      status === null
        ? new Error("project history network failed")
        : new DispatchRefusedError(historyPath, status, "project history unavailable");
    const reads: string[] = [];
    const pending = sealPacket({
      item: { ...item, item: `${issueAsk}. Evidence: ${projectComment}` },
      framing: "Judge this question",
      events: initial,
      corpus: [],
      history: [],
      source: {
        read: async (path) => {
          reads.push(path);
          if (path === metadataPath) return artifact;
          if (path === `${historyPath}?after=0&limit=200`) throw failure;
          throw new Error(`Unexpected refusal-control read: ${path}`);
        },
      },
      cache: join(directory, `refusal-${status}`),
      person: owner,
    });
    if (status === 403 || status === 404) {
      const packet = await pending;
      expect(packet.omissions).toEqual([
        `${projectComment}: cited record not readable (HTTP ${status})`,
      ]);
      expect(packet.ownerWords).toEqual([]);
    } else {
      await expect(pending).rejects.toBe(failure);
    }
    expect(reads).toEqual([metadataPath, `${historyPath}?after=0&limit=200`]);
  }
);

test("sealPacket uses an acquired project ask as the primary request without supplied project events", async () => {
  const packet = await sealPacket({
    item: { ...item, item: projectAsk },
    framing: "Judge the project question",
    events: [],
    corpus: [],
    history: [],
    source: {
      read: async (path) => {
        if (path === metadataPath || path === `/api/v1/artifacts/${artifact.id}`) return artifact;
        if (path === `${historyPath}?after=0&limit=200`)
          return [
            projectEvent(1, "ask.opened", "2026-01-01T01:00:00Z", {
              id: "ask-2",
              artifact_id: artifact.id,
              kind: "question",
              question: "Which runbook records should stay?",
              options: [{ label: "Keep runbook records" }],
            }),
          ];
        if (path === `/api/v1/artifacts/${artifact.id}/versions/1`)
          return { markdown: "HISTORICAL_DOCUMENT_BODY", created_at: "2026-01-01T00:00:00Z" };
        throw new Error(`Unexpected primary project ask read: ${path}`);
      },
    },
    cache: join(directory, "project-primary"),
    person: owner,
  });
  expect(packet.decision).toEqual({ kind: "question", options: ["Keep runbook records"] });
  expect(packet.evidence).toContain("Which runbook records should stay?");
  expect(packet.evidence).not.toContain("CURRENT_DOCUMENT_BODY");
});
