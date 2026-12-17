import { expect, test } from "bun:test";
import { readJudgeAnswer } from "../graph/answer.ts";
import { graphAskLine } from "../graph/ask-marker.ts";
import type { GraphAct, GraphVerdict } from "../graph/entry.ts";

const ITEM = "questions/a.md";

function fenced(answer: Record<string, unknown>): string {
  return `Reasoning.\n\n\`\`\`json\n${JSON.stringify(answer)}\n\`\`\``;
}

function read(answer: Record<string, unknown>) {
  return readJudgeAnswer(fenced(answer), ITEM, "REC");
}

const CLOSE: { verdict: GraphVerdict; act: GraphAct; evidence: string[]; reason: string } = {
  verdict: "close",
  act: {
    type: "close",
    status: "answered",
    evidence: { source: "slack:C1/1", quote: "Decided: yes.", tier: 1 },
  },
  evidence: ["slack:C1/1"],
  reason: "The counterparty's later message settles it.",
};

test("a reply with no JSON answer is refused", () => {
  expect(readJudgeAnswer("I cannot tell.", ITEM, "REC")).toEqual({
    kind: "refused",
    reason: "the judge gave no JSON answer",
  });
});

test.each([
  // A reason is written twice, on the record line and in its JSON, so it has the tighter limit.
  ["a reason past 2,000 characters", { verdict: null, reason: "x".repeat(2_001) }],
  [
    "a reversal whose reason is past 2,000 characters",
    { verdict: null, reversed: true, reason: "x".repeat(2_001) },
  ],
  ["an act whose reason is past 2,000 characters", { ...CLOSE, reason: "x".repeat(2_001) }],
  [
    "an ask past 12,000 characters",
    {
      verdict: "ask",
      act: {
        type: "ask",
        question: "Send it?",
        options: [{ label: "Done", description: "Sent." }],
        drafts: ["y".repeat(12_001)],
      },
      evidence: [],
      reason: "Only the owner can send it.",
    },
  ],
])(
  "%s is refused, so text a cited source fed the judge cannot fill the day's record",
  (_name, answer) => {
    const reading = read(answer);
    expect(reading.kind).toBe("refused");
    expect(reading.kind === "refused" && reading.reason).toMatch(/too long/);
    // The refusal's own reason is short, so its retry entry is small.
    expect(reading.kind === "refused" && reading.reason.length).toBeLessThan(200);
  }
);

test("an answer at the limits is read", () => {
  // Control for the limits above: the largest answer the shadow pass saw was an ask of 4,000.
  expect(read({ verdict: null, reason: "x".repeat(2_000) })).toEqual({
    kind: "none",
    reason: "x".repeat(2_000),
  });
  expect(read({ ...CLOSE, reason: "x".repeat(2_000) }).kind).toBe("act");
});

test.each([
  ["needs that are no object", { needs: "search everything" }],
  ["searches that are no list", { needs: { search: "renew contract" } }],
  ["an empty search", { needs: { search: [" "] } }],
  ["a search scoped to no project key", { needs: { search: [{ query: "x", project: "acme" }] } }],
  ["issue keys that are not text", { needs: { issues: [7] } }],
  // The judge's reference promises up to 3 searches and up to 5 issue keys.
  ["one search past the limit", { needs: { search: Array(4).fill("x") } }],
  ["one issue past the limit", { needs: { issues: Array(6).fill("ACME-1") } }],
])("an answer with %s is refused", (_name, needs) => {
  expect(read({ verdict: null, ...needs })).toEqual({
    kind: "refused",
    reason: expect.stringContaining("needs"),
  });
});

test("needs beside a verdict are refused: the verdict was chosen without what they would read", () => {
  expect(read({ ...CLOSE, needs: { issues: ["ACME-7"] } })).toEqual({
    kind: "refused",
    reason: "the judge requested unserved needs with a verdict",
  });
});

test("needs with no verdict are read as each search, with its project or none, and the issue keys", () => {
  expect(
    read({
      verdict: null,
      needs: {
        search: ["renew contract", { query: "renewal", project: "ACME" }],
        issues: ["ACME-3"],
      },
    })
  ).toEqual({
    kind: "needs",
    searches: [
      { query: "renew contract", project: null },
      { query: "renewal", project: "ACME" },
    ],
    issues: ["ACME-3"],
  });
  // Control for the limits above: as many as the reference promises are read.
  const most = read({
    verdict: null,
    needs: { search: Array(3).fill("x"), issues: Array(5).fill("ACME-1") },
  });
  expect(most.kind).toBe("needs");
});

test("an answer that the owner reversed the last act is read as a reversal, with its reason", () => {
  expect(read({ verdict: null, reversed: true, reason: "Reversed by the owner." })).toEqual({
    kind: "reversed",
    reason: "Reversed by the owner.",
  });
  expect(read({ verdict: null, reversed: true })).toEqual({
    kind: "reversed",
    reason: "the owner reversed the last act",
  });
});

test("an answer with no verdict chooses no act, with its reason", () => {
  expect(read({ verdict: null, act: null, reason: "The thread is cut off." })).toEqual({
    kind: "none",
    reason: "The thread is cut off.",
  });
  // A reversal the answer does not claim is no reversal.
  expect(read({ verdict: null, reversed: "yes" })).toEqual({
    kind: "none",
    reason: "the judge chose no act",
  });
});

test("a valid act is read as the final entry takes it, an ask carrying the item's marker line", () => {
  expect(read(CLOSE)).toEqual({ kind: "act", ...CLOSE });
  const ask = read({
    verdict: "ask",
    act: {
      type: "ask",
      ask_id: "made-up",
      project: "ACME",
      reused: true,
      tracked_by: "ACME-9",
      question: "Do you renew the contract?",
      options: [{ label: "Renew", description: "One more year." }],
      drafts: [],
    },
    reason: "Only the owner can commit the money.",
  });
  expect(ask).toMatchObject({
    kind: "act",
    verdict: "ask",
    act: {
      ask_id: null,
      project: "REC",
      reused: false,
      tracked_by: null,
      question: `Do you renew the contract?\n\n${graphAskLine(ITEM)}`,
    },
    evidence: [],
  });
});

test.each([
  [
    "a link act with no URL",
    { ...CLOSE, verdict: "link", act: { type: "link", urls: [] } },
    "the judge's answer is refused: a link act needs at least one URL",
  ],
  [
    "an act of another type than the verdict",
    { ...CLOSE, verdict: "link" },
    "the judge's answer is refused: the act's type close is not the verdict link",
  ],
  [
    "a verdict with no act",
    { ...CLOSE, act: null },
    "the judge's answer is refused: a final entry needs a verdict and an act",
  ],
  [
    "an ask whose question is only the marker line",
    {
      verdict: "ask",
      act: { type: "ask", reused: false, question: graphAskLine(ITEM), options: [], drafts: [] },
    },
    "the judge's answer is refused: act.question must not be empty",
  ],
])("%s is refused", (_name, answer, reason) => {
  expect(read(answer)).toEqual({ kind: "refused", reason });
});
