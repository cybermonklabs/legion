# The seed's guard: the seeds build as they are; with the SDK's own path back in, the race seed must fail and say why.
flags=(--config=ci --check_visibility=false --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
s=//packages/envoy/scripts a=//packages/envoy/internal/dispatch/api
seed() { # <name> <target>...
  local label=$1 start code=0
  shift
  start=$(date +%s)
  bz 7200 build "${flags[@]}" --execution_log_json_file="$out/$label-exec.json" "$@" > "$out/$label.log" 2>&1 || code=$?
  say "GUARD $label: exit $code in $(($(date +%s) - start)) s; $(python3 "$here/spawns.py" "$out/$label-exec.json" | grep GoModuleSeed | tr -s ' ' | cut -c1-60 | tr '\n' ' ')$(grep -h '^go_module_seed:' "$out/$label.log" | cut -c1-420 | tr '\n' ' ')"
}
seed as_it_is "$s:forced_order_seed" "$s:lastseqfault_seed" "$a:counted_walk_seed"
python3 - "$root/bazel/go/module_seed.bzl" <<'E'
import sys
text = open(sys.argv[1]).read()
old = 'go=$first/sdk/bin/go\n'
assert text.count(old) == 1
open(sys.argv[1], "w").write(text.replace(old, ''))
E
seed with_the_sdks_own_path "$s:forced_order_seed"
git -C "$root" checkout -q -- bazel/go/module_seed.bzl
one=0
bz 3000 test "${flags[@]}" //bazel/go/internal/seedcache:seedcache_test "$s:forced_order_linked_test" "$s:forced_order_listener_test" "$s:forced_order_dispatch_test" "$s:forced_order_v2_10_29_test" "$s:forced_order_intake_test" "$s:lastseqfault_census_test" "$s:lastseqfault_listener_census_test" "$a:api_norace_counted_test" > "$out/tests.log" 2>&1 || one=$?
say "GUARD tests: exit $one"
grep -E '^//' "$out/tests.log" | grep -E 'PASSED|FAILED|TIMEOUT|NO STATUS' | tr -s ' ' | while IFS= read -r line; do say "  $line"; done
