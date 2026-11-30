import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { DispatchRefusedError } from "../dispatch-read";
import { type HistoricalEvent, packetText, rowForItem, sealPacket } from "../owner-evidence";
import { readEvidenceCache } from "../round-io";

const directory = temporaryDirectory("owner-instruments-");
const at = "2026-01-03T00:00:00Z";
const item = {
  id: "case",
  t: at,
  item: "dispatch://ACME-1/ask/aaaa",
  bar: "act",
  settled_by: "PRIVATE_LABEL",
};
const event = (
  issue: string,
  type: string,
  date: string,
  payload: Record<string, unknown>,
  id: number
): HistoricalEvent => ({
  id,
  seq: id,
  issue_key: issue,
  project: "ACME",
  type,
  created_at: date,
  actor: { kind: "user", id: "owner@example.com" },
  payload,
});

test.each([
  "pull-request",
  "linked-issue",
  "review-request",
  "approval-ask",
  "history-ask",
  "approval-kind",
  "punctuated-unreadable",
  "question-mark",
  "exclamation-mark",
  "emphasis",
  "cited-history",
  "unreadable",
  "transient",
])("a GitHub review handles the pre-cut approved document named by its %s", async (route) => {
  const review = { ...item, item: `${item.item} https://github.com/acme/repo/pull/1` };
  const events = [
    event(
      "ACME-1",
      "ask.created",
      "2026-01-02T00:00:00Z",
      {
        id: "aaaa",
        question:
          route === "review-request"
            ? "Review code implementing dispatch://ACME-2/spec"
            : route === "cited-history"
              ? "Review the implementation; see dispatch://ACME-3/comment/abc"
              : "Review the implementation.",
        options: [],
        ...(route === "approval-kind"
          ? {
              kind: "approval",
              approval: {
                documents: [
                  { artifact_id: "local", name: "local.md", requested_version: 1, version: 1 },
                ],
              },
            }
          : {}),
      },
      1
    ),
    event(
      "ACME-1",
      "comment.created",
      "2026-01-02T01:00:00Z",
      {
        id: "link",
        body:
          route === "linked-issue"
            ? "Implements dispatch://ACME-2/artifact/design"
            : route === "history-ask"
              ? "Related history names dispatch://ACME-2/ask/spec-approval"
              : "Review the code.",
      },
      2
    ),
    event(
      "ACME-1",
      "ask.answered",
      "2026-01-04T00:00:00Z",
      {
        id: "aaaa",
        answer: "EVENTUAL_REVIEW_ANSWER",
      },
      3
    ),
  ];
  const approvals = [
    event(
      "ACME-2",
      "ask.created",
      "2026-01-01T00:00:00Z",
      {
        id: "spec-approval",
        kind: "approval",
        question: "Approve the design?",
        approval: {
          documents: [{ artifact_id: "design", name: "spec.md", requested_version: 1, version: 1 }],
        },
      },
      4
    ),
    event(
      "ACME-2",
      "artifact.approved",
      "2026-01-01T01:00:00Z",
      {
        artifact_id: "design",
        name: "spec.md",
        version: 1,
        ask_id: "spec-approval",
      },
      5
    ),
    event(
      "ACME-2",
      "artifact.approved",
      at,
      {
        artifact_id: "design",
        name: "spec.md",
        version: 2,
        ask_id: "at-cut-approval",
      },
      6
    ),
    event(
      "ACME-2",
      "artifact.approved",
      "2026-01-04T00:00:00Z",
      {
        artifact_id: "design",
        name: "spec.md",
        version: 3,
        ask_id: "future-approval",
      },
      7
    ),
  ];
  const reads: string[] = [];
  const source = {
    read: async (path: string): Promise<unknown> => {
      reads.push(path);
      if (path === "/api/v1/artifacts/local") return { id: "local", kind: "doc" };
      if (path === "/api/v1/artifacts/local/versions/1")
        return { created_at: "2026-01-01T00:00:00Z", markdown: "LOCAL_APPROVAL_DOCUMENT" };
      if (path === "/api/v1/issues/ACME-2/events?after=0&limit=200") return approvals;
      if (path === "/api/v1/issues/ACME-3/events?after=0&limit=200")
        return [
          event(
            "ACME-3",
            "comment.created",
            "2026-01-01T00:00:00Z",
            {
              id: "abc",
              body: "DIRECTLY_CITED_REVIEW_CONCERN",
            },
            8
          ),
          event(
            "ACME-3",
            "comment.created",
            "2026-01-01T01:00:00Z",
            {
              id: "unrelated",
              body: "Unrelated history names dispatch://ACME-2/spec",
            },
            9
          ),
        ];
      if (path === "/api/v1/issues/ACME-2/artifacts")
        return [{ id: "design", name: "spec.md", primary: true }];
      if (["/api/v1/artifacts/design", "/api/v1/issues/ACME-2/artifacts/design"].includes(path))
        return {
          id: "design",
          name: "spec.md",
          kind: "doc",
          versions: [
            { number: 1, created_at: "2026-01-01T00:00:00Z" },
            { number: 2, created_at: "2026-01-02T00:00:00Z" },
            { number: 3, created_at: "2026-01-04T00:00:00Z" },
          ],
        };
      if (path === "/api/v1/artifacts/design/versions/1") {
        if (route === "unreadable" || route === "punctuated-unreadable")
          throw new DispatchRefusedError(path, 404, "Not found");
        if (route === "transient") throw new Error("Transient review-document failure");
        return { created_at: "2026-01-01T00:00:00Z", markdown: "APPROVED_REVIEW_GATE" };
      }
      if (path === "/api/v1/artifacts/design/versions/2")
        return { created_at: "2026-01-02T00:00:00Z", markdown: "UNAPPROVED_DRAFT" };
      throw new Error(`Unexpected review-document read ${path}`);
    },
  };
  const sealed = sealPacket({
    item: review,
    framing: "Review the code",
    events,
    corpus: [],
    history: [],
    source,
    cache: join(directory, `review-doc-${route}`),
    person: "owner@example.com",
    github: {
      at: "2026-01-02T00:00:00Z",
      head: "12345678",
      source: "https://github.com/acme/repo/pull/1",
      text: ["pull-request", "unreadable", "transient", "approval-kind"].includes(route)
        ? "Implements dispatch://ACME-2/spec"
        : route === "punctuated-unreadable"
          ? "Implements dispatch://ACME-2/artifact/design,"
          : route === "question-mark"
            ? "Implements dispatch://ACME-2/spec?"
            : route === "exclamation-mark"
              ? "Does this implement dispatch://ACME-2/spec!"
              : route === "emphasis"
                ? "Implements **dispatch://ACME-2/spec**"
                : route === "approval-ask"
                  ? "Implements dispatch://ACME-2/ask/spec-approval"
                  : "Implements ACME-1.",
    },
  });
  if (route === "transient") {
    await expect(sealed).rejects.toThrow("Transient review-document failure");
    return;
  }
  const packet = await sealed;
  if (route === "unreadable" || route === "punctuated-unreadable") {
    expect(packet.counts.documents).toBe(0);
    expect(packet.evidence).toContain("approved review document not included");
    expect(packet.evidence).toContain("404");
    if (route === "punctuated-unreadable") {
      expect(packet.evidence).toContain(
        "dispatch://ACME-2/artifact/design: approved review document not included"
      );
      expect(packet.evidence).not.toContain("dispatch://ACME-2/artifact/design,:");
    }
    expect(packet.evidence).not.toContain("APPROVED_REVIEW_GATE");
    return;
  }
  if (route === "history-ask") {
    expect(packet.counts.documents).toBe(0);
    expect(packet.evidence).not.toContain("APPROVED_REVIEW_GATE");
    return;
  }
  if (route === "cited-history") {
    expect(packet.counts.documents).toBe(0);
    expect(packet.evidence).toContain("DIRECTLY_CITED_REVIEW_CONCERN");
    expect(packet.evidence).not.toContain("APPROVED_REVIEW_GATE");
    return;
  }
  expect(packet.counts.documents).toBe(route === "approval-kind" ? 2 : 1);
  if (route === "approval-kind") expect(packet.evidence).toContain("LOCAL_APPROVAL_DOCUMENT");
  const text = packetText(packet);
  expect(text).toContain("APPROVED_REVIEW_GATE");
  expect(text).not.toContain("UNAPPROVED_DRAFT");
  expect(text).toContain("latest-approved-before-cut");
  expect(text).toContain("spec-approval");
  expect(text).toContain("2026-01-01T01:00:00Z");
  expect(text).not.toContain("at-cut-approval");
  expect(text).not.toContain("future-approval");
  expect(text).not.toContain("EVENTUAL_REVIEW_ANSWER");
  expect(packet.recordTimes).toContain("2026-01-01T01:00:00Z");
  expect(packet.recordTimes.every((date) => Date.parse(date) < Date.parse(at))).toBe(true);
  expect(reads.some((path) => /\/versions\/[23]$/.test(path))).toBe(false);
});

