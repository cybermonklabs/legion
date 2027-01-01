#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf 'usage: DISPATCH_BENCH_DATABASE_URL=<database> %s <base-checkout>\n' "$0"
  printf 'Compares the shared buffers that a full search'"'"'s two statements read, base checkout against this one, on one corpus database.\n'
  printf 'Both builds run this checkout'"'"'s TestSearchReadsOnCorpus, but a base that keeps its API tests in the api package runs its own.\n'
  printf 'It prints numbers, query classes and salted query hashes only.\n'
  printf 'Exit 1 when this checkout reads more blocks than the base for any statement and query, or the two read different queries.\n'
}
if [[ ${1:-} == --help || ${1:-} == -h ]]; then
  usage
  exit 0
fi
if (($# != 1)); then
  usage >&2
  exit 2
fi
: "${DISPATCH_BENCH_DATABASE_URL:?DISPATCH_BENCH_DATABASE_URL must name a disposable corpus database, seeded (cmd/dispatch-seed) or restored}"
readonly base_envoy="$1/packages/envoy"
head_envoy="$(cd "$(dirname "$0")/.." && pwd)"
readonly head_envoy
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/nats-server.sh
. "${head_envoy}/../../scripts/e2e/lib/nats-server.sh"
readonly search_tests=internal/dispatch/api/tests/search
readonly probe=search_reads_corpus_test.go
[[ -d "${base_envoy}/internal/dispatch/api" ]] || { printf 'not a legion checkout: %s\n' "$1" >&2; exit 2; }
base_package="$search_tests"
# This checkout's probe imports the API's shared test helpers. A base that keeps its API tests in
# the api package has no such helpers, so there the probe would not compile and the base runs its own.
if [[ ! -d "${base_envoy}/${search_tests}" ]]; then
  base_package=internal/dispatch/api
  [[ -f "${base_envoy}/${base_package}/${probe}" ]] || { printf 'the base has neither %s nor %s/%s\n' "$search_tests" "$base_package" "$probe" >&2; exit 2; }
fi
readonly base_package
command -v python3 >/dev/null || { printf 'python3 is required\n' >&2; exit 1; }

workdir="$(mktemp -d)"
base_probe="${base_envoy}/${base_package}/${probe}"
restore=""
cleanup() {
  if [[ -n "$restore" && -e "${workdir}/base-own-probe" ]]; then
    cp "${workdir}/base-own-probe" "$base_probe"
  elif [[ -n "$restore" ]]; then
    rm -f "$base_probe"
  fi
  rm -rf "$workdir"
}
trap cleanup EXIT

if [[ "$base_package" == "$search_tests" ]]; then
  head_root="$(cd "${head_envoy}/../.." && pwd)"
  # shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/target-go.sh
  . "${head_root}/scripts/e2e/lib/target-go.sh"
  target_go_dir="${workdir}/target-go"
  head_prefix="$(target_go_prefix "$head_root" packages/envoy)"
  base_prefix="$(target_go_prefix "$1" packages/envoy)"
  target_go_rewrite "$head_prefix" "$base_prefix" "${head_envoy}/${search_tests}/${probe}" "${workdir}/${probe}"
  [[ -e "$base_probe" ]] && cp "$base_probe" "${workdir}/base-own-probe"
  restore=yes
  cp "${workdir}/${probe}" "$base_probe"
fi
(cd "$base_envoy" && go test -c $(nats_server_stamp .) -tags testhooks -o "${workdir}/base.test" "./${base_package}")
(cd "$head_envoy" && go test -c $(nats_server_stamp .) -tags testhooks -o "${workdir}/head.test" "./${search_tests}")

DISPATCH_READS_QUERY_SALT="$(python3 -c 'import secrets; print(secrets.token_hex(16))')"
export DISPATCH_READS_QUERY_SALT

measure() {
  local name="$1" package="$2" analyzed="${3:-}"
  if ! (cd "$package" && DISPATCH_READS_ANALYZED="$analyzed" "${workdir}/${name}.test" -test.run '^TestSearchReadsOnCorpus$' -test.count=1 -test.timeout=30m -test.v) \
    >"${workdir}/${name}.log" 2>&1; then
    printf '%s did not finish its measurement; its last lines:\n' "$name" >&2
    grep -v -E '^\s*$' "${workdir}/${name}.log" | grep -E -- '--- (FAIL|SKIP)|reads:|search_reads_corpus_test.go:|panic' | head -20 >&2
    exit 1
  fi
  grep -o 'reads: .*' "${workdir}/${name}.log" >"${workdir}/${name}.reads" || true
}

measure base "${base_envoy}/${base_package}"
measure head "${head_envoy}/${search_tests}" 1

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
