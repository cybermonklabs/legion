import { expect } from "bun:test";
import { existsSync, mkdirSync, readFileSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import {
  type TemporaryDirectoryMaker,
  temporaryDirectories,
} from "@legion/test-fixtures/temporary-directories";
import { libRowBoundMs, type RowWaits, rowWaits } from "./row-waits";

// The rig of the tests of scripts/e2e/dispatch-spec-job.sh: dispatch-spec-job.test.ts, its options,
// refusals, manifest and the commands of the Job's container, and dispatch-spec-job-verdict.test.ts,
// the negative control's verdict. scripts/e2e/dispatch-spec-job.sh renders one Job, creates it,
// waits for its end and reads its report back from Cloud Storage. Each run of the script here runs
// the whole script with its normal arguments against two python3 stand-ins first on its PATH, and
// answers what a caller of the script sees: its exit status and lines, the environment of the Job's
// container in the manifest it created, and the calls it made.
//   - kubectl answers the gate's two `auth can-i`, the create, whose manifest it keeps, the wait's
//     `get job` (a started Job that completed), the cleanup's delete and a dry run's server dry run,
//     and refuses any other call.
//   - curl answers the metadata server's token, and the report object's metadata and bytes: a
//     tarball the run builds with run.txt (Playwright's exit status), rows.txt, job.log and the
//     JSON report Playwright writes.
// DISPATCH_SPEC_JOB_SCRIPT names another copy of the script to run, such as an older commit's; its
// lib/ beside it holds the files it reads there.
const script =
  process.env.DISPATCH_SPEC_JOB_SCRIPT || join(import.meta.dir, "..", "dispatch-spec-job.sh");
/** The programs the rows run, which each test file's hostGate names. */
export const hostPrograms = ["bash", "python3", "jq", "tar", "gzip", "setsid", "sha256sum", "ls"];
export const bash = hostTool("bash") ?? "bash";
export const python = hostTool("python3") ?? "python3";
export const tar = hostTool("tar") ?? "tar";
export const realJq = hostTool("jq");
export const realLs = hostTool("ls") ?? "ls";

export const commit = "0123456789abcdef0123456789abcdef01234567";
export const client = "2dcdc1fc374ac81ef626755519de2fc1f4b8cfa2";
export const base = "fedcba9876543210fedcba9876543210fedcba98";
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
  "--label",
  "owner=spec-tester",
  "--label",
  "project=infra",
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
elif words is not None and len(words) == 6 and words[:3] == ["create", "--dry-run=server", "-f"] and words[4] == "-o":
    call["verb"] = "dry-run"
    record()
    print("admitted: job.batch/%s" % JOB)
    print("spec.managedBy: kueue.x-k8s.io/multikueue")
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

// What Playwright 1.64 writes for a failed assertion of a locator, as its JSON report holds it
// (formatMatcherMessage in playwright/lib/matchers/expect.js): `Error: ` and the message the
// assertion names, a blank line, the matcher's line in the colours of a terminal, the Locator,
// Expected and Received lines, `Timeout:` where the assertion waited out its timeout, an
// `Error: ` line where the wait ended on an error (a crashed or closed page, a box never found),
// the call log, and the quoted code and the stack after them.
export const esc = "\u001b";
export const matcher = `${esc}[2mexpect(${esc}[22m${esc}[31mlocator${esc}[39m${esc}[2m).${esc}[22mtoHaveValue${esc}[2m(${esc}[22m${esc}[32mexpected${esc}[39m${esc}[2m)${esc}[22m failed`;
export const message = "the comment box writes the bullet the newline key adds";
export const quoted = `\n  136 |   await page.keyboard.press("Enter");\n    at /scratch/src/packages/dispatch/e2e/textarea-list-tab.e2e.ts:137:5`;
export const locatorAssertion = (ended: {
  timeout?: true;
  error?: string;
  log?: string[];
}): string =>
  `Error: ${message}\n\n${matcher}\n\nLocator: getByRole('textbox')\nExpected: "- a\\n- "\nReceived: "- a\\n"\n` +
  (ended.timeout ? "Timeout: 15000ms\n" : "") +
  (ended.error === undefined ? "" : `Error: ${ended.error}\n`) +
  `\nCall log:\n  - Expect "toHaveValue" with timeout 15000ms\n${(ended.log ?? []).map((line) => `  - ${line}\n`).join("")}` +
  quoted;
export const asserted = locatorAssertion({ timeout: true });

export interface Result {
  status: string;
  errors: { message: string }[];
}
export interface ReportRow {
  title: string;
  line: number;
  /** Playwright's outcome of the test, its `status`; undefined writes a test with none. */
  outcome: string | undefined;
  results: Result[];
}
export const failedAt = (text: string): Result[] => [
  { status: "failed", errors: [{ message: text }] },
];
export const passed: Result[] = [{ status: "passed", errors: [] }];
export const row = (
  title: string,
  line: number,
  outcome: string | undefined,
  results: Result[]
): ReportRow => ({
  title,
  line,
  outcome,
  results,
});
export const threeFailed = [
  row("bullet list keys", 137, "unexpected", failedAt(asserted)),
  row("numbered list keys", 160, "unexpected", failedAt(asserted)),
  row("task list keys", 183, "unexpected", failedAt(asserted)),
];

export interface Run {
  exit: number | null;
  stdout: string;
  stderr: string;
  lines: string[];
  env: Record<string, string> | undefined;
  calls: { argv: string[]; verb?: string; run?: string | null; refused?: string }[];
}

export function jsonLines<T>(path: string): T[] {
  if (!existsSync(path)) return [];
  return readFileSync(path, "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line) as T);
}

/** One run of the script with ARGS after the common ones, in a directory of the row's and inside
 *  its waits, the stand-in storage serving a report of REPORT's rows with Playwright's exit status,
 *  where the row gives one. */
function runScriptIn(
  context: { scratch: TemporaryDirectoryMaker; waits: RowWaits },
  id: string,
  extra: string[],
  report?: { status: number; rows: ReportRow[] }
): Run {
  const dir = context.scratch(id);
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
    timeout: Math.max(1, Math.floor(context.waits.end() - performance.now())),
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
export function expectWholeRun(run: Run): void {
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
export function expectRefused(run: Run, reason: RegExp): void {
  expect({
    exit: run.exit,
    refusal: reason.test(run.stderr.split("\n")[0] ?? ""),
    calls: run.calls,
  }).toEqual({ exit: 2, refusal: true, calls: [] });
}

/** What a row of a test file of the script takes from the rig: its temporary directories, its
 *  waits, and a run of the script that takes both. Each test file calls it at its module scope, so
 *  the hooks those register are that file's. */
export function specJobRig(prefix: string) {
  const scratch = temporaryDirectories(prefix);
  // A row's run of the script is killed at the end of the row's waits (lib/row-waits.ts), so a run
  // that hangs fails with its output.
  const waits = rowWaits(libRowBoundMs);
  return {
    scratch,
    waits,
    runScript: (id: string, extra: string[], report?: { status: number; rows: ReportRow[] }) =>
      runScriptIn({ scratch, waits }, id, extra, report),
  };
}
