import { expect, test } from "bun:test";
import {
  copyFileSync,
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
const streamingGate = hostGate({ programs: ["bash", "python3", "tee", "timeout"] });
const prepareGate = hostGate({ programs: ["bash", "python3", "tee", "timeout"] });
const jqGate = hostGate({ programs: ["jq"] });
const reportScratch = temporaryDirectories("go-ci-only-report");
const python = hostTool("python3");
const bash = hostTool("bash");
const jq = hostTool("jq");
const fixtureReader = join(import.meta.dir, "daemon-go-job-fixtures.py");
const ciOnlyReport = join(import.meta.dir, "daemon-go-ci-only-report.jq");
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
from daemon_go_job_test_selection import declared_services, missing_requirements
package = sys.argv[2]
graph = fixture_reader['RuleGraph'](sys.stdin)
notices = []

def requirements(test):
    label = f'{package}:{test}'
    return missing_requirements(graph, label, declared_services(graph, label), {sys.argv[3]})

fixtures, _ = fixture_reader['fixture_labels'](graph, {package}, notices)
print(json.dumps({
    'fixtures': {key: sorted(groups) for key, groups in fixtures[package].items()},
    'notices': notices,
    'direct': requirements('legion_service_test'),
    'timed': requirements('legion_timed_service_test'),
    'future': requirements('legion_timed_service_test_v2'),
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

async function readFixtureLog(stream: ReadableStream<Uint8Array>, firstLine = false) {
  const reader = stream.getReader();
  const decoder = new TextDecoder();
  let text = "";
  try {
    for (;;) {
      const chunk = await reader.read();
      if (chunk.done) {
        if (firstLine) throw new Error(`Fixture stderr ended before a complete line: ${text}`);
        return text + decoder.decode();
      }
      text += decoder.decode(chunk.value, { stream: true });
      if (firstLine && text.includes("\n")) return text;
    }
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
      mkdirSync(evidence);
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
        expect(
          await settled(
            "the first fixture progress line on stderr",
            readFixtureLog(child.stderr, true)
          )
        ).toBe("fixture build started\n");
        child.stdin.write("release fixture\n");
        child.stdin.end();
        stdinOpen = false;
        const [status, remainingStderr] = await settled(
          "daemon_go_fixtures to exit",
          Promise.all([child.exited, readFixtureLog(child.stderr)])
        );
        expect(status).toBe(exitCode === 0 ? 0 : 3);
        expect(existsSync(join(evidence, "setup_failed"))).toBe(exitCode !== 0);
        const notice =
          exitCode === 137
            ? "The fixture builder was killed (time or memory limit). The Job did not run Go tests.\n"
            : exitCode === 1
              ? "The fixture builder exited with an error before test selection was ready. See its output above.\n"
              : "";
        expect(readFileSync(join(evidence, "notice"), "utf8")).toBe(notice);
        expect(remainingStderr).toBe(`fixture build ended\n${notice}`);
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
    mkdirSync(evidence);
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

const testedDownloaderPath = ".github/actions/setup-bazel/downloader.cfg";

interface FixtureInputs {
  plantDirectories?: string[];
  fixtureKey?: string;
  env?: Record<string, string>;
  missingDownloaderConfig?: boolean;
  testedDownloader?: "file-only" | "configured" | "custom-path";
  laterCommands?: string[];
}

async function prepareFixtures(
  root: string,
  {
    plantDirectories = [],
    fixtureKey = "LEGION_TEST_FIXTURE_CLI",
    env = {},
    laterCommands = [],
    missingDownloaderConfig = false,
    testedDownloader,
  }: FixtureInputs = {}
) {
  if (python === null || bash === null) throw new Error("fixture tool missing");
  const evidence = join(root, "fixtures");
  const downloader = join(evidence, "bazel-downloader.cfg");
  const home = join(root, "home");
  const packageDir = cli.slice(2);
  const bazel = join(root, "bazel");
  mkdirSync(evidence);
  for (const path of plantDirectories) mkdirSync(join(evidence, path));
  mkdirSync(home);
  mkdirSync(join(root, packageDir), { recursive: true });
  writeFileSync(join(root, packageDir, "BUILD.bazel"), "");
  if (testedDownloader) {
    const path = testedDownloader === "custom-path" ? "config/mirrors.cfg" : testedDownloaderPath;
    mkdirSync(join(root, dirname(path)), { recursive: true });
    writeFileSync(join(root, path), "rewrite (origin\\.example/download) mirror.example/$1\n");
    const directive =
      testedDownloader === "custom-path"
        ? `build --downloader_config "${path}" # checkout-local configuration\n`
        : `common --downloader_config=${path}\n`;
    writeFileSync(
      join(root, ".bazelrc"),
      testedDownloader === "file-only" ? `# ${directive}` : directive
    );
  }
  const config = join(root, "config.json");
  writeFileSync(config, JSON.stringify({ steps: [{ dir: ".", packages: [`./${packageDir}`] }] }));
  const goBinary = innerTest(
    "legion_go_test_binary",
    "go_test_binary",
    fixtureKey,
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
    assert not args, args
    print(f'execution_root: {execroot}')
    print(f'output_base: {base}')
else:
    sys.exit(f'unexpected Bazel invocation: {sys.argv}')
`,
    { mode: 0o755 }
  );
  let caller = join(import.meta.dir, "../../../caller");
  if (missingDownloaderConfig) {
    const repository = join(import.meta.dir, "../../..");
    const tools = join(root, "tools");
    const toolsLib = join(tools, "scripts/e2e/lib");
    const setupDir = ".github/actions/setup-bazel";
    mkdirSync(toolsLib, { recursive: true });
    mkdirSync(join(tools, setupDir), { recursive: true });
    copyFileSync(fixtureReader, join(toolsLib, "daemon-go-job-fixtures.py"));
    symlinkSync(
      join(import.meta.dir, "daemon_go_job_test_selection.py"),
      join(toolsLib, "daemon_go_job_test_selection.py")
    );
    symlinkSync(join(repository, "bazel"), join(tools, "bazel"));
    symlinkSync(join(repository, ".github/scripts"), join(tools, ".github/scripts"));
    copyFileSync(join(repository, setupDir, "home-rc.sh"), join(tools, setupDir, "home-rc.sh"));
    caller = join(tools, "caller");
  }
  const child = Bun.spawn(
    [
      bash,
      "-c",
      `source "$1"
      daemon_go_fixtures "$2" "$3" || exit $?
      shift 3
      for operation; do "$BAZEL" --batch "$operation" //:later; done`,
      caller,
      join(import.meta.dir, "daemon-go-job-run.sh"),
      evidence,
      config,
      ...laterCommands,
    ],
    {
      cwd: root,
      env: {
        ...pythonEnv,
        PATH: `${dirname(python)}:${pythonEnv.PATH}`,
        BAZEL: bazel,
        HOME: home,
        TMPDIR: root,
        ...env,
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
  const callsFile = join(root, "bazel-calls.ndjson");
  const calls = existsSync(callsFile)
    ? readFileSync(callsFile, "utf8")
        .trimEnd()
        .split("\n")
        .map((line): string[] => JSON.parse(line))
    : [];
  return {
    calls,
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

  test("passes the staged downloader configuration for an older checkout and binds the fixture", async () => {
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

  test("does not override the tested checkout's own downloader configuration", async () => {
    const root = realpathSync(scratch());
    const result = await prepareFixtures(root, { testedDownloader: "configured" });
    expect(result.status).toBe(0);
    expect(requestedDownloaderFlags(result.calls)).toEqual([["build"], ["cquery"]]);
    expect(existsSync(result.downloader)).toBe(false);
    expect(result.env).toBe(`LEGION_TEST_FIXTURE_CLI=${join(root, fixtureOutput)}\0`);
  });

  test("keeps an explicit build downloader rule that uses another path", async () => {
    const result = await prepareFixtures(realpathSync(scratch()), {
      testedDownloader: "custom-path",
    });
    expect(result.status).toBe(0);
    expect(requestedDownloaderFlags(result.calls)).toEqual([["build"], ["cquery"]]);
    expect(existsSync(result.downloader)).toBe(false);
  });

  test("uses the staged configuration when a checkout's downloader rule is commented out", async () => {
    const result = await prepareFixtures(realpathSync(scratch()), {
      testedDownloader: "file-only",
    });
    expect(result.status).toBe(0);
    const flag = `--downloader_config=${result.downloader}`;
    expect(requestedDownloaderFlags(result.calls)).toEqual([
      ["build", flag],
      ["cquery", flag],
    ]);
  });

  for (const [tree, testedDownloader] of [
    ["older checkout", undefined],
    ["checkout with its own downloader configuration", "configured"],
  ] as const) {
    test(`stops setup before Bazel when the staged downloader configuration is missing while testing ${tree}`, async () => {
      const root = realpathSync(scratch());
      const result = await prepareFixtures(root, {
        missingDownloaderConfig: true,
        testedDownloader,
      });
      expect(result.status).toBe(3);
      expect(result.setupFailed).toBe(true);
      expect(result.calls).toEqual([]);
      expect(result.env).toBe("");
      expect(result.stderr).toContain(
        join(root, "tools/.github/actions/setup-bazel/downloader.cfg")
      );
    });
  }

  test("stops setup before Bazel when the downloader writer cannot write the config file", async () => {
    const root = realpathSync(scratch());
    const result = await prepareFixtures(root, { plantDirectories: ["bazel-downloader.cfg"] });
    expect(result.status).toBe(3);
    expect(result.setupFailed).toBe(true);
    expect(result.calls).toEqual([]);
    expect(result.env).toBe("");
    expect(result.stderr).toContain(result.downloader);
  });

  test("fails setup if a route cannot be written before the fixture build", async () => {
    const root = realpathSync(scratch());
    const result = await prepareFixtures(root, { plantDirectories: ["1.routes"] });
    expect(result.status).toBe(3);
    expect(result.setupFailed).toBe(true);
    expect(result.calls.map(([command]) => command)).toEqual(["query"]);
    expect(result.stderr).toContain(join(root, "fixtures/1.routes"));
    expect(result.stderr).toContain("Is a directory");
    expect(result.env).toBe("");
  });

  test("keeps the fixture distribution reachable after Bazel selects another repository", async () => {
    const root = realpathSync(scratch());
    const result = await prepareFixtures(root, {
      fixtureKey: "LEGION_TEST_POSTGRES16",
      env: { EXTERNAL_BAZEL_FIXTURE: "1" },
      laterCommands: ["query", "build"],
    });
    expect(result.status).toBe(0);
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
});

const stepGate = hostGate({ programs: ["bash", "python3", "jq", "tee", "timeout"] });
const stepsScratch = temporaryDirectories("fixture-midrun");

const postgresFixture = "//packages/envoy/step2:postgres_fixture";
const independentFixture = "//packages/envoy/step3:independent_fixture";
type FixtureFault =
  | "build"
  | "output-base"
  | "missing-env"
  | "undeclared-data"
  | "directory-output";

async function runJobSteps({
  routeDamage,
  fixtureFault,
  failStep,
  ref,
  mergeBase = ref,
  requestedBase,
  fixtureFailure = false,
  withService = false,
  partitionDatabases = false,
  exchangeError,
  step3Fixture = false,
}: {
  routeDamage?: string;
  fixtureFault?: FixtureFault;
  failStep?: number;
  ref?: string;
  mergeBase?: string | null;
  requestedBase?: string;
  fixtureFailure?: boolean;
  withService?: boolean;
  partitionDatabases?: boolean;
  exchangeError?: "EINVAL" | "EACCES";
  step3Fixture?: boolean;
}) {
  if (bash === null || python === null || jq === null) throw new Error("fixture tool missing");
  const root = stepsScratch();
  const bin = join(root, "bin");
  const config = join(root, "config.json");
  const out = join(root, "out");
  const remote = join(root, "uploaded");
  const lib = join(root, "scripts/e2e/lib");
  mkdirSync(bin);
  mkdirSync(remote);
  mkdirSync(lib, { recursive: true });
  mkdirSync(join(root, "packages/envoy/scripts"), { recursive: true });
  writeFileSync(join(root, "packages/envoy/scripts/database-skips.sh"), "");
  if (withService) {
    writeFileSync(
      join(lib, "daemon-go-job-fixtures.py"),
      `
import json, runpy, subprocess, sys
import ctypes, errno
from pathlib import Path
if sys.argv[1] == '--service-inputs':
    assert json.loads(sys.argv[3]) == ['//bazel/clickhouse:server']
    subprocess.run(['bazel', 'service-inputs'], check=True)
else:
    program = Path(${JSON.stringify(fixtureReader)})
    sys.path.insert(0, str(program.parent))
    if sys.argv[1] == '--select':
        load_library = ctypes.CDLL
        library = load_library(None, use_errno=True)
        def exchange(old_dir, old_path, new_dir, new_path, flags):
            assert old_dir == new_dir == -100 and flags == 2
            left, right = Path(old_path.decode()), Path(new_path.decode())
            assert left.parent == right.parent
            with Path('exchange-calls').open('a') as log:
                log.write(str(left.parent) + '\\n')
            error = ${JSON.stringify(exchangeError ?? "")}
            if error:
                ctypes.set_errno(getattr(errno, error))
                return -1
            before = left.read_bytes()
            left.write_bytes(right.read_bytes())
            right.write_bytes(before)
            return 0
        library.renameat2 = exchange
        ctypes.CDLL = lambda name, **kw: library if name is None and kw.get('use_errno') else load_library(name, **kw)
    runpy.run_path(str(program), run_name='__main__')
`
    );
  } else {
    symlinkSync(fixtureReader, join(lib, "daemon-go-job-fixtures.py"));
  }
  symlinkSync(
    join(import.meta.dir, "daemon_go_job_test_selection.py"),
    join(lib, "daemon_go_job_test_selection.py")
  );
  const multipleSteps = routeDamage !== undefined || fixtureFault !== undefined || step3Fixture;
  const graph = [];
  for (const n of partitionDatabases ? [1, 2] : multipleSteps ? [1, 2, 3] : [1]) {
    const pkg = `packages/envoy/step${n}`;
    mkdirSync(join(root, pkg));
    writeFileSync(join(root, pkg, "BUILD.bazel"), "");
    const attrs = [];
    if (n === 1 && withService) {
      writeFileSync(
        join(root, pkg, "route_test.go"),
        'package step1\n\nimport "testing"\n\nfunc TestStep1(t *testing.T) {}\n'
      );
      attrs.push(
        { name: "srcs", stringListValue: [`//${pkg}:route_test.go`] },
        { name: "services", stringListValue: ["//bazel/clickhouse:server"] }
      );
    }
    if (n === 2 && fixtureFault) {
      attrs.push({
        name: "env",
        stringDictValue: [
          {
            key:
              fixtureFault === "directory-output"
                ? "DISPATCH_MIGRATION_BASE_STATE"
                : "LEGION_TEST_POSTGRES16",
            value: "$(rlocationpath :postgres_fixture)",
          },
        ],
      });
      if (fixtureFault !== "undeclared-data") {
        attrs.push({ name: "data", stringListValue: [postgresFixture] });
      }
    }
    if (n === 3 && step3Fixture) {
      attrs.push(
        { name: "data", stringListValue: [independentFixture] },
        {
          name: "env",
          stringDictValue: [
            { key: "LEGION_TEST_FIXTURE_CLI", value: "$(rlocationpath :independent_fixture)" },
          ],
        }
      );
    }
    if (n === 3 || (n === 2 && routeDamage)) {
      const testName = n === 3 ? "TestUnprovided" : "TestStep2";
      writeFileSync(
        join(root, pkg, "route_test.go"),
        `package step${n}\n\nimport "testing"\n\nfunc ${testName}(t *testing.T) {}\n`
      );
      attrs.push(
        { name: "srcs", stringListValue: [`//${pkg}:route_test.go`] },
        { name: "tags", stringListValue: ["requires-userns", "requires-docker"] },
        { name: "args", stringListValue: ["-test.run", `^${testName}$`] }
      );
    }
    graph.push(
      JSON.stringify({
        type: "RULE",
        rule: { name: `//${pkg}:step_test`, ruleClass: "go_test", attribute: attrs },
      })
    );
  }
  writeFileSync(join(root, "graph.ndjson"), `${graph.join("\n")}\n`);
  if (fixtureFault || step3Fixture) {
    mkdirSync(join(root, "bazel-bin"));
    if (fixtureFault === "build") {
      writeFileSync(join(root, "bazel-bin/postgres"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
    }
  }
  symlinkSync(join(import.meta.dir, "report-port.sh"), join(root, "report-port.sh"));
  writeFileSync(join(bin, "cc"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  writeFileSync(
    join(bin, "git"),
    `#!/bin/sh
[ "$#" = 3 ] && [ "$1" = merge-base ] && [ "$2" = ${comparisonRef} ] && [ "$3" = refs/remotes/origin/main ] || exit 64
[ -n "$TEST_MERGE_BASE" ] || exit 1
printf '%s\\n' "$TEST_MERGE_BASE"
`,
    {
      mode: 0o755,
    }
  );
  writeFileSync(
    join(bin, "bazel"),
    `#!${bash}
set -eu
if [[ $1 == envoy || $1 == service-inputs ]]; then
  printf '%s\\t%s\\t%s\\n' "$1" "\${LEGION_BASE_SHA-unset}" "\${CI_COMPARISON_KIND-unset}" >>"$TEST_ROOT/bazel-env"
  exit
fi
[[ $1 == --batch ]]
shift
case "$1" in
  query)
    printf 'fixtures\\t%s\\t%s\\n' "\${LEGION_BASE_SHA-unset}" "\${CI_COMPARISON_KIND-unset}" >>"$TEST_ROOT/bazel-env"
    if [[ -n \${FAIL_FIXTURES:-} ]]; then
      echo 'planted fixture builder failure' >&2
      exit 1
    fi
    cat graph.ndjson
    ;;
  build)
    for target; do
      case "$target" in
        '${postgresFixture}')
          if [[ \${FIXTURE_FAULT:-} == build ]]; then exit 1; fi
          if [[ \${FIXTURE_FAULT:-} == directory-output ]]; then
            mkdir bazel-bin/postgres
          else
            printf '#!/bin/sh\\nexit 0\\n' >bazel-bin/postgres
            chmod +x bazel-bin/postgres
          fi
          ;;
        '${independentFixture}')
          printf '#!/bin/sh\\nexit 0\\n' >bazel-bin/independent
          chmod +x bazel-bin/independent
          ;;
        //*) exit 64 ;;
      esac
    done
    ;;
  cquery)
    case "\${!#}" in
      *'${independentFixture}'*) printf '%s\\tbazel-bin/independent\\n' '${independentFixture}' ;;
      *'${postgresFixture}'*) printf '%s\\tbazel-bin/postgres\\n' '${postgresFixture}' ;;
      *) exit 64 ;;
    esac
    ;;
  info)
    printf 'execution_root: %s\\n' "$TEST_ROOT"
    if [[ \${FIXTURE_FAULT:-} != output-base ]]; then printf 'output_base: %s\\n' "$TEST_ROOT"; fi
    ;;
  *) exit 64 ;;
esac`,
    { mode: 0o755 }
  );
  writeFileSync(
    join(lib, "daemon-go-job-envoy.py"),
    `
import json, subprocess, sys
from pathlib import Path
subprocess.run(['bazel', 'envoy'], check=True)
print(json.dumps({'observed': Path(sys.argv[1]).name, 'tests': []}))
`
  );
  if (withService) {
    writeFileSync(
      join(lib, "daemon-go-job-event-store.py"),
      "import subprocess, sys\nsys.exit(subprocess.run(sys.argv[5:]).returncode)\n"
    );
  }
  writeFileSync(
    config,
    JSON.stringify({
      ref,
      steps: partitionDatabases
        ? [
            {
              dir: "packages/envoy",
              packages: ["./step1", "./step2"],
              tests: ["TestStep1", "TestStep2"],
              runs: [
                { packages: ["./step1"], tests: ["TestStep1"], database: "postgres" },
                { packages: ["./step2"], tests: ["TestStep2"], database: "postgres_bun" },
              ],
            },
          ]
        : (multipleSteps ? [1, 2, 3] : [1]).map((n) => ({
            dir: "packages/envoy",
            packages: [`./step${n}`],
            tests: n === 3 ? ["TestStep3", "TestUnprovided"] : [`TestStep${n}`],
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
    printf '%s\\t%s\\t%s\\n' "$n" "\${LEGION_BASE_SHA-unset}" "\${CI_COMPARISON_KIND-unset}" >>"$TEST_ROOT/go-env"
    login=\${LEGION_TEST_PG_DSN#postgres://}
    printf '%s\\t%s\\n' "$n" "\${login%%:*}" >>"$TEST_ROOT/go-databases"
    printf 'output from step %s\\n' "$n" >"$LEGION_GO_JOB_ARTIFACTS/step-$n.txt"
    if [[ $n == 1 ]]; then
      fixtures="$TEST_ROOT/scratch/fixtures"
      route="$fixtures/2.routes"
      case "\${ROUTE_DAMAGE:-}" in
        directory) mv "$route" "$route.previous"; mkdir "$route" ;;
        missing) rm "$route" ;;
        '') ;;
        *) printf '%s' "$ROUTE_DAMAGE" >"$route" ;;
      esac
      if [[ \${FIXTURE_FAULT:-} == missing-env ]]; then rm "$fixtures/2.env"; fi
    fi
    if [[ $n == 3 ]]; then
      printf '%s\\n' "\${LEGION_TEST_FIXTURE_CLI-unset}" >"$TEST_ROOT/step3-fixture"
    fi
    printf '{"Action":"run","Package":"example.test/job/step%s","Test":"TestStep%s"}\\n' "$n" "$n"
    if [[ $n == \${FAIL_STEP:-} ]]; then
      printf '{"Action":"fail","Package":"example.test/job/step%s","Test":"TestStep%s"}\\n' "$n" "$n"
      exit 1
    fi
    printf '{"Action":"pass","Package":"example.test/job/step%s","Test":"TestStep%s"}\\n' "$n" "$n"
    ;;
  *) exit 2 ;;
esac
`,
    { mode: 0o755 }
  );
  const child = Bun.spawn(
    [
      bash,
      "-c",
      `source "$1"
      daemon_go_postgres() { server='{}'; }
      psql() { :; }
      gcloud() {
        [[ $1 == storage && $2 == cp ]] || return 1
        shift 2
        if [[ $1 == --recursive ]]; then cp -R -- "$2" "$3"; else cp -- "$1" "$2"; fi
      }
      daemon_go_main "$2" "$3" "$4" "$5"`,
      join(root, "caller"),
      join(import.meta.dir, "daemon-go-job-run.sh"),
      config,
      out,
      remote,
      join(root, "scratch"),
    ],
    {
      cwd: root,
      env: {
        ...pythonEnv,
        PATH: `${bin}:${dirname(jq)}:${dirname(python)}:${pythonEnv.PATH}`,
        TEST_ROOT: root,
        JOB_NODE_NAME: "test-worker",
        TEST_MERGE_BASE: mergeBase ?? undefined,
        LEGION_BASE_SHA: requestedBase,
        ROUTE_DAMAGE: routeDamage,
        FIXTURE_FAULT: fixtureFault,
        FAIL_STEP: failStep?.toString(),
        DAEMON_GO_FIXTURE_SECONDS: "5",
        FAIL_FIXTURES: fixtureFailure ? "1" : undefined,
      },
      stdin: "ignore",
      stdout: "ignore",
      stderr: "pipe",
    }
  );
  let exitCode: number;
  let stderr: string;
  try {
    [exitCode, stderr] = await settled(
      "the Job's test steps to finish",
      Promise.all([child.exited, new Response(child.stderr).text()])
    );
  } finally {
    if (child.exitCode === null) child.kill("SIGKILL");
    await child.exited;
  }
  return { exitCode, stderr, root, out, remote };
}

jqGate.test("renders the same CI-only reasons with or without a step prefix", () => {
  const file = join(reportScratch(), "run.json");
  const run = {
    ci_only: [
      {
        step: 3,
        test: "TestUnprovided",
        package: "./step3",
        targets: [
          {
            requires: {
              services: ["//bazel/clickhouse:replicas", "//bazel/clickhouse:replicas"],
              tags: ["requires-docker", "requires-userns", "another-tag"],
            },
          },
        ],
      },
    ],
  };
  writeFileSync(file, JSON.stringify(run));
  const message =
    "CI only, not run here: TestUnprovided in ./step3. This Job lacks Docker and " +
    "an unprivileged user namespace and the Bazel service //bazel/clickhouse:replicas and the Bazel tag another-tag.\n";
  for (const [withStep, prefix] of [
    [false, ""],
    [true, "Step 3: "],
  ] as const) {
    const rendered = Bun.spawnSync([
      "jq",
      "-r",
      "--argjson",
      "with_step",
      `${withStep}`,
      "-f",
      ciOnlyReport,
      file,
    ]);
    expect(rendered.exitCode).toBe(0);
    expect(rendered.stdout.toString()).toBe(prefix + message);
  }
});

for (const [kind, mergeBase, requestedBase, expectedBase, expectedKind] of [
  ["main", comparisonRef, undefined, "unset", "none"],
  ["branch", comparisonBase, undefined, comparisonBase, "unset"],
  ["explicit base", comparisonRef, comparisonBase, comparisonBase, "unset"],
] as const) {
  stepGate.test(
    `passes the ${kind} comparison setting to Bazel but not the service's Go invocation`,
    async () => {
      const { exitCode, root } = await runJobSteps({
        ref: comparisonRef,
        mergeBase,
        requestedBase,
        withService: true,
      });
      expect(exitCode).toBe(0);
      expect(readFileSync(join(root, "bazel-env"), "utf8")).toBe(
        `fixtures\t${expectedBase}\t${expectedKind}\nservice-inputs\t${expectedBase}\t${expectedKind}\nenvoy\t${expectedBase}\t${expectedKind}\n`
      );
      expect(readFileSync(join(root, "go-env"), "utf8")).toBe("1\tunset\tunset\n");
    }
  );
}

stepGate.test(
  "routes only the Bun package to the Bun PostgreSQL login in a mixed step",
  async () => {
    const { exitCode, root } = await runJobSteps({ partitionDatabases: true });
    expect(exitCode).toBe(0);
    expect(readFileSync(join(root, "go-databases"), "utf8")).toBe("1\tpostgres\n2\tpostgres_bun\n");
  }
);

stepGate.test(
  "lists ClickHouse as CI only when exchange returns EINVAL and runs the other group",
  async () => {
    const { exitCode, root, remote } = await runJobSteps({
      withService: true,
      partitionDatabases: true,
      exchangeError: "EINVAL",
    });
    expect(exitCode).toBe(0);
    expect(readFileSync(join(root, "go-databases"), "utf8")).toBe("2\tpostgres_bun\n");
    expect(readFileSync(join(root, "exchange-calls"), "utf8")).toContain(join(root, "scratch"));
    expect(readFileSync(join(root, "bazel-env"), "utf8")).not.toContain("service-inputs");
    expect(readFileSync(join(remote, "verdict.tsv"), "utf8")).toBe(
      "1\tTestStep1\tNOT_RUN\t./step1\n1\tTestStep2\tPASS\t./step2\n"
    );
    const report = Bun.spawnSync([
      "jq",
      "-r",
      "--argjson",
      "with_step",
      "false",
      "-f",
      ciOnlyReport,
      join(remote, "run.json"),
    ]);
    expect(report.exitCode).toBe(0);
    expect(report.stdout.toString()).toBe(
      "CI only, not run here: TestStep1 in ./step1. This worker's sandbox lacks renameat2 RENAME_EXCHANGE (node: test-worker).\n"
    );
  }
);

stepGate.test("reports a renameat2 permission error as a setup failure, not CI only", async () => {
  const { exitCode, root, remote } = await runJobSteps({
    withService: true,
    exchangeError: "EACCES",
  });
  expect(exitCode).toBe(3);
  expect(existsSync(join(root, "go-env"))).toBe(false);
  expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
  const report = readFileSync(join(remote, "artifacts/step-1.setup_failed"), "utf8");
  expect(report).toContain("renameat2 RENAME_EXCHANGE: Permission denied");
});

stepGate.test(
  "uses no comparison base and reports why even if fixture preparation fails",
  async () => {
    const complete = await runJobSteps({ ref: comparisonRef, mergeBase: null });
    expect(complete.exitCode).toBe(0);
    expect(complete.stderr).toContain("Bazel uses no comparison base");
    expect(readFileSync(join(complete.root, "bazel-env"), "utf8")).toBe(
      "fixtures\tunset\tnone\nenvoy\tunset\tnone\n"
    );
    expect(readFileSync(join(complete.root, "go-env"), "utf8")).toBe("1\tunset\tunset\n");

    const stopped = await runJobSteps({
      ref: comparisonRef,
      mergeBase: null,
      fixtureFailure: true,
    });
    expect(stopped.exitCode).toBe(3);
    expect(stopped.stderr).toMatch(
      /Bazel uses no comparison base[\s\S]+planted fixture builder failure/
    );
    expect(existsSync(join(stopped.root, "go-env"))).toBe(false);
  }
);

stepGate.test(
  "publishes completed steps' evidence without a verdict after losing a route",
  async () => {
    const { exitCode, stderr, root, out, remote } = await runJobSteps({
      routeDamage: "directory",
      ref: comparisonRef,
      mergeBase: null,
    });
    expect(exitCode).toBe(3);
    expect(readFileSync(join(root, "go-env"), "utf8")).toBe("1\tunset\tunset\n3\tunset\tunset\n");
    expect(existsSync(join(remote, "run.json"))).toBe(true);
    const run = JSON.parse(readFileSync(join(remote, "run.json"), "utf8"));
    expect(run.steps).toMatchObject([
      { tests: ["TestStep1"] },
      { setup_failed: true, tests: ["TestStep2"] },
      { tests: ["TestStep3", "TestUnprovided"] },
    ]);
    expect(run.step_exit_codes).toEqual([0, null, 0]);
    expect(
      run.database_skip_checks.map((check: { observed: string } | null) => check?.observed ?? null)
    ).toEqual(["step-1.log", null, "step-3.log"]);
    expect(run.ci_only).toMatchObject([
      {
        test: "TestUnprovided",
        step: 3,
        package: "./step3",
        targets: [{ label: "//packages/envoy/step3:step_test" }],
      },
    ]);
    expect(run.fixture_notice).toContain("Bazel uses no comparison base");
    const summary = stderr;
    expect(summary).toContain(
      "The Job has no test verdict. Steps stopped by a setup error: step 2."
    );
    expect(summary).toContain(run.fixture_notice);
    expect(summary).toContain("Step 1: TestStep1 PASS in ./step1");
    expect(summary).toContain("Step 3: TestStep3 PASS in ./step3");
    expect(summary).toMatch(
      /Step 3: CI only, not run here: TestUnprovided in \.\/step3\.[^\n]*Docker[^\n]*unprivileged user namespace/
    );
    expect(summary).not.toMatch(/TestUnprovided NOT_RUN/);
    expect(summary).not.toContain("TestStep2");
    expect(readFileSync(join(remote, "step-1.log"), "utf8")).toContain('"Action":"pass"');
    expect(readFileSync(join(remote, "step-3.log"), "utf8")).toContain('"Action":"pass"');
    for (const n of [1, 3]) {
      expect(readFileSync(join(remote, `artifacts/step-${n}.txt`), "utf8")).toBe(
        `output from step ${n}\n`
      );
    }
    const failure = readFileSync(join(remote, "artifacts/step-2.setup_failed"), "utf8");
    expect(failure).toContain(join(root, "scratch/fixtures/2.routes"));
    expect(failure).toContain("Is a directory");
    expect(existsSync(join(out, "step-2.verdict"))).toBe(false);
    expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
  }
);

for (const [name, routeDamage, failure] of [
  ["missing", "missing", "No such file or directory"],
  ["malformed", "{", "Expecting property name"],
  ["missing-package", "{}", "./step2"],
  ["empty-rules", '{"./step2":[]}', "./step2"],
  ["extra-package", '{"./step2":null,"./unexpected":null}', "./unexpected"],
] as const) {
  stepGate.test(`stops only the step with a ${name} route`, async () => {
    const { exitCode, root, remote } = await runJobSteps({ routeDamage });
    expect(exitCode).toBe(3);
    expect(readFileSync(join(root, "go-env"), "utf8")).toBe("1\tunset\tunset\n3\tunset\tunset\n");
    expect(JSON.parse(readFileSync(join(remote, "run.json"), "utf8")).step_exit_codes).toEqual([
      0,
      null,
      0,
    ]);
    expect(readFileSync(join(remote, "artifacts/step-2.setup_failed"), "utf8")).toContain(failure);
    expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
  });
}

for (const [fixtureFault, reason, failStep] of [
  ["build", "Bazel build", undefined],
  ["output-base", "execution root and output base", undefined],
  ["missing-env", "2.env", 3],
  ["undeclared-data", "does not include it in data", undefined],
  [
    "directory-output",
    "Bazel did not produce the required files for DISPATCH_MIGRATION_BASE_STATE",
    undefined,
  ],
] as const) {
  stepGate.test(`stops only the dependent step on a ${fixtureFault} fixture error`, async () => {
    const { exitCode, stderr, root, out, remote } = await runJobSteps({ fixtureFault, failStep });
    expect(exitCode).toBe(3);
    expect(readFileSync(join(root, "go-env"), "utf8")).toBe("1\tunset\tunset\n3\tunset\tunset\n");
    const run = JSON.parse(readFileSync(join(remote, "run.json"), "utf8"));
    expect(run.steps[1]).toMatchObject({ setup_failed: true, tests: ["TestStep2"] });
    expect(run.step_exit_codes).toEqual([0, null, failStep === 3 ? 1 : 0]);
    const failure = readFileSync(join(remote, "artifacts/step-2.setup_failed"), "utf8");
    expect(failure).toContain(postgresFixture);
    expect(failure).toContain(reason);
    expect(stderr).toContain(failure.trim());
    expect(stderr).toContain("Step 1: TestStep1 PASS in ./step1");
    expect(stderr).toContain(`Step 3: TestStep3 ${failStep === 3 ? "FAIL" : "PASS"} in ./step3`);
    expect(existsSync(join(out, "step-2.verdict"))).toBe(false);
    expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
  });
}

stepGate.test("keeps a separately built fixture available when another batch fails", async () => {
  const { exitCode, root, remote } = await runJobSteps({
    fixtureFault: "build",
    step3Fixture: true,
  });
  expect(exitCode).toBe(3);
  const run = JSON.parse(readFileSync(join(remote, "run.json"), "utf8"));
  expect(run.steps[1]).toMatchObject({ setup_failed: true, tests: ["TestStep2"] });
  expect(run.step_exit_codes).toEqual([0, null, 0]);
  expect(readFileSync(join(root, "step3-fixture"), "utf8")).toBe(
    `${join(root, "bazel-bin/independent")}\n`
  );
  expect(readFileSync(join(remote, "step-3.log"), "utf8")).toContain('"Action":"pass"');
  expect(readFileSync(join(remote, "artifacts/step-2.setup_failed"), "utf8")).toContain(
    postgresFixture
  );
  expect(existsSync(join(remote, "verdict.tsv"))).toBe(false);
});
