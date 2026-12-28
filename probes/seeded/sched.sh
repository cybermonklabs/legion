# The large steps behind a full queue of small ones, reserving ${order[*]} CPUs in turn, with the CPUs and the memory budget of a hosted runner.
flags=(--config=ci --check_visibility=false --remote_download_minimal --noshow_progress --jobs=128 --local_resources=cpu=4 --local_resources=memory=7992)
s=//packages/envoy/scripts q=//probes/seeded/queue
seeds=("$s:forced_order_seed" "$s:lastseqfault_seed" //packages/envoy/internal/dispatch/api:counted_walk_seed //packages/envoy:pi_legion_parser_seed)
builds=("$s:lastseqfault_listener_binaries" "$s:lastseqfault_binaries" //packages/pi-legion:repository_parsers //packages/pi-legion:served_parsers)
tree=$work/tree
git -C "$root" worktree add --quiet --detach "$tree" "$(git -C "$root" rev-parse HEAD)" || fail "no tree"
python3 "$here/anon.py" "$out/anon.jsonl" & sampler=$!
trap 'kill $sampler 2> /dev/null' EXIT
root=$tree bz 5400 build "${flags[@]}" "${seeds[@]}" "${builds[@]}" > "$out/before.log" 2>&1 || fail "main's steps do not build: $(tail -5 "$out/before.log")"
say "main's steps: $(grep -E 'processes:' "$out/before.log")"
root=$tree bz 5400 build "${flags[@]}" --remote_download_outputs=all //bazel/go/internal/seedcache //bazel/tools:zig //bazel/tools:zig_lib //bazel/tools:go_cgo_stdlib_zig_cache //bazel/tools:jq @go_module_proxy//:proxy @go_module_proxy_served//:proxy > "$out/tools.log" 2>&1 || say "the tools: $(tail -3 "$out/tools.log")"
python3 "$here/reserve.py" "$tree" gate || fail "no gate"
bin=$(root=$tree bz 300 info --config=ci bazel-bin 2> /dev/null)
phase() { # <label> <a|b> <queue> <large step>...
  local label=$1 letter=$2 queue=$3 start code=0
  shift 3
  echo "$run_name $label" > "$tree/probes/seeded/queue/salt_$letter.txt"
  root=$tree bz 300 info --config=ci release > /dev/null 2>&1
  start=$(date +%s.%N)
  root=$tree bz 7200 build "${flags[@]}" --profile="$out/$label.profile.gz" --noslim_profile --experimental_profile_include_target_label "$q:$queue" "$@" > "$out/$label.log" 2>&1 || code=$?
  say "$label: exit $code; $(grep -E 'processes:|Killed|No space|cannot allocate' "$out/$label.log" | tr '\n' ' ')"
  [[ $code == 0 ]] || grep -vE '^(INFO|Loading|Analyzing)' "$out/$label.log" | cut -c1-500 | tail -n 30
  while IFS= read -r line; do say "$line"; done < <(python3 "$here/waits.py" "$out/$label.profile.gz" "$label" "$bin/probes/seeded/queue/$queue" "$out/anon.jsonl" "$start" 2>&1)
}
# What the parsers' seed holds by itself, with no queue beside it.
echo "$run_name alone" > "$tree/probes/seeded/queue/salt_a.txt"
sleep 5
start=$(date +%s)
root=$tree bz 3600 build "${flags[@]}" //packages/envoy:pi_legion_parser_seed > "$out/alone.log" 2>&1 || say "the parsers' seed alone failed: $(tail -3 "$out/alone.log")"
say "pi_legion_parser_seed alone: $(($(date +%s) - start)) s, held $(python3 "$here/anon.py" peak "$out/anon.jsonl" "$start" "$(date +%s)") MB; $(grep -E 'processes?:' "$out/alone.log")"
for cpus in "${order[@]}"; do
  python3 "$here/reserve.py" "$tree" "$cpus" || fail "no reservation of $cpus"
  phase "cpu$cpus-seeds" a small_a "${seeds[@]}"
  phase "cpu$cpus-builds" b small_b "${builds[@]}"
  if [[ $cpus == 1 ]]; then phase cpu1-beside-1500MB a middle_a //packages/envoy:pi_legion_parser_seed; fi
done
# Another reservation, the same salts: does either step run again?
python3 "$here/reserve.py" "$tree" 3
root=$tree bz 3600 build "${flags[@]}" //packages/envoy:pi_legion_parser_seed //packages/pi-legion:served_parsers > "$out/key.log" 2>&1
say "two of the steps with another reservation: $(grep -E 'processes?:' "$out/key.log")"
# go limited to the one CPU it reserves, beside the queue.
python3 "$here/reserve.py" "$tree" 1
two=(//packages/envoy/internal/dispatch/api:counted_walk_seed //packages/envoy:pi_legion_parser_seed)
phase go-sees-all a small_a "${two[@]}"
python3 "$here/reserve.py" "$tree" limit && phase go-limited-to-1 a small_a "${two[@]}"
kill $sampler 2> /dev/null
