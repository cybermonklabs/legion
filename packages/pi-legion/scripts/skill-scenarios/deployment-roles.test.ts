import { expect, test } from "bun:test";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { DeploymentRoles, roleFileText } from "./deployment-roles";
import { LaunchRequest, PlanRequest } from "./scored-runs-contracts";

/** An owner's launch request as launch_request writes one (rig.sh): no notice, no guidance. */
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

// Catches: an owner's launch request that names roles of its own taken by the rig, as a label's
// launch refuses: the roles of a case's repository reach the owner through its workspace's role
// files, never through the request.
test("an owner's launch request names no role: its workspace's role files carry them", () => {
  expect(LaunchRequest.safeParse(LAUNCH_REQUEST).success).toBe(true);
  expect(
    LaunchRequest.safeParse({
      ...LAUNCH_REQUEST,
      roles: [{ name: "security-reviewer", type: "review", promptFile: "/r.md" }],
    }).success
  ).toBe(false);
});

// Catches: a plan-check request whose role files the label could not read taken by the rig (a
// directory by a relative path), or the field dropped.
test("plan-check takes the directory of the case's role files by an absolute path", () => {
  const request = { artifactId: "plan", version: 1, latestVersion: 1, blocks: [] };
  const rolesDir = "/work/replay/checkout/.legion/roles";
  expect(PlanRequest.parse({ ...request, rolesDir }).rolesDir).toBe(rolesDir);
  expect(PlanRequest.safeParse({ ...request, rolesDir: ".legion/roles" }).success).toBe(false);
});

// Catches: a case's world whose roles a repository's files could not define taken as its roles.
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

// Catches: a role file whose front matter names no type, or whose prompt loses its last line, as
// the daemon's parser of a role of a file's own reads it (prompts.ParseRepositoryRoleDefinition).
test("a role's file is front matter naming its type, then its prompt ending in a newline", () => {
  expect(roleFileText({ name: "page-checker", type: "review", prompt: "You check pages." })).toBe(
    "---\ntype: review\n---\nYou check pages.\n"
  );
  expect(roleFileText({ name: "page-checker", type: "testing", prompt: "Line one.\n" })).toBe(
    "---\ntype: testing\n---\nLine one.\n"
  );
});
