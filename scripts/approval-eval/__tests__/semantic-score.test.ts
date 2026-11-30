import { expect, test } from "bun:test";
import controls from "../fixtures/semantic-controls.json";
import type { OwnerRuntime } from "../owner-runtime";
import { compareQuestionAnswers } from "../semantic-score";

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
