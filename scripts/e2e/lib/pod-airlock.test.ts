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

// behave gives a stand-in a body of its own, run after it records its call, in place of `exit 1`;
// a name it gives beyond `recorded` is recorded the same way.
function run(env: Record<string, string>, behave: Record<string, string> = {}) {
  const dir = scratch();
  const bin = join(dir, "bin");
  const tmp = join(dir, "tmp");
  const calls = join(dir, "calls.log");
  mkdirSync(bin);
  mkdirSync(tmp);
  for (const name of required) {
    if (Bun.which(name) === null) {
      writeFileSync(join(bin, name), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
    }
  }
  for (const name of new Set([...recorded, ...Object.keys(behave)])) {
    writeFileSync(
      join(bin, name),
      `#!/bin/sh\nprintf '%s\\n' "${name} $*" >>${JSON.stringify(calls)}\n${behave[name] ?? "exit 1"}\n`,
      { mode: 0o755 }
    );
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
    tmp,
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

// When the stack does not come up, the script lists every listener on port 443 with its process
// (sudo ss) into the evidence before it exits UNKNOWN, so a stand that could not bind its address
// names what held it. The stand-ins take the run up to the stack: sudo and gh's download pass, and
// setsid ends at once, as dev-airlock.sh ends when a stand cannot bind.
test("a stack that does not come up leaves every listener on port 443 in the evidence, then UNKNOWN", () => {
  const listener = 'LISTEN 0 4096 127.0.0.2:443 0.0.0.0:* users:(("holder",pid=4242,fd=3))';
  const failed = run(
    { GITHUB_ACTIONS: "true", RUNNER_ENVIRONMENT: "github-hosted" },
    {
      sudo: `if [ "$1" = ss ]; then printf '%s\\n' '${listener}'; fi\nexit 0`,
      sysctl: "echo 1024",
      curl: 'while [ "$#" -gt 0 ]; do if [ "$1" = -o ]; then : >"$2"; fi; shift; done',
      sha256sum: "cat >/dev/null",
      tar: "exit 0",
      gh: "echo 'gh version 2.98.0'",
      go: "exit 0",
      setsid: "exit 1",
    }
  );
  const work = failed.made.find((name) => name.startsWith("pod-airlock."));
  const record = work === undefined ? "" : join(failed.tmp, work, "evidence", "listeners-443.txt");
  expect({
    code: failed.code,
    listed: failed.calls.includes("sudo ss -ltnp sport = :443"),
  }).toEqual({
    code: 3,
    listed: true,
  });
  expect(failed.output).toContain("UNKNOWN: dev-airlock.sh exited before it was ready");
  expect(existsSync(record) ? readFileSync(record, "utf8") : `no file ${record}`).toContain(
    listener
  );
});
