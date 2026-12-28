# What each forced-order build holds at its peak, alone: here with the seed, and the base's build as the control.
flags=(--config=ci --check_visibility=false --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992
  "--modify_execution_info=(ForcedOrderBinaries|HookedTestBinaries|GoCoverageTestBinary)=+no-remote-cache")
s=//packages/envoy/scripts a=//packages/envoy/internal/dispatch/api
[[ -d /work/second ]] || fail "no base tree"
here_tree=$root
python3 "$here/anon.py" "$out/anon.jsonl" & sampler=$!
trap 'kill $sampler 2> /dev/null' EXIT
root=$here_tree bz 7200 build "${flags[@]}" "$s:forced_order_seed" "$s:lastseqfault_seed" "$a:counted_walk_seed" > "$out/seeds.log" 2>&1 || fail "no seeds"
root=/work/second bz 7200 build "${flags[@]}" "$s:forced_order_linked_tree" "$s:forced_order_intake_tree" @go_module_proxy//:proxy > "$out/base-parts.log" 2>&1 || fail "no base parts"
one() { # <tree> <name> <target> <round>
  local start code=0
  local bin label=${3#//}
  bin=$(root=$1 bz 300 info --config=ci bazel-bin 2> /dev/null)/${label/://}
  [[ ! -e $bin ]] || { chmod -R u+w "$bin" && rm -rf "$bin"; }
  sleep 5
  start=$(date +%s)
  root=$1 bz 7200 build "${flags[@]}" "$3" > "$out/$2-$4.log" 2>&1 || code=$?
  say "HELD $2 round $4: exit $code in $(($(date +%s) - start)) s, $(grep -cE 'processwrapper-sandbox|linux-sandbox' "$out/$2-$4.log") ran, $(python3 "$here/anon.py" peak "$out/anon.jsonl" "$start" "$(date +%s)") MB"
}
one /work/second base_linked "$s:forced_order_linked_binaries" 1
for round in 1 2; do
  one "$here_tree" linked "$s:forced_order_linked_binaries" "$round"
  one "$here_tree" dispatch "$s:forced_order_dispatch_binaries" "$round"
  one "$here_tree" intake "$s:forced_order_intake_binaries" "$round"
  one "$here_tree" hooked_listener "$s:lastseqfault_listener_binaries" "$round"
  one "$here_tree" counted "$a:api_counted_walk_binary" "$round"
done
kill $sampler 2> /dev/null
