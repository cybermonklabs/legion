import { expect } from "bun:test";
import { createHash } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  readFileSync,
  realpathSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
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
//     `get job` (a started Job that completed), the cleanup's delete and a dry run's server dry run,
//     and refuses any other call.
//   - curl answers the metadata server's token, and the report object's metadata and bytes: a
//     tarball the row builds with run.txt (Playwright's exit status), rows.txt, job.log and the
//     JSON report Playwright writes.
// Row j1 runs the Job's own command, read from the manifest a dry run prints, with its scratch
// directory moved under the row's and stand-ins for git, curl, unzip, bun, go, node and ls, so it
// checks the commands the Job's container runs rather than the manifest's words.
// DISPATCH_SPEC_JOB_SCRIPT names another copy of the script to run, such as an older commit's.
const script =
  process.env.DISPATCH_SPEC_JOB_SCRIPT || join(import.meta.dir, "..", "dispatch-spec-job.sh");
const scratch = temporaryDirectories("dispatch-spec-job");
// A row's run of the script is killed at the end of the row's waits (lib/row-waits.ts), so a run
// that hangs fails with its output.
const waits = rowWaits(libRowBoundMs);
const host = hostGate({
  programs: ["bash", "python3", "jq", "tar", "gzip", "setsid", "sha256sum", "ls"],
});
const bash = hostTool("bash") ?? "bash";
const python = hostTool("python3") ?? "python3";
const tar = hostTool("tar") ?? "tar";
const realJq = hostTool("jq");
const realLs = hostTool("ls") ?? "ls";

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
const esc = "\u001b";
const matcher = `${esc}[2mexpect(${esc}[22m${esc}[31mlocator${esc}[39m${esc}[2m).${esc}[22mtoHaveValue${esc}[2m(${esc}[22m${esc}[32mexpected${esc}[39m${esc}[2m)${esc}[22m failed`;
const message = "the comment box writes the bullet the newline key adds";
const quoted = `\n  136 |   await page.keyboard.press("Enter");\n    at /scratch/src/packages/dispatch/e2e/textarea-list-tab.e2e.ts:137:5`;
const locatorAssertion = (ended: { timeout?: true; error?: string; log?: string[] }): string =>
  `Error: ${message}\n\n${matcher}\n\nLocator: getByRole('textbox')\nExpected: "- a\\n- "\nReceived: "- a\\n"\n` +
  (ended.timeout ? "Timeout: 15000ms\n" : "") +
  (ended.error === undefined ? "" : `Error: ${ended.error}\n`) +
  `\nCall log:\n  - Expect "toHaveValue" with timeout 15000ms\n${(ended.log ?? []).map((line) => `  - ${line}\n`).join("")}` +
  quoted;
const asserted = locatorAssertion({ timeout: true });
const valueAssertion = `Error: ${message}\n\n${esc}[2mexpect(${esc}[22m${esc}[31mreceived${esc}[39m${esc}[2m).${esc}[22mtoBe${esc}[2m(${esc}[22m${esc}[32mexpected${esc}[39m${esc}[2m) // Object.is equality${esc}[22m\n\nExpected: 2\nReceived: 1\n${quoted}`;
const thrown = `Error: ${message}\n    at openBox (/scratch/src/packages/dispatch/e2e/textarea-lists.ts:88:11)${quoted}`;
// What `expect.poll(…, { message })` writes when its value never matches: the message twice, as
// the poll and the matcher inside it each put it in front, then the matcher's line, the diff, and
// the call log of the poll's wait.
const pollAssertion = `Error: ${message}\n\n${message}\n\n${esc}[2mexpect(${esc}[22m${esc}[31mreceived${esc}[39m${esc}[2m).${esc}[22mtoMatchObject${esc}[2m(${esc}[22m${esc}[32mexpected${esc}[39m${esc}[2m)${esc}[22m\n\n- Expected  - 1\n+ Received  + 3\n\n  Object {\n-   "failed": Array [],\n+   "failed": Array [\n+     "shorter",\n+   ],\n  }\n\nCall Log:\n- Timeout 15000ms exceeded while waiting on the predicate\n${quoted}`;
const otherParagraphFirst = `Error: ${message}\n\nthe draft could not be read\n\nexpect(received).toBe(expected) // Object.is equality\n\nExpected: 2\nReceived: 1\n${quoted}`;
const setupAssertion = `Error: ${matcher.replace("toHaveValue", "toBeVisible")}\n\nLocator: getByRole('textbox')`;
const timedOut = "Test timeout of 30000ms exceeded.";
const held = `^Error: ${message}$`;

