#!/usr/bin/env bash
# lib.sh: INFRA-7290's Job library, sourced by run.sh in the pod (make-job.py unpacks both into
# /work/job). The repository at three commits, the load-test stack (packages/envoy/loadtest/stack.sh)
# with both servers' Dispatch builds, its Postgres and a local S3-compatible file store, the build
# bucket's stage-in and upload, and a timer and verdict per phase. Every line a reader acts on
# starts with the prefix ($P-).
#
# The bucket rules (theorem-labs/agent-infra legion/references/heavy-work.md): the pod holds no
# gsutil, so it reads and writes gs://theorem-build-io through the JSON API with the metadata
# server's token, which never enters an argument or a variable of this shell (gcs_curl); it reads a
# staged input by its generation and checks its sha256 (stage_in), since any build member may
# replace an object under in/; and it uploads each phase's output when the phase ends (phase_end).
# No production text or file bytes are staged: the inputs are placeholders, sizes and structures.
set -uo pipefail
: "${P:=IR}"
: "${RUN_ID:?RUN_ID names the run: its outputs go under out/infra/infra-7290/<RUN_ID>/}"
export GOPATH=/work/go GOCACHE=/work/go-cache GOMODCACHE=/work/go/pkg/mod GOFLAGS=-modcacherw
export TMPDIR=/work/tmp UV_CACHE_DIR=/work/uv-cache
mkdir -p "$TMPDIR"

BUCKET=theorem-build-io
IN_PREFIX=in/infra/infra-7290/
OUT_OBJECTS=out/infra/infra-7290/$RUN_ID/${POD_NAME:-pod}/
SRC=/work/src                       # the repository, MEASURE checked out, BASE's and HEAD's commits beside it
IN=/work/in                         # the staged inputs
OUT=/work/out                       # one directory per phase, uploaded when it ends
export LOADTEST_ROOT=/work/lt
STACK_SH=$SRC/packages/envoy/loadtest/stack.sh
BIN=$LOADTEST_ROOT/bin
# The image's PostgreSQL 18 (make-job.py: pgdg's postgresql-18 with its contrib modules, pgvector and
# pg_textsearch 1.5.1), the installation stack.sh selects by default (LOADTEST_PG_BINDIR).
PGBIN=/usr/lib/postgresql/18/bin
# Every start of the stack's Postgres preloads pg_stat_statements beside pg_textsearch
# (stack.sh start_postgres): the timed windows read their statements' costs from it.
export LOADTEST_PG_PRELOAD=pg_stat_statements
# Dispatch's GOMAXPROCS (stack.sh, common.sh gomaxprocs): the pod's CPU limit, which cgroup v2's
# cpu.max holds, unless the Job sets LOADTEST_GOMAXPROCS; stack.sh's default, nproc, counts the
# node's CPUs rather than the pod's.
if [ -z "${LOADTEST_GOMAXPROCS:-}" ] && read -r quota period < /sys/fs/cgroup/cpu.max 2> /dev/null && [ "$quota" != max ]; then
  export LOADTEST_GOMAXPROCS=$(((quota + period - 1) / period))
fi
mkdir -p "$IN" "$OUT"
: > "$OUT/verdicts.txt"

say() { echo "$P-$*"; }
fail() {
  echo "$P-FAILED $*"
  exit 1
}

# ---- the build bucket ------------------------------------------------------------------------------

urlenc() { jq -rn --arg s "$1" '$s | @uri'; }

# gcs_curl CURL_ARGS...: curl with the pod's metadata-server token as its Authorization header. The
# token is read and used in a bash of its own and reaches curl on fd 3 (as heavy-work.md's logs
# function passes it), so no process's arguments and no variable of this shell hold it. Never run
# this file under set -x.
gcs_curl() {
  bash -s -- "$@" <<'GCS_CURL'
set -o pipefail
tok=$(curl -fsS -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -r .access_token) || exit 1
curl -fsS --retry 5 --retry-all-errors -H @/dev/fd/3 "$@" 3<<EOF
Authorization: Bearer $tok
EOF
GCS_CURL
}

# get_object OBJECT GENERATION FILE: the build bucket's object at that generation into FILE, which
# curl writes as it reads (a retried transfer starts the file again). Another generation of the
# object, or none, answers 404, and get_object fails.
get_object() {
  gcs_curl -o "$3" "https://storage.googleapis.com/storage/v1/b/$BUCKET/o/$(urlenc "$1")?alt=media&generation=$2"
}

# object_meta OBJECT GENERATION: the JSON API's resource of the object at that generation.
object_meta() {
  gcs_curl "https://storage.googleapis.com/storage/v1/b/$BUCKET/o/$(urlenc "$1")?generation=$2"
}

# put_object FILE OBJECT: FILE as the build bucket's object OBJECT; prints the JSON API's resource of
# the object written. curl sends the body from the file as it reads it (-T), so no file is ever held
# in memory, a copy of the database's tens of gigabytes included.
put_object() {
  gcs_curl -X POST -H 'Content-Type: application/octet-stream' -T "$1" \
    "https://storage.googleapis.com/upload/storage/v1/b/$BUCKET/o?uploadType=media&name=$(urlenc "$2")"
}

# stage_in LOCAL OBJECT GENERATION SHA256: the object in/infra/infra-7290/<OBJECT> at that
# generation, into $IN/<LOCAL>, refused unless its sha256 is the one given. stage.sh, in the issue
# pod, prints the INPUTS line of each object it uploads.
stage_in() {
  local local_name=$1 object=$2 generation=$3 want=$4 got
  get_object "$IN_PREFIX$object" "$generation" "$IN/$local_name" || fail "stage-in $IN_PREFIX$object#$generation"
  got=$(sha256sum "$IN/$local_name" | cut -d' ' -f1)
  [ "$got" = "$want" ] || fail "stage-in $IN_PREFIX$object#$generation: sha256 $got, want $want"
  say "STAGED $local_name from $IN_PREFIX$object#$generation sha256=$got bytes=$(stat -c %s "$IN/$local_name")"
}

# stage_inputs: each line of $INPUTS ("<local name> <object> <generation> <sha256>").
stage_inputs() {
  local local_name object generation sha
  while read -r local_name object generation sha; do
    [ -n "$local_name" ] || continue
    stage_in "$local_name" "$object" "$generation" "$sha"
  done <<< "${INPUTS:-}"
}

# upload FILE [NAME]: FILE as out/infra/infra-7290/<RUN_ID>/<pod>/<NAME> (default its base name).
# Each attempt of the Job writes under its own pod's name, so a second attempt replaces nothing.
upload() {
  local file=$1 name=${2:-$(basename "$1")}
  put_object "$file" "$OUT_OBJECTS$name" > /dev/null || { echo "$P-UPLOAD-FAILED $OUT_OBJECTS$name"; return 1; }
  say "UPLOADED gs://$BUCKET/$OUT_OBJECTS$name bytes=$(stat -c %s "$file")"
}

# ---- phases and verdicts ---------------------------------------------------------------------------

PHASE_N=0 PHASE='' PHASE_DIR='' PHASE_STARTED=0 PHASE_OPEN=false
FAILED_CHECKS=()

# phase_begin NAME: the phase's output directory ($PHASE_DIR) and its timer.
phase_begin() {
  PHASE_N=$((PHASE_N + 1)) PHASE=$1 PHASE_STARTED=$SECONDS PHASE_OPEN=true
  PHASE_DIR=$OUT/$(printf '%02d' "$PHASE_N")-$PHASE
  mkdir -p "$PHASE_DIR"
  say "PHASE $PHASE begin $(date -u +%FT%TZ)"
}

# phase_end [NOTE]: the phase's time, the scratch disk's use (storage.md: the pod's disk is read
# from its own results), then its directory as <nn>-<name>.tar.gz and the verdicts so far
# uploaded, in that order, each step only after the one before it succeeded. Python's tarfile
# writes the archive (GNU tar's format, gzip's default level) and copies each file up to the size
# it stats as it reaches the file, so a log a running Dispatch still appends to is archived up to
# that size, where GNU tar exits 1 ("file changed as we read it"). A file that shrinks or cannot be
# read still fails the archive. A failed archive or upload fails the run (fail); in run.sh's exit
# trap (NOTE) it prints the same FAILED line and returns 1, leaving the shell's own status and the
# trap's cleanup to run.
phase_end() {
  $PHASE_OPEN || return 0
  PHASE_OPEN=false
  df -B1 /work > "$PHASE_DIR/df.txt" 2>&1
  say "PHASE $PHASE end seconds=$((SECONDS - PHASE_STARTED)) disk_used=$(df -B1 --output=used /work | tail -n1 | tr -d ' ') disk_free=$(df -B1 --output=avail /work | tail -n1 | tr -d ' ') ${1:-}"
  local base verdicts failed=''
  base=$(basename "$PHASE_DIR")
  verdicts=verdicts-$(printf '%02d' "$PHASE_N").txt
  python3 - "$OUT" "$base" <<'ARCHIVE' || failed="archive $OUT/$base.tar.gz"
import sys, tarfile
out, base = sys.argv[1:]
with tarfile.open(f"{out}/{base}.tar.gz", "w:gz", compresslevel=6, format=tarfile.GNU_FORMAT) as tar:
    tar.add(f"{out}/{base}", arcname=base)
ARCHIVE
  [ -n "$failed" ] || upload "$OUT/$base.tar.gz" || failed="upload $base.tar.gz"
  [ -n "$failed" ] || upload "$OUT/verdicts.txt" "$verdicts" || failed="upload $verdicts"
  if [ -n "$failed" ]; then
    [ -z "${1:-}" ] || { echo "$P-FAILED phase $PHASE: $failed"; return 1; }
    fail "phase $PHASE: $failed"
  fi
  # STOP_AFTER names a phase a rehearsal run ends after (a subset of the inputs, whose later
  # phases read targets it does not seed): the run stops there and records no verdict of a check.
  # It exits 1 if any check is recorded in FAILED_CHECKS; otherwise it exits 0.
  # Only a phase that ends in order (no NOTE) stops the run: a phase run.sh's exit trap ends (NOTE
  # exit=<status>) leaves the shell's own status, 1 after a failure, and the trap's cleanup to run.
  if [ -z "${1:-}" ] && [ -n "${STOP_AFTER:-}" ] && [ "$PHASE" = "$STOP_AFTER" ]; then
    say "STOPPED after phase $PHASE (STOP_AFTER)"
    if [ "${#FAILED_CHECKS[@]}" -gt 0 ]; then
      exit 1
    fi
    exit 0
  fi
}

# verdict CHECK PASS|FAIL DETAIL...: one verdict line, kept for every later upload.
verdict() {
  local check=$1 result=$2
  shift 2
  echo "$P-VERDICT $check $result $*" | tee -a "$OUT/verdicts.txt"
  [ "$result" = PASS ] || FAILED_CHECKS+=("$check")
}

# ---- the repository and the two servers ------------------------------------------------------------

# checkout BASE HEAD MEASURE: the public repository with no credential, MEASURE checked out (its
# loadgen, its stack.sh, its seed and its lists), BASE's and HEAD's commits fetched beside it for
# stack.sh's build_dispatch_at.
checkout() {
  local base=$1 head=$2 measure=$3
  [[ $base =~ ^[0-9a-f]{40}$ && $head =~ ^[0-9a-f]{40}$ && $measure =~ ^[0-9a-f]{40}$ ]] ||
    fail "BASE, HEAD and MEASURE must be full 40-hex commits (got '$base' '$head' '$measure')"
  git init -q "$SRC" &&
    git -C "$SRC" fetch -q --depth 1 https://github.com/cybermonklabs/legion "$base" "$head" "$measure" &&
    git -C "$SRC" checkout -q "$measure" || fail "fetch $base $head $measure"
  say "TREE measure=$(git -C "$SRC" rev-parse HEAD) head=$(git -C "$SRC" rev-parse "$head^{commit}") base=$(git -C "$SRC" rev-parse "$base^{commit}")"
}

