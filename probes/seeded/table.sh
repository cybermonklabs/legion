# Each step alone, before (/work/second, the base) and after (this tree, both changes): seconds and CPU seconds.
flags=(--config=ci --check_visibility=false --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
d=//packages/envoy/cmd/dispatch s=//packages/envoy/scripts a=//packages/envoy/internal/dispatch/api
[[ -d /work/second ]] || fail "no base tree"
after=$root before=/work/second
cpu() { awk '/^usage_usec/ {print int($2 / 1000000)}' /sys/fs/cgroup/cpu.stat; }
one() { # <before|after> <name> <bazel arguments>...: one Bazel command in one tree
  local tree=$1 label=$1_$2 start used code=0
  shift 2
  start=$(date +%s%N) used=$(cpu)
  root=${!tree} bz 7200 "$@" --execution_log_json_file="$out/$label-exec.json" > "$out/$label.log" 2>&1 || code=$?
  say "TABLE $label: exit $code, $((($(date +%s%N) - start) / 1000000000)) s, $(($(cpu) - used)) CPU s; $(grep -E 'processes:' "$out/$label.log" | tr '\n' ' ')"
  [[ $code == 0 ]] || grep -vE '^(INFO|Loading|Analyzing)' "$out/$label.log" | cut -c1-500 | tail -n 30
  python3 "$here/spawns.py" "$out/$label-exec.json" | tail -4
  return 0
}
export root
parts=(@go_module_proxy//:proxy //bazel/tools:jq //bazel/tools:zig //bazel/tools:zig_lib //bazel/tools:go @patch//:patch @patch//:files //bazel/go/internal/actionrunner //bazel/go/internal/seedcache "$d/nextrelease"
  //bazel/tools:go_cgo_stdlib_zig_cache "$d:dispatch_test_plain" "$d:dispatch_test_c1" "$d:dispatch_test_current" "$d:dispatch_twobuild_plain")
one before parts build "${flags[@]}" "${parts[@]}" "$d:dispatch_go_sources" "$s:forced_order_intake_tree" "$s:forced_order_linked_tree" "$s:forced_order_v2_10_29_tree"
one after parts build "${flags[@]}" "${parts[@]}"
pair() { # <name> <target before> <target after>...
  local label=$1 old=$2
  shift 2
  one before "$label" build "${flags[@]}" "$old"
  one after "$label" build "${flags[@]}" "$@"
}
pair planted "$d:dispatch_planted_migration_builds" "$d:dispatch_planted_migration_builds"
pair next "$d:dispatch_next_release_builds" "$d:dispatch_next_release_builds"
pair checkout "$d:checkout_builds" "$d:checkout_builds"
one after seed_forced_order build "${flags[@]}" "$s:forced_order_seed"
one after seed_lastseqfault build "${flags[@]}" "$s:lastseqfault_seed"
one after seed_counted build "${flags[@]}" "$a:counted_walk_seed"
pair hooked_listener "$s:lastseqfault_listener_binaries" "$s:lastseqfault_listener_binaries"
pair hooked_lastseqfault "$s:lastseqfault_binaries" "$s:lastseqfault_binaries"
pair forced_linked "$s:forced_order_linked_binaries" "$s:forced_order_linked_binaries"
one after forced_dispatch build "${flags[@]}" "$s:forced_order_dispatch_binaries"
pair forced_intake "$s:forced_order_intake_binaries" "$s:forced_order_intake_binaries"
pair forced_v2_10_29 "$s:forced_order_v2_10_29_binaries" "$s:forced_order_v2_10_29_binaries"
pair counted "$a:api_counted_walk_binary" "$a:api_counted_walk_binary"
where() { (cd "$1" && root=$1 bz 300 info --config=ci bazel-bin 2> /dev/null); }
old=$(where "$before") new=$(where "$after")
for name in lastseqfault_binaries lastseqfault_listener_binaries forced_order_intake_binaries forced_order_v2_10_29_binaries; do
  (cd "$old/packages/envoy/scripts/$name" && find -L . -type f -exec sha256sum {} + | sort -k2) > "$out/$name.before"
  (cd "$new/packages/envoy/scripts/$name" && find -L . -type f -exec sha256sum {} + | sort -k2) > "$out/$name.after"
  if [[ -s $out/$name.before ]] && cmp -s "$out/$name.before" "$out/$name.after"; then say "SAME BYTES $name: $(wc -l < "$out/$name.before") files"; else say "DIFFERENT BYTES $name"; fi
done
(cd "$old/packages/envoy/scripts/forced_order_linked_binaries" && sha256sum ./*.test) > "$out/linked.before"
(cd "$new/packages/envoy/scripts" && sha256sum forced_order_linked_binaries/*.test forced_order_dispatch_binaries/*.test | sed -E 's#  forced_order_[a-z]+_binaries/#  ./#' | sort -k2) > "$out/linked.after"
if [[ $(wc -l < "$out/linked.before") == 5 ]] && cmp -s <(sort -k2 "$out/linked.before") "$out/linked.after"; then say "SAME BYTES the five linked test binaries, now of two builds"; else say "DIFFERENT BYTES of the linked test binaries"; diff <(sort -k2 "$out/linked.before") "$out/linked.after"; fi
