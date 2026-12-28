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
import { hostGate } from "@legion/test-fixtures/host-gate";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";

const graphGate = hostGate({ programs: ["python3"] });
const streamingGate = hostGate({ programs: ["bash", "mkfifo", "python3", "tee", "timeout"] });
const prepareGate = hostGate({ programs: ["bash", "python3", "tee"] });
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
fixtures, errors = fixture_reader['fixture_labels'](graph, {package}, [])
print(json.dumps({
    'fixtures': {key: sorted(groups) for key, groups in fixtures[package].items()},
    'errors': errors[package],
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
  test("reads fixture declarations on both Go rule kinds", () => {
    const result = readGraph();
    expect(result.fixtures).toEqual({
      LEGION_TEST_FIXTURE_CLI: [[fixtureTarget]],
      LEGION_TEST_FIXTURE_GIT_HOST: [[`${cli}:git_host_fixture`]],
    });
    expect(result.errors).toEqual([]);
  });
});

graphGate.test("tokenizes root rc lines like Bazel 8.9", () => {
  if (python === null) throw new Error("python tool missing");
  const cases = [
    [
      'common "--downloader_config=two words#cfg" # ignored',
      ["common", "--downloader_config=two words#cfg"],
    ],
    [
      "build --define=x\\#y '--downloader_config=local.cfg'",
      ["build", "--define=x#y", "--downloader_config=local.cfg"],
    ],
    ['common "" --downloader_config=local.cfg\\', ["common", "--downloader_config=local.cfg"]],
    ['common "--downloader_config=local.cfg', ["common", "--downloader_config=local.cfg"]],
    ["# common --downloader_config=local.cfg", []],
  ] as const;
  const result = Bun.spawnSync(
    [
      python,
      "-c",
      `${loadFixtureReader}
import json
tokens = fixture_reader["bazel_rc_tokens"]
print(json.dumps([list(tokens(line)) for line in json.load(sys.stdin)]))`,
      fixtureReader,
    ],
    { stdin: Buffer.from(JSON.stringify(cases.map(([line]) => line))), env: pythonEnv }
  );
  expect(result.stderr.toString()).toBe("");
  expect(result.exitCode).toBe(0);
  expect(JSON.parse(result.stdout.toString())).toEqual(cases.map(([, tokens]) => tokens));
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
      mkdirSync(evidence);
      const release = join(root, "release");
      expect(Bun.spawnSync(["mkfifo", release]).exitCode).toBe(0);
      writeFileSync(
        fixture,
        `
from pathlib import Path
import sys
print('fixture build started', file=sys.stderr, flush=True)
assert Path(${JSON.stringify(release)}).read_text().strip() == 'release fixture'
print('fixture build ended', file=sys.stderr, flush=True)
(Path(sys.argv[1]) / 'notice').write_text('')
sys.exit(${exitCode})
`
      );
      const child = Bun.spawn(
        [
          bash,
          "-c",
          'source "$1"; daemon_go_fixtures "$2" /dev/null ""',
          join(root, "caller"),
          join(import.meta.dir, "daemon-go-job-run.sh"),
          evidence,
        ],
        { stdin: "ignore", stdout: "ignore", stderr: "pipe" }
      );
      try {
        expect(await firstLine(child.stderr)).toBe("fixture build started\n");
        const writer = Bun.spawn([
          "timeout",
          "5s",
          bash,
          "-c",
          'printf "%s\\n" "release fixture" >"$1"',
          "_",
          release,
        ]);
        expect(await settled("releasing the fixture builder", writer.exited)).toBe(0);
        expect(await settled("daemon_go_fixtures to exit", child.exited)).toBe(
          exitCode === 0 ? 0 : 3
        );
        expect(existsSync(join(evidence, "setup_failed"))).toBe(exitCode !== 0);
        const notice =
          exitCode === 0
            ? ""
            : "The fixture builder exited with an error before test selection was ready. See its output above.\n";
        expect(readFileSync(join(evidence, "notice"), "utf8")).toBe(notice);
        expect(readFileSync(join(evidence, "stderr"), "utf8")).toBe(
          `fixture build started\nfixture build ended\n${notice}`
        );
      } finally {
        if (child.exitCode === null) child.kill("SIGKILL");
        await child.exited;
        await child.stderr.cancel();
      }
    });
  }
});

