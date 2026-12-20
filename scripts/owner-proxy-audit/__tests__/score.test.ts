import { expect, test } from "bun:test";
import type { OutcomeEvent } from "../../owner-proxy/graph/outcome.ts";
import {
  clopperPearsonLower,
  DEFAULT_CONFIDENCE,
  distinctPackets,
  drawCases,
  scoreBacktest,
} from "../score.ts";
import { answer, EVENT } from "./agreement-fixtures.ts";

test("the draw never takes two events that build the same packet: one path and cut is one case", () => {
  const twin: OutcomeEvent = { ...EVENT, evidence: ["slack:C1/3"] };
  expect(drawCases([EVENT, twin], 50, 7)).toHaveLength(1);
  expect(drawCases([EVENT, { ...twin, cut: "2026-11-10T22:00:00Z" }], 50, 7)).toHaveLength(2);
  // Another outcome and another `from` at the same path and cut build the same packet.
  const close: OutcomeEvent = { ...EVENT, outcome: "close", from: "2026-11-10T12:00:00Z" };
  expect(drawCases([EVENT, close], 50, 7)).toEqual([close]);
});

test("of the events that build one packet, the first act in the procedure's order is kept, then the earliest from", () => {
  const close: OutcomeEvent = { ...EVENT, outcome: "close", from: "2026-11-10T12:00:00Z" };
  const earlier: OutcomeEvent = { ...close, from: "2026-11-10T06:00:00Z" };
  const link: OutcomeEvent = { ...EVENT, outcome: "link" };
  const other: OutcomeEvent = { ...EVENT, path: "questions/b.md" };
  expect(distinctPackets([EVENT, link, close, earlier, other])).toEqual({
    kept: [earlier, other],
    dropped: 3,
  });
});

/** The exact binomial tail P(X >= s) for n trials at rate p, the bound's definition. */
function tailAtLeast(s: number, n: number, p: number): number {
  let total = 0;
  for (let k = s; k <= n; k += 1) {
    let choose = 1;
    for (let i = 1; i <= k; i += 1) choose = (choose * (n - k + i)) / i;
    total += choose * p ** k * (1 - p) ** (n - k);
  }
  return total;
}

test("scoreBacktest gives 18 of 20 and a lower bound of 0.717", () => {
  const rows = Array.from({ length: 20 }, (_, i) => ({
    expected: "close" as const,
    answer: answer(i < 18 ? "close" : "link"),
    dir: `case-${i}`,
  }));
  const score = scoreBacktest(rows);

  expect(score.overall.agreed).toBe(18);
  expect(score.overall.total).toBe(20);
  expect(score.overall.lower).toBeCloseTo(0.717, 3);
  const lower = clopperPearsonLower(18, 20, DEFAULT_CONFIDENCE);
  expect(tailAtLeast(18, 20, lower)).toBeCloseTo(1 - DEFAULT_CONFIDENCE, 6);
});

test("a known-wrong verdict scores as disagreement", () => {
  const score = scoreBacktest([
    { expected: "hand_on", answer: answer("close"), dir: "a" },
    { expected: "link", answer: answer(null), dir: "b" },
  ]);
  expect(score.overall).toMatchObject({ agreed: 0, total: 2 });
  expect(score.byClass.hand_on).toMatchObject({ agreed: 0, total: 1 });
  expect(score.confusion.hand_on.close).toBe(1);
  expect(score.confusion.link.none).toBe(1);
});

test("alwaysAsk agrees only with the ask cases", () => {
  const score = scoreBacktest(
    (["ask", "ask", "close", "link"] as const).map((expected, i) => ({
      expected,
      answer: answer("close"),
      dir: `case-${i}`,
    }))
  );
  expect(score.alwaysAsk).toMatchObject({ agreed: 2, total: 4 });
});
