import { expect, test } from "bun:test";
import { disabledLegacyAgents } from "./agent-profile";

test("agent policy always disables legacy-only names without changing the operator's list", () => {
  const operator = ["operator-private-agent"];
  const disabled = disabledLegacyAgents(operator);
  expect(disabled).toEqual(["operator-private-agent", "oracle", "plan-gap-analyst"]);
  expect(operator).toEqual(["operator-private-agent"]);
  expect(disabledLegacyAgents(disabled)).toBe(disabled);
});

test("agent policy preserves every name the operator already disabled", () => {
  const operator = ["oracle", "plan-gap-analyst", "another-agent"];
  expect(disabledLegacyAgents(operator)).toBe(operator);
});
