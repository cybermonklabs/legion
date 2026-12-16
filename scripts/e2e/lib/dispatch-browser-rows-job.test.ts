import { afterAll, afterEach, beforeAll, describe, expect } from "bun:test";
import { createHash } from "node:crypto";
import { mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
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
// line-reporter output the row writes in the shape Playwright 1.64.1 prints it: an expect-fail
// row, a negative control, holds only on exit 1 with a failed test, the first error of each
// failed test an assertion at the place its fail_at names, and none interrupted, skipped or unrun,
// never on `No tests found` or on an assertion the test's setup failed; an expect-pass row holds
// only on exit 0 with a test passed and none failed.
//
// The real harness runs against a stand-in kubectl first on its PATH, which records every call and
// answers for one Job, and a server this file starts, which answers the metadata server's token
// request (GCE_METADATA_HOST) and Cloud Storage's object reads (STORAGE_EMULATOR_HOST), which the
// harness makes with no credential. It exits 1 when a row did not hold, and 2 when the logs
// archive is missing or does not match results.json's digest, when results.json names a failure,
// another commit, another control commit or other rows, when the Job failed without complete
// results, a Job it deletes by name, and when the create's answer never came, a Job it deletes by
// its run's label. It exits 3 when the Job failed at its deadline without complete results, a Job
// it deletes by name. A host without setsid, and a row list whose expect-fail row names no usable
// fail_at, are refused before any Job is created, and a dry run without setsid validates the
// manifest all the same. What it prints of results.json holds no terminal control.
// DISPATCH_BROWSER_ROWS_POLL_SECONDS=1 keeps each of its waits to a second.

const harness = join(import.meta.dir, "..", "dispatch-browser-rows-job.sh");
const program = join(import.meta.dir, "dispatch-browser-rows-job.py");
const scratch = temporaryDirectories("dispatch-browser-rows-job-test");
// The programs the harness runs on a whole run, which the row without setsid links into a PATH of
// its own, so that setsid is the one program that PATH lacks.
const harnessPrograms = ["cat", "dirname", "mkdir", "mv", "od", "python3", "rm", "sleep", "tr"];
// Read once, at module scope: each gate names the programs its rows run, and a host without one of
// them skips every row of that gate, and under GITHUB_ACTIONS fails each by its own name (hostGate).
const verdictHost = hostGate({ programs: ["python3"] });
const harnessHost = hostGate({ programs: ["bash", "python3", "setsid"] });
const setsidlessHost = hostGate({ programs: ["bash", ...harnessPrograms] });
const python3 = hostTool("python3") ?? "python3";
const bash = hostTool("bash") ?? "bash";
const programPaths = harnessPrograms.map((name) => [name, hostTool(name)] as const);

type Row = {
  label: string;
  spec: string;
  project: string;
  grep: string | null;
  client: "head" | "control";
  expect: "pass" | "fail";
  fail_at: string | null;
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
  fail_at: "^e2e/textarea-list-tab\\.e2e\\.ts:23:",
};
const tested: Row = {
  ...negativeControl,
  label: "list-tab",
  grep: null,
  client: "head",
  expect: "pass",
  fail_at: null,
};

// Tests' titles as the line reporter prints them, run from packages/dispatch.
const failedTitle =
  "[chromium] › e2e/textarea-list-tab.e2e.ts:21:3 › a flat list › Tab on a list line indents it";
const liftTitle =
  "[chromium] › e2e/textarea-list-tab.e2e.ts:38:3 › a nested list › Shift+Tab on a nested line lifts it";

/** HEADER padded with a rule of U+2500 to 100 columns, as the reporter pads a title, the rule
 *  painted by PAINT. */
function ruled(header: string, paint: (rule: string) => string = (rule) => rule): string {
  return `${header} ${paint("\u2500".repeat(Math.max(0, 99 - header.length)))}`;
}

/** What a run of TITLES prints before its first report, with the reporter's colours off. */
function opening(...titles: string[]): string[] {
  const tests = titles.length === 1 ? "1 test" : `${titles.length} tests`;
  return [
    "",
    `Running ${tests} using 1 worker`,
    "",
    ...titles.map((title, index) => `[${index + 1}/${titles.length}] ${title}`),
  ];
}

/** The report the line reporter prints as a test fails, with its colours off: the numbered TITLE
 *  padded with the rule, then each line of ERROR at four spaces, then two blank lines. */
function report(index: number, title: string, error: readonly string[]): string[] {
  return [
    ruled(`  ${index}) ${title}`),
    "",
    ...error.map((line) => (line === "" ? "" : `    ${line}`)),
    "",
    "",
  ];
}

/** The summary's line for the TITLES of one KIND of outcome, and each title under it. */
function summary(kind: string, titles: readonly string[]): string[] {
  return [`  ${titles.length} ${kind}`, ...titles.map((title) => ruled(`    ${title}`))];
}

// Failed tests' errors as Playwright 1.64.1 prints them, each line as it stands under the report's
// four-space indent: the message, the code around the error's line with a caret under its column,
// and the stack. They are a failed assertion's; one whose assertion names a message of its own, in
// a test.step; the sign-in fixture's that threw; a hook's that threw, whose quoted code holds the
// assertion that never ran; and the setup's, an assertion in the helper that opens the box.
const assertionError = [
  "Error: expect(received).toBe(expected) // Object.is equality",
  "",
  'Expected: "  - one"',
  'Received: "- one"',
  "",
  '  21 |   test("Tab on a list line indents it", async ({ page }) => {',
  '  22 |     await box.press("Tab");',
  '> 23 |     expect(await box.inputValue()).toBe("  - one");',
  "     |                                    ^",
  "  24 |   });",
  "  25 |",
  '  26 |   test("Enter after an item continues the list", async ({ page }) => {',
  "    at /work/head/packages/dispatch/e2e/textarea-list-tab.e2e.ts:23:36",
  "",
  "Error Context: ../../../out/list-tab-control/textarea-list-tab-Tab-on-a-list-line-indents-it-chromium/error-context.md",
];
const namedAssertionError = [
  "Error: Tab keeps both endpoints",
  "",
  "expect(received).toEqual(expected) // deep equality",
  "",
  "- Expected  - 1",
  "+ Received  + 1",
  "",
  "  Object {",
  '-   "end": 7,',
  '+   "end": 5,',
  '    "start": 2,',
  "  }",
  "",
  '  26 |     await test.step("press Tab", async () => {',
  '  27 |       await box.press("Tab");',
  '> 28 |       expect.soft(await selection(box), "Tab keeps both endpoints").toEqual(kept);',
  "     |                                                                     ^",
  "  29 |     });",
  "  30 |   });",
  "  31 |",
  "    at /work/head/packages/dispatch/e2e/textarea-list-tab.e2e.ts:28:69",
  "    at /work/head/packages/dispatch/e2e/textarea-list-tab.e2e.ts:26:5",
  "",
  "Error Context: ../../../out/list-tab-control/textarea-list-tab-Tab-on-a-list-line-indents-it-chromium/error-context.md",
];
const signInError = [
  "Error: the dev sign-in of alice answered 502: Bad Gateway",
  "",
  "   at users.ts:29",
  "",
  "  27 |     const response = await context.request.get(devSignInPath(login), { maxRedirects: 0 });",
  "  28 |     if (response.status() !== 302) {",
  "> 29 |       throw devSignInError(login, response.status(), await response.text());",
  "     |             ^",
  "  30 |     }",
  "  31 |   });",
  "  32 | }",
  "    at /work/head/packages/dispatch/e2e/users.ts:29:13",
  "    at signIn (/work/head/packages/dispatch/e2e/users.ts:21:3)",
  "    at Object.context (/work/head/packages/dispatch/e2e/test.ts:96:7)",
  "",
  "Error Context: ../../../out/list-tab-control/textarea-list-tab-Tab-on-a-list-line-indents-it-chromium/error-context.md",
];
const hookError = [
  "Error: the seed's insert failed",
  "",
  '  34 | test.describe("a nested list", () => {',
  "  35 |   test.beforeEach(async ({ request }) => {",
  '> 36 |     if (!(await seedNestedList(request)).ok) throw new Error("the seed\'s insert failed");',
  "     |                                                    ^",
  "  37 |   });",
  '  38 |   test("Shift+Tab on a nested line lifts it", async ({ page }) => {',
  '  39 |     expect(await box.inputValue()).toBe("- one");',
  "    at /work/head/packages/dispatch/e2e/textarea-list-tab.e2e.ts:36:52",
  "",
  "Error Context: ../../../out/list-tab-control/a-nested-list-Shift-Tab-on-a-nested-line-lifts-it-chromium/error-context.md",
];
const setupError = [
  "Error: expect(locator).toBeVisible() failed",
  "",
  "Locator: getByRole('textbox', { name: 'Comment' })",
  "Expected: visible",
  "Timeout: 5000ms",
  "Error: element(s) not found",
  "",
  "Call log:",
  '  - Expect "toBeVisible" with timeout 5000ms',
  "  - waiting for getByRole('textbox', { name: 'Comment' })",
  "",
  "",
  "   at textarea-lists.ts:91",
  "",
  '  89 |   const field = scope.getByRole("textbox", { name });',
  "  90 |   await field.click();",
  "> 91 |   await expect(field).toBeVisible();",
  "     |                       ^",
  "  92 |   return field;",
  "    at openBox (/work/head/packages/dispatch/e2e/textarea-lists.ts:91:23)",
  "    at /work/head/packages/dispatch/e2e/textarea-list-tab.e2e.ts:22:17",
  "",
  "Error Context: ../../../out/list-tab-control/textarea-list-tab-Tab-on-a-list-line-indents-it-chromium/error-context.md",
];

// One test that failed its assertion, before the summary.
const failure = [...opening(failedTitle), ...report(1, failedTitle, assertionError)];

// What the reporter writes with its colours on: its colours, and the cursor-up and erase-line pair
// before each line it rewrites, the summary's first line among them.
const rewrite = "\u001b[1A\u001b[2K";
const red = (text: string) => `\u001b[31m${text}\u001b[39m`;
const green = (text: string) => `\u001b[32m${text}\u001b[39m`;
const dim = (text: string) => `\u001b[2m${text}\u001b[22m`;

verdictHost.describe("row_verdict", () => {
  verdictHost.test("an expect-fail row whose spec or grep matches no test does not hold", () => {
    expect(rowVerdict(negativeControl, 1, ["Error: No tests found"])).toEqual({
      held: false,
      totals: [],
      failed_tests: [],
    });
  });

  for (const [what, kind] of [
    ["left a test unrun", "did not run"],
    ["skipped a test", "skipped"],
  ]) {
    verdictHost.test(`an expect-fail row that ${what} does not hold`, () => {
      const verdict = rowVerdict(negativeControl, 1, [
        ...failure,
        ...summary("failed", [failedTitle]),
        `  2 ${kind}`,
      ]);
      expect(verdict.held).toBe(false);
      expect(verdict.totals).toEqual([
        ["1", "failed"],
        ["2", kind],
      ]);
    });
  }

  verdictHost.test("an expect-fail row that failed no test does not hold", () => {
    const verdict = rowVerdict(negativeControl, 1, [
      "Error: the web server exited early",
      "  1 passed (2.1s)",
      "  1 error was not a part of any test, see above for details",
    ]);
    expect(verdict).toEqual({ held: false, totals: [["1", "passed"]], failed_tests: [] });
  });

  // Coloured as the reporter writes to a terminal or under FORCE_COLOR, which the verdict reads
  // through.
  verdictHost.test(
    "an expect-fail row holds on the assertion its fail_at names and records its title",
    () => {
      const verdict = rowVerdict(negativeControl, 1, [
        "",
        `${dim("Running ")}1${dim(" test using ")}1${dim(" worker")}`,
        "",
        `${rewrite}[1/1] ${failedTitle}`,
        `${rewrite}${red(ruled(`  1) ${failedTitle}`, dim))}`,
        "",
        `    Error: ${dim("expect(")}${red("received")}${dim(").")}toBe${dim("(")}${green("expected")}${dim(") // Object.is equality")}`,
        "",
        `    Expected: ${green('"  - one"')}`,
        `    Received: ${red('"- one"')}`,
        `    ${dim("    at /work/head/packages/dispatch/e2e/textarea-list-tab.e2e.ts:23:36")}`,
        "",
        dim("    Error Context: test-results/error-context.md"),
        "",
        "",
        `${rewrite}${red("  1 failed")}`,
        red(ruled(`    ${failedTitle}`, dim)),
      ]);
      expect(verdict).toEqual({
        held: true,
        totals: [["1", "failed"]],
        failed_tests: [failedTitle],
      });
    }
  );

  verdictHost.test("a failed test's title reaches failed_tests with no terminal control", () => {
    const marked = `${failedTitle}\u001b]52;c;Y2xpcGJvYXJk\u0007`;
    const verdict = rowVerdict(negativeControl, 1, [
      ...opening(marked),
      ...report(1, marked, assertionError),
      ...summary("failed", [marked]),
    ]);
    expect(verdict).toEqual({ held: true, totals: [["1", "failed"]], failed_tests: [failedTitle] });
  });

  // The report's title names the test.step the assertion failed in, after the summary's title.
  verdictHost.test("an expect-fail row holds on an assertion message its fail_at names", () => {
    const row = { ...negativeControl, fail_at: "^Error: Tab keeps both endpoints$" };
    const verdict = rowVerdict(row, 1, [
      ...opening(failedTitle),
      ...report(1, `${failedTitle} › press Tab`, namedAssertionError),
      ...summary("failed", [failedTitle]),
    ]);
    expect(verdict).toEqual({ held: true, totals: [["1", "failed"]], failed_tests: [failedTitle] });
  });

  // Each fail_at below names the place the error was thrown, so only its kind can fail the row.
  verdictHost.test("an expect-fail row whose fixture setup threw does not hold", () => {
    const verdict = rowVerdict({ ...negativeControl, fail_at: "^e2e/users\\.ts:29:" }, 1, [
      ...opening(failedTitle),
      ...report(1, failedTitle, signInError),
      ...summary("failed", [failedTitle]),
    ]);
    expect(verdict).toEqual({
      held: false,
      totals: [["1", "failed"]],
      failed_tests: [failedTitle],
    });
  });

  // The code the report quotes holds an assertion, but the error it reports is the hook's.
  verdictHost.test("an expect-fail row whose hook threw does not hold", () => {
    const verdict = rowVerdict({ ...negativeControl, grep: "Shift\\+Tab", fail_at: ":36:" }, 1, [
      ...opening(liftTitle),
      ...report(1, liftTitle, hookError),
      ...summary("failed", [liftTitle]),
    ]);
    expect(verdict).toEqual({ held: false, totals: [["1", "failed"]], failed_tests: [liftTitle] });
  });

  // The control client fails the box's setup before the key the row is for, as a client from
  // before the box existed would.
  verdictHost.test("an expect-fail row whose test failed a setup assertion does not hold", () => {
    const verdict = rowVerdict(negativeControl, 1, [
      ...opening(failedTitle),
      ...report(1, failedTitle, setupError),
      ...summary("failed", [failedTitle]),
    ]);
    expect(verdict).toEqual({
      held: false,
      totals: [["1", "failed"]],
      failed_tests: [failedTitle],
    });
  });

  // A soft setup assertion failed first, and the key assertion after it.
  verdictHost.test("an expect-fail row judges only each failed test's first error", () => {
    const verdict = rowVerdict(negativeControl, 1, [
      ...opening(failedTitle),
      ...report(1, failedTitle, [...setupError.slice(0, -2), "", ...assertionError]),
      ...summary("failed", [failedTitle]),
    ]);
    expect(verdict).toEqual({
      held: false,
      totals: [["1", "failed"]],
      failed_tests: [failedTitle],
    });
  });

  verdictHost.test(
    "an expect-fail row holds only when every failed test failed in an assertion",
    () => {
      const verdict = rowVerdict({ ...negativeControl, grep: "Tab" }, 1, [
        "",
        "Running 2 tests using 1 worker",
        "",
        `[1/2] ${failedTitle}`,
        ...report(1, failedTitle, assertionError),
        `[2/2] ${liftTitle}`,
        ...report(2, liftTitle, hookError),
        ...summary("failed", [failedTitle, liftTitle]),
      ]);
      expect(verdict).toEqual({
        held: false,
        totals: [["2", "failed"]],
        failed_tests: [failedTitle, liftTitle],
      });
    }
  );

  // A run stopped at its maximum of failures, as Playwright prints it: the test still running is
  // interrupted, and the run exits 1.
  verdictHost.test("an expect-fail row with a test interrupted does not hold", () => {
    const verdict = rowVerdict({ ...negativeControl, grep: "Tab" }, 1, [
      "",
      "Running 2 tests using 2 workers",
      "",
      `[1/2] ${liftTitle}`,
      `[2/2] ${failedTitle}`,
      ...report(1, failedTitle, assertionError),
      "Testing stopped early after 1 maximum allowed failures.",
      "",
      ...report(2, liftTitle, ["Test was interrupted."]),
      ...summary("failed", [failedTitle]),
      ...summary("interrupted", [liftTitle]),
      "  1 error was not a part of any test, see above for details",
    ]);
    expect(verdict).toEqual({
      held: false,
      totals: [
        ["1", "failed"],
        ["1", "interrupted"],
      ],
      failed_tests: [failedTitle],
    });
  });

  // A line the server under test wrote is no summary: the summary's line is a count and a kind at
  // two spaces and nothing after them but a passed run's duration.
  verdictHost.test("an expect-fail row reads only the summary's own lines", () => {
    const verdict = rowVerdict(negativeControl, 1, [
      "",
      "Running 1 test using 1 worker",
      "",
      "  1 failed to bind 127.0.0.1:5433, retrying",
      `[1/1] ${failedTitle}`,
      "  1 passed (2.1s)",
      "  1 error was not a part of any test, see above for details",
    ]);
    expect(verdict).toEqual({ held: false, totals: [["1", "passed"]], failed_tests: [] });
  });

  for (const [what, change] of [
    ["no grep", { grep: null }],
    ["no fail_at", { fail_at: null }],
  ] as const) {
    verdictHost.test(`an expect-fail row that names ${what} does not hold`, () => {
      const verdict = rowVerdict({ ...negativeControl, ...change }, 1, [
        ...failure,
        ...summary("failed", [failedTitle]),
      ]);
      expect(verdict.held).toBe(false);
      expect(verdict.failed_tests).toEqual([failedTitle]);
    });
  }

  verdictHost.test("an expect-pass row with no test passed does not hold", () => {
    expect(rowVerdict(tested, 0, ["", "Running 2 tests using 1 worker", "  2 skipped"])).toEqual({
      held: false,
      totals: [["2", "skipped"]],
      failed_tests: [],
    });
  });

  verdictHost.test("an expect-pass row holds with a test passed and none failed", () => {
    const verdict = rowVerdict(tested, 0, [
      "",
      "Running 3 tests using 1 worker",
      "  3 passed (8.4s)",
    ]);
    expect(verdict).toEqual({ held: true, totals: [["3", "passed"]], failed_tests: [] });
  });
});

