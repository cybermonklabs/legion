#!/usr/bin/env bash
# The live proof that the native writer keeps a paragraph's multiline HTML in its list item through
# the actual service, and of what that change does to versions, approvals and builds serving one
# database. It builds envoy-dispatch from each named commit's archive, stamped with that commit,
# and runs TestNativeHTMLContainers of
# packages/envoy/cmd/dispatch/native_html_containers_e2e_test.go (build tag e2e) from this
# checkout, which holds the committed test and the pmdoc that computes every expected byte.
# scripts/e2e/docs/native-html-containers.md says what each case and each line proves.
#
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/native-html-containers.sh --output <sha> --control <sha> \
#       [--preparation <sha>] [--pre-preparation <sha>] [--legacy-producer <sha>] \
#       [--mode service|rollout|all] [--out <dir>]
#
# Every commit is a full commit id this checkout holds; a shallow clone fetches each first. It
# needs git, tar, go, python3 (lib/loopback-dsn.py) and sha256sum, and network access for Go's
# module downloads. LEGION_TEST_PG_DSN names a loopback PostgreSQL server carrying the extensions
# Dispatch's migrations create (pgvector and pg_textsearch), on which the test makes and drops a
# database of its own for each leg. --out must not exist or must be an empty directory; by default
# it is `out` inside the run's work directory, under TMPDIR. The test writes each assertion there
# as one line of checks.txt:
#   CHECK PASS|FAIL|UNRUN <case> :: <detail>
# and this script prints them, then a RESULT line. It exits 0 only when every line of the selected
# mode passed, the test printed its own --- PASS line and go test exited 0; a row whose build was
# not given is UNRUN, which fails the run, and a legacy producer that does not build fails the
# case-B rows alone.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)

fail() {
  echo "native-html-containers: $*" >&2
  echo "RESULT FAIL: $*"
  exit 1
}

# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"

declare -A commits=()
mode=all
out=''
while [ "$#" -gt 0 ]; do
  case $1 in
    --output | --control | --preparation | --pre-preparation | --legacy-producer)
      [ "$#" -ge 2 ] || fail "arguments: $1 takes a full commit id"
      commits[${1#--}]=$2
      shift 2
      ;;
    --mode)
      [ "$#" -ge 2 ] || fail "arguments: --mode takes service, rollout or all"
      mode=$2
      shift 2
      ;;
    --out)
      [ "$#" -ge 2 ] || fail "arguments: --out takes a directory"
      out=$2
      shift 2
      ;;
    *) fail "arguments: $1 is no argument of this script; see its header" ;;
  esac
done
case $mode in
  service | rollout | all) ;;
  *) fail "arguments: --mode $mode is none of service, rollout and all" ;;
esac
for role in output control; do
  [ -n "${commits[$role]:-}" ] || fail "arguments: --$role is required"
