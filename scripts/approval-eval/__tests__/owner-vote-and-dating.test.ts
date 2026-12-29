import { expect, test } from "bun:test";
import { buildC8Packet, c8DatingControl } from "../c8";
import { agreementReading, countVotes, type Vote } from "../owner-eval";
import { fetchPrinciplesHistory, rowForItem } from "../owner-evidence";
import { nearestCases } from "../retrieval";

const at = "2026-01-03T00:00:00Z";
const row = rowForItem(
  { id: "case", t: at, item: "ACME-1: Keep the cache?", bar: "act", settled_by: "private" },
  []
);
const cache = {
  version: 1,
  caseId: row.caseId,
  builtAt: "2026-01-01T00:00:00Z",
  issueTitle: null,
  documents: [],
  examples: 0,
  nearest: null,
};

test("C8 serves owner evidence at the decision request even when the answer arrived later", () => {
  const before = "The owner asked us to keep the reservation.";
  const between = "The owner later ruled out that approach.";
  const asked = { ...row, decisionRequestedAt: "2026-01-02T00:00:00Z" };
  const ownerWords = [
    { at: "2026-01-01T23:30:00Z", source: "dispatch://ACME-1/comment/earlier", text: before },
    { at: "2026-01-02T01:30:00Z", source: "dispatch://ACME-1/comment/later", text: between },
  ];
  const result = buildC8Packet(asked, { ...cache, ownerWords }, [], []);
  expect(result.packet).toContain(before);
  expect(result.packet).not.toContain(between);
  expect(buildC8Packet(asked, { ...cache, ownerWords }, [], [], false).packet).toContain(between);
});
const known = { key: "ACT", agreed: true };
const unknown = { key: "", agreed: false, unknown: true };

test("UNKNOWN is a non-vote but remains in the independent-judgement denominator", () => {
  expect(countVotes("one-known", [known, unknown, unknown])).toEqual({
    caseId: "one-known",
    confidence: 1 / 3,
    agreed: true,
  });
  expect(countVotes("two-known", [known, known, unknown]).confidence).toBe(2 / 3);
  expect(countVotes("none-known", [unknown, unknown, unknown]).confidence).toBe(0);
});

test("all three C8 arms use common scored report cases and count each arm's dropped cases", () => {
  const cases = [0, 1, 2, 3].map((index) => ({ ...row, caseId: `case-${index}` }));
  const votes = cases.flatMap((one, index) =>
    ["skill", "previous", "none"].flatMap((arm) =>
      [0, 1, 2].map((run) => ({
        caseId: one.caseId,
        arm,
        run,
        ...(arm === "skill" && index >= 2 ? unknown : { key: "ACT", agreed: index < 2 }),
        valid: true,
        held: false,
      }))
    )
  );
  const reading = agreementReading(cases, votes, "2026-01-02T00:00:00Z", [
    "skill",
    "previous",
    "none",
  ]).kinds.question;
  for (const arm of ["skill", "previous", "none"])
    expect(reading.arms[arm]).toMatchObject({
      cases: 2,
      agreed: 2,
      agreement: 1,
      dropped: arm === "skill" ? 0 : 2,
    });
  expect(reading.paired.counted).toBe(2);
  const disjoint = votes.map((vote) =>
    vote.arm === "none" && ["case-0", "case-1"].includes(vote.caseId)
      ? { ...vote, ...unknown }
      : vote
  );
  const empty = agreementReading(cases, disjoint, "2026-01-02T00:00:00Z", [
    "skill",
    "previous",
    "none",
  ]);
  expect(empty.kinds.question.arms.skill.cases).toBe(0);
  expect(empty.passes).toBe(false);
});

