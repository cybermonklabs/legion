import { expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { prepareC8Packet } from "../c8";
import { type HistoricalEvent, packetText, rowForItem, sealPacket } from "../owner-evidence";
import { assertNoLeak, renderCase, renderChecked } from "../render";
import { type ReplayedDocument, replayCase } from "../replay";
import { CACHE_VERSION, type CachedEvidence } from "../round-io";

const directory = temporaryDirectory("approval-target-version-");
const cut = "2026-01-03T00:00:00Z";
const person = "owner@example.com";
const item = {
  id: "edited-approval",
  t: cut,
  item: "dispatch://ACME-1/ask/aaaa",
  bar: "act",
  settled_by: "private",
};
const originalBody = "ORIGINAL_REQUEST_V29";
const targetBody =
  "DECISION_TARGET_V30\n\nApproval: approved v29 by an earlier review\n\nThe target changed.";
const approval = (version: number) => ({
  artifact_id: "design",
  name: "spec.md",
  version,
  requested_version: 29,
  documents: [{ artifact_id: "design", name: "spec.md", version, requested_version: 29 }],
});
const events: HistoricalEvent[] = [
  {
    id: 1,
    seq: 1,
    issue_key: "ACME-1",
    project: "ACME",
    type: "ask.opened",
    created_at: "2026-01-01T01:00:00Z",
    actor: { kind: "agent", id: "author" },
    payload: {
      id: "aaaa",
      kind: "approval",
      question: "Approve spec.md (version 29)?",
      approval: approval(29),
      options: [],
    },
  },
  {
    id: 2,
    seq: 2,
    issue_key: "ACME-1",
    project: "ACME",
    type: "ask.edited",
    created_at: "2026-01-02T01:00:00Z",
    actor: { kind: "agent", id: "author" },
    payload: {
      id: "aaaa",
      kind: "approval",
      question: "Approve spec.md (version 30)?",
      edited_at: "2026-01-02T01:00:00Z",
      approval: approval(30),
      options: [],
    },
  },
];
const row = rowForItem(item, events);
function sourceFor(targetAt = "2026-01-02T00:00:00Z") {
  const reads: string[] = [];
  return {
    reads,
    read: async (path: string): Promise<unknown> => {
      reads.push(path);
      if (path === "/api/v1/issues/ACME-1/events?after=0&limit=200") return events;
      if (path === "/api/v1/artifacts/design" || path === "/api/v1/issues/ACME-1/artifacts/design")
        return {
          id: "design",
          kind: "doc",
          name: "spec.md",
          current_version: 31,
          versions: [
            { number: 29, created_at: "2026-01-01T00:00:00Z" },
            { number: 30, created_at: targetAt },
            { number: 31, created_at: "2026-01-04T00:00:00Z" },
          ],
        };
      if (path === "/api/v1/artifacts/design/versions/29")
        return { number: 29, markdown: originalBody, created_at: "2026-01-01T00:00:00Z" };
      if (path === "/api/v1/artifacts/design/versions/30")
        return { number: 30, markdown: targetBody, created_at: targetAt };
      throw new Error(`Unexpected target-version read ${path}`);
    },
  };
}
const document = (markdown: string, version = 30): ReplayedDocument => ({
  artifactId: "design",
  name: "spec.md",
  version,
  requestedVersion: 29,
  markdown,
  bytes: Buffer.byteLength(markdown),
  sha256: null,
  versionCreatedAt: "2026-01-02T00:00:00Z",
  named: true,
  summary: null,
  refusal: null,
});

test("an edited approval replays and labels the decision-time target, retaining the original requested version", async () => {
  const source = sourceFor();
  const replayed = await replayCase(row, undefined, source.read);
  expect(row.approval?.documents[0]).toMatchObject({ version: 30, requestedVersion: 29 });
  expect(replayed.complete).toBe(true);
  expect(replayed.documents[0]).toMatchObject({
    version: 30,
    requestedVersion: 29,
    markdown: targetBody,
  });
  const rendered = renderChecked(row, replayed.documents, "assert-no-leak").text;
  expect(rendered).toContain("spec.md (version 30)");
  expect(rendered).toContain("DECISION_TARGET_V30");
  expect(rendered).not.toContain(originalBody);
  expect(source.reads).toContain("/api/v1/artifacts/design/versions/30");
  expect(source.reads).not.toContain("/api/v1/artifacts/design/versions/29");
  expect(source.reads).not.toContain("/api/v1/artifacts/design/versions/31");
  const packet = await sealPacket({
    item,
    events,
    framing: "Judge the edited approval",
    source,
    corpus: [],
    history: [],
    cache: join(directory, "sealed"),
    person,
  });
  expect(packetText(packet)).toContain("spec.md (version 30)");
  expect(packetText(packet)).toContain("DECISION_TARGET_V30");
  expect(packetText(packet)).not.toContain(originalBody);
});

test("approval document and head guards use the effective target rather than the original requested version", () => {
  const current = document(targetBody);
  expect(() => renderChecked(row, [current], "assert-no-leak")).not.toThrow();
  const rendered = renderCase(row, [current]);
  expect(() =>
    assertNoLeak(row, `${rendered}\nApproval: approved v30 by the current review`)
  ).toThrow(/at or above the version 30 of spec\.md/);
  expect(() =>
    assertNoLeak(row, `Approval: approved v29 by an earlier review\n${rendered}`)
  ).not.toThrow();
  expect(() =>
    assertNoLeak(row, `Approval: approved v30 by the current review\n${rendered}`)
  ).toThrow(/at or above the lowest version the request asked about, 30/);
});

test.each([cut, "2026-01-04T00:00:00Z"])(
  "an approval refuses an effective target created at or after its answer: %s",
  async (targetAt) => {
    const replayed = await replayCase(row, undefined, sourceFor(targetAt).read);
    expect(replayed.complete).toBe(false);
    expect(replayed.documents[0].refusal).toContain("not strictly before the answer");
    expect(replayed.documents[0].markdown).toBeNull();
    expect(renderCase(row, replayed.documents)).not.toContain("DECISION_TARGET_V30");
    expect(renderCase(row, replayed.documents)).not.toContain(originalBody);
  }
);

test("legacy approvals with no active version replay their original requested target", async () => {
  const legacy = {
    ...row,
    approval: {
      documents: [{ artifactId: "design", name: "spec.md", version: null, requestedVersion: 29 }],
      artifactSlug: null,
      artifactPrimary: null,
    },
  };
  const replayed = await replayCase(legacy, undefined, sourceFor().read);
  expect(replayed.complete).toBe(true);
  expect(replayed.documents[0]).toMatchObject({
    version: null,
    requestedVersion: 29,
    markdown: originalBody,
  });
  expect(renderChecked(legacy, replayed.documents, "assert-no-leak").text).toContain(
    "spec.md (version 29)"
  );
});

test("question fallback keeps its named version distinct from the selected pre-answer version", async () => {
  const question = {
    ...row,
    kind: "question" as const,
    approval: null,
    question: "Read dispatch://ACME-1/artifact/design@v31",
  };
  const source = sourceFor();
  const replayed = await replayCase(question, undefined, source.read);
  expect(replayed.complete).toBe(true);
  expect(replayed.documents[0]).toMatchObject({
    version: 30,
    requestedVersion: 31,
    selection: "latest-before-answer",
    markdown: targetBody,
  });
  const text = renderChecked(question, replayed.documents, "assert-no-leak").text;
  expect(text).toContain("spec.md (version 31)");
  expect(text).toContain("Replayed version: 30");
  expect(source.reads).not.toContain("/api/v1/artifacts/design/versions/31");
});

test("native C8 replaces a stale approval body without discarding the original enriched owner-word cache", async () => {
  const cache: CachedEvidence = {
    version: CACHE_VERSION,
    caseId: row.caseId,
    builtAt: "2026-01-02T02:00:00Z",
    issueTitle: null,
    documents: [document(originalBody)],
    examples: 8,
    nearest: null,
    ownerWords: [
      {
        at: "2026-01-01T00:00:00Z",
        source: "dispatch://ACME-9/comment/earlier",
        text: "RETAINED_ENRICHED_OWNER_WORD",
      },
    ],
  };
  const packet = await prepareC8Packet(row, cache, [], [], sourceFor(), person);
  expect(packet.packet).toContain("spec.md (version 30)");
  expect(packet.packet).toContain("DECISION_TARGET_V30");
  expect(packet.packet).not.toContain(originalBody);
  expect(packet.packet).toContain("RETAINED_ENRICHED_OWNER_WORD");
  expect(cache.documents[0]).toMatchObject({
    version: 30,
    requestedVersion: 29,
    markdown: targetBody,
  });
});
