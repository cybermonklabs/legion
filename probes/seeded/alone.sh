# The four tests that ran out of time in ci, each alone and uncached, at the base (/work/second) and here, twice.
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --jobs=4 --local_resources=cpu=4 --local_resources=memory=7992)
tests=(//tools/moves/internal/transform:transform_test //packages/envoy/internal/dispatch/specform:specform_counted_test //packages/envoy:code_rules_vet_tag_sets //packages/envoy:go_vet_darwin_tag_sets)
[[ -d /work/second ]] || fail "no base tree"
after=$root before=/work/second
for tree in before after; do
  root=${!tree} bz 5400 build "${flags[@]}" "${tests[@]}" > "$out/build-$tree.log" 2>&1
  say "build $tree: exit $?"
done
for round in 1 2; do
  for test in "${tests[@]}"; do
    for tree in before after; do
      label=$tree-$round-${test##*:}
      root=${!tree} bz 1800 test "${flags[@]}" --cache_test_results=no --modify_execution_info=TestRunner=+no-remote-cache "$test" > "$out/$label.log" 2>&1
      say "ALONE round $round $tree ${test##*:}: $(grep -E '^//' "$out/$label.log" | tail -1 | tr -s ' ' | cut -c1-160)"
    done
  done
done
