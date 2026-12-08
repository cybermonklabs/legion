#!/usr/bin/env bash
# packages/envoy/scripts/forced-order-offline.test.sh <version>: the offline row, which proves that
# the module lists forced-order-inputs.sh wrote are whole. It runs forced-order.sh -build-only, the
# harness's own go commands up to and including go test -list, which compiles each test binary, on
# every line of internal/testnats/testdata/hooked/selections.txt of <version> (2.15.1, the linked
# version, 2.15.3 or 2.10.29), with nothing but the module tree and the committed go.sum of each
# hooked version to read modules and checksums from:
#   - GOPROXY=file://<tree>,off: forced-order.sh sets it from FORCED_ORDER_MODULE_TREE, the Bazel
#     target's @go_proxy_tree (bazel/go/proxy_tree.bzl);
#   - an empty GOMODCACHE under the run's own directory, written read-write (-modcacherw) so the
#     run can remove it;
#   - GOSUMDB at a closed port of 127.0.0.1, so a checksum the lists lack fails the build, naming its
#     module, rather than being asked of sum.golang.org.
# For 2.15.3 it also runs the natsgrant selection in full, which covers the run step, and four
# negative controls, each on a 2.15.3 line with a module cache of its own, each of which must fail
# naming the module it lacks: go-internal v1.11.0's go.mod line taken out of a copy of 2.15.3's
# go.sum (which antithesis-sdk-go@v0.8.0-default-no-op's go.mod requires); nats-server v2.15.1's
# .mod taken out of a copy of the tree (the linked version's go.mod, read before the replace);
# nats-server v2.15.3's own line taken out of a copy of 2.15.3's go.sum (read at the source step);
# and a wrong h1: of that line.
# Each case prints PASS or FAIL with its reason; the run fails when any case does.
set -u

version="${1:?usage: forced-order-offline.test.sh <version>}"
here="$(cd "$(dirname "$0")" && pwd)"
envoy="$(dirname "$here")"
root="$(cd "$envoy/../.." && pwd)"
hooked="$envoy/internal/testnats/testdata/hooked"
selections="$hooked/selections.txt"
out="$(mktemp -d)"
trap 'chmod -R u+w "$out" 2>/dev/null; rm -rf -- "$out"' EXIT
failed=0
cases=0

