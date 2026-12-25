#!/usr/bin/env bash
# Scratch, never merged: bazel-diff between base B and head H as ci.yaml runs it, once plainly and
# once for each way of naming the Go proxy repositories to --fineGrainedHashExternalRepos, printing
# each selection's size and whether it keeps the proxy's real readers and drops the tool repos.
set -uo pipefail
B=$1
shift
H=$1
out=/work/x
mkdir -p "$out"
root=$PWD
w=${RUNNER_TEMP:?}
# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
bin=$w/sel-bin
mkdir -p "$bin"
ci_tools_fetch bazelisk "$bin/bazel" || exit 3
chmod +x "$bin/bazel"
digest=$(ci_tools_digest bazel)
version=$(ci_tools_field bazel version)
home=$w/sel-bazelisk
mkdir -p "$home/downloads/sha256/$digest/bin" "$home/downloads/metadata/bazelbuild"
ci_tools_fetch bazel "$home/downloads/sha256/$digest/bin/bazel" || exit 3
chmod +x "$home/downloads/sha256/$digest/bin/bazel"
printf '%s' "$digest" > "$home/downloads/metadata/bazelbuild/bazel-$version-linux-x86_64"
ci_tools_fetch bazel-diff "$bin/bazel-diff" || exit 3
chmod +x "$bin/bazel-diff"
export BAZELISK_HOME=$home BAZELISK_VERIFY_SHA256=$digest PATH=$bin:$PATH
TESTED_SHA=$H bash .github/actions/setup-bazel/home-rc.sh || exit 3
bazel_bin=$(command -v bazel)
git -C "$root" worktree add --quiet --detach "$w/base" "$B" || exit 3
git -C "$root" worktree add --quiet --detach "$w/head" "$H" || exit 3
(cd "$w/head" && bazel query --config=ci 'kind(go_module_proxy, @go_module_proxy_graph//...)' --output=label) > "$out/proxy-label.txt" 2>&1
echo "the proxy target: $(tail -1 "$out/proxy-label.txt")"
(cd "$w/head" && bazel mod dump_repo_mapping '' 2>/dev/null | tr ',' '\n' | grep -i 'go_module_proxy\|registry_inputs') > "$out/repo-mapping.txt" 2>&1
echo "canonical names:"; cat "$out/repo-mapping.txt"
proxies=(go_module_proxy go_module_proxy_served go_module_proxy_go_licenses go_module_proxy_graph registry_inputs)
at=$(for p in "${proxies[@]}"; do printf '@%s,' "$p"; done)
at=${at%,}
atat=$(for p in "${proxies[@]}"; do c=$(grep -o "\"$p\":\"[^\"]*\"" "$out/repo-mapping.txt" | cut -d'"' -f4); printf '@@%s,' "$c"; done)
atat=${atat%,}
echo "at: $at"
echo "atat: $atat"
for variant in none at atat; do
  flags=()
  case $variant in
    at) flags=(--fineGrainedHashExternalRepos "$at") ;;
    atat) flags=(--fineGrainedHashExternalRepos "$atat") ;;
  esac
  bazel-diff generate-hashes --workspacePath "$w/base" --bazelPath "$bazel_bin" \
    --bazelStartupOptions=--batch --bazelStartupOptions="--output_base=$w/base-output" \
    --bazelCommandOptions=--config=ci --partialGraph "${flags[@]}" "$out/base-$variant.json" > "$out/base-$variant.log" 2>&1
  b=$?
  echo "variant $variant: base exit $b"
  ((b == 0)) || { tail -3 "$out/base-$variant.log" | cut -c1-300; continue; }
  for head in "$@"; do
    short=${head:0:12}
    [ -d "$w/head-$short" ] || git -C "$root" worktree add --quiet --detach "$w/head-$short" "$head" || exit 3
    bazel-diff generate-hashes --workspacePath "$w/head-$short" --bazelPath "$bazel_bin" \
      --bazelStartupOptions="--output_base=$w/head-output" \
      --bazelCommandOptions=--config=ci --partialGraph --baseHashes "$out/base-$variant.json" \
      --partialGraphRebuildPattern go.mod,go.sum,go.work.sum "${flags[@]}" "$out/head-$variant-$short.json" > "$out/head-$variant-$short.log" 2>&1
    h=$?
    bazel-diff get-impacted-targets --startingHashes "$out/base-$variant.json" --finalHashes "$out/head-$variant-$short.json" \
      --targetType Rule --output "$out/impacted-$variant-$short.txt" > "$out/impacted-$variant-$short.log" 2>&1
    i=$?
    n=$(wc -l < "$out/impacted-$variant-$short.txt" 2>/dev/null || echo -)
    printf '  head %s: exit %s/%s, %s rules;' "$short" "$h" "$i" "$n"
    for t in //bazel/nats:server //bazel/tools:zig_lib //bazel/go:check_go_work_sum //tools/quality/internal/tools:tools_tsc_identity_test; do
      printf ' %s=%s' "${t##*:}" "$(grep -cxF "$t" "$out/impacted-$variant-$short.txt" 2>/dev/null)"
    done
    printf ' proxy-targets=%s\n' "$(grep -c 'go_module_proxy' "$out/impacted-$variant-$short.txt" 2>/dev/null)"
    grep -i 'partial graph:.*\(derived\|full generation\)' "$out/head-$variant-$short.log" | head -1 | cut -c1-240
    ((h == 0)) || tail -2 "$out/head-$variant-$short.log" | cut -c1-300
    (cd "$w/head-$short" && bazel --output_base="$w/head-output" shutdown) > /dev/null 2>&1
  done
done
