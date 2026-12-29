import { expect, test } from "bun:test";
import { makeReplayDispatch, verifyJudgeReads } from "../judge-replay";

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
