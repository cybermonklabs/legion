import { expect } from "bun:test";
import { mkdirSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import {
  type TemporaryDirectoryMaker,
  temporaryDirectories,
} from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";

const bash = hostTool("bash");
const python = hostTool("python3");
const jq = hostTool("jq");
const fixtureReader = join(import.meta.dir, "daemon-go-job-fixtures.py");
const pythonEnv = { PATH: process.env.PATH, PYTHONDONTWRITEBYTECODE: "1" };
export const comparisonRef = "a".repeat(40);
// The host programs runJobSteps needs. Each test file passes them to its own hostGate, because
// hostGate's skip message names the file that called it.
export const stepPrograms = ["bash", "python3", "jq", "tee", "mkfifo"] as const;

export function createRunJobSteps() {
  return runJobSteps.bind(undefined, temporaryDirectories("fixture-midrun"));
}

export const postgresFixture = "//packages/envoy/step2:postgres_fixture";
const independentFixture = "//packages/envoy/step3:independent_fixture";
type FixtureFault =
  | "build"
  | "timeout"
  | "output-base"
  | "missing-output"
  | "missing-env"
  | "missing-binding"
  | "empty-binding"
  | "undeclared-data"
  | "non-executable"
  | "missing-override"
  | "valid-override"
  | "relative-quality-override"
  | "absolute-quality-override"
  | "directory-output";

const step2FixtureVariables: Partial<Record<FixtureFault, string>> = {
  "non-executable": "LEGION_TEST_BUILT_LEGION",
  "missing-override": "LEGION_TEST_BUILT_LEGION",
  "valid-override": "LEGION_TEST_BUILT_LEGION",
  "relative-quality-override": "QUALITY_TEST_BINARY_RUNFILE",
  "absolute-quality-override": "QUALITY_TEST_BINARY_RUNFILE",
  "directory-output": "DISPATCH_MIGRATION_BASE_STATE",
};

async function runJobSteps(
  stepsScratch: TemporaryDirectoryMaker,
  {
    routeDamage,
    fixtureFault,
    qualitySuffix = "",
    failStep,
    ref,
    mergeBase = ref,
    requestedBase,
    fixtureFailure = false,
    step3Fixture = false,
  }: {
    routeDamage?: string;
    fixtureFault?: FixtureFault;
    qualitySuffix?: string;
    failStep?: number;
    ref?: string;
    mergeBase?: string | null;
    requestedBase?: string;
    fixtureFailure?: boolean;
    step3Fixture?: boolean;
  }
) {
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
  writeFileSync(join(root, "packages/envoy/go.mod"), "module example.test/job\n");
  const legionOverride =
    fixtureFault === "missing-override"
      ? join(root, "missing-legion")
      : fixtureFault === "valid-override"
        ? join(root, "chosen-legion")
        : undefined;
  const qualityFile = join(root, "packages/envoy/step2/chosen-quality");
  const qualityOverride =
    fixtureFault === "relative-quality-override"
      ? "chosen-quality"
      : fixtureFault === "absolute-quality-override"
        ? `${qualityFile}${qualitySuffix}`
        : undefined;
  const fixtureScript = join(lib, "daemon-go-job-fixtures.py");
  if (fixtureFault === "timeout") {
    expect(Bun.spawnSync(["mkfifo", join(root, "build-hold")]).exitCode).toBe(0);
    writeFileSync(
      fixtureScript,
      `
import json, runpy, sys
from pathlib import Path
script = ${JSON.stringify(fixtureReader)}
sys.path.insert(0, str(Path(script).parent))
if sys.argv[1] == "--select":
    runpy.run_path(script, run_name="__main__")
else:
    directory, config, daemon_helper = sys.argv[1:]
    prepare = runpy.run_path(script)["prepare"]
    prepare.__globals__.update(BUILD_TIMEOUT=0.2, STOP_TIMEOUT=0.2)
    prepare(Path(directory), json.loads(Path(config).read_text()), daemon_helper)
`
    );
  } else {
    symlinkSync(fixtureReader, fixtureScript);
  }
  if (fixtureFault === "valid-override" && legionOverride !== undefined) {
    writeFileSync(legionOverride, "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  }
  symlinkSync(
    join(import.meta.dir, "daemon_go_job_test_selection.py"),
    join(lib, "daemon_go_job_test_selection.py")
  );
  const multipleSteps = routeDamage !== undefined || fixtureFault !== undefined || step3Fixture;
  const graph = [];
  for (const n of multipleSteps ? [1, 2, 3] : [1]) {
    const pkg = `packages/envoy/step${n}`;
    mkdirSync(join(root, pkg));
    writeFileSync(join(root, pkg, "BUILD.bazel"), "");
    const attrs = [];
    if (n === 2 && fixtureFault) {
      const fixtureName = qualityOverride ? "quality" : "postgres_fixture";
      if (qualityOverride) {
        writeFileSync(qualityFile, "#!/bin/sh\nexit 0\n", { mode: 0o755 });
      }
      attrs.push({
        name: "env",
        stringDictValue: [
          {
            key: step2FixtureVariables[fixtureFault] ?? "LEGION_TEST_POSTGRES16",
            value: `$(rlocationpath :${fixtureName})`,
          },
          ...(fixtureFault === "missing-binding" || fixtureFault === "empty-binding"
            ? [{ key: "LEGION_TEST_PGBOUNCER", value: "$(rlocationpath :postgres_fixture)" }]
            : []),
        ],
      });
      if (fixtureFault !== "undeclared-data") {
        attrs.push({ name: "data", stringListValue: [`//${pkg}:${fixtureName}`] });
      }
    }
    if (n === 3 && step3Fixture) {
      writeFileSync(
        join(root, pkg, "independent_test.go"),
        'package step3\nimport "testing"\nfunc TestStep3(t *testing.T) {}\n'
      );
      graph.push(
        JSON.stringify({
          type: "RULE",
          rule: {
            name: `//${pkg}:independent_test`,
            ruleClass: "go_test",
            attribute: [
              { name: "srcs", stringListValue: [`//${pkg}:independent_test.go`] },
              { name: "data", stringListValue: [independentFixture] },
              {
                name: "env",
                stringDictValue: [
                  {
                    key: "LEGION_TEST_FIXTURE_CLI",
                    value: "$(rlocationpath :independent_fixture)",
                  },
                ],
              },
            ],
          },
        })
      );
    }
    if (n === 3 || (n === 2 && (routeDamage || fixtureFault))) {
      const testName = n === 3 ? "TestUnprovided" : "TestStep2";
      writeFileSync(
        join(root, pkg, "route_test.go"),
        `package step${n}\n\nimport "testing"\n\nfunc ${testName}(t *testing.T) {}\n`
      );
      attrs.push({ name: "srcs", stringListValue: [`//${pkg}:route_test.go`] });
      if (n === 3 || routeDamage) {
        attrs.push(
          { name: "tags", stringListValue: ["requires-userns", "requires-docker"] },
          { name: "args", stringListValue: ["-test.run", `^${testName}$`] }
        );
      }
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
    if (fixtureFault === "build" || fixtureFault === "timeout") {
      writeFileSync(join(root, "bazel-bin/postgres"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
    }
  }
  symlinkSync(join(import.meta.dir, "report-port.sh"), join(root, "report-port.sh"));
  symlinkSync(join(import.meta.dir, "pinned-toolchain.sh"), join(root, "pinned-toolchain.sh"));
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
if [[ $1 == envoy ]]; then
  printf 'envoy\\t%s\\t%s\\n' "\${LEGION_BASE_SHA-unset}" "\${CI_COMPARISON_KIND-unset}" >>"$TEST_ROOT/bazel-env"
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
          if [[ \${FIXTURE_FAULT:-} == timeout ]]; then exec cat build-hold; fi
          if [[ \${FIXTURE_FAULT:-} == missing-output ]]; then continue; fi
          if [[ \${FIXTURE_FAULT:-} == directory-output ]]; then
            mkdir -p bazel-bin/postgres
          else
            printf '#!/bin/sh\\nexit 0\\n' >bazel-bin/postgres
            if [[ \${FIXTURE_FAULT:-} != non-executable ]]; then chmod +x bazel-bin/postgres; fi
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
    case "\${2:-}" in
      execution_root) printf '%s\\n' "$TEST_ROOT" ;;
      output_base)
        if [[ \${FIXTURE_FAULT:-} == output-base ]]; then exit 1; fi
        printf '%s\\n' "$TEST_ROOT"
        ;;
      *) exit 64 ;;
    esac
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
  writeFileSync(
    config,
    JSON.stringify({
      ref,
      env: {
        LEGION_BASE_SHA: requestedBase,
        LEGION_TEST_BUILT_LEGION: legionOverride,
        QUALITY_TEST_BINARY: qualityOverride,
      },
      steps: (multipleSteps ? [1, 2, 3] : [1]).map((n) => ({
        dir: "packages/envoy",
        packages: [`./step${n}`],
        tests: n === 3 ? ["TestStep3", "TestUnprovided"] : [`TestStep${n}`],
        product: "envoy",
        package_metadata: {
          [`./step${n}`]: {
            dir: `packages/envoy/step${n}`,
            import_path: `example.test/job/step${n}`,
          },
        },
        ...(n === 2 && (legionOverride || qualityOverride)
          ? { whole_package: true, pg_stat_tests: [] }
          : {}),
      })),
      nats: false,
      timeout: "30s",
    })
  );
  writeFileSync(
    join(bin, "go"),
    `#!${bash}
set -euo pipefail
case "\${3-}" in
  list)
    [[ $# == 5 && $2 == packages/envoy && $4 == -m && $5 == -json && \${GOWORK-} == off ]]
    jq -cn --arg dir "$(cd "$2" && pwd -P)" '{Path: "example.test/job", Dir: $dir}'
    ;;
  test)
    package=\${!#}
    n=\${package#./step}
    printf '%s\\t%s\\t%s\\n' "$n" "\${LEGION_BASE_SHA-unset}" "\${CI_COMPARISON_KIND-unset}" >>"$TEST_ROOT/go-env"
    if [[ $n == 2 ]]; then
      fixture=\${QUALITY_TEST_BINARY-\${LEGION_TEST_BUILT_LEGION-unset}}
      if [[ " $* " == *" -list "* ]]; then
        printf 'inventory\\t%s\\n' "$fixture" >>"$TEST_ROOT/step2-fixture"
        printf '%s\\n' '{"Action":"start","Package":"example.test/job/step2"}' \\
          '{"Action":"output","Package":"example.test/job/step2","Output":"TestStep2\\n"}'
        exit 0
      fi
      printf 'execution\\t%s\\n' "$fixture" >>"$TEST_ROOT/step2-fixture"
    fi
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
      if [[ \${FIXTURE_FAULT:-} == missing-binding || \${FIXTURE_FAULT:-} == empty-binding ]]; then
        mapfile -d '' -t bindings <"$fixtures/2.env"
        {
          for binding in "\${bindings[@]}"; do
            if [[ $binding = LEGION_TEST_PGBOUNCER=* ]]; then
              if [[ $FIXTURE_FAULT == empty-binding ]]; then printf 'LEGION_TEST_PGBOUNCER=\\0'; fi
            else
              printf '%s\\0' "$binding"
            fi
          done
        } >"$fixtures/2.env"
      fi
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
        TEST_MERGE_BASE: mergeBase ?? undefined,
        ROUTE_DAMAGE: routeDamage,
        FIXTURE_FAULT: fixtureFault,
        FAIL_STEP: failStep?.toString(),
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
