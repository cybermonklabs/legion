import { expect, test } from "bun:test";
import { existsSync, mkdirSync, readFileSync, realpathSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";

const graphGate = hostGate({ programs: ["python3"] });
const streamingGate = hostGate({ programs: ["bash", "python3", "tee", "timeout", "jq"] });
const prepareGate = hostGate({ programs: ["bash", "python3", "tee", "timeout"] });
const python = hostTool("python3");
const bash = hostTool("bash");
const fixtureReader = join(import.meta.dir, "daemon-go-job-fixtures.py");
const pythonEnv = { PATH: process.env.PATH, PYTHONDONTWRITEBYTECODE: "1" };
const loadFixtureReader = `
import runpy, sys
from pathlib import Path
sys.path.insert(0, str(Path(sys.argv[1]).parent))
fixture_reader = runpy.run_path(sys.argv[1])
`;
const cli = "//packages/daemon/cmd/legion";
const available = "//bazel/postgres:server";
const unavailableToServiceTest = "//bazel/clickhouse:server";
const unavailableToTimedTest = "//bazel/nats:server_event_store";
const fixtureTarget = `${cli}:legion_cli_fixture`;
const fixtureOutput = "bazel-bin/legion_cli_fixture";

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
  innerTest("legion_go_test", "go_test", "LEGION_TEST_FIXTURE_CLI", "legion_cli_fixture"),
  innerTest(
    "legion_go_test_binary",
    "go_test_binary",
    "LEGION_TEST_FIXTURE_GIT_HOST",
    "git_host_fixture"
  ),
  rule("legion_service_test", "service_test", [
    { name: "services", stringListValue: [available, unavailableToServiceTest] },
  ]),
  rule("legion_service_test_binary", "service_test_binary", [
    { name: "services", stringListValue: [available, unavailableToTimedTest] },
  ]),
  rule("legion_timed_service_test", "timed_service_test", [
    { name: "service", stringValue: `${cli}:legion_service_test_binary` },
  ]),
  rule("legion_service_test_v2", "service_test_v2", [
    { name: "services", stringListValue: [available, unavailableToTimedTest] },
  ]),
  rule("legion_timed_service_test_v2", "timed_service_test", [
    { name: "service", stringValue: `${cli}:legion_service_test_v2` },
  ]),
].join("\n");

function readGraph() {
  if (python === null) throw new Error("python3 is not on this host");
  const result = Bun.spawnSync(
    [
      python,
      "-c",
      `${loadFixtureReader}
import json
from daemon_go_job_test_selection import missing_requirements
package = sys.argv[2]
graph = fixture_reader['RuleGraph'](sys.stdin)
notices = []
fixtures, _ = fixture_reader['fixture_labels'](graph, {package}, notices)
print(json.dumps({
    'fixtures': {key: sorted(groups) for key, groups in fixtures[package].items()},
    'notices': notices,
    'direct': missing_requirements(graph, package + ':legion_service_test', {sys.argv[3]}),
    'timed': missing_requirements(graph, package + ':legion_timed_service_test', {sys.argv[3]}),
    'future': missing_requirements(graph, package + ':legion_timed_service_test_v2', {sys.argv[3]}),
}))`,
      fixtureReader,
      cli,
      available,
    ],
    {
      stdin: Buffer.from(graph),
      env: pythonEnv,
    }
  );
  if (result.exitCode !== 0) throw new Error(result.stderr.toString());
  return JSON.parse(result.stdout.toString());
}

graphGate.describe("Go fixture declarations in the Bazel graph", () => {
  test("reads go_test and go_test_binary", () => {
    const result = readGraph();
    expect(result.fixtures).toEqual({
      LEGION_TEST_FIXTURE_CLI: [[fixtureTarget]],
      LEGION_TEST_FIXTURE_GIT_HOST: [[`${cli}:git_host_fixture`]],
    });
    expect(result.notices).toEqual([]);
  });
});

