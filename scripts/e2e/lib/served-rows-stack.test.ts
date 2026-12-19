// The run tokens a seed makes (claude-served-rows.sh --token-seed): two runs given one seed that
// run the same rows make the same tokens in the same order, so the Messages stand-in sends both
// the same answer bytes; within a run each token is distinct and of the form TOKEN finds.
import { expect, test } from "bun:test";
import { seedTokens, TOKEN, token } from "./served-rows-stack";

function seededRun(seed: string): string[] {
  seedTokens(seed);
  return ["anchor", "F", "anchor", "F"].map(token);
}

test("two runs given one seed make the same tokens, each distinct and of the run's form", () => {
  const first = seededRun("compare");
  expect(seededRun("compare")).toEqual(first);
  expect(new Set(first).size).toBe(first.length);
  for (const made of first) expect(made.match(TOKEN)).toEqual([made]);
  expect(first[1]).toStartWith("SRF-");
});

test("another seed makes other tokens", () => {
  expect(seededRun("other")).not.toEqual(seededRun("compare"));
});
