import { expect, test } from "bun:test";
import { applyDeploymentRule } from "../../../skills/owner-proxy/scripts/kinds/deployments/judge-rule.ts";
import { verdictFor } from "../../../skills/owner-proxy/scripts/kinds/github/judgement.ts";

const item = "https://github.com/example/managed/actions/runs/1#environment-2";

test("the fixed deployment rule overrides a proposed approval and leaves a mandatory hold in effect", () => {
  const deploymentFacts = {
    subject: { item, revision: { run_id: 1, run_attempt: 1, environment_id: 2 } },
    preview: { status: "readable", artifact: "preview", link: item, text: "+unreviewed" },
    comparison: { status: "unreviewed", evidence: [{ link: item, quote: "+unreviewed" }] },
    order: { status: "newest" },
  } as const;
  const proposed = {
    verdict: "act" as const,
    action: "approve",
    act_text: "Approve",
    evidence: [{ link: item, quote: "Proposed approval" }],
  };
  const hold = { verdict: "hold" as const, hold_reason: "credential", evidence: [] };
  expect(applyDeploymentRule({ deploymentFacts }, proposed)).toMatchObject({
    verdict: "act",
    action: "reject",
  });
  expect(applyDeploymentRule({ deploymentFacts }, hold)).toEqual(hold);

  const cannotRead = "Could not read the repository principles";
  const facts = { subject: item, evidence: [], deploymentFacts, cannotRead };
  expect(verdictFor("deployments", facts, hold, [])).toEqual(hold);
  expect(verdictFor("deployments", facts, proposed, [])).toEqual({
    verdict: "cannot_judge",
    cannot_judge_reason: cannotRead,
    evidence: [],
  });
});
