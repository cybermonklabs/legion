import { expect } from "bun:test";
import { existsSync, mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { libRowBoundMs, rowWaits } from "./row-waits";

// scripts/e2e/dispatch-spec-job.sh renders one Job, creates it, waits for its end and reads its
// report back from Cloud Storage. Each row runs the whole script with its normal arguments against
// two python3 stand-ins first on its PATH, and checks what a caller of the script sees: its exit
// status and lines, the environment of the Job's container in the manifest it created, and the
// calls it made.
//   - kubectl answers the gate's two `auth can-i`, the create, whose manifest it keeps, the wait's
//     `get job` (a started Job that completed) and the cleanup's delete, and refuses any other call.
//   - curl answers the metadata server's token, and the report object's metadata and bytes: a
//     tarball the row builds with run.txt (Playwright's exit status), rows.txt, job.log and the
//     JSON report Playwright writes.
// DISPATCH_SPEC_JOB_SCRIPT names another copy of the script to run, such as an older commit's.
const script =
  process.env.DISPATCH_SPEC_JOB_SCRIPT || join(import.meta.dir, "..", "dispatch-spec-job.sh");
const scratch = temporaryDirectories("dispatch-spec-job");
// A row's run of the script is killed at the end of the row's waits (lib/row-waits.ts), so a run
// that hangs fails with its output.
const waits = rowWaits(libRowBoundMs);
const host = hostGate({ programs: ["bash", "python3", "jq", "tar", "gzip", "setsid"] });
const bash = hostTool("bash") ?? "bash";
const python = hostTool("python3") ?? "python3";
const tar = hostTool("tar") ?? "tar";
const realJq = hostTool("jq");

const commit = "0123456789abcdef0123456789abcdef01234567";
const client = "2dcdc1fc374ac81ef626755519de2fc1f4b8cfa2";
const base = "fedcba9876543210fedcba9876543210fedcba98";
const args = [
  "--image",
  `example.com/ci@sha256:${"0".repeat(64)}`,
  "--spec",
  "packages/dispatch/e2e/textarea-list-tab.e2e.ts",
  "--commit",
  commit,
  "--namespace",
  "spec-test",
  "--node-selector",
  "example.com/class=stand-in",
  "--storage-class",
  "stand-in-scratch",
  "--out",
  "gs://example-bucket/spec-test",
];
const standInToken = "stand-in-token";

const kubectlDouble = String.raw`#!${python}
import json
import os
import re
import shutil
import sys

RECORDS = os.environ["SPEC_TEST_RECORDS"]
JOB = "dispatch-spec-x7k2p"
CREATE = ["create", "-o", "jsonpath={.metadata.name} {.metadata.uid}", "-f"]
STATE = 'jsonpath={.spec.suspend}|{.status.startTime}|{range .status.conditions[?(@.status=="True")]}{.type}:{.reason} {end}'
argv = sys.argv[1:]
call = {"argv": argv}


def record():
    with open(os.path.join(RECORDS, "kubectl.jsonl"), "a") as handle:
        handle.write(json.dumps(call) + "\n")


words = argv[2:] if argv[:2] == ["-n", "spec-test"] else None
if words in (["auth", "can-i", "create", "jobs"], ["auth", "can-i", "delete", "jobs"]):
    call["verb"] = "auth"
    record()
    print("yes")
elif words is not None and len(words) == 5 and words[:4] == CREATE:
    shutil.copyfile(words[4], os.path.join(RECORDS, "manifest.yaml"))
    with open(words[4]) as handle:
        found = re.search(r'^\s*dispatch-spec-run:\s*"([0-9a-f]{8})"\s*$', handle.read(), re.M)
    call.update(verb="create", run=found.group(1) if found else None)
    record()
    sys.stdout.write("%s 00000000-0000-4000-8000-000000000000" % JOB)
elif words == ["get", "job", JOB, "-o", STATE]:
    call["verb"] = "get"
    record()
    sys.stdout.write("false|2026-12-18T00:00:00Z|Complete:Completed ")
elif words == ["delete", "job", JOB, "--ignore-not-found"]:
    call["verb"] = "delete"
    record()
    print('job.batch "%s" deleted' % JOB)
else:
    call["refused"] = "no answer for this call"
    record()
    sys.stderr.write("stand-in kubectl: no answer for %s\n" % " ".join(argv))
    sys.exit(1)
`;

const curlDouble = String.raw`#!${python}
import json
import os
import re
import shutil
import sys
import urllib.parse

RECORDS = os.environ["SPEC_TEST_RECORDS"]
TOKEN_URL = "http://%s/computeMetadata/v1/instance/service-accounts/default/token" % os.environ["GCE_METADATA_HOST"]
STORAGE = "https://storage.googleapis.com/storage/v1/b/example-bucket/o/"
OBJECT = re.compile(r"spec-test/([0-9a-f]{8})/report\.tgz")
GENERATION = "1734480000000001"
call = {"argv": sys.argv[1:]}


def record():
    with open(os.path.join(RECORDS, "curl.jsonl"), "a") as handle:
        handle.write(json.dumps(call) + "\n")


def refuse(reason):
    call["refused"] = reason
    record()
    sys.stderr.write("stand-in curl: %s\n" % reason)
    sys.exit(2)


out, url, argv = None, None, sys.argv[1:]
i = 0
while i < len(argv):
    word = argv[i]
    if word in ("-sS", "-f"):
        i += 1
    elif word in ("-o", "-H", "--max-filesize") and i + 1 < len(argv):
        if word == "-o":
            out = argv[i + 1]
        i += 2
    elif word.startswith("-") or url is not None:
        refuse("no argument %s here" % word)
    else:
        url = word
        i += 1
if url == TOKEN_URL:
    record()
    print(json.dumps({"access_token": os.environ["SPEC_TEST_TOKEN"]}))
    sys.exit(0)
if url is None or not url.startswith(STORAGE):
    refuse("no answer for %s" % url)
encoded, mark, query = url[len(STORAGE):].partition("?")
found = OBJECT.fullmatch(urllib.parse.unquote(encoded))
if "/" in encoded or found is None:
    refuse("no object %s here" % url)
call["run"] = found.group(1)
report = os.environ["SPEC_TEST_REPORT"]
if not mark and out not in (None, "-"):
    with open(out, "w") as handle:
        json.dump({"generation": GENERATION, "size": str(os.path.getsize(report))}, handle)
elif query == "alt=media&generation=" + GENERATION and out == "-":
    with open(report, "rb") as source:
        shutil.copyfileobj(source, sys.stdout.buffer)
else:
    refuse("no read %s here" % url)
record()
`;

// What Playwright writes for a failed assertion, as its JSON report holds it: `Error: ` and the
// message the assertion names, a blank line, the matcher's line in the colours of a terminal, and
// the quoted code and the stack after them.
const esc = "\u001b";
const matcher = `${esc}[2mexpect(${esc}[22m${esc}[31mlocator${esc}[39m${esc}[2m).${esc}[22mtoHaveValue${esc}[2m(${esc}[22m${esc}[32mexpected${esc}[39m${esc}[2m)${esc}[22m failed`;
const message = "the comment box writes the bullet the newline key adds";
const asserted = `Error: ${message}\n\n${matcher}\n\nLocator: getByRole('textbox')\nExpected: "- a\\n- "\nReceived: "- a\\n"\n\n  136 |   await page.keyboard.press("Enter");\n    at /scratch/src/packages/dispatch/e2e/textarea-list-tab.e2e.ts:137:5`;
const setupAssertion = `Error: ${matcher.replace("toHaveValue", "toBeVisible")}\n\nLocator: getByRole('textbox')`;
const timedOut = "Test timeout of 30000ms exceeded.";
const held = `^Error: ${message}$`;

interface Result {
  status: string;
  errors: { message: string }[];
}
interface ReportRow {
  title: string;
  line: number;
  outcome: string;
  results: Result[];
}
const failedAt = (text: string): Result[] => [{ status: "failed", errors: [{ message: text }] }];
const passed: Result[] = [{ status: "passed", errors: [] }];
const row = (title: string, line: number, outcome: string, results: Result[]): ReportRow => ({
  title,
  line,
  outcome,
  results,
});
const threeFailed = [
  row("bullet list keys", 137, "unexpected", failedAt(asserted)),
  row("numbered list keys", 160, "unexpected", failedAt(asserted)),
  row("task list keys", 183, "unexpected", failedAt(asserted)),
];

interface Run {
  exit: number | null;
  stdout: string;
  stderr: string;
  lines: string[];
  env: Record<string, string> | undefined;
  calls: { argv: string[]; verb?: string; run?: string | null; refused?: string }[];
}

function jsonLines<T>(path: string): T[] {
  if (!existsSync(path)) return [];
  return readFileSync(path, "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line) as T);
}

/** One run of the script with ARGS after the common ones, the stand-in storage serving a report of
 *  REPORT's rows with Playwright's exit status, where the row gives one. */
function runScript(
  id: string,
  extra: string[],
  report?: { status: number; rows: ReportRow[] }
): Run {
  const dir = scratch(id);
  const bin = join(dir, "bin");
  const records = join(dir, "records");
  const reportDir = join(dir, "report");
  for (const made of [bin, join(dir, "home"), join(dir, "tmp"), records, reportDir]) {
    mkdirSync(made);
  }
  if (realJq !== null) symlinkSync(realJq, join(bin, "jq"));
  writeFileSync(join(bin, "kubectl"), kubectlDouble, { mode: 0o755 });
  writeFileSync(join(bin, "curl"), curlDouble, { mode: 0o755 });
  const tarball = join(dir, "report.tgz");
  if (report !== undefined) {
    writeFileSync(join(reportDir, "run.txt"), `run=stand-in\nplaywright_status=${report.status}\n`);
    writeFileSync(join(reportDir, "rows.txt"), "the rows of the stand-in report\n");
    writeFileSync(join(reportDir, "job.log"), "the log of the stand-in Job\n");
    const file = "textarea-list-tab.e2e.ts";
    const specs = report.rows.map((each) => ({
      title: each.title,
      file,
      line: each.line,
      column: 3,
      tests: [{ projectName: "chromium", status: each.outcome, results: each.results }],
    }));
    const suite = { title: "comment", file, line: 12, column: 0, specs };
    writeFileSync(
      join(reportDir, "report.json"),
      JSON.stringify({
        suites: [{ title: file, file, line: 0, column: 0, specs: [], suites: [suite] }],
        errors: [],
        stats: {},
      })
    );
    const packed = Bun.spawnSync([tar, "-C", reportDir, "-czf", tarball, "."]);
    expect(packed.exitCode, packed.stderr.toString()).toBe(0);
  }
  const run = Bun.spawnSync([bash, script, ...args, ...extra], {
    cwd: dir,
    env: {
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      HOME: join(dir, "home"),
      TMPDIR: join(dir, "tmp"),
      GCE_METADATA_HOST: "metadata.spec-test.test",
      SPEC_TEST_RECORDS: records,
      SPEC_TEST_REPORT: tarball,
      SPEC_TEST_TOKEN: standInToken,
    },
    stdout: "pipe",
    stderr: "pipe",
    // The end is SIGKILL: the script traps TERM, and bash runs that trap only once its foreground
    // command ends. spawnSync takes whole milliseconds, and reads 0 as no bound at all.
    timeout: Math.max(1, Math.floor(waits.end() - performance.now())),
    killSignal: "SIGKILL",
  });
  const stdout = run.stdout.toString();
  const manifestPath = join(records, "manifest.yaml");
  let env: Record<string, string> | undefined;
  if (existsSync(manifestPath)) {
    const manifest = Bun.YAML.parse(readFileSync(manifestPath, "utf8")) as {
      spec: { template: { spec: { containers: { env: { name: string; value: string }[] }[] } } };
    };
    env = Object.fromEntries(
      manifest.spec.template.spec.containers[0]?.env.map((each) => [each.name, each.value]) ?? []
    );
  }
  const calls = [
    ...jsonLines<Run["calls"][number]>(join(records, "kubectl.jsonl")),
    ...jsonLines<Run["calls"][number]>(join(records, "curl.jsonl")),
  ];
  return {
    exit: run.exitCode,
    stdout,
    stderr: run.stderr.toString(),
    lines: stdout.split("\n"),
    env,
    calls,
  };
}

/** A run that created its Job, read its report back from the run it created, and deleted the Job,
 *  with no call a stand-in refused. */
function expectWholeRun(run: Run): void {
  const created = run.calls.find((call) => call.verb === "create")?.run;
  expect({
    ended: run.exit === null ? `no end by the row's end: ${run.stderr}` : true,
    refused: run.calls.filter((call) => call.refused !== undefined),
    created: typeof created === "string",
    readsOfOtherRuns: run.calls.filter((call) => call.run !== undefined && call.run !== created),
    deleted: run.calls.some((call) => call.verb === "delete"),
    last: run.stdout.trimEnd().split("\n").at(-1),
  }).toEqual({
    ended: true,
    refused: [],
    created: true,
    readsOfOtherRuns: [],
    deleted: true,
    last: `dispatch-spec-job: exit ${run.exit}`,
  });
}

/** A run the script refused before it called kubectl: exit 2, the refusal naming REASON. */
function expectRefused(run: Run, reason: RegExp): void {
  expect({
    exit: run.exit,
    refusal: reason.test(run.stderr.split("\n")[0] ?? ""),
    calls: run.calls,
  }).toEqual({ exit: 2, refusal: true, calls: [] });
}

/** The lines of the negative control's verdict for each row of the report, by its place and
 *  title: `ok` or `AGAINST`. */
function controlLines(run: Run): Record<string, string> {
  const found: Record<string, string> = {};
  for (const line of run.lines) {
    const match =
      /^(ok|AGAINST) +\[chromium\] textarea-list-tab\.e2e\.ts:(\d+) comment › ([^:]+):/.exec(line);
    if (match) found[`${match[2]} ${match[3]}`] = match[1] as string;
  }
  return found;
}

host.test(
  "g1: --grep hands the Job's container the regex as DSJ_GREP, each $ doubled against Kubernetes's expansion of an env value, and the run names it",
  () => {
    const regex = "comment: (bullet|numbered|task) list keys$";
    const run = runScript("g1", ["--grep", regex], {
      status: 0,
      rows: [row("bullet list keys", 137, "expected", passed)],
    });
    expectWholeRun(run);
    expect({
      exit: run.exit,
      grep: run.env?.["DSJ_GREP"],
      named: run.lines.includes(`grep:          ${regex}`),
    }).toEqual({ exit: 0, grep: "comment: (bullet|numbered|task) list keys$$", named: true });
  }
);

host.test(
  "p1: --project hands the Job's container the project as DSJ_PROJECT, chromium where none is given",
  () => {
    const report = { status: 0, rows: [row("bullet list keys", 137, "expected", passed)] };
    const plain = runScript("p1-plain", [], report);
    const stub = runScript("p1-stub", ["--project", "stub"], report);
    expectWholeRun(plain);
    expectWholeRun(stub);
    expect({
      plain: plain.env?.["DSJ_PROJECT"],
      stub: stub.env?.["DSJ_PROJECT"],
      named: stub.lines.includes("project:       stub"),
    }).toEqual({ plain: "chromium", stub: "stub", named: true });
  }
);

host.test(
  "c1: --client hands the Job's container that commit as DSJ_CLIENT beside --merge-main's tree, and the run names it",
  () => {
    const run = runScript("c1", ["--merge-main", "--client", client], {
      status: 1,
      rows: threeFailed,
    });
    expectWholeRun(run);
    expect({
      exit: run.exit,
      client: run.env?.["DSJ_CLIENT"],
      mode: run.env?.["DSJ_MODE"],
      named: run.lines.some((line) =>
        line.startsWith(`client:        the web client of ${client}`)
      ),
    }).toEqual({ exit: 1, client, mode: "merge-main", named: true });
  }
);

host.test(
  "c2: --client with --base, with --commit's own commit or with a stub project is refused before any call of kubectl",
  () => {
    expectRefused(
      runScript("c2-base", ["--client", client, "--base", base]),
      /--client and --base/
    );
    expectRefused(runScript("c2-commit", ["--client", commit]), /--client is --commit/);
    expectRefused(
      runScript("c2-stub", ["--client", client, "--project", "stub-phone"]),
      /--client with the project stub-phone/
    );
  }
);

host.test(
  "e1: --expect-fail holds where Playwright exited 1 and each failed row failed first at an assertion whose first line the regex matches: exit 0",
  () => {
    const rows = [...threeFailed, row("ordered list keys", 206, "expected", passed)];
    const run = runScript("e1", ["--client", client, "--expect-fail", held], { status: 1, rows });
    expectWholeRun(run);
    expect({
      exit: run.exit,
      rows: controlLines(run),
      held: run.lines.some((line) => line.startsWith("the negative control held:")),
    }).toEqual({
      exit: 0,
      rows: {
        "137 bullet list keys": "ok",
        "160 numbered list keys": "ok",
        "183 task list keys": "ok",
        "206 ordered list keys": "ok",
      },
      held: true,
    });
  }
);

host.test(
  "e2: --expect-fail does not hold where the regex matches no failed row's first error: exit 1",
  () => {
    const run = runScript("e2", ["--expect-fail", "^Error: no row fails here$"], {
      status: 1,
      rows: threeFailed,
    });
    expectWholeRun(run);
    expect({ exit: run.exit, rows: controlLines(run) }).toEqual({
      exit: 1,
      rows: {
        "137 bullet list keys": "AGAINST",
        "160 numbered list keys": "AGAINST",
        "183 task list keys": "AGAINST",
      },
    });
  }
);

host.test(
  "e3: --expect-fail does not hold where a failed row failed first at no assertion, or at an assertion before the one the regex names: exit 1",
  () => {
    const rows = [
      ...threeFailed,
      row("slow list keys", 206, "unexpected", failedAt(timedOut)),
      row("setup list keys", 229, "unexpected", failedAt(setupAssertion)),
    ];
    const run = runScript("e3", ["--expect-fail", held], { status: 1, rows });
    expectWholeRun(run);
    expect({ exit: run.exit, rows: controlLines(run) }).toEqual({
      exit: 1,
      rows: {
        "137 bullet list keys": "ok",
        "160 numbered list keys": "ok",
        "183 task list keys": "ok",
        "206 slow list keys": "AGAINST",
        "229 setup list keys": "AGAINST",
      },
    });
  }
);

host.test(
  "e4: --expect-fail does not hold where a row was interrupted, skipped, flaky or not run: exit 1",
  () => {
    const rows = [
      ...threeFailed,
      row("interrupted list keys", 206, "skipped", [{ status: "interrupted", errors: [] }]),
      row("skipped list keys", 229, "skipped", [{ status: "skipped", errors: [] }]),
      row("flaky list keys", 252, "flaky", [...failedAt(asserted), ...passed]),
      row("unrun list keys", 275, "skipped", []),
    ];
    const run = runScript("e4", ["--expect-fail", held], { status: 1, rows });
    expectWholeRun(run);
    expect({ exit: run.exit, rows: controlLines(run) }).toEqual({
      exit: 1,
      rows: {
        "137 bullet list keys": "ok",
        "160 numbered list keys": "ok",
        "183 task list keys": "ok",
        "206 interrupted list keys": "AGAINST",
        "229 skipped list keys": "AGAINST",
        "252 flaky list keys": "AGAINST",
        "275 unrun list keys": "AGAINST",
      },
    });
  }
);

host.test("e5: --expect-fail does not hold where Playwright exited 0: exit 1", () => {
  const run = runScript("e5", ["--expect-fail", held], {
    status: 0,
    rows: [row("bullet list keys", 137, "expected", passed)],
  });
  expectWholeRun(run);
  expect({
    exit: run.exit,
    against: run.lines.includes("AGAINST Playwright exited 0, not 1"),
  }).toEqual({ exit: 1, against: true });
});

host.test(
  "e6: --expect-fail over a report of no row exits 2, and a regular expression jq does not read is refused before any call of kubectl",
  () => {
    const empty = runScript("e6-empty", ["--expect-fail", held], { status: 1, rows: [] });
    expectWholeRun(empty);
    expect({
      exit: empty.exit,
      nothingRan: empty.lines.some((line) => line.includes("with no row in its report")),
      named: empty.lines.some((line) => line.startsWith("expect fail:   ")),
    }).toEqual({ exit: 2, nothingRan: true, named: true });
    expectRefused(
      runScript("e6-regex", ["--expect-fail", "("]),
      /--expect-fail \[\(\] is no regular expression/
    );
  }
);
