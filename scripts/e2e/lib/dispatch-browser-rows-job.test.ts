import { afterAll, afterEach, beforeAll, expect } from "bun:test";
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import type { Server } from "bun";

// dispatch-browser-rows-job.sh and lib/dispatch-browser-rows-job.py, the program it writes into
// the Job's command. Its verdict decides a pre-merge check and the production check after the
// merge, so it may say pass only with its proof in hand.
//
// The program's row_verdict, loaded as a module by a python3 each row spawns, judges Playwright
// line-reporter output the row writes: an expect-fail row, a negative control, holds only on exit
// 1 with a failed test and none that did not run, never on `No tests found`; an expect-pass row
// holds only on exit 0 with a test passed and none failed.
//
// The real harness runs against a stand-in kubectl first on its PATH, which records every call and
// answers for one Job, and a server this file starts, which answers the metadata server's token
// request (GCE_METADATA_HOST) and Cloud Storage's object reads (STORAGE_EMULATOR_HOST). It exits 2
// when the logs archive is missing or does not match results.json's digest, when results.json
// names a failure or another commit, and when the Job failed without complete results, a Job it
// deletes. DISPATCH_BROWSER_ROWS_POLL_SECONDS=1 keeps each of its waits to a second.

const harness = join(import.meta.dir, "..", "dispatch-browser-rows-job.sh");
const program = join(import.meta.dir, "dispatch-browser-rows-job.py");
const scratch = temporaryDirectories("dispatch-browser-rows-job-test");
// Read once, at module scope: a host without one of these skips the rows naming it, and under
// GITHUB_ACTIONS fails each by its own name (hostGate).
const host = hostGate({ programs: ["bash", "python3", "setsid"] });
const python3 = hostTool("python3") ?? "python3";

type Row = {
  label: string;
  spec: string;
  project: string;
  grep: string | null;
  client: "head" | "control";
  expect: "pass" | "fail";
};
type Verdict = { held: boolean; totals: [string, string][]; failed_tests: string[] };
// A harness run under way, and its stdout and stderr, read to their ends.
type Started = {
  run: Bun.Subprocess<"ignore", "pipe", "pipe">;
  output: Promise<[string, string]>;
};

// Loads the program as a module, as a test may (its run is under `if __name__ == '__main__'`), and
// prints row_verdict's answer for the row and exit status it is given and the log on its stdin.
const loadProgram = `import importlib.util, json, sys
spec = importlib.util.spec_from_file_location('dispatch_browser_rows_job', sys.argv[1])
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)
print(json.dumps(module.row_verdict(json.loads(sys.argv[2]), int(sys.argv[3]), sys.stdin.read())))`;

function rowVerdict(row: Row, code: number, log: readonly string[]): Verdict {
  const run = Bun.spawnSync(
    [python3, "-c", loadProgram, program, JSON.stringify(row), String(code)],
    { stdin: Buffer.from(log.map((line) => `${line}\n`).join("")), stdout: "pipe", stderr: "pipe" }
  );
  if (run.exitCode !== 0) {
    throw new Error(`row_verdict gave no answer (exit ${run.exitCode}): ${run.stderr.toString()}`);
  }
  return JSON.parse(run.stdout.toString()) as Verdict;
}

const negativeControl: Row = {
  label: "list-tab-control",
  spec: "textarea-list-tab.e2e.ts",
  project: "chromium",
  grep: "Tab on a list line indents it",
  client: "control",
  expect: "fail",
};
const tested: Row = {
  ...negativeControl,
  label: "list-tab",
  grep: null,
  client: "head",
  expect: "pass",
};

// A test's title as the line reporter prints it, and its header padded with a rule to 100 columns.
const failedTitle = "[chromium] › textarea-list-tab.e2e.ts:21:5 › Tab on a list line indents it";
function ruled(header: string): string {
  return `${header} ${"\u2500".repeat(Math.max(0, 99 - header.length))}`;
}
const failure = [
  "",
  "Running 1 test using 1 worker",
  `[1/1] ${failedTitle}`,
  ruled(`  1) ${failedTitle}`),
  "",
  "    Error: expect(received).toBe(expected) // Object.is equality",
  "",
  '    Expected: "  - one"',
  '    Received: "- one"',
  "",
];

