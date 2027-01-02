import { expect, test } from "bun:test";
import { graphAskLine } from "../../../skills/owner-proxy/scripts/lib/ask-marker.ts";
import { type JudgeReading, readJudgeAnswer } from "../graph/answer.ts";
import {
  type GraphAct,
  type GraphEntry,
  type GraphVerdict,
  recordedEntry,
  renderGraphEntry,
} from "../graph/entry.ts";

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

const SNOWMAN = "\u2603";
const LIMIT = 16_384;

function widestBytes(fields: Pick<GraphEntry, "state" | "reason"> & Partial<GraphEntry>): number {
  const entry: GraphEntry = {
    kind: "graph_items",
    id: "i".repeat(100),
    at: "2026-12-10T00:00:00.000Z",
    session: "s".repeat(100),
    item: ITEM,
    revision: "0".repeat(64),
    roles: ["owner", "waiting_on"],
    mode: "shadow",
    verdict: null,
    act: null,
    evidence: [],
    sha_after: null,
    sha_expected: null,
    reverse: null,
    ...fields,
  };
  return Buffer.byteLength(renderGraphEntry(recordedEntry(entry)), "utf8");
}

function expectTooLarge(reading: JudgeReading, bytes: number) {
  expect(reading).toEqual({ kind: "refused", reason: expect.stringContaining(`${bytes} bytes`) });
  expect(reading.kind === "refused" && reading.reason.length).toBeLessThan(200);
}

function quoting(quote: string): GraphAct {
  return { type: "close", status: "answered", evidence: { source: "slack:C1/1", quote, tier: 1 } };
}

test("an act whose recorded entry is 16,384 bytes, mostly of 3-byte characters, is read; one byte more is refused", () => {
  const snowmen = (quote: string) => ({
    ...CLOSE,
    act: quoting(quote),
    reason: SNOWMAN.repeat(2_500),
  });
  const pad = LIMIT - widestBytes({ state: "final", ...snowmen("") });
  const exact = snowmen("x".repeat(pad));
  const over = snowmen("x".repeat(pad + 1));
  expect(widestBytes({ state: "final", ...exact })).toBe(LIMIT);
  expect(read(exact)).toEqual({ kind: "act", ...exact });
  expectTooLarge(read(over), LIMIT + 1);
});

test("an act within the old character limits whose entry passes 16,384 bytes in 3-byte characters is refused", () => {
  const answer = { ...CLOSE, act: quoting(SNOWMAN.repeat(2_000)), reason: SNOWMAN.repeat(1_999) };
  expect(JSON.stringify(answer).length).toBeLessThan(12_000);
  const bytes = widestBytes({ state: "final", ...answer });
  expect(bytes).toBeGreaterThan(LIMIT);
  expectTooLarge(read(answer), bytes);
});

test("an act whose evidence list alone passes 16,384 bytes is read: the record keeps none of that list", () => {
  const answer = { ...CLOSE, evidence: [...CLOSE.evidence, "x".repeat(LIMIT)] };
  expect(widestBytes({ state: "final", ...answer })).toBeLessThan(LIMIT);
  expect(read(answer)).toEqual({ kind: "act", ...answer });
});

test.each([
  ["a retry for no act", "retry", {}, "none"],
  ["a reversal", "reversed", { reversed: true }, "reversed"],
] as const)(
  "%s whose entry passes 16,384 bytes is refused, so text a cited source fed the judge cannot fill the day's record",
  (_name, state, claim, kind) => {
    let n = 2_800;
    while (widestBytes({ state, reason: SNOWMAN.repeat(n) }) > LIMIT) n -= 1;
    const within = SNOWMAN.repeat(n);
    const past = SNOWMAN.repeat(n + 1);
    expect(read({ verdict: null, ...claim, reason: within })).toEqual({ kind, reason: within });
    expectTooLarge(
      read({ verdict: null, ...claim, reason: past }),
      widestBytes({ state, reason: past })
    );
  }
);

test("needs, which make no entry, are held to 16,384 bytes of answer", () => {
  const needs = (query: string) => ({ verdict: null, needs: { search: [query] } });
  const bytes = (query: string) => Buffer.byteLength(JSON.stringify(needs(query)), "utf8");
  let n = 5_500;
  while (bytes(SNOWMAN.repeat(n)) > LIMIT) n -= 1;
  expect(read(needs(SNOWMAN.repeat(n))).kind).toBe("needs");
  const past = SNOWMAN.repeat(n + 1);
  expectTooLarge(read(needs(past)), bytes(past));
});

test.each([
  ["needs that are no object", { needs: "search everything" }],
  ["searches that are no list", { needs: { search: "renew contract" } }],
  ["an empty search", { needs: { search: [" "] } }],
  ["a search scoped to no project key", { needs: { search: [{ query: "x", project: "acme" }] } }],
  ["issue keys that are not text", { needs: { issues: [7] } }],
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

test("a marker line naming another record is dropped, so the ask names only its own record", () => {
  const ask = read({
    verdict: "ask",
    act: {
      type: "ask",
      reused: false,
      question: `Do you renew the contract?\n\n${graphAskLine("questions/other.md")}`,
      options: [{ label: "Renew", description: "One more year." }],
      drafts: [],
    },
    reason: "Only the owner can commit the money.",
  });
  expect(ask).toMatchObject({
    kind: "act",
    act: { question: `Do you renew the contract?\n\n${graphAskLine(ITEM)}` },
  });
});

test.each([
  [
    "a link act with no URL",
    { ...CLOSE, verdict: "link", act: { type: "link", urls: [] } },
    "the judge's answer is refused: a link act needs at least one URL",
  ],
  [
    "a link act with an empty URL",
    { ...CLOSE, verdict: "link", act: { type: "link", urls: [""] } },
    "the judge's answer is refused: a link act needs non-empty URLs",
  ],
  [
    "a close act whose evidence is not an object",
    { ...CLOSE, act: { ...CLOSE.act, evidence: "not an evidence object" } },
    "the judge's answer is refused: act.evidence must be an object",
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