test("C8 share decided includes all report cases, even when an arm answers only UNKNOWN", () => {
  const fit = Array.from({ length: 45 }, (_, index) => ({ ...row, caseId: `fit-${index}` }));
  const report = [
    { ...row, caseId: "known" },
    { ...row, caseId: "unknown" },
  ];
  const cases = [...fit, ...report];
  const votes: Vote[] = cases.flatMap((one) =>
    [0, 1, 2].map((run) => ({
      caseId: one.caseId,
      arm: "skill",
      run,
      ...(one.caseId === "unknown" ? unknown : known),
      valid: true,
      held: false,
    }))
  );
  const reading = agreementReading(
    cases,
    votes,
    "2026-01-02T00:00:00Z",
    ["skill"],
    new Set(report.map((one) => one.caseId)),
    new Set(fit.map((one) => one.caseId))
  ).kinds.question.arms.skill;
  expect(reading.threshold).toBe(1);
  expect(reading.coverage).toBe(0.5);
  expect(reading.confidence).toEqual([
    { caseId: "known", votes: 3, total: 3, confidence: 1, agreed: true },
  ]);
});

test("C8 offers UNKNOWN only for packets with absent historical code", () => {
  const plain = buildC8Packet(row, cache, [], []);
  expect(plain.codeReferences).toEqual([]);
  expect(plain.packet).not.toContain("LEAVE | UNKNOWN");
  const code = buildC8Packet({ ...row, question: "Review src/cache.ts" }, cache, [], []);
  expect(code.packet).toContain("Code notice:");
  expect(code.packet).toContain("LEAVE | UNKNOWN");
});

test("retrieval discards absent words before selecting and broadening its rarest corpus terms", async () => {
  const queries: string[] = [];
  const past = {
    ...row,
    caseId: "past",
    askId: "past",
    issueKey: "ACME-2",
    answeredAt: "2026-01-01T00:00:00Z",
    question: "cache repair",
  };
  await nearestCases(
    [past],
    { ...row, question: "Should zqxunique cache repair proceed?" },
    {
      count: 1,
      cut: at,
      source: async (path) => {
        queries.push(new URL(`https://example.com${path}`).searchParams.get("q") ?? "");
        return { results: [] };
      },
    }
  );
  expect(queries).toEqual(["cache repair", "cache"]);
  queries.length = 0;
  await nearestCases(
    [past],
    { ...row, question: "zqxunique proceed" },
    {
      count: 1,
      cut: at,
      source: async () => {
        queries.push("must not search absent words");
        return { results: [] };
      },
    }
  );
  expect(queries).toEqual([]);
});

test("C8 rejects an oversized measured packet before any judgement without truncating it", () => {
  const withWords = (size: number) => ({
    ...cache,
    ownerWords: [
      { at: "2026-01-01T00:00:00Z", source: "dispatch://ACME-1/comment/a", text: "x".repeat(size) },
    ],
  });
  expect(() => buildC8Packet(row, withWords(1_900_000), [], [])).toThrow("Packet sealed:case:");
  const fits = buildC8Packet(row, withWords(1_700_000), [], []);
  expect(fits.packet).toContain("x".repeat(1_700_000));
});

test.each(["ask/aaaa", "comment/bbbb"])(
  "principles %s dating excludes delegated acts from owner controls",
  async (reference) => {
    const link = `dispatch://ACME-2/${reference}`;
    const text = `- Replace the cache. ${link}`;
    for (const delegated of [true, false]) {
      const actor = {
        kind: "user",
        id: "owner@example.com",
        ...(delegated ? { act: { token_name: "fixture-agent" } } : {}),
      };
      const history = await fetchPrinciplesHistory(
        {
          read: async (path) => {
            if (path === "/principles")
              return {
                id: "principles",
                versions: [{ number: 1, created_at: "2026-01-01T00:00:00Z" }],
              };
            if (path.includes("/versions/")) return { markdown: text };
            if (path.includes("/asks/"))
              return {
                ask: {
                  author: { kind: "session", id: "asker" },
                  created_at: "2026-01-01T00:00:00Z",
                  answer: { user: actor.id, at: "2026-01-04T00:00:00Z", act: actor.act },
                },
              };
            if (path.includes("/comments/"))
              return { comment: { author: actor, created_at: "2026-01-04T00:00:00Z" } };
            throw new Error(`Unexpected source ${path}`);
          },
        },
        "/principles"
      );
      const control = c8DatingControl(row, cache, [], history, "owner@example.com");
      if (delegated) expect(control).toBeNull();
      else {
        expect(control?.source).toBe(link);
        expect(control?.laterAt).toBe("2026-01-04T00:00:00.000Z");
      }
    }
  }
);
