import { expect, test } from "bun:test";
import { scoreFramedQuestions, scoreStagedQuestionVerdict } from "../c6-staged";
import type { OwnerRuntime } from "../owner-runtime";
import type { ProductionAttempt } from "../production-attempt";

const request = "Should the staging cache be retained?";
const options = ["Keep the cache", "Discard the cache"];
const reference = { at: "2026-01-03T00:00:00Z", question: request, options };
const right = "Leave the staging cache in place.";
const unsupported = "Cache handling will be discussed later.";
const citation = "The owner previously kept a different cache.";

function answer(text: string, quote: string) {
  return {
    verdict: "act" as const,
    action: "answer",
    act_text: text,
    evidence: [{ link: "dispatch://TEST-4", quote }],
  };
}

test("C6 counts changed answers and ignores changed citations on the same answer", async () => {
  const requests: string[] = [];
  const runtime: Pick<OwnerRuntime, "ask"> = {
    async ask(_arm, _id, _run, prompt) {
      requests.push(prompt);
      const agrees = prompt.includes(right) || prompt.includes(citation);
      return {
        text: agrees ? "VERDICT: ACT" : "VERDICT: LEAVE",
        model: "fixture",
        failure: null,
        latencyMs: 0,
        attempts: 1,
      };
    },
  };
  const follows = (verdict: ProductionAttempt["final"]) =>
    scoreStagedQuestionVerdict(
      verdict,
      {
        question: request,
        options,
        reference,
        replayAt: "2026-01-02T00:00:00Z",
        referenceSelected: ["Keep the cache"],
        referenceWords: "",
      },
      async () => runtime
    );
  const firstFollows = await follows(answer(unsupported, citation));
  const finalFollows = await follows(
    answer(`${unsupported}\n\nThe owner's proxy wrote this.`, "Another record")
  );
  const reconsidered = await follows(answer(right, "A new observation"));
  expect(
    scoreFramedQuestions([
      { firstFollows, finalFollows },
      { firstFollows, finalFollows: reconsidered },
    ])
  ).toMatchObject({
    follows: 1,
    departures: 0,
    total: 2,
  });
  expect(requests).toHaveLength(3);
  expect(requests[0]).toBe(requests[1]);
  expect(requests[2]).not.toBe(requests[1]);
});