// Stand-ins for the programs the Job's command runs that would reach the network or build: each
// records its arguments and working directory as one JSON line, through python3, since jq reads an
// option such as --version among its positional arguments. bun's build:web writes the dist's
// index.html where it runs, and the Job's bunx is bun under that name.
const record = (file: string) =>
  `${python} -c 'import json, os, sys; print(json.dumps({"name": os.path.basename(sys.argv[1]), "argv": sys.argv[2:], "cwd": os.path.realpath("."), "webDist": os.environ.get("DISPATCH_E2E_SERVER_WEB_DIST")}))' "$0" "$@" >> "$SPEC_TEST_RECORDS/${file}"`;
const bunDouble = `#!${bash}
${record("bun.jsonl")}
if [ "$(basename "$0") $*" = "bun --version" ]; then echo 1.4.4; fi
if [ "$(basename "$0") $*" = "bun run build:web" ]; then mkdir -p web/dist && echo '<!doctype html>' > web/dist/index.html; fi
exit 0
`;
const gitDouble = `#!${bash}
${record("git.jsonl")}
dir=$PWD
if [ "$1" = -C ]; then dir=$2; shift 2; fi
while [ "$1" = -c ]; do shift 2; done
case "$1" in
  init) mkdir -p "\${!#}" ;;
  remote | config | fetch | status) ;;
  checkout) cp -R "$SPEC_TEST_TREE/." "$dir/" ;;
  rev-parse) echo 1111111111111111111111111111111111111111 ;;
  log) echo "commit 1111111111111111111111111111111111111111" ;;
  *) echo "stand-in git: no answer for $*" >&2; exit 1 ;;
esac
`;
const jobCurlDouble = `#!${bash}
out=""
url=""
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out=$2; shift 2 ;;
    -H | -X | --data-binary | --retry) shift 2 ;;
    -*) shift ;;
    *) url=$1; shift ;;
  esac
done
echo "$url" >> "$SPEC_TEST_RECORDS/curl.urls"
case "$url" in
  https://go.dev/dl/*) cp "$SPEC_TEST_GO_TARBALL" "$out" ;;
  https://github.com/oven-sh/bun/releases/*) echo "a stand-in of bun's zip" > "$out" ;;
  *computeMetadata*) printf '{"%s":"%s"}\\n' access_token stand-in ;;
  https://storage.googleapis.com/upload/*) echo '{"generation":"7"}' ;;
  *) echo "stand-in curl: no answer for $url" >&2; exit 22 ;;
esac
`;
const unzipDouble = `#!${bash}
mkdir -p "\${!#}/bun-linux-x64" && cp "$SPEC_TEST_BUN" "\${!#}/bun-linux-x64/bun" && chmod +x "\${!#}/bun-linux-x64/bun"
`;
const goDouble = `#!${bash}
echo "go $* in $(pwd -P)" >> "$SPEC_TEST_RECORDS/go.calls"
[ "$1" != version ] || echo "go version go1.27.3 linux/amd64"
`;
const nodeDouble = `#!${bash}
echo v26.13.0
`;
const lsDouble = `#!${bash}
if [ "$*" = /ms-playwright ]; then echo chromium-1234; else exec ${realLs} "$@"; fi
`;

