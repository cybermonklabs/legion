#!/usr/bin/env bash
# Compares the shared buffers that a full search's two statements read between a base checkout
# (usually main) and this one on the same corpus copy: it copies this checkout's
# TestSearchReadsOnCorpus into the base, compiles internal/dispatch/api's tests in each, runs the
# test from each, and prints, for each statement and query, both builds' shared hit plus read
# blocks. It exits 1 when this checkout reads more blocks than the base for any statement and
# query, or when the two builds did not read the same queries. It is the measurement of check
# ce-placement-reads of dispatch://INFRA-5540 (root R10 with no reranker set). It prints numbers,
# query classes and query hashes only.
set -euo pipefail

if (($# != 1)); then
  printf 'usage: DISPATCH_BENCH_DATABASE_URL=<copy> %s <base-checkout>\n' "$0" >&2
  exit 2
fi
: "${DISPATCH_BENCH_DATABASE_URL:?DISPATCH_BENCH_DATABASE_URL must name a corpus copy (corpus-copy.sh)}"
readonly base_envoy="$1/packages/envoy"
head_envoy="$(cd "$(dirname "$0")/.." && pwd)"
readonly head_envoy
readonly probe=internal/dispatch/api/search_reads_corpus_test.go
[[ -f "${base_envoy}/go.mod" ]] || { printf 'not a legion checkout: %s\n' "$1" >&2; exit 2; }
command -v python3 >/dev/null || { printf 'python3 is required\n' >&2; exit 1; }

workdir="$(mktemp -d)"
base_probe="${base_envoy}/${probe}"
restore=""
cleanup() {
  # The base's own copy of the probe, if it had one, goes back; otherwise the copy is removed.
  if [[ -n "$restore" && -e "${workdir}/base-own-probe" ]]; then
    cp "${workdir}/base-own-probe" "$base_probe"
  elif [[ -n "$restore" ]]; then
    rm -f "$base_probe"
  fi
  rm -rf "$workdir"
}
trap cleanup EXIT

# Both builds are measured by this checkout's probe, so a base that holds an older or newer copy
# is measured by the same code as this one; the base's own file is restored afterwards.
[[ -e "$base_probe" ]] && cp "$base_probe" "${workdir}/base-own-probe"
restore=yes
cp "${head_envoy}/${probe}" "$base_probe"
(cd "$base_envoy" && go test -c -o "${workdir}/base.test" ./internal/dispatch/api)
(cd "$head_envoy" && go test -c -o "${workdir}/head.test" ./internal/dispatch/api)

# One salt for both builds' query hashes, so the two runs can be matched query by query while a
# hash cannot be checked against a guessed word without it.
DISPATCH_READS_QUERY_SALT="$(python3 -c 'import secrets; print(secrets.token_hex(16))')"
export DISPATCH_READS_QUERY_SALT

# The base build, which runs first, drains the copy's search_items queue and then analyzes
# (TestSearchReadsOnCorpus), so the statistics are taken after the queue is drained; the head
# build reuses them (DISPATCH_READS_ANALYZED) and skips its own, so the two plan the queries on the
# same statistics without an analyze between them. The script runs no psql, so no copy URL reaches
# a command line.
measure() {
  local name="$1" envoy="$2" analyzed="${3:-}"
  if ! (cd "${envoy}/internal/dispatch/api" && DISPATCH_READS_ANALYZED="$analyzed" "${workdir}/${name}.test" -test.run '^TestSearchReadsOnCorpus$' -test.count=1 -test.timeout=30m -test.v) \
    >"${workdir}/${name}.log" 2>&1; then
    printf '%s did not finish its measurement; its last lines:\n' "$name" >&2
    grep -v -E '^\s*$' "${workdir}/${name}.log" | grep -E -- '--- (FAIL|SKIP)|reads:|search_reads_corpus_test.go:|panic' | head -20 >&2
    exit 1
  fi
  grep -o 'reads: .*' "${workdir}/${name}.log" >"${workdir}/${name}.reads" || true
}

measure base "$base_envoy"
measure head "$head_envoy" 1

python3 - "${workdir}/base.reads" "${workdir}/head.reads" <<'PY'
import re, sys

def read(path):
    rows = {}
    for line in open(path, encoding="utf-8"):
        fields = dict(re.findall(r"(\w+)=(\S+)", line))
        rows[(fields["statement"], fields["class"], fields["query"])] = int(fields["total"])
    return rows

base, head = read(sys.argv[1]), read(sys.argv[2])
if not base or not head:
    print("a build printed no reading, so nothing was compared")
    sys.exit(1)
if set(base) != set(head):
    print("the two builds did not read the same statements and queries:")
    print("  base only:", sorted(set(base) - set(head)))
    print("  head only:", sorted(set(head) - set(base)))
    sys.exit(1)
worse = 0
print(f"{'statement':9} {'class':9} {'query':12} {'base':>9} {'head':>9} {'diff':>8}")
for key in sorted(base):
    statement, cls, query = key
    difference = head[key] - base[key]
    worse += difference > 0
    print(f"{statement:9} {cls:9} {query:12} {base[key]:>9} {head[key]:>9} {difference:>+8}")
if worse:
    print(f"head reads more shared blocks than base for {worse} of {len(base)} readings")
    sys.exit(1)
print(f"head reads no more shared blocks than base in all {len(base)} readings")
PY
