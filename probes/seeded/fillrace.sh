# Does the references-published row fail on main when the keyword fill has not begun, and does the repair wait for it?
# HEAD^ is the repair on main; its parent is main. The servers' bytes are in explain.sh.
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --run_validations=false --local_resources=cpu=4 --local_resources=memory=7992)
d=packages/envoy/cmd/dispatch
file=$d/twobuild_references_published_test.go
name=TestThePreviousBuildReadsAStoreHoldingReferencesPublished
fix=$(git -C "$root" rev-parse HEAD^)
main=$(git -C "$root" rev-parse "$fix^")
say "FILL main $main, repair $fix changes: $(git -C "$root" diff --stat "$main" "$fix" | tail -1)"

probe_target() { # <name> <PROBE_FILL>
  cat << BUILD

dispatch_build_test(
    name = "$1",
    size = "medium",
    builds = {"DISPATCH_PREVIOUS_BUILD": ":dispatch_current_build"},
    data = _CURRENT_DATA,
    deadline = 120,
    declare = _CURRENT_DECLARE,
    env = dict(_CURRENT_ENV, DISPATCH_TEST_LAZY_TEMPLATES = "1", PROBE_FILL = "$2"),
    inner = ":dispatch_twobuild_inner",
    services = ["postgres"],
    tags = ["cpu:2", "resources:memory:3700", "x86_64"],
    test = "$name",
    tools = ["bun"],
)
BUILD
}
{
  probe_target probe_as_it_is_test ""
  probe_target probe_empty_test empty
  probe_target probe_held_test held
  probe_target probe_off_test off
} >> "$root/$d/BUILD.bazel"

hook() { # <version>: that version's test with the probe's hook in it
  git -C "$root" show "$2:$file" > "$root/$file" || return 1
  bash "$here/hook.sh" "$root/$file"
}
for version in fix main; do
  hook "$version" "${!version}" || fail "no hook in $version"
  bz 7200 build "${flags[@]}" "//$d:probe_as_it_is_test" "//$d:probe_empty_test" "//$d:probe_held_test" "//$d:probe_off_test" > "$out/build-$version.log" 2>&1 || fail "$version does not build: $(tail -12 "$out/build-$version.log")"
  say "FILL built $version's test"
  for round in 1 2 3; do
    for mode in as_it_is empty held off; do
      log=$out/$version-$mode-$round.log code=0
      bz 1200 test "${flags[@]}" --nocache_test_results --test_output=all "//$d:probe_${mode}_test" > "$log" 2>&1 || code=$?
      say "FILL $version $mode $round: exit $code; $(grep -E "^ *--- (PASS|FAIL): $name" "$log" | tail -1 | tr -s ' ')"
      grep -E 'PROBE |no rows in result|gave up|reached the next known|published_test.go:[0-9]+: ' "$log" | grep -v 'seeded\|template\|cloned' | cut -c1-330 | sort -u | while IFS= read -r line; do say "    ${line#"${line%%[![:space:]]*}"}"; done
    done
  done
done
