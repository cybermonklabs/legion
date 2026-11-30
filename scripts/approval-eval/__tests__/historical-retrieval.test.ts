import { expect, test } from "bun:test";
import type { CaseRow } from "../build-corpus";
import { ownerDecisionHistory } from "../owner-decisions";
import { rowForItem } from "../owner-evidence";
import * as retrieval from "../retrieval";

const at = "2026-01-03T00:00:00Z";
const row = (id: string, question: string, answeredAt = "2026-01-02T00:00:00Z"): CaseRow => ({
  ...rowForItem(
    { id, t: answeredAt, item: `dispatch://ACME-1/ask/${id}`, bar: "act", settled_by: "private" },
    []
  ),
  caseId: id,
  askId: id,
  eventId: 1,
  issueKey: `ACME-${id}`,
  project: "ACME",
  answeredAt,
  question,
  multiple: false,
  kind: "question",
  verdict: null,
  options: [{ id: "a", label: "Keep", description: "Keep proof content" }],
  selected: ["Keep"],
  words: "Keep the proof content; remove the run records.",
});

test("historical retrieval keeps an owner's earlier cross-issue decision with its original question and choices", async () => {
  const target = row("target", "Should I delete run records and proof content?", at);
  const source = row("source", "Delete run records and proof content?");
  const result = retrieval.nearestOwnerDecisions(
    [
      source,
      row("at-cut", source.question ?? "", at),
      row("later", source.question ?? "", "2026-01-04T00:00:00Z"),
    ],
    target
  );
  expect(result.neighbours.map((entry) => entry.row.caseId)).toEqual(["source"]);
  expect(result.neighbours[0].row.question).toBe("Delete run records and proof content?");
  expect(result.neighbours[0].row.options[0]).toEqual({
    id: "a",
    label: "Keep",
    description: "Keep proof content",
  });
  expect(result.neighbours[0].row.words).toBe("Keep the proof content; remove the run records.");
});

test("historical retrieval records at most fifty answered decisions per query and broadens at most twice", () => {
  const target = row("target", "Repair proof units?", at);
  const candidates = Array.from({ length: 90 }, (_, id) => row(String(id), "Repair proofs?"));
  const result = retrieval.nearestOwnerDecisions(candidates, target);
  expect(result.queries.length).toBeGreaterThan(0);
  expect(result.queries.length).toBeLessThanOrEqual(3);
  expect(result.queries.every((query) => query.found <= 50)).toBe(true);
  expect(result.neighbours.length).toBeLessThanOrEqual(50);
  expect(result.neighbours.length).toBeGreaterThan(0);
});

test("historical retrieval records no relevant owner answer instead of filling with zero-score neighbours", () => {
  const target = row("target", "Rotate database credentials?", at);
  const source = {
    ...row("source", "Correct page spelling?"),
    options: [],
    selected: [],
    words: "Use UK spelling.",
  };
  const result = retrieval.nearestOwnerDecisions([source], target);
  expect(result.neighbours).toEqual([]);
  expect(result.queries.length).toBeLessThanOrEqual(3);
});

test("reply indexing reranks only the bounded candidates whose owner history was read", async () => {
  const target = row("target", "Repair proofs?", at);
  const candidates = Array.from({ length: 90 }, (_, id) => row(String(id), "Repair proofs?"));
  const read = new Set<string>();
  const unrelated = Array.from(
    { length: 1000 },
    (_, id) =>
      `unrelated${String.fromCharCode(97 + (id % 26), 97 + (Math.floor(id / 26) % 26), 97 + Math.floor(id / 676))}`
  ).join(" ");
  const result = await ownerDecisionHistory(
    candidates,
    target,
    "owner@example.com",
    async (issue) => {
      read.add(issue);
      return [
        {
          id: 1,
          seq: 1,
          issue_key: issue,
          project: "ACME",
          type: "comment.created",
          created_at: "2026-01-02T01:00:00Z",
          actor: { kind: "user", id: "owner@example.com" },
          payload: { id: "reply", ask_id: issue.slice(5), body: unrelated },
        },
      ];
    },
    Number.POSITIVE_INFINITY
  );
  expect(read.size).toBe(50);
  expect(result.nearest.neighbours.length).toBeGreaterThan(0);
  expect(result.nearest.neighbours.every((entry) => read.has(entry.row.issueKey ?? ""))).toBe(true);
});
