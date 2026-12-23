import { expect } from "bun:test";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";

const gate = hostGate({ programs: ["python3"] });
const python = hostTool("python3");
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