# quiet_diff HEAD MEASURE DIR: decision P1's guard. The files the server binary is built from,
# `go list -deps -f '{{.Dir}} {{.GoFiles}} {{.CgoFiles}} {{.EmbedFiles}}' ./cmd/dispatch` for the
# pod's platform with stack.sh's build settings (GOWORK=off GOTOOLCHAIN=local), at HEAD (a
# `git archive` export of its packages/envoy) and at MEASURE (the checkout), those inside the
# repository, the union of both, then packages/envoy's go.mod and go.sum, and the web build's
# inputs (packages/dispatch/web/, its manifest packages/dispatch/package.json and the lockfile
# bun.lock); `git diff --quiet HEAD MEASURE` over that list, and a difference stops the run. DIR
# keeps the commands, the list, `git diff --name-status HEAD MEASURE` and the diff of the two
# shipped paths only the instrument reads (loadtest/main.go and loadtest/stack.sh), which may
# differ. The harness's _test.go files and testdata are no file of the list.
quiet_diff() {
  local head=$1 measure=$2 dir=$3 tree=$LOADTEST_ROOT/quiet-diff/head side root
  local command="go list -deps -f '{{.Dir}} {{.GoFiles}} {{.CgoFiles}} {{.EmbedFiles}}' ./cmd/dispatch"
  mkdir -p "$dir" "$tree" || fail "quiet diff: make $dir and $tree"
  git -C "$SRC" archive "$head" packages/envoy | tar -x -C "$tree" || fail "quiet diff: export packages/envoy of $head"
  printf 'cd <tree>/packages/envoy && GOWORK=off GOTOOLCHAIN=local %s\n' "$command" > "$dir/commands.txt"
  for side in head measure; do
    root=$tree
    [ "$side" = head ] || root=$SRC
    (cd "$root/packages/envoy" && GOWORK=off GOTOOLCHAIN=local go list -deps -f '{{.Dir}} {{.GoFiles}} {{.CgoFiles}} {{.EmbedFiles}}' ./cmd/dispatch) \
      > "$dir/go-list-$side.txt" 2> "$dir/go-list-$side.err" ||
      { cat "$dir/go-list-$side.err"; fail "quiet diff: $command at $side"; }
    python3 - "$root" "$dir/go-list-$side.txt" > "$dir/files-$side.txt" << 'QUIET_DIFF' || fail "quiet diff: read the go list of $side"
import os, re, sys
root, listing = os.path.realpath(sys.argv[1]), sys.argv[2]
line_form = re.compile(r"^(\S+) \[([^]]*)\] \[([^]]*)\] \[([^]]*)\]$")
for line in open(listing):
    match = line_form.match(line.rstrip("\n"))
    if not match:
        sys.exit(f"a go list line of another form: {line!r}")
    directory = os.path.realpath(match[1])
    if os.path.commonpath([root, directory]) != root:
        continue
    for files in match.groups()[1:]:
        for name in files.split():
            print(os.path.relpath(os.path.join(directory, name), root))
QUIET_DIFF
  done
  { cat "$dir/files-head.txt" "$dir/files-measure.txt"; printf '%s\n' packages/envoy/go.mod packages/envoy/go.sum \
    packages/dispatch/web packages/dispatch/package.json bun.lock; } | sort -u > "$dir/list.txt"
  echo "git diff --quiet $head $measure -- <list.txt>" >> "$dir/commands.txt"
  git -C "$SRC" diff --name-status "$head" "$measure" > "$dir/name-status.txt" || fail "quiet diff: git diff --name-status $head $measure"
  git -C "$SRC" diff "$head" "$measure" -- packages/envoy/loadtest/main.go packages/envoy/loadtest/stack.sh > "$dir/instrument-paths.diff" ||
    fail "quiet diff: the diff of the instrument's shipped paths"
  mapfile -t QUIET_DIFF_LIST < "$dir/list.txt"
  if ! git -C "$SRC" diff --quiet "$head" "$measure" -- "${QUIET_DIFF_LIST[@]}"; then
    git -C "$SRC" diff --name-status "$head" "$measure" -- "${QUIET_DIFF_LIST[@]}" > "$dir/differ.txt"
    sed "s/^/$P-QUIET-DIFF-DIFFERS /" "$dir/differ.txt"
    verdict quiet-diff FAIL "$measure differs from $head in $(wc -l < "$dir/differ.txt") files the server binary or the web build is built from (differ.txt)"
    fail "the measuring commit $measure changes what the server is built from; no run counts at it"
  fi
  sed "s/^/$P-QUIET-DIFF-NAME-STATUS /" "$dir/name-status.txt"
  verdict quiet-diff PASS "$measure holds $head's $(wc -l < "$dir/list.txt") files the server binary and the web build are built from; it differs in $(wc -l < "$dir/name-status.txt") paths, $(grep -c '^diff --git' "$dir/instrument-paths.diff") of them shipped paths only the instrument reads"
}

stack() { "$STACK_SH" "$@"; }

# build_binary NAME COMMIT: stack.sh setup with LOADTEST_DISPATCH_COMMIT, its envoy-dispatch kept as
# $BIN/dispatch-<NAME> with its record, refused unless the record's dispatch_commit is COMMIT.
build_binary() {
  local name=$1 commit=$2 got
  LOADTEST_DISPATCH_COMMIT=$commit stack setup > "$PHASE_DIR/setup-$name.log" 2>&1 ||
    { tail -n 60 "$PHASE_DIR/setup-$name.log"; fail "stack.sh setup at $commit"; }
  got=$(jq -r .dispatch_commit "$BIN/envoy-dispatch.json")
  [ "$got" = "$commit" ] || fail "$name: $BIN/envoy-dispatch.json names dispatch_commit $got, not $commit"
  cp -f "$BIN/envoy-dispatch" "$BIN/dispatch-$name"
  cp -f "$BIN/envoy-dispatch.json" "$BIN/dispatch-$name.json"
  [ "$(sha256sum "$BIN/dispatch-$name" | cut -d' ' -f1)" = "$(jq -r .dispatch_binary_sha256 "$BIN/dispatch-$name.json")" ] ||
    fail "$name: the copy's sha256 is not its record's"
  cp -f "$BIN/dispatch-$name.json" "$PHASE_DIR/dispatch-$name.json"
  say "BUILT $name $(jq -c '{dispatch_commit, dispatch_binary_sha256, go_version, newest_migration}' "$BIN/dispatch-$name.json")"
}

# build_control_binary HEAD: an isolated copy of the already-built head export, with only the
# c-limits delay patch. Neither dispatch-head nor its record nor its source export is changed.
build_control_binary() {
  local head=$1 patch=${CONTROL_DELAY_PATCH:?run.sh names control-delay.patch in the Job directory}
  local got patch_sha source tree binary_sha go_version
  got=$(jq -r .dispatch_commit "$BIN/dispatch-head.json") ||
    fail "control: read the head build record"
  [ "$got" = "$head" ] || fail "control: head record names dispatch_commit $got, not $head"
  patch_sha=$(sha256sum "$patch" | cut -d' ' -f1) || fail "control: hash $patch"
  source=$LOADTEST_ROOT/dispatch-src/$head
  tree=$LOADTEST_ROOT/dispatch-src/$head-control-${patch_sha:0:12}
  [ -f "$source/.complete" ] || fail "control: no complete head export at $source"
  mkdir "$tree" && cp -a "$source/." "$tree/" || fail "control: copy the head export to $tree"
  # The copied export includes stack.sh's pprof overlay, when the head needs it.
  (
    cd -- "$tree" &&
      GIT_CEILING_DIRECTORIES=$LOADTEST_ROOT/dispatch-src git apply -p1 "$patch" &&
      cd -- packages/envoy &&
      GOWORK=off GOTOOLCHAIN=local go build -o "$BIN/dispatch-control" ./cmd/dispatch
  ) > "$PHASE_DIR/setup-control.log" 2>&1 ||
    { tail -n 60 "$PHASE_DIR/setup-control.log"; fail "control: apply $patch and build $head"; }
  binary_sha=$(sha256sum "$BIN/dispatch-control" | cut -d' ' -f1) || fail "control: hash the binary"
  [ "$binary_sha" != "$(sha256sum "$BIN/dispatch-head" | cut -d' ' -f1)" ] ||
    fail "control: the control and head binaries have the same sha256"
  go_version=$(go version "$BIN/dispatch-control") || fail "control: read the binary's Go version"
  go_version=${go_version##* }
  jq --arg patch "$(basename -- "$patch")" --arg patch_sha "$patch_sha" \
    --arg binary_sha "$binary_sha" --arg go "$go_version" \
    '. + {patch: $patch, patch_sha256: $patch_sha,
          dispatch_binary_sha256: $binary_sha, go_version: $go}' \
    "$BIN/dispatch-head.json" > "$BIN/dispatch-control.json" ||
    fail "control: write the control build record"
  cp -f "$BIN/dispatch-control.json" "$PHASE_DIR/dispatch-control.json" ||
    fail "control: save the control build record"
  say "BUILT control $(jq -c '{dispatch_commit, patch, patch_sha256, dispatch_binary_sha256, go_version, newest_migration}' "$BIN/dispatch-control.json")"
}

# judge_control HEAD_REPORT CONTROL_REPORT LOG REPORT_STATUS WORKLOAD: standalone c-limits
# control judge. Prints every condition and returns nonzero on any failure. It does not change
# either report; the normal head report remains c-limits' verdict. HEAD_REPORT - (L-C, whose head
# window is L-H's) leaves condition c, the control's latency keys against the head report's, to a
# reader of both Jobs' reports, and names it SKIP.
judge_control() {
  python3 - "$@" <<'CONTROL_JUDGE'
from collections import Counter
from datetime import datetime
import calendar
import json
import re
import sys

head_path, control_path, log_path, report_status, workload_path = sys.argv[1:]
latency_checks = {"p95", "p99", "cohort-p99"}
failures = []


def condition(name, problems, detail):
    print(f"{'FAIL' if problems else 'PASS'} {name}: " + ("; ".join(problems) if problems else detail))
    failures.extend(problems)


def read_report(path):
    with open(path) as source:
        return json.load(source)


def timestamp(value):
    # Keep nanoseconds: datetime alone truncates the report's inclusive upper boundary.
    match = re.fullmatch(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:[.,](\d+))?(Z|[+-]\d\d:\d\d)", value)
    if not match:
        raise ValueError(f"invalid RFC3339 timestamp {value!r}")
    base, fraction, zone = match.groups()
    at = datetime.fromisoformat(base + ("+00:00" if zone == "Z" else zone))
    return calendar.timegm(at.utctimetuple()) * 1_000_000_000 + int(((fraction or "") + "0" * 9)[:9])


def access_fields(text):
    # slog uses Go-quoted strings, including \xHH and octal escapes, not shell quoting.
    fields = {}
    text = text.rstrip(" \t\r\n")
    position = 0
    while position < len(text):
        if text[position] == " ":
            position += 1
            continue
        pair = re.match(r'([^ =]+)=("(?:\\.|[^"\\])*"|[^ ]*)', text[position:])
        if not pair:
            raise ValueError(f"invalid logfmt at character {position}")
        key, value = pair.groups()
        if key in fields:
            raise ValueError(f"duplicate field {key}")
        if value.startswith('"'):
            def unescape(match):
                escape = match[0][1:]
                simple = {"a": "\a", "b": "\b", "f": "\f", "n": "\n", "r": "\r",
                          "t": "\t", "v": "\v", "\\": "\\", '"': '"'}
                if escape in simple:
                    return simple[escape]
                return chr(int(escape[1:], 16) if escape[0] in "xuU" else int(escape, 8))
            value = re.sub(r'\\(?:[abfnrtv\\"]|x[0-9a-fA-F]{2}|u[0-9a-fA-F]{4}|U[0-9a-fA-F]{8}|[0-7]{3})',
                           unescape, value[1:-1])
        fields[key] = value
        position += pair.end()
    return fields


condition("a report rejects", [] if int(report_status) != 0 else ["control report exit=0"],
          f"control report exit={report_status}")
try:
    control = read_report(control_path)
    verdicts = control["verdicts"]
    latency = [v for v in verdicts if v["check"] in latency_checks]
    passing = [f'{v["check"]} {v["subject"]}' for v in latency if v["pass"] is not False]
    condition("b every latency verdict fails", passing or ([] if latency else ["no latency verdicts"]),
              f"{len(latency)} latency verdicts failed")

    if head_path == "-":
        print("SKIP c latency coverage matches head: the head's window is another Job's (L-H); compare its report's latency keys with this one's")
    else:
      try:
        head = read_report(head_path)
        head_keys = Counter((v["check"], v["subject"]) for v in head["verdicts"] if v["check"] in latency_checks)
        control_keys = Counter((v["check"], v["subject"]) for v in latency)
        coverage = []
        for label, difference in (("missing", head_keys - control_keys), ("extra", control_keys - head_keys)):
            coverage.extend(f"{label} {count} x {check} {subject}" for (check, subject), count in sorted(difference.items()))
        if not head_keys:
            coverage.append("head report has no latency coverage")
        condition("c latency coverage matches head", coverage, f"{sum(head_keys.values())} keys including multiplicities")
      except (OSError, ValueError, TypeError, KeyError) as error:
        condition("c latency coverage matches head", [f"head report unavailable: {error}"], "")

    completeness = [f'{v["check"]} {v["subject"]}: {v["detail"]}'
                    for v in verdicts if v["check"] not in latency_checks and v["pass"] is not True]
    missed = control["missed"]
    failed_verdicts = sum(v["pass"] is False for v in verdicts)
    if missed != failed_verdicts:
        completeness.append(f"missed={missed}, failed verdicts={failed_verdicts}")
    if control["unreadable_log_lines"] != 0:
        completeness.append(f'unreadable_log_lines={control["unreadable_log_lines"]}')
    condition("e unchanged non-latency checks", completeness,
              f"all non-latency verdicts pass; missed={missed}; unreadable_log_lines=0")

    try:
        with open(workload_path) as source:
            variants = {v["name"] for v in json.load(source)["variants"]}
        rates = control["rates"]
        expected = {r["variant"]: r["lines"] for r in rates}
        problems = []
        if set(expected) != variants or len(expected) != len(rates):
            problems.append("report rates do not name every workload variant exactly once")
        start, until = timestamp(control["window_start"]), timestamp(control["lines_until"])
        if start > until:
            raise ValueError("report window_start is after lines_until")
        counts = Counter()
        short = Counter()
        malformed = []
        with open(log_path) as source:
            for number, text in enumerate(source, 1):
                if "dispatch: request" not in text:
                    continue
                try:
                    fields = access_fields(text)
                    if fields.get("msg") != "dispatch: request":
                        continue
                    agent = fields.get("user_agent", "")
                    if not agent.startswith("loadgen-issue-reads/"):
                        continue
                    # A split variant's agent ends in its part (driverVariant.agent).
                    variant = agent.removeprefix("loadgen-issue-reads/").partition(".")[0]
                    if not variant:
                        continue
                    at = timestamp(fields["time"])
                    elapsed = int(fields["elapsed_ms"])
                    int(fields["status"])
                    if start <= at <= until and variant in variants:
                        counts[variant] += 1
                        if elapsed < 1100:
                            short[variant] += 1
                except (ValueError, KeyError) as error:
                    malformed.append(f"log line {number}: {error}")
        problems.extend(malformed)
        problems.extend(f"{variant}: {count} selected lines below 1100 ms" for variant, count in sorted(short.items()))
        problems.extend(f"{variant}: selected lines={counts[variant]}, report lines={expected.get(variant, 'missing')}"
                        for variant in sorted(variants) if counts[variant] != expected.get(variant))
        condition("d every selected line delayed and counted", problems,
                  f"{sum(counts.values())} lines across {len(variants)} variants, elapsed_ms >= 1100, inclusive [window_start, lines_until]")
    except (OSError, ValueError, TypeError, KeyError) as error:
        condition("d every selected line delayed and counted", [f"log/count check unavailable: {error}"], "")
except (OSError, ValueError, TypeError, KeyError) as error:
    condition("control report readable", [f"control report unavailable: {error}"], "")

print("RESULT " + ("FAIL" if failures else "PASS") + f" c-limits-negative-control: {len(failures)} failed conditions/details")
sys.exit(bool(failures))
CONTROL_JUDGE
}

