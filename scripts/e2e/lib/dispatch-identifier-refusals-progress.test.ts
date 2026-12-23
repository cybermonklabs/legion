import { expect } from "bun:test";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readFileSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  expectNoMissingHelpers,
  nameMissingHelpers,
  scriptAssignments,
  scriptFunctions,
  shellQuote,
} from "./script-functions";

// Where the launcher gives dispatch-identifier-refusals.sh RT_STORE, the wrapper stores what the
// run's manifest, go test log and difference inventory records gained while the test runs, so a
// shard killed mid-run keeps its finished cases. Each piece is named by the bytes it holds under
// one progress/ directory of the run. The rows run the wrapper's own functions at sub-second
// intervals and a short poll, over a stand-in RT_STORE that records each put and keeps its piece.

const { test } = hostGate({ programs: ["bash", "dd", "stat"] });
const script = join(import.meta.dir, "..", "dispatch-identifier-refusals.sh");
const fn = scriptFunctions(script);
const assigned = scriptAssignments(script);
const helperGuard = nameMissingHelpers(script);
const scratch = temporaryDirectories("identifier-refusals-progress");

const piece = /^progress\/(\d{8}T\d{6}Z-r02-delete-patch-1)\/(.+)\/(\d{12})-(\d{12})$/;

/** One put: when it began and when it ended, in microseconds, and the name it put. */
type Put = { start: bigint; end: bigint; name: string };
/** A put of one watched file, with the byte range its name gives. */
type Piece = Put & { file: string; from: number; to: number };

/**
 * RT_STORE's stand-in: `put FILE NAME` keeps FILE as kept/NAME, each `/` of NAME a `:`, and records
 * the put. It copies with builtins, so a store takes a small part of the rows' intervals.
 */
function standIn(dir: string): string {
  const path = join(dir, "rt-store");
  mkdirSync(join(dir, "kept"));
  writeFileSync(
    path,
    `#!/usr/bin/env bash
set -u
dir=${shellQuote(dir)}
start=\${EPOCHREALTIME//[!0-9]/}
if [ "$#" -ne 3 ] || [ "$1" != put ]; then
  echo "stand-in rt-store: unexpected call: $*" >&2
  exit 2
fi
if [ -e "$dir/fail-next" ]; then
  rm "$dir/fail-next"
  printf '%s %s %s\\n' "$start" "\${EPOCHREALTIME//[!0-9]/}" "$3" >>"$dir/puts"
  echo "rt-store: the store of $3 failed: stand-in refusal" >&2
  exit 1
fi
if [ -e "$dir/slow-next" ]; then
  rm "$dir/slow-next"
  : >"$dir/put-started"
  sleep 0.3
fi
IFS= read -r -d '' body <"$2" || true
printf '%s' "$body" >"$dir/kept/\${3//\\//:}"
printf '%s %s %s\\n' "$start" "\${EPOCHREALTIME//[!0-9]/}" "$3" >>"$dir/puts"
echo "stored $3"
`
  );
  chmodSync(path, 0o755);
  return path;
}

function kept(dir: string, name: string): string {
  return join(dir, "kept", name.replaceAll("/", ":"));
}

/**
 * Runs `body` after the wrapper's progress functions and the variables they read, as the wrapper
 * has them before its test starts, with RT_STORE naming the stand-in unless `store` is false, and
 * a difference inventory unless `inventory` is false.
 */