# The tree forced-order.sh reads, resolved as it resolves it, for the controls' copy of it.
tree="${FORCED_ORDER_MODULE_TREE:?FORCED_ORDER_MODULE_TREE names no module tree: the offline row reads modules from @go_proxy_tree alone}"
case "$tree" in
  /*) ;;
  *) [ -z "${TEST_SRCDIR:-}" ] || tree="$TEST_SRCDIR/$tree" ;;
esac
[ ! -f "$tree" ] || tree="$(dirname "$tree")"
tree="$(cd "$tree" && pwd)" || { echo "FAIL: UNKNOWN, no module tree at $FORCED_ORDER_MODULE_TREE"; exit 1; }

closed_sumdb='sum.golang.org http://127.0.0.1:9'

# harness <log> <cache> [<NAME=VALUE>...] -- <forced-order.sh argument>...: forced-order.sh from the
# checkout's root, offline, on a module cache of its own; its status is the function's.
harness() {
  local log=$1 cache=$2
  shift 2
  local assignments=()
  while [ "$1" != -- ]; do
    assignments+=("$1")
    shift
  done
  shift
  mkdir -p "$cache"
  (cd "$root" && env GOMODCACHE="$cache" GOSUMDB="$closed_sumdb" GOFLAGS="${GOFLAGS:+$GOFLAGS }-modcacherw" \
    ${assignments[@]+"${assignments[@]}"} "$here/forced-order.sh" "$@") >"$log" 2>&1
}

pass() { echo "PASS $1"; }
fail() {
  echo "FAIL $1"
  failed=$((failed + 1))
}

# The lines of <version>: <version> [<NAME=VALUE>...] <forced-order.sh argument>... (selections.txt's
# header says so).
lines=()
while IFS= read -r line; do
  case "$line" in '' | '#'*) continue ;; esac
  [ "${line%% *}" = "$version" ] && lines+=("$line")
done <"$selections"
if [ "${#lines[@]}" -eq 0 ]; then
  echo "FAIL: $selections holds no line of version $version"
  exit 1
fi

# One cache for every line of the version: each build adds what it fetched from the tree, and none
# of them reaches anything else.
cache="$out/cache"
natsgrant=""
light=""
for line in "${lines[@]}"; do
  read -r -a words <<<"$line"
  assignments=()
  arguments=()
  for word in "${words[@]:1}"; do
    if [ "${#arguments[@]}" -eq 0 ] && [[ $word =~ ^[A-Z_][A-Z0-9_]*= ]]; then
      assignments+=("$word")
    else
      arguments+=("$word")
    fi
  done
  [[ " ${arguments[*]} " != *" ./natsgrant/ "* ]] || natsgrant="$line"
  # The controls build the lightest line of Envoy's workspace: internal/testnats's own tests.
  [ "${#assignments[@]}" -ne 0 ] || [[ " ${arguments[*]} " != *" -C packages/envoy "*" ./internal/testnats/ " ]] ||
    light="$line"
  cases=$((cases + 1))
  log="$out/build-$cases.log"
  if harness "$log" "$cache" ${assignments[@]+"${assignments[@]}"} -- -build-only "${arguments[@]}"; then
    pass "build-only: $line"
  else
    fail "build-only: $line"
    cat "$log"
  fi
done

if [ "$version" = 2.15.3 ]; then
  # The natsgrant selection in full: the run step's go test reads what -list compiled, offline.
  cases=$((cases + 1))
  if [ -z "$natsgrant" ]; then
    fail "run: $selections holds no natsgrant line of 2.15.3"
  else
    read -r -a words <<<"$natsgrant"
    if harness "$out/run.log" "$cache" -- "${words[@]:1}" &&
      grep -qE '^testnats: the NATS server reports version 2\.15\.3$' "$out/run.log"; then
      pass "run: $natsgrant"
    else
      fail "run: $natsgrant"
      cat "$out/run.log"
    fi
  fi

  if [ -z "$light" ]; then
    cases=$((cases + 1))
    fail "controls: $selections holds no 2.15.3 line of packages/envoy's ./internal/testnats/ to build them on"
    light="$natsgrant"
  fi
  read -r -a control <<<"$light"
  control=("${control[@]:1}")

  # control <name> <want> [<NAME=VALUE>...]: that line, built offline on an empty module
  # cache of its own with the assignments, must fail and name want.
  control() {
    local name=$1 want=$2
    shift 2
    cases=$((cases + 1))
    if harness "$out/$name.log" "$out/$name-cache" "$@" -- -build-only "${control[@]}"; then
      fail "control $name: the build passed, want a failure naming $want"
    elif grep -qF -- "$want" "$out/$name.log"; then
      pass "control $name: $(grep -F -- "$want" "$out/$name.log" | head -n 1)"
    else
      fail "control $name: the build failed without naming $want"
      cat "$out/$name.log"
    fi
  }

  # copy_hooked <name> <sed program>: a copy of testdata/hooked whose 2.15.3 go.sum the program
  # edited, and whose edit took.
  copy_hooked() {
    cp -R "$hooked" "$out/$1-hooked"
    sed -i "$2" "$out/$1-hooked/v2.15.3/go.sum"
    ! cmp -s "$hooked/v2.15.3/go.sum" "$out/$1-hooked/v2.15.3/go.sum"
  }

  if copy_hooked go-internal '\#^github.com/rogpeppe/go-internal v1.11.0/go.mod #d'; then
    control go-internal 'github.com/rogpeppe/go-internal@v1.11.0' FORCED_ORDER_HOOKED="$out/go-internal-hooked"
  else
    cases=$((cases + 1))
    fail "control go-internal: v2.15.3/go.sum holds no line of github.com/rogpeppe/go-internal v1.11.0/go.mod to take out"
  fi

  # A tree of links to the tree's files, less the linked version's .mod.
  cp -as "$tree" "$out/linked-mod-tree"
  if rm "$out/linked-mod-tree/github.com/nats-io/nats-server/v2/@v/v2.15.1.mod" 2>/dev/null; then
    control linked-mod 'github.com/nats-io/nats-server/v2@v2.15.1' FORCED_ORDER_MODULE_TREE="$out/linked-mod-tree"
  else
    cases=$((cases + 1))
    fail "control linked-mod: the tree holds no github.com/nats-io/nats-server/v2/@v/v2.15.1.mod to take out"
  fi

  if copy_hooked source-line '\#^github.com/nats-io/nats-server/v2 v2.15.3 #d'; then
    control source-line 'github.com/nats-io/nats-server/v2@v2.15.3' FORCED_ORDER_HOOKED="$out/source-line-hooked"
  else
    cases=$((cases + 1))
    fail "control source-line: v2.15.3/go.sum holds no line of github.com/nats-io/nats-server/v2 v2.15.3 to take out"
  fi

  # The same line with another h1:, as a list written from other bytes would hold.
  if copy_hooked wrong-sum 's#^\(github.com/nats-io/nats-server/v2 v2.15.3 h1:\).*$#\1AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=#'; then
    control wrong-sum 'github.com/nats-io/nats-server/v2@v2.15.3' FORCED_ORDER_HOOKED="$out/wrong-sum-hooked"
  else
    cases=$((cases + 1))
    fail "control wrong-sum: v2.15.3/go.sum holds no h1: line of github.com/nats-io/nats-server/v2 v2.15.3 to change"
  fi
fi

echo "forced-order-offline.test.sh $version: $failed failed of $cases"
[ "$failed" -eq 0 ]
