#!/usr/bin/env bash
# Shared build route for cf-scenarios and cf-seed. Run only in a builds Job.
set -euo pipefail

mode=$1
shift
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
base=''
output=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    --base-commit) base=${2:?--base-commit needs a full commit}; shift 2 ;;
    --output) output=${2:?--output needs an absolute directory}; shift 2 ;;
    *) echo "usage: --base-commit <full40hex> --output <absolute directory>" >&2; exit 2 ;;
  esac
done
[[ "$base" =~ ^[0-9a-f]{40}$ ]] || { echo '--base-commit must be a recorded full 40-hex main commit' >&2; exit 2; }
[[ "$output" = /* ]] || { echo '--output must be absolute' >&2; exit 2; }
: "${TMPDIR:?set TMPDIR to disk-backed builds scratch}"
# shellcheck source-path=SCRIPTDIR source=loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
db_host=''
if ! require_loopback_env db_host DATABASE_URL "this run creates and drops scratch databases there"; then
  printf '%s\n' "$db_host" >&2
  exit 2
fi
mkdir -p "$output"
if [ -n "$(find "$output" -mindepth 1 -maxdepth 1 -print -quit)" ]; then
  echo '--output must be empty; earlier evidence is not reused' >&2
  exit 2
fi
work=$(mktemp -d "$TMPDIR/hnsw-freeze.XXXXXXXX")
cleanup() {
  local rc=$1 cleanup_rc=0
  trap - EXIT
  # Go removes its read-only module directories. Bind the private cache explicitly,
  # including when setup failed before the exports below.
  GOMODCACHE="$work/go-mod" go clean -modcache || cleanup_rc=$?
  rm -rf "$work" || cleanup_rc=$?
  if [ "$rc" -eq 0 ]; then
    rc=$cleanup_rc
  fi
  if [ "$rc" -eq 0 ]; then
    printf 'PASS cf-%s; evidence: %s\n' "$mode" "$output"
  fi
  exit "$rc"
}

trap 'cleanup "$?"' EXIT
mkdir -p "$output/bin" "$output/builds" "$work/go-cache" "$work/go-mod"
export GOCACHE="$work/go-cache" GOMODCACHE="$work/go-mod" GOTMPDIR="$work"
# Never inherit a production Dispatch, NATS or cloud identity into the proof processes. The Go
# driver constructs each child's entire environment and checks the parsed PostgreSQL hosts.
head=$(git -C "$root" rev-parse HEAD)
printf 'head=%s\nbase=%s\nmode=%s\n' "$head" "$base" "$mode" > "$output/source-identities.txt"

build() {
  local label=$1 tree=$2 target=$3
  shift 3
  (cd "$tree/packages/envoy" && go build -p 2 "$@" -o "$output/bin/$label" "$target") > "$output/builds/$label.log" 2>&1
  sha256sum "$output/bin/$label" >> "$output/binary-sha256.txt"
}

build dispatch-head "$root" ./cmd/dispatch
build freeze-test "$root" ./cmd/dispatch-freeze-test

case "$mode" in
  scenarios)
    "$output/bin/freeze-test" --mode scenarios --binary "$output/bin/dispatch-head" \
      --root "$root" --output "$output/head" > "$output/head.log" 2>&1
    "$output/bin/freeze-test" --mode mutants --root "$root" --output "$output/mutants"
    # Every negative arm runs its case on a separate database and must fail on its named
    # behavioral predicate. A build, migration, boot or prerequisite failure is never a kill.
    control() {
      local mutant=$1 scenario=$2 predicate=$3 rc=0
      build "$mutant" "$root" ./cmd/dispatch -overlay "$output/mutants/$mutant/overlay.json"
      "$output/bin/freeze-test" --mode scenarios --case "$scenario" --binary "$output/bin/$mutant" \
        --root "$root" --output "$output/controls/$mutant" > "$output/controls-$mutant.log" 2>&1 || rc=$?
      [ "$rc" -eq 1 ] || { echo "$mutant did not fail behaviorally (exit $rc)" >&2; return 1; }
      jq -e --arg predicate "$predicate" '.pass == false and .predicate == $predicate' \
        "$output/controls/$mutant/$scenario/verdict.json" > /dev/null
    }
    control index-cleanup-on a index_scans
    control no-lock-timeout d lock_timeout
    control cached-catalog b rediscovery
    control server-limit a threshold
    control omitted-cutoff e cutoff
    jq -e '.current_xid_equals_relfrozenxid == false' "$output/head/e/e.json" > /dev/null
    for scenario in a b c d e f g; do
      jq -e '.pass == true' "$output/head/$scenario/verdict.json" > /dev/null
    done
    printf '{"check":"cf-scenarios","pass":true,"cases":7,"wrong_builds_rejected":5}\n' > "$output/verdict.json"
    ;;
  seed)
    # A baseline is a real recorded tree, never a switch that disables the feature in head.
    git -C "$root" cat-file -e "$base^{commit}" 2>/dev/null || git -C "$root" fetch --depth 1 origin "$base"
    mkdir "$work/base"
    git -C "$root" archive --format=tar "$base" | tar -xf - -C "$work/base"
    build dispatch-main "$work/base" ./cmd/dispatch
    build dispatch-seed "$root" ./cmd/dispatch-seed
    "$output/bin/freeze-test" --mode seed --binary "$output/bin/dispatch-head" \
      --main-binary "$output/bin/dispatch-main" --seed-binary "$output/bin/dispatch-seed" \
      --root "$root" --output "$output/seed" > "$output/seed.log" 2>&1
    jq -e '.pass == true' "$output/seed/seed/verdict.json" > /dev/null
    printf '{"check":"cf-seed","pass":true,"scale":1,"main_control":true,"high_threshold_control":true}\n' > "$output/verdict.json"
    ;;
  *) echo 'mode must be scenarios or seed' >&2; exit 2 ;;
esac