function scenario(
  dir: string,
  interval: number,
  body: string,
  { store = true, inventory = true }: { store?: boolean; inventory?: boolean } = {}
) {
  const env = Object.fromEntries(
    Object.entries(process.env).filter(([name]) => name !== "RT_STORE")
  );
  if (store) env.RT_STORE = standIn(dir);
  const work = join(dir, "work");
  const inventoryDir = join(dir, "inventory");
  mkdirSync(work);
  mkdirSync(inventoryDir);
  const shell = [
    "set -euo pipefail",
    helperGuard,
    ...["note", "progress_store", "start_progress", "stop_progress"].map(fn),
    assigned("rt_store"),
    assigned("progress_pid"),
    `progress_interval=${interval}`,
    "progress_poll=0.1",
    `dir=${shellQuote(dir)}`,
    `work=${shellQuote(work)}`,
    'log="$work/go-test.log"',
    'manifest="$work/manifest.json"',
    "shard=r02-delete-patch-1",
    `difference_inventory=${inventory ? shellQuote(inventoryDir) : "''"}`,
    // A scenario that fails mid-way, or a stop that leaves its loop running, still ends the loop,
    // which would otherwise hold the scenario's output open and spawnSync with it.
    "trap 'stop_progress; kill $(jobs -p) 2>/dev/null || true' EXIT",
    `puts_at_least() {
  local -a lines=()
  [ ! -f "$dir/puts" ] || mapfile -t lines <"$dir/puts"
  [ "\${#lines[@]}" -ge "$1" ]
}`,
    `await() {
  local i
  for ((i = 0; i < 200; i++)); do
    "\${@:2}" && return 0
    sleep 0.05
  done
  echo "the scenario waited 10 s for $1" >&2
  return 1
}`,
    body,
  ].join("\n");
  const run = Bun.spawnSync(["bash", "-c", shell], { env });
  const result = { code: run.exitCode, out: run.stdout.toString(), err: run.stderr.toString() };
  expectNoMissingHelpers(result.out, result.err);
  return result;
}

function puts(dir: string): Put[] {
  const file = join(dir, "puts");
  if (!existsSync(file)) return [];
  return readFileSync(file, "utf8")
    .trimEnd()
    .split("\n")
    .map((line) => {
      const [start, end, name] = line.split(" ");
      return { start: BigInt(start), end: BigInt(end), name };
    });
}

function fileOf(name: string): string {
  const found = piece.exec(name);
  if (found === null) throw new Error(`put of a name outside the run's progress/: ${name}`);
  return found[2];
}

function pieces(dir: string, file: string): Piece[] {
  return puts(dir).flatMap((put) => {
    if (fileOf(put.name) !== file) return [];
    const [, , , from, to] = piece.exec(put.name) ?? [];
    return [{ ...put, file, from: Number(from), to: Number(to) }];
  });
}

/** The kept pieces of one file in name order, joined. */
function joined(dir: string, list: Piece[]): string {
  const names = [...new Set(list.map((p) => p.name))].sort();
  return names.map((name) => readFileSync(kept(dir, name), "utf8")).join("");
}

/** Each piece holds the bytes its name gives, and starts where the one before it ended. */
function expectContiguous(dir: string, list: Piece[]) {
  let to = 0;
  for (const p of list) {
    expect({ name: p.name, from: p.from, size: statSync(kept(dir, p.name)).size }).toEqual({
      name: p.name,
      from: to,
      size: p.to - p.from,
    });
    to = p.to;
  }
}

test("the wrapper stores progress at most once a minute", () => {
  expect(assigned("progress_interval")).toBe("progress_interval=60");
});

// The log is the one file the run watches here, so each store is one put, and the interval is
// measured where the wrapper counts it: from the end of one store to the start of the next. The
// log grows every 0.1 s, well inside the interval, so a loop that ignores the interval stores at
// the log's pace and leaves gaps shorter than it.
test("a growing log is stored at most once an interval, under increasing names whose pieces join into the log", () => {
  const dir = scratch();
  const intervalUs = 300_000;
  const result = scenario(
    dir,
    intervalUs / 1_000_000,
    `start_progress
for i in $(seq -w 1 12); do
  printf '=== RUN   TestIdentifierRefusalsLive/refusal-build/case-%s\\nmem: at=case-end case=case-%s\\n' "$i" "$i" >>"$log"
  sleep 0.1
done
stop_progress`,
    { inventory: false }
  );
  expect(result).toMatchObject({ code: 0, err: "" });
  const log = readFileSync(join(dir, "work", "go-test.log"), "utf8");
  const logPieces = pieces(dir, "go-test.log");
  expect(logPieces.length).toBeGreaterThanOrEqual(2);
  expect(logPieces.length).toBe(puts(dir).length);
  const names = logPieces.map((p) => p.name);
  expect(names).toEqual([...new Set(names)].sort());
  expectContiguous(dir, logPieces);
  expect(log.startsWith(joined(dir, logPieces))).toBe(true);
  for (let i = 1; i < logPieces.length; i++) {
    expect(logPieces[i].start - logPieces[i - 1].end).toBeGreaterThanOrEqual(BigInt(intervalUs));
  }
});