# use_binary NAME: Dispatch stopped, and $BIN/envoy-dispatch (the binary every stack.sh command
# starts, and the one its pid check knows) replaced by dispatch-<NAME> and its record.
use_binary() {
  stack stop dispatch
  cp -f "$BIN/dispatch-$1" "$BIN/envoy-dispatch.new" && mv -f "$BIN/envoy-dispatch.new" "$BIN/envoy-dispatch" &&
    cp -f "$BIN/dispatch-$1.json" "$BIN/envoy-dispatch.json" || fail "use $1"
  SERVING=$1
}

# server_line: the first line of every report, naming the server it read.
server_line() {
  jq -r --arg n "$SERVING" '"server \($n) dispatch_commit=\(.dispatch_commit) dispatch_binary_sha256=\(.dispatch_binary_sha256) corpus=captured-before-decisions-conversion"' "$BIN/envoy-dispatch.json"
}

# statement_modules: the image's PostgreSQL 18 holds auto_explain and pg_stat_statements among its
# contrib modules (pgdg's postgresql-18). The coverage phase logs each statement's EXPLAIN
# (ANALYZE, BUFFERS) with auto_explain; the timed windows read openApprovalAsksAtCutStatement's
# cost from pg_stat_statements (approval_cut_statements; the architect's request,
# dispatch://INFRA-7290/comment/7a646bc1-bb58-46cc-9b82-15ff6bdad130).
statement_modules() {
  local lib share
  lib=$("$PGBIN/pg_config" --pkglibdir) && share=$("$PGBIN/pg_config" --sharedir)/extension || fail "read $PGBIN/pg_config"
  [ -f "$lib/auto_explain.so" ] && [ -f "$lib/pg_stat_statements.so" ] && [ -f "$share/pg_stat_statements.control" ] ||
    fail "the PostgreSQL 18 in $PGBIN holds no auto_explain or pg_stat_statements ($lib, $share)"
  say "STATEMENT-MODULES auto_explain and pg_stat_statements of $("$PGBIN/postgres" --version)"
}

# preload_statements: the stack's postgresql.conf keeps 10,000 statements in pg_stat_statements,
# once; every start of the stack's Postgres preloads it (LOADTEST_PG_PRELOAD).
preload_statements() {
  local conf=$LOADTEST_ROOT/pg/data/postgresql.conf
  [ -f "$conf" ] || fail "no $conf to size pg_stat_statements in"
  grep -q "^pg_stat_statements.max = 10000$" "$conf" ||
    printf "\n# run.sh: the timed windows' statements (approval_cut_statements)\npg_stat_statements.max = 10000\n" >> "$conf"
}

# approval_cut_statements: one line of openApprovalAsksAtCutStatement (api/reviews.go, the
# approval read of a read at a cut) from pg_stat_statements over the window just timed, in the
# database dispatch: its calls, shared blocks per call (hit and read) and mean time per call. The
# statement is the one whose text holds `jsonb_array_elements(coalesce(a.approval ->`; the read
# of the present (openApprovalAsksStatement) holds no coalesce there. The match ends before
# 'documents', because pg_stat_statements stores each constant of a statement as a parameter ($n).
approval_cut_statements() {
  q postgres "select 'APPROVALS-AT-CUT calls=' || coalesce(sum(s.calls), 0)
      || ' shared_blks_hit_per_call=' || coalesce(round(sum(s.shared_blks_hit)::numeric / nullif(sum(s.calls), 0), 1)::text, '-')
      || ' shared_blks_read_per_call=' || coalesce(round(sum(s.shared_blks_read)::numeric / nullif(sum(s.calls), 0), 1)::text, '-')
      || ' mean_ms=' || coalesce(round((sum(s.total_exec_time) / nullif(sum(s.calls), 0))::numeric, 2)::text, '-')
      || ' entries=' || count(*)
    from pg_stat_statements s join pg_database d on d.oid = s.dbid
    where d.datname = 'dispatch' and s.query like '%jsonb_array_elements(coalesce(a.approval ->%'"
}

# ---- Postgres, through the stack -------------------------------------------------------------------

pg_port() { jq -r .ports.postgres "$LOADTEST_ROOT/stack.json"; }
pg_url() { echo "postgres://postgres@127.0.0.1:$(pg_port)/$1?sslmode=disable"; }
# q DB SQL: one value per line, unaligned, on the stack's Postgres directly (not through its proxy).
q() { env -i PATH="$PATH" PGOPTIONS=--client-min-messages=warning "$PGBIN/psql" -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$(pg_port)" -U postgres -d "$1" -c "$2"; }
# qf DB FILE: q for the statements of FILE, run in order in one session.
qf() { env -i PATH="$PATH" PGOPTIONS=--client-min-messages=warning "$PGBIN/psql" -X -q -At -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$(pg_port)" -U postgres -d "$1" -f "$2" < /dev/null; }

# ---- the file store --------------------------------------------------------------------------------

# start_file_store: moto's S3 server, pinned (moto 5.2.6, its dependencies resolved as of the plan's
# capture day), bound to port 0 and read back from the port it reports (docs/testing.md: a server
# binds port 0 and the caller reads the port it reports), with the bucket the stack's Dispatch
# opens (DISPATCH_FILE_STORE_BUCKET, files/s3.go's path-style addressing). Writes the file store's
# lines of $DISPATCH_ENV_BASE.
FILE_STORE_BUCKET=loadtest-files
DISPATCH_ENV_BASE=$LOADTEST_ROOT/dispatch-base.env
start_file_store() {
  local log=$LOADTEST_ROOT/logs/moto.log port=''
  mkdir -p "$LOADTEST_ROOT/logs"
  setsid -f uvx --exclude-newer 2026-12-03T00:00:00Z --from 'moto[server]==5.2.6' moto_server -H 127.0.0.1 -p 0 > "$log" 2>&1 < /dev/null
  for _ in $(seq 1 600); do
    port=$(grep -o 'Running on http://127\.0\.0\.1:[0-9]*' "$log" | head -n1 | sed 's/.*://')
    [ -n "$port" ] && break
    sleep 1
  done
  [ -n "$port" ] || { tail -n 40 "$log"; fail "moto_server reported no port"; }
  FILE_STORE_URL=http://127.0.0.1:$port
  curl -fsS -X PUT -o /dev/null "$FILE_STORE_URL/$FILE_STORE_BUCKET" || fail "create bucket $FILE_STORE_BUCKET"
  # The file store needs an AWS region (files.NewS3), and a region alone would build Dispatch's
  # Bedrock embedder too (embed/bedrock.go), which the stack's Dispatch never has (stack.sh,
  # launch_dispatch: no AWS_*). DISPATCH_TEST_EMBEDDER_OFF=1 keeps meaning search off, as its
  # settings row says, for a process whose AWS variables address a file store; it is read only
  # with DISPATCH_TEST_HOOKS=1. The keys are moto's, which checks none.
  cat > "$DISPATCH_ENV_BASE" <<EOF
DISPATCH_FILE_STORE_BUCKET=$FILE_STORE_BUCKET
AWS_ENDPOINT_URL_S3=$FILE_STORE_URL
AWS_REGION=us-east-1
AWS_ACCESS_KEY_ID=loadtest
AWS_SECRET_ACCESS_KEY=loadtest
AWS_EC2_METADATA_DISABLED=true
DISPATCH_TEST_HOOKS=1
DISPATCH_TEST_EMBEDDER_OFF=1
DISPATCH_TEST_HOLD_DECISIONS_STEP=1
EOF
  say "FILE_STORE moto 5.2.6 on $FILE_STORE_URL bucket $FILE_STORE_BUCKET"
}

# file_store_env: the same lines as environment words, for the seed's go test.
file_store_env() { grep -E '^(AWS_|DISPATCH_FILE_STORE_BUCKET=)' "$DISPATCH_ENV_BASE"; }

# ---- the stack's Dispatch --------------------------------------------------------------------------

# backfill_graph_store LOG: the supported first phase the hold prevents at boot, before any
# read-back. Dispatch is stopped after the SQL seed. Every later clone inherits these facts.
backfill_graph_store() {
  local log=$1
  env -i PATH="$PATH" HOME="$LOADTEST_ROOT/home" TMPDIR="$TMPDIR" GOGC=20 GOMAXPROCS=2 \
    DATABASE_URL="$(pg_url dispatch)" DISPATCH_NATS_DISABLED=1 \
    "$BIN/envoy-dispatch" backfill-graph-store > "$log" 2>&1 ||
    { cat "$log"; fail "backfill-graph-store: no read-back or clock may run"; }
  say "BACKFILL graph store complete log=$log corpus=captured-before-decisions-conversion"
}

# readiness_budget BUILD SECONDS: BUILD's one setup budget, from now. Its wait starts 7200 seconds
# and its pre-capture check spends what that wait left. Nothing else starts or extends a budget,
# so a standalone diagnostic read must be given its own, explicitly. Each budget reads once whether
# its database holds artifact_version_forms (document_forms).
readiness_budget() { READINESS_BUILD=$1 READINESS_STARTED=$SECONDS READINESS_LIMIT=$2 DOCUMENT_FORMS=''; }

# The four kinds of owner the block-index worker's window arm writes windows for, in the order it
# serves them (docs.windowOwners, windowDrift: documents first, then comments, messages and asks).
WINDOW_KINDS='documents comments messages asks'

# window_kind KIND INDENT: the one home of the window arm's predicate of KIND (one of
# WINDOW_KINDS), which every statement here that counts, owes or classifies windows is built
# from: refs.DocumentsOwedWindows and refs.ItemsOwedWindows without their marker, cursor and
# limit. A row is owed its windows while its state row carries the marker, windows_owed_at; the
# one statement that writes an owner's windows sets it to null (refs.WriteDocumentWindows,
# refs.clearItemWindowsOwed). An owed row is the arm's work when it is also eligible: indexed
# empty owners and live-ahead owners with held blocks count too, and a marker with neither an
# indexed version/body nor a held block is the index arm's, not the window arm's. Sets
# WINDOW_TABLE (the kind's state table, which carries the marker), WINDOW_ALIAS (its alias, which
# the join and the condition name), WINDOW_OWNER (its owner column: the id the arm lists),
# WINDOW_FROM (the table under its alias with the lateral join that finds a held block, each
# line after the first starting with INDENT) and WINDOW_ELIGIBLE (the condition other than the
# marker). An unknown KIND returns 1.
window_kind() {
  local indent=$2 item line
  local -a held
  case $1 in
    documents)
      WINDOW_TABLE=public.document_block_versions WINDOW_ALIAS=v WINDOW_OWNER=artifact_id
      held=('select 1 from public.document_blocks b where b.artifact_id = v.artifact_id limit 1')
      WINDOW_ELIGIBLE='v.version is not null or held.block is not null'
      ;;
    comments | messages | asks)
      item=${1%s}
      WINDOW_TABLE=public.${item}_block_state WINDOW_ALIAS=s WINDOW_OWNER=${item}_id
      held=("select 1 from public.${item}_blocks b"
        "where b.${item}_id = s.${item}_id and b.position is not null limit 1")
      WINDOW_ELIGIBLE='s.body_sha256 is not null or held.block is not null'
      ;;
    *) return 1 ;;
  esac
  WINDOW_FROM="$WINDOW_TABLE $WINDOW_ALIAS"$'\n'"${indent}left join lateral ("
  for line in "${held[@]}"; do WINDOW_FROM+=$'\n'"$indent  $line"; done
  WINDOW_FROM+=$'\n'"$indent) held (block) on true"
}

# window_owed_count KIND [FORM]: the count of KIND's owed windows that are the arm's work, as
# store_block_index_counts' statement reads it, laid out as that statement always was (FORM count,
# the default), or 1 where any such window is owed and 0 where none is (FORM any), read with exists,
# which stops at the first owed row.
window_owed_count() {
  local indent='       '
  window_kind "$1" "$indent" || return 1
  case ${2:-count} in
    count)
      printf '(select count(*) from %s\n%swhere %s.windows_owed_at is not null and (%s))' \
        "$WINDOW_FROM" "$indent" "$WINDOW_ALIAS" "$WINDOW_ELIGIBLE" ;;
    any)
      printf '(select exists (select 1 from %s\n%swhere %s.windows_owed_at is not null and (%s)))::int' \
        "$WINDOW_FROM" "$indent" "$WINDOW_ALIAS" "$WINDOW_ELIGIBLE" ;;
    *) return 1 ;;
  esac
}

