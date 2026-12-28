# shellcheck shell=bash
# Sourced by whole.sh and small.sh once $base holds the unchanged tree's results and the tree is changed.
cp patches/rules_go-action-memory.patch "$work/new.patch"
bazel shutdown
if (($(nproc) > 4)); then pin=(taskset -c "$(four_cpus)"); fi
note "pinned ${pin[*]:-none}"
flags=("${ci[@]}" --jobs=64 --local_resources=cpu=4 --local_resources=memory="${STEP_MEMORY:-7992}" --noslim_profile --keep_going)
round=0
for variant in "$@"; do
  round=$((round + 1)) run=$round-$variant
  echo "== $run"
  cp "$work/new.patch" patches/rules_go-action-memory.patch
  [[ ${variant%+first} == new ]] || cp "proof/variants/${variant%+first}.patch" patches/rules_go-action-memory.patch
  bazel clean > /dev/null 2>&1
  bazel shutdown
  rm -rf "$work/cache"
  cp -al "$base" "$work/cache"
  # Analysis and the downloads it starts are done before the clock starts.
  bazel build "${flags[@]}" --disk_cache="$work/cache" --nobuild --target_pattern_file="$out/selection.txt" > "$out/analysis-$run.log" 2>&1
  before=$(oom_kills) started=$SECONDS parts=(tests rest)
  if [[ $variant == *+first ]]; then
    parts=(first tests rest)
    watched "$run-first" build "${flags[@]}" --disk_cache="$work/cache" --profile="$work/$run-first.gz" \
      --output_groups=compilation_outputs "//$api:api_test_inner"
  fi
  watched "$run-tests" build "${flags[@]}" --disk_cache="$work/cache" --target_pattern_file="$out/selection.txt" \
    --build_tests_only --test_tag_filters=-manual --test_size_filters=small --profile="$work/$run-tests.gz"
  watched "$run-rest" build "${flags[@]}" --disk_cache="$work/cache" --target_pattern_file="$out/selection.txt" --profile="$work/$run-rest.gz"
  note "ROUND $run seconds $((SECONDS - started)) oom kills $(($(oom_kills) - before)) disk $(df -m --output=avail /work | tail -1) MB free"
  for part in "${parts[@]}"; do
    python3 proof/waits.py "$run-$part" "$work/$run-$part.gz" "$out/$run-$part" | tee "$out/$run-$part/waits.txt"
  done
done
cp "$work/new.patch" patches/rules_go-action-memory.patch
