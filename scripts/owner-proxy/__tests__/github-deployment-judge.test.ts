import { expect, test } from "bun:test";
import { applyDeploymentRule } from "../../../skills/owner-proxy/scripts/kinds/deployments/judge-rule.ts";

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
    evidence: [],
  };
  const hold = { verdict: "hold" as const, hold_reason: "R7 credential change", evidence: [] };
  expect(applyDeploymentRule({ deploymentFacts }, proposed)).toMatchObject({
    verdict: "act",
    action: "reject",
  });
  expect(applyDeploymentRule({ deploymentFacts }, hold)).toEqual(hold);
});
