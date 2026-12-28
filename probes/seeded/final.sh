# The second change at its final head: each seed built twice, the outputs beside the base's, the tests they feed.
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
s=//packages/envoy/scripts a=//packages/envoy/internal/dispatch/api
seeds=("$s:forced_order_seed" "$s:lastseqfault_seed" "$a:counted_walk_seed")
steps=("$s:forced_order_linked_binaries" "$s:forced_order_dispatch_binaries" "$s:forced_order_intake_binaries" "$s:forced_order_v2_10_29_binaries" "$s:lastseqfault_binaries" "$s:lastseqfault_listener_binaries" "$a:api_counted_walk_binary")
[[ -d /work/second ]] || fail "no base tree"
one() { # <name> <bazel arguments>...
  local label=$1 start code=0
  shift
  start=$(date +%s)
  bz 7200 "$@" --execution_log_json_file="$out/$label-exec.json" > "$out/$label.log" 2>&1 || code=$?
  say "$label: exit $code in $(($(date +%s) - start)) s: $(grep -E 'processes:|Executed [0-9]+ out' "$out/$label.log" | tr '\n' ' ')"
  [[ $code == 0 ]] || grep -vE '^(INFO|Loading|Analyzing)' "$out/$label.log" | cut -c1-600 | tail -n 60
  grep -E '^(//|seedcache|go_module_seed)' "$out/$label.log" | cut -c1-220
  python3 "$here/spawns.py" "$out/$label-exec.json" | tail -12
  return "$code"
}
one seeds build "${flags[@]}" --check_visibility=false "${seeds[@]}" || fail "no seeds"
bin=$(bz 300 info --config=ci bazel-bin 2> /dev/null)
sums() { (cd "$1" && find -L . -type f -exec sha256sum {} + | sort -k2); }
place() { local label=${1#//}; printf '%s/%s' "$bin" "${label/://}"; }
for seed in "${seeds[@]}"; do sums "$(place "$seed")" > "$out/${seed##*:}.one"; done
one steps build "${flags[@]}" "${steps[@]}"
one seeds_again build "${flags[@]}" --check_visibility=false --modify_execution_info='GoModuleSeed=+no-remote-cache' --action_env=NOTHING=1 "${seeds[@]}"
for seed in "${seeds[@]}"; do
  sums "$(place "$seed")" > "$out/${seed##*:}.two"
  if [[ -s $out/${seed##*:}.one ]] && cmp -s "$out/${seed##*:}.one" "$out/${seed##*:}.two"; then say "BUILT TWICE, SAME ${seed##*:}: $(wc -l < "$out/${seed##*:}.one") files"; else say "BUILT TWICE, DIFFERENT ${seed##*:}"; diff "$out/${seed##*:}.one" "$out/${seed##*:}.two" | head; fi
done
one steps_back build "${flags[@]}" "${steps[@]}"
root=/work/second one base_steps build "${flags[@]}" "$s:forced_order_linked_binaries" "$s:forced_order_intake_binaries" "$s:forced_order_v2_10_29_binaries" "$s:lastseqfault_binaries" "$s:lastseqfault_listener_binaries"
old=$(root=/work/second bz 300 info --config=ci bazel-bin 2> /dev/null)
for name in forced_order_intake_binaries forced_order_v2_10_29_binaries lastseqfault_binaries lastseqfault_listener_binaries; do
  sums "$old/packages/envoy/scripts/$name" > "$out/$name.before"
  sums "$bin/packages/envoy/scripts/$name" > "$out/$name.after"
  if [[ -s $out/$name.before ]] && cmp -s "$out/$name.before" "$out/$name.after"; then say "SAME BYTES $name: $(wc -l < "$out/$name.before") files"; else say "DIFFERENT BYTES $name"; fi
done
sums "$old/packages/envoy/scripts/forced_order_linked_binaries" | grep '[.]test$' > "$out/linked.before"
{ sums "$bin/packages/envoy/scripts/forced_order_linked_binaries"; sums "$bin/packages/envoy/scripts/forced_order_dispatch_binaries"; } | grep '[.]test$' | sort -k2 > "$out/linked.after"
if [[ $(wc -l < "$out/linked.before") == 5 ]] && cmp -s "$out/linked.before" "$out/linked.after"; then say "SAME BYTES the 5 test binaries of the linked server"; else say "DIFFERENT BYTES of the linked server's binaries"; diff "$out/linked.before" "$out/linked.after"; fi
one tests test "${flags[@]}" --keep_going //bazel/go/internal/seedcache:seedcache_test "$s:hooked_copy_path_test" "$s:forced_order_linked_test" "$s:forced_order_listener_test" "$s:forced_order_dispatch_test" \
  "$s:forced_order_v2_10_29_test" "$s:forced_order_intake_test" "$s:lastseqfault_census_test" "$s:lastseqfault_listener_census_test" "$a:api_norace_counted_test"
