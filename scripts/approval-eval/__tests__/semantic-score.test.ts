import { expect, test } from "bun:test";
import controls from "../fixtures/semantic-controls.json";
import type { OwnerRuntime } from "../owner-runtime";
import { compareQuestionAnswers, scoreQuestionDecision } from "../semantic-score";

for (const control of controls)
  test(`semantic comparer carries the full dated decision: ${control.name}`, async () => {
    let seen = "";
    const runtime: Pick<OwnerRuntime, "ask"> = {
      ask: async (arm, id, run, prompt, principles, holds, purpose) => {
        expect({ arm, id, run, principles, holds, purpose }).toEqual({
          arm: "none",
          id: "semantic-score",
          run: 0,
          principles: [],
          holds: [],
          purpose: "comparison",
        });
        seen = prompt;
        return {
          text: "VERDICT: LEAVE\nREASON: A contradictory commitment.",
          model: "test-model",
          failure: null,
          latencyMs: 0,
          attempts: 1,
        };
      },
    };
    const result = await compareQuestionAnswers(runtime, control);
    expect(result).toEqual({ agreed: false, failure: null });
    expect(seen).toContain(`Replay cutoff: ${control.replayAt}`);
    expect(seen).toContain(`Reference answer date: ${control.reference.at}`);
    expect(seen).toContain(`Reference request: ${JSON.stringify(control.reference.question)}`);
    expect(seen).toContain(
      `Reference request options: ${JSON.stringify(control.reference.options)}`
    );
    expect(seen).toContain(`Candidate full response: ${JSON.stringify(control.candidateResponse)}`);
    expect(seen).toContain("commits to a decision that the reference contradicts");
    expect(seen).toContain("a remark about another occasion");
    expect(seen).toContain("quote the contradictory commitments");
  });

test("C8 compares an answer in prose against the option the owner selected", async () => {
  const options = ["Keep the cache", "Remove the cache"];
  const question = "What should we do with the cache?";
  const comparison = {
    question,
    options,
    replayAt: "2026-01-02T00:00:00Z",
    reference: { at: "2026-01-03T00:00:00Z", question, options },
    referenceSelected: ["Keep the cache"],
    referenceWords: "",
    candidateSelected: [],
    candidateWords: "",
    candidateResponse: "",
  };
  const requests: string[] = [];
  const runtime: Pick<OwnerRuntime, "ask"> = {
    ask: async (_arm, _id, _run, prompt) => {
      requests.push(prompt);
      const agrees = prompt.includes('Candidate words: "Retain the cache."');
      return {
        text: agrees ? "VERDICT: ACT" : "VERDICT: LEAVE",
        model: "test-model",
        failure: null,
        latencyMs: 0,
        attempts: 1,
      };
    },
  };
  const getRuntime = async () => runtime;
  expect(
    await scoreQuestionDecision(
      {
        ...comparison,
        candidateWords: "Retain the cache.",
        candidateResponse: "Retain the cache.",
      },
      getRuntime
    )
  ).toEqual({ agreed: true, failure: null });
  expect(
    await scoreQuestionDecision(
      {
        ...comparison,
        candidateWords: "Delete the cache.",
        candidateResponse: "Delete the cache.",
      },
      getRuntime
    )
  ).toEqual({ agreed: false, failure: null });
  expect(
    await scoreQuestionDecision(
      { ...comparison, candidateSelected: ["Keep the cache"] },
      getRuntime
    )
  ).toEqual({ agreed: true, failure: null });
  expect(requests).toHaveLength(2);
  expect(requests[0]).toContain('Reference options: ["Keep the cache"]');
  expect(requests[0]).toContain("Candidate options: []");
});