# document_index_owed FORM FORMS: the document index's owed rows that the block-index loop can
# drain, as store_block_index_counts' statement reads them (FORM count, or any: 1 where any is owed,
# read with exists), or the count of the rest (FORM unversioned). A row is owed while its version is
# null or its store mark stands. The loop reads each owed document's newest document version, 0
# where it has none (docs.Service.owedDocuments, versions.IsDocument), and leaves a document at 0
# owed (indexOwedDocument): the seed writes documents with blocks and no version, and a migration of
# main owes a block index to each document with a block of no position, those included, so no build
# drains them. FORMS is document_forms' answer: a database with no artifact_version_forms (a schema
# before main's 20261222010748, such as c-v1-same's #6916 pair) has no form rows, and its loop reads
# a document version as one that holds markdown. An unknown FORM or FORMS returns 1.
document_index_owed() {
  local document='v.markdown is not null'
  case $2 in
    present) document+=' or exists (select from public.artifact_version_forms version_form
            where version_form.version_id = v.id and version_form.text_form is not null)' ;;
    absent) ;;
    *) return 1 ;;
  esac
  local owed="public.document_block_versions b where (b.version is null or b.store_owed_at is not null)
        and coalesce((select max(v.number) from public.artifact_versions v where v.artifact_id = b.artifact_id
          and ($document)), 0)"
  case $1 in
    count) printf '(select count(*) from %s <> 0)' "$owed" ;;
    any) printf '(select exists (select 1 from %s <> 0))::int' "$owed" ;;
    unversioned) printf '(select count(*) from %s = 0)' "$owed" ;;
    *) return 1 ;;
  esac
}

# document_forms BUILD: whether the database dispatch holds artifact_version_forms, as to_regclass
# reads it, in DOCUMENT_FORMS (present or absent), printed as the line DOCUMENT-FORMS.
document_forms() {
  local got
  got=$(q dispatch "select to_regclass('public.artifact_version_forms') is not null") ||
    fail "READINESS build=$1: read whether dispatch holds artifact_version_forms"
  case $got in
    t) DOCUMENT_FORMS=present ;;
    f) DOCUMENT_FORMS=absent ;;
    *) fail "READINESS build=$1: read whether dispatch holds artifact_version_forms: psql answered '$got'" ;;
  esac
  say "DOCUMENT-FORMS build=$1 db=dispatch artifact_version_forms $DOCUMENT_FORMS"
}

# store_block_index_counts BUILD [FORM]: one snapshot of index work and actionable window/text work,
# read inside what remains of BUILD's budget (readiness_budget): its six counts in
# BLOCK_INDEX_COUNTS (FORM count, the default), or in BLOCK_INDEX_ANY whether each of the six is
# owed at all, 1 or 0 (FORM any). The any form reads the same rows with exists, which stops at the
# first owed row: on a copy of production's size the counts take seconds a read and the any form a
# fraction of one, so a long wait polls with it (wait_store_block_index). FORM unversioned reads
# document_index_owed unversioned alone, into BLOCK_INDEX_UNVERSIONED.
# The document index count is document_index_owed's, for what document_forms reads at the budget's
# first read; the four window counts are window_owed_count's, each kind's predicate window_kind's.
# Vectors are deliberately absent: embedder-off still writes windows.
# timeout cannot run a shell function, so the read is this shell's own q and pg_port (declare -f)
# in a bash of its own. timeout moves itself, that bash and its psql into a new process group and
# signals only that group: SIGINT one second before the budget ends makes psql cancel its running
# statement on the backend (a connection attempt just ends), and SIGKILL at the end stops whatever
# of the read is left. 124 or 137 is that timeout's own status for a read it ended.
store_block_index_counts() {
  local build=$1 form=${2:-count} left statement got
  [ "${READINESS_BUILD:-}" = "$build" ] ||
    fail "READINESS build=$build: no setup budget: its wait starts one; a standalone read needs readiness_budget"
  left=$((READINESS_LIMIT - (SECONDS - READINESS_STARTED)))
  [ "$left" -ge 2 ] ||
    fail "READINESS build=$build: block/window/text debt not read as zero within $READINESS_LIMIT seconds: $left seconds left, too few for another read"
  [ -n "${DOCUMENT_FORMS:-}" ] || document_forms "$build"
  case $form in
    count) statement="
    select
      $(document_index_owed count "$DOCUMENT_FORMS"),
      $(window_owed_count documents),
      $(window_owed_count comments),
      $(window_owed_count messages),
      $(window_owed_count asks),
      (select count(*) from public.refs_grammar_owed)" ;;
    any) statement="
    select
      $(document_index_owed any "$DOCUMENT_FORMS"),
      $(window_owed_count documents any),
      $(window_owed_count comments any),
      $(window_owed_count messages any),
      $(window_owed_count asks any),
      (select exists (select 1 from public.refs_grammar_owed))::int" ;;
    unversioned) statement="select $(document_index_owed unversioned "$DOCUMENT_FORMS")" ;;
    *) fail "READINESS build=$build: no read of the form '$form'" ;;
  esac
  got=$(PGBIN=$PGBIN LOADTEST_ROOT=$LOADTEST_ROOT timeout --signal=INT --kill-after=1 "$((left - 1))" \
    "$BASH" -c "$(declare -f pg_port q)"'; q dispatch "$1"' store_block_index_counts "$statement")
  case $? in
    0) ;;
    124 | 137) fail "READINESS build=$build: block/window/text debt read cancelled: it did not finish in the $left seconds left of its $READINESS_LIMIT-second setup budget" ;;
    *) fail "READINESS build=$build: read block/window/text debt" ;;
  esac
  case $form in
    unversioned) [[ $got =~ ^[0-9]+$ ]] || fail "READINESS build=$build: the block index owed to documents with no version is not a count" ;;
    *) [[ $got =~ ^[0-9]+\|[0-9]+\|[0-9]+\|[0-9]+\|[0-9]+\|[0-9]+$ ]] || fail "READINESS build=$build: block/window/text debt is not six counts" ;;
  esac
  case $form in
    count) BLOCK_INDEX_COUNTS=$got ;;
    any) BLOCK_INDEX_ANY=$got ;;
    unversioned) BLOCK_INDEX_UNVERSIONED=$got ;;
  esac
}

# store_block_index_record BUILD STAGE ELAPSED EVIDENCE: keep the same named counts in the
# phase archive and the Job log. ELAPSED is time spent of this build's setup budget (its wait,
# then its pre-capture check), never HEAD-BOOT or load time. The template's wait, whose result the
# copy stores, adds the DRAIN lines of main's drain tables to each record, so the queues its server
# drains beside the block index show at each count.
store_block_index_record() {
  local build=$1 stage=$2 elapsed=$3 evidence=$4 documents windows comments messages asks texts line
  IFS='|' read -r documents windows comments messages asks texts <<< "$BLOCK_INDEX_COUNTS"
  line="READINESS build=$build stage=$stage seconds=$elapsed limit_seconds=$READINESS_LIMIT document_index=$documents document_windows=$windows comment_windows=$comments message_windows=$messages ask_windows=$asks refs_grammar=$texts"
  say "$line"
  printf '%s-%s\n' "$P" "$line" >> "$evidence" || fail "READINESS build=$build: save evidence $evidence"
  [ "$build" != base-template ] || drains "readiness-$stage" "$build"
}

# How the wait polls (wait_store_block_index): whether any debt is owed every
# READINESS_POLL_SECONDS, store_block_index_counts' any form, and the six counts every
# READINESS_COUNT_SECONDS and whenever the any form reads none owed. The counts cost 4.3 to 4.5 s a
# read on the copy of R7, and polled two seconds apart they took about 70% of a core beside the
# drain they wait for (diag-draina, 2026-12-20); the any form stops at the first owed row.
READINESS_POLL_SECONDS=30
READINESS_COUNT_SECONDS=300

# block_index_unversioned BUILD STAGE EVIDENCE [START]: store_block_index_counts' unversioned form,
# which the wait leaves out, as the line OWED-UNVERSIONED in the log and EVIDENCE. The seed's
# documents with no version are a fixed set, so a count other than START, the wait's count at its
# start, stops the run.
block_index_unversioned() {
  local build=$1 evidence=$3 line
  store_block_index_counts "$build" unversioned
  line="OWED-UNVERSIONED dispatch document_index=$BLOCK_INDEX_UNVERSIONED at=$2 build=$build"
  say "$line"
  printf '%s-%s\n' "$P" "$line" >> "$evidence" || fail "READINESS build=$build: save evidence $evidence"
  [ -z "${4:-}" ] || [ "$BLOCK_INDEX_UNVERSIONED" = "$4" ] ||
    fail "READINESS build=$build: the block index owed to documents with no version moved while the wait read it: document_index=$4 at its start, $BLOCK_INDEX_UNVERSIONED at its end"
}

# wait_store_block_index BUILD EVIDENCE [SECONDS]: seed-finish's existing index wait plus the work
# it misses. Each invocation starts this build's one budget, SECONDS (7200, two hours, unless the
# caller names another), which every poll's read and the build's pre-capture check spend; it keeps
# initial/final observations, and the counts of every READINESS_COUNT_SECONDS between, with
# block_index_unversioned at its start and, once the six counts read zero, at its end. It ends only
# on six counts read as zero. Only the template's wait names another bound (run.sh,
# TEMPLATE_READINESS_SECONDS).
# Call explicitly in setup, not in reset_on, HEAD-BOOT, a timed window or v1same_capture.
wait_store_block_index() {
  local build=$1 evidence=$2 limit=${3:-7200} elapsed left counted next_stats=0 unversioned
  [[ $limit =~ ^[1-9][0-9]*$ ]] || fail "READINESS build=$build: the wait's bound '$limit' is not a whole number of seconds"
  readiness_budget "$build" "$limit"
  : > "$evidence" || fail "READINESS build=$build: create evidence $evidence"
  if [ "$build" = base-template ]; then
    q postgres 'select pg_stat_statements_reset()' > /dev/null || say "DRAIN-STATS-FAILED reset pg_stat_statements"
    next_stats=900
  fi
  block_index_unversioned "$build" start "$evidence"
  unversioned=$BLOCK_INDEX_UNVERSIONED
  store_block_index_counts "$build"
  elapsed=$((SECONDS - READINESS_STARTED)) counted=$((SECONDS - READINESS_STARTED))
  store_block_index_record "$build" initial "$elapsed" "$evidence"
  while [ "$BLOCK_INDEX_COUNTS" != '0|0|0|0|0|0' ]; do
    if [ "$elapsed" -ge "$READINESS_LIMIT" ]; then
      store_block_index_record "$build" timeout "$counted" "$evidence"
      fail "READINESS build=$build: block/window/text debt did not reach zero within $READINESS_LIMIT seconds"
    fi
    left=$((READINESS_LIMIT - (SECONDS - READINESS_STARTED)))
    [ "$left" -ge 2 ] ||
      fail "READINESS build=$build: block/window/text debt not read as zero within $READINESS_LIMIT seconds: $left seconds left, too few for another poll"
    sleep "$((left - 2 < READINESS_POLL_SECONDS ? left - 2 : READINESS_POLL_SECONDS))"
    store_block_index_counts "$build" any
    elapsed=$((SECONDS - READINESS_STARTED))
    say "READINESS-ANY build=$build seconds=$elapsed owed=$BLOCK_INDEX_ANY"
    if [ "$BLOCK_INDEX_ANY" = '0|0|0|0|0|0' ] || [ $((elapsed - counted)) -ge "$READINESS_COUNT_SECONDS" ]; then
      store_block_index_counts "$build"
      elapsed=$((SECONDS - READINESS_STARTED)) counted=$((SECONDS - READINESS_STARTED))
      store_block_index_record "$build" progress "$elapsed" "$evidence"
    fi
    if [ "$next_stats" -gt 0 ] && [ "$elapsed" -ge "$next_stats" ]; then
      drain_stats "$(dirname "$evidence")/drain-stats" "$elapsed"
      next_stats=$((next_stats + 900))
    fi
  done
  block_index_unversioned "$build" end "$evidence" "$unversioned"
  store_block_index_record "$build" final "$elapsed" "$evidence"
}

# drain_stats DIR ELAPSED: what the template's drain spends its time on, read every 15 minutes of
# its wait (the wait resets pg_stat_statements as it starts, so the reads cover the drain alone):
# the 25 statements with the most execution time, with calls, rows and buffer and temp blocks, and
# every backend of the database dispatch that is not idle (the server's, its block-index worker's
# among them), each kept in DIR. The five costliest statements and each backend print as IR lines
# too, so a run that stops in the drain keeps them in its log. With DRAIN_PLANS=1, the generic plan
# of each of the five (EXPLAIN (GENERIC_PLAN), which runs nothing). A failed read is reported and
# never stops the run: the wait's own reads decide it.
drain_stats() {
  local dir=$1 elapsed=$2 file id db query
  mkdir -p "$dir" || { say "DRAIN-STATS-FAILED create $dir"; return 0; }
  file=$dir/$elapsed
  q postgres "select s.queryid, s.calls, s.plans, round(s.total_exec_time), round(s.mean_exec_time::numeric, 1), s.rows,
      s.shared_blks_hit, s.shared_blks_read, s.temp_blks_read, s.temp_blks_written, d.datname,
      regexp_replace(s.query, '\s+', ' ', 'g')
    from pg_stat_statements s join pg_database d on d.oid = s.dbid
    order by s.total_exec_time desc limit 25" > "$file.statements.txt" 2> "$file.statements.err" ||
    say "DRAIN-STATS-FAILED statements at s=$elapsed ($file.statements.err)"
  say "DRAIN-STATS s=$elapsed fields=queryid|calls|plans|total_ms|mean_ms|rows|shared_blks_hit|shared_blks_read|temp_blks_read|temp_blks_written|datname|query"
  head -n 5 "$file.statements.txt" | cut -c1-600 | sed "s/^/$P-DRAIN-STATEMENT s=$elapsed /"
  q postgres "select pid, coalesce(application_name, ''), state, coalesce(wait_event_type, ''), coalesce(wait_event, ''),
      state_change, query_start, round(extract(epoch from now() - query_start)::numeric, 1), regexp_replace(query, '\s+', ' ', 'g')
    from pg_stat_activity
    where datname = 'dispatch' and pid <> pg_backend_pid() and state is distinct from 'idle'
    order by query_start" > "$file.activity.txt" 2> "$file.activity.err" ||
    say "DRAIN-STATS-FAILED activity at s=$elapsed ($file.activity.err)"
  cut -c1-600 "$file.activity.txt" | sed "s/^/$P-DRAIN-ACTIVITY s=$elapsed /"
  [ -n "${DRAIN_PLANS:-}" ] || return 0
  while IFS='|' read -r id _ _ _ _ _ _ _ _ _ db query; do
    [ -n "$id" ] && [ -n "$db" ] || continue
    q "$db" "explain (generic_plan) $query" > "$file.plan-$id.txt" 2>&1 ||
      { say "DRAIN-PLAN s=$elapsed queryid=$id unexplained: $(head -c 200 "$file.plan-$id.txt" | tr '\n' ' ')"; continue; }
    sed "s/^/$P-DRAIN-PLAN s=$elapsed queryid=$id /" "$file.plan-$id.txt" | cut -c1-400
  done < <(head -n 5 "$file.statements.txt")
}

