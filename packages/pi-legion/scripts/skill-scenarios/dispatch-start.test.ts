import { expect, test } from "bun:test";
import { copyFileSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { RIG_STEP, rowLimit } from "./test-limit";

const root = path.resolve(import.meta.dir, "../../../..");
const rig = scriptFunctions(path.join(import.meta.dir, "rig.sh"));
const library = path.join(root, "scripts/e2e/lib/rig.sh");
const works = temporaryDirectories("dispatch-start");

// The lines around the listening line a local start of one tree wrote, built twice: slog's text
// line, which this tree's server writes, and the JSON line of logging.NewCloudHandler, which a
// label's other checkout can write (packages/dispatch/e2e/__tests__/fixtures/dispatch-listening,
// the one capture every reader of the listening line reads).
const forms = [
  { form: "text", port: "17431" },
  { form: "json", port: "17432" },
];

test.each(forms)(
  "start_dispatch builds the label's server before the readiness wait starts and reads the port of its $form listening line",
  ({ form, port }) => {
    const work = works();
    const listening = path.join(
      root,
      "packages/dispatch/e2e/__tests__/fixtures/dispatch-listening",
      `${form}.stderr`
    );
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
    writeFileSync(
      path.join(bin, "go"),
      '#!/bin/bash\n[ ! -e "$READINESS_MARKER" ] || { echo "the build consumed the readiness wait" >&2; exit 1; }\ncp "$FIXTURE_SERVER" "$3"\nchmod +x "$3"\n',
      { mode: 0o755 }
    );
    const server = path.join(work, "server");
    writeFileSync(server, `#!/bin/bash\ncat '${listening}' >&2\nexec sleep 60\n`, { mode: 0o755 });
    writeFileSync(path.join(bin, "curl"), "#!/bin/bash\nexit 0\n", { mode: 0o755 });
    const result = spawnWithin(
      { ...RIG_STEP, part: "start_dispatch with a compiler outside the readiness wait" },
      [
        "bash",
        "-euc",
        [
          "root=$1 work=$2 R=$2/runs/0123456789abcdef evidence=$2/run-logs/0123456789abcdef dispatch_pid='' broker_pid=''",
          '. "$3"',
          rig("fail"),
          rig("current_prebuilt"),
          rig("rig_program"),
          rig("start_dispatch"),
          rig("start_broker"),
          scriptFunctions(library)("start_process").replace(/^start_process/, "launch_process"),
          'start_process() { : >"$READINESS_MARKER"; launch_process "$@"; }',
          'trap \'for pid in "$dispatch_pid" "$broker_pid"; do stop_tree "$pid" && wait "$pid" 2>/dev/null || true; done\' EXIT',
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
          DISPATCH_E2E_PORT: port,
          DISPATCH_E2E_SERVER_BIN: "",
          READINESS_MARKER: path.join(work, "readiness-started"),
          FIXTURE_SERVER: server,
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
      stdout: `port=${port}\n`,
      stderr: "",
    });
    expect(readFileSync(path.join(evidence, "logs/dispatch.log"), "utf8")).toContain(
      readFileSync(listening, "utf8").trim()
    );
    expect(existsSync(path.join(run, "logs"))).toBe(false);
  },
  rowLimit(RIG_STEP)
);
