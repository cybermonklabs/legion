import type { PreparedReplay } from "../production-attempt";

export const requestedAt = "2026-01-01T00:00:00Z";
const id = "6f0b2f3e-6d1f-4a55-9a59-5b8f3c6f9a10";
const documentId = "2c4f8b1a-9d3e-4c7b-8e1f-0a2b3c4d5e6f";
export const ref = `dispatch://TEST-1/ask/${id}`;
export const precedentPath = "/api/v1/issues/TEST-2";
export const precedentAt = "2025-12-31T18:00:00Z";
const precedent = "Small specs are approved after one review.";
const askText = "Please approve the retry specification.";
export const ownerWords = "Approved after the second reviewer signed.";
export const ownerHistoryPath = "/api/v1/me/answers";
export const siblingAsksPath = "/api/v1/issues/TEST-1/asks";
export const sharedOption = "Yes, now";
export const earlierSiblingAsk = {
  id: "7aef4293-0000-4000-8000-000000000001",
  issue_key: "TEST-1",
  created_at: "2025-12-20T00:00:00Z",
  question: "Is it time to archive the old deployment notes?",
  options: [{ label: sharedOption }, { label: "After the next release" }],
  answer: null,
};

export const replay: PreparedReplay = {
  caseId: "C2",
  facts: {
    item: {
      item: ref,
      id,
      issue: "TEST-1",
      kind: "approvals",
      project: "TEST",
      arrived: requestedAt,
      evidence_at: requestedAt,
      revision: { documents: [{ artifact_id: documentId, version: 3 }] },
      documents: [{ artifact_id: documentId, name: "spec.md", version: 3 }],
    },
    facts: {
      subject: "Should every document in the approval request be approved? spec.md",
      evidence: [{ link: `dispatch://TEST-1/artifact/${documentId}@v3`, text: "Adds one retry." }],
    },
    withheld: [{ source: ref, id, field: "question" }],
  },
  argument: {
    argument: askText,
    entries: [{ text: askText }],
  },
  owner: { email: "owner@example.test", github: "example-owner" },
  principles: "Prefer small changes.",
  dispatch: {
    askedAt: requestedAt,
    whoami: { email: "owner@example.test" },
    reads: [
      {
        operation: precedentPath,
        at: precedentAt,
        value: { key: "TEST-2", title: "Small spec review", note: precedent },
      },
    ],
  },
};
