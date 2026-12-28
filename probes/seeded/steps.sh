flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
d=//packages/envoy/cmd/dispatch s=//packages/envoy/scripts
start=$(date +%s)
bz 3000 build "${flags[@]}" @go_module_proxy//:proxy "$d:dispatch_go_sources" "$d/nextrelease" "$s:forced_order_intake_tree" "$s:forced_order_linked_tree" "$s:forced_order_v2_10_29_tree" \
  //bazel/tools:jq //bazel/tools:zig //bazel/tools:zig_lib //bazel/tools:go @patch//:patch @patch//:files //bazel/go/internal/actionrunner //bazel/go/internal/seedcache > "$out/inputs.log" 2>&1 || { tail -30 "$out/inputs.log"; fail "the inputs do not build"; }
say "inputs built in $(($(date +%s) - start)) s: $(grep -E 'processes:|total action' "$out/inputs.log" | tr '\n' ' ')"
execroot=$(bz 300 info --config=ci execution_root 2> /dev/null)
files() { bz 600 cquery --config=ci "$1" --output=files 2>> "$out/cquery.log"; }
{
  for target in @go_module_proxy//:proxy "$d:dispatch_go_sources" "$d/nextrelease" "$s:forced_order_intake_tree" "$s:forced_order_linked_tree" "$s:forced_order_v2_10_29_tree" \
    //bazel/tools:jq //bazel/tools:zig @patch//:patch //bazel/go/internal/actionrunner //bazel/go/internal/seedcache; do
    printf '%s\t%s\n' "$target" "$(files "$target" | head -1)"
  done
} > "$out/paths.tsv"
files 'labels(srcs, //packages/envoy/scripts:lastseqfault_listener_binaries)' | sort -u > "$out/hooked-listener.files"
files 'labels(srcs, //packages/envoy/scripts:lastseqfault_binaries)' | sort -u > "$out/hooked.files"
files 'labels(srcs, //packages/envoy/internal/dispatch/api:api_counted_walk_binary)' | sort -u > "$out/counted.files"
files //bazel/tools:go | grep '/bin/go$' > "$out/go.path"
cat "$out/paths.tsv" "$out/go.path"; wc -l "$out"/*.files
python3 "$here/measure.py" "$execroot" "$root" "$out" "$work/m" || say "measure.py exit $?"
