#!/usr/bin/env bash
# cf-production's probe, before the merge: the evaluation's controls against a server built from
# this checkout's head, then the hand-built passing record and each copy the negative control lists.
# Run only in a builds Job; it needs go, git, jq and python3, a disk-backed TMPDIR, network access
# for Go's module downloads, and DATABASE_URL naming a loopback PostgreSQL 18 with pgvector and
# preloaded pg_textsearch, whose login creates databases and extensions.
#
#   DATABASE_URL=<loopback URL> bash scripts/e2e/cycle-acceptance-probe.sh --output <absolute empty directory>
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
output=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    --output) output=${2:?--output needs an absolute directory}; shift 2 ;;
    *) echo "usage: --output <absolute directory>" >&2; exit 2 ;;
  esac
done
[[ "$output" = /* ]] || { echo '--output must be absolute' >&2; exit 2; }
: "${TMPDIR:?set TMPDIR to disk-backed builds scratch}"
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
db_host=''
if ! require_loopback_env db_host DATABASE_URL "the probe creates a scratch database there"; then
  printf '%s\n' "$db_host" >&2
  exit 2
fi
mkdir -p "$output"
if [ -n "$(find "$output" -mindepth 1 -maxdepth 1 -print -quit)" ]; then
  echo '--output must be empty; earlier evidence is not reused' >&2
  exit 2
fi
work=$(mktemp -d "$TMPDIR/cycle-acceptance.XXXXXXXX")

cleanup() {
  local rc=$1
  trap - EXIT
  # Go's module cache is read-only on disk; go clean removes it before the work directory goes.
  env GOMODCACHE="$work/go-mod" go clean -modcache >/dev/null 2>&1 || :
  rm -rf "$work" || :
  run_verdict "$rc" "PASS cf-production-probe; evidence: $output" "FAIL cf-production-probe; evidence: $output"
}
trap 'cleanup "$?"' EXIT
mkdir -p "$work/go-cache" "$work/go-mod"
export GOCACHE="$work/go-cache" GOMODCACHE="$work/go-mod" GOTMPDIR="$work"
head=$(git -C "$root" rev-parse HEAD)
printf 'head=%s\n' "$head" > "$output/source-identities.txt"

echo "stage=build begin at=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
# The server build has -tags testhooks: cycle-acceptance starts it with DISPATCH_TEST_HOOKS=1.
go -C "$root/packages/envoy" build -tags testhooks -o "$work/envoy-dispatch" ./cmd/dispatch
go -C "$root/packages/envoy" build -o "$work/cycle-acceptance" ./cmd/dispatch-cycle-acceptance

echo "stage=probe begin at=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
# The program refuses a probe that fails, and writes its verdict either way; the checks below read
# the counts themselves, so a verdict that passed on fewer probes or copies is no pass here.
rc=0
"$work/cycle-acceptance" --mode probe --binary "$work/envoy-dispatch" --root "$root" \
  --record-pass "$root/packages/envoy/cmd/dispatch-cycle-acceptance/testdata/record-pass" \
  --output "$output/probe" 2>&1 | tee "$output/probe.log" || rc=$?
[ -f "$output/probe/verdict.json" ] || { echo "the probe wrote no verdict (exit $rc)" >&2; exit 1; }
cp "$output/probe/verdict.json" "$output/verdict.json"
jq -e '.check == "cf-production-probe" and .pass == true and .probes == 6 and .altered_copies_failed == 18 and .benign_copies_passed == 3' \
  "$output/verdict.json" > /dev/null || { echo "the probe's verdict is no pass: $(cat "$output/verdict.json")" >&2; exit 1; }
[ "$rc" -eq 0 ] || { echo "the probe exited $rc beside a passing verdict" >&2; exit 1; }
run_end
