import { expect, test } from "bun:test";

const excludedVariables = [
  "AGENT_SECRETS_MACHINE_TOKEN_FILE",
  "DISPATCH_BROKER_TOKEN_FILE",
  "DISPATCH_TOKEN",
  "DISPATCH_TOKEN_BROKER",
  "DISPATCH_TOKEN_FILE",
  "ENVOY_API_TOKEN",
  "ENVOY_TOKEN",
  "ENVOY_TOKEN_FILE",
  "GH_TOKEN",
  "GITHUB_TOKEN",
  "OWNER_PROXY_TEST_UNRECOGNIZED",
];

const inheritedAtImport = excludedVariables.filter((name) => process.env[name] !== undefined);

const environmentProbe = `
  for name do
    if printenv "$name" >/dev/null; then
      printf '%s\\n' "$name"
    fi
  done
`;

function childVariables(names: string[], env?: NodeJS.ProcessEnv): string[] {
  const child = Bun.spawnSync(["sh", "-c", environmentProbe, "sh", ...names], { env });
  expect(child.exitCode).toBe(0);
  return child.stdout.toString().trim().split("\n").filter(Boolean);
}

test("owner-proxy tests start with an allowlisted environment", () => {
  expect(process.env.PATH).toBeTruthy();
  expect(inheritedAtImport).toEqual([]);
  expect(excludedVariables.filter((name) => process.env[name] !== undefined)).toEqual([]);
});

test("children inherit the allowlisted environment", () => {
  expect(childVariables(["PATH", ...excludedVariables])).toEqual(["PATH"]);
});

test("a child can receive a token explicitly supplied by its test", () => {
  expect(
    childVariables(["PATH", "DISPATCH_TOKEN"], {
      PATH: process.env.PATH,
      DISPATCH_TOKEN: "fixture-token",
    })
  ).toEqual(["PATH", "DISPATCH_TOKEN"]);
});