const stagedDownloader = join(
  dirname(realpathSync(fixtureReader)),
  "../../../.github/actions/setup-bazel/downloader.cfg"
);

interface FixtureInputs {
  plantDirectories?: string[];
  fixtureKey?: string;
  env?: Record<string, string>;
  missingDownloaderConfig?: boolean;
  race?: boolean;
  bazelrc?: string | Uint8Array;
  laterCommands?: string[];
  otherEnv?: Record<string, string>;
  extraRules?: string[];
}

async function prepareFixtures(
  root: string,
  {
    plantDirectories = [],
    fixtureKey = "LEGION_TEST_FIXTURE_CLI",
    env = {},
    laterCommands = [],
    missingDownloaderConfig = false,
    race,
    bazelrc,
    otherEnv = {},
    extraRules = [],
  }: FixtureInputs = {}
) {
  if (python === null || bash === null) throw new Error("fixture tool missing");
  const evidence = join(root, "fixtures");
  const packageDir = cli.slice(2);
  const bazel = join(root, "bazel-stub");
  mkdirSync(evidence);
  for (const path of plantDirectories) mkdirSync(join(evidence, path));
  mkdirSync(join(root, packageDir), { recursive: true });
  writeFileSync(join(root, packageDir, "BUILD.bazel"), "");
  if (bazelrc !== undefined) writeFileSync(join(root, ".bazelrc"), bazelrc);
  const config = join(root, "config.json");
  writeFileSync(
    config,
    JSON.stringify({
      race,
      steps: [
        {
          dir: ".",
          packages: [`./${packageDir}`],
          tests: ["TestFixture"],
          product: "daemon",
          package_metadata: {
            [`./${packageDir}`]: { dir: packageDir, import_path: `example.test/job/${packageDir}` },
          },
        },
      ],
    })
  );
  writeFileSync(
    join(root, packageDir, "fixture_test.go"),
    'package fixture\nimport "testing"\nfunc TestFixture(t *testing.T) {}\n'
  );
  const goBinary = rule("legion_go_test_binary", "go_test_binary", [
    { name: "tags", stringListValue: ["ci-inner"] },
    { name: "srcs", stringListValue: [`${cli}:fixture_test.go`] },
    { name: "data", stringListValue: [fixtureTarget] },
    {
      name: "env",
      stringDictValue: [
        { key: fixtureKey, value: "$(rlocationpath :legion_cli_fixture)" },
        ...Object.entries(otherEnv).map(([key, value]) => ({ key, value })),
      ],
    },
  ]);
  const rules = [
    goBinary,
    rule("legion_test", "sh_test", [
      { name: "data", stringListValue: [`${cli}:legion_go_test_binary`] },
      { name: "args", stringListValue: ["$(rootpath :legion_go_test_binary)"] },
    ]),
    ...extraRules,
  ];
  writeFileSync(join(root, "graph.ndjson"), `${rules.join("\n")}\n`);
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
        (execroot / 'external/fixture_db').unlink(missing_ok=True)
    else:
        sys.exit(f'unexpected Bazel operation on //:later: {command}')
    sys.exit(0)
if command == 'query':
    assert '--output=streamed_jsonproto' in args, args
    query = Path(next(arg.split('=', 1)[1] for arg in args if arg.startswith('--query_file=')))
    assert query.read_text().strip() == 'set("${cli}:*")'
    if 'PLANT_FIXTURE_QUERY_FAILURE' in os.environ:
        print('query context', file=sys.stderr)
        print('ERROR: planted fixture query failure', file=sys.stderr)
        sys.exit(42)
    print(Path('graph.ndjson').read_text(), end='')
elif command == 'build':
    assert label in args, args
    Path('bazel-build-snapshots').write_text(os.environ.get('LEGION_BASE_SNAPSHOTS', 'unset'))
    if external:
        repo = base / 'external/fixture_db'
        (repo / 'bin').mkdir(parents=True, exist_ok=True)
        (repo / 'bin/initdb').write_text('initdb beside postgres\\n')
        (execroot / 'external').mkdir(parents=True, exist_ok=True)
        if not (execroot / 'external/fixture_db').exists():
            (execroot / 'external/fixture_db').symlink_to(repo)
    else:
        (execroot / output).parent.mkdir(exist_ok=True)
    (execroot / output).write_text('#!/bin/sh\\nexit 0\\n')
    (execroot / output).chmod(0o755)
elif command == 'cquery':
    assert '--output=starlark' in args, args
    assert args[-1] == 'set(' + json.dumps(label) + ')', args
    print(f'{label}\\t{output}')
elif command == 'info':
    assert len(args) <= 1, args
    places = {'execution_root': execroot, 'output_base': base}
    for key in ([args[0]] if args else places):
        print(places[key] if args else f'{key}: {places[key]}')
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
    mkdirSync(toolsLib, { recursive: true });
    copyFileSync(fixtureReader, join(toolsLib, "daemon-go-job-fixtures.py"));
    symlinkSync(
      join(import.meta.dir, "daemon_go_job_test_selection.py"),
      join(toolsLib, "daemon_go_job_test_selection.py")
    );
    symlinkSync(join(repository, "bazel"), join(tools, "bazel"));
    caller = join(tools, "caller");
  }
  const child = Bun.spawn(
    [
      bash,
      "-c",
      `source "$1"
      daemon_go_fixtures "$2" "$3" "" || exit $?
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
    env: existsSync(join(evidence, "1.env")) ? readFileSync(join(evidence, "1.env"), "utf8") : "",
    setupFailed: existsSync(join(evidence, "setup_failed")),
    status,
    stderr,
    notice: readFileSync(join(evidence, "notice"), "utf8"),
  };
}

function requestedDownloaderFlags(calls: string[][]) {
  return calls.map(([command, ...args]) => [
    command,
    ...args.filter((arg) => arg.startsWith("--downloader_config")),
  ]);
}

prepareGate.describe("Bazel preparation through daemon_go_fixtures", () => {
  const scratch = temporaryDirectories("fixture-prepare");

  test("passes the absolute archived downloader configuration only to build and cquery", async () => {
    const root = realpathSync(scratch());
    const result = await prepareFixtures(root);
    const flag = `--downloader_config=${stagedDownloader}`;
    expect(requestedDownloaderFlags(result.calls)).toEqual([
      ["query"],
      ["info"],
      ["build", flag],
      ["build", flag],
      ["cquery", flag],
      ["info"],
    ]);
    expect(result.env).toBe(`LEGION_TEST_FIXTURE_CLI=${join(root, fixtureOutput)}\0`);
    expect(result.notice).toBe("");
    expect(result.status).toBe(0);
  });

  test("gives each Go link its own Zig cache in the fixture build and its cquery", async () => {
    const result = await prepareFixtures(realpathSync(scratch()));
    expect(result.status).toBe(0);
    const zig = [
      "--repo_env=HERMETIC_CC_TOOLCHAIN_CACHE_PREFIX=.zig-cache",
      "--strategy=GoLink=processwrapper-sandbox",
    ];
    expect(
      result.calls.map(([command, ...args]) => [
        command,
        ...args.filter((arg) => zig.includes(arg)),
      ])
    ).toEqual([
      ["query"],
      ["info"],
      ["build", ...zig],
      ["build", ...zig],
      ["cquery", ...zig],
      ["info"],
    ]);
  });

  test("passes race configuration to both fixture builds and the configured query", async () => {
    const root = realpathSync(scratch());
    const result = await prepareFixtures(root, { race: true });
    expect(result.status).toBe(0);
    expect(
      result.calls.filter(([, ...args]) => args.includes("--config=race")).map(([cmd]) => cmd)
    ).toEqual(["build", "build", "cquery"]);
    expect(result.env).toBe(`LEGION_TEST_FIXTURE_CLI=${join(root, fixtureOutput)}\0`);
  });

  test("keeps query failure context without a Python traceback", async () => {
    const result = await prepareFixtures(realpathSync(scratch()), {
      env: { PLANT_FIXTURE_QUERY_FAILURE: "1" },
    });
    expect(result.status).toBe(3);
    expect(result.setupFailed).toBe(true);
    expect(result.calls.map(([cmd]) => cmd)).toEqual(["query"]);
    expect(result.stderr).toContain("query context\nERROR: planted fixture query failure\n");
    expect(result.stderr).not.toContain("Traceback");
  });

  test("reports the missing staged downloader configuration without a Python traceback", async () => {
    const root = realpathSync(scratch());
    const result = await prepareFixtures(root, { missingDownloaderConfig: true });
    expect(result.status).toBe(3);
    expect(result.setupFailed).toBe(true);
    expect(result.calls).toEqual([]);
    expect(result.stderr).toContain("No such file or directory");
    expect(result.stderr).toContain(join(root, "tools/.github/actions/setup-bazel/downloader.cfg"));
    expect(result.stderr).not.toContain("Traceback");
  });

  for (const [name, bazelrc] of [
    ["direct option", "common --downloader_config=.github/actions/setup-bazel/downloader.cfg\n"],
    ["renamed config", "build --downloader_config config/mirrors.cfg\n"],
    ["continued line", ["common \\", "  --downloader_config=config/mirrors.cfg", ""].join("\n")],
    ["quoted option", 'common "--downloader_config=local.cfg"\n'],
    ["escaped option", "common \\--downloader_config=local.cfg\n"],
    ["option in an unclosed quote", 'common "--downloader_config=local.cfg\n'],
    [
      "line with a non-UTF-8 comment",
      Buffer.from("common --downloader_config=local.cfg # \xff\n", "latin1"),
    ],
  ] as const) {
    test(`keeps the tested checkout's downloader configuration from a ${name}`, async () => {
      const root = realpathSync(scratch());
      const result = await prepareFixtures(root, { bazelrc });
      expect(result.status).toBe(0);
      expect(requestedDownloaderFlags(result.calls)).toEqual([
        ["query"],
        ["info"],
        ["build"],
        ["build"],
        ["cquery"],
        ["info"],
      ]);
      expect(result.env).toBe(`LEGION_TEST_FIXTURE_CLI=${join(root, fixtureOutput)}\0`);
    });
  }

  for (const [name, bazelrc] of [
    ["commented-out option", "common --jobs=8 # --downloader_config=local.cfg\n"],
    ["profiled option", "build:ci --downloader_config=local.cfg\n"],
  ] as const) {
    test(`uses the staged configuration when the checkout has only a ${name}`, async () => {
      const result = await prepareFixtures(realpathSync(scratch()), { bazelrc });
      expect(result.status).toBe(0);
      const flag = `--downloader_config=${stagedDownloader}`;
      expect(requestedDownloaderFlags(result.calls)).toEqual([
        ["query"],
        ["info"],
        ["build", flag],
        ["build", flag],
        ["cquery", flag],
        ["info"],
      ]);
    });
  }

  for (const [tree, bazelrc] of [
    ["older checkout", undefined],
    ["checkout with its own downloader configuration", "common --downloader_config=local.cfg\n"],
  ] as const) {
    test(`stops setup before Bazel when the staged downloader configuration is missing while testing ${tree}`, async () => {
      const root = realpathSync(scratch());
      const result = await prepareFixtures(root, {
        missingDownloaderConfig: true,
        bazelrc,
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

  test("binds the executable declared by the stream test", async () => {
    const root = realpathSync(scratch());
    const result = await prepareFixtures(root, { fixtureKey: "LEGION_TEST_BUILT_LEGION" });
    expect(result.status).toBe(0);
    expect(result.env).toBe(`LEGION_TEST_BUILT_LEGION=${join(root, fixtureOutput)}\0`);
  });

  test("leaves other declared runfile variables unset and runs the step", async () => {
    const root = realpathSync(scratch());
    const result = await prepareFixtures(root, {
      otherEnv: {
        ENVOY_TEST_BINARIES: '[{"path":"$(rlocationpath :other_binary)"}]',
        SPLITTEST_PROGRAMS: "$(rlocationpaths :programs)",
        LEGION_TEST_BUILD_SAMPLE: "$(rlocationpath :sample)",
      },
      extraRules: [
        rule("z_shard_test", "sh_test", [
          {
            name: "env",
            stringDictValue: [
              { key: "LEGION_TEST_PGBOUNCER", value: "$(rlocationpath :wrapper_only)" },
            ],
          },
        ]),
      ],
    });
    expect(result.status).toBe(0);
    expect(result.setupFailed).toBe(false);
    expect(result.env).toBe(`LEGION_TEST_FIXTURE_CLI=${join(root, fixtureOutput)}\0`);
    expect(result.notice).toBe("");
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

  test("stages the daemon migration base and binds its state file under the runfiles root", async () => {
    const root = realpathSync(scratch());
    const base = "0123456789abcdef0123456789abcdef01234567";
    mkdirSync(join(root, "bazel"));
    writeFileSync(
      join(root, "bazel/stage-change-base.py"),
      `import json, sys
from pathlib import Path
args = sys.argv[1:]
with Path('stage-calls.ndjson').open('a') as calls:
    calls.write(json.dumps(args) + '\\n')
repository = args[args.index('--repository') + 1]
destination = Path(args[-1])
destination.mkdir(parents=True)
(destination / f'{repository}.tar').write_text('snapshot\\n')
`
    );
    const result = await prepareFixtures(root, {
      fixtureKey: "DAEMON_MIGRATION_BASE_STATE",
      env: { LEGION_BASE_SHA: base },
    });
    expect(result.status).toBe(0);
    expect(result.setupFailed).toBe(false);
    const snapshots = join(root, "fixtures/change-base");
    expect(
      readFileSync(join(root, "stage-calls.ndjson"), "utf8")
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line))
    ).toEqual([
      [
        "--fetch-missing-blobs",
        "--repository",
        "daemon_migrations_base",
        base,
        `${snapshots}.daemon_migrations_base`,
      ],
    ]);
    expect(readFileSync(join(snapshots, "daemon_migrations_base.tar"), "utf8")).toBe("snapshot\n");
    expect(readFileSync(join(root, "bazel-build-snapshots"), "utf8")).toBe(snapshots);
    expect(result.env).toBe(`DAEMON_MIGRATION_BASE_STATE=${fixtureOutput}\0RUNFILES_DIR=${root}\0`);
  });
});

const changeBaseScratch = temporaryDirectories("change-base-isolation");

function prepareChangeBases(
  packages: { name: string; key: string; base: string; broken?: boolean }[],
  failingRepository?: string
) {
  if (python === null) throw new Error("python3 is not on this host");
  const root = realpathSync(changeBaseScratch());
  mkdirSync(join(root, "bazel"));
  writeFileSync(
    join(root, "bazel/stage-change-base.py"),
    `import json, sys
from pathlib import Path
args = sys.argv[1:]
repository = args[args.index('--repository') + 1]
with Path('stage-calls.ndjson').open('a') as calls:
    calls.write(json.dumps(repository) + '\\n')
if repository == ${JSON.stringify(failingRepository ?? "")}:
    sys.exit('planted staging failure')
destination = Path(args[-1])
destination.mkdir(parents=True)
(destination / f'{repository}.tar').write_text('snapshot\\n')
`
  );
  const graph = packages.map(({ name, key, base, broken }) => {
    mkdirSync(join(root, name));
    writeFileSync(join(root, name, "BUILD.bazel"), "");
    writeFileSync(
      join(root, name, "base_test.go"),
      `package ${name}\nimport "testing"\nfunc TestBase(t *testing.T) {}\n`
    );
    return JSON.stringify({
      type: "RULE",
      rule: {
        name: `//${name}:base_test`,
        ruleClass: "go_test",
        attribute: [
          { name: "srcs", stringListValue: [`//${name}:base_test.go`] },
          { name: "data", stringListValue: [base] },
          {
            name: "env",
            stringDictValue: [
              { key, value: `$(rlocationpath ${base})` },
              ...(broken
                ? [{ key: "LEGION_TEST_FIXTURE_CLI", value: "$(rlocationpath :undeclared)" }]
                : []),
            ],
          },
        ],
      },
    });
  });
  writeFileSync(join(root, "graph.ndjson"), `${graph.join("\n")}\n`);
  const result = Bun.spawnSync(
    [
      python,
      "-c",
      `${loadFixtureReader}
import json
scope = fixture_reader['prepare'].__globals__
rule_graph = scope['RuleGraph']
class Graph:
    @staticmethod
    def load(**_):
        with open('graph.ndjson') as lines:
            return rule_graph(lines)
def build_outputs(bazel, flags, targets, notices, output_base=None):
    paths = {}
    for target in targets:
        path = Path.cwd() / 'external' / target.removeprefix('@').split('//')[0] / 'state'
        path.parent.mkdir(parents=True)
        path.write_text('base\\n')
        paths[target] = path
    return paths, Path.cwd()
scope.update(RuleGraph=Graph, build_outputs=build_outputs, downloader_flags=lambda: [])
directory = Path.cwd() / 'fixtures'
directory.mkdir()
steps = [{'dir': '.', 'packages': [f'./{name}'], 'tests': ['TestBase'], 'product': 'ordinary',
          'package_metadata': {f'./{name}': {'dir': name, 'import_path': f'example.test/{name}'}}}
         for name in json.loads(sys.argv[2])]
scope['prepare'](directory, {'steps': steps}, '')
print(json.dumps([json.loads((directory / f'{n}.fixtures.json').read_text())['errors']
                  for n in range(1, len(steps) + 1)]))
`,
      fixtureReader,
      JSON.stringify(packages.map(({ name }) => name)),
    ],
    { cwd: root, env: { ...pythonEnv, LEGION_BASE_SHA: "0".repeat(40) } }
  );
  expect(result.stderr.toString()).not.toContain("Traceback");
  expect(result.exitCode).toBe(0);
  const envFile = (n: number) => join(root, `fixtures/${n}.env`);
  return {
    root,
    errors: JSON.parse(result.stdout.toString()) as string[][],
    env: (n: number) => (existsSync(envFile(n)) ? readFileSync(envFile(n), "utf8") : ""),
    stageCalls: readFileSync(join(root, "stage-calls.ndjson"), "utf8")
      .trimEnd()
      .split("\n")
      .map((line) => JSON.parse(line)),
  };
}

const dispatchBase = {
  name: "dispatchbase",
  key: "DISPATCH_MIGRATION_BASE_STATE",
  base: "@dispatch_migrations_base//:base",
};

prepareGate.describe("change-base staging for migration fixtures", () => {
  test("stops only the step whose change base did not stage", () => {
    const result = prepareChangeBases(
      [
        {
          name: "daemonbase",
          key: "DAEMON_MIGRATION_BASE_STATE",
          base: "@daemon_migrations_base//:base",
        },
        dispatchBase,
      ],
      "daemon_migrations_base"
    );
    expect(result.errors[1]).toEqual([]);
    expect(result.env(2)).toBe(
      `DISPATCH_MIGRATION_BASE_STATE=external/dispatch_migrations_base/state\0RUNFILES_DIR=${result.root}\0`
    );
    expect(result.stageCalls).toEqual(["daemon_migrations_base", "dispatch_migrations_base"]);
    expect(result.errors[0]).toHaveLength(1);
    expect(result.errors[0][0]).toContain("Could not stage the change base daemon_migrations_base");
    expect(result.env(1)).toBe("");
  });

  test("stages no change base for a step whose fixture declarations have errors", () => {
    const result = prepareChangeBases([
      {
        name: "brokenbase",
        key: "DAEMON_MIGRATION_BASE_STATE",
        base: "@daemon_migrations_base//:base",
        broken: true,
      },
      dispatchBase,
    ]);
    expect(result.stageCalls).toEqual(["dispatch_migrations_base"]);
    expect(result.errors[0].join("\n")).toContain("does not include it in data");
    expect(result.errors[1]).toEqual([]);
    expect(result.env(2)).toContain(
      "DISPATCH_MIGRATION_BASE_STATE=external/dispatch_migrations_base/state\0"
    );
  });
});
