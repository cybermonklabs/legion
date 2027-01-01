import { expect, test } from "bun:test";
import { BlindRunKey, extendBlindRunKey } from "../c6";
import { buildC8Packet, c8DatingControl, semanticVoteKeys } from "../c8";
import { agreementReading } from "../owner-eval";
import { rowForItem } from "../owner-evidence";
import type { PrinciplesHistory } from "../owner-principles";
import type { CachedEvidence } from "../round-io";
import { historicalPullRequestDescription } from "../seal-packets";

const row = rowForItem(
  {
    id: "case",
    t: "2026-01-03T00:00:00Z",
    item: "ACME-1: choose a cache",
    bar: "act",
    settled_by: "label only",
  },
  []
);
const history: PrinciplesHistory = [
  {
    number: 1,
    createdAt: "2026-01-01T00:00:00Z",
    text: "- Keep existing caches.",
    recordDates: {},
  },
  {
    number: 2,
    createdAt: "2026-01-04T00:00:00Z",
    text: "- Later decision: replace the cache. dispatch://ACME-2/comment/decision",
    recordDates: { "dispatch://ACME-2/comment/decision": "2026-01-04T00:00:00Z" },
    recordActors: {
      "dispatch://ACME-2/comment/decision": { kind: "user", id: "owner@example.com" },
    },
  },
];
const cache: CachedEvidence = {
  version: 1,
  caseId: row.caseId,
  builtAt: "2026-01-01T00:00:00Z",
  issueTitle: "Cache choice",
  documents: [],
  examples: 0,
  nearest: null,
};

test("C8 dating control uses the measured builder and catches a no-op dating switch", () => {
  expect(c8DatingControl(row, cache, [], history, "owner@example.com")).toMatchObject({
    caseId: "sealed:case",
    laterAt: "2026-01-04T00:00:00.000Z",
    text: "- Later decision: replace the cache. dispatch://ACME-2/comment/decision",
  });
  const broken = () => buildC8Packet(row, cache, [], history, true);
  expect(c8DatingControl(row, cache, [], history, "owner@example.com", [], broken)).toBeNull();
  expect(buildC8Packet(row, cache, [], history).packet).not.toContain("Later decision");
});

test("C6 extends an existing smoke key without reassigning paid-for judgements", () => {
  const old = [
    {
      name: "00000000-0000-4000-8000-000000000001",
      caseId: "first",
      arm: "skill" as const,
      run: 0,
    },
  ];
  const key = extendBlindRunKey(old, ["first", "second"]);
  expect(key).toHaveLength(8);
  expect(key[0]).toEqual(old[0]);
  expect(new Set(key.map((entry: { name: string }) => entry.name)).size).toBe(8);
  expect(() => BlindRunKey.parse([...old, { ...old[0], caseId: "second" }])).toThrow("unique");
});

test("free-text confidence groups semantic paraphrases but not a contrary decision", async () => {
  const keys = await semanticVoteKeys(
    [
      { verdict: "ACT", options: [], words: "Reuse the cache." },
      { verdict: "ACT", options: [], words: "Use the existing cache." },
      { verdict: "ACT", options: [], words: "Delete the cache." },
    ],
    async (left: string, right: string) =>
      left === "Reuse the cache." && right === "Use the existing cache."
  );
  expect(keys).toEqual(["ACT:words:0", "ACT:words:0", "ACT:words:1"]);
});

test("C8 reports anchor agreement separately from report and fit", () => {
  const anchor = { ...row, caseId: "anchor" };
  const votes = [0, 1, 2].map((run) => ({
    caseId: "anchor",
    arm: "skill",
    run,
    key: "ACT",
    agreed: true,
    valid: true,
    held: false,
  }));
  const result = agreementReading(
    [anchor],
    votes,
    "2026-01-01T00:00:00Z",
    ["skill"],
    new Set(),
    new Set(),
    new Set(["anchor"])
  );
  expect(result.kinds.question?.arms.skill?.anchor).toEqual({ cases: 1, agreed: 1, agreement: 1 });
});

test("C8 pairs the skill and previous arm on identical report cases", () => {
  const votes = ["skill", "previous"].flatMap((arm) =>
    [0, 1, 2].map((run) => ({
      caseId: row.caseId,
      arm,
      run,
      key: "ACT",
      agreed: arm === "skill",
      valid: true,
      held: false,
    }))
  );
  const result = agreementReading(
    [row],
    votes,
    "2026-01-01T00:00:00Z",
    ["skill", "previous"],
    new Set([row.caseId]),
    new Set()
  );
  expect(result.kinds.question?.paired).toMatchObject({ counted: 1, armOnly: 1, otherOnly: 0 });
});

test("historical pull-request descriptions exclude both title and body edited after the cut", () => {
  const describe = historicalPullRequestDescription;
  const pr = {
    title: "LATER TITLE",
    body: "LATER BODY",
    created_at: "2026-01-01T00:00:00Z",
    updated_at: "2026-01-04T00:00:00Z",
  };
  expect(describe(pr, "2026-01-03T00:00:00Z")).not.toContain("LATER");
  expect(describe({ ...pr, updated_at: "2026-01-02T00:00:00Z" }, "2026-01-03T00:00:00Z")).toContain(
    "LATER TITLE"
  );
  expect(() =>
    describe({ ...pr, created_at: "2026-01-04T00:00:00Z" }, "2026-01-03T00:00:00Z")
  ).toThrow("before");
});
