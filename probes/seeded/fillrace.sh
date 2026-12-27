# Does the references-published row fail on main when the keyword fill has not begun, and does the repair wait for it?
# HEAD^ is the repair on main; its parent is main. /work/second is main with #14654 merged.
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --run_validations=false --local_resources=cpu=4 --local_resources=memory=7992)
d=packages/envoy/cmd/dispatch
file=$d/twobuild_references_published_test.go
name=TestThePreviousBuildReadsAStoreHoldingReferencesPublished
fix=$(git -C "$root" rev-parse HEAD^)
main=$(git -C "$root" rev-parse "$fix^")
say "FILL main $main, repair $fix changes: $(git -C "$root" diff --stat "$main" "$fix" | tail -1)"

second=/work/second
[[ -d $second ]] || fail "no second tree"
for which in main merged; do
  tree=$root
  [[ $which == merged ]] && tree=$second
  root=$tree bz 5400 build --config=ci --remote_download_outputs=toplevel --noshow_progress "//$d:dispatch_test_current" "//$d:dispatch_twobuild_plain" > "$out/server-$which.log" 2>&1 || fail "no server of $which: $(tail -5 "$out/server-$which.log")"
  for target in dispatch_test_current dispatch_twobuild_plain; do
    path=$(root=$tree bz 300 cquery --config=ci --output=files "//$d:$target" 2> /dev/null | tail -1)
    say "FILL server $which $(git -C "$tree" rev-parse --short=11 HEAD) $target $(sha256sum "$tree/$path" | cut -d' ' -f1) $(stat -Lc %s "$tree/$path") bytes"
  done
  root=$tree bz 120 shutdown > /dev/null 2>&1
done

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
  python3 - "$root/$file" "$here/fillrace.go.txt" << 'PYTHON'
import sys
path, hook = sys.argv[1:]
text = open(path).read()
def sub(old, new):
    global text
    assert text.count(old) == 1, (text.count(old), old)
    text = text.replace(old, new)
sub('import (\n', 'import (\n\t"context"\n\t"time"\n')
sub('builds.startPrevious(t, nil)', 'builds.startPrevious(t, probeFill(t, builds))')
sub('\ttestwait.Until(t, "the previous keyword fill', '\tprobeRelease()\n\ttestwait.Until(t, "the previous keyword fill')
open(path, 'w').write(text + open(hook).read())
PYTHON
}
for version in main fix; do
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