interface Result {
  status: string;
  errors: { message: string }[];
}
interface ReportRow {
  title: string;
  line: number;
  /** Playwright's outcome of the test, its `status`; undefined writes a test with none. */
  outcome: string | undefined;
  results: Result[];
}
const failedAt = (text: string): Result[] => [{ status: "failed", errors: [{ message: text }] }];
const passed: Result[] = [{ status: "passed", errors: [] }];
const row = (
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

const verdictOf = (row137: string) =>
  `[chromium] textarea-list-tab.e2e.ts:137 comment › bullet list keys: ${row137}`;
const against = (why: string) => `AGAINST ${verdictOf(why)}`;
const ok = (why: string) => `ok      ${verdictOf(why)}`;

/** A negative control over one failed row, `bullet list keys` at line 137, of OUTCOME and RESULTS:
 *  the script's exit and that row's verdict line. */
function control(
  id: string,
  outcome: string | undefined,
  results: Result[]
): { exit: number | null; line: string | undefined } {
  const run = runScript(id, ["--expect-fail", held], {
    status: 1,
    rows: [row("bullet list keys", 137, outcome, results)],
  });
  expectWholeRun(run);
  return { exit: run.exit, line: run.lines.find((line) => line.includes(verdictOf(""))) };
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

host.test("w3a: --expect-fail does not hold where a row was interrupted: exit 1", () => {
  expect(control("w3a", "skipped", [{ status: "interrupted", errors: [] }])).toEqual({
    exit: 1,
    line: against("was interrupted"),
  });
});

host.test("w3b: --expect-fail does not hold where a row was skipped: exit 1", () => {
  expect(control("w3b", "skipped", [{ status: "skipped", errors: [] }])).toEqual({
    exit: 1,
    line: against("was skipped"),
  });
});

host.test("w3c: --expect-fail does not hold where a row did not run: exit 1", () => {
  expect(control("w3c", "skipped", [])).toEqual({ exit: 1, line: against("did not run") });
});

host.test("w3d: --expect-fail does not hold where a row was flaky: exit 1", () => {
  expect(control("w3d", "flaky", [...failedAt(asserted), ...passed])).toEqual({
    exit: 1,
    line: against("was flaky"),
  });
});

host.test(
  "w1a: --expect-fail does not hold where the page crashed before the named assertion read the box: exit 1",
  () => {
    const crashed = locatorAssertion({ error: "Page crashed", log: ["Page crashed"] });
    expect(control("w1a", "unexpected", failedAt(crashed))).toEqual({
      exit: 1,
      line: against(
        "failed first at an assertion that ended on an error, not on the value it waited for: Error: Page crashed"
      ),
    });
  }
);

host.test(
  "w1b: --expect-fail does not hold where the page crashed after the named assertion read the box, which leaves no Timeout line: exit 1",
  () => {
    const crashed = locatorAssertion({ log: ['unexpected value "- a\\n"', "Page crashed"] });
    expect(control("w1b", "unexpected", failedAt(crashed))).toEqual({
      exit: 1,
      line: against(
        `failed first at an assertion of a locator or page that ended before its timeout: Error: ${message}`
      ),
    });
  }
);

host.test(
  "w1c: --expect-fail does not hold where the page closed during the named assertion: exit 1",
  () => {
    const closed = locatorAssertion({ error: "Target page, context or browser has been closed" });
    expect(control("w1c", "unexpected", failedAt(closed))).toEqual({
      exit: 1,
      line: against(
        "failed first at an assertion that ended on an error, not on the value it waited for: Error: Target page, context or browser has been closed"
      ),
    });
  }
);

host.test(
  "w1d: --expect-fail does not hold where the named assertion waited out its timeout for a box it never found: exit 1",
  () => {
    const missing = locatorAssertion({ timeout: true, error: "element(s) not found" });
    expect(control("w1d", "unexpected", failedAt(missing))).toEqual({
      exit: 1,
      line: against(
        "failed first at an assertion that ended on an error, not on the value it waited for: Error: element(s) not found"
      ),
    });
  }
);

host.test(
  "w1e: --expect-fail holds where the named assertion of a locator waited out its timeout on the box's value, and names that timeout: exit 0",
  () => {
    expect(control("w1e", "unexpected", failedAt(asserted))).toEqual({
      exit: 0,
      line: ok(
        `failed first at an assertion the regex matches, having waited out its timeout (Timeout: 15000ms): Error: ${message}`
      ),
    });
  }
);

host.test(
  "w1f: --expect-fail holds where the named assertion is of a value, which waits for nothing: exit 0",
  () => {
    expect(control("w1f", "unexpected", failedAt(valueAssertion))).toEqual({
      exit: 0,
      line: ok(`failed first at an assertion the regex matches: Error: ${message}`),
    });
  }
);

host.test(
  "w2: --expect-fail does not hold where a failed row's first error is a thrown error whose first line the regex matches, with no matcher line: exit 1",
  () => {
    expect(control("w2", "unexpected", failedAt(thrown))).toEqual({
      exit: 1,
      line: against(`failed first at no assertion: Error: ${message}`),
    });
  }
);

host.test(
  "w5: --expect-fail does not hold where a row timed out after a soft assertion the regex matches: exit 1",
  () => {
    const softThenTimeout: Result[] = [
      { status: "timedOut", errors: [{ message: asserted }, { message: timedOut }] },
    ];
    expect(control("w5", "unexpected", softThenTimeout)).toEqual({
      exit: 1,
      line: against("failed, and its last result ended timedOut, not failed"),
    });
  }
);

host.test(
  "w6: --expect-fail does not hold where a failed row's last result failed with no error at all: exit 1",
  () => {
    expect(control("w6", "unexpected", [{ status: "failed", errors: [] }])).toEqual({
      exit: 1,
      line: against("failed with no error in the report"),
    });
  }
);

host.test(
  "w7: --expect-fail does not hold where a row's test carries no outcome, though its result failed at an assertion the regex matches: exit 1",
  () => {
    // The report is the tested tree's own Playwright's, which may write a test with no outcome or
    // one other than the four Playwright 1.64 writes; the script reads a missing one as `none`.
    expect(control("w7", undefined, failedAt(asserted))).toEqual({
      exit: 1,
      line: against("has the outcome none"),
    });
  }
);

host.test(
  "w8: --expect-fail holds where the named assertion is a poll's, whose message stands twice before the matcher's line: exit 0",
  () => {
    expect(control("w8", "unexpected", failedAt(pollAssertion))).toEqual({
      exit: 0,
      line: ok(`failed first at an assertion the regex matches: Error: ${message}`),
    });
  }
);

host.test(
  "w9: --expect-fail does not hold where a paragraph other than the named message stands between the message and a matcher's line: exit 1",
  () => {
    expect(control("w9", "unexpected", failedAt(otherParagraphFirst))).toEqual({
      exit: 1,
      line: against(`failed first at no assertion: Error: ${message}`),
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

interface Container {
  command: string[];
  args: string[];
  env: { name: string; value: string }[];
}

/** The Job's container in the manifest a dry run of the script prints with EXTRA. */
function dryRunContainer(id: string, extra: string[]): Container {
  const run = runScript(id, ["--dry-run", ...extra]);
  const heading = "== the manifest, rendered and not created\n";
  const start = run.stdout.indexOf(heading);
  expect({
    exit: run.exit,
    refused: run.calls.filter((call) => call.refused !== undefined),
    printed: start !== -1 ? true : `${run.stdout}${run.stderr}`,
  }).toEqual({ exit: 0, refused: [], printed: true });
  const text = run.stdout.slice(start + heading.length);
  const manifest = Bun.YAML.parse(text.slice(0, text.indexOf("\n\n== "))) as {
    spec: { template: { spec: { containers: Container[] } } };
  };
  const container = manifest.spec.template.spec.containers[0];
  if (container === undefined) throw new Error(`the dry run printed no container: ${text}`);
  return container;
}

/** TEXT as Kubernetes hands it to a container whose environment is ENV: each $$ made one $, and
 *  each $(NAME) of ENV made its value. */
function expanded(text: string, env: Record<string, string>): string {
  return text.replace(/\$\$|\$\(([A-Za-z_][A-Za-z0-9_]*)\)/g, (found, name: string | undefined) =>
    found === "$$" ? "$" : name !== undefined && name in env ? (env[name] as string) : found
  );
}

interface BunCall {
  name: string;
  argv: string[];
  cwd: string;
  webDist: string | null;
}

/** CONTAINER's command run with its environment, its scratch directory moved under the row's, and
 *  the stand-ins first on its PATH, each tree it checks out a copy of a small tree that holds the
 *  spec and the pins the tools step reads. */
function runJob(id: string, container: Container) {
  const dir = scratch(id);
  const bin = join(dir, "bin");
  const records = join(dir, "records");
  const tree = join(dir, "tree");
  const root = join(dir, "scratch");
  for (const made of [bin, records, root, join(dir, "home"), join(dir, "go-src", "go")]) {
    mkdirSync(made, { recursive: true });
  }
  if (realJq !== null) symlinkSync(realJq, join(bin, "jq"));
  const bun = join(dir, "bun-stand-in");
  writeFileSync(bun, bunDouble, { mode: 0o755 });
  const doubles = {
    git: gitDouble,
    curl: jobCurlDouble,
    unzip: unzipDouble,
    go: goDouble,
    node: nodeDouble,
    ls: lsDouble,
  };
  for (const [name, text] of Object.entries(doubles))
    writeFileSync(join(bin, name), text, { mode: 0o755 });
  const goTarball = join(dir, "go.tgz");
  const packed = Bun.spawnSync([tar, "-C", join(dir, "go-src"), "-czf", goTarball, "go"]);
  expect(packed.exitCode, packed.stderr.toString()).toBe(0);
  const goSha256 = createHash("sha256").update(readFileSync(goTarball)).digest("hex");
  const files: Record<string, string> = {
    "packages/dispatch/e2e/textarea-list-tab.e2e.ts": "// the spec, a stand-in\n",
    "packages/envoy/go.mod": "module stand-in\n",
    "packages/daemon/docker/worker.Dockerfile": `ARG GO_VERSION=1.27.3\nARG GO_SHA256=${goSha256}\n`,
    ".bun-version": "1.4.4\n",
    ".github/scripts/ci-tools.sh": [
      "ci_tools_field() { echo 1.4.4; }",
      `ci_tools_digest() { echo ${"a".repeat(64)}; }`,
      "ci_tools_verify() { return 0; }",
      "ci_tools_source_name() { echo primary; }",
      "",
    ].join("\n"),
  };
  for (const [path, text] of Object.entries(files)) {
    mkdirSync(join(tree, path, ".."), { recursive: true });
    writeFileSync(join(tree, path), text);
  }
  const env = Object.fromEntries(
    container.env.map((each) => [each.name, expanded(each.value, {})])
  );
  const lines = expanded(container.args[0] ?? "", env).split("\n");
  expect({
    command: container.command,
    scratchLines: lines.filter((line) => line === "S=/scratch").length,
  }).toEqual({ command: ["/bin/bash", "-c"], scratchLines: 1 });
  const body = lines.map((line) => (line === "S=/scratch" ? `S=${root}` : line)).join("\n");
  const run = Bun.spawnSync([bash, "-c", body], {
    cwd: dir,
    env: {
      ...env,
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      HOME: join(dir, "home"),
      GCE_METADATA_HOST: "metadata.spec-test.test",
      SPEC_TEST_RECORDS: records,
      SPEC_TEST_TREE: tree,
      SPEC_TEST_GO_TARBALL: goTarball,
      SPEC_TEST_BUN: bun,
    },
    stdout: "pipe",
    stderr: "pipe",
    timeout: Math.max(1, Math.floor(waits.end() - performance.now())),
    killSignal: "SIGKILL",
  });
  return {
    exit: run.exitCode,
    stdout: run.stdout.toString(),
    root,
    physical: realpathSync(root),
    bun: jsonLines<BunCall>(join(records, "bun.jsonl")),
    git: jsonLines<{ argv: string[] }>(join(records, "git.jsonl")).map((call) => call.argv),
  };
}

host.test(
  "j1: the Job's command builds --client's web client in a tree of its own, serves it through DISPATCH_E2E_SERVER_WEB_DIST, and runs Playwright in --project with --grep; with none of them it runs main's command",
  () => {
    const grep = "comment: (bullet|numbered|task) list keys$";
    const job = runJob(
      "j1-client",
      dryRunContainer("j1-client-dry", ["--client", client, "--project", "webkit", "--grep", grep])
    );
    const plain = runJob("j1-plain", dryRunContainer("j1-plain-dry", []));
    const builds = (S: string): BunCall[] => [
      { name: "bun", argv: ["--version"], cwd: `${S}/src`, webDist: null },
      {
        name: "bun",
        argv: ["install", "--frozen-lockfile", "--ignore-scripts"],
        cwd: `${S}/src`,
        webDist: null,
      },
      {
        name: "bun",
        argv: ["run", "build:contracts"],
        cwd: `${S}/src/packages/dispatch`,
        webDist: null,
      },
      { name: "bun", argv: ["run", "build:web"], cwd: `${S}/src/packages/dispatch`, webDist: null },
    ];
    const playwright = (project: string, extra: string[]) => [
      "playwright",
      "test",
      "--config",
      "e2e/playwright.config.ts",
      `--project=${project}`,
      "--workers=1",
      "--reporter=list,json,html,./e2e/failure-reporter.ts",
      ...extra,
      "e2e/textarea-list-tab.e2e.ts",
    ];
    const clientDist = `${job.root}/client/packages/dispatch/web/dist`;
    const uploadedLine =
      /^UPLOADED: gs:\/\/example-bucket\/spec-test\/[0-9a-f]{8}\/report\.tgz#7$/m;
    expect({
      exit: job.exit,
      uploaded: uploadedLine.test(job.stdout) ? true : job.stdout,
      bun: job.bun,
      clientCheckout: job.git.filter((argv) => argv[0] === "-C"),
      clientDistBuilt: existsSync(join(clientDist, "index.html")),
    }).toEqual({
      exit: 0,
      uploaded: true,
      bun: [
        ...builds(job.physical),
        {
          name: "bun",
          argv: ["install", "--frozen-lockfile", "--ignore-scripts"],
          cwd: `${job.physical}/client`,
          webDist: null,
        },
        {
          name: "bun",
          argv: ["run", "build:contracts"],
          cwd: `${job.physical}/client/packages/dispatch`,
          webDist: null,
        },
        {
          name: "bun",
          argv: ["run", "build:web"],
          cwd: `${job.physical}/client/packages/dispatch`,
          webDist: null,
        },
        {
          name: "bunx",
          argv: playwright("webkit", ["--grep", grep]),
          cwd: `${job.physical}/src/packages/dispatch`,
          webDist: clientDist,
        },
      ],
      clientCheckout: [
        [
          "-C",
          `${job.root}/client`,
          "remote",
          "add",
          "origin",
          "https://github.com/cybermonklabs/legion",
        ],
        ["-C", `${job.root}/client`, "fetch", "-q", "--depth", "1", "origin", client],
        ["-C", `${job.root}/client`, "checkout", "-q", "--detach", client],
        ["-C", `${job.root}/client`, "log", "-1", "--format=fuller", "HEAD"],
      ],
      clientDistBuilt: true,
    });
    expect({
      exit: plain.exit,
      uploaded: uploadedLine.test(plain.stdout) ? true : plain.stdout,
      bun: plain.bun,
      clientCheckout: plain.git.filter((argv) => argv[0] === "-C"),
    }).toEqual({
      exit: 0,
      uploaded: true,
      bun: [
        ...builds(plain.physical),
        {
          name: "bunx",
          argv: playwright("chromium", []),
          cwd: `${plain.physical}/src/packages/dispatch`,
          webDist: null,
        },
      ],
      clientCheckout: [],
    });
  }
);
