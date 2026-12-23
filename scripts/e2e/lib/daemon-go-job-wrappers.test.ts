import { expect } from "bun:test";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const gate = hostGate({ programs: ["python3"] });
const python = hostTool("python3");
const streamingGate = hostGate({ programs: ["bash", "python3", "tee"] });
const bash = hostTool("bash");
const streamingScratch = temporaryDirectories("fixture-log-streaming");
const cli = "//packages/daemon/cmd/legion";
const available = "//bazel/postgres:server";
const unavailableOnLegacyRoute = "//bazel/clickhouse:server";
const unavailable = "//bazel/nats:server_event_store";

function rule(name: string, ruleClass: string, attribute: object[]) {
  return JSON.stringify({ type: "RULE", rule: { name: `${cli}:${name}`, ruleClass, attribute } });
}

function innerTest(name: string, kind: string, env: string, fixture: string) {
  return rule(name, kind, [
    { name: "data", stringListValue: [`${cli}:${fixture}`] },
    { name: "env", stringDictValue: [{ key: env, value: `$(rlocationpath :${fixture})` }] },
  ]);
}

const graph = [
  innerTest("legion_test_inner", "go_test", "LEGION_TEST_FIXTURE_CLI", "legion_cli_fixture"),
  innerTest(
    "legion_shard_inner",
    "go_test_binary",
    "LEGION_TEST_FIXTURE_GIT_HOST",
    "git_host_fixture"
  ),
  rule("legion_test_service", "service_test", [
    { name: "services", stringListValue: [available, unavailableOnLegacyRoute] },
  ]),
  rule("legion_shard_service", "service_test_binary", [
    { name: "services", stringListValue: [available, unavailable] },
  ]),
  rule("legion_test", "timed_service_test", [
    { name: "service", stringValue: `${cli}:legion_test_service` },
  ]),
  rule("legion_shard_test", "timed_service_test", [
    { name: "service", stringValue: `${cli}:legion_shard_service` },
  ]),
].join("\n");

function readGraph() {
  if (python === null) throw new Error("python3 is not on this host");
  const result = Bun.spawnSync(
    [
      python,
      "-c",
      `
import json, runpy, sys
from pathlib import Path
sys.path.insert(0, str(Path(sys.argv[1]).parent))
fixture_reader = runpy.run_path(sys.argv[1])
from daemon_go_job_test_selection import missing_requirements
package = sys.argv[2]
graph = fixture_reader['RuleGraph'](sys.stdin)
notices = []
fixtures, _ = fixture_reader['fixture_labels'](graph, {package}, notices)
print(json.dumps({
    'fixtures': {key: sorted(groups) for key, groups in fixtures[package].items()},
    'notices': notices,
    'ordinary': missing_requirements(graph, package + ':legion_test', {sys.argv[3]}),
    'sharded': missing_requirements(graph, package + ':legion_shard_test', {sys.argv[3]}),
}))`,
      join(import.meta.dir, "daemon-go-job-fixtures.py"),
      cli,
      available,
    ],
    {
      stdin: Buffer.from(graph),
      env: { PATH: process.env.PATH, PYTHONDONTWRITEBYTECODE: "1" },
    }
  );
  if (result.exitCode !== 0) throw new Error(result.stderr.toString());
  return JSON.parse(result.stdout.toString());
}

gate.test("finds fixture declarations on both Go binary rule kinds", () => {
  const result = readGraph();
  expect(result.fixtures).toEqual({
    LEGION_TEST_FIXTURE_CLI: [[`${cli}:legion_cli_fixture`]],
    LEGION_TEST_FIXTURE_GIT_HOST: [[`${cli}:git_host_fixture`]],
  });
  expect(result.notices).toEqual([]);
});

gate.test("reads service requirements through timed wrappers for both rule kinds", () => {
  const result = readGraph();
  expect(result.ordinary).toEqual({ tags: [], services: [unavailableOnLegacyRoute] });
  expect(result.sharded).toEqual({ tags: [], services: [unavailable] });
});

streamingGate.test(
  "streams fixture progress before the fixture builder exits",
  async () => {
    if (bash === null) throw new Error("bash is not on this host");
    const root = streamingScratch();
    const fixture = join(root, "scripts/e2e/lib/daemon-go-job-fixtures.py");
    const evidence = join(root, "evidence");
    mkdirSync(dirname(fixture), { recursive: true });
    writeFileSync(
      fixture,
      `
from pathlib import Path
import select, sys
print('fixture build started', file=sys.stderr, flush=True)
ready, _, _ = select.select([sys.stdin], [], [], 4)
if ready:
    assert sys.stdin.readline().strip() == 'release fixture'
print('fixture build ended', file=sys.stderr, flush=True)
(Path(sys.argv[1]) / 'notice').write_text('')
`
    );
    const child = Bun.spawn(
      [
        bash,
        "-c",
        'source "$1"; daemon_go_fixtures "$2" /dev/null',
        join(root, "caller"),
        join(import.meta.dir, "daemon-go-job-run.sh"),
        evidence,
      ],
      { stdin: "pipe", stdout: "ignore", stderr: "pipe" }
    );
    try {
      const reader = child.stderr.getReader();
      const first = await reader.read();
      reader.releaseLock();
      expect(new TextDecoder().decode(first.value)).toBe("fixture build started\n");
      child.stdin.write("release fixture\n");
      child.stdin.end();
      expect(await child.exited).toBe(0);
      expect(readFileSync(join(evidence, "stderr"), "utf8")).toBe(
        "fixture build started\nfixture build ended\n"
      );
    } finally {
      if (child.exitCode === null) child.kill();
      await child.exited;
    }
  },
  12_000
);

streamingGate.test(
  "shares the CI downloader rules without changing the Job's Bazel startup options",
  () => {
    const sh = bash;
    if (sh === null) throw new Error("bash is not on this host");
    const root = streamingScratch();
    const writer = join(import.meta.dir, "../../../.github/actions/setup-bazel/home-rc.sh");
    function writeConfig(command: string, mode: string[]) {
      const home = streamingScratch();
      const rc = join(home, ".bazelrc");
      const existing = "common --jobs=2\n";
      writeFileSync(rc, existing);
      const output = Bun.spawnSync([command, writer, ...mode], {
        env: { PATH: process.env.PATH, HOME: home, RUNNER_TEMP: root },
      });
      if (output.exitCode !== 0) throw new Error(output.stderr.toString());
      return {
        existing,
        rc: readFileSync(rc, "utf8"),
        config: readFileSync(output.stdout.toString().trim(), "utf8"),
      };
    }
    const job = writeConfig(sh, ["--config-only"]);
    const ci = writeConfig(sh, []);
    expect(job.rc).toBe(job.existing);
    expect(ci.rc).not.toBe(ci.existing);
    expect(job.config).toBe(ci.config);
  }
);
