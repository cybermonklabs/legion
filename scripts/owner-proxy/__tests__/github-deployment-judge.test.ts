import { expect, test } from "bun:test";
import {
  keepJudgement,
  verdictFor,
} from "../../../skills/owner-proxy/scripts/kinds/github/judgement.ts";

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
  const readable = { subject: item, evidence: [], deploymentFacts };
  expect(verdictFor("deployments", readable, proposed, [])).toMatchObject({
    verdict: "act",
    action: "reject",
  });
  expect(verdictFor("deployments", readable, hold, [])).toEqual(hold);

  const cannotRead = "Could not read the repository principles";
  const facts = { subject: item, evidence: [], deploymentFacts, cannotRead };
  expect(verdictFor("deployments", facts, hold, [])).toEqual(hold);
  expect(verdictFor("deployments", facts, proposed, [])).toEqual({
    verdict: "cannot_judge",
    cannot_judge_reason: cannotRead,
    evidence: [],
  });
});

test("a genuine unreadable decision history verdict survives an otherwise approvable deployment", () => {
  const facts = {
    subject: item,
    evidence: [],
    deploymentFacts: {
      subject: { item, revision: { run_id: 1, run_attempt: 1, environment_id: 2 } },
      preview: { status: "readable", artifact: "preview", link: item, text: "+reviewed" },
      comparison: { status: "covered", evidence: [{ link: item, quote: "+reviewed" }] },
      order: { status: "newest" },
    },
  };
  const refusal = {
    verdict: "cannot_judge" as const,
    cannot_judge_reason: "Decision search could not be read: HTTP 503",
    evidence: [{ link: item, quote: "Owner decision history is unreadable" }],
  };
  const unreadable = { ...facts, cannotRead: refusal.cannot_judge_reason };
  expect(verdictFor("code_owner_reviews", unreadable, refusal, [])).toEqual(refusal);
  expect(verdictFor("deployments", unreadable, refusal, [])).toEqual(refusal);
  const signal = {
    verdict: "cannot_judge",
    cannot_judge_reason: "apply deployment rule",
    evidence: [],
  };
  expect(verdictFor("deployments", facts, signal, [])).toMatchObject({
    verdict: "act",
    action: "approve",
  });
  const reads = JSON.stringify({
    name: "dispatch_decision_support",
    value: { limits: [refusal.cannot_judge_reason] },
  });
  expect(verdictFor("deployments", facts, signal, [], reads)).toEqual({
    ...refusal,
    evidence: [],
  });
  expect(verdictFor("deployments", facts, refusal, [], reads)).toEqual(refusal);
  expect(keepJudgement("deployments", refusal)).toBe(true);
});

test("a deployment judge refusal retains the exact newer run already read by the program", () => {
  const replacement = {
    item: "https://github.com/example/managed/actions/runs/2#environment-2",
    revision: { run_id: 2, run_attempt: 3, environment_id: 2, job_id: 4 },
    confirmation: "unconfirmed" as const,
    reason: "The approval history could not be read",
  };
  const facts = {
    subject: item,
    evidence: [],
    deploymentFacts: {
      subject: { item, revision: { run_id: 1, run_attempt: 1, environment_id: 2 } },
      preview: { status: "readable", artifact: "preview", link: item, text: "+reviewed" },
      comparison: { status: "covered", evidence: [] },
      order: { status: "newer", replacement },
    },
  };
  const refusal = {
    verdict: "cannot_judge" as const,
    cannot_judge_reason: "Decision search could not be read: HTTP 503",
    evidence: [{ link: item, quote: "Owner decision history is unreadable" }],
  };
  expect(
    verdictFor("deployments", { ...facts, cannotRead: refusal.cannot_judge_reason }, refusal, [])
  ).toMatchObject({
    ...refusal,
    supersession: [replacement],
  });
});