graphGate.describe("missing services in the Bazel graph", () => {
  test("reads service_test directly and service_test_binary through a timed wrapper", () => {
    const result = readGraph();
    expect(result.direct).toEqual({ tags: [], services: [unavailableToServiceTest] });
    expect(result.timed).toEqual({ tags: [], services: [unavailableToTimedTest] });
  });

  test("reads a timed wrapper's services even for an unfamiliar owner rule kind", () => {
    expect(readGraph().future).toEqual({ tags: [], services: [unavailableToTimedTest] });
  });
});

async function firstLine(stream: ReadableStream<Uint8Array>) {
  const reader = stream.getReader();
  const decode = async () => {
    const decoder = new TextDecoder();
    let text = "";
    for (;;) {
      const chunk = await reader.read();
      if (chunk.done) throw new Error(`Fixture stderr ended before a complete line: ${text}`);
      text += decoder.decode(chunk.value, { stream: true });
      const newline = text.indexOf("\n");
      if (newline !== -1) return text.slice(0, newline + 1);
    }
  };
  try {
    return await settled("the first fixture progress line on stderr", decode());
  } finally {
    reader.releaseLock();
  }
}

streamingGate.describe("daemon_go_fixtures shell wrapper", () => {
  const scratch = temporaryDirectories("fixture-log-streaming");
  for (const exitCode of [0, 1]) {
    test(`streams fixture progress and records builder exit ${exitCode}`, async () => {
      if (bash === null) throw new Error("bash is not on this host");
      const root = scratch();
      const fixture = join(root, "scripts/e2e/lib/daemon-go-job-fixtures.py");
      const evidence = join(root, "evidence");
      mkdirSync(dirname(fixture), { recursive: true });
      writeFileSync(
        fixture,
        `
from pathlib import Path
import sys
print('fixture build started', file=sys.stderr, flush=True)
assert sys.stdin.readline().strip() == 'release fixture'
print('fixture build ended', file=sys.stderr, flush=True)
(Path(sys.argv[1]) / 'notice').write_text('')
sys.exit(${exitCode})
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
      let stdinOpen = true;
      try {
        expect(await firstLine(child.stderr)).toBe("fixture build started\n");
        child.stdin.write("release fixture\n");
        child.stdin.end();
        stdinOpen = false;
        expect(await settled("daemon_go_fixtures to exit", child.exited)).toBe(
          exitCode === 1 ? 3 : 0
        );
        expect(existsSync(join(evidence, "setup_failed"))).toBe(exitCode === 1);
        const notice =
          exitCode === 1
            ? `The Job could not prepare fixtures or CI-only routes in ${evidence}. See ${join(evidence, "stderr")}.\n`
            : "";
        expect(readFileSync(join(evidence, "notice"), "utf8")).toBe(notice);
        expect(readFileSync(join(evidence, "stderr"), "utf8")).toBe(
          `fixture build started\nfixture build ended\n${notice}`
        );
      } finally {
        if (stdinOpen) child.stdin.end();
        if (child.exitCode === null) child.kill("SIGKILL");
        await child.exited;
        await child.stderr.cancel();
      }
    });
  }
});

async function prepareFixtures(
  root: string,
  { writerFails = false, stall = false }: { writerFails?: boolean; stall?: boolean } = {}
) {
  if (python === null) throw new Error("python3 is not on this host");
  const evidence = join(root, "fixtures");
  const downloader = join(evidence, "bazel-downloader.cfg");
  const home = join(root, "home");
  const packageDir = cli.slice(2);
  const bazel = join(root, "bazel");
  mkdirSync(evidence);
  if (writerFails) mkdirSync(downloader);
  mkdirSync(home);
  mkdirSync(join(root, packageDir), { recursive: true });
  writeFileSync(join(root, packageDir, "BUILD.bazel"), "");
  const config = join(root, "config.json");
  writeFileSync(config, JSON.stringify({ steps: [{ dir: ".", packages: [`./${packageDir}`] }] }));
  const goBinary = innerTest(
    "legion_go_test_binary",
    "go_test_binary",
    "LEGION_TEST_FIXTURE_CLI",
    "legion_cli_fixture"
  );
  writeFileSync(join(root, "graph.ndjson"), `${goBinary}\n`);
  writeFileSync(
    bazel,
    `#!${python}
import json, os, signal, sys
from pathlib import Path

args = sys.argv[1:]
if args[0] == 'shutdown':
    assert len(args) == 1, args
else:
    assert args[0] == '--batch', args
    args = args[1:]
command, *args = args
with Path('bazel-calls.ndjson').open('a') as calls:
    calls.write(json.dumps([command, *args]) + '\\n')
label = ${JSON.stringify(fixtureTarget)}
output = Path(${JSON.stringify(fixtureOutput)})
if command == 'query':
    assert '--output=streamed_jsonproto' in args, args
    query = Path(next(arg.split('=', 1)[1] for arg in args if arg.startswith('--query_file=')))
    assert query.read_text().strip() == 'set("${cli}:*")'
    print(Path('graph.ndjson').read_text(), end='')
elif command == 'build':
    assert label in args, args
    if 'STALL_BAZEL_BUILD' in os.environ:
        def interrupted(_signal, _frame):
            Path('bazel-interrupted').write_text('SIGINT\\n')
            sys.exit(130)
        signal.signal(signal.SIGINT, interrupted)
        sys.stdin.read(1)
        sys.exit('the test closed stdin before Bazel was stopped')
    output.parent.mkdir()
    output.write_text('#!/bin/sh\\nexit 0\\n')
    output.chmod(0o755)
elif command == 'cquery':
    assert '--output=starlark' in args, args
    assert args[-1] == 'set(' + json.dumps(label) + ')', args
    print(f'{label}\\t{output}')
elif command == 'info':
    assert args == ['execution_root'], args
    print(Path.cwd())
elif command != 'shutdown':
    sys.exit(f'unexpected Bazel invocation: {sys.argv}')
`,
    { mode: 0o755 }
  );
  if (bash === null) throw new Error("bash is not on this host");
  const child = Bun.spawn(
    stall
      ? [
          bash,
          "-c",
          'source "$1"; daemon_go_fixtures "$2" "$3"',
          join(import.meta.dir, "../../../caller"),
          join(import.meta.dir, "daemon-go-job-run.sh"),
          evidence,
          config,
        ]
      : [
          python,
          "-c",
          `${loadFixtureReader}
import json
fixture_reader['prepare'](Path(sys.argv[2]), json.loads(Path(sys.argv[3]).read_text()), '')
`,
          fixtureReader,
          evidence,
          config,
        ],
    {
      cwd: root,
      env: {
        ...pythonEnv,
        PATH: `${dirname(python)}:${pythonEnv.PATH}`,
        BAZEL: bazel,
        HOME: home,
        TMPDIR: root,
        DAEMON_GO_FIXTURE_SECONDS: stall ? "2" : undefined,
        STALL_BAZEL_BUILD: stall ? "1" : undefined,
      },
      stdin: "pipe",
      stdout: "ignore",
      stderr: "pipe",
    }
  );
  let status: number;
  let stderr: string;
  try {
    [status, stderr] = await settled(
      "the Job's fixture preparation to exit",
      Promise.all([child.exited, new Response(child.stderr).text()])
    );
    if (!stall && status !== 0) throw new Error(`Fixture preparation exited ${status}:\n${stderr}`);
  } finally {
    // Closing stdin also frees the blocked Bazel stub if prepare never enforces its budget.
    child.stdin.end();
    if (child.exitCode === null) child.kill("SIGKILL");
    await child.exited;
  }
  const calls = readFileSync(join(root, "bazel-calls.ndjson"), "utf8")
    .trimEnd()
    .split("\n")
    .map((line): string[] => JSON.parse(line));
  return {
    calls,
    downloader,
    home,
    env: existsSync(join(evidence, "1.env")) ? readFileSync(join(evidence, "1.env"), "utf8") : "",
    interrupted: existsSync(join(root, "bazel-interrupted")),
    setupFailed: existsSync(join(evidence, "setup_failed")),
    status,
    stderr,
    notice: readFileSync(join(evidence, "notice"), "utf8"),
  };
}

function requestedDownloaderFlags(calls: string[][]) {
  return calls
    .filter(([command]) => command === "build" || command === "cquery")
    .map(([command, ...args]) => [
      command,
      ...args.filter((arg) => arg.startsWith("--downloader_config")),
    ]);
}

prepareGate.describe("Bazel setup in daemon-go-job-fixtures.prepare", () => {
  const scratch = temporaryDirectories("fixture-prepare");

  test("passes the downloader configuration to build and cquery and binds the fixture", async () => {
    const root = realpathSync(scratch());
    const result = await prepareFixtures(root);
    const flag = `--downloader_config=${result.downloader}`;
    expect(requestedDownloaderFlags(result.calls)).toEqual([
      ["build", flag],
      ["cquery", flag],
    ]);
    expect(existsSync(join(result.home, ".bazelrc"))).toBe(false);
    expect(result.env).toBe(`LEGION_TEST_FIXTURE_CLI=${join(root, fixtureOutput)}\0`);
    expect(result.notice).toBe("");
    expect(result.calls.at(-1)).toEqual(["shutdown"]);
  });

  test("reports a downloader writer failure and still binds the fixture", async () => {
    const root = realpathSync(scratch());
    const result = await prepareFixtures(root, { writerFails: true });
    expect(requestedDownloaderFlags(result.calls)).toEqual([["build"], ["cquery"]]);
    expect(result.env).toBe(`LEGION_TEST_FIXTURE_CLI=${join(root, fixtureOutput)}\0`);
    expect(result.notice).toBe(
      "The Job could not write the Bazel downloader configuration. It builds fixtures without it.\n"
    );
  });

  test("interrupts a stalled Bazel client and records a setup error", async () => {
    const result = await prepareFixtures(realpathSync(scratch()), { stall: true });
    expect(result.status).toBe(3);
    expect(result.interrupted).toBe(true);
    expect(result.calls.map(([command]) => command)).toEqual(["query", "build", "shutdown"]);
    expect(result.setupFailed).toBe(true);
    expect(result.notice).toContain("2-second");
    expect(result.stderr).toContain(result.notice.trim());
    expect(result.env).toBe("");
  });
});

const unreadableRoutes = temporaryDirectories("unreadable-job-route");

streamingGate.test("refuses an unreadable CI-only route before Go runs", () => {
  if (bash === null) throw new Error("bash is not on this host");
  const root = unreadableRoutes();
  const route = join(root, "2.routes");
  writeFileSync(join(root, "1.routes"), '{"./fixture":[]}');
  mkdirSync(route);
  const config = join(root, "config.json");
  writeFileSync(config, '{"steps":[{},{}]}');
  const result = Bun.spawnSync([
    bash,
    "-c",
    'source "$1"; daemon_go_validate_routes "$2" "$3"',
    join(import.meta.dir, "../../../caller"),
    join(import.meta.dir, "daemon-go-job-run.sh"),
    root,
    config,
  ]);
  expect(result.exitCode).toBe(3);
  expect(result.stdout.toString()).toBe("");
  expect(result.stderr.toString()).toContain(route);
  expect(result.stderr.toString()).toContain("Is a directory");
  expect(readFileSync(join(root, "notice"), "utf8")).toContain(route);
  expect(existsSync(join(root, "setup_failed"))).toBe(true);
});
