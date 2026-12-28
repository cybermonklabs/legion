flags=(--config=ci --check_visibility=false --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
d=//packages/envoy/cmd/dispatch
timed() { # <name> <bazel arguments>...
  local label=$1 start code=0
  shift
  start=$(date +%s)
  bz 5400 "$@" > "$out/$label.log" 2>&1 || code=$?
  say "$label: exit $code in $(($(date +%s) - start)) s: $(grep -E 'processes:|total action|Executed [0-9]+ out' "$out/$label.log" | tr '\n' ' ')"
  [[ $code == 0 ]] || grep -vE '^(INFO|Loading|Analyzing)' "$out/$label.log" | cut -c1-600 | tail -n 40
  return "$code"
}
targets=("$d:checkout_builds" "$d:dispatch_next_release_builds" "$d:dispatch_planted_migration_builds")
timed servers build "${flags[@]}" "$d:dispatch_test_plain" "$d:dispatch_test_c1" "$d:dispatch_test_current" "$d:dispatch_twobuild_plain"
if timed variants build "${flags[@]}" --execution_log_json_file="$out/variants-exec.json" "--profile=$out/variants-profile.gz" "${targets[@]}"; then
  python3 - "$out/variants-exec.json" <<'E'
import json, sys
text = open(sys.argv[1]).read()
decoder, at, rows = json.JSONDecoder(), 0, []
while at < len(text):
    while at < len(text) and text[at].isspace():
        at += 1
    if at >= len(text):
        break
    row, at = decoder.raw_decode(text, at)
    rows.append(row)
total = 0
for row in rows:
    metrics = row.get("metrics", {})
    wall = float(metrics.get("executionWallTime", "0s").rstrip("s") or 0)
    if not row.get("cacheHit"):
        total += wall
    print("  %6.1f s hit=%s %s %s %s" % (wall, row.get("cacheHit"), row.get("mnemonic"), row.get("targetLabel"), (row.get("listedOutputs") or ["?"])[0][-90:]))
print("  %.1f s run here" % total)
E
  bin=$(bz 300 info --config=ci bazel-bin 2> /dev/null)
  for dir in checkout_builds dispatch_next_release_builds dispatch_planted_migration_builds; do (cd "$bin/packages/envoy/cmd/dispatch/$dir" && find . -type f -printf '%s %p\n'; find . -name '*.left-out' -exec sh -c 'echo "$1:"; cat "$1"' _ {} \;); done
fi
timed control_same build "${flags[@]}" //probes/seeded/variants:same
for control in exported moved; do
  if timed "control_$control" build "${flags[@]}" "//probes/seeded/variants:$control"; then say "CONTROL $control LINKED, and must not"; else say "control $control refused, as it must: $(grep -m1 -A3 'fingerprint mismatch' "$out/control_$control.log" | tr '\n' ' ')"; fi
done
tests=("$d:dispatch_checkout_builds_test" "$d:dispatch_merge_bot_runtime_test" "$d:dispatch_twobuild_previous_test" "$d:dispatch_twobuild_same_test")
timed tests test "${flags[@]}" --test_env=LEGION_BASE_REQUIRED= "${tests[@]}"
grep -E '^//|FAIL|PASS' "$out/tests.log" | cut -c1-300 | head -40
