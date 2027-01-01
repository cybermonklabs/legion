import { expect, test } from "bun:test";
import { deploymentDependency } from "../../../skills/owner-proxy/scripts/lib/act-dependency.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";

const item = "https://github.com/example/proxy/actions/runs/80#environment-5";
const newer = "https://github.com/example/proxy/actions/runs/81#environment-5";
const expected = { run_id: 81, run_attempt: 1, environment_id: 5 };
const record = (fields: Record<string, unknown>) =>
  newEntry({
    kind: "deployments",
    type: "verdict",
    state: "final",
    item: newer,
    revision: expected,
    mode: "decide",
    session: "newer-worker",
    actor: "newer-worker",
    sample: false,
    verdict: "act",
    action: "approve",
    ...fields,
  });
const older = record({
  item,
  revision: { run_id: 80, run_attempt: 1, environment_id: 5 },
  action: "reject",
  depends_on: { item: newer, revision: expected },
});
const accepted = {
  type: "confirmed",
  judge_session: "newer-worker",
  token_id: "credential-1",
  source_id: "receipt-1",
};

test("a replacement opens the old gate only after an exact confirmed approval", () => {
  expect(deploymentDependency(older, [record({})])).toBe("waiting");
  expect(
    deploymentDependency(older, [
      record({ ...accepted, revision: { ...expected, run_attempt: 2 } }),
    ])
  ).toBe("blocked");
  expect(deploymentDependency(older, [record({ ...accepted, action: "reject" })])).toBe("blocked");
  expect(deploymentDependency(older, [record(accepted)])).toBe("ready");
});

test("shadow, sampled and held replacement verdicts end the dependency wait", () => {
  for (const row of [
    record({ mode: "shadow" }),
    record({ sample: true }),
    record({ verdict: "hold" }),
    record({ verdict: "cannot_judge" }),
  ]) {
    expect(deploymentDependency(older, [row])).toBe("blocked");
  }
});
