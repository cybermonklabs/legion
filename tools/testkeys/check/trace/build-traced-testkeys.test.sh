#!/usr/bin/env bash
# shellcheck disable=SC2016 # $1, $2 and $3 in the programs below are awk's fields, not the shell's
set -euo pipefail
shopt -s inherit_errexit

usage="usage: ${BASH_SOURCE[0]##*/} [--traced <binary>] [--plain <binary>] [--scratch <dir>]"
refuse() {
  echo "$usage" >&2
  exit 2
}
traced=''
plain=''
given_scratch=''
while [ $# -gt 0 ]; do
  case $1 in
    --traced) [ $# -ge 2 ] && [ -n "$2" ] || refuse; traced=$2; shift 2 ;;
    --plain) [ $# -ge 2 ] && [ -n "$2" ] || refuse; plain=$2; shift 2 ;;
    --scratch) [ $# -ge 2 ] && [ -n "$2" ] || refuse; given_scratch=$2; shift 2 ;;
    *) refuse ;;
  esac
done

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tools=$(cd "$script_dir/../../.." && pwd)
fixture=$script_dir/testdata/fixture

# shellcheck source=bazel/sh/test-lib.sh disable=SC1091 # followed under shellcheck -x
source "$tools/../bazel/sh/test-lib.sh"

if [ -n "$given_scratch" ]; then
  scratch=$(realpath -m "$given_scratch")
  mkdir -p "$scratch"
else
  scratch=$(mktemp -d)
  trap 'rm -rf "$scratch"' EXIT
fi

# Each binary that this run was not given is built here, which is how a developer runs the check
# from a checkout; the Bazel test is given both, built from the declared Go SDKs.
if [ -z "$traced" ]; then
  traced=$("$script_dir/build-traced-testkeys.sh" "$scratch")
fi
if [ -z "$plain" ]; then
  plain=$scratch/testkeys-plain
  (cd "$tools" && go build -o "$plain" ./testkeys)
fi
traced=$(realpath "$traced")
plain=$(realpath "$plain")

# From here every go command the runs below start reads the fixture module alone, from caches of
# this run: no workspace, no module proxy and no go env file of the machine.
export GOWORK=off GOPROXY=off GOENV=off GOFLAGS='' GOTOOLCHAIN=local \
  GOCACHE=$scratch/go/cache GOMODCACHE=$scratch/go/modcache GOPATH=$scratch/go/path
mkdir -p "$GOCACHE" "$GOMODCACHE" "$GOPATH"

out=$scratch/test-output
rm -rf "$out"
mkdir -p "$out"

package=./app

# keys <name> <binary> <store> <trace>: the keys of the fixture's package under test, written to
# <name>.keys and <name>.log. The fixture module is the repository this run reads, so it needs no
# checkout: a package is a directory of BUILD_WORKSPACE_DIRECTORY.
keys() {
  local name=$1 binary=$2 store=$3 trace=$4
  if ! (cd "$fixture" && LEGION_PLATFORM=testkeys-trace-test BUILD_WORKSPACE_DIRECTORY=$fixture \
    TESTKEYS_TRACE=$trace "$binary" keys -store "$store" "$package") > "$out/$name.keys" 2> "$out/$name.log"; then
    echo "  FAIL: the run '$name' failed:" >&2
    cat "$out/$name.log" >&2
    exit 1
  fi
}

holds() { if "$@"; then echo true; else echo false; fi; }

count() { awk -F '\t' "$1 { n++ } END { print n + 0 }" "$2"; }

opened_under() {
  awk -F '\t' -v dir="$1/" '$1 == "open" && index($2, dir) == 1 { print $2 }' "$2"
}

opened_before_written() {
  opened_under "$1" "$2" | awk '
    { name = $0; sub(/.*\//, "", name); key = name; sub(/\..*/, "", key) }
    name != key { written[key] = 1; next }
    !(key in written)
  '
}

echo "case: an unpatched binary"
keys plain "$plain" "$out/store-plain" "$out/plain.tsv"
check "prints a key" "$(holds test "$(count '$2 ~ /^[0-9a-f]{64}$/' "$out/plain.keys")" -gt 0)"
check "leaves the trace file absent" "$(holds test ! -e "$out/plain.tsv")"

echo "case: the traced binary over an empty store"
keys empty "$traced" "$out/store" "$out/empty.tsv"
check "writes the trace file" "$(holds test -s "$out/empty.tsv")"
check "prints the keys the unpatched binary prints" "$(holds cmp -s "$out/plain.keys" "$out/empty.keys")"
check "records parses" "$(holds test "$(count '$1 == "parse" && NF == 2 && $2 != ""' "$out/empty.tsv")" -gt 0)"
check "records the check of the package under test, with bodies" \
  "$(holds test "$(count "\$1 == \"check\" && \$2 ~ /\\/${package##*/}\$/ && \$3 == \"bodies\"" "$out/empty.tsv")" -gt 0)"
check "records a check of declarations alone" \
  "$(holds test "$(count '$1 == "check" && $2 == "testing" && $3 == "decls"' "$out/empty.tsv")" -gt 0)"
check "records opens" "$(holds test "$(count '$1 == "open" && NF == 2 && $2 != ""' "$out/empty.tsv")" -gt 0)"
check "writes only these lines" "$(is "$(count '
  !($1 == "parse" && NF == 2) && !($1 == "open" && NF == 2) &&
  !($1 == "check" && NF == 3 && ($3 == "bodies" || $3 == "decls"))' "$out/empty.tsv")" 0)"
check "opens no record that it did not write itself" \
  "$(is "$(opened_before_written "$out/store" "$out/empty.tsv")" "")"

echo "case: the traced binary over the store that run filled"
find "$out/store" -type f | sort > "$out/stored"
keys filled "$traced" "$out/store" "$out/filled.tsv"
opened_under "$out/store" "$out/filled.tsv" | sort -u > "$out/opened"
check "prints the same keys" "$(holds cmp -s "$out/plain.keys" "$out/filled.keys")"
check "opens records of the store" "$(holds test -s "$out/opened")"
check "opens nothing under the store but the records it held" "$(is "$(comm -23 "$out/opened" "$out/stored")" "")"

echo "case: the traced binary with TESTKEYS_TRACE empty"
keys unset "$traced" "$out/store-unset" ""
check "prints the same keys" "$(holds cmp -s "$out/plain.keys" "$out/unset.keys")"
check "reports no trace" "$(is "$(contains "$(< "$out/unset.log")" '^testkeys trace:')" false)"

echo "case: a trace file that cannot be opened, and one that cannot be written"
for trace in "$out/absent/trace.tsv" /dev/full; do
  keys broken "$traced" "$out/store-broken" "$trace"
  check "$trace: prints the same keys" "$(holds cmp -s "$out/plain.keys" "$out/broken.keys")"
  check "$trace: says so once" "$(is "$(count '/^testkeys trace: /' "$out/broken.log")" 1)"
  rm -rf "$out/store-broken"
done

# The refusal comes before the script copies anything, so this case needs no patch command. A
# case that lets the script reach its copy would, and the target would then declare the tool.
echo "case: a scratch directory inside the Go toolchain"
goroot=$(cd "$tools" && go env GOROOT)
status=0
"$script_dir/build-traced-testkeys.sh" "$goroot/testkeys-trace" > /dev/null 2> "$out/refused.log" || status=$?
check "is refused" "$(is "$status $(contains "$(< "$out/refused.log")" '^refusing to use ')" "1 true")"
check "is not made" "$(holds test ! -e "$goroot/testkeys-trace")"

summary "the traced testkeys binary and the script that builds it"
