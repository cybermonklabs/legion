#!/usr/bin/env bash
# packages/envoy/scripts/forced-order-inputs.sh [--selections-only]: writes the lists every build of
# forced-order.sh reads modules and checksums from, from runs of forced-order.sh itself, so no list
# is written by hand and no go command of the harness is copied here. Run it with the network
# whenever a hooked version, a patch, a harness target or the workspace's modules change:
#
#   1. internal/testnats/testdata/hooked/selections.txt: the args of every forced-order harness
#      target of packages/envoy/scripts that runs forced-order.sh, read with
#        bazel query --output=streamed_jsonproto --proto:output_rule_attrs=args --noproto:rule_inputs_and_outputs --noproto:locations 'attr(args, "forced-order", attr(generator_function, harness_test, //packages/envoy/scripts:all))'
#      (bazel/services-inventory.sh's rule 3 filter; Bazel 8 has no --output=jsonproto for query,
#      and streamed_jsonproto is one target's JSON a line), one line a build: `<version> <args>`, the
#      version -server names or else the one packages/envoy/go.mod links. forced-order.test.sh's
#      summary module (testdata/forced-order-summary) joins it at the linked version, with GOWORK=off.
#      With --selections-only the script stops here.
#   2. runs `forced-order.sh -build-only` on every line, with the default checksum database, an
#      empty GOMODCACHE (-modcacherw), CGO_ENABLED=1 (the builds take -race), GOPROXY at
#      proxy.golang.org, and FORCED_ORDER_SUMS_OUT naming a file of each version; every hooked
#      version's committed go.sum is emptied first, so the lists hold what these runs needed and no
#      line an earlier list carried;
#   3. writes internal/testnats/testdata/hooked/v<version>/go.sum from that file, sorted, each line
#      once, and bazel/go/go_proxy_tree.bzl, the list of every .info, .mod and .zip file under
#      $GOMODCACHE/cache/download after all the runs (never sumdb/), each with the sha256 of the
#      bytes the proxy serves for it.
#
# Its inputs, for forced-order-inputs.test.sh: BAZEL (the bazel command, default bazel);
# FORCED_ORDER_INPUTS_QUERY (a file holding the query's answer, in place of running it);
# FORCED_ORDER_INPUTS_ROOT (the checkout it reads and writes, default this one);
# FORCED_ORDER_INPUTS_PROXY (the module proxy, default https://proxy.golang.org);
# FORCED_ORDER_INPUTS_HARNESS (the harness, default forced-order.sh beside this script).
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
root="${FORCED_ORDER_INPUTS_ROOT:-$(cd "$here/../../.." && pwd)}"
harness="${FORCED_ORDER_INPUTS_HARNESS:-$here/forced-order.sh}"
proxy="${FORCED_ORDER_INPUTS_PROXY:-https://proxy.golang.org}"
bazel="${BAZEL:-bazel}"
hooked="$root/packages/envoy/internal/testnats/testdata/hooked"
selections="$hooked/selections.txt"
tree_list="$root/bazel/go/go_proxy_tree.bzl"
script=packages/envoy/scripts/forced-order.sh
summary="packages/envoy/scripts/testdata/forced-order-summary"
query='attr(args, "forced-order", attr(generator_function, harness_test, //packages/envoy/scripts:all))'

die() {
  echo "forced-order-inputs.sh: $*" >&2
  exit 1
}

selections_only=""
case "${1:-}" in
  "") ;;
  --selections-only) selections_only=1 ;;
  *) die "usage: forced-order-inputs.sh [--selections-only]" ;;
esac
command -v jq >/dev/null || die "jq is not installed, and the script reads the query's JSON with it"

scratch="$(mktemp -d)"
trap 'chmod -R u+w "$scratch" 2>/dev/null; rm -rf -- "$scratch"' EXIT

# 1. The selections.
if [ -n "${FORCED_ORDER_INPUTS_QUERY:-}" ]; then
  cp "$FORCED_ORDER_INPUTS_QUERY" "$scratch/targets.json"
else
  (cd "$root" && "$bazel" query --output=streamed_jsonproto --proto:output_rule_attrs=args \
    --noproto:rule_inputs_and_outputs --noproto:locations "$query") >"$scratch/targets.json" ||
    die "bazel query '$query' failed"
