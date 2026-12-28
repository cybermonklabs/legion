#!/usr/bin/env bash
# peaks.sh <variant>...: the peak and the time of each copy of the package api on four processors, first alone, then in
# pairs, then the two largest kinds under each variant's heap limit. Each number is printed when its process ends.
set -uo pipefail
cd "$(git rev-parse --show-toplevel)" || exit 1
source proof/lib.sh
all=$(nproc) cache=$work/cache dispatch=packages/envoy/internal/dispatch
owners=("//$api:api" "//$api:api_test_inner" "//$api:api_norace_test_inner")
for x in store graphcensus processes inbox deliveryrank mergebot outbox; do owners+=("//$dispatch/$x:${x}_test_inner"); done
daemon=packages/daemon/internal/daemon
mem=$(($(cat /sys/fs/cgroup/memory.max) / 1048576 * 6 / 10))
watched warm build "${ci[@]}" --keep_going --disk_cache="$cache" --jobs="$all" --local_resources=cpu="$all" --local_resources=memory="$mem" \
  --norun_validations "${owners[@]}" "//$daemon:daemon_test_inner" > "$out/warm.txt"
tail -3 "$out/warm.txt"
bazel shutdown
pin=(taskset -c "$(four_cpus)")
note "pinned ${pin[*]}"
measured=(--keep_going --disk_cache="$cache" --local_resources=cpu=4 --local_resources=memory=100000 --norun_validations)
edit() {
  local file
  file=$(git ls-files "$1/*.go" | grep -v '_test\.go$' | grep -v "$1/.*/" | head -1)
  printf '\n// %s\n' "$RANDOM$RANDOM" >> "$file"
}
edit "$api"
echo "== alone"
watched alone build "${ci[@]}" "${measured[@]}" --jobs=1 "${owners[@]}"
edit "$daemon"
watched daemon build "${ci[@]}" "${measured[@]}" --jobs=1 "//$daemon:daemon_test_inner"
edit "$api"
echo "== pairs"
watched pairs build "${ci[@]}" "${measured[@]}" --jobs=2 "${owners[@]}"
cp patches/rules_go-action-memory.patch "$work/main.patch"
for variant in "$@"; do
  echo "== $variant"
  cp "$work/main.patch" patches/rules_go-action-memory.patch
  cp "proof/variants/$variant.patch" patches/rules_go-action-memory.patch
  watched "$variant" build "${ci[@]}" "${measured[@]}" --jobs=1 "//$api:api" "//$api:api_test_inner"
done
note "oom kills $(oom_kills)"
