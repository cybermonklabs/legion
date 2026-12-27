# Each step of the base alone, held to run here: CI's cache has their results. Seconds and CPU seconds.
steps='DispatchPlantedMigrationBuilds|DispatchNextReleaseBuild|DispatchCheckoutBuilds|HookedTestBinaries|ForcedOrderBinaries|GoCoverageTestBinary'
flags=(--config=ci --check_visibility=false --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992
  "--modify_execution_info=($steps)=+no-remote-cache")
d=//packages/envoy/cmd/dispatch s=//packages/envoy/scripts a=//packages/envoy/internal/dispatch/api
cpu() { awk '/^usage_usec/ {print int($2 / 1000000)}' /sys/fs/cgroup/cpu.stat; }
one() { # <name> <bazel arguments>...
  local label=$1 start used code=0
  shift
  start=$(date +%s) used=$(cpu)
  bz 7200 "$@" --execution_log_json_file="$out/$label-exec.json" > "$out/$label.log" 2>&1 || code=$?
  say "BEFORE $label: exit $code, $(($(date +%s) - start)) s, $(($(cpu) - used)) CPU s; $(grep -E 'processes:' "$out/$label.log" | tr '\n' ' ')"
  [[ $code == 0 ]] || grep -vE '^(INFO|Loading|Analyzing)' "$out/$label.log" | cut -c1-500 | tail -n 30
  python3 "$here/spawns.py" "$out/$label-exec.json" | tail -4
}
one parts build "${flags[@]}" @go_module_proxy//:proxy //bazel/tools:jq //bazel/tools:zig //bazel/tools:zig_lib //bazel/tools:go @patch//:patch @patch//:files //bazel/go/internal/actionrunner "$d/nextrelease" \
  "$d:dispatch_go_sources" "$s:forced_order_intake_tree" "$s:forced_order_linked_tree" "$s:forced_order_v2_10_29_tree"
one planted build "${flags[@]}" "$d:dispatch_planted_migration_builds"
one next build "${flags[@]}" "$d:dispatch_next_release_builds"
one checkout build "${flags[@]}" "$d:checkout_builds"
one hooked_listener build "${flags[@]}" "$s:lastseqfault_listener_binaries"
one hooked_lastseqfault build "${flags[@]}" "$s:lastseqfault_binaries"
one forced_linked build "${flags[@]}" "$s:forced_order_linked_binaries"
one forced_intake build "${flags[@]}" "$s:forced_order_intake_binaries"
one forced_v2_10_29 build "${flags[@]}" "$s:forced_order_v2_10_29_binaries"
one counted build "${flags[@]}" "$a:api_counted_walk_binary"
