#!/usr/bin/env bash
# measure.sh: the peak memory and the time of each large Go compile, on four processors, alone and in pairs.
# It also stores the disk cache of the unedited tree, from which pair.sh starts.
set -uo pipefail
cd "$(git rev-parse --show-toplevel)" || exit 1
source proof/lib.sh
all=$(nproc)
cache=$work/cache
mem=$(($(cat /sys/fs/cgroup/memory.max) / 1048576 * 6 / 10))
dispatch=packages/envoy/internal/dispatch
owners=("//$api:all" "//$dispatch/store:all" "//$dispatch/graphcensus:all" "//$dispatch/processes:all" "//$dispatch/inbox:all"
  "//$dispatch/deliveryrank:all" "//$dispatch/mergebot:all")
mapfile -t large < <(git ls-files 'packages/*.go' | sed 's|/[^/]*$||' | sort | uniq -c | awk '$1 >= 150 { print $2 }')
note "large packages: ${large[*]}"

warm=(--disk_cache="$cache" --jobs="$all" --local_resources=cpu="$all" --local_resources=memory="$mem")
bazel query --config=ci --curses=no "kind('rule', rdeps(//packages/envoy/..., //$api:api))" 2> "$out/query.log" | grep '^//' | sort > "$out/selection-api.txt"
bazel query --config=ci --curses=no "kind('rule', rdeps(//packages/envoy/..., //$dispatch/store:store))" 2>> "$out/query.log" | grep '^//' | sort > "$out/selection-store.txt"
note "selection of api $(wc -l < "$out/selection-api.txt"), of store $(wc -l < "$out/selection-store.txt")"
cat "$out"/selection-*.txt | sort -u > "$work/warm.txt"
printf "//%s:all\n" "${large[@]}" >> "$work/warm.txt"
watched warm build "${ci[@]}" "${warm[@]}" --target_pattern_file="$work/warm.txt" || note "warm build had failures"
bazel aquery --config=ci --config=test-env --config=ci-test-env --curses=no --output=jsonproto --include_commandline=false \
  "mnemonic('GoCompilePkg', deps(set($(tr '\n' ' ' < "$out/selection-api.txt"))))" > "$work/aquery.json" 2> "$out/aquery.log" || note "aquery failed"
python3 proof/count.py "$work/aquery.json" > "$out/go-compiles.tsv" 2>> "$out/aquery.log"
note "aquery rows $(wc -l < "$out/go-compiles.tsv")"
note "cache $(du -sm "$cache" | cut -f1) MB"
(tar -C "$cache" -cf - . | zstd -q -3 -T0 -o "$work/cache.tar.zst" && note "archive $(du -m "$work/cache.tar.zst" | cut -f1) MB" &&
  "$RT_STORE" put "$work/cache.tar.zst" "cache-$(git rev-parse --short=12 HEAD^).tar.zst") | tee -a "$out/notes.txt"
rm -f "$work/cache.tar.zst"

bazel shutdown
pin=(taskset -c "$(four_cpus)")
note "pinned: ${pin[*]} siblings $(cat /sys/devices/system/cpu/cpu0/topology/thread_siblings_list)"
measured=(--disk_cache="$cache" --local_resources=cpu=4 --local_resources=memory=100000)
edit() { # a comment after the last line changes a compile's input and nothing that depends on its output
  local package file
  for package in "$@"; do
    file=$(git ls-files "$package/*.go" | grep -v '_test\.go$' | grep -v "$package/.*/" | head -1)
    printf '\n// %s\n' "$RANDOM$RANDOM" >> "$file"
  done
}
edit "$api"
watched alone build "${ci[@]}" "${measured[@]}" --jobs=1 --norun_validations "${owners[@]}"
edit "$api"
watched pairs build "${ci[@]}" "${measured[@]}" --jobs=2 --norun_validations "${owners[@]}"
edit "$api"
watched lint-alone build "${ci[@]}" "${measured[@]}" --jobs=1 --output_groups=nogo_fix "//$api:api_test_vet" "//$dispatch/store:store_test_vet" "//$api:api"
edit "${large[@]}"
watched others build "${ci[@]}" "${measured[@]}" --jobs=1 --norun_validations $(printf '//%s:all ' "${large[@]}")
edit "$api"
watched four build "${ci[@]}" "${measured[@]}" --jobs=4 --norun_validations "${owners[@]}"
note "oom kills $(oom_kills)"
python3 proof/show.py "$out"/*/processes.jsonl
