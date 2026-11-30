import { expect, test } from "bun:test";
import { approvalOf } from "../build-corpus";
import { optionsOf } from "../corpus-io";
import { askReferences, type HistoricalEvent, rowForItem } from "../owner-evidence";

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