test("each watched file is stored under its name in the evidence, and the manifest once", () => {
  const dir = scratch();
  const result = scenario(
    dir,
    0.1,
    `printf '{"shard":"r02-delete-patch-1"}\\n' >"$manifest"
printf '=== RUN   TestIdentifierRefusalsLive/refusal-build/case-1\\n' >"$log"
printf '{"case_id":"case-1","status":"compared"}\\n' >"$difference_inventory/cases.jsonl"
start_progress
await "the first store" puts_at_least 3
printf '=== RUN   TestIdentifierRefusalsLive/refusal-build/case-2\\n' >>"$log"
printf '{"case_id":"case-2","status":"compared"}\\n' >>"$difference_inventory/cases.jsonl"
await "the second store" puts_at_least 5
stop_progress`
  );
  expect(result).toMatchObject({ code: 0, err: "" });
  expect(puts(dir).map((p) => fileOf(p.name))).toEqual([
    "manifest.json",
    "go-test.log",
    "difference-inventory/cases.jsonl",
    "go-test.log",
    "difference-inventory/cases.jsonl",
  ]);
  expect(new Set(puts(dir).map((p) => piece.exec(p.name)?.[1])).size).toBe(1);

  const manifest = readFileSync(join(dir, "work", "manifest.json"), "utf8");
  const manifestPieces = pieces(dir, "manifest.json");
  expect(manifestPieces.map((p) => [p.from, p.to])).toEqual([[0, manifest.length]]);
  expect(joined(dir, manifestPieces)).toBe(manifest);

  for (const [file, path] of [
    ["go-test.log", join(dir, "work", "go-test.log")],
    ["difference-inventory/cases.jsonl", join(dir, "inventory", "cases.jsonl")],
  ]) {
    const list = pieces(dir, file);
    expectContiguous(dir, list);
    expect(joined(dir, list)).toBe(readFileSync(path, "utf8"));
  }
  expect(pieces(dir, "difference-inventory/differences.jsonl")).toEqual([]);
});

test("nothing is stored while nothing grows, and the log is stored again once it grows", () => {
  const dir = scratch();
  const result = scenario(
    dir,
    0.1,
    `printf '{"shard":"r02-delete-patch-1"}\\n' >"$manifest"
printf '=== RUN   TestIdentifierRefusalsLive\\n' >"$log"
start_progress
await "the first store" puts_at_least 2
sleep 0.4
printf -- '--- PASS: TestIdentifierRefusalsLive/refusal-build/case (1.00s)\\n' >>"$log"
await "the store of the grown log" puts_at_least 3
stop_progress`
  );
  expect(result).toMatchObject({ code: 0, err: "" });
  expect(puts(dir).map((p) => fileOf(p.name))).toEqual([
    "manifest.json",
    "go-test.log",
    "go-test.log",
  ]);
  const logPieces = pieces(dir, "go-test.log");
  expectContiguous(dir, logPieces);
  expect(logPieces[1].start - logPieces[0].start).toBeGreaterThanOrEqual(400_000n);
  expect(joined(dir, logPieces)).toBe(readFileSync(join(dir, "work", "go-test.log"), "utf8"));
});

