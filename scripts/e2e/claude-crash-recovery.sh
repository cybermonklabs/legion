#!/usr/bin/env bash
# Live proof that a restart of the Claude Code bridge decides a Send lost in a kill only from what
# survives it, on real Claude Code 2.1.310 and 2.1.311. Needs Linux on x86-64, go, git, python3,
# sha256sum, HTTPS to registry.npmjs.org and an absolute, writable TMPDIR of 36 characters at most;
# run it from a checkout, as a legion-remote-test --sh command runs at the repository root. It
# builds the daemon's internal/claudebridge test binary with the fixture's helper copied into the
# package for the build alone, fetches both Claude Code builds and holds each to its SHA-256, and
# runs the fixture's rows under each. It starts no daemon, no Envoy and no database.
set +x
set -euo pipefail
umask 077

usage() { printf 'usage: bash scripts/e2e/claude-crash-recovery.sh --out <dir> [--rows <row>[,<row>...]]\n'; }
refuse() { printf 'claude-crash-recovery: %s\n' "$1" >&2; exit 2; }

out=
rows=
while [[ $# -gt 0 ]]; do
  case $1 in
    --help) usage; exit 0 ;;
    --out) [[ $# -ge 2 && -n $2 ]] || { usage >&2; exit 2; }; out=$2; shift 2 ;;
    --rows) [[ $# -ge 2 && -n $2 ]] || { usage >&2; exit 2; }; rows=$2; shift 2 ;;
    *) usage >&2; exit 2 ;;
  esac
done
[[ -n $out ]] || { usage >&2; exit 2; }
command -v python3 >/dev/null || refuse 'python3 is required'
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
fixture=$root/scripts/e2e/claude-crash-recovery
all_rows=$(python3 "$fixture/fixture.py" --list-rows)
rows=${rows:-$all_rows}
IFS=, read -r -a wanted <<<"$rows"
for row in "${wanted[@]}"; do
  [[ ,$all_rows, == *",$row,"* ]] || refuse "no row $row; the rows are $all_rows"
done
controls=$(python3 "$fixture/fixture.py" --controls-for "$rows") || refuse "the controls of $rows are unknown"

[[ $(uname -s) == Linux && $(uname -m) == x86_64 ]] || refuse 'Linux on x86-64 is required'
# The bridge's inbox socket lies up to 71 bytes below TMPDIR (the work, case, generation and inbox
# directories), and a Unix socket path holds 107 bytes at most.
[[ ${TMPDIR:-} == /* && -d $TMPDIR && -w $TMPDIR ]] || refuse 'set TMPDIR to a writable absolute scratch directory'
((${#TMPDIR} <= 36)) || refuse "TMPDIR $TMPDIR is longer than 36 characters, too long for the bridge's inbox socket below it"
for tool in go git python3 sha256sum; do
  command -v "$tool" >/dev/null || refuse "$tool is required"
done
if [[ -e $out ]]; then
  [[ -d $out && -z $(find "$out" -mindepth 1 -print -quit) ]] || refuse "$out exists and is not an empty directory"
fi
mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)

package=$root/packages/daemon/internal/claudebridge
helper=$package/crashfixture_test.go
[[ ! -e $helper ]] || refuse "$helper exists; this script copies its helper there and removes it, and overwrites nothing"
work=$(mktemp -d "${TMPDIR%/}/crash.XXXXXX")
tools=$work/tools
mkdir -p "$tools" "$work/tmp"
printf 'claude-crash-recovery: work directory %s, evidence %s\n' "$work" "$out"

applied=
# shellcheck disable=SC2317,SC2329 # the EXIT trap below is what runs it
cleanup() {
  rm -f -- "$helper"
  if [[ -n $applied ]]; then
    git -C "$root" apply -R -- "$applied" || printf 'claude-crash-recovery: could not revert %s; the package keeps the control\n' "$applied" >&2
  fi
}
trap cleanup EXIT

printf '== build: the bridge test binary with the helper\n'
cp -- "$fixture/crashfixture_test.go.txt" "$helper"
(cd "$root/packages/daemon" && go test -c -vet=off -o "$tools/bridge.test" ./internal/claudebridge) ||
  refuse 'the bridge test binary did not build'

# Each control is a change of the bridge that removes one rule a row tests, built only where a row
# given starts it; the package's files are checked to be as they were once it is reverted.
control_args=()
for name in $controls; do
  patch=$fixture/controls/$name.patch
  printf '== build: the %s control binary\n' "$name"
  before=$(cat "$package"/*.go | sha256sum)
  git -C "$root" apply --check -- "$patch" || refuse "$patch does not apply to this checkout"
  git -C "$root" apply -- "$patch"
  applied=$patch
  (cd "$root/packages/daemon" && go test -c -vet=off -o "$tools/control-$name.test" ./internal/claudebridge) ||
    refuse "the $name control binary did not build"
  git -C "$root" apply -R -- "$patch"
  applied=
  [[ $(cat "$package"/*.go | sha256sum) == "$before" ]] || refuse "the package differs after the $name control was reverted"
  control_args+=(--control "$name=$tools/control-$name.test")
done
rm -f -- "$helper"

printf '== fetch: Claude Code 2.1.310 and 2.1.311\n'
python3 "$fixture/fetch-claude.py" "$tools" || refuse 'fetching Claude Code failed'
head=$(git -C "$root" rev-parse HEAD 2>/dev/null || printf 'unknown')
printf '%s\n' "$head" >"$out/head.txt"
sha256sum "$tools"/* "$fixture"/*.py "$fixture"/*.txt "$fixture"/controls/*.patch | tee "$out/tools.sha256"
"$tools/claude-2.1.310" --version
"$tools/claude-2.1.311" --version
python3 --version
uname -a

status=0
for version in 2.1.310 2.1.311; do
  printf '== rows: Claude Code %s\n' "$version"
  code=0
  TMPDIR=$work/tmp python3 "$fixture/fixture.py" --head "$head" --native "$tools/claude-$version" \
    --bridge "$tools/bridge.test" "${control_args[@]}" --out "$out/native-$version" --rows "$rows" || code=$?
  printf 'claude-crash-recovery: Claude Code %s exit %s\n' "$version" "$code"
  [[ $code == 0 ]] || status=1
done
python3 "$fixture/summarize.py" "$out" >"$out/summary.txt" ||
  printf 'claude-crash-recovery: summarize.py failed; the rows results stand\n' >&2
for result in "$out"/native-*/*/result.json; do
  [[ -e $result ]] || continue
  python3 -c 'import json, sys; r = json.load(open(sys.argv[1])); print(("PASS" if r["outcome"] == "pass" else "FAIL"), r["native"], r["name"])' "$result"
done
printf 'claude-crash-recovery: done, status %s\n' "$status"
exit "$status"
