# What each seeded build holds and takes on a machine with more CPUs than it reserves: the base, then this tree.
flags=(--config=ci --check_visibility=false --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=8 --local_resources=memory=12000
  "--modify_execution_info=(GoModuleSeed|ForcedOrderBinaries|HookedTestBinaries)=+no-remote-cache")
s=//packages/envoy/scripts
[[ -d /work/second ]] || fail "no base tree"
here_tree=$root
python3 "$here/anon.py" "$out/anon.jsonl" & sampler=$!
trap 'kill $sampler 2> /dev/null' EXIT
sums() { (cd "$1" && find -L . -type f -exec sha256sum {} + | sort -k2); }
for tree in /work/second "$here_tree"; do
  root=$tree bz 7200 build "${flags[@]}" @go_module_proxy//:proxy //bazel/tools:go_cgo_stdlib_zig_cache //bazel/go/internal/seedcache //bazel/tools:jq @patch//:patch > "$out/parts.log" 2>&1 || fail "no parts of $tree"
done
one() { # <before|after> <tree> <target>
  local start code=0 bin label=${3##*:}
  bin=$(root=$2 bz 300 info --config=ci bazel-bin 2> /dev/null)/packages/envoy/scripts/$label
  sleep 5
  start=$(date +%s)
  root=$2 bz 7200 build "${flags[@]}" --execution_log_json_file="$out/$1-$label-exec.json" "$3" > "$out/$1-$label.log" 2>&1 || code=$?
  say "CPUS $1 $label: exit $code in $(($(date +%s) - start)) s, $(python3 "$here/anon.py" peak "$out/anon.jsonl" "$start" "$(date +%s)") MB; $(grep -hE '^seedcache:' "$out/$1-$label.log" | tr '\n' ' ')$(python3 "$here/spawns.py" "$out/$1-$label-exec.json" | grep -E 'GoModuleSeed|ForcedOrder|HookedTest' | tr -s ' ' | cut -c1-90 | tr '\n' ' ')"
  sums "$bin" > "$out/$1-$label.sums"
}
for label in forced_order_seed forced_order_dispatch_binaries forced_order_linked_binaries forced_order_intake_binaries forced_order_v2_10_29_binaries lastseqfault_seed lastseqfault_listener_binaries lastseqfault_binaries; do
  one before /work/second "$s:$label"
  one after "$here_tree" "$s:$label"
  if [[ -s $out/before-$label.sums ]] && cmp -s "$out/before-$label.sums" "$out/after-$label.sums"; then say "CPUS SAME BYTES $label"; else say "CPUS OTHER BYTES $label: $(diff "$out/before-$label.sums" "$out/after-$label.sums" | grep -c '^[<>]') lines"; fi
done
kill $sampler 2> /dev/null