# SCOPE_DIAG=1 (a diagnostic run's): what the block index's re-index of a document's scope costs on
# this copy. Main's refs.ScopeSources (refs/scope.go, scopeSourcesQuery) runs once for each `scope`
# row of the re-index queue (docs/block_index.go, reindexScope), so its cost a call sets the rate at
# which the template's drain empties the text queue. scope_early reads it right after the seed's own
# analyze, scope_diag again as the drain starts. A failed step is reported and never stops the run.
# Neither writes a row: the reads are selects and EXPLAIN ANALYZE of a select.

# scope_read DIR TAG: with the statement in DIR/statement.sql, on the database dispatch, kept in DIR
# and printed as TAG lines:
# 1. Three documents: the first, middle and last `scope` row of the re-index queue in the order the
#    worker takes them (refs.OwedSources: enqueued_at, kind, id), or, where the queue holds none
#    yet, the same places among the documents that hold a version, each with its issue, its issue's
#    asks and comments, and what the statement answers for it by kind.
# 2. EXPLAIN (ANALYZE, BUFFERS) of the statement for each document under plan_cache_mode
#    force_generic_plan and force_custom_plan, as text and as JSON.
# 3. Asks, comments and artifacts per issue and comments per ask, by group of issue: census,
#    census-host (the "Sources citing <key>" issue a census shape's citing items hang under),
#    filler (project AAA, the copy of R7's filler) and filler-host ("Sources citing the filler");
#    where asks and comments are placed (document, anchor, block, ask, reply); the issues with the
#    most asks and the most comments; and the planner's statistics of the columns the statement
#    joins on.
scope_read() {
  local dir=$1 tag=$2 mode format n doc groups
  groups="with g as (select key, case when key like 'AAA-%' then case when title = 'Sources citing the filler' then 'filler-host' else 'filler' end
      when title like 'Sources citing %' then 'census-host' else 'census' end as grp from issues)"
  q dispatch "$groups, owed as (
      select id, row_number() over (order by enqueued_at, kind, id) as n, count(*) over () as total, 'queue' as source
      from refs_grammar_owed where kind = 'scope'),
    versioned as (
      select a.id, row_number() over (order by a.id) as n, count(*) over () as total, 'versioned' as source
      from artifacts a where not exists (select 1 from owed) and a.kind = 'doc'
        and exists (select 1 from artifact_versions v where v.artifact_id = a.id)),
    picked as (select * from owed union all select * from versioned)
    select o.n, o.total, a.id, o.source, coalesce(a.issue_key, ''), coalesce(g.grp, ''), a.slug, a.kind, a.is_primary,
      (select count(*) from asks k where k.issue_key = a.issue_key),
      (select count(*) from comments c where c.issue_key = a.issue_key),
      (select count(*) from comments c join asks k on k.id = c.ask_id where k.issue_key = a.issue_key)
    from picked o join artifacts a on a.id = o.id left join g on g.key = a.issue_key
    where o.n in (1, (o.total + 1) / 2, o.total) order by o.n" > "$dir/documents.txt" 2>&1 ||
    { say "$tag-FAILED list the documents: $(head -c 300 "$dir/documents.txt")"; return 0; }
  say "$tag documents fields=position|of|artifact|from|issue|group|slug|kind|is_primary|issue_asks|issue_comments|replies_to_issue_asks"
  sed "s/^/$P-$tag document /" "$dir/documents.txt"
  n=0
  while IFS='|' read -r _ _ doc _; do
    n=$((n + 1))
    { printf 'set statement_timeout = 600000;\nprepare scope_counts(uuid) as select kind, count(*) from (\n'
      cat "$dir/statement.sql"; printf ') sources group by kind order by kind;\nexecute scope_counts(%s);\n' "'$doc'"; } > "$dir/counts-$n.sql"
    qf dispatch "$dir/counts-$n.sql" > "$dir/counts-$n.txt" 2>&1 || say "$tag-FAILED count document $n's scope"
    say "$tag answers document=$n $doc $(tr '\n' ' ' < "$dir/counts-$n.txt")"
    for mode in generic custom; do
      for format in text json; do
        { printf 'set statement_timeout = 600000;\nset plan_cache_mode = force_%s_plan;\nprepare scope_sources(uuid) as\n' "$mode"
          cat "$dir/statement.sql"
          printf ';\nexplain (analyze, buffers, format %s) execute scope_sources(%s);\n' "$format" "'$doc'"; } > "$dir/explain-$mode-$n.$format.sql"
        qf dispatch "$dir/explain-$mode-$n.$format.sql" > "$dir/explain-$mode-$n.$format" 2>&1 ||
          say "$tag-FAILED explain document $n under force_${mode}_plan as $format: $(head -c 300 "$dir/explain-$mode-$n.$format" | tr '\n' ' ')"
      done
      cut -c1-400 "$dir/explain-$mode-$n.text" | sed "s/^/$P-$tag-PLAN document=$n mode=$mode /"
    done
  done < "$dir/documents.txt"
  cat > "$dir/stats.sql" << STATS
set statement_timeout = 600000;
$groups select 'issues', grp, count(*) from g group by grp order by grp;
$groups, per as (select issue_key, count(*) as n from asks where issue_key is not null group by issue_key)
select 'asks-per-issue', g.grp, count(*), sum(per.n), percentile_disc(0.5) within group (order by per.n),
  percentile_disc(0.9) within group (order by per.n), max(per.n)
from per join g on g.key = per.issue_key group by g.grp order by g.grp;
$groups select 'issues-without-asks', grp, count(*) from g where not exists (select 1 from asks k where k.issue_key = g.key) group by grp order by grp;
$groups select 'asks-placement', coalesce(g.grp, 'no-issue'), count(*), count(*) filter (where k.block_artifact_id is not null),
  count(*) filter (where k.anchor is not null), count(*) filter (where k.artifact_id is not null)
from asks k left join g on g.key = k.issue_key group by 2 order by 2;
$groups, per as (select k.id, k.issue_key, count(c.id) as n from asks k left join comments c on c.ask_id = k.id group by k.id, k.issue_key)
select 'comments-per-ask', coalesce(g.grp, 'no-issue'), count(*), sum(per.n), percentile_disc(0.5) within group (order by per.n),
  percentile_disc(0.9) within group (order by per.n), max(per.n)
from per left join g on g.key = per.issue_key group by 2 order by 2;
$groups, per as (select issue_key, count(*) as n from comments where issue_key is not null group by issue_key)
select 'comments-per-issue', g.grp, count(*), sum(per.n), percentile_disc(0.5) within group (order by per.n),
  percentile_disc(0.9) within group (order by per.n), max(per.n)
from per join g on g.key = per.issue_key group by g.grp order by g.grp;
$groups, per as (select issue_key, count(*) as n from artifacts where issue_key is not null group by issue_key)
select 'artifacts-per-issue', g.grp, count(*), sum(per.n), percentile_disc(0.5) within group (order by per.n),
  percentile_disc(0.9) within group (order by per.n), max(per.n)
from per join g on g.key = per.issue_key group by g.grp order by g.grp;
$groups select 'comments-placement', coalesce(g.grp, 'no-issue'), count(*), count(*) filter (where c.ask_id is not null),
  count(*) filter (where c.reply_to is not null), count(*) filter (where c.artifact_id is not null), count(*) filter (where c.anchor is not null)
from comments c left join g on g.key = c.issue_key group by 2 order by 2;
$groups, per as (select issue_key, count(*) as n from asks where issue_key is not null group by issue_key order by n desc limit 15)
select 'top-asks', per.issue_key, g.grp, per.n, (select count(*) from comments c where c.issue_key = per.issue_key),
  (select count(*) from comments c join asks k on k.id = c.ask_id where k.issue_key = per.issue_key),
  coalesce((select a.id::text from artifacts a where a.issue_key = per.issue_key and a.is_primary), '')
from per join g on g.key = per.issue_key order by per.n desc;
$groups, per as (select issue_key, count(*) as n from comments where issue_key is not null group by issue_key order by n desc limit 15)
select 'top-comments', per.issue_key, g.grp, per.n, (select count(*) from asks k where k.issue_key = per.issue_key),
  coalesce((select a.id::text from artifacts a where a.issue_key = per.issue_key and a.is_primary), '')
from per join g on g.key = per.issue_key order by per.n desc;
select 'stats', tablename, attname, n_distinct, null_frac, left(most_common_vals::text, 240), left(most_common_freqs::text, 120)
from pg_stats where schemaname = 'public' and (tablename, attname) in (('comments', 'issue_key'), ('comments', 'ask_id'),
  ('comments', 'reply_to'), ('comments', 'artifact_id'), ('asks', 'issue_key'), ('asks', 'block_artifact_id'), ('asks', 'artifact_id'),
  ('artifacts', 'issue_key'), ('artifacts', 'is_primary'))
order by 2, 3;
select 'rows', relname, reltuples::bigint, pg_relation_size(oid) from pg_class
where relnamespace = 'public'::regnamespace and relname in ('issues', 'artifacts', 'asks', 'comments', 'messages') order by 2;
STATS
  qf dispatch "$dir/stats.sql" > "$dir/stats.txt" 2>&1 || say "$tag-FAILED read the copy's asks and comments: $(head -c 300 "$dir/stats.txt" | tr '\n' ' ')"
  sed "s/^/$P-$tag-STAT /" "$dir/stats.txt"
}

# scope_early DIR: scope_read of the shipped statement (SCOPE_STATEMENT) on the seeded database,
# before any Dispatch has run it, uploaded at once as <nn>-scope-early.tar.gz, so the plan is known
# hours before the drain.
scope_early() {
  local dir=$1 archive
  mkdir -p "$dir" && cp -f "$SCOPE_STATEMENT" "$dir/statement.sql" || { say "SCOPE-EARLY-FAILED stage the statement in $dir"; return 0; }
  say "SCOPE-EARLY statement bytes=$(wc -c < "$dir/statement.sql") sha256=$(sha256sum "$dir/statement.sql" | cut -d' ' -f1)"
  scope_read "$dir" SCOPE-EARLY
  archive=$OUT/$(printf '%02d' "$PHASE_N")-scope-early.tar.gz
  tar -czf "$archive" -C "$(dirname "$dir")" "$(basename "$dir")" && upload "$archive" ||
    say "SCOPE-EARLY-FAILED archive or upload $archive"
}