test("without RT_STORE nothing is started and nothing is stored", () => {
  const dir = scratch();
  const result = scenario(
    dir,
    0.1,
    `printf '{"shard":"r02-delete-patch-1"}\\n' >"$manifest"
printf '=== RUN   TestIdentifierRefusalsLive\\n' >"$log"
start_progress
echo "progress_pid=[$progress_pid]"
sleep 0.2
printf '=== RUN   TestIdentifierRefusalsLive/refusal-build/case\\n' >>"$log"
sleep 0.2
stop_progress
if [ -e "$work/progress" ]; then echo "progress directory made"; else echo "no progress directory"; fi`,
    { store: false }
  );
  expect(result).toEqual({
    code: 0,
    out: "progress_pid=[]\nno progress directory\n",
    err: "",
  });
  expect(existsSync(join(dir, "puts"))).toBe(false);
});

test("the stop lets a store in flight finish, ends the loop, and nothing is stored after it", () => {
  const dir = scratch();
  const result = scenario(
    dir,
    0.1,
    `: >"$dir/slow-next"
printf '{"shard":"r02-delete-patch-1"}\\n' >"$manifest"
printf '=== RUN   TestIdentifierRefusalsLive\\n' >"$log"
start_progress
pid=$progress_pid
await "the first put to begin" test -e "$dir/put-started"
stop_progress
if kill -0 "$pid" 2>/dev/null; then echo "loop: running"; else echo "loop: ended"; fi
wc -l <"$dir/puts" >"$dir/puts-at-stop"
printf '=== RUN   TestIdentifierRefusalsLive/refusal-build/case\\n' >>"$log"
sleep 0.3`
  );
  expect(result).toMatchObject({ code: 0, err: "" });
  expect(result.out).toContain("loop: ended\n");
  const recorded = puts(dir);
  expect(recorded.length).toBe(Number(readFileSync(join(dir, "puts-at-stop"), "utf8").trim()));
  expect(recorded.map((p) => fileOf(p.name))).toEqual(["manifest.json", "go-test.log"]);
  for (const p of recorded) expect(existsSync(kept(dir, p.name))).toBe(true);
});

test("the stop of an idle loop does not wait out the interval", () => {
  const dir = scratch();
  const result = scenario(
    dir,
    30,
    `printf '=== RUN   TestIdentifierRefusalsLive\\n' >"$log"
start_progress
sleep 0.1
started=\${EPOCHREALTIME//[!0-9]/}
stop_progress
echo "stop took $(((\${EPOCHREALTIME//[!0-9]/} - started) / 1000)) ms"`
  );
  expect(result).toMatchObject({ code: 0, err: "" });
  const took = /stop took (\d+) ms/.exec(result.out);
  expect(took).not.toBeNull();
  expect(Number(took?.[1])).toBeLessThan(5_000);
  expect(puts(dir)).toEqual([]);
});

test("a failed put is tried again with the same bytes and name before the bytes after them", () => {
  const dir = scratch();
  const result = scenario(
    dir,
    0.1,
    `: >"$dir/fail-next"
printf 'first\\n' >"$log"
start_progress
await "the first put" puts_at_least 1
printf 'second\\n' >>"$log"
await "the retry and the next store" puts_at_least 3
stop_progress`
  );
  expect(result).toMatchObject({ code: 0 });
  expect(result.err).toContain("stand-in refusal");
  const logPieces = pieces(dir, "go-test.log");
  expect(logPieces.map((p) => [p.from, p.to])).toEqual([
    [0, 6],
    [0, 6],
    [6, 13],
  ]);
  expect(joined(dir, logPieces)).toBe("first\nsecond\n");
});

