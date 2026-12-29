#!/usr/bin/env bash
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/module" "$work/linked" "$work/hidden"
printf 'module example.invalid/prepare\n\ngo 1.21\n' >"$work/module/go.mod"
printf 'go 1.21\n\nuse ./module\n' >"$work/go.work"
: >"$work/go.work.sum"
printf 'keep the original workfile\n' >"$work/original-workfile"
printf 'keep the original sum\n' >"$work/original-sum"
cp "$work/original-workfile" "$work/expected-workfile"
cp "$work/original-sum" "$work/expected-sum"
ln -s "$work/original-workfile" "$work/linked/go.work"
ln -s "$work/original-sum" "$work/linked/go.work.sum"
: >"$work/hidden/.existing"

refuse() {
  local destination=$1 log result=0
  unset LEGION_DEADLINE_END
  log=$(GOWORK="$work/go.work" GOENV=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off \
    bash "$here/forced-order.sh" -C "$work/module" -prepare "$destination" 2>&1) || result=$?
  for file in workfile sum; do
    if ! cmp -s "$work/expected-$file" "$work/original-$file"; then
      echo "FAIL: -prepare changed the original $file" >&2
      return 1
    fi
  done
  if [[ $result != 1 || $log != *'must be empty'* || -e $destination/workspace.json ]]; then
    printf 'FAIL: -prepare did not refuse a nonempty directory before writing: %s\n' "$log" >&2
    return 1
  fi
}
refuse "$work/linked"
test -L "$work/linked/go.work"
test -L "$work/linked/go.work.sum"
refuse "$work/hidden"
test -f "$work/hidden/.existing"

mkdir -p "$work/search/hidden"
(cd -- "$work" && CDPATH="$work/search" refuse hidden)
test -f "$work/hidden/.existing"
alternate_entries=$(find "$work/search/hidden" -mindepth 1 -maxdepth 1 -print -quit)
test -z "$alternate_entries"

occupied_name=$'occupied\n'
mkdir "$work/occupied" "$work/$occupied_name"
: >"$work/$occupied_name/.existing"
ln -s "$occupied_name" "$work/alias"
refuse "$work/alias"
test -L "$work/alias"
test -f "$work/$occupied_name/.existing"
alternate_entries=$(find "$work/occupied" -mindepth 1 -maxdepth 1 -print -quit)
test -z "$alternate_entries"

# An empty destination must pass the directory guard. Make the next check
# fail on purpose before it can need tools or build anything.
accept() {
  local destination=$1 log code=0
  log=$(LEGION_DEADLINE_END=1 bash "$here/forced-order.sh" -prepare "$destination" -timeout bad 2>&1) || code=$?
  if [[ $code != 1 || $log != *'-timeout bad is not whole hours'* ]]; then
    printf 'FAIL: empty -prepare directory did not reach the deadline check: %s\n' "$log" >&2
    return 1
  fi
}
empty_name=$'empty\n'
mkdir "$work/empty" "$work/$empty_name"
accept "$work/empty"
: >"$work/empty/.existing"
accept "$work/$empty_name"
test -f "$work/empty/.existing"
empty_entries=$(find "$work/$empty_name" -mindepth 1 -maxdepth 1 -print -quit)
test -z "$empty_entries"

for directory in fork fork@dev; do
  mkdir "$work/module/$directory" "$work/prepared-$directory"
  printf 'module github.com/nats-io/nats-server/v2\n\ngo 1.21\n' >"$work/module/$directory/go.mod"
  printf 'module example.invalid/prepare\n\ngo 1.21\n\nrequire github.com/nats-io/nats-server/v2 v2.15.4\n\nreplace github.com/nats-io/nats-server/v2 => ./%s\n' \
    "$directory" >"$work/module/go.mod"
  code=0
  log=$(GOWORK="$work/go.work" GOENV=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off \
    bash "$here/forced-order.sh" -C "$work/module" -prepare "$work/prepared-$directory" -server 2.15.4 2>&1) || code=$?
  if [[ $code != 1 || $log != *"with the directory "*"/$directory:"* ]]; then
    printf 'FAIL: a nats-server replaced by the directory %s was not refused as one: exit %s: %s\n' "$directory" "$code" "$log" >&2
    exit 1
  fi
done

printf 'PASS: -prepare leaves linked originals and existing hidden files untouched, and a nats-server replaced by a directory is refused\n'