describe("the harness", () => {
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
  // Each object read that carried an Authorization header, which a Storage emulator is never sent;
  // the row that checks it empties it first.
  let authorizedReads: string[] = [];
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
          const name = decodeURIComponent(url.pathname.slice(read.length));
          if (request.headers.has("Authorization")) authorizedReads.push(name);
          const body = objects.get(name);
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
        "list-tab": {
          ...tested,
          exit: 0,
          held: true,
          totals: [["3", "passed"]],
          failed_tests: [],
        },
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

  /**
   * Starts the harness in DIR with the stand-in kubectl answering CONDITIONS for the Job: each true
   * condition as <type> or <type>:<reason>, which the stand-in prints as kubectl renders the
   * harness's jsonpath, the reason only where that jsonpath reads one, and empty where CONDITIONS
   * names none. With refuseCreate the stand-in's create answers no name and exits 1. With
   * withoutSetsid the harness runs on a PATH of the stand-in and links to the programs it runs,
   * setsid left out. With dryRun the harness is given --dry-run, with rows that row list in place
   * of the one row list-tab, and with controlCommit --control-commit. The metadata server answers a
   * token, so a harness that would send one to the Storage emulator has one to send.
   */
  function startHarness(
    dir: string,
    conditions: string,
    options: {
      refuseCreate?: boolean;
      withoutSetsid?: boolean;
      dryRun?: boolean;
      rows?: readonly object[];
      controlCommit?: string;
    } = {}
  ): Started {
    const bin = join(dir, "bin");
    mkdirSync(bin);
    writeFileSync(
      join(bin, "kubectl"),
      `#!/bin/sh
printf '%s\\n' "$*" >> "$FAKE_KUBECTL_CALLS"
case " $* " in
  *" auth can-i "*) echo yes ;;
  *" create "*) [ -z "$FAKE_KUBECTL_REFUSE_CREATE" ] || exit 1; printf '%s' "$FAKE_KUBECTL_JOB" ;;
  *" get job $FAKE_KUBECTL_JOB -o "*)
    for condition in $FAKE_KUBECTL_CONDITIONS; do
      type=\${condition%%:*}
      case " $* " in
        *"{.reason}"*) reason=\${condition#"$type"}; printf '%s:%s ' "$type" "\${reason#:}" ;;
        *) printf '%s ' "$type" ;;
      esac
    done
    ;;
esac
`,
      { mode: 0o755 }
    );
    let path = `${bin}:${process.env.PATH ?? ""}`;
    if (options.withoutSetsid) {
      const tools = join(dir, "tools");
      mkdirSync(tools);
      for (const [name, target] of programPaths) {
        if (target === null) throw new Error(`this host has no ${name}`);
        symlinkSync(target, join(tools, name));
      }
      path = `${bin}:${tools}`;
    }
    const rows = join(dir, "rows.json");
    const list = options.rows ?? [{ label: "list-tab", spec: "textarea-list-tab.e2e.ts" }];
    writeFileSync(rows, JSON.stringify(list));
    const port = server?.port;
    if (port === undefined) throw new Error("the server did not start");
    const run = Bun.spawn(
      [
        bash,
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
        ...(options.dryRun ? ["--dry-run"] : []),
        ...(options.controlCommit ? ["--control-commit", options.controlCommit] : []),
      ],
      {
        env: {
          ...process.env,
          PATH: path,
          GCE_METADATA_HOST: `127.0.0.1:${port}`,
          STORAGE_EMULATOR_HOST: `http://127.0.0.1:${port}`,
          DISPATCH_BROWSER_ROWS_POLL_SECONDS: "1",
          FAKE_KUBECTL_CALLS: join(dir, "kubectl-calls"),
          FAKE_KUBECTL_JOB: job,
          FAKE_KUBECTL_CONDITIONS: conditions,
          FAKE_KUBECTL_REFUSE_CREATE: options.refuseCreate ? "1" : "",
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
  // Every delete the harness asked kubectl for, by the Job's name or by its run's label.
  const deletes = (dir: string) =>
    calls(dir).filter((call) => call.startsWith(`-n ${namespace} delete `));
  const deleteByName = `-n ${namespace} delete job ${job} --cascade=foreground --ignore-not-found`;

  // The control: without it, a harness that exits 2 on every run, or deletes the Job on every
  // run, would pass the rows below.
  harnessHost.test(
    "a run whose every check holds exits 0 and leaves the Job to its TTL",
    async () => {
      const dir = scratch();
      objects = new Map([
        [results, resultsJson()],
        [logs, archive],
      ]);
      const { code, out } = await finished(startHarness(dir, "Complete "));
      expect(code, out).toBe(0);
      expect(out).toContain("verdict: pass");
      expect(deletes(dir), out).toEqual([]);
    }
  );

  harnessHost.test(
    "a run in which a row did not hold exits 1 and leaves the Job to its TTL",
    async () => {
      const dir = scratch();
      const failed = {
        exit: 1,
        held: false,
        totals: [["1", "failed"]],
        failed_tests: [failedTitle],
      };
      objects = new Map([
        [results, resultsJson({ rows: { "list-tab": { ...tested, ...failed } }, verdict: "fail" })],
        [logs, archive],
      ]);
      const { code, out } = await finished(startHarness(dir, "Complete "));
      expect(code, out).toBe(1);
      expect(out).toContain(`    failed: ${failedTitle}`);
      expect(out).toContain("verdict: fail");
      expect(out).not.toContain("not proved");
      expect(deletes(dir), out).toEqual([]);
    }
  );

  // A title as the tested commit may write it: OSC 52, which writes the clipboard, an OSC 8 link
  // closed by ST, and the 8-bit OSC and CSI.
  harnessHost.test("the verdict prints a failed title with no terminal control", async () => {
    const dir = scratch();
    const title = `${failedTitle}\u001b]52;c;Y2xpcGJvYXJk\u0007\u001b]8;;https://example.invalid/\u001b\\ link\u001b]8;;\u001b\\\u009d0;x\u009c\u009b2J`;
    const failed = { exit: 1, held: false, totals: [["1", "failed"]], failed_tests: [title] };
    objects = new Map([
      [results, resultsJson({ rows: { "list-tab": { ...tested, ...failed } }, verdict: "fail" })],
      [logs, archive],
    ]);
    const { code, out } = await finished(startHarness(dir, "Complete "));
    expect(code, out).toBe(1);
    expect(out).toContain(`    failed: ${failedTitle} link\n`);
    expect([...out].filter((char) => /\p{Cc}/u.test(char) && char !== "\n")).toEqual([]);
  });

  harnessHost.test("a run whose logs archive is missing exits 2", async () => {
    const dir = scratch();
    objects = new Map([[results, resultsJson()]]);
    const { code, out } = await finished(startHarness(dir, "Complete "));
    expect(code, out).toBe(2);
    expect(out).toContain("not proved: the logs archive could not be read");
  });

  harnessHost.test(
    "a run whose logs archive does not match results.json's digest exits 2",
    async () => {
      const dir = scratch();
      objects = new Map([
        [results, resultsJson()],
        [logs, "another archive"],
      ]);
      const { code, out } = await finished(startHarness(dir, "Complete "));
      expect(code, out).toBe(2);
      expect(out).toContain("not proved: the logs archive does not match");
    }
  );

  // A failed upload of the logs, as the program records it: the failure and exit 1, and neither a
  // verdict nor an artifact. The bucket holds no archive.
  harnessHost.test("a run whose logs were not published exits 2", async () => {
    const dir = scratch();
    objects = new Map([
      [
        results,
        resultsJson({
          failure: "publishing the logs failed: HTTP Error 503: Service Unavailable",
          exit: 1,
          verdict: undefined,
          artifact: undefined,
        }),
      ],
    ]);
    const { code, out } = await finished(startHarness(dir, "Failed "));
    expect(code, out).toBe(2);
    expect(out).toContain(
      "not proved: the Job reached no verdict: exit 1, failure: publishing the logs failed"
    );
    expect(out).toContain("verdict: none");
    expect(out).toContain("not proved: the logs archive could not be read");
  });

  harnessHost.test("a run whose results.json is of another commit exits 2", async () => {
    const dir = scratch();
    objects = new Map([
      [results, resultsJson({ commit: "fedcba9876543210fedcba9876543210fedcba98" })],
      [logs, archive],
    ]);
    const { code, out } = await finished(startHarness(dir, "Complete "));
    expect(code, out).toBe(2);
    expect(out).toContain("not of this run's");
  });

  harnessHost.test("a run whose results.json holds other rows exits 2", async () => {
    const dir = scratch();
    const held = { exit: 0, held: true, totals: [["3", "passed"]], failed_tests: [] };
    objects = new Map([
      [
        results,
        resultsJson({ rows: { "list-tab": { ...tested, grep: "Tab on a list line", ...held } } }),
      ],
      [logs, archive],
    ]);
    const { code, out } = await finished(startHarness(dir, "Complete "));
    expect(code, out).toBe(2);
    expect(out).toContain("not proved: results.json's rows are not this run's rows");
  });

  // A run with a negative control: the head's row, and the control client's row, whose failed
  // test failed first at the assertion its fail_at names.
  const controlCommit = "456789abcdef0123456789abcdef0123456789ab";
  const passed = { exit: 0, held: true, totals: [["3", "passed"]], failed_tests: [] };
  const controlHeld = {
    ...negativeControl,
    exit: 1,
    held: true,
    totals: [["1", "failed"]],
    failed_tests: [failedTitle],
  };
  for (const [what, change, control, exit] of [
    ["whose control row held at its fail_at exits 0", {}, {}, 0],
    ["with another control commit in results.json exits 2", { control_commit: commit }, {}, 2],
    ["with another fail_at in results.json's control row exits 2", {}, { fail_at: "e2e/" }, 2],
  ] as const) {
    harnessHost.test(`a run ${what}`, async () => {
      const dir = scratch();
      const rows = {
        "list-tab": { ...tested, ...passed },
        "list-tab-control": { ...controlHeld, ...control },
      };
      objects = new Map([
        [results, resultsJson({ control_commit: controlCommit, rows, ...change })],
        [logs, archive],
      ]);
      const list = [{ label: "list-tab", spec: tested.spec }, negativeControl];
      const { code, out } = await finished(
        startHarness(dir, "Complete ", { rows: list, controlCommit })
      );
      expect(code, out).toBe(exit);
    });
  }

  // The stand-in's Job has failed, so a harness that created one would exit 2 at once as well.
  for (const [what, row] of [
    ["an expect-fail row with no fail_at", { ...negativeControl, fail_at: null }],
    ["an expect-fail row whose fail_at does not compile", { ...negativeControl, fail_at: "(" }],
    ["an expect-pass row with a fail_at", { ...tested, fail_at: negativeControl.fail_at }],
  ] as const) {
    harnessHost.test(`${what} is refused before any Job is created`, async () => {
      const dir = scratch();
      objects = new Map();
      const { code, out } = await finished(
        startHarness(dir, "Failed ", { rows: [row], controlCommit })
      );
      expect(code, out).toBe(2);
      expect(calls(dir), out).toEqual([]);
    });
  }

  harnessHost.test(
    "a Job that fails without complete results is deleted and the run exits 2",
    async () => {
      const dir = scratch();
      objects = new Map([[results, resultsJson({ complete: false })]]);
      const { code, out } = await finished(startHarness(dir, "FailureTarget Failed "));
      expect(code, out).toBe(2);
      expect(out).toContain("the Job failed and left no complete results");
      expect(deletes(dir), out).toEqual([deleteByName]);
    }
  );

  harnessHost.test(
    "a Job that fails at its deadline without complete results is deleted and the run exits 3",
    async () => {
      const dir = scratch();
      objects = new Map([[results, resultsJson({ complete: false })]]);
      const conditions = "FailureTarget:DeadlineExceeded Failed:DeadlineExceeded ";
      const { code, out } = await finished(startHarness(dir, conditions));
      expect(code, out).toBe(3);
      expect(out).toContain("the Job reached its deadline and left no complete results");
      expect(deletes(dir), out).toEqual([deleteByName]);
    }
  );

  harnessHost.test("the harness sends the Storage emulator no credential", async () => {
    const dir = scratch();
    objects = new Map([
      [results, resultsJson()],
      [logs, archive],
    ]);
    authorizedReads = [];
    const { code, out } = await finished(startHarness(dir, "Complete "));
    expect(code, out).toBe(0);
    expect(authorizedReads, out).toEqual([]);
  });

  harnessHost.test(
    "a create whose answer never came deletes the Job by the run's label and the run exits 2",
    async () => {
      const dir = scratch();
      objects = new Map();
      const { code, out } = await finished(startHarness(dir, "", { refuseCreate: true }));
      expect(code, out).toBe(2);
      expect(out).toContain("kubectl did not create the Job");
      const manifest = JSON.parse(readFileSync(join(dir, "out", "job.json"), "utf8"));
      const label = manifest.metadata.labels["dispatch-browser-rows-run"];
      expect(label, out).toMatch(/^[0-9a-f]{8}$/);
      expect(deletes(dir), out).toEqual([
        `-n ${namespace} delete job -l dispatch-browser-rows-run=${label} --cascade=foreground --ignore-not-found`,
      ]);
    }
  );

  harnessHost.test("a TERM during the wait deletes the Job and the run exits 143", async () => {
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
    expect(deletes(dir), out).toEqual([deleteByName]);
  });

  // Complete results wait in the bucket, so only the missing setsid can stop the run.
  setsidlessHost.test("a host without setsid is refused before the Job is created", async () => {
    const dir = scratch();
    objects = new Map([
      [results, resultsJson()],
      [logs, archive],
    ]);
    const { code, out } = await finished(startHarness(dir, "Complete ", { withoutSetsid: true }));
    expect(code, out).toBe(2);
    expect(out).toContain("dispatch-browser-rows-job: no setsid on PATH");
    expect(calls(dir), out).toEqual([]);
  });

  setsidlessHost.test(
    "a dry run on a host without setsid validates the manifest and creates no Job",
    async () => {
      const dir = scratch();
      objects = new Map();
      const { code, out } = await finished(
        startHarness(dir, "", { withoutSetsid: true, dryRun: true })
      );
      expect(code, out).toBe(0);
      expect(calls(dir), out).toEqual([
        `-n ${namespace} auth can-i create jobs`,
        `-n ${namespace} create --dry-run=server -f ${join(dir, "out", "job.json")}`,
      ]);
    }
  );
});