# scope_diag DIR: as the template's drain starts, the statement as the server runs it and what it
# costs the server, then scope_read with that text. pg_stat_statements.track_planning is turned on
# for the rest of the run, so the drain's statements carry their planning counts (drain_stats' plans).
# 1. The text from pg_stat_statements: after a reset, an entry first made by a statement the server
#    had already prepared keeps its source text (no parse, so no constant to normalize); a text with
#    $2 was parsed anew and normalized, and is read again after another reset, three times at most.
#    It is compared with the text scope_early read (SCOPE_STATEMENT).
# 2. Its calls and plans over a minute of the server's own runs, before any read of ours: plans
#    near calls are custom plans, plans far below calls a cached generic plan.
scope_diag() {
  local dir=$1 attempt queryid=''
  mkdir -p "$dir" || { say "SCOPE-DIAG-FAILED create $dir"; return 0; }
  { q postgres 'alter system set pg_stat_statements.track_planning = on' && q postgres 'select pg_reload_conf()'; } > /dev/null ||
    { say "SCOPE-DIAG-FAILED turn on pg_stat_statements.track_planning"; return 0; }
  for attempt in 1 2 3; do
    q postgres 'select pg_stat_statements_reset()' > /dev/null || { say "SCOPE-DIAG-FAILED reset pg_stat_statements"; return 0; }
    queryid=''
    for _ in $(seq 150); do
      sleep 2
      queryid=$(q postgres "select s.queryid from pg_stat_statements s join pg_database d on d.oid = s.dbid
        where d.datname = 'dispatch' and ltrim(s.query, E' \t\n') like 'with recursive%'
          and strpos(s.query, 'scoped_asks as (') > 0 and strpos(s.query, 'scoped_comments(id) as (') > 0
        limit 1") || { say "SCOPE-DIAG-FAILED read pg_stat_statements"; return 0; }
      [ -z "$queryid" ] || break
    done
    [ -n "$queryid" ] || { say "SCOPE-DIAG-FAILED the server ran no scope statement in 300 s"; return 0; }
    q postgres "select s.query from pg_stat_statements s join pg_database d on d.oid = s.dbid
      where d.datname = 'dispatch' and s.queryid = $queryid" > "$dir/statement.sql" ||
      { say "SCOPE-DIAG-FAILED read the statement's text"; return 0; }
    if grep -q '\$1' "$dir/statement.sql" && ! grep -qE '\$([2-9]|[1-9][0-9])' "$dir/statement.sql"; then break; fi
    say "SCOPE-DIAG statement text of queryid $queryid is normalized (attempt $attempt): $(grep -oE '\$[0-9]+' "$dir/statement.sql" | sort -u | tr '\n' ' ')"
    queryid=''
  done
  [ -n "$queryid" ] || { say "SCOPE-DIAG-FAILED no source text of the scope statement after 3 resets"; return 0; }
  say "SCOPE-DIAG statement queryid=$queryid bytes=$(wc -c < "$dir/statement.sql") sha256=$(sha256sum "$dir/statement.sql" | cut -d' ' -f1) ($dir/statement.sql)"
  if cmp -s "$dir/statement.sql" "$SCOPE_STATEMENT"; then
    say "SCOPE-DIAG the server's text is the one scope_early read"
  else
    say "SCOPE-DIAG-FAILED the server's text differs from the one scope_early read ($(basename "$SCOPE_STATEMENT"))"
  fi
  sleep 60
  q postgres "select s.calls, s.plans, round(s.mean_exec_time::numeric, 1), round(s.mean_plan_time::numeric, 2), s.rows,
      s.shared_blks_hit / greatest(s.calls, 1), s.shared_blks_read / greatest(s.calls, 1)
    from pg_stat_statements s join pg_database d on d.oid = s.dbid where d.datname = 'dispatch' and s.queryid = $queryid" \
    > "$dir/server.txt" 2>&1 || say "SCOPE-DIAG-FAILED read the server's calls and plans"
  say "SCOPE-DIAG server fields=calls|plans|mean_exec_ms|mean_plan_ms|rows|shared_blks_hit_per_call|shared_blks_read_per_call $(head -n 1 "$dir/server.txt")"
  scope_read "$dir" SCOPE-DIAG
}

# check_store_block_index BUILD EVIDENCE: exactly one read-only observation immediately before
# capture, inside what BUILD's wait left of its budget; new work after the setup wait is a
# failure, not another wait or a request retry.
check_store_block_index() {
  local build=$1 evidence=$2 elapsed
  store_block_index_counts "$build"
  elapsed=$((SECONDS - READINESS_STARTED))
  store_block_index_record "$build" pre-capture "$elapsed" "$evidence"
  [ "$elapsed" -lt "$READINESS_LIMIT" ] ||
    fail "READINESS build=$build: the pre-capture check ended after its $READINESS_LIMIT-second setup budget"
  [ "$BLOCK_INDEX_COUNTS" = '0|0|0|0|0|0' ] ||
    fail "READINESS build=$build: nonzero block/window/text debt immediately before capture"
}

# ---- the owed windows of a load window -------------------------------------------------------------
# The architect's first case (dispatch://INFRA-7290/comment/20cdd3cf-e5f0-4fa2-8e62-5b1c45472abc;
# the parent's plan, dispatch://INFRA-7290/comment/b2758d43-8279-4ef2-8dd5-0827d3505942, agreed with
# its per-kind reading in dispatch://INFRA-7290/comment/77fc0d72-41bd-4aaa-8aec-f3cf232767d9): each
# load window's clone owes production's count of each kind of window before its clock, and its
# worker writes them through the window as production's does. The captures still wait for zero.

# owe_production_windows BUILD EVIDENCE: the running clone (database dispatch) made to owe, in one
# transaction, production's count of each kind of window (PRODUCTION_OWED_WINDOWS, run.sh,
# "<kind>=<count>" once for each of WINDOW_KINDS): for each kind, the target less the rows already
# owed more rows are marked owed (windows_owed_at = now()), chosen among the kind's eligible rows
# that are not owed (window_kind) in the fixed order md5(<owner id>::text ||
# 'infra-7290-production-owed'), so every window's clone owes the same rows. A kind with fewer
# eligible rows than its target owes all of them, and its shortfall is the rest of the target.
# Every row it owes and every row already owed is kept with the marker it carries in
# loadtest.owed_windows, in this clone's own database; a schema loadtest already there (one the
# template carried) fails the step. One line per kind, WINDOW-OWE build=<b> kind=<k> target=<n>
# eligible=<n> owed=<n> shortfall=<n> (eligible: the kind's eligible rows, owed or not; owed: the
# rows it owes after the step), to the log and EVIDENCE; WINDOW_OWED keeps them as
# "kind|target|eligible|owed|shortfall" for window_debt_end. Returns 1 on any failure; a failed
# statement changes nothing.
owe_production_windows() {
  local build=$1 evidence=$2 word kind t a o n=0 ctes='' kept='' summary='' rows i line
  local -a words kinds lines
  local -A target=()
  WINDOW_OWED=''
  read -ra words <<< "${PRODUCTION_OWED_WINDOWS:-}"
  for word in "${words[@]}"; do
    kind=${word%%=*}
    if ! [[ $word =~ ^[a-z]+=[0-9]+$ && " $WINDOW_KINDS " == *" $kind "* && -z ${target[$kind]:-} ]]; then
      say "WINDOW-OWE build=$build: PRODUCTION_OWED_WINDOWS='${PRODUCTION_OWED_WINDOWS:-}' is not one count of each kind ($WINDOW_KINDS)"
      return 1
    fi
    target[$kind]=${word#*=}
  done
  read -ra kinds <<< "$WINDOW_KINDS"
  for kind in "${kinds[@]}"; do
    t=${target[$kind]:-}
    [ -n "$t" ] ||
      { say "WINDOW-OWE build=$build: PRODUCTION_OWED_WINDOWS='${PRODUCTION_OWED_WINDOWS:-}' names no count of $kind"; return 1; }
    window_kind "$kind" '    '
    a=$WINDOW_ALIAS o=$WINDOW_OWNER n=$((n + 1))
    ctes+="
  ${kind}_eligible as (
    select $a.$o as owner, $a.windows_owed_at as owed_at
    from $WINDOW_FROM
    where ($WINDOW_ELIGIBLE)
  ),
  ${kind}_owed as (
    update $WINDOW_TABLE $a set windows_owed_at = now()
    from (
      select owner from ${kind}_eligible where owed_at is null
      order by md5(owner::text || 'infra-7290-production-owed')
      limit greatest($t - (select count(*) from ${kind}_eligible where owed_at is not null), 0)
    ) chosen
    where $a.$o = chosen.owner
    returning $a.$o as owner, $a.windows_owed_at as owed_at
  ),"
    [ -z "$kept" ] || kept+=$'\n    union all '
    kept+="select '$kind', owner::text, owed_at from ${kind}_eligible where owed_at is not null
    union all select '$kind', owner::text, owed_at from ${kind}_owed"
    [ -z "$summary" ] || summary+=$'\n  union all\n'
    summary+="  select $n as position, '$kind' as kind, $t::bigint as target,
    (select count(*) from ${kind}_eligible) as eligible,
    (select count(*) from ${kind}_eligible where owed_at is not null) + (select count(*) from ${kind}_owed) as owed"
  done
  # One string of statements is one transaction (psql -c): the schema, the table and every
  # kind's marks commit together or not at all.
  rows=$(q dispatch "create schema loadtest;
create table loadtest.owed_windows (
  kind text not null, owner text not null, owed_at timestamptz not null, primary key (kind, owner)
);
with$ctes
  kept as (
    insert into loadtest.owed_windows (kind, owner, owed_at)
    $kept
  )
select kind, target, eligible, owed, greatest(target - owed, 0) from (
$summary
) owe order by position") ||
    { say "WINDOW-OWE build=$build: the statement that owes production's windows failed; the clone owes none of them"; return 1; }
  mapfile -t lines <<< "$rows"
  [ "${#lines[@]}" = "${#kinds[@]}" ] ||
    { say "WINDOW-OWE build=$build: the owe step answered ${#lines[@]} lines for ${#kinds[@]} kinds"; return 1; }
  for i in "${!kinds[@]}"; do
    [[ ${lines[i]} =~ ^${kinds[i]}\|([0-9]+)\|([0-9]+)\|([0-9]+)\|([0-9]+)$ ]] ||
      { say "WINDOW-OWE build=$build: the owe step answered '${lines[i]}' for ${kinds[i]}"; return 1; }
    line="WINDOW-OWE build=$build kind=${kinds[i]} target=${BASH_REMATCH[1]} eligible=${BASH_REMATCH[2]} owed=${BASH_REMATCH[3]} shortfall=${BASH_REMATCH[4]}"
    say "$line"
    printf '%s-%s\n' "$P" "$line" >> "$evidence" || { say "WINDOW-OWE build=$build: save evidence $evidence"; return 1; }
  done
  WINDOW_OWED=$rows
}

# window_debt_read BUILD STAGE EVIDENCE: one reading of the counts in a load window, as
# store_block_index_counts reads them and store_block_index_record keeps them, inside a budget of
# its own (readiness_budget BUILD-window 300); sets WINDOW_DEBT_COUNTS. It runs in a subshell, so
# a failed read (their fail) ends this reading and not the run, prints WINDOW-DEBT-FAILED rather
# than FAILED (the line that marks the run's end), and leaves every setup budget as it was.
window_debt_read() {
  local build=$1 stage=$2 evidence=$3
  { WINDOW_DEBT_COUNTS=$(
    fail() { say "WINDOW-DEBT-FAILED build=$build stage=$stage: $*" >&3; exit 1; }
    readiness_budget "$build-window" 300
    store_block_index_counts "$build-window" >&3 &&
      store_block_index_record "$build-window" "$stage" "$((SECONDS - READINESS_STARTED))" "$evidence" >&3 &&
      printf '%s' "$BLOCK_INDEX_COUNTS"
  ); } 3>&1
}

# window_debt_start BUILD LOG EVIDENCE: a load window's start reading, after owe_production_windows
# and before its clock: the counts (stage window-start), then the offset the step's Dispatch log
# LOG has reached. Sets WINDOW_DEBT_START (the six counts), WINDOW_DEBT_LOG ("<device> <inode>
# <bytes>") and WINDOW_DEBT_STARTED ($SECONDS at that offset) for window_debt_end. Returns 1 if
# either fails.
window_debt_start() {
  local build=$1 log=$2 evidence=$3
  WINDOW_DEBT_START='' WINDOW_DEBT_LOG=''
  window_debt_read "$build" window-start "$evidence" || return 1
  WINDOW_DEBT_START=$WINDOW_DEBT_COUNTS
  WINDOW_DEBT_LOG=$(stat -Lc '%d %i %s' "$log") || { say "WINDOW-DEBT build=$build: read the offset of $log"; return 1; }
  WINDOW_DEBT_STARTED=$SECONDS
}

# window_log_passes LOG DEVICE INODE OFFSET: of LOG's complete lines past byte OFFSET, "<passes>
# <lines> <windows> <texts> <end>": the block-index lease's passes (msg="dispatch duty: leased pass
# ran" with lease=block-index, one each pass, duty/exclusive.go), the worker's msg="dispatch: block
# index" lines (one each pass that did work, docs.blockIndexTick), the sums of their windows= and
# texts=, and the byte those complete lines end at. A last line not yet ended is left out. LOG must
# still be the file the offset was read from (DEVICE, INODE), at least OFFSET bytes long.
window_log_passes() {
  python3 - "$@" << 'WINDOW_LOG'
import os, re, sys
path, device, inode, offset = sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), int(sys.argv[4])
with open(path, "rb") as log:
    st = os.fstat(log.fileno())
    if (st.st_dev, st.st_ino) != (device, inode) or st.st_size < offset:
        sys.exit(f"{path} is no longer the log of device {device} inode {inode} with at least {offset} bytes")
    log.seek(offset)
    data = log.read(st.st_size - offset)
data = data[: data.rfind(b"\n") + 1]
passes = lines = windows = texts = 0
for line in data.splitlines():
    if re.search(rb' msg="dispatch duty: leased pass ran"(?: .*)? lease=block-index(?: |$)', line):
        passes += 1
    elif re.search(rb' msg="dispatch: block index"(?: |$)', line):
        w = re.search(rb" windows=(\d+)(?: |$)", line)
        t = re.search(rb" texts=(\d+)(?: |$)", line)
        if not (w and t):
            sys.exit(f"a block index line without windows= and texts=: {line[:300]!r}")
        lines += 1
        windows += int(w.group(1))
        texts += int(t.group(1))
print(passes, lines, windows, texts, offset + len(data))
WINDOW_LOG
}

# window_debt_end BUILD LOG EVIDENCE JSON: a load window's end reading, after its driver and
# statements_snapshot. The counts again (stage window-end); then per kind, of the rows
# loadtest.owed_windows holds: untouched, still owed at their owed_at; windowed_cleared, now not
# owed (the worker wrote their windows, which set the marker to null; an owner gone since counts
# here too); owed_again, owed at a later time than their owed_at (windowed, then owed again after
# the owe step); and new, the rows owed now (as the counts read them) that the table does not hold;
# then, from LOG since window_debt_start's offset, the block-index passes, the block-index lines
# and the sums of their windows and texts. Prints, beside production's figures (WINDOW_OWED's
# targets; PRODUCTION_BLOCK_INDEX_HOUR and PRODUCTION_TEXT_QUEUE, run.sh), one WINDOW-DEBT line per
# kind (fall: start less end), one WINDOW-PASSES line (seconds: from the offset to the log's read)
# and one WINDOW-TEXT-QUEUE line, to the log and EVIDENCE, and writes all of it to JSON. Returns
# 1, WINDOW_DEBT_ERROR naming the part, if any part fails.
window_debt_end() {
  local build=$1 log=$2 evidence=$3 json=$4 kind a o n=0 sql='' rows logged seconds i line table=''
  local start end
  local -a kinds owe classes starts ends passes orow crow out
  WINDOW_DEBT_ERROR=''
  [ -n "${WINDOW_OWED:-}" ] && [ -n "${WINDOW_DEBT_START:-}" ] && [ -n "${WINDOW_DEBT_LOG:-}" ] ||
    { WINDOW_DEBT_ERROR="no owe step (owe_production_windows) and start reading (window_debt_start) before it"; return 1; }
  [[ ${PRODUCTION_BLOCK_INDEX_HOUR:-} =~ ^passes=[0-9]+\ windows=[0-9]+\ texts=[0-9]+$ && ${PRODUCTION_TEXT_QUEUE:-} =~ ^[0-9]+$ ]] ||
    { WINDOW_DEBT_ERROR="production's figures PRODUCTION_BLOCK_INDEX_HOUR='${PRODUCTION_BLOCK_INDEX_HOUR:-}' PRODUCTION_TEXT_QUEUE='${PRODUCTION_TEXT_QUEUE:-}' are not counts"; return 1; }
  window_debt_read "$build" window-end "$evidence" || { WINDOW_DEBT_ERROR="read the counts at the window's end"; return 1; }
  read -ra kinds <<< "$WINDOW_KINDS"
  for kind in "${kinds[@]}"; do
    window_kind "$kind" '      '
    a=$WINDOW_ALIAS o=$WINDOW_OWNER n=$((n + 1))
    [ -z "$sql" ] || sql+=$'\n  union all\n'
    sql+="  select $n as position, '$kind' as kind,
    count(*) filter (where e.windows_owed_at is null) as windowed_cleared,
    count(*) filter (where e.windows_owed_at > w.owed_at) as owed_again,
    count(*) filter (where e.windows_owed_at = w.owed_at) as untouched,
    count(*) as recorded,
    (select count(*) from $WINDOW_FROM
     where $a.windows_owed_at is not null and ($WINDOW_ELIGIBLE)
       and not exists (select 1 from loadtest.owed_windows k where k.kind = '$kind' and k.owner = $a.$o::text)) as new
  from loadtest.owed_windows w left join $WINDOW_TABLE e on e.$o = w.owner::uuid
  where w.kind = '$kind'"
  done
  rows=$(q dispatch "select kind, windowed_cleared, owed_again, untouched, recorded, new from (
$sql
) classes order by position") || { WINDOW_DEBT_ERROR="classify the rows of loadtest.owed_windows"; return 1; }
  # The device, inode and offset are three words of WINDOW_DEBT_LOG.
  # shellcheck disable=SC2086
  logged=$(window_log_passes "$log" $WINDOW_DEBT_LOG) ||
    { WINDOW_DEBT_ERROR="read the block-index lines of $log since byte ${WINDOW_DEBT_LOG##* }"; return 1; }
  seconds=$((SECONDS - WINDOW_DEBT_STARTED))
  mapfile -t owe <<< "$WINDOW_OWED"
  mapfile -t classes <<< "$rows"
  IFS='|' read -ra starts <<< "$WINDOW_DEBT_START"
  IFS='|' read -ra ends <<< "$WINDOW_DEBT_COUNTS"
  read -ra passes <<< "$logged"
  [ "${#owe[@]}" = "${#kinds[@]}" ] && [ "${#classes[@]}" = "${#kinds[@]}" ] && [ "${#passes[@]}" = 5 ] ||
    { WINDOW_DEBT_ERROR="the owe step, the classification or the log answered an unexpected shape"; return 1; }
  for i in "${!kinds[@]}"; do
    IFS='|' read -ra orow <<< "${owe[i]}"
    IFS='|' read -ra crow <<< "${classes[i]}"
    [ "${orow[0]}" = "${kinds[i]}" ] && [[ ${classes[i]} =~ ^${kinds[i]}(\|[0-9]+){5}$ ]] ||
      { WINDOW_DEBT_ERROR="the classification answered '${classes[i]}' for ${kinds[i]}"; return 1; }
    start=${starts[i + 1]} end=${ends[i + 1]}
    out+=("WINDOW-DEBT build=$build kind=${kinds[i]} production=${orow[1]} start=$start end=$end fall=$((start - end)) windowed_cleared=${crow[1]} owed_again=${crow[2]} untouched=${crow[3]} new=${crow[5]}")
    table+="${table:+$'\n'}${kinds[i]} ${orow[1]} ${orow[2]} ${orow[3]} ${orow[4]} $start $end $((start - end)) ${crow[1]} ${crow[2]} ${crow[3]} ${crow[5]} ${crow[4]}"
  done
  out+=("WINDOW-PASSES build=$build seconds=$seconds passes=${passes[0]} lines=${passes[1]} windows=${passes[2]} texts=${passes[3]} production_per_hour=\"$PRODUCTION_BLOCK_INDEX_HOUR\"")
  out+=("WINDOW-TEXT-QUEUE build=$build start=${starts[5]} end=${ends[5]} production=$PRODUCTION_TEXT_QUEUE")
  for line in "${out[@]}"; do
    say "$line"
    printf '%s-%s\n' "$P" "$line" >> "$evidence" || { WINDOW_DEBT_ERROR="save evidence $evidence"; return 1; }
  done
  jq -n --arg build "$build" --arg targets "${PRODUCTION_OWED_WINDOWS:-}" --arg kinds "$table" \
    --arg passes "$logged" --argjson seconds "$seconds" --arg hour "$PRODUCTION_BLOCK_INDEX_HOUR" \
    --argjson text_start "${starts[5]}" --argjson text_end "${ends[5]}" --argjson text_production "$PRODUCTION_TEXT_QUEUE" \
    --arg start "$WINDOW_DEBT_START" --arg end "$WINDOW_DEBT_COUNTS" --arg log "$log" --arg log_start "$WINDOW_DEBT_LOG" '
    def counts($names): . as $values | [$names, ($values | map(tonumber))] | transpose | map({(.[0]): .[1]}) | add;
    {build: $build, production_owed_windows: $targets,
     kinds: [$kinds | split("\n")[] | split(" ") | {kind: .[0]} + (.[1:] | counts(["production", "eligible",
       "owed", "shortfall", "start", "end", "fall", "windowed_cleared", "owed_again", "untouched", "new", "recorded"]))],
     passes: ({seconds: $seconds} + ($passes | split(" ") | .[0:4] | counts(["passes", "lines", "windows", "texts"]))
       + {production_per_hour: ($hour | split(" ") | map(split("=") | {(.[0]): (.[1] | tonumber)}) | add)}),
     text_queue: {start: $text_start, end: $text_end, production: $text_production},
     counts: {fields: "document_index|document_windows|comment_windows|message_windows|ask_windows|refs_grammar",
       start: $start, end: $end},
     log: ($log_start | split(" ") | {path: $log, device: .[0], inode: .[1], start_offset: (.[2] | tonumber),
       end_offset: ($passes | split(" ") | .[4] | tonumber)})}' > "$json.partial" && mv -f "$json.partial" "$json" ||
    { WINDOW_DEBT_ERROR="write $json"; return 1; }
}

# clear_owed_windows BUILD EVIDENCE: before the coverage phase reads task 5's statements on
# base-load's clone, which must not run beside or log worker work the owe step created (the
# parent's decision), the step's marks the worker has not reached are taken back: in one statement,
# windows_owed_at set to null on exactly the rows whose marker still equals their
# loadtest.owed_windows owed_at. Their windows were written before the owe and still stand, so
# that is their settled state again; every other row is left as it is. One WINDOW-CLEAR line per
# kind (recorded: the rows the table holds; cleared: the rows this clears; windowed: those the
# worker had windowed; owed_again: those owed again since, which stay owed), then the counts once
# more (stage coverage-start, inside a budget of its own, readiness_budget BUILD-coverage 300) and
# one COVERAGE-WINDOW-DEBT line that names the debt left, rows owed again included: coverage runs
# beside it and never required zero. A clone with no loadtest.owed_windows (no window owed
# anything there) has nothing to clear. A failed statement or read fails the run, as the coverage
# phase's other setup does.
clear_owed_windows() {
  local build=$1 evidence=$2 present kind a o n=0 ctes='' summary='' rows i line again=0 debt
  local documents windows comments messages asks texts
  local -a kinds lines
  present=$(q dispatch "select to_regclass('loadtest.owed_windows') is not null") ||
    fail "WINDOW-CLEAR build=$build: read whether this clone holds loadtest.owed_windows"
  case $present in
    f)
      line="WINDOW-CLEAR build=$build: no loadtest.owed_windows on this clone: no window owed anything here, nothing to clear"
      say "$line"
      printf '%s-%s\n' "$P" "$line" >> "$evidence" || fail "WINDOW-CLEAR build=$build: save evidence $evidence"
      ;;
    t)
      read -ra kinds <<< "$WINDOW_KINDS"
      for kind in "${kinds[@]}"; do
        window_kind "$kind" '    '
        a=$WINDOW_ALIAS o=$WINDOW_OWNER n=$((n + 1))
        ctes+="${ctes:+,}
  ${kind}_cleared as (
    update $WINDOW_TABLE $a set windows_owed_at = null
    from loadtest.owed_windows w
    where w.kind = '$kind' and $a.$o = w.owner::uuid and $a.windows_owed_at = w.owed_at
    returning 1
  )"
        [ -z "$summary" ] || summary+=$'\n  union all\n'
        summary+="  select $n as position, '$kind' as kind, count(*) as recorded,
    (select count(*) from ${kind}_cleared) as cleared,
    count(*) filter (where e.windows_owed_at is null) as windowed,
    count(*) filter (where e.windows_owed_at > w.owed_at) as owed_again
  from loadtest.owed_windows w left join $WINDOW_TABLE e on e.$o = w.owner::uuid
  where w.kind = '$kind'"
      done
      rows=$(q dispatch "with$ctes
select kind, recorded, cleared, windowed, owed_again from (
$summary
) cleared_rows order by position") || fail "WINDOW-CLEAR build=$build: clear the owed windows the worker did not reach"
      mapfile -t lines <<< "$rows"
      [ "${#lines[@]}" = "${#kinds[@]}" ] || fail "WINDOW-CLEAR build=$build: the clear answered ${#lines[@]} lines for ${#kinds[@]} kinds"
      for i in "${!kinds[@]}"; do
        [[ ${lines[i]} =~ ^${kinds[i]}\|([0-9]+)\|([0-9]+)\|([0-9]+)\|([0-9]+)$ ]] ||
          fail "WINDOW-CLEAR build=$build: the clear answered '${lines[i]}' for ${kinds[i]}"
        line="WINDOW-CLEAR build=$build kind=${kinds[i]} recorded=${BASH_REMATCH[1]} cleared=${BASH_REMATCH[2]} windowed=${BASH_REMATCH[3]} owed_again=${BASH_REMATCH[4]}"
        again=$((again + BASH_REMATCH[4]))
        say "$line"
        printf '%s-%s\n' "$P" "$line" >> "$evidence" || fail "WINDOW-CLEAR build=$build: save evidence $evidence"
      done
      ;;
    *) fail "WINDOW-CLEAR build=$build: read whether this clone holds loadtest.owed_windows: psql answered '$present'" ;;
  esac
  readiness_budget "$build-coverage" 300
  store_block_index_counts "$build-coverage"
  store_block_index_record "$build-coverage" coverage-start "$((SECONDS - READINESS_STARTED))" "$evidence"
  IFS='|' read -r documents windows comments messages asks texts <<< "$BLOCK_INDEX_COUNTS"
  if [ "$BLOCK_INDEX_COUNTS" = '0|0|0|0|0|0' ] && [ "$again" = 0 ]; then
    debt='debt=zero'
  else
    debt='debt=nonzero (coverage runs beside it; coverage never required zero)'
  fi
  line="COVERAGE-WINDOW-DEBT build=$build owed_again=$again document_index=$documents document_windows=$windows comment_windows=$comments message_windows=$messages ask_windows=$asks refs_grammar=$texts $debt"
  say "$line"
  printf '%s-%s\n' "$P" "$line" >> "$evidence" || fail "WINDOW-CLEAR build=$build: save evidence $evidence"
}