fi
linked="$(awk '$1 == "github.com/nats-io/nats-server/v2" { sub(/^v/, "", $2); print $2; exit }' "$root/packages/envoy/go.mod")"
[ -n "$linked" ] || die "packages/envoy/go.mod requires no github.com/nats-io/nats-server/v2"
# Each target's args, the script's path first; a target that takes services is the service_test
# and its inner sh_test, which hold the same args. Bazel writes a $ of an argument $$.
jq -r --arg script "$script" '
  select(.type == "RULE") | .rule.attribute[]?
  | select(.name == "args") | (.stringListValue // [])
  | select(length > 1 and .[0] == $script) | .[1:] | map(gsub("\\$\\$"; "$")) | join(" ")
' "$scratch/targets.json" >"$scratch/args" || die "jq could not read the query's answer"
[ -s "$scratch/args" ] || die "the query names no target whose args run $script"
{
  while IFS= read -r args; do
    version="$linked"
    read -r -a words <<<"$args"
    for index in "${!words[@]}"; do
      [ "${words[$index]}" != -server ] || version="${words[$((index + 1))]}"
    done
    printf '%s %s\n' "$version" "$args"
  done <"$scratch/args"
  printf '%s GOWORK=off -C %s ./mixed ./pass\n' "$linked" "$summary"
} | LC_ALL=C sort -u >"$scratch/lines"
{
  cat <<'HEADER'
# Written by packages/envoy/scripts/forced-order-inputs.sh; do not edit. One build of
# packages/envoy/scripts/forced-order.sh a line: the nats-server version it hooks, any
# NAME=VALUE its environment takes, and its arguments, which are the args of a forced-order
# harness target of packages/envoy/scripts (bazel/services-inventory.sh holds each target to its
# line). forced-order-offline.test.sh builds every line of a version from the module tree alone.
HEADER
  cat "$scratch/lines"
} >"$selections"
echo "forced-order-inputs.sh: wrote $(wc -l <"$scratch/lines" | tr -d ' ') selections to $selections" >&2
[ -z "$selections_only" ] || exit 0

# 2. The builds, on an empty module cache, with the network.
cache="$scratch/gomodcache"
mkdir "$cache"
versions="$(cut -d' ' -f1 "$scratch/lines" | LC_ALL=C sort -u)"
for version in $versions; do
  [ -d "$hooked/v$version" ] || die "selections.txt names nats-server $version, which testdata/hooked has no directory for"
  : >"$hooked/v$version/go.sum"
  : >"$scratch/sums-$version"
done
while IFS= read -r line; do
  read -r -a words <<<"$line"
  version="${words[0]}"
  assignments=()
  arguments=()
  for word in "${words[@]:1}"; do
    if [ "${#arguments[@]}" -eq 0 ] && [[ $word =~ ^[A-Z_][A-Z0-9_]*= ]]; then
      assignments+=("$word")
    else
      arguments+=("$word")
    fi
  done
  echo "forced-order-inputs.sh: building $line" >&2
  (cd "$root" && env -u FORCED_ORDER_MODULE_TREE -u FORCED_ORDER_HOOKED GOMODCACHE="$cache" GOPROXY="$proxy" \
    GOFLAGS="${GOFLAGS:+$GOFLAGS }-modcacherw" CGO_ENABLED=1 FORCED_ORDER_SUMS_OUT="$scratch/sums-$version" \
    ${assignments[@]+"${assignments[@]}"} "$harness" -build-only "${arguments[@]}") ||
    die "forced-order.sh -build-only failed on: $line"
done <"$scratch/lines"

# 3. The lists.
for version in $versions; do
  LC_ALL=C sort -u "$scratch/sums-$version" >"$hooked/v$version/go.sum"
done
(cd "$cache/cache/download" && find . -path ./sumdb -prune -o -type f \( -name '*.info' -o -name '*.mod' -o -name '*.zip' \) -print) |
  sed 's#^\./##' | LC_ALL=C sort >"$scratch/files"
[ -s "$scratch/files" ] || die "the builds left no module file in $cache/cache/download"
: >"$scratch/checksums"
while IFS= read -r file; do
  # proxy.golang.org answers some .zip requests with a redirect to its storage (-L follows it, as
  # Bazel's download does); pipefail (set above) makes a failed curl fail the substitution.
  sum="$(curl -fsSL "$proxy/$file" | sha256sum)" || die "curl could not read $proxy/$file"
  sum="${sum%% *}"
  # go keeps a .zip and a .mod as the proxy served them (it rewrites a .info), so the bytes curl
  # read must be the bytes the builds read: a list of other bytes would fail every target.
  case "$file" in
    *.zip | *.mod)
      cached="$(sha256sum <"$cache/cache/download/$file")"
      [ "$sum" = "${cached%% *}" ] ||
        die "$proxy/$file has sha256 $sum, but the file the builds downloaded has ${cached%% *}"
      ;;
  esac
  printf '    "%s": "%s",\n' "$file" "$sum" >>"$scratch/checksums"
done <"$scratch/files"
{
  cat <<'HEADER'
"""Written by packages/envoy/scripts/forced-order-inputs.sh; do not edit.

Every .info, .mod and .zip file of the module cache that forced-order.sh -build-only filled on each
line of packages/envoy/internal/testnats/testdata/hooked/selections.txt, by its path on the module
proxy, with the sha256 of the bytes proxy.golang.org serves for it (bazel/go/proxy_tree.bzl).
"""

GO_PROXY_FILES = {
HEADER
  cat "$scratch/checksums"
  echo "}"
} >"$tree_list"
echo "forced-order-inputs.sh: wrote $(wc -l <"$scratch/files" | tr -d ' ') module files to $tree_list, and the go.sum of each of ${versions//$'\n'/ }" >&2