host.describe("row_verdict", () => {
  host.test("an expect-fail row whose spec or grep matches no test does not hold", () => {
    expect(rowVerdict(negativeControl, 1, ["Error: No tests found"])).toEqual({
      held: false,
      totals: [],
      failed_tests: [],
    });
  });

  host.test("an expect-fail row that left a test unrun does not hold", () => {
    const verdict = rowVerdict(negativeControl, 1, [
      ...failure,
      "  1 failed",
      ruled(`    ${failedTitle}`),
      "  2 did not run",
    ]);
    expect(verdict.held).toBe(false);
    expect(verdict.totals).toEqual([
      ["1", "failed"],
      ["2", "did not run"],
    ]);
  });

  host.test("an expect-fail row that failed no test does not hold", () => {
    const verdict = rowVerdict(negativeControl, 1, [
      "Error: the web server exited early",
      "  1 passed (2.1s)",
      "  1 error was not a part of any test, see above for details",
    ]);
    expect(verdict).toEqual({ held: false, totals: [["1", "passed"]], failed_tests: [] });
  });

  // Coloured as the reporter colours a terminal's summary, which the verdict reads through.
  host.test("an expect-fail row holds on the failure its grep names and records its title", () => {
    const verdict = rowVerdict(negativeControl, 1, [
      ...failure,
      "\u001b[31m  1 failed\u001b[39m",
      `\u001b[31m    ${failedTitle} \u001b[2m${"\u2500".repeat(20)}\u001b[22m\u001b[39m`,
    ]);
    expect(verdict).toEqual({ held: true, totals: [["1", "failed"]], failed_tests: [failedTitle] });
  });

  host.test("an expect-fail row that names no grep does not hold", () => {
    const verdict = rowVerdict({ ...negativeControl, grep: null }, 1, [
      ...failure,
      "  1 failed",
      ruled(`    ${failedTitle}`),
    ]);
    expect(verdict.held).toBe(false);
    expect(verdict.failed_tests).toEqual([failedTitle]);
  });

  host.test("an expect-pass row with no test passed does not hold", () => {
    expect(rowVerdict(tested, 0, ["", "Running 2 tests using 1 worker", "  2 skipped"])).toEqual({
      held: false,
      totals: [["2", "skipped"]],
      failed_tests: [],
    });
  });

  host.test("an expect-pass row holds with a test passed and none failed", () => {
    const verdict = rowVerdict(tested, 0, [
      "",
      "Running 3 tests using 1 worker",
      "  3 passed (8.4s)",
    ]);
    expect(verdict).toEqual({ held: true, totals: [["3", "passed"]], failed_tests: [] });
  });
});