# reset_on NAME LISTENER LOG: stack.sh reset on binary NAME (the database cloned from the template
# dispatch_seed), its log at LOG, with the file store, and with ENVOY_URL at the stub listener
# (LISTENER=stub, stub_listener) or at the stack's own listener (LISTENER=real). With PREWARM=1 in
# its environment, stack.sh reads the clone's relation files into the OS page cache before the
# server starts (prewarm_dispatch, LOADTEST_RESET_PREWARM): a window's database is warm as a
# running production database is, its server as freshly started as before. Prints the PREWARM line.
# Then it waits for a settled ask kept count (kept_settle_dispatch), unless KEPT_SETTLE_AT_RESET=0:
# the template's two boots before its drain, whose database is not yet the settled template, and the
# fill window, whose load starts with the server (run.sh settles it after that window).
reset_on() {
  local name=$1 listener=$2 log=$3 envfile=$LOADTEST_ROOT/dispatch-$1-$2.env
  use_binary "$name"
  cp -f "$DISPATCH_ENV_BASE" "$envfile"
  if [ "$listener" = stub ]; then
    # Appended after stack.sh's own ENVOY_URL and ENVOY_TOKEN, so env -i takes these (spawn).
    printf 'ENVOY_URL=%s\nENVOY_TOKEN=stub\n' "$STUB_URL" >> "$envfile"
  fi
  mkdir -p "$(dirname "$log")"
  local started=$SECONDS
  LOADTEST_RESET_PREWARM=${PREWARM:-} LOADTEST_DISPATCH_ENV=$envfile stack reset "$log" > "$log.reset.out" 2>&1 ||
    { tail -n 60 "$log.reset.out"; tail -n 60 "$log"; fail "stack.sh reset on $name ($listener listener) after $((SECONDS - started)) s"; }
  if [ -n "${PREWARM:-}" ]; then
    grep -h 'prewarm: ' "$log.reset.out" | sed "s/^.*prewarm: /$P-PREWARM build=$name /" | grep . ||
      fail "stack.sh reset on $name printed no prewarm line ($log.reset.out)"
  fi
  if [ "$listener" = stub ]; then
    # Only this clone: the seed keeps its factual, never-expiring listener answer. Advance
    # sent_at as well as expiring it, so a process that already built the old roster cannot
    # reuse builtSent as a newer answer instead of fetching the fixed stub on its next read.
    q dispatch "update route_roster set sent_at = now(), expires_at = now()" > /dev/null ||
      fail "expire the cloned listener roster on $name (stub listener)"
  fi
  SERVING=$name
  DISPATCH_URL=http://127.0.0.1:$(jq -r .ports.dispatch "$LOADTEST_ROOT/stack.json")
  say "RESET $name listener=$listener seconds=$((SECONDS - started)) log=$log $(server_line)"
  [ "${KEPT_SETTLE_AT_RESET:-1}" = 0 ] || kept_settle_dispatch "$name-$listener" "$KEPT_SETTLE_SECONDS"
}

