import { expect, test } from "bun:test";
import {
  makeReplayDispatch,
  verifyJudgeReads,
  withholdEmbeddedDispatchAsks,
} from "../judge-replay";

const requestedAt = "2026-02-01T00:00:00Z";
const fixedAt = "2026-02-02T00:00:00Z";
const path = "/api/v1/issues/TEST-1";
const route = `${path}?as_of=${encodeURIComponent(requestedAt)}`;
const item = { question: "Keep the cache?", options: ["Keep", "Remove"] };
const answer = "The tested owner picked the second proposal to reduce disk use.";
const argument = "The requester recommends keeping it because the workload spikes.";

function dispatchFor(text = "Requested issue before edits.") {
  return makeReplayDispatch({
    askedAt: requestedAt,
    whoami: { email: "owner@example.test" },
    reads: [{ operation: path, at: requestedAt, value: { text } }],
  });
}

test("the Dispatch command serves only a certified dated read", () => {
  const dispatch = dispatchFor();
  expect(dispatch(["api", "--path", route])).toEqual({ text: "Requested issue before edits." });
  expect(() => dispatch(["api", "--path", path])).toThrow(/as_of/);
  expect(() => dispatch(["api", "--path", `${path}?as_of=${encodeURIComponent(fixedAt)}`])).toThrow(
    /later/
  );
  expect(() => dispatch(["api", "--method", "POST", "--path", route])).toThrow(/read/);
  expect(() => dispatch(["api", "--path", route.replace("TEST-1", "TEST-2")])).toThrow(
    /No dated version/
  );
});

test("the decision reader can page dated owner history with the route's until bound", () => {
  const operation = "/api/v1/me/answers?limit=50&offset=0&project=TEST";
  const earlier = "2026-01-31T23:59:59Z";
  const page = { rows: [{ at: earlier, id: "prior-decision" }], total: 1, offset: 0 };
  const dispatch = makeReplayDispatch({
    askedAt: requestedAt,
    whoami: { email: "owner@example.test" },
    reads: [{ operation, at: earlier, value: page }],
  });
  expect(dispatch(["api", "--path", `${operation}&until=${encodeURIComponent(earlier)}`])).toEqual(
    page
  );
  expect(() =>
    dispatch(["api", "--path", `${operation}&until=${encodeURIComponent(fixedAt)}`])
  ).toThrow(/later/);
  expect(() => dispatch(["api", "--path", `${path}?until=${encodeURIComponent(earlier)}`])).toThrow(
    /as_of/
  );
});

test("the same checks observe verdict disclosure in a packet, a tool response and the early argument", () => {
  const audit = (packet: unknown, value: unknown, at = fixedAt) =>
    verifyJudgeReads({
      caseId: "case-1",
      requestedAt,
      fixedAt,
      packet,
      dispatch: [],
      tools: [
        { name: "owner_proxy_facts", at: fixedAt, value },
        { name: "owner_proxy_argument", at, value: { argument } },
      ],
      answer: [answer],
      argument: [argument],
    });
  expect(audit(item, item)).toHaveLength(2);
  expect(() => audit({ ...item, leak: answer }, item)).toThrow(/case-1: owner's answer/);
  expect(() => audit(item, { earlier: answer })).toThrow(/owner_proxy_facts: owner's answer/);
  expect(() => audit(item, item, requestedAt)).toThrow(/before first verdict/);
  expect(() => audit(item, { ...item, note: argument })).toThrow(
    /owner_proxy_facts: asker's argument/
  );
  expect(() => audit(item, { as_of: "2026-02-01T00:00:01Z" })).toThrow(/later/);
});

test("the facts projection withholds the actual argument when its ask is also embedded in a requested document", () => {
  const earlier = ":::decision{#prior}\nThe owner accepted two retries yesterday.\n:::";
  const unrelatedAsk = ":::ask{#other}\nUse the existing deployment window?\n:::";
  const note = ":::ask-note{#note}\nThe next maintenance window begins Friday.\n:::";
  const text = [
    "Keep the budget at 4 GB.",
    `:::ask{#the-case}\n${argument}\n:::`,
    earlier,
    unrelatedAsk,
    note,
    "The cache uses 3 GB.",
  ].join("\n\n");
  const check = (packet: string) =>
    verifyJudgeReads({
      caseId: "embedded-case",
      requestedAt,
      fixedAt,
      packet,
      dispatch: [],
      tools: [],
      answer: [],
      argument: [argument],
    });
  expect(() => check(text)).toThrow(/embedded-case: asker's argument/);
  const facts = withholdEmbeddedDispatchAsks(text, [argument]);
  expect(facts).toContain("Keep the budget at 4 GB.");
  expect(facts).toContain("The cache uses 3 GB.");
  expect(facts).toContain(earlier);
  expect(facts).toContain(unrelatedAsk);
  expect(facts).toContain(note);
  expect(check(facts)).toEqual([]);
});
