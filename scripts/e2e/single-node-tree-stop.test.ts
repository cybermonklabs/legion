import { expect, test } from "bun:test";
import { mkdirSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "./lib/script-functions";

const script = join(import.meta.dir, "single-node-acceptance.sh");
const jq = hostTool("jq");
const scratch = temporaryDirectories("single-node-tree-stop");
const functions = scriptFunctions(script, join(import.meta.dir, "lib", "rig-services.sh"));

function withJq(): string {
  const dir = scratch();
  if (jq === null) throw new Error("the tree-stop functions need jq");
  mkdirSync(join(dir, "bin"));
  symlinkSync(jq, join(dir, "bin", "jq"));
  return dir;
}

function bash(dir: string, body: string, ...args: string[]) {
  const run = Bun.spawnSync(["bash", "-c", `set -euo pipefail\n${body}`, "tree-stop", ...args], {
    env: { PATH: `${join(dir, "bin")}:${process.env.PATH}` },
  });
  return { status: run.exitCode, stdout: run.stdout.toString(), stderr: run.stderr.toString() };
}

for (const [args, accepted] of [
  [["--scenario", "tree-stop"], true],
  [["--scenario", "tree-stop", "--control", "child-left-running"], true],
  [["--scenario", "two-merges", "--expect", "refused"], true],
  [["--scenario", "tree-stop", "--control", "left-running"], false],
  [["--scenario", "tree-stop", "--expect", "refused"], false],
  [["--scenario", "two-merges", "--expect", "refused", "--control", "child-left-running"], false],
] as const) {
  test(`the driver ${accepted ? "takes" : "refuses"} ${args.join(" ")}`, () => {
    const notCheckout = scratch();
    const run = Bun.spawnSync(["bash", script, ...args, "--source", notCheckout]);
    expect(run.exitCode).toBe(2);
    const stderr = run.stderr.toString();
    if (accepted) expect(stderr).toBe("--source must name a Legion checkout\n");
    else expect(stderr).toStartWith("usage: single-node-acceptance.sh --scenario ");
  });
}

for (const [scenario, cap] of [
  ["tree-stop", "3"],
  ["two-merges", "1"],
] as const) {
  test(`the ${scenario} daemon takes admission_cap ${cap}`, () => {
    const work = withJq();
    writeFileSync(join(work, "github-apps.yaml"), "github_apps: {}\n");
    const run = bash(
      work,
      `work=$1 state=$1/state model_base_url= scenario=$2 tree_stop_cap=3 HOME=/operator
fail() { printf 'FAIL %s\\n' "$*" >&2; exit 1; }
scratch_legion_config() { printf 'project: RIG\\nadmission_cap: 1\\n'; }
${functions("github_uses_airlock")}
${functions("scratch_pane_env")}
${functions("write_legion_config")}
write_legion_config
cat "$work/legion.yaml"`,
      work,
      scenario
    );
    expect(run.stderr).toBe("");
    expect(run.status).toBe(0);
    expect(Bun.YAML.parse(run.stdout)).toMatchObject({ admission_cap: Number(cap) });
  });
}

const claims = JSON.stringify({
  claims: [
    {
      token: "c-live",
      issue: "SN-3",
      role: "architect",
      state: "running",
      session: "s1",
      locator: { tmux: { pane: "%live" } },
    },
    {
      token: "c-dead-pane",
      issue: "SN-3",
      role: "planner",
      state: "running",
      session: "s2",
      locator: { tmux: { pane: "%dead" } },
    },
    {
      token: "c-starting",
      issue: "SN-3",
      role: "implementer",
      state: "starting",
      session: "s3",
      locator: { tmux: { pane: "%live" } },
    },
    {
      token: "c-gone",
      issue: "SN-3",
      role: "tester",
      state: "running",
      session: "s4",
      processGone: true,
      locator: { tmux: { pane: "%live" } },
    },
    {
      token: "c-no-session",
      issue: "SN-3",
      role: "reviewer",
      state: "running",
      session: "",
      locator: { tmux: { pane: "%live" } },
    },
    {
      token: "c-stored-word",
      issue: "SN-3",
      role: "merger",
      state: "working",
      session: "s6",
      locator: { tmux: { pane: "%live" } },
    },
    {
      token: "p-live",
      issue: "SN-1",
      role: "architect",
      state: "running",
      session: "s7",
      locator: { tmux: { pane: "%live" } },
    },
  ],
});

test("a session is live only while its claim is running, with a session, no processGone and a live pane", () => {
  const work = withJq();
  const run = bash(
    work,
    `tree_stop_pane_alive() { [ "$1" = "%live" ]; }
${functions("tree_stop_live")}
tree_stop_live "$1" SN-3 "C SN-3"`,
    claims
  );
  expect(run.stderr).toBe("");
  expect(run.status).toBe(0);
  expect(run.stdout).toBe("C SN-3\tc-live\tarchitect\ts1\t%live\n");
});

test("a watched session ends once its claim is not running and its pane holds no live process", () => {
  const work = withJq();
  const run = bash(
    work,
    `tree_stop_pane_alive() { [ "$1" = "%live" ]; }
${functions("tree_stop_still_live")}
${functions("tree_stop_ended")}
said() { if "$@"; then printf '%s yes\\n' "$1"; else printf '%s no\\n' "$1"; fi; }
live=$'C SN-3\\tc-live\\tarchitect\\ts1\\t%live'
moved=$'C SN-3\\tc-live\\tarchitect\\ts9\\t%live'
gone=$'C SN-3\\tc-live\\tarchitect\\ts1\\t%dead'
ended=$(jq -c '.claims[0].state = "queued"' <<<"$1")
said tree_stop_still_live "$1" "$live"
said tree_stop_still_live "$1" "$moved"
said tree_stop_ended "$1" "$live"
said tree_stop_ended "$ended" "$live"
said tree_stop_ended "$ended" "$gone"`,
    claims
  );
  expect(run.stderr).toBe("");
  expect(run.stdout).toBe(
    [
      "tree_stop_still_live yes",
      "tree_stop_still_live no",
      "tree_stop_ended no",
      "tree_stop_ended no",
      "tree_stop_ended yes",
      "",
    ].join("\n")
  );
});

const rigFunctions = scriptFunctions(join(import.meta.dir, "lib", "rig.sh"));

function stalledPsql(body: string): string {
  const work = withJq();
  writeFileSync(join(work, "bin", "psql"), `#!/bin/sh\n${body}\n`, { mode: 0o755 });
  return work;
}

const psqlReads = `work=$1 evidence=$1 rig_backend= timeout_hook= rig_psql_wait=1 rig_psql_grace=5 issue=SN-1
fail() { printf 'FAIL %s\\n' "$*" >&2; exit 1; }
note() { :; }
pg_dsn() { printf 'postgresql:///%s\\n' "$1"; }
${functions("rig_psql")}
${functions("psql_poll_stop")}`;

for (const [stall, body, least] of [
  ["ends at TERM", "exec sleep 30", 1_000],
  ["ignores TERM", "trap '' TERM; exec sleep 30", 6_000],
] as const) {
  test(`a psql read that ${stall} fails at its deadline and names its database`, () => {
    const work = stalledPsql(body);
    const began = performance.now();
    const run = bash(
      work,
      `${psqlReads}\nrig_psql legion -tAc 'select 1' || echo "status $?"`,
      work
    );
    const took = performance.now() - began;
    expect(took).toBeGreaterThanOrEqual(least - 50);
    expect(took).toBeLessThan(least + 9_000);
    expect(run.stderr).toBe(
      "psql on the legion database did not end within 1 s (TERM at 1 s, KILL 5 s later)\n"
    );
    expect(run.stdout).toBe("status 124\n");
  }, 30_000);
}

test("a psql read killed before its deadline reports the kill, not the deadline", () => {
  const work = stalledPsql("kill -KILL $$");
  const run = bash(
    work,
    `${psqlReads}\nrig_psql dispatch -tAc 'select 1' || echo "status $?"`,
    work
  );
  expect(run.stderr).toBe("psql on the dispatch database was killed by signal KILL\n");
  expect(run.stdout).toBe("status 137\n");
});

test("a psql read that ends keeps its output and its status", () => {
  const work = stalledPsql(`printf 'answer %s\\n' "$*"; exit 3`);
  const run = bash(work, `${psqlReads}\nrig_psql legion -tAc 'select 1' || echo "status $?"`, work);
  expect(run.stderr).toBe("");
  expect(run.stdout).toBe(
    "answer -X -w -v ON_ERROR_STOP=1 postgresql:///legion -tAc select 1\nstatus 3\n"
  );
});

for (const [cause, body, reason] of [
  ["a psql read's deadline", "exec sleep 30", "psql did not end within 1 s"],
  ["a killed psql read", "kill -KILL $$", "psql was killed by signal KILL"],
] as const) {
  test(`a counter poll stops its wait at ${cause}`, () => {
    const work = stalledPsql(body);
    const began = performance.now();
    const run = bash(
      work,
      `${psqlReads}
${functions("counter_db")}
${functions("counter_park_queued")}
${rigFunctions("until_true")}
until_true 300 "the daemon to queue the park of the idle issue" counter_park_queued 2027-01-01T00:00:00Z`,
      work
    );
    expect(performance.now() - began).toBeLessThan(15_000);
    expect(run.status).toBe(1);
    expect(run.stderr).toBe(
      `FAIL stopped waiting for the daemon to queue the park of the idle issue after 1 polls: ${reason}\n`
    );
  }, 30_000);
}

test("the late-event wait stops at a psql read's deadline and keeps its reason", () => {
  const work = stalledPsql("exec sleep 30");
  const began = performance.now();
  const run = bash(
    work,
    `${psqlReads}
${functions("tree_stop_applied")}
${functions("tree_stop_applied_late")}
${functions("tree_stop_within")}
if tree_stop_within 60 "the daemon to apply E" tree_stop_applied_late E; then echo applied; else printf 'stopped: %s\\n' "$until_true_stop"; fi`,
    work
  );
  expect(performance.now() - began).toBeLessThan(15_000);
  expect(run.stderr).toBe("");
  expect(run.stdout).toBe("stopped: psql did not end within 1 s\n");
}, 30_000);
