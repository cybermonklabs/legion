# The forced-order targets apart: they pass, what an edit to Dispatch reruns, and what each step's build costs alone.
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
s=//packages/envoy/scripts
one() { # <name> <bazel arguments>...
  local label=$1 start code=0
  shift
  start=$(date +%s)
  bz 7200 "$@" --execution_log_json_file="$out/$label-exec.json" > "$out/$label.log" 2>&1 || code=$?
  say "$label: exit $code in $(($(date +%s) - start)) s: $(grep -E 'processes:|Executed [0-9]+ out' "$out/$label.log" | tr '\n' ' '); $(grep -hE '^(seedcache|go_module_seed):' "$out/$label.log" | tr '\n' ' ')"
  [[ $code == 0 ]] || grep -vE '^(INFO|Loading|Analyzing)' "$out/$label.log" | cut -c1-600 | tail -n 60
  python3 "$here/spawns.py" "$out/$label-exec.json"
  grep -E '^//' "$out/$label.log" | cut -c1-200
  return "$code"
}
tests=("$s:forced_order_linked_test" "$s:forced_order_listener_test" "$s:forced_order_dispatch_test" "$s:forced_order_v2_10_29_test" "$s:hooked_copy_path_test")
one seed build "${flags[@]}" "$s:forced_order_seed" "$s:lastseqfault_seed"
one build_linked build "${flags[@]}" "$s:forced_order_linked_binaries"
one build_dispatch build "${flags[@]}" "$s:forced_order_dispatch_binaries"
one tests test "${flags[@]}" --test_output=errors "${tests[@]}"
dispatch=$root/packages/envoy/internal/dispatch/api/spec_terms.go
printf '\nvar _ = "an edit of Dispatch"\n' >> "$dispatch"
one after_an_edit_of_dispatch test "${flags[@]}" "${tests[@]}"
git -C "$root" checkout -q -- "$dispatch"
bus=$(ls "$root"/packages/envoy/internal/bus/*.go | grep -v _test.go | head -1)
printf '\nvar _ = "an edit of the bus"\n' >> "$bus"
one after_an_edit_of_the_bus test "${flags[@]}" "${tests[@]}"
git -C "$root" checkout -q -- "$bus"
bz 900 query 'kind("_test rule", rdeps(//packages/envoy/scripts:all, //packages/envoy/internal/bus:bus_test, 1))' 2> /dev/null | head