host.describe("the harness", () => {
  // Under .invalid no one can own the bucket, so no read of it reaches anyone's data.
  const bucket = "dispatch-browser-rows.test.invalid";
  const objectPrefix = "rows-test/runs";
  const job = "dispatch-browser-rows-t3st1";
  const namespace = "rows-test";
  const commit = "0123456789abcdef0123456789abcdef01234567";
  const token = "metadata-token-for-the-test";
  const results = `${objectPrefix}/${job}/results.json`;
  const logs = `${objectPrefix}/${job}/logs.tar.gz`;
  const archive = "the logs archive of the run";
  const archiveDigest = createHash("sha256").update(archive).digest("hex");

  // What the server answers for each object name; each row sets its own.
  let objects = new Map<string, string>();
  let server: Server<undefined> | undefined;
  beforeAll(() => {
    server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        const url = new URL(request.url);
        if (url.pathname === "/computeMetadata/v1/instance/service-accounts/default/token") {
          return request.headers.get("Metadata-Flavor") === "Google"
            ? Response.json({ access_token: token, expires_in: 3600, token_type: "Bearer" })
            : new Response("", { status: 403 });
        }
        const read = `/storage/v1/b/${bucket}/o/`;
        if (url.pathname.startsWith(read) && url.searchParams.get("alt") === "media") {
          if (request.headers.get("Authorization") !== `Bearer ${token}`) {
            return new Response("", { status: 401 });
          }
          const body = objects.get(decodeURIComponent(url.pathname.slice(read.length)));
          return body === undefined ? new Response("", { status: 404 }) : new Response(body);
        }
        return new Response("not found", { status: 404 });
      },
    });
  });
  afterAll(async () => {
    await server?.stop(true);
  });

  // A harness a row did not see to its end is stopped with its whole group: it leads one of its own.
  const running = new Set<number>();
  afterEach(() => {
    for (const pid of running) {
      try {
        process.kill(-pid, "SIGKILL");
      } catch {
        // the group has ended
      }
    }
    running.clear();
  });

  /** results.json as the program writes it at the end of a run whose one row held. */
  function resultsJson(change: Record<string, unknown> = {}): string {
    const row = {
      label: "list-tab",
      spec: "textarea-list-tab.e2e.ts",
      project: "chromium",
      grep: null,
      client: "head",
      expect: "pass",
    };
    return JSON.stringify({
      complete: true,
      repo: "cybermonklabs/legion",
      commit,
      merge_with: "",
      control_commit: "",
      tested_commit: commit,
      tested_tree: "89abcdef0123456789abcdef0123456789abcdef",
      entries: { head: "index-a1b2c3.js" },
      rows: {
        "list-tab": { ...row, exit: 0, held: true, totals: [["3", "passed"]], failed_tests: [] },
      },
      verdict: "pass",
      exit: 0,
      artifact: {
        name: logs,
        generation: "1",
        size: String(archive.length),
        sha256: archiveDigest,
      },
      ...change,
    });
  }

  /** Starts the harness in DIR with the stand-in kubectl answering CONDITIONS for the Job. */
  function startHarness(dir: string, conditions: string): Started {
    const bin = join(dir, "bin");
    mkdirSync(bin);
    writeFileSync(
      join(bin, "kubectl"),
      `#!/bin/sh
printf '%s\\n' "$*" >> "$FAKE_KUBECTL_CALLS"
case " $* " in
  *" auth can-i "*) echo yes ;;
  *" create "*) printf '%s' "$FAKE_KUBECTL_JOB" ;;
  *" get job $FAKE_KUBECTL_JOB -o "*) printf '%s' "$FAKE_KUBECTL_CONDITIONS" ;;
esac
`,
      { mode: 0o755 }
    );
    const rows = join(dir, "rows.json");
    writeFileSync(rows, JSON.stringify([{ label: "list-tab", spec: "textarea-list-tab.e2e.ts" }]));
    const port = server?.port;
    if (port === undefined) throw new Error("the server did not start");
    const run = Bun.spawn(
      [
        "bash",
        harness,
        "--commit",
        commit,
        "--image",
        `registry.example/worker@sha256:${"a".repeat(64)}`,
        "--bucket",
        bucket,
        "--object-prefix",
        objectPrefix,
        "--namespace",
        namespace,
        "--rows",
        rows,
        "--out",
        join(dir, "out"),
      ],
      {
        env: {
          ...process.env,
          PATH: `${bin}:${process.env.PATH ?? ""}`,
          GCE_METADATA_HOST: `127.0.0.1:${port}`,
          STORAGE_EMULATOR_HOST: `http://127.0.0.1:${port}`,
          DISPATCH_BROWSER_ROWS_POLL_SECONDS: "1",
          FAKE_KUBECTL_CALLS: join(dir, "kubectl-calls"),
          FAKE_KUBECTL_JOB: job,
          FAKE_KUBECTL_CONDITIONS: conditions,
        },
        detached: true,
        stdin: "ignore",
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    running.add(run.pid);
    // Read as it is written, so a full pipe never holds the harness.
    const output = Promise.all([new Response(run.stdout).text(), new Response(run.stderr).text()]);
    return { run, output };
  }

  async function finished(started: Started) {
    const code = await settled("the harness to exit", started.run.exited);
    const [stdout, stderr] = await settled("the harness's output to end", started.output);
    running.delete(started.run.pid);
    return { code, out: stdout + stderr };
  }

  function calls(dir: string): string[] {
    try {
      return readFileSync(join(dir, "kubectl-calls"), "utf8").split("\n").filter(Boolean);
    } catch {
      return [];
    }
  }
  const deletes = (dir: string) =>
    calls(dir).filter((call) => call.startsWith(`-n ${namespace} delete job ${job} `));

  // The control: without it, a harness that exits 2 on every run would pass the rows below.
  host.test("a run whose every check holds exits 0 and leaves the Job to its TTL", async () => {
    const dir = scratch();
    objects = new Map([
      [results, resultsJson()],
      [logs, archive],
    ]);
    const { code, out } = await finished(startHarness(dir, "Complete "));
    expect(code, out).toBe(0);
    expect(out).toContain("verdict: pass");
    expect(deletes(dir), out).toEqual([]);
  });

  host.test("a run whose logs archive is missing exits 2", async () => {
    const dir = scratch();
    objects = new Map([[results, resultsJson()]]);
    const { code, out } = await finished(startHarness(dir, "Complete "));
    expect(code, out).toBe(2);
    expect(out).toContain("not proved: the logs archive could not be read");
  });

  host.test("a run whose logs archive does not match results.json's digest exits 2", async () => {
    const dir = scratch();
    objects = new Map([
      [results, resultsJson()],
      [logs, "another archive"],
    ]);
    const { code, out } = await finished(startHarness(dir, "Complete "));
    expect(code, out).toBe(2);
    expect(out).toContain("not proved: the logs archive does not match");
  });

  // A failed upload of the logs, as the program recorded one: its verdict stayed, with a failure
  // and exit 1 beside it. The archive here is whole, so the failure alone decides the row.
  host.test("a run whose results.json carries a failure exits 2", async () => {
    const dir = scratch();
    objects = new Map([
      [results, resultsJson({ failure: "publishing the logs failed: HTTP Error 503", exit: 1 })],
      [logs, archive],
    ]);
    const { code, out } = await finished(startHarness(dir, "Failed "));
    expect(code, out).toBe(2);
    expect(out).toContain("not proved: the Job reached no verdict: exit 1");
    expect(out).not.toContain("not proved: the logs archive");
  });

  host.test("a run whose results.json is of another commit exits 2", async () => {
    const dir = scratch();
    objects = new Map([
      [results, resultsJson({ commit: "fedcba9876543210fedcba9876543210fedcba98" })],
      [logs, archive],
    ]);
    const { code, out } = await finished(startHarness(dir, "Complete "));
    expect(code, out).toBe(2);
    expect(out).toContain("not of this run's");
  });

  host.test(
    "a Job that fails without complete results is deleted and the run exits 2",
    async () => {
      const dir = scratch();
      objects = new Map([[results, resultsJson({ complete: false })]]);
      const { code, out } = await finished(startHarness(dir, "FailureTarget Failed "));
      expect(code, out).toBe(2);
      expect(out).toContain("the Job failed and left no complete results");
      expect(deletes(dir), out).toHaveLength(1);
    }
  );

  host.test("a TERM during the wait deletes the Job and the run exits 143", async () => {
    const dir = scratch();
    objects = new Map();
    const started = startHarness(dir, "");
    await until("the harness to read the Job's conditions", () => {
      if (started.run.exitCode !== null) {
        throw new Error(`the harness exited ${started.run.exitCode} before it read them`);
      }
      return calls(dir).some((call) => call.startsWith(`-n ${namespace} get job ${job} -o `));
    });
    process.kill(started.run.pid, "SIGTERM");
    const { code, out } = await finished(started);
    expect(code, out).toBe(143);
    expect(deletes(dir), out).toHaveLength(1);
  });
});
