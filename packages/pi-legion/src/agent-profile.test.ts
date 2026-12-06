import { expect, test } from "bun:test";
import { AgentProfile } from "./agent-profile";

// The native setting controls both task advertising and admission. Selection must neither erase
// an operator's other disables nor enable a legacy-only agent that they had already disabled.
test("rebuilt agent policy adds legacy-only names and rollback preserves the operator's disables", () => {
  const policy = new AgentProfile();
  const operator = ["operator-private-agent"];
  expect(policy.disabled("legacy", operator)).toBe(operator);
  const rebuilt = policy.disabled("rebuilt", operator);
  expect(rebuilt).toEqual(["operator-private-agent", "oracle", "plan-gap-analyst"]);
  expect(policy.disabled("rebuilt", rebuilt)).toBe(rebuilt);
  expect(policy.disabled("legacy", rebuilt)).toEqual(operator);
  expect(policy.disabled("rebuilt", operator)).toEqual(rebuilt);
});

test("legacy selection never enables a name the operator had already disabled", () => {
  const policy = new AgentProfile();
  const operator = ["oracle", "plan-gap-analyst", "another-agent"];
  expect(policy.disabled("rebuilt", operator)).toBe(operator);
  expect(policy.disabled("legacy", operator)).toBe(operator);
});
