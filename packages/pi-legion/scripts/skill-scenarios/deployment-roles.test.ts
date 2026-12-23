import { expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { DeploymentRoles, type LaunchRole } from "./deployment-roles";
import { LaunchRequest, OwnerCasesLaunchRequest, PlanRequest } from "./scored-runs-contracts";

const LAUNCH_REQUEST = {
  project: "INFRA",
  stateDir: "/work/runs/0123456789abcdef/state",
  workspace: "/work/replay/checkout",
  daemonUrl: "http://127.0.0.1:9000",
  envoyUrl: "http://127.0.0.1:9001",
  envoyTokenFile: "/work/envoy-token",
  natsUrls: ["nats://127.0.0.1:4222"],
  bootTokenFile: "/work/runs/0123456789abcdef/secrets/boot",
  ghToken: fixtureSecret("gh"),
  ghPath: "/work/replay/bin/gh",
  path: "/work/replay/bin:/usr/bin",
  claim: { tree: "INFRA-3801", issue: "INFRA-1476", role: "architect" },
  repository: "cybermonklabs/legion",
  defaultBranch: "main",
  instructionsFile: "/work/runs/0123456789abcdef/instructions.md",
  notices: [],
};
const ROLE: LaunchRole = {
  name: "security-reviewer",
  type: "review",
  promptFile: "/work/runs/0123456789abcdef/roles/security-reviewer.md",
};

const parsed = (cases: Record<string, unknown>) =>
  Object.entries(cases)
    .filter(([, value]) => OwnerCasesLaunchRequest.safeParse(value).success)
    .map(([name]) => name);

test("an owner's launch request takes roles beyond Legion's own, each of a step's type with its prompt file by an absolute path", () => {
  const checker = { name: "migration-checker", type: "testing", promptFile: "/work/roles/m.md" };
  expect(
    parsed({
      "no role": LAUNCH_REQUEST,
      "one role": { ...LAUNCH_REQUEST, roles: [ROLE] },
      "two roles": { ...LAUNCH_REQUEST, roles: [ROLE, checker] },
    })
  ).toEqual(["no role", "one role", "two roles"]);
  expect(
    parsed({
      "a relative prompt file": {
        ...LAUNCH_REQUEST,
        roles: [{ ...ROLE, promptFile: "roles/s.md" }],
      },
      "a name of Legion's own": { ...LAUNCH_REQUEST, roles: [{ ...ROLE, name: "reviewer" }] },
      "the step role acceptance": { ...LAUNCH_REQUEST, roles: [{ ...ROLE, name: "acceptance" }] },
      "a name outside the grammar": {
        ...LAUNCH_REQUEST,
        roles: [{ ...ROLE, name: "Security_Reviewer" }],
      },
      "a type of no step": { ...LAUNCH_REQUEST, roles: [{ ...ROLE, type: "audit" }] },
      "a role named twice": { ...LAUNCH_REQUEST, roles: [ROLE, ROLE] },
      "an empty list": { ...LAUNCH_REQUEST, roles: [] },
      "a role with a model": {
        ...LAUNCH_REQUEST,
        roles: [{ ...ROLE, model: "anthropic/claude-opus-5-5" }],
      },
      "a field of its own": { ...LAUNCH_REQUEST, roleFiles: [] },
    })
  ).toEqual([]);
  expect(LaunchRequest.safeParse({ ...LAUNCH_REQUEST, roles: [ROLE] }).success).toBe(false);
});

test("plan-check takes the same deployment context as an owner's launch", () => {
  const request = { artifactId: "plan", version: 1, latestVersion: 1, blocks: [] };
  expect(PlanRequest.parse({ ...request, roles: [ROLE] }).roles).toEqual([ROLE]);
  for (const roles of [
    [],
    [ROLE, ROLE],
    [{ ...ROLE, type: "audit" }],
    [{ ...ROLE, promptFile: "relative" }],
  ])
    expect(PlanRequest.safeParse({ ...request, roles }).success).toBe(false);
});

test("a deployment's roles are one or more, each named once, with their prompts' text", () => {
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