// The PASS line of the wrapper's union mode ends with the coverage of the verdict line at the head
// the union runs at. No fault test logs a verdict line of its own; the stand-in go's second verdict
// line, at another head, stands for one, and must not reach the PASS line. Where a shard record,
// in the union directory or in an archive there, names a difference inventory, a PASS line that
// would carry no coverage fails the union; where none names one, the union passes with no coverage.
const union = hostGate({ programs: ["bash", "git", "tar"] });
const otherHead = "1111111111111111111111111111111111111111";
const ownCoverage =
  "difference inventories of 2 shards: 7 W-to-B comparisons with 0 unexplained difference records, 3 W-to-H comparisons with 0 unexplained differences; W-to-B/W-to-H comparisons whose bindings name each list entry: WB-1=4/1 WB-2=0/0; with a compat binding of no list entry: 0/0";
const otherCoverage =
  "difference inventories of 45 shards: 45 W-to-B comparisons with 0 unexplained difference records, 45 W-to-H comparisons with 0 unexplained differences; W-to-B/W-to-H comparisons whose bindings name each list entry: WB-1=45/0 WB-2=0/0; with a compat binding of no list entry: 0/0";
// The words of a union's verdict line after its head: all of them where the union read no
// inventory, and before its coverage where it read some.
const verdictEnd =
  ", each unit inventory/every-entry-ran requires ran in exactly one of them, no shard's public evidence holds a protected token, and the recovery exercise record names the recovery image R the selection record selects and that head";
const verdictWords = `${verdictEnd}; no shard recorded a W-to-B or W-to-H difference no list rule explains, or a case not compared for a reason that fails it outside collect mode; `;

interface UnionCensus {
  /** The opening words of the union's verdict line. */
  opening?: string;
  /** The coverage the union's verdict line ends with, or null for a verdict line with none. */
  coverage?: string | null;
  /** The manifest of the census's one shard record. */
  manifest?: string;
  /** Whether the record is in union/r01-post-1.tar.gz alone, as a union's inputs hold it. */
  packed?: boolean;
}

/**
 * Runs `wrapper`, the wrapper's text, in union mode from a checkout of its own under `dir`, over a
 * union directory holding one shard record and a stand-in go whose log holds the union's verdict
 * line at that checkout's head, then another union's at otherHead with otherCoverage.
 */
