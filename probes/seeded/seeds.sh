flags=(--config=ci --check_visibility=false --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
s=//packages/envoy/scripts
python3 "$here/anon.py" "$out/anon.jsonl" & sampler=$!
trap 'kill $sampler 2> /dev/null' EXIT
one() { # <name> <bazel arguments>...
  local label=$1 start code=0 end
  shift
  start=$(date +%s)
  bz 5400 "$@" --execution_log_json_file="$out/$label-exec.json" > "$out/$label.log" 2>&1 || code=$?
  end=$(date +%s)
  say "$label: exit $code in $((end - start)) s: $(grep -E 'processes:|Executed [0-9]+ out' "$out/$label.log" | tr '\n' ' '); peak $(python3 "$here/anon.py" peak "$out/anon.jsonl" "$start" "$end") MB"
  grep -E '^(seedcache|go_module_seed):' "$out/$label.log"
  [[ $code == 0 ]] || grep -vE '^(INFO|Loading|Analyzing)' "$out/$label.log" | cut -c1-600 | tail -n 40
  python3 "$here/spawns.py" "$out/$label-exec.json"
  return "$code"
}
# Everything but the steps themselves first, so that each step then runs alone.
one parts build "${flags[@]}" @go_module_proxy//:proxy //bazel/tools:jq //bazel/tools:zig //bazel/tools:zig_lib //bazel/tools:go @patch//:patch @patch//:files //bazel/go/internal/seedcache
one forced_order_seed build "${flags[@]}" "$s:forced_order_seed"
one lastseqfault_seed build "${flags[@]}" "$s:lastseqfault_seed"
for step in forced_order_linked_binaries forced_order_intake_binaries forced_order_v2_10_29_binaries lastseqfault_binaries lastseqfault_listener_binaries; do
  one "$step" build "${flags[@]}" "$s:$step"
done
bin=$(bz 300 info --config=ci bazel-bin 2> /dev/null)/packages/envoy/scripts
for seed in forced_order_seed lastseqfault_seed; do say "$seed: $(find "$bin/$seed" -type f | wc -l) files, $(du -smL "$bin/$seed" | cut -f1) MB, $(tar -chf - -C "$bin" "$seed" | zstd -3 -T4 -c 2> /dev/null | wc -c) bytes with zstd -3"; done
for seed in forced_order_seed lastseqfault_seed; do
  say "$seed: files under 4 kB: $(find -L "$bin/$seed" -type f -size -4k | wc -l); index files: $(find -L "$bin/$seed" -name '*-a' | wc -l)"
done
sums() { (cd "$1" && find -L . -type f -exec sha256sum {} + | sort -k2); }
for step in forced_order_linked_binaries forced_order_intake_binaries forced_order_v2_10_29_binaries lastseqfault_binaries lastseqfault_listener_binaries forced_order_seed lastseqfault_seed; do sums "$bin/$step" > "$out/$step.seeded.sums"; done
# A second build of the seeds in another output base: the same bytes?
one seeds_again build "${flags[@]}" --modify_execution_info='GoModuleSeed=+no-remote-cache' --sandbox_debug "$s:forced_order_seed" --action_env=NOTHING=1
sums "$bin/forced_order_seed" > "$out/forced_order_seed.again.sums"
say "forced_order_seed built twice: $(diff "$out/forced_order_seed.seeded.sums" "$out/forced_order_seed.again.sums" | grep -c '^[<>]') lines differ of $(wc -l < "$out/forced_order_seed.seeded.sums")"
# The same steps of the base commit, without a seed.
if [[ -d /work/second ]]; then
  root=/work/second one base_steps build "${flags[@]}" "$s:forced_order_linked_binaries" "$s:forced_order_intake_binaries" "$s:forced_order_v2_10_29_binaries" "$s:lastseqfault_binaries" "$s:lastseqfault_listener_binaries"
  other=$(root=/work/second bz 300 info --config=ci bazel-bin 2> /dev/null)/packages/envoy/scripts
  for step in forced_order_linked_binaries forced_order_intake_binaries forced_order_v2_10_29_binaries lastseqfault_binaries lastseqfault_listener_binaries; do
    sums "$other/$step" > "$out/$step.base.sums"
    if [[ -s $out/$step.base.sums ]] && cmp -s "$out/$step.base.sums" "$out/$step.seeded.sums"; then say "SAME BYTES $step: $(wc -l < "$out/$step.base.sums") files"; else say "DIFFERENT BYTES $step"; diff "$out/$step.base.sums" "$out/$step.seeded.sums" | cut -c1-200; fi
  done
fi
one tests test "${flags[@]}" //bazel/go/internal/seedcache:seedcache_test "$s:hooked_copy_path_test" "$s:forced_order_linked_test" "$s:forced_order_intake_test" "$s:forced_order_v2_10_29_test" "$s:lastseqfault_census_test" "$s:lastseqfault_listener_census_test"
grep -E '^//' "$out/tests.log" | cut -c1-200
kill $sampler 2> /dev/null