done
case $out in
  '' | /*) ;;
  *) out=./$out ;;
esac

# A Legion pane exports the real Dispatch, the real listener and an nkey for the real NATS; nothing
# this run starts inherits any of it, nor a NATIVE_HTML_E2E_* value this script did not set.
# PGHOSTADDR, PGSERVICE and PGSERVICEFILE go with them, as lib/loopback-dsn.sh's require_loopback_dsn
# asks of its callers.
mapfile -t inherited < <(compgen -e)
for name in "${inherited[@]}"; do
  case "$name" in
    DISPATCH_* | ENVOY_* | NATS_* | NATIVE_HTML_E2E_* | PGHOSTADDR | PGSERVICE | PGSERVICEFILE) unset "$name" ;;
  esac
done

for tool in git tar go python3; do
  command -v "$tool" >/dev/null || fail "prerequisites: $tool is not on PATH"
done
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  fail "prerequisites: LEGION_TEST_PG_DSN is required: a loopback PostgreSQL server the test makes and drops its databases on"
db_host=''
require_loopback_env db_host LEGION_TEST_PG_DSN "the test makes and drops databases there" || fail "prerequisites: $db_host"
for role in "${!commits[@]}"; do
  commit=${commits[$role]}
  [[ $commit =~ ^([0-9a-f]{40}|[0-9a-f]{64})$ ]] || fail "arguments: --$role $commit is no full commit id"
  held=$(git -C "$root" rev-parse --verify --quiet "$commit^{commit}" 2>/dev/null) || held=''
  [ "$held" = "$commit" ] ||
    fail "arguments: --$role $commit names no commit this checkout holds; fetch it (git fetch --depth 1 origin $commit)"
done
# find prints the path only for an empty directory it could read, so a file, a directory it cannot
# list and one that holds anything are each refused: every file of the evidence is this run's.
if [ -n "$out" ] && [ -e "$out" ]; then
  [ -n "$(find "$out" -maxdepth 0 -type d -empty -print 2>/dev/null)" ] ||
    fail "arguments: --out $out exists and is not an empty directory"
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/native-html-containers.XXXXXX")
[ -n "$out" ] || out=$work/out
mkdir -p "$out" "$work/bin" "$work/tmp"
out=$(cd "$out" && pwd -P)
# The sources and binaries are the bulk of the work directory and are rebuilt from the commits;
# the evidence and go test's log are what a reader needs after the run.
trap 'rm -rf "${work:?}/src" "${work:?}/bin" "${work:?}/tmp"' EXIT
echo "native-html-containers: evidence directory $out; work directory $work; database host $db_host (URL not printed)"

head=$(git -C "$root" rev-parse HEAD)
{
  echo "checkout $root"
  echo "checkout HEAD $head"
  echo "mode $mode"
  for role in output control preparation pre-preparation legacy-producer; do
    [ -z "${commits[$role]:-}" ] || echo "$role ${commits[$role]}"
  done
} > "$out/inputs.txt"

# Each commit is built once, from its own archive, so the checkout is never touched; a role whose
# commit another role names shares that build. A tree with no go.work builds its module alone.
# Each build's output is kept as build-<role>.log. A legacy producer that does not build fails the
# case-B rows alone, which the test writes naming this log: the rows of the other builds still run.
declare -A binaries=() unbuilt=()
for role in output control preparation pre-preparation legacy-producer; do
  commit=${commits[$role]:-}
  [ -n "$commit" ] || continue
  binary=$work/bin/envoy-dispatch-$commit
  if [ ! -x "$binary" ]; then
    tree=$work/src/$commit
    mkdir -p "$tree"
    git -C "$root" archive --format=tar "$commit" | tar -x -C "$tree" || fail "build: could not take the tree of $commit"
    gowork=off
    [ ! -f "$tree/go.work" ] || gowork=$tree/go.work
    echo "native-html-containers: building the $role build's envoy-dispatch from $commit"
    if ! (cd "$tree/packages/envoy" && GOWORK=$gowork go build -ldflags "-X main.buildCommit=$commit" -o "$binary" ./cmd/dispatch) > "$out/build-$role.log" 2>&1; then
      [ "$role" = legacy-producer ] || fail "build: the $role commit $commit's ./cmd/dispatch did not build; $out/build-$role.log says why"
      unbuilt[$role]="its ./cmd/dispatch does not build (go build's output: build-$role.log in the evidence directory: $(tail -n 3 "$out/build-$role.log" | tr '\n' ' '))"
      echo "native-html-containers: the legacy producer $commit did not build; the case-B rows fail on it"
      continue
    fi
  fi
  binaries[$role]=$binary
  sum=$(sha256sum "$binary" | cut -d' ' -f1)
  echo "$role $commit $binary sha256 $sum" >> "$out/inputs.txt"
done

log=$out/go-test.log
status=0
# The test child takes the DSN from its environment alone; the export turns xtrace off for itself,
# so `bash -x` prints no credential.
(
  export_test_database_url() {
    local -
    set +x
    export DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
  }
  export_test_database_url
  export NATIVE_HTML_E2E_MODE=$mode NATIVE_HTML_E2E_OUT=$out TMPDIR=$work/tmp
  # Each build by its own literal name, so the scan of start settings reads every one; a role not
  # given exports empty values, which the test reads as absent.
  export NATIVE_HTML_E2E_OUTPUT_COMMIT="${commits[output]}" NATIVE_HTML_E2E_OUTPUT_BIN="${binaries[output]}"
  export NATIVE_HTML_E2E_CONTROL_COMMIT="${commits[control]}" NATIVE_HTML_E2E_CONTROL_BIN="${binaries[control]}"
  export NATIVE_HTML_E2E_PREPARATION_COMMIT="${commits[preparation]:-}" NATIVE_HTML_E2E_PREPARATION_BIN="${binaries[preparation]:-}"
  export NATIVE_HTML_E2E_PRE_PREPARATION_COMMIT="${commits[pre-preparation]:-}" NATIVE_HTML_E2E_PRE_PREPARATION_BIN="${binaries[pre-preparation]:-}"
  export NATIVE_HTML_E2E_LEGACY_PRODUCER_COMMIT="${commits[legacy-producer]:-}" NATIVE_HTML_E2E_LEGACY_PRODUCER_BIN="${binaries[legacy-producer]:-}" \
    NATIVE_HTML_E2E_LEGACY_PRODUCER_UNBUILT="${unbuilt[legacy-producer]:-}"
  go -C "$root/packages/envoy" test -tags e2e -count=1 -v -parallel 8 -timeout 90m -run '^TestNativeHTMLContainers$' ./cmd/dispatch
) 2>&1 | tee "$log" || status=$?

checks=$out/checks.txt
[ -s "$checks" ] || fail "the test wrote no CHECK line (go test exited $status); $log says why"
cat "$checks"
passed=$(grep -c '^CHECK PASS ' "$checks" || true)
failed=$(grep -c '^CHECK FAIL ' "$checks" || true)
unrun=$(grep -c '^CHECK UNRUN ' "$checks" || true)
summary="$passed passed, $failed failed, $unrun unrun (mode $mode; evidence $out)"
if [ "$failed" -ne 0 ] || [ "$unrun" -ne 0 ] || [ "$passed" -eq 0 ]; then
  echo "RESULT FAIL: $summary"
  exit 1
fi
missing=$(go_tests_passed "$log" TestNativeHTMLContainers) || {
  echo "RESULT FAIL: $summary, but $missing printed no --- PASS line (go test exited $status)"
  exit 1
}
if [ "$status" -ne 0 ]; then
  echo "RESULT FAIL: $summary, but go test exited $status"
  exit 1
fi
echo "RESULT PASS: $summary"
