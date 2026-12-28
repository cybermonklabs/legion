#!/usr/bin/env bash
# pair.sh <package to change> <variant>...: the build half of ci's step for one change, on a machine of a hosted
# runner's size, once per variant of the reservations. proof/variants/<variant>.patch replaces
# patches/rules_go-action-memory.patch, and "main" keeps the committed one. Each build starts with the results of
# the unchanged tree and none of the changed one.
set -uo pipefail
cd "$(git rev-parse --show-toplevel)" || exit 1
source proof/lib.sh
changed=$1 variants=("${@:2}")
name=cache-${CACHE_OF:-$(git rev-parse --short=12 HEAD^)}.tar.zst
"$RT_STORE" get "$name" "$work/cache.tar.zst" || exit 1
mkdir -p "$work/base"
zstd -q -d -c "$work/cache.tar.zst" | tar -C "$work/base" -xf - || exit 1
rm -f "$work/cache.tar.zst"
note "cache of the unchanged tree: $(du -sm "$work/base" | cut -f1) MB"
file=$(git ls-files "$changed/*.go" | grep -v '_test\.go$' | grep -v "$changed/.*/" | head -1)
bazel query --config=ci --curses=no "kind('rule', rdeps(//packages/envoy/..., //$changed:${changed##*/}))" 2> "$out/query.log" | grep '^//' | sort > "$out/selection.txt"
note "changed $file; selection $(wc -l < "$out/selection.txt") rules"
printf '\n// LargeCompilesProof is a new exported name.\nfunc LargeCompilesProof() int { return 1 }\n' >> "$file"
cp patches/rules_go-action-memory.patch "$work/main.patch"
flags=("${ci[@]}" --jobs=64 --local_resources=cpu=4 --local_resources=memory="${STEP_MEMORY:-7992}" --remote_download_minimal
  --target_pattern_file="$out/selection.txt" --noslim_profile --keep_going)
round=0
for variant in "${variants[@]}"; do
  round=$((round + 1)) run=$round-$variant
  cp "$work/main.patch" patches/rules_go-action-memory.patch
  [[ $variant == main ]] || cp "proof/variants/$variant.patch" patches/rules_go-action-memory.patch
  bazel clean > /dev/null 2>&1
  bazel shutdown
  rm -rf "$work/cache"
  cp -al "$work/base" "$work/cache"
  # Analysis and the downloads it starts are done before the clock starts.
  bazel build "${flags[@]}" --disk_cache="$work/cache" --nobuild > "$out/analysis-$run.log" 2>&1
  before=$(oom_kills)
  watched "$run-tests" build "${flags[@]}" --disk_cache="$work/cache" --build_tests_only --test_tag_filters=-manual \
    --test_size_filters=small --profile="$work/$run-tests.gz"
  watched "$run-rest" build "${flags[@]}" --disk_cache="$work/cache" --profile="$work/$run-rest.gz"
  note "$run oom kills $(($(oom_kills) - before)) disk $(df -m --output=avail /work | tail -1) MB free"
  for part in tests rest; do
    python3 proof/waits.py "$run-$part" "$work/$run-$part.gz" "$out/$run-$part" | tee "$out/$run-$part/waits.txt"
  done
done
