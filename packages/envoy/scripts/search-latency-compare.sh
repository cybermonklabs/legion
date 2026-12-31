#!/usr/bin/env bash
set -euo pipefail

if (($# < 1 || $# > 2)); then
  printf 'usage: DISPATCH_BENCH_DATABASE_URL=<database> %s <base-checkout> [rounds]\n' "$0" >&2
  exit 2
fi
: "${DISPATCH_BENCH_DATABASE_URL:?DISPATCH_BENCH_DATABASE_URL must name a disposable corpus database restored from production data}"
readonly base_envoy="$1/packages/envoy"
readonly rounds="${2:-5}"
head_envoy="$(cd "$(dirname "$0")/.." && pwd)"
readonly head_envoy
# shellcheck source-path=SCRIPTDIR source=../../../scripts/e2e/lib/nats-server.sh
. "${head_envoy}/../../scripts/e2e/lib/nats-server.sh"
readonly search_tests=internal/dispatch/api/tests/search
base_mod=
if [[ -d "${base_envoy}" ]]; then
  base_root="$(cd -- "$1" && pwd -P)"
  base_mod="$(GOWORK=off go -C "$base_root/packages/envoy" env GOMOD 2>/dev/null || true)"
  [[ "$base_mod" == "$base_root/"* ]] || base_mod=
fi
[[ -f "$base_mod" ]] || { printf 'not a legion checkout: %s\n' "$1" >&2; exit 2; }
base_package="$search_tests"
[[ -d "${base_envoy}/${search_tests}" ]] || base_package=internal/dispatch/api
readonly base_package
command -v python3 >/dev/null || { printf 'python3 is required\n' >&2; exit 1; }

workdir="$(mktemp -d)"
trap 'rm -rf "$workdir"' EXIT
(cd "$base_envoy" && go test -c $(nats_server_stamp .) -tags testhooks -o "${workdir}/base.test" "./${base_package}")
(cd "$head_envoy" && go test -c $(nats_server_stamp .) -tags testhooks -o "${workdir}/head.test" "./${search_tests}")

readonly corpus_benchmark='^BenchmarkSearchLatencyOnRestoredCorpus$'
base_selector=(-test.run '^TestSearchLatencyOnCorpus$')
if base_list="$("${workdir}/base.test" -test.list "$corpus_benchmark")" &&
   [[ "$base_list" == BenchmarkSearchLatencyOnRestoredCorpus ]]; then
  base_selector=(-test.run '^$' -test.bench "$corpus_benchmark" -test.benchtime=1x)
fi

measure() {
  local round="$1" name="$2" package="$3" measured
  shift 3
  if ! (cd "$package" && "${workdir}/${name}.test" "$@" -test.count=1 -test.v) \
    >"${workdir}/${name}.log" 2>&1 ||
    ! measured="$(grep -o 'p50=[^ ]* p95=[^ ]*' "${workdir}/${name}.log")"; then
    printf '%s produced no measurement; its log:\n' "$name" >&2
    cat "${workdir}/${name}.log" >&2
    exit 1
  fi
  printf 'round %s %s %s\n' "$round" "$name" "$measured" | tee -a "${workdir}/runs.txt"
}

for round in $(seq 1 "$rounds"); do
  measure "$round" base "${base_envoy}/${base_package}" "${base_selector[@]}"
  measure "$round" head "${head_envoy}/${search_tests}" -test.run '^$' -test.bench "$corpus_benchmark" -test.benchtime=1x
done

python3 - "${workdir}/runs.txt" <<'PY'
import re, statistics, sys

units = {"ns": 1e-6, "µs": 1e-3, "us": 1e-3, "ms": 1.0, "s": 1000.0}

def millis(duration):
    total = 0.0
    for number, unit in re.findall(r"([0-9.]+)(ns|µs|us|ms|s)", duration):
        total += float(number) * units[unit]
    return total

p95 = {"base": [], "head": []}
for line in open(sys.argv[1], encoding="utf-8"):
    _, _, name, _, p95_field = line.split()
    p95[name].append(millis(p95_field.removeprefix("p95=")))
base, head = statistics.median(p95["base"]), statistics.median(p95["head"])
print(f"median p95: base {base:.1f} ms, head {head:.1f} ms ({(head / base - 1) * 100:+.1f}%)")
if head > base * 1.10:
    print("head is more than 10% slower than base")
    sys.exit(1)
PY
