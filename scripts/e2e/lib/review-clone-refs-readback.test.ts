import { expect } from "bun:test";
import { randomBytes, randomInt } from "node:crypto";
import {
  appendFileSync,
  existsSync,
  mkdirSync,
  readFileSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { basename, join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { libRowBoundMs, rowWaits } from "./row-waits";
import { scriptAssignments } from "./script-functions";

// scripts/e2e/review-clone-refs-job.sh reads back what its Job wrote to Cloud Storage with the
// Job's own credential: the result's bytes, the result's metadata, the log's metadata and the
// log's bytes, in that order. Code under test writes those objects and can make them any size, so
// the script reads each through a byte cap: R for the result, M for each metadata answer and L for
// the log, below. An object longer than its cap ends the run with exit 2 and one line that names
// the object and the cap, prints none of the object and leaves at most the cap and one byte of it
// on disk. An object at or below its cap, and a read that fails, keep the routes they always had:
// the result's unreadable ending (exit 2, or 3 where the Job's deadline ended it), a metadata read
// that prints no line, or the log's failed-read line with the verdict after it.
//
// Each row is one row of that decision table, and runs the whole script with its normal arguments
// against three python3 stand-ins first on its PATH:
//   - curl answers the metadata server's token and the four reads from the row's plan, writes in
//     chunks of 64 KiB and counts what its output accepted, exits 23 when the pipe it writes to
//     closes, and records each call. In one row it runs the host's real curl on a file:// URL.
//   - kubectl answers the gate, the create, the wait and the cleanup's delete, and at that delete
//     records the size of each file in the script's work directory, before the trap removes it.
//   - head runs the host's real head and records the size of the file its read left on disk; in
//     the rows that say so it then exits 1, a cap stage that failed after it copied the object.
// A row checks the exit status and the lines that name each object, by the object and the cap
// they hold, never by their words; the largest size each read left on disk; the bytes of each
// object that reached stdout or stderr, counted by a random unit of 16 hex characters each object
// is built from; the reads in order, the token on each, the cleanup's delete and the last line.
//
// REVIEW_CLONE_REFS_JOB_SCRIPT names another copy of the script to run, such as an older commit's.
// REVIEW_CLONE_REFS_READBACK_RECORD names a file each row appends one JSON line of what it saw to,
// before its checks, so a row that fails still leaves its line. The script's cleanup runs setsid;
// the rows run the host's own, as they run its jq, od, awk and mktemp.
const script =
  process.env.REVIEW_CLONE_REFS_JOB_SCRIPT ||
  join(import.meta.dir, "..", "review-clone-refs-job.sh");
const recordFile = process.env.REVIEW_CLONE_REFS_READBACK_RECORD;
const scratch = temporaryDirectories("review-clone-refs-readback");
// Each row's one bound is the directory's (lib/row-waits.ts): a row's run of the script is killed
// at the end of the row's waits, 20 s before that bound, so a run that hangs fails with its output.
const waits = rowWaits(libRowBoundMs);
// Read once, at module scope, before any row's stand-ins go first on a PATH. A host without one of
// these programs skips the rows outside CI, naming it, and under GITHUB_ACTIONS fails each by its
// own name (hostGate).
const host = hostGate({ programs: ["bash", "python3", "jq", "curl", "setsid", "head"] });
const bash = hostTool("bash") ?? "bash";
const python = hostTool("python3") ?? "python3";
const realHead = hostTool("head") ?? "head";
const realCurl = hostTool("curl") ?? "curl";
const realJq = hostTool("jq");

/** The caps, in bytes: the result's, each metadata answer's and the log's. */
const R = 1_048_576;
const M = 1_048_576;
const L = 4_194_304;

type Key = "result" | "result-meta" | "log-meta" | "log";
const caps: Record<Key, number> = { result: R, "result-meta": M, "log-meta": M, log: L };
const capNumberPattern = new RegExp(`\\b(${[...new Set(Object.values(caps))].join("|")})\\b`, "g");
const N4: Key[] = ["result", "result-meta", "log-meta", "log"];

const harnessCommit = "0123456789abcdef0123456789abcdef01234567";
const otherCommit = "fedcba9876543210fedcba9876543210fedcba98";
const args = [
  "--image",
  `example.com/worker@sha256:${"0".repeat(64)}`,
  "--harness",
  harnessCommit,
  "--build",
  harnessCommit,
  "--build",
  otherCommit,
  "--fixed",
  harnessCommit,
  "--namespace",
  "readback-test",
  "--node-selector",
  "example.com/class=stand-in",
  "--label",
  "owner=alice",
  "--label",
  "project=acme",
  "--out",
  "gs://example-bucket/readback-test",
];
// The token the stand-in metadata server gives, and the header each storage read must carry.
const standInToken = "stand-in-token";
const token = `Authorization: Bearer ${standInToken}`;

const partial = "curl: (18) transfer closed with outstanding read data remaining";
const writeFailed = "curl: (23) Failure writing output to destination";
const notFound = "curl: (22) The requested URL returned error: 404";
const forbidden = "curl: (22) The requested URL returned error: 403";

// The stand-in curl. It takes the arguments the script gives (-sS, -f, -o <file or ->,
// -H <header or @file> and one URL) and refuses any other argument or URL, recording the refusal.
// A storage read is served from the row's plan for its key: the body with each RUNID000 made the
// run's own id (the same length), the bytes to write (all by default), the exit status and a line
// on stderr. It creates an -o file once it writes a byte, or when the answer succeeds with none,
// as curl does for an empty answer; an error with no byte written leaves no file.
const curlDouble = String.raw`#!${python}
import json
import os
import re
import subprocess
import sys
import urllib.parse

RECORDS = os.environ["READBACK_RECORDS"]
with open(os.environ["READBACK_PLAN"]) as handle:
    PLAN = json.load(handle)
CHUNK = 64 * 1024
TOKEN_URL = "http://%s/computeMetadata/v1/instance/service-accounts/default/token" % os.environ["GCE_METADATA_HOST"]
# The field the metadata server's answer names its token in; the token is the test's, from READBACK_TOKEN.
TOKEN_FIELD = "access_token"
STORAGE = "https://storage.googleapis.com/storage/v1/b/example-bucket/o/"
OBJECT = re.compile(r"readback-test/([0-9a-f]{8})\.(json|log)")
KEYS = {("json", True): "result", ("json", False): "result-meta", ("log", False): "log-meta", ("log", True): "log"}
call = {"argv": sys.argv[1:]}


def record():
    with open(os.path.join(RECORDS, "curl.jsonl"), "a") as handle:
        handle.write(json.dumps(call) + "\n")


def refuse(reason):
    call["refused"] = reason
    record()
    sys.stderr.write("stand-in curl: %s\n" % reason)
    sys.exit(2)


def arguments(argv):
    out, headers, url, i = None, [], None, 0
    while i < len(argv):
        word = argv[i]
        if word in ("-sS", "-f"):
            i += 1
        elif word in ("-o", "-H") and i + 1 < len(argv):
            if word == "-o":
                if out is not None:
                    refuse("a second -o")
                out = argv[i + 1]
            else:
                headers.append(argv[i + 1])
            i += 2
        elif word.startswith("-") or url is not None:
            refuse("no argument %s here" % word)
        else:
            url = word
            i += 1
    if url is None:
        refuse("no URL")
    return out, headers, url


def header_lines(headers):
    lines = []
    for header in headers:
        if not header.startswith("@"):
            lines.append(header)
            continue
        try:
            with open(header[1:]) as handle:
                lines.extend(line for line in handle.read().splitlines() if line)
        except OSError as error:
            lines.append("unreadable %s: %s" % (header, error))
    return lines


out, headers, url = arguments(sys.argv[1:])
call.update(url=url, out=out)
if url == TOKEN_URL:
    if out not in (None, "-"):
        refuse("the token written to a file")
    call["headers"] = header_lines(headers)
    record()
    sys.stdout.write(json.dumps({TOKEN_FIELD: os.environ["READBACK_TOKEN"]}) + "\n")
    sys.exit(0)
if not url.startswith(STORAGE):
    refuse("no answer for %s" % url)
encoded, mark, query = url[len(STORAGE):].partition("?")
found = OBJECT.fullmatch(urllib.parse.unquote(encoded))
if "/" in encoded or found is None or (mark and query != "alt=media"):
    refuse("no object %s here" % url)
run, kind = found.groups()
key = KEYS[(kind, mark == "?")]
serve = PLAN["serve"][key]
call.update(key=key, name=found.group(0), run=run, auth=header_lines(headers))
to_file = out not in (None, "-")

if serve.get("realCurl"):
    argv = [os.environ["READBACK_REAL_CURL"]] + ["file://" + serve["body"] if word == url else word for word in sys.argv[1:]]
    status = subprocess.run(argv, pass_fds=(3,)).returncode
    status = 128 - status if status < 0 else status
    if to_file and os.path.exists(out):
        call["fileSize"] = os.path.getsize(out)
    call.update(realCurlExit=status, exit=status)
    record()
    sys.exit(status)

with open(serve["body"], "rb") as handle:
    body = handle.read().replace(b"RUNID000", run.encode())
limit = serve.get("write")
data = memoryview(body)[: len(body) if limit is None else limit]
status = serve.get("exit", 0)
fd = None if to_file else 1
accepted = 0
try:
    while accepted < len(data):
        if fd is None:
            fd = os.open(out, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o644)
        accepted += os.write(fd, data[accepted:accepted + CHUNK])
except BrokenPipeError:
    sys.stderr.write("curl: (23) Failure writing output to destination\n")
    status = 23
else:
    if serve.get("stderr"):
        sys.stderr.write(serve["stderr"] + "\n")
if to_file:
    if fd is None and status == 0:
        fd = os.open(out, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o644)
    if fd is not None:
        os.close(fd)
        call["fileSize"] = os.path.getsize(out)
call.update(accepted=accepted, exit=status)
record()
sys.exit(status)
`;

// The stand-in kubectl. It answers the five calls the script makes in a run and refuses any other,
// recording the refusal: the gate's two `auth can-i`, the create (whose manifest's run label it
// records), the wait's `get job` (a started Job that holds the row's condition) and the cleanup's
// delete, at which it records the size of every file under the script's work directory.
const kubectlDouble = String.raw`#!${python}
import json
import os
import re
import sys

RECORDS = os.environ["READBACK_RECORDS"]
with open(os.environ["READBACK_PLAN"]) as handle:
    PLAN = json.load(handle)
JOB = "review-clone-refs-x7k2p"
CREATE = ["create", "-o", "jsonpath={.metadata.name} {.metadata.uid}", "-f"]
STATE = 'jsonpath={.spec.suspend}|{.status.startTime}|{range .status.conditions[?(@.status=="True")]}{.type}:{.reason} {end}'
argv = sys.argv[1:]
call = {"argv": argv}


def record():
    with open(os.path.join(RECORDS, "kubectl.jsonl"), "a") as handle:
        handle.write(json.dumps(call) + "\n")


def refuse():
    call["refused"] = "no answer for this call"
    record()
    sys.stderr.write("stand-in kubectl: no answer for %s\n" % " ".join(argv))
    sys.exit(1)


words = argv[2:] if argv[:2] == ["-n", "readback-test"] else None
if words in (["auth", "can-i", "create", "jobs"], ["auth", "can-i", "delete", "jobs"]):
    call["verb"] = "auth"
    record()
    print("yes")
elif words is not None and len(words) == 5 and words[:4] == CREATE:
    with open(words[4]) as handle:
        found = re.search(r'^\s*review-clone-refs-run:\s*"([0-9a-f]{8})"\s*$', handle.read(), re.M)
    if found is None:
        refuse()
    call.update(verb="create", run=found.group(1))
    record()
    sys.stdout.write("%s 00000000-0000-4000-8000-000000000000" % JOB)
elif words == ["get", "job", JOB, "-o", STATE]:
    call["verb"] = "get"
    record()
    sys.stdout.write("false|2026-12-11T00:00:00Z|%s " % PLAN["condition"])
elif words == ["delete", "job", JOB, "--ignore-not-found"]:
    tmp = os.environ["TMPDIR"]
    sizes = {}
    for entry in sorted(os.listdir(tmp)):
        if entry.startswith("review-clone-refs-job."):
            for top, _, files in os.walk(os.path.join(tmp, entry)):
                for name in files:
                    path = os.path.join(top, name)
                    sizes[os.path.relpath(path, tmp)] = os.path.getsize(path)
    call.update(verb="delete", sizes=sizes)
    record()
    print('job.batch "%s" deleted' % JOB)
else:
    refuse()
`;

// The stand-in head. It runs the host's real head with the script's arguments on the same stdin and
// stdout, then records the size of its stdout's file: what that read left on disk, before a later
// read can empty it. Its ordinal keys the read (1 the result, 2 the result's metadata, 3 the log's
// metadata, 4 the log); for the row's headFails key it exits 1, else with the real head's status.
const headDouble = String.raw`#!${python}
import fcntl
import json
import os
import subprocess
import sys

RECORDS = os.environ["READBACK_RECORDS"]
with open(os.environ["READBACK_PLAN"]) as handle:
    PLAN = json.load(handle)
KEYS = ["result", "result-meta", "log-meta", "log"]
with open(os.path.join(RECORDS, "head-count"), "a+") as handle:
    fcntl.flock(handle, fcntl.LOCK_EX)
    handle.seek(0)
    ordinal = int(handle.read() or "0") + 1
    handle.seek(0)
    handle.truncate()
    handle.write(str(ordinal))
code = subprocess.run([os.environ["READBACK_REAL_HEAD"]] + sys.argv[1:]).returncode
code = 128 - code if code < 0 else code
key = KEYS[ordinal - 1] if ordinal <= len(KEYS) else None
status = 1 if key is not None and key == PLAN["headFails"] else code
try:
    path = os.readlink("/proc/self/fd/1")
except OSError:
    path = None
entry = {"argv": sys.argv[1:], "ordinal": ordinal, "key": key, "size": os.fstat(1).st_size,
         "path": path, "headExit": code, "exit": status}
with open(os.path.join(RECORDS, "head.jsonl"), "a") as handle:
    handle.write(json.dumps(entry) + "\n")
sys.exit(status)
`;

/** What the stand-in curl serves for one read: the body, then how the answer ends. */
type Body =
  | { kind: "result" | "metadata" | "log"; size: number }
  | { kind: "empty" }
  | { kind: "not json" };
interface Serve {
  body?: Body;
  /** Bytes of the body written before the answer ends; all of it when absent. */
  write?: number;
  exit?: number;
  stderr?: string;
  /** Run the host's real curl on a file:// URL of the body. */
  realCurl?: true;
}

const defaults: Record<Key, Body> = {
  result: { kind: "result", size: 2048 },
  "result-meta": { kind: "metadata", size: 1024 },
  "log-meta": { kind: "metadata", size: 1024 },
  log: { kind: "log", size: 2048 },
};

/** What the head outcome of a row is, as the decision table's column says. */
interface Outcome {
  exit: number;
  requests: Key[];
  /** The one cap line, by the object it names, its cap and whether it names the metadata. */
  cap?: { object: "result" | "log"; cap: number; metadata: boolean };
  judged: boolean;
  unreadableResult?: true;
  failedLog?: true;
  /** The objects whose `#<generation>` line is printed. */
  generations: ("result" | "log")[];
  /** Whether the log is printed whole. */
  logWhole: boolean;
  /** The read whose stand-in output accepted fewer bytes than twice its cap. */
  acceptedBelowTwice?: Key;
  stderrNotEmpty?: true;
}

interface ScriptRow {
  id: string;
  what: string;
  serve?: Partial<Record<Key, Serve>>;
  deadline?: true;
  headFails?: Key;
  outcome: Outcome;
}

const judged = (generations: ("result" | "log")[] = ["result", "log"]): Outcome => ({
  exit: 1,
  requests: N4,
  judged: true,
  generations,
  logWhole: true,
});
const unreadable = (exit: 2 | 3): Outcome => ({
  exit,
  requests: ["result"],
  judged: false,
  unreadableResult: true,
  generations: [],
  logWhole: false,
});
const failedLog: Outcome = {
  exit: 1,
  requests: N4,
  judged: true,
  failedLog: true,
  generations: ["result", "log"],
  logWhole: false,
};
const overCap = (
  cap: NonNullable<Outcome["cap"]>,
  requests: Key[],
  generations: ("result" | "log")[]
): Outcome => ({ exit: 2, requests, cap, judged: false, generations, logWhole: false });
const resultOverCap = overCap({ object: "result", cap: R, metadata: false }, ["result"], []);
const logOverCap = overCap({ object: "log", cap: L, metadata: false }, N4, ["result", "log"]);

const rows: ScriptRow[] = [
  {
    id: "b1",
    what: "each object at its cap minus one byte is read and used",
    serve: {
      result: { body: { kind: "result", size: R - 1 } },
      "result-meta": { body: { kind: "metadata", size: M - 1 } },
      "log-meta": { body: { kind: "metadata", size: M - 1 } },
      log: { body: { kind: "log", size: L - 1 } },
    },
    outcome: judged(),
  },
  {
    id: "b2",
    what: "each object at its cap is read and used",
    serve: {
      result: { body: { kind: "result", size: R } },
      "result-meta": { body: { kind: "metadata", size: M } },
      "log-meta": { body: { kind: "metadata", size: M } },
      log: { body: { kind: "log", size: L } },
    },
    outcome: judged(),
  },
  {
    id: "b3",
    what: "a result one byte past its cap ends the run with exit 2 and its cap line",
    serve: { result: { body: { kind: "result", size: R + 1 } } },
    outcome: resultOverCap,
  },
  {
    id: "b4",
    what: "a result of twice its cap ends the run with exit 2, and curl's output takes less of it",
    serve: { result: { body: { kind: "result", size: 2 * R } } },
    outcome: { ...resultOverCap, acceptedBelowTwice: "result" },
  },
  {
    id: "b5",
    what: "a result past its cap whose transfer then fails ends with exit 2, not 3",
    serve: {
      result: { body: { kind: "result", size: 2 * R }, write: R + 1, exit: 18, stderr: partial },
    },
    deadline: true,
    outcome: resultOverCap,
  },
  {
    id: "b6",
    what: "a result cut short by curl is unreadable",
    serve: {
      result: { body: { kind: "result", size: R }, write: R / 2, exit: 18, stderr: partial },
    },
    outcome: unreadable(2),
  },
  {
    id: "b7",
    what: "a result cut short by curl under a Job its deadline ended ends with exit 3",
    serve: {
      result: { body: { kind: "result", size: R }, write: R / 2, exit: 18, stderr: partial },
    },
    deadline: true,
    outcome: unreadable(3),
  },
  {
    id: "b8",
    what: "a valid result whose cap stage fails is unreadable",
    headFails: "result",
    outcome: unreadable(2),
  },
  {
    id: "b9",
    what: "a valid result whose cap stage fails under a Job its deadline ended ends with exit 3",
    headFails: "result",
    deadline: true,
    outcome: unreadable(3),
  },
  {
    id: "b10",
    what: "an empty result is unreadable",
    serve: { result: { body: { kind: "empty" } } },
    outcome: unreadable(2),
  },
  {
    id: "b11",
    what: "a log one byte past its cap ends the run with exit 2 and its cap line",
    serve: { log: { body: { kind: "log", size: L + 1 } } },
    outcome: logOverCap,
  },
  {
    id: "b12",
    what: "a log of twice its cap ends the run with exit 2, and curl's output takes less of it",
    serve: { log: { body: { kind: "log", size: 2 * L } } },
    outcome: { ...logOverCap, acceptedBelowTwice: "log" },
  },
  {
    id: "b13",
    what: "a log of twice its cap through the host's real curl ends the run with exit 2",
    serve: { log: { body: { kind: "log", size: 2 * L }, realCurl: true } },
    outcome: logOverCap,
  },
  {
    id: "b14",
    what: "a log cut short by curl is a failed read, and the verdict follows",
    serve: { log: { body: { kind: "log", size: L }, write: L / 2, exit: 18, stderr: partial } },
    outcome: failedLog,
  },
  {
    id: "b15",
    what: "a valid log whose cap stage fails is a failed read, and the verdict follows",
    headFails: "log",
    outcome: failedLog,
  },
  {
    id: "b16",
    what: "a log past its cap whose cap stage fails ends the run with exit 2 and its cap line",
    serve: { log: { body: { kind: "log", size: L + 1 } } },
    headFails: "log",
    outcome: logOverCap,
  },
  {
    id: "b17",
    what: "an empty log prints nothing, and the verdict follows",
    serve: { log: { body: { kind: "empty" } } },
    outcome: judged(),
  },
  {
    id: "b18",
    what: "the result's metadata one byte past its cap ends the run with exit 2 and its cap line",
    serve: { "result-meta": { body: { kind: "metadata", size: M + 1 } } },
    outcome: overCap({ object: "result", cap: M, metadata: true }, ["result", "result-meta"], []),
  },
  {
    id: "b19",
    what: "the log's metadata of twice its cap ends the run with exit 2, and curl's output takes less of it",
    serve: { "log-meta": { body: { kind: "metadata", size: 2 * M } } },
    outcome: {
      ...overCap(
        { object: "log", cap: M, metadata: true },
        ["result", "result-meta", "log-meta"],
        ["result"]
      ),
      acceptedBelowTwice: "log-meta",
    },
  },
  {
    id: "b20",
    what: "the result's metadata cut short by curl prints no generation line for it",
    serve: {
      "result-meta": {
        body: { kind: "metadata", size: M },
        write: M / 2,
        exit: 18,
        stderr: partial,
      },
    },
    outcome: judged(["log"]),
  },
  {
    id: "b21",
    what: "valid metadata of the result whose cap stage fails prints no generation line for it",
    headFails: "result-meta",
    outcome: judged(["log"]),
  },
  {
    id: "b22",
    what: "empty metadata prints each object's line with nothing after the #",
    serve: { "result-meta": { body: { kind: "empty" } }, "log-meta": { body: { kind: "empty" } } },
    outcome: judged(),
  },
  {
    id: "b23",
    what: "metadata that is no JSON prints each object's line with nothing after the #",
    serve: {
      "result-meta": { body: { kind: "not json" } },
      "log-meta": { body: { kind: "not json" } },
    },
    outcome: { ...judged(), stderrNotEmpty: true },
  },
  {
    id: "b24",
    what: "a result at its cap whose curl fails after writing all of it is unreadable",
    serve: { result: { body: { kind: "result", size: R }, exit: 23, stderr: writeFailed } },
    outcome: unreadable(2),
  },
  {
    id: "b26",
    what: "a log at its cap whose curl exits 141 after writing all of it is a failed read",
    serve: { log: { body: { kind: "log", size: L }, exit: 141 } },
    outcome: failedLog,
  },
  {
    id: "b27",
    what: "an absent result is unreadable",
    serve: { result: { write: 0, exit: 22, stderr: notFound } },
    outcome: unreadable(2),
  },
  {
    id: "b28",
    what: "an absent result under a Job its deadline ended ends with exit 3",
    serve: { result: { write: 0, exit: 22, stderr: notFound } },
    deadline: true,
    outcome: unreadable(3),
  },
  {
    id: "b29",
    what: "forbidden metadata of the result prints no generation line for it",
    serve: { "result-meta": { write: 0, exit: 22, stderr: forbidden } },
    outcome: judged(["log"]),
  },
  {
    id: "b30",
    what: "an absent log is a failed read, and the verdict follows",
    serve: { log: { write: 0, exit: 22, stderr: notFound } },
    outcome: failedLog,
  },
];

/** `pattern` repeated and cut at `length` characters. */
function fill(pattern: string, length: number): string {
  if (length < 0) throw new Error(`no body of ${length} characters`);
  return pattern.repeat(Math.ceil(length / pattern.length)).slice(0, length);
}

/**
 * A metadata answer of exactly `size` bytes, in the shape Cloud Storage answers (its 18 keys),
 * for the object `ext` names, holding RUNID000 where the run's id goes, and a filler key padded
 * with `unit` to the size.
 */
function metadataText(
  size: number,
  ext: "json" | "log",
  objectSize: number,
  generation: string,
  unit: string
): string {
  const name = `readback-test/RUNID000.${ext}`;
  const encoded = encodeURIComponent(name);
  const stamp = "2026-12-11T00:00:00.000Z";
  const fields = {
    kind: "storage#object",
    id: `example-bucket/${name}/${generation}`,
    selfLink: `https://www.googleapis.com/storage/v1/b/example-bucket/o/${encoded}`,
    mediaLink: `https://storage.googleapis.com/download/storage/v1/b/example-bucket/o/${encoded}?generation=${generation}&alt=media`,
    name,
    bucket: "example-bucket",
    generation,
    metageneration: "1",
    contentType: ext === "json" ? "application/json" : "text/plain",
    storageClass: "STANDARD",
    size: String(objectSize),
    md5Hash: "AAAAAAAAAAAAAAAAAAAAAA==",
    crc32c: "AAAAAA==",
    etag: "CAE=",
    timeCreated: stamp,
    updated: stamp,
    timeStorageClassUpdated: stamp,
    timeFinalized: stamp,
    filler: "",
  };
  fields.filler = fill(unit, size - JSON.stringify(fields, null, 2).length);
  return JSON.stringify(fields, null, 2);
}

/** The text of the read `key` serves, from the row's bodies, of exactly the size its body names. */
function bodyText(key: Key, bodies: Record<Key, Body>, unit: string, generation: string): string {
  const body = bodies[key];
  switch (body.kind) {
    case "empty":
      return "";
    case "not json":
      return "not json";
    case "result": {
      const open = '{"run_id":"RUNID000","filler":"';
      const close = '"}';
      return `${open}${fill(unit, body.size - open.length - close.length)}${close}`;
    }
    case "metadata": {
      const object = bodies[key === "result-meta" ? "result" : "log"];
      const ext = key === "result-meta" ? "json" : "log";
      return metadataText(body.size, ext, "size" in object ? object.size : 0, generation, unit);
    }
    case "log":
      return fill(`${unit.repeat(4)}\n`, body.size);
  }
}

/** The occurrences of `unit` in `text`, none overlapping. */
function count(text: string, unit: string): number {
  let found = 0;
  for (let at = text.indexOf(unit); at !== -1; at = text.indexOf(unit, at + unit.length)) found++;
  return found;
}

function jsonLines<T>(path: string): T[] {
  if (!existsSync(path)) return [];
  return readFileSync(path, "utf8")
    .split("\n")
    .filter((line) => line !== "")
    .map((line) => JSON.parse(line) as T);
}

interface CurlCall {
  argv: string[];
  refused?: string;
  key?: Key;
  name?: string;
  run?: string;
  auth?: string[];
  accepted?: number;
  fileSize?: number;
  exit?: number;
  realCurlExit?: number;
}
interface KubectlCall {
  argv: string[];
  refused?: string;
  verb?: string;
  run?: string;
  sizes?: Record<string, number>;
}
interface HeadRead {
  ordinal: number;
  key: Key | null;
  size: number;
  path: string | null;
  headExit: number;
  exit: number;
}

function runRow(row: ScriptRow): void {
  const dir = scratch(row.id);
  const bin = join(dir, "bin");
  const home = join(dir, "home");
  const tmp = join(dir, "tmp");
  const objects = join(dir, "objects");
  const records = join(dir, "records");
  for (const made of [bin, home, tmp, objects, records]) mkdirSync(made);
  if (realJq !== null) symlinkSync(realJq, join(bin, "jq"));
  writeFileSync(join(bin, "curl"), curlDouble, { mode: 0o755 });
  writeFileSync(join(bin, "kubectl"), kubectlDouble, { mode: 0o755 });
  writeFileSync(join(bin, "head"), headDouble, { mode: 0o755 });

  const bodies = {} as Record<Key, Body>;
  for (const key of N4) bodies[key] = row.serve?.[key]?.body ?? defaults[key];
  const served = {} as Record<
    Key,
    { path: string; text: string; unit: string; generation: string }
  >;
  for (const key of N4) {
    const unit = randomBytes(8).toString("hex");
    const generation = `${randomInt(1, 10)}${Array.from({ length: 15 }, () => randomInt(10)).join("")}`;
    const text = bodyText(key, bodies, unit, generation);
    const path = join(objects, key);
    writeFileSync(path, text);
    served[key] = { path, text, unit, generation };
  }
  const plan = join(dir, "plan.json");
  writeFileSync(
    plan,
    JSON.stringify({
      condition: row.deadline ? "Failed:DeadlineExceeded" : "Complete:Completed",
      headFails: row.headFails ?? null,
      serve: Object.fromEntries(
        N4.map((key) => {
          const { body: _, ...ending } = row.serve?.[key] ?? {};
          return [key, { body: served[key].path, ...ending }];
        })
      ),
    })
  );

  const run = Bun.spawnSync([bash, script, ...args], {
    cwd: dir,
    env: {
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      HOME: home,
      TMPDIR: tmp,
      GCE_METADATA_HOST: "metadata.readback.test",
      READBACK_PLAN: plan,
      READBACK_RECORDS: records,
      READBACK_REAL_HEAD: realHead,
      READBACK_REAL_CURL: realCurl,
      READBACK_TOKEN: standInToken,
    },
    stdout: "pipe",
    stderr: "pipe",
    // The end is SIGKILL: the script traps TERM (`trap 'exit 143' TERM`), and bash runs that trap
    // only once its foreground command ends, so a TERM would wait out a command that hangs.
    // spawnSync takes whole milliseconds, and reads 0 as no bound at all.
    timeout: Math.max(1, Math.floor(waits.end() - performance.now())),
    killSignal: "SIGKILL",
  });
  const stdout = run.stdout.toString();
  const stderr = run.stderr.toString();
  const lines = stdout.split("\n");
  const curls = jsonLines<CurlCall>(join(records, "curl.jsonl"));
  const kubectls = jsonLines<KubectlCall>(join(records, "kubectl.jsonl"));
  const heads = jsonLines<HeadRead>(join(records, "head.jsonl"));
  const runId = kubectls.find((call) => call.verb === "create")?.run ?? "";
  const storage = curls.filter((call) => call.key !== undefined);
  const requests = storage.map((call) => call.key);

  // The lines about a read, by the object and the cap they name.
  const json = `gs://example-bucket/readback-test/${runId}.json`;
  const log = `gs://example-bucket/readback-test/${runId}.log`;
  const capsIn = (line: string) =>
    [...line.matchAll(capNumberPattern)].map((found) => Number(found[1]));
  const isCapLine = (line: string) =>
    (line.includes(json) || line.includes(log)) && capsIn(line).length > 0;
  const capLines = lines.filter(isCapLine).map((line) => ({
    object: line.includes(json) ? (line.includes(log) ? "result and log" : "result") : "log",
    caps: capsIn(line),
    metadata: line.includes("metadata"),
  }));
  const generationsOf = (object: string) =>
    lines
      .filter((line) => line.startsWith(`${object}#`))
      .map((line) => line.slice(object.length + 1));
  const aboutOnly = (object: string, other: string) =>
    lines.filter(
      (line) =>
        line.includes(object) &&
        !line.includes(other) &&
        !isCapLine(line) &&
        !line.startsWith(`${object}#`)
    ).length;

  // The bytes each read left on disk: the largest size the head stand-in, curl's -o file and the
  // cleanup's snapshot of the work directory recorded for it.
  const disk: Partial<Record<Key, number>> = {};
  const onDisk = (key: Key, size: number) => {
    disk[key] = Math.max(disk[key] ?? 0, size);
  };
  for (const read of heads) if (read.key !== null) onDisk(read.key, read.size);
  for (const call of storage) {
    if (call.key !== undefined && call.fileSize !== undefined) onDisk(call.key, call.fileSize);
  }
  const lastMetadata = requests.filter((key) => key === "result-meta" || key === "log-meta").at(-1);
  const deletion = kubectls.find((call) => call.verb === "delete");
  for (const [path, size] of Object.entries(deletion?.sizes ?? {})) {
    const file = basename(path);
    if (file === "result.json") onDisk("result", size);
    else if (file === "run.log") onDisk("log", size);
    else if (file === "meta.json" && lastMetadata !== undefined) onDisk(lastMetadata, size);
  }
  const printed = {} as Record<Key, number>;
  for (const key of N4) {
    printed[key] = 16 * (count(stdout, served[key].unit) + count(stderr, served[key].unit));
  }
  const accepted = Object.fromEntries(storage.map((call) => [call.key, call.accepted ?? null]));
  const realCurlExit = storage.find((call) => call.realCurlExit !== undefined)?.realCurlExit;

  if (recordFile) {
    appendFileSync(
      recordFile,
      `${JSON.stringify({
        row: row.id,
        exit: run.exitCode,
        lines: {
          result: lines.filter((line) => line.includes(json)),
          log: lines.filter((line) => line.includes(log)),
        },
        disk,
        printed,
        accepted,
        requests,
        realCurlExit: realCurlExit ?? null,
      })}\n`
    );
  }

  // The harness itself: the script ended inside its bound, no stand-in met a call it does not
  // answer, and the create named the run.
  expect({
    ended: run.exitCode === null ? `no end by the row's end (${run.signalCode}): ${stderr}` : true,
    refused: [...curls, ...kubectls].filter((call) => call.refused !== undefined),
    created: runId !== "",
    ...(row.serve?.log?.realCurl ? { realCurlRan: realCurlExit !== undefined } : {}),
  }).toEqual({
    ended: true,
    refused: [],
    created: true,
    ...(row.serve?.log?.realCurl ? { realCurlRan: true } : {}),
  });

  const want = row.outcome;
  const generationWanted = (object: "result" | "log") => {
    if (!want.generations.includes(object)) return [];
    const key = object === "result" ? "result-meta" : "log-meta";
    return [bodies[key].kind === "metadata" ? served[key].generation : ""];
  };
  const below = want.acceptedBelowTwice;
  expect({
    exit: run.exitCode,
    last: stdout.trimEnd().split("\n").at(-1),
    requests,
    capLines,
    verdict: lines.some((line) => line.startsWith("VERDICT ")),
    runPass: lines.some((line) => line.startsWith("PASS ") && line.includes(runId)),
    unreadableResultLines: aboutOnly(json, log),
    failedLogLines: aboutOnly(log, json),
    generations: { result: generationsOf(json), log: generationsOf(log) },
    printed,
    overCap: N4.filter((key) => (disk[key] ?? 0) > caps[key] + 1).map(
      (key) => `${key}: ${disk[key]} bytes on disk, past its cap and one byte, ${caps[key] + 1}`
    ),
    unauthorized: storage
      .filter((call) => JSON.stringify(call.auth) !== JSON.stringify([token]))
      .map((call) => `${call.key}: ${JSON.stringify(call.auth)}`),
    otherRuns: storage.filter((call) => call.run !== runId).map((call) => call.name),
    deleted: deletion !== undefined,
    headReads: heads.every((read, index) => read.key === requests[index]),
    ...(below === undefined
      ? {}
      : {
          acceptedBelowTwice:
            (storage.find((call) => call.key === below)?.accepted ?? Number.POSITIVE_INFINITY) <
            2 * caps[below],
        }),
    ...(want.stderrNotEmpty ? { stderrNotEmpty: stderr !== "" } : {}),
  }).toEqual({
    exit: want.exit,
    last: `review-clone-refs-job: exit ${want.exit}`,
    requests: want.requests,
    capLines:
      want.cap === undefined
        ? []
        : [{ object: want.cap.object, caps: [want.cap.cap], metadata: want.cap.metadata }],
    verdict: want.judged,
    runPass: want.judged,
    unreadableResultLines: want.unreadableResult ? 1 : 0,
    failedLogLines: want.failedLog ? 1 : 0,
    generations: { result: generationWanted("result"), log: generationWanted("log") },
    printed: {
      result: 0,
      "result-meta": 0,
      "log-meta": 0,
      log: want.logWhole ? 16 * count(served.log.text, served.log.unit) : 0,
    },
    overCap: [],
    unauthorized: [],
    otherRuns: [],
    deleted: true,
    headReads: true,
    ...(below === undefined ? {} : { acceptedBelowTwice: true }),
    ...(want.stderrNotEmpty ? { stderrNotEmpty: true } : {}),
  });
}

/** Row b25: the caps, read from the script it runs and evaluated by bash. */
function capsRow(): void {
  const assigned = scriptAssignments(script);
  const value = (name: string): number | string => {
    let line: string;
    try {
      line = assigned(name);
    } catch (error) {
      return error instanceof Error ? error.message : String(error);
    }
    const shell = Bun.spawnSync([bash, "-c", `${line}\nprintf %s "$${name}"`], {
      env: { PATH: process.env.PATH ?? "" },
      stdout: "pipe",
      stderr: "pipe",
    });
    const text = shell.stdout.toString();
    return shell.exitCode === 0 && /^\d+$/.test(text)
      ? Number(text)
      : `${line} gives [${text}], exit ${shell.exitCode}: ${shell.stderr.toString()}`;
  };
  const found = {
    result_max_bytes: value("result_max_bytes"),
    metadata_max_bytes: value("metadata_max_bytes"),
    log_max_bytes: value("log_max_bytes"),
  };
  if (recordFile) appendFileSync(recordFile, `${JSON.stringify({ row: "b25", caps: found })}\n`);
  expect(found).toEqual({ result_max_bytes: R, metadata_max_bytes: M, log_max_bytes: L });
}

for (const row of rows) {
  host.test(`${row.id}: ${row.what}`, () => runRow(row));
}
host.test(
  "b25: the script assigns the caps of 1 MiB for the result and each metadata answer and 4 MiB for the log",
  capsRow
);
