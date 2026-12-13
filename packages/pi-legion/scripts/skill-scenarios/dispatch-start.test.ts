import { expect, test } from "bun:test";
import { copyFileSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { RIG_STEP, rowLimit } from "./test-limit";

const root = path.resolve(import.meta.dir, "../../../..");
const rig = scriptFunctions(path.join(import.meta.dir, "rig.sh"));
const library = path.join(root, "scripts/e2e/lib/rig.sh");
const work = temporaryDirectory("dispatch-start");

test(
  "start_dispatch builds the label's server before the readiness wait starts",
  () => {
    const checkout = path.join(work, "label");
    const e2e = path.join(checkout, "packages/dispatch/e2e");
    const bin = path.join(work, "bin");
    mkdirSync(e2e, { recursive: true });
    mkdirSync(path.join(checkout, "packages/envoy"));
    mkdirSync(bin);
    const run = path.join(work, "runs", "0123456789abcdef");
    const evidence = path.join(work, "run-logs", path.basename(run));
    mkdirSync(run, { recursive: true });
    mkdirSync(path.join(evidence, "logs"), { recursive: true });
    copyFileSync(
      path.join(root, "packages/dispatch/e2e/run-server.sh"),
      path.join(e2e, "run-server.sh")
    );
    // Refuse a build after the service is launched, before the readiness wait. Marking before
    // the fork makes the ordering failure independent of which process the scheduler runs first.
    // The fake compiler writes the server where `-o` names, and refuses a build without
    // `-tags testhooks`: run-server.sh passes DISPATCH_TEST_* settings that only dispatchd-test
    // takes, and the production build refuses them at startup. It also refuses an `-o` inside the
    // label's tree, where an older label's .gitignore does not ignore the server and tree_key
    // (label-texts.sh) would count it as a change of the label.
    writeFileSync(
      path.join(bin, "go"),
      [
        "#!/bin/bash",
        '[ ! -e "$READINESS_MARKER" ] || { echo "the build consumed the readiness wait" >&2; exit 1; }',
        "tags='' out=''",
        'while [ "$#" -gt 0 ]; do case $1 in -tags) tags=$2; shift ;; -o) out=$2; shift ;; esac; shift; done',
        '[ "$tags" = testhooks ] || { echo "the build is not dispatchd-test: -tags \'$tags\'" >&2; exit 1; }',
        '[ -n "$out" ] || { echo "the build names no -o" >&2; exit 1; }',
        'case $(realpath -m -- "$out") in "$(realpath -m -- "$LABEL_CHECKOUT")"/*) echo "the build writes the server inside the label\'s tree: $out" >&2; exit 1 ;; esac',
        'cp "$FIXTURE_SERVER" "$out"',
        'chmod +x "$out"',
        "",
      ].join("\n"),
      { mode: 0o755 }
    );
    const server = path.join(work, "server");
    writeFileSync(
      server,
      "#!/bin/bash\necho 'msg=\"dispatch: listening\" addr=127.0.0.1:8123'\nexec sleep 60\n",
      {
        mode: 0o755,
      }
    );
    writeFileSync(path.join(bin, "curl"), "#!/bin/bash\nexit 0\n", { mode: 0o755 });
    const result = spawnWithin(
      { ...RIG_STEP, part: "start_dispatch with a compiler outside the readiness wait" },
      [
        "bash",
        "-euc",
        [
          "root=$1 work=$2 R=$2/runs/0123456789abcdef evidence=$2/run-logs/0123456789abcdef dispatch_pid=''",
          '. "$3"',
          rig("fail"),
          rig("start_dispatch"),
          scriptFunctions(library)("start_process").replace(/^start_process/, "launch_process"),
          'start_process() { : >"$READINESS_MARKER"; launch_process "$@"; }',
          "trap 'stop_tree \"$dispatch_pid\"' EXIT",
          'start_dispatch "postgres:///unused" "$4"',
          'printf "port=%s\\n" "$dispatch_port"',
        ].join("\n"),
        "-",
        root,
        work,
        library,
        checkout,
      ],
      {
        cwd: work,
        env: {
          ...process.env,
          PATH: `${bin}:${process.env.PATH ?? ""}`,
          DISPATCH_E2E_PORT: "8123",
          DISPATCH_E2E_SERVER_BIN: "",
          READINESS_MARKER: path.join(work, "readiness-started"),
          FIXTURE_SERVER: server,
          LABEL_CHECKOUT: checkout,
          SKILL_SCENARIOS_TIMEOUT: "5",
        },
      }
    );
    expect({
      code: result.exitCode,
      stdout: result.stdout.toString(),
      stderr: result.stderr.toString(),
    }).toEqual({
      code: 0,
      stdout: "port=8123\n",
      stderr: "",
    });
    expect(readFileSync(path.join(evidence, "logs/dispatch.log"), "utf8")).toContain(
      'msg="dispatch: listening" addr=127.0.0.1:8123'
    );
    expect(existsSync(path.join(run, "logs"))).toBe(false);
  },
  rowLimit(RIG_STEP)
);
