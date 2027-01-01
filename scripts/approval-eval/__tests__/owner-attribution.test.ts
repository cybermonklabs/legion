import { expect, test } from "bun:test";
import { rowForItem } from "../owner-evidence";
import { issueOwnerWords, ownerWordEntries } from "../owner-history";
import { laterOwnerDecision, type PrincipleEntry } from "../owner-principles";
import { nearestCases } from "../retrieval";

const owner = "owner@example.com";
const before = "2026-01-03T00:00:00Z";
const later = "2026-01-04T00:00:00Z";
const source = "dispatch://ACME-2/comment/aaaa";
function entry(actor: PrincipleEntry["sources"][number]["actor"]): PrincipleEntry {
  return {
    text: "Replace the cache.",
    newestAt: later,
    directive: true,
    sources: [{ link: source, at: later, actor }],
  };
}

test("the dating control accepts only a cited direct user act by the configured owner", () => {
  for (const actor of [
    { kind: "user", id: "another-owner@example.com" },
    { kind: "session", id: owner },
    { kind: "user", id: owner, act: { token_name: "fixture-agent" } },
    undefined,
    null,
  ])
    expect(laterOwnerDecision([entry(actor)], before, "", owner)).toBeNull();
  expect(laterOwnerDecision([entry({ kind: "user", id: owner })], before, "", owner)).toEqual({
    text: "Replace the cache.",
    laterAt: "2026-01-04T00:00:00.000Z",
    source,
  });
});

test("owner-word controls retain the actual filtered event's actor", () => {
  const words = issueOwnerWords(
    [
      {
        id: 1,
        seq: 1,
        issue_key: "ACME-2",
        project: "ACME",
        type: "comment.created",
        created_at: later,
        actor: { kind: "user", id: owner },
        payload: { id: "aaaa", body: "Replace the cache." },
      },
    ],
    owner
  );
  expect(laterOwnerDecision(ownerWordEntries(words), before, "", owner)).toMatchObject({ source });
  expect(
    laterOwnerDecision(ownerWordEntries(words), before, "", "different@example.com")
  ).toBeNull();
});

test("query and corpus tokenization agree on hyphens, underscores and digit-prefixed words", async () => {
  const row = rowForItem(
    {
      id: "judged",
      t: before,
      item: "ACME-1: Use 3stage_cache role-drafts end_to_end?",
      bar: "act",
      settled_by: "private",
    },
    []
  );
  const past = {
    ...row,
    caseId: "past",
    askId: "past",
    issueKey: "ACME-2",
    answeredAt: "2026-01-01T00:00:00Z",
    question: "3stage_cache role-drafts end_to_end",
  };
  const queries: string[] = [];
  await nearestCases([past], row, {
    count: 1,
    cut: before,
    source: async (path) => {
      queries.push(new URL(`https://example.com${path}`).searchParams.get("q") ?? "");
      return { results: [] };
    },
  });
  expect(queries).toEqual([
    "3stage_cache role-drafts end_to_end",
    "3stage_cache role-drafts",
    "3stage_cache",
  ]);
});
