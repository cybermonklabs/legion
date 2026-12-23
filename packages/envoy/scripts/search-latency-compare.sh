#!/usr/bin/env bash
# Run in the builds Job as the evaluation account, against the copy that corpus-copy.sh
# restores there. Compare search latency between a base checkout (usually main) and this one
# on the same copy. Build each checkout's search measurement before taking any readings, then
# run them alternately so both see the same machine load. Print every run's p50 and p95.
# Exit 1 when this checkout's median p95 is more than 10% above the base's.
set -euo pipefail

if (($# < 1 || $# > 2)); then
  printf 'usage: DISPATCH_BENCH_DATABASE_URL=<copy> %s <base-checkout> [rounds]\n' "$0" >&2
  exit 2
fi
: "${DISPATCH_BENCH_DATABASE_URL:?DISPATCH_BENCH_DATABASE_URL must name a corpus copy (corpus-copy.sh)}"
base_root="$(cd "$1" && pwd)"
readonly rounds="${2:-5}"
head_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
readonly base_root head_root
[[ -f "$base_root/packages/envoy/go.mod" ]] || { printf 'not a legion checkout: %s\n' "$1" >&2; exit 2; }
command -v python3 >/dev/null || { printf 'python3 is required\n' >&2; exit 1; }

workdir="$(mktemp -d)"
trap 'rm -rf "$workdir"' EXIT
bazel_bin="$(command -v bazel || command -v bazelisk || true)"
if [[ -z "$bazel_bin" ]]; then
  # The evaluation Job has Go but not Bazel. Use the same verified Bazelisk as CI.
  # shellcheck source=.github/scripts/ci-tools.sh
  source "$head_root/.github/scripts/ci-tools.sh"
  row=bazelisk
  case "$(uname -m)" in
    x86_64) ;;
    aarch64) row=bazelisk-aarch64 ;;
    *) printf 'install Bazel or Bazelisk for this architecture\n' >&2; exit 1 ;;
  esac
  bazel_bin="$workdir/bazelisk"
  ci_tools_fetch "$row" "$bazel_bin"
  chmod +x "$bazel_bin"
fi

readonly label=//packages/envoy/cmd/corpus-measure:corpus-measure
prepare() {
  local root="$1" name="$2"
  (cd "$root" && "$bazel_bin" run --spawn_strategy=processwrapper-sandbox,local \
    --script_path="$workdir/$name" "$label" -- search-latency)
}

legacy_base=0
if [[ -f "$base_root/packages/envoy/cmd/corpus-measure/BUILD.bazel" ]]; then
  prepare "$base_root" base
elif [[ -f "$base_root/packages/envoy/internal/dispatch/api/search_bench_test.go" ]]; then
  legacy_base=1
  (cd "$base_root/packages/envoy" && go test -c -o "$workdir/base.test" ./internal/dispatch/api)
else
  printf 'base checkout has neither the corpus measurement command nor its historical search latency test\n' >&2
  exit 1
fi
prepare "$head_root" head

# An older checkout's test could fail an absolute latency bound after logging the reading.
# The command, in contrast, must succeed: a failed command has no usable reading.
measure() {
  local round="$1" name="$2" measured status=0
  if [[ "$name" == base ]] && ((legacy_base)); then
    (cd "$base_root/packages/envoy/internal/dispatch/api" &&
      "$workdir/base.test" -test.run '^TestSearchLatencyOnCorpus$' -test.count=1 -test.v) \
      >"$workdir/base.log" 2>&1 || true
  else
    "$workdir/$name" --database-url "$DISPATCH_BENCH_DATABASE_URL" \
      >"$workdir/$name.log" 2>&1 || status=$?
  fi
  if ((status != 0)) || ! measured="$(grep -o 'p50=[^ ]* p95=[^ ]*' "$workdir/$name.log")"; then
    printf '%s produced no measurement; its log:\n' "$name" >&2
    cat "${workdir}/${name}.log" >&2
    exit 1
  fi
  printf 'round %s %s %s\n' "$round" "$name" "$measured" | tee -a "${workdir}/runs.txt"
}

for round in $(seq 1 "$rounds"); do
  measure "$round" base
  measure "$round" head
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
