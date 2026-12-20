import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

// pod-airlock.sh points GitHub's names at its stand and trusts the stands' authority for the whole
// machine, so it runs only on a GitHub-hosted runner and refuses, exit 2, everywhere else, before
// any sudo, sysctl, download, /etc/hosts or trust-store change. Each row runs the script itself
// with sudo, sysctl and curl first on PATH as stand-ins that record each call, change nothing and
// fail. The hosted row is the control: there the script passes the refusal and calls sudo, so an
// empty record in another row means the script called none of them.

const scratch = temporaryDirectories("pod-airlock");
const script = join(import.meta.dir, "..", "pod-airlock.sh");
const recorded = ["sudo", "sysctl", "curl"];
// The script checks these are on PATH before its first sudo; on a machine without one, a
// stand-in that does nothing lets the hosted row reach that sudo.
const required = ["go", "git", "jq", "psql", "setsid", "sha256sum"];
const unset = ["GITHUB_ACTIONS", "RUNNER_ENVIRONMENT", "POD_AIRLOCK_EVIDENCE"];

function run(env: Record<string, string>) {
  const dir = scratch();
  const bin = join(dir, "bin");
  const tmp = join(dir, "tmp");
  const calls = join(dir, "calls.log");
  mkdirSync(bin);
  mkdirSync(tmp);
  for (const name of recorded) {
    writeFileSync(
      join(bin, name),
      `#!/bin/sh\nprintf '%s\\n' "${name} $*" >>${JSON.stringify(calls)}\nexit 1\n`,
      { mode: 0o755 }
    );
  }
  for (const name of required) {
    if (Bun.which(name) === null) {
      writeFileSync(join(bin, name), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
    }
  }
  const inherited = Object.fromEntries(
    Object.entries(process.env).filter(([key]) => !unset.includes(key))
  );
  const result = Bun.spawnSync(["bash", script], {
    env: {
      ...inherited,
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      TMPDIR: tmp,
      LEGION_TEST_PG_DSN: "postgres://nobody@127.0.0.1:1/none",
      ...env,
    },
    stdout: "pipe",
    stderr: "pipe",
  });
  return {
    code: result.exitCode,
    output: result.stdout.toString() + result.stderr.toString(),
    calls: existsSync(calls) ? readFileSync(calls, "utf8").trim().split("\n") : [],
    made: readdirSync(tmp),
  };
}

for (const [where, env] of [
  ["outside GitHub Actions", {}],
  ["on a self-hosted runner", { GITHUB_ACTIONS: "true", RUNNER_ENVIRONMENT: "self-hosted" }],
  ["with RUNNER_ENVIRONMENT alone", { RUNNER_ENVIRONMENT: "github-hosted" }],
] as const) {
  test(`pod-airlock.sh refuses ${where}, exit 2, and calls and makes nothing`, () => {
    const refused = run(env);
    expect({ code: refused.code, calls: refused.calls, made: refused.made }).toEqual({
      code: 2,
      calls: [],
      made: [],
    });
    expect(refused.output).toContain("GITHUB_ACTIONS=true and RUNNER_ENVIRONMENT=github-hosted");
  });
}

test("control: on a GitHub-hosted runner pod-airlock.sh passes the refusal and calls sudo", () => {
  const hosted = run({ GITHUB_ACTIONS: "true", RUNNER_ENVIRONMENT: "github-hosted" });
  expect({ code: hosted.code, calls: hosted.calls }).toEqual({ code: 3, calls: ["sudo -n true"] });
  expect(hosted.made.length).toBeGreaterThan(0);
});
