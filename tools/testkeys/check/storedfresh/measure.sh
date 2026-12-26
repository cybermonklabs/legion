#!/usr/bin/env bash
# What a build Job without PostgreSQL and NATS gives for a Go test program of packages/envoy.
#
#   tools/testkeys/check/storedfresh/measure.sh <./package dir>...
#
# This answers one question with a number: if the executed reference of c-stored-equals-fresh were
# made inside a --script pod, how much of each program would it reach? The runner starts PostgreSQL
# and NATS for a manifest-backed Job alone, and `ad0ac473f84` (2026-12-24, #11787) deleted
# .github/ci-images.yaml from main, so a pod at a commit of main since then has neither. For each
# program it builds the test binary, lists its names,
# runs it uncached and verbose, and prints: the names -test.list gives, the names the run reported,
# and how many tests passed, failed, skipped or never reported a result at all.
#
# A program whose binary does not build, whose list does not print, or whose run does not end is
# named with its reason. Nothing here is a verdict; it is the measurement that says whether the
# in-pod reference can stand in for the Bazel one.
set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../../../.." && pwd)
(($#)) || { echo "usage: measure.sh <./package dir>..." >&2; exit 64; }

W=${SF_OUT:-${TMPDIR:-/tmp}/storedfresh-measure}
mkdir -p "$W" || { echo "FATAL: cannot make $W" >&2; exit 70; }
say() { printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*"; }
say "commit $(git -C "$root" rev-parse HEAD)"
say "LEGION_TEST_PG_DSN=${LEGION_TEST_PG_DSN:-<unset>} LEGION_TEST_NATS_URL=${LEGION_TEST_NATS_URL:-<unset>}"

for dir in "$@"; do
	slug=$(echo "${dir#./}" | tr '/' '_')
	bin=$W/$slug.test
	say "===== $dir"
	start=$(date -u +%s)
	(cd "$root" && CGO_ENABLED=0 GOFLAGS= go test -c -o "$bin" -count=1 "$dir") >"$W/$slug.build" 2>&1
	build=$?
	say "build exit $build in $(($(date -u +%s) - start))s"
	if [ "$build" -ne 0 ]; then
		tail -n 5 "$W/$slug.build"
		continue
	fi
	start=$(date -u +%s)
	(cd "$root/${dir#./}" && timeout "${SF_LIST_TIMEOUT:-120}" "$bin" -test.list '.*') >"$W/$slug.list" 2>"$W/$slug.list.err"
	list=$?
	say "-test.list exit $list in $(($(date -u +%s) - start))s: $(grep -c '^Test' "$W/$slug.list" 2>/dev/null || echo 0) name(s)"
	[ "$list" -eq 0 ] || tail -n 3 "$W/$slug.list.err"
	start=$(date -u +%s)
	(cd "$root/${dir#./}" && "$bin" -test.v=true -test.count=1 -test.timeout="${SF_TEST_TIMEOUT:-10m}" 2>&1 |
		go tool test2json -t -p "${dir#./}") >"$W/$slug.run.jsonl" 2>"$W/$slug.run.err"
	run=${PIPESTATUS[0]}
	say "the run exited $run in $(($(date -u +%s) - start))s"
	SF_LIST="$W/$slug.list" python3 - "$W/$slug.run.jsonl" <<'PY'
import json, os, sys
top, sub, result = set(), set(), {}
for line in open(sys.argv[1]):
    if not line.startswith("{"):
        continue
    try:
        e = json.loads(line)
    except ValueError:
        continue
    n = e.get("Test")
    if not n:
        continue
    (sub if "/" in n else top).add(n)
    if e.get("Action") in ("pass", "fail", "skip"):
        result[n] = e["Action"]
listed = set()
try:
    listed = {l.strip() for l in open(os.environ["SF_LIST"]) if l.strip().startswith(("Test", "Fuzz", "Example"))}
except OSError:
    pass
counts = {k: sum(1 for v in result.values() if v == k) for k in ("pass", "fail", "skip")}
print("    listed %d; the run reported %d top-level and %d subtest name(s); %s"
      % (len(listed), len(top), len(sub), counts))
silent = sorted(n for n in listed if n not in result)
print("    listed tests with no result in the run: %d%s"
      % (len(silent), (": " + ", ".join(silent[:5])) if silent else ""))
fails = sorted(n for n, v in result.items() if v == "fail" and "/" not in n)
print("    top-level tests that failed: %d%s" % (len(fails), (": " + ", ".join(fails[:5])) if fails else ""))
PY
	rm -f "$bin"
done
say "done; the files are under $W"