function unionRun(
  dir: string,
  wrapper: string,
  {
    opening = "every one of",
    coverage = ownCoverage,
    manifest = '{"difference_inventory":"/work/evidence/difference-inventory"}',
    packed = false,
  }: UnionCensus = {}
) {
  const root = join(dir, "root");
  const e2e = join(root, "scripts", "e2e");
  mkdirSync(e2e, { recursive: true });
  writeFileSync(join(e2e, "dispatch-identifier-refusals.sh"), wrapper);
  symlinkSync(import.meta.dir, join(e2e, "lib"));
  const identity = ["-c", "user.name=union", "-c", "user.email=union@example.test"];
  for (const args of [
    ["init", "-q"],
    ["commit", "-q", "--allow-empty", "-m", "union"],
  ]) {
    const git = Bun.spawnSync(["git", "-C", root, ...identity, ...args]);
    if (git.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${git.stderr.toString()}`);
  }
  const bin = join(dir, "bin");
  mkdirSync(bin);
  const ownWords = coverage === null ? verdictEnd : verdictWords + coverage;
  writeFileSync(
    join(bin, "go"),
    `#!/usr/bin/env bash
cat <<LOG
=== RUN   TestIdentifierRefusalsShardUnion
    stand-in.go:1: ${opening} 2 shards passed at head $IDENTIFIER_REFUSALS_E2E_UNION_HEAD${ownWords}
--- PASS: TestIdentifierRefusalsShardUnion (0.10s)
=== RUN   TestIdentifierRefusalsShardAssignment
--- PASS: TestIdentifierRefusalsShardAssignment (0.05s)
=== RUN   TestIdentifierRefusalsShardUnionNamesEachFault
    stand-in.go:2: every one of 45 shards passed at head ${otherHead}${verdictWords}${otherCoverage}
--- PASS: TestIdentifierRefusalsShardUnionNamesEachFault (0.76s)
PASS
ok  	github.com/sjawhar/envoy/cmd/dispatch	1.000s
LOG
`
  );
  chmodSync(join(bin, "go"), 0o755);
  const shards = join(dir, packed ? "shards" : "union");
  mkdirSync(join(shards, "r01-post-1"), { recursive: true });
  writeFileSync(
    join(shards, "r01-post-1", "identifier-refusals-shard-record.json"),
    `{"shard":"r01-post-1","manifest":${manifest}}\n`
  );
  mkdirSync(join(dir, "union"), { recursive: true });
  if (packed) {
    const archive = join(dir, "union", "r01-post-1.tar.gz");
    const tar = Bun.spawnSync(["tar", "-czf", archive, "-C", shards, "r01-post-1"]);
    if (tar.exitCode !== 0) throw new Error(`tar: ${tar.stderr.toString()}`);
  }
  mkdirSync(join(dir, "tmp"));
  const env = Object.fromEntries(
    Object.entries(process.env).filter(
      ([name]) => !name.startsWith("IDENTIFIER_REFUSALS_") && name !== "RT_STORE"
    )
  );
  env.PATH = `${bin}:${process.env.PATH}`;
  env.IDENTIFIER_REFUSALS_UNION = join(dir, "union");
  env.TMPDIR = join(dir, "tmp");
  const run = Bun.spawnSync(["bash", join(e2e, "dispatch-identifier-refusals.sh")], { env });
  return { code: run.exitCode, out: run.stdout.toString(), err: run.stderr.toString() };
}

union.test("the union's PASS line ends with the coverage of its own verdict line alone", () => {
  const result = unionRun(scratch(), readFileSync(script, "utf8"));
  expect(result).toMatchObject({ code: 0, err: "" });
  const last = result.out.trimEnd().split("\n").at(-1) ?? "";
  expect(last).toStartWith("dispatch identifier refusals union: PASS in ");
  expect(last).toEndWith(`: every shard's record passed the union check; ${ownCoverage}`);
  expect(result.out).not.toContain(`check; ${otherCoverage}`);
});

union.test(
  "control: a coverage sed not tied to the union's head carries the other union's coverage into the PASS line",
  () => {
    const wrapper = readFileSync(script, "utf8");
    const headless = wrapper.replace(
      /^ {2}union_coverage=\$\(sed .*$/m,
      () =>
        `  union_coverage=$(sed -n 's/^.* every one of [0-9]* shards passed at head .*; \\(difference inventories of .*\\)$/\\1/p' "$log")`
    );
    expect(headless).not.toBe(wrapper);
    const result = unionRun(scratch(), headless);
    expect(result.code).toBe(0);
    expect(result.out.trimEnd().split("\n").at(-1)).toBe(otherCoverage);
  }
);

union.test("a changed verdict line fails a census that names an inventory", () => {
  for (const packed of [false, true]) {
    const result = unionRun(scratch(), readFileSync(script, "utf8"), { opening: "all of", packed });
    expect({ packed, code: result.code, err: result.err }).toEqual({
      packed,
      code: 1,
      err: expect.stringMatching(
        /^FAIL union: a shard record names a difference_inventory, and the union's verdict line at head [0-9a-f]{40} gave no coverage$/m
      ),
    });
  }
});

union.test("a census whose record names no inventory passes the union with no coverage", () => {
  for (const manifest of ['{"difference_inventory":"null"}', "{}"]) {
    const result = unionRun(scratch(), readFileSync(script, "utf8"), {
      coverage: null,
      manifest,
      packed: true,
    });
    expect({ manifest, code: result.code, err: result.err }).toEqual({
      manifest,
      code: 0,
      err: "",
    });
    const last = result.out.trimEnd().split("\n").at(-1) ?? "";
    expect(last).toEndWith(": every shard's record passed the union check");
  }
});