# migrate_on NAME LOG: database dispatch, empty, migrated by build NAME's binary through its own
# migrate command, as stack.sh's launch_dispatch runs it before a start: the stack's base
# environment, the database's URL and the lines of $DISPATCH_ENV_BASE, which reset_on passes to
# every server. No server starts. stack.sh reset cannot do it: since main's 723e5a6f (#11021) it
# installs the commit-time trigger on its clone before Dispatch migrates it, and an empty clone has
# no events table to take it. NAME's binary becomes the stack's (use_binary), as after reset_on.
migrate_on() {
  local name=$1 log=$2 started=$SECONDS line home=$LOADTEST_ROOT/home
  local -a env=("PATH=/usr/local/bin:/usr/bin:/bin" "HOME=$home" "XDG_CONFIG_HOME=$home/.config"
    "XDG_DATA_HOME=$home/.local/share" "XDG_CACHE_HOME=$home/.cache" "XDG_STATE_HOME=$home/.local/state"
    "TMPDIR=$LOADTEST_ROOT/tmp" "DATABASE_URL=$(pg_url dispatch)")
  use_binary "$name"
  while IFS= read -r line; do
    case $line in '' | '#'*) continue ;; esac
    env+=("$line")
  done < "$DISPATCH_ENV_BASE"
  mkdir -p "$home" "$LOADTEST_ROOT/tmp" "$(dirname "$log")"
  env -i "${env[@]}" "$BIN/envoy-dispatch" migrate > "$log" 2>&1 < /dev/null ||
    { tail -n 60 "$log"; fail "dispatch-$name migrate on dispatch after $((SECONDS - started)) s"; }
  say "MIGRATED $name database=dispatch seconds=$((SECONDS - started)) log=$log $(server_line)"
}

# kept_settle_dispatch SERVER BOUND: kept_settle (kept-settle.sh) on the running stack's database
# dispatch, with the psql of the stack's Postgres; an unsettled count at the bound fails the run.
kept_settle_dispatch() {
  PATH="$PGBIN:$PATH" kept_settle "$1" "$2" -h 127.0.0.1 -p "$(pg_port)" -U postgres -d dispatch ||
    fail "the ask kept count of dispatch did not settle on $1 (KEPT-SETTLE lines above)"
}

# The drain tables main's migrations add past 5b70d2ad, named from the code at c565fefa. The one
# source rule's live and bootstrap queues are drained by the forms duty, which every server starts
# with only a lease of its own database (internal/dispatch/docs/refs_forms.go:29-35, 133-164;
# cmd/dispatch/startup_store_loops.go:86) and which runs over the whole database once after a
# deploy; the seed's kinds still unread (refs_one_source_seed_cursor) owe the bootstrap queue rows
# not written yet. file_text owes each file's newest version a read of its bytes from the version's
# insert (migration 20261224024627); the file text extractor, which every server starts with no
# lease (cmd/dispatch/startup_store_loops.go:57), reads each owed row, and a read that fails, as one
# of a file whose bytes the file store lacks does, leaves the row owed and retried for up to a day
# (internal/dispatch/store/file_text.go:76-86). So its drain has ended once no owed row is untried
# (FILE_TEXT_UNTRIED), not once none is owed. The other two have drains that no server here runs, so
# they are counted and not waited on: rows a window adds to them are that side's own write cost.
DRAIN_TABLES=(refs_one_source_owed refs_one_source_seed_owed file_text delivery_owed_envelopes merge_window_base_moves_owed)
FILE_TEXT_UNTRIED="state = 'pending' and failures = 0"
declare -gA DRAIN_UNWAITED=(
  [delivery_owed_envelopes]="not waited on: its drain, the delivery reconcile, idles without a GitHub App key, and the stack's Dispatch environment names no DISPATCH_APP_CLIENT_ID (internal/dispatch/delivery/reconcile.go:179-190, internal/dispatch/auth/app.go:54-58)"
  [merge_window_base_moves_owed]="not waited on: its drain, the merge window reconcile, starts only with DISPATCH_MERGE_WINDOW_REPOS, which the stack does not set (cmd/dispatch/startup_github_loops.go:123-132, settings.go:218-225)"
)

# drains WHEN BUILD [DB]: one DRAIN line per drain table of DB (dispatch): its rows (file_text's owed
# rows, with those untried), the bootstrap queue's with the seed's unread kinds, and whether
# one_source_settle waits for it; or its absence, as to_regclass reads it.
drains() {
  local when=$1 build=$2 db=${3:-dispatch} t n
  for t in "${DRAIN_TABLES[@]}"; do
    [ -n "$(q "$db" "select to_regclass('public.$t')")" ] || { say "DRAIN $when build=$build db=$db $t absent"; continue; }
    if [ "$t" = file_text ]; then
      n="$(q "$db" "select count(*) from public.file_text where state = 'pending'") untried=$(q "$db" "select count(*) from public.file_text where $FILE_TEXT_UNTRIED")" ||
        fail "DRAIN $when build=$build: read $t on $db"
    else
      n=$(q "$db" "select count(*) from public.$t") || fail "DRAIN $when build=$build: read $t on $db"
    fi
    [ "$t" != refs_one_source_seed_owed ] ||
      n="$n seed_kinds_unread=$(q "$db" 'select count(*) from public.refs_one_source_seed_cursor where done_at is null')"
    say "DRAIN $when build=$build db=$db $t=$n ${DRAIN_UNWAITED[$t]:-waited on}"
  done
}

# one_source_settle BUILD WHEN [BOUND [DB]]: the DRAIN lines at WHEN-start, then a wait until the one
# source rule's two queues, the seed's unread kinds and the untried file texts read 0 three times 5 s
# apart (as c-write's and c-page's settles wait), then the DRAIN lines at WHEN-end and
# ONE-SOURCE-SETTLED, its words kept in ONE_SOURCE_SETTLED. A table DB (dispatch) lacks adds nothing.
# A read other than 0 once BOUND seconds (ONE_SOURCE_SETTLE_SECONDS, 7,200) have passed stops the
# run; BOUND 0 holds a database that no server drains to 0 at once.
one_source_settle() {
  local build=$1 when=$2 bound=${3:-${ONE_SOURCE_SETTLE_SECONDS:-7200}} db=${4:-dispatch} started=$SECONDS calm=0 last=0 t term= n
  drains "$when-start" "$build" "$db"
  for t in refs_one_source_owed refs_one_source_seed_owed; do
    [ -z "$(q "$db" "select to_regclass('public.$t')")" ] || term+="${term:+ + }(select count(*) from public.$t)"
  done
  [ -z "$(q "$db" "select to_regclass('public.refs_one_source_seed_cursor')")" ] ||
    term+="${term:+ + }(select count(*) from public.refs_one_source_seed_cursor where done_at is null)"
  [ -z "$(q "$db" "select to_regclass('public.file_text')")" ] ||
    term+="${term:+ + }(select count(*) from public.file_text where $FILE_TEXT_UNTRIED)"
  if [ -z "$term" ]; then
    ONE_SOURCE_SETTLED="$db holds none, so nothing to wait for"
    say "ONE-SOURCE-SETTLED build=$build at=$when db=$db: $ONE_SOURCE_SETTLED"
    return 0
  fi
  while :; do
    n=$(q "$db" "select $term") || fail "ONE-SOURCE build=$build at=$when: read the one source queues of $db"
    if [ "$n" = 0 ]; then calm=$((calm + 1)); else calm=0; fi
    [ "$calm" -lt 3 ] || break
    [ "$n" = 0 ] || [ $((SECONDS - started)) -lt "$bound" ] ||
      fail "ONE-SOURCE build=$build at=$when: $db's one source queues, the seed's unread kinds and the untried file texts owe $n after $((SECONDS - started)) s (bound $bound s)"
    [ $((SECONDS - last)) -lt 60 ] || { say "ONE-SOURCE-SETTLE build=$build at=$when seconds=$((SECONDS - started)) owed=$n"; last=$SECONDS; }
    sleep 5
  done
  drains "$when-end" "$build" "$db"
  ONE_SOURCE_SETTLED="read 0 after $((SECONDS - started)) s"
  say "ONE-SOURCE-SETTLED build=$build at=$when db=$db $ONE_SOURCE_SETTLED"
}

# cpu_sample OUT: appends one line to OUT: the time, the pod's cgroup cpu.stat (usage_usec,
# nr_throttled, throttled_usec), /proc/pressure/cpu's some and full totals and avg10, and the CPU
# seconds so far of every postgres and every envoy-dispatch process (utime + stime). A source the
# pod cannot read is named unreadable.
cpu_sample() {
  local stat pressure procs
  stat=$(awk '$1 ~ /^(usage_usec|nr_throttled|throttled_usec)$/ { printf "%s=%s ", $1, $2 }' /sys/fs/cgroup/cpu.stat 2> /dev/null)
  pressure=$(awk '{ for (i = 2; i <= NF; i++) { split($i, kv, "="); printf "psi_%s_%s=%s ", $1, kv[1], kv[2] } }' /proc/pressure/cpu 2> /dev/null)
  procs=$(cat /proc/[0-9]*/stat 2> /dev/null | awk -v tck="$(getconf CLK_TCK)" '{
      c = $0; sub(/^[^(]*\(/, "", c); comm = c; sub(/\).*$/, "", comm); sub(/^[^)]*\) /, "", c); split(c, f, " ")
      if (comm == "postgres") pg += f[12] + f[13]; else if (comm == "envoy-dispatch") d += f[12] + f[13]
    } END { printf "postgres_cpu_s=%.2f envoy_dispatch_cpu_s=%.2f", pg / tck, d / tck }')
  printf 'CPU-SAMPLE at=%s %s%s%s\n' "$(date -u +%FT%TZ)" "${stat:-cpu.stat=unreadable }" "${pressure:-pressure=unreadable }" "${procs:-procs=unreadable}" >> "$1"
}

# cpu_sampler_start OUT: a cpu_sample into OUT now and each minute after, in the background, until
# cpu_sampler_stop, which takes one last sample. CPU_SAMPLER is its pid.
cpu_sampler_start() {
  CPU_SAMPLES=$1
  : > "$CPU_SAMPLES"
  # The trap ends the minute's sleep with the loop, so no sleep outlives cpu_sampler_stop.
  ( trap 'kill "$nap" 2> /dev/null; exit 0' TERM; while :; do cpu_sample "$CPU_SAMPLES"; sleep 60 & nap=$!; wait "$nap"; done ) &
  CPU_SAMPLER=$!
}
cpu_sampler_stop() {
  [ -n "${CPU_SAMPLER:-}" ] || return 0
  kill "$CPU_SAMPLER" 2> /dev/null
  wait "$CPU_SAMPLER" 2> /dev/null
  CPU_SAMPLER=''
  cpu_sample "$CPU_SAMPLES"
  say "CPU-SAMPLES $(wc -l < "$CPU_SAMPLES") lines in $CPU_SAMPLES"
}

# stub_listener ROSTER: stub-envoy.py on port 0 with the roster file ROSTER; sets STUB_URL.
stub_listener() {
  local log=$LOADTEST_ROOT/logs/stub-envoy.log port=''
  [ -z "${STUB_PID:-}" ] || { kill "$STUB_PID" 2> /dev/null; wait "$STUB_PID" 2> /dev/null; }
  python3 -u /work/job/stub-envoy.py "$1" > "$log" 2>&1 &
  STUB_PID=$!
  for _ in $(seq 1 100); do
    port=$(sed -n 's/^stub-envoy listening on 127\.0\.0\.1:\([0-9]*\)$/\1/p' "$log" | head -n1)
    [ -n "$port" ] && break
    sleep 0.1
  done
  [ -n "$port" ] || { cat "$log"; fail "stub-envoy reported no port"; }
  STUB_URL=http://127.0.0.1:$port
}

# The stack's credentials, as files of curl headers (mode 600), so no token reaches an argument:
# the agent token (stack.json's dispatch_token) and a person under header identity.
PERSON=loadgen-person@example.invalid
write_credentials() {
  umask 077
  jq -r '"Authorization: Bearer \(.dispatch_token)"' "$LOADTEST_ROOT/stack.json" > "$LOADTEST_ROOT/agent.headers"
  printf 'X-Dispatch-User: %s\n' "$PERSON" > "$LOADTEST_ROOT/person.headers"
  : > "$LOADTEST_ROOT/none.headers"
  umask 022
}

# api CRED METHOD PATH [CURL_ARGS...]: one request to the running Dispatch, its body to stdout (or
# where CURL_ARGS send it). CRED names a header file of write_credentials: agent, person or none.
api() {
  local cred=$1 method=$2 path=$3
  shift 3
  curl -sS -X "$method" -A loadgen-issue-reads-job -H @"$LOADTEST_ROOT/$cred.headers" "$@" "$DISPATCH_URL$path"
}