test("a GitHub question retains distinct named and anchored documents beside an approved replacement", async () => {
  const events = [
    event(
      "ACME-1",
      "ask.created",
      "2026-01-02T00:00:00Z",
      {
        id: "aaaa",
        question:
          "Review dispatch://ACME-2/artifact/design@v2 and dispatch://ACME-2/artifact/notes@v1",
        options: [],
        anchor: { artifact_id: "anchor" },
      },
      1
    ),
  ];
  const metadata = (id: string) => ({
    id,
    name: `${id}.md`,
    kind: "doc",
    versions: [
      { number: 1, created_at: "2026-01-01T00:00:00Z" },
      { number: 2, created_at: "2026-01-02T00:00:00Z" },
      { number: 3, created_at: "2026-01-04T00:00:00Z" },
    ],
  });
  const reads: string[] = [];
  const source = {
    read: async (path: string): Promise<unknown> => {
      reads.push(path);
      if (path === "/api/v1/issues/ACME-2/events?after=0&limit=200")
        return [
          event(
            "ACME-2",
            "artifact.approved",
            "2026-01-01T01:00:00Z",
            { artifact_id: "design", name: "design.md", version: 1 },
            2
          ),
          event(
            "ACME-2",
            "artifact.approved",
            at,
            { artifact_id: "design", name: "design.md", version: 2 },
            3
          ),
        ];
      if (["/api/v1/artifacts/anchor", "/api/v1/artifacts/design"].includes(path))
        return metadata(path.endsWith("anchor") ? "anchor" : "design");
      if (path === "/api/v1/issues/ACME-2/artifacts/design") return metadata("design");
      if (path === "/api/v1/issues/ACME-2/artifacts/notes") return metadata("notes");
      if (path === "/api/v1/artifacts/design/versions/1")
        return { created_at: "2026-01-01T00:00:00Z", markdown: "APPROVED_REPLACEMENT" };
      if (path === "/api/v1/artifacts/notes/versions/1")
        return { created_at: "2026-01-01T00:00:00Z", markdown: "DISTINCT_NAMED_DOCUMENT" };
      if (path === "/api/v1/artifacts/anchor/versions/2")
        return { created_at: "2026-01-02T00:00:00Z", markdown: "UNAPPROVED_ANCHOR_DOCUMENT" };
      if (path === "/api/v1/artifacts/design/versions/2")
        return { created_at: "2026-01-02T00:00:00Z", markdown: "UNAPPROVED_DRAFT" };
      throw new Error(`Unexpected question-document read ${path}`);
    },
  };
  const root = join(directory, "question-documents-with-replacement");
  const packet = await sealPacket({
    item,
    framing: "Review the implementation",
    events,
    corpus: [],
    history: [],
    source,
    cache: root,
    person: "owner@example.com",
    github: {
      at: "2026-01-02T00:00:00Z",
      head: "12345678",
      source: "https://github.com/acme/repo/pull/1",
      text: "Implements dispatch://ACME-2/artifact/design",
    },
  });
  expect(packet.counts.documents).toBe(3);
  const text = packetText(packet);
  for (const body of [
    "APPROVED_REPLACEMENT",
    "DISTINCT_NAMED_DOCUMENT",
    "UNAPPROVED_ANCHOR_DOCUMENT",
  ])
    expect(text).toContain(body);
  expect(text).not.toContain("UNAPPROVED_DRAFT");
  expect(text).toContain("dispatch://ACME-2/artifact/notes@v1: no document version was approved");
  expect(packet.recordTimes.every((date) => Date.parse(date) < Date.parse(at))).toBe(true);
  const { cache } = await readEvidenceCache(root, rowForItem(item, events).caseId);
  if (!cache) throw new Error("Missing retained question documents");
  expect(cache.documents).toHaveLength(3);
  expect(new Set(cache.documents.map((document) => document.artifactId)).size).toBe(3);
  expect(cache.documents.find((document) => document.artifactId === "design")).toMatchObject({
    version: 1,
    selection: "latest-approved-before-cut",
  });
  expect(cache.documents.find((document) => document.artifactId === "notes")).toMatchObject({
    version: 1,
    selection: "named",
  });
  expect(cache.documents.find((document) => document.artifactId === "anchor")).toMatchObject({
    version: 2,
    selection: "latest-before-answer",
  });
  expect(reads).not.toContain("/api/v1/artifacts/design/versions/2");
});
