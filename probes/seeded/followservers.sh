# The servers' tests and the repository's own checks at the follow-ups' head, in a tree nothing was planted in.
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --test_size_filters= --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
v=//bazel/varianttest d=//packages/envoy/cmd/dispatch
run() { # <name> <target>...
  local label=$1 start code=0
  shift
  start=$(date +%s)
  bz 7200 test "${flags[@]}" --keep_going --nocache_test_results --test_output=errors "$@" > "$out/$label.log" 2>&1 || code=$?
  say "$label: exit $code in $(($(date +%s) - start)) s: $(grep -E 'processes:|Executed [0-9]+ out' "$out/$label.log" | tr '\n' ' ')"
  grep -E '^//|^ERROR' "$out/$label.log" | tr -s ' ' | cut -c1-260 | while IFS= read -r line; do say "$label $line"; done
}
run servers "$v/..." "$d:dispatch_checkout_builds_test" "$d:dispatch_merge_bot_runtime_test" "$d:dispatch_twobuild_previous_test" "$d:dispatch_twobuild_same_test"
bz 900 query 'tests(//:all) intersect filter("gazelle|buildifier|gofmt|build_files|format", //:all)' > "$out/checks.txt" 2> "$out/checks.err" || true
if [[ -s $out/checks.txt ]]; then
  mapfile -t checks < "$out/checks.txt"
  say "the repository's checks: ${checks[*]}"
  run checks "${checks[@]}"
else
  say "UNKNOWN: the query names no check: $(tail -n 3 "$out/checks.err" | tr '\n' ' ' | cut -c1-400)"
fi
