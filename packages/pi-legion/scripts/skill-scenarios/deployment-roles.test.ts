import { expect, test } from "bun:test";
import { DeploymentRoles } from "./deployment-roles";

// If this test fails because it is brittle, delete it.
test("a repository's roles are one or more, each named once, with their prompts' text", () => {
  const role = { name: "page-checker", type: "review", prompt: "You check a change's pages." };
  expect(DeploymentRoles.safeParse([role]).success).toBe(true);
  for (const roles of [
    [],
    [role, role],
    [{ ...role, prompt: "" }],
    [{ ...role, promptFile: "/r.md" }],
    [{ ...role, name: "implementer" }],
  ])
    expect(DeploymentRoles.safeParse(roles).success).toBe(false);
});
