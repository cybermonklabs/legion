import { expect, test } from "bun:test";
import {
  existsSync,
  mkdirSync,
  readFileSync,
  realpathSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { dirname, join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";

const graphGate = hostGate({ programs: ["python3"] });
const streamingGate = hostGate({ programs: ["bash", "python3", "tee", "timeout", "jq"] });
const prepareGate = hostGate({ programs: ["bash", "python3", "tee", "timeout", "jq"] });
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
  for (const exitCode of [0, 1, 137]) {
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
          exitCode === 0 ? 0 : 3
        );
        expect(existsSync(join(evidence, "setup_failed"))).toBe(exitCode !== 0);
        const notice =
          exitCode === 137
            ? "The fixture builder was killed (time or memory limit). The Job did not run Go tests.\n"
            : exitCode === 1
              ? "The Job could not prepare fixtures or read test selection. See the fixture output above.\n"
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

  test("interrupts both the stalled fixture builder and its child", async () => {
    if (bash === null) throw new Error("bash is not on this host");
    const root = scratch();
    const fixture = join(root, "scripts/e2e/lib/daemon-go-job-fixtures.py");
    const evidence = join(root, "evidence");
    mkdirSync(dirname(fixture), { recursive: true });
    const catchInterrupt = `
import signal
def interrupted(_signum, _frame):
    signal.signal(signal.SIGINT, signal.SIG_IGN)
    with open(marker, 'w') as output:
        output.write('SIGINT\\n')
    if is_child:
        raise SystemExit(130)
signal.signal(signal.SIGINT, interrupted)
`;
    writeFileSync(
      fixture,
      `marker, is_child = 'builder.interrupted', False${catchInterrupt}
import subprocess, sys
sys.exit(subprocess.run([sys.executable, 'bazel.py']).returncode)
`
    );
    writeFileSync(
      join(root, "bazel.py"),
      `marker, is_child = 'bazel.interrupted', True${catchInterrupt}
import sys
sys.stdin.read(1)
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
      {
        cwd: root,
        env: { ...process.env, DAEMON_GO_FIXTURE_SECONDS: "2" },
        stdin: "pipe",
        stdout: "ignore",
        stderr: "pipe",
      }
    );
    try {
      const [status, stderr] = await settled(
        "fixture timeout to interrupt the builder and child",
        Promise.all([child.exited, new Response(child.stderr).text()])
      );
      expect(status).toBe(3);
      expect(readFileSync(join(root, "builder.interrupted"), "utf8")).toBe("SIGINT\n");
      expect(readFileSync(join(root, "bazel.interrupted"), "utf8")).toBe("SIGINT\n");
      expect(existsSync(join(evidence, "setup_failed"))).toBe(true);
      const notice = readFileSync(join(evidence, "notice"), "utf8");
      expect(notice).toContain("2-second limit");
      expect(stderr).toContain(notice.trim());
    } finally {
      child.stdin.end();
      if (child.exitCode === null) child.kill("SIGKILL");
      await child.exited;
    }
  });
});

const comparisonRef = "a".repeat(40);
const comparisonBase = "b".repeat(40);

async function prepareFixtures(
  root: string,
  scenario?: "writer" | "route" | "build" | "external" | "branch" | "main"
) {
  if (python === null || bash === null) throw new Error("fixture tool missing");
  const evidence = join(root, "fixtures");
  const downloader = join(evidence, "bazel-downloader.cfg");
  const home = join(root, "home");
  const packageDir = cli.slice(2);
  const bazel = join(root, "bazel");
  mkdirSync(evidence);
  if (scenario === "writer") mkdirSync(downloader);
  if (scenario === "route") mkdirSync(join(evidence, "1.routes"));
  mkdirSync(home);
  mkdirSync(join(root, packageDir), { recursive: true });
  writeFileSync(join(root, packageDir, "BUILD.bazel"), "");
  const config = join(root, "config.json");
  const compare = scenario === "branch" || scenario === "main";
  writeFileSync(
    config,
    JSON.stringify({
      ref: compare ? comparisonRef : undefined,
      steps: [{ dir: ".", packages: [`./${packageDir}`] }],
    })
  );
  if (compare) {
    writeFileSync(
      join(root, "git"),
      `#!${bash}
set -euo pipefail
[[ "$*" == 'merge-base ${comparisonRef} refs/remotes/origin/main' ]]
printf '%s\\n' "$FIXTURE_MERGE_BASE"`,
      { mode: 0o755 }
    );
  }
  const goBinary = innerTest(
    "legion_go_test_binary",
    "go_test_binary",
    scenario === "external"
      ? "LEGION_TEST_POSTGRES16"
      : compare
        ? "DISPATCH_MIGRATION_BASE_STATE"
        : "LEGION_TEST_FIXTURE_CLI",
    "legion_cli_fixture"
  );
  writeFileSync(join(root, "graph.ndjson"), `${goBinary}\n`);
  writeFileSync(
    bazel,
    `#!${python}
import json, os, sys
from pathlib import Path

args = sys.argv[1:]
assert args[0] == '--batch', args
args = args[1:]
command, *args = args
with Path('bazel-calls.ndjson').open('a') as calls:
    calls.write(json.dumps([command, *args]) + '\\n')
with Path('bazel-env.ndjson').open('a') as readings:
    readings.write(json.dumps([command, os.getenv('LEGION_BASE_SHA'), os.getenv('CI_COMPARISON_KIND')]) + '\\n')
label = ${JSON.stringify(fixtureTarget)}
external = 'EXTERNAL_BAZEL_FIXTURE' in os.environ
base = Path.cwd() / 'bazel-store' if external else Path.cwd()
execroot = base / 'execroot/main' if external else base
output = Path('external/fixture_db/bin/postgres') if external else Path(${JSON.stringify(fixtureOutput)})
if args == ['//:later']:
    if command == 'query':
        print('//:later')
    elif command == 'build':
        (execroot / 'external/fixture_db').unlink()
    else:
        sys.exit(f'unexpected Bazel operation on //:later: {command}')
    sys.exit(0)
if command == 'query':
    assert '--output=streamed_jsonproto' in args, args
    query = Path(next(arg.split('=', 1)[1] for arg in args if arg.startswith('--query_file=')))
    assert query.read_text().strip() == 'set("${cli}:*")'
    print(Path('graph.ndjson').read_text(), end='')
elif command == 'build':
    assert label in args, args
    if 'FAIL_BAZEL_BUILD' in os.environ:
        sys.exit(1)
    if external:
        repo = base / 'external/fixture_db'
        (repo / 'bin').mkdir(parents=True)
        (repo / 'bin/initdb').write_text('initdb beside postgres\\n')
        (execroot / 'external').mkdir(parents=True)
        (execroot / 'external/fixture_db').symlink_to(repo)
    else:
        (execroot / output).parent.mkdir()
    (execroot / output).write_text('#!/bin/sh\\nexit 0\\n')
    (execroot / output).chmod(0o755)
elif command == 'cquery':
    assert '--output=starlark' in args, args
    assert args[-1] == 'set(' + json.dumps(label) + ')', args
    print(f'{label}\\t{output}')
elif command == 'info':
    if args == ['execution_root']:
        print(execroot)
    elif args == []:
        print(f'execution_root: {execroot}\\noutput_base: {base}')
    else:
        sys.exit(f'unexpected Bazel info arguments: {args}')
else:
    sys.exit(f'unexpected Bazel invocation: {sys.argv}')
`,
    { mode: 0o755 }
  );
  const child = Bun.spawn(
    [
      bash,
      "-c",
      `source "$1"
      daemon_go_fixtures "$2" "$3" || exit $?
      if [[ -n \${FIXTURE_MERGE_BASE:-} ]]; then "$BAZEL" --batch query //:later; fi`,
      join(import.meta.dir, "../../../caller"),
      join(import.meta.dir, "daemon-go-job-run.sh"),
      evidence,
      config,
    ],
    {
      cwd: root,
      env: {
        ...pythonEnv,
        PATH: `${root}:${dirname(python)}:${pythonEnv.PATH}`,
        BAZEL: bazel,
        HOME: home,
        TMPDIR: root,
        FAIL_BAZEL_BUILD: scenario === "build" ? "1" : undefined,
        EXTERNAL_BAZEL_FIXTURE: scenario === "external" ? "1" : undefined,
        FIXTURE_MERGE_BASE:
          scenario === "branch" ? comparisonBase : scenario === "main" ? comparisonRef : undefined,
      },
      stdin: "ignore",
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
  } finally {
    if (child.exitCode === null) child.kill("SIGKILL");
    await child.exited;
  }
  const calls = readFileSync(join(root, "bazel-calls.ndjson"), "utf8")
    .trimEnd()
    .split("\n")
    .map((line): string[] => JSON.parse(line));
  return {
    calls,
    comparisons: readFileSync(join(root, "bazel-env.ndjson"), "utf8")
      .trimEnd()
      .split("\n")
      .map((line): [string, string | null, string | null] => JSON.parse(line)),
    downloader,
    home,
    env: existsSync(join(evidence, "1.env")) ? readFileSync(join(evidence, "1.env"), "utf8") : "",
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

prepareGate.describe("Bazel preparation through daemon_go_fixtures", () => {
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
    expect(result.status).toBe(0);
    expect(result.calls.map(([command]) => command)).toEqual(["query", "build", "cquery", "info"]);
  });

  test("reports a downloader writer failure and still binds the fixture", async () => {
    const root = realpathSync(scratch());
    const result = await prepareFixtures(root, "writer");
    expect(result.status).toBe(0);
    expect(requestedDownloaderFlags(result.calls)).toEqual([["build"], ["cquery"]]);
    expect(result.env).toBe(`LEGION_TEST_FIXTURE_CLI=${join(root, fixtureOutput)}\0`);
    expect(result.notice).toBe(
      "The Job could not write the Bazel downloader configuration. It builds fixtures without it.\n"
    );
  });

  test("continues after a fixture build fails and reports the missing input", async () => {
    const result = await prepareFixtures(realpathSync(scratch()), "build");
    expect(result.status).toBe(0);
    expect(result.setupFailed).toBe(false);
    expect(result.env).toBe("");
    expect(result.notice).toContain(
      "Bazel did not produce the required files for LEGION_TEST_FIXTURE_CLI"
    );
  });

  test("fails setup if a route cannot be written before the fixture build", async () => {
    const root = realpathSync(scratch());
    const result = await prepareFixtures(root, "route");
    expect(result.status).toBe(3);
    expect(result.setupFailed).toBe(true);
    expect(result.calls.map(([command]) => command)).toEqual(["query"]);
    expect(result.stderr).toContain(join(root, "fixtures/1.routes"));
    expect(result.stderr).toContain("Is a directory");
    expect(result.env).toBe("");
  });

  test("keeps the fixture distribution reachable after Bazel selects another repository", async () => {
    const root = realpathSync(scratch());
    const result = await prepareFixtures(root, "external");
    expect(result.status).toBe(0);
    const bazel = join(root, "bazel");
    for (const operation of ["query", "build"]) {
      const later = Bun.spawnSync([bazel, "--batch", operation, "//:later"], {
        cwd: root,
        env: { ...pythonEnv, EXTERNAL_BAZEL_FIXTURE: "1" },
      });
      if (later.exitCode !== 0) throw new Error(later.stderr.toString());
    }
    expect(existsSync(join(root, "bazel-store/execroot/main/external/fixture_db"))).toBe(false);
    const env = Object.fromEntries(
      result.env
        .split("\0")
        .filter(Boolean)
        .map((entry) => entry.split("=", 2))
    );
    const postgres = join(env.RUNFILES_DIR, env.LEGION_TEST_POSTGRES16);
    expect(readFileSync(postgres, "utf8")).toBe("#!/bin/sh\nexit 0\n");
    expect(readFileSync(join(dirname(postgres), "initdb"), "utf8")).toBe(
      "initdb beside postgres\n"
    );
  });

  for (const scenario of ["branch", "main"] as const) {
    test(`uses the same comparison base for fixture and later Bazel commands on ${scenario}`, async () => {
      const result = await prepareFixtures(realpathSync(scratch()), scenario);
      expect(result.status).toBe(0);
      expect(result.calls.at(-1)).toEqual(["query", "//:later"]);
      const base = scenario === "branch" ? comparisonBase : null;
      const kind = scenario === "main" ? "none" : null;
      expect(result.comparisons).toEqual([
        ["query", base, kind],
        ["build", base, kind],
        ["cquery", base, kind],
        ["info", base, kind],
        ["query", base, kind],
      ]);
    });
  }
});

const stepGate = hostGate({ programs: ["bash", "python3", "jq", "cc"] });
const stepsScratch = temporaryDirectories("fixture-midrun");

stepGate.test("continues the other steps but publishes no verdict after losing a route", () => {
  if (bash === null) throw new Error("bash is not on this host");
  const root = stepsScratch();
  const bin = join(root, "bin");
  const config = join(root, "config.json");
  const out = join(root, "out");
  const remote = join(root, "uploaded");
  mkdirSync(bin);
  mkdirSync(remote);
  symlinkSync(join(import.meta.dir, "../.."), join(root, "scripts"), "dir");
  symlinkSync(join(import.meta.dir, "report-port.sh"), join(root, "report-port.sh"));
  writeFileSync(
    config,
    JSON.stringify({
      steps: [1, 2, 3].map((n) => ({
        dir: ".",
        packages: [`./step${n}`],
        tests: [`TestStep${n}`],
      })),
      nats: false,
      timeout: "30s",
    })
  );
  writeFileSync(
    join(bin, "go"),
    `#!${bash}
set -euo pipefail
case "$3" in
  mod) printf '%s\\n' '{"Module":{"Path":"example.test/job"}}' ;;
  test)
    package=\${!#}
    n=\${package#./step}
    printf '%s\\n' "$n" >>"$TEST_ROOT/go-tests"
    if [[ $n == 1 ]]; then
      route="$TEST_ROOT/scratch/fixtures/2.routes"
      mv "$route" "$route.previous"
      mkdir "$route"
    fi
    printf '{"Action":"run","Package":"example.test/job/step%s","Test":"TestStep%s"}\\n' "$n" "$n"
    printf '{"Action":"pass","Package":"example.test/job/step%s","Test":"TestStep%s"}\\n' "$n" "$n"
    ;;
  *) exit 2 ;;
esac
`,
    { mode: 0o755 }
  );
  const result = Bun.spawnSync(
    [
      bash,
      "-c",
      `source "$1"
      daemon_go_postgres() { server='{}'; }
      daemon_go_fixtures() {
        local n
        mkdir -p "$1"
        for n in 1 2 3; do printf '{"./step%s":[]}\\n' "$n" >"$1/$n.routes"; done
      }
      gcloud() {
        [[ $1 == storage && $2 == cp ]] || return 1
        cp -- "$3" "$4"
      }
      daemon_go_main "$2" "$3" "$4" "$5"`,
      join(root, "caller"),
      join(import.meta.dir, "daemon-go-job-run.sh"),
      config,
      out,
      remote,
      join(root, "scratch"),
    ],
    { cwd: root, env: { ...pythonEnv, PATH: `${bin}:${pythonEnv.PATH}`, TEST_ROOT: root } }
  );
  expect(result.exitCode).toBe(3);
  if (!existsSync(join(root, "go-tests"))) throw new Error(result.stderr.toString());
  expect(readFileSync(join(root, "go-tests"), "utf8")).toBe("1\n3\n");
  const summary = result.stderr.toString();
  expect(summary).toContain("The Job has no test verdict. Steps with a setup error: 2.");
  expect(summary).toContain("Step 1: TestStep1 PASS in ./step1");
  expect(summary).toContain("Step 3: TestStep3 PASS in ./step3");
  expect(summary).not.toContain("TestStep2");
  expect(readFileSync(join(remote, "step-1.log"), "utf8")).toContain('"Action":"pass"');
  expect(readFileSync(join(remote, "step-3.log"), "utf8")).toContain('"Action":"pass"');
  const failure = readFileSync(join(remote, "step-2.setup_failed"), "utf8");
  expect(failure).toContain(join(root, "scratch/fixtures/2.routes"));
  expect(failure).toContain("Is a directory");
  expect(existsSync(join(out, "step-2.verdict"))).toBe(false);
  expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
});
