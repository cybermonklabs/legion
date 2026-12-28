# Two questions about #14654, on one machine. HEAD^ is the test repair, its parent is main; /work/second is that main with #14654 merged.
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --run_validations=false --test_size_filters= --local_resources=cpu=4 --local_resources=memory=7992)
d=packages/envoy/cmd/dispatch
file=$d/twobuild_references_published_test.go
name=TestThePreviousBuildReadsAStoreHoldingReferencesPublished
main=$(git -C "$root" rev-parse HEAD^^) || fail "no main"
[[ -d /work/second ]] || fail "no second tree"
git -C "$root" worktree add --quiet --detach "$work/main" "$main" || fail "no tree of main"
declare -A tree=([main]=$work/main [merged]=/work/second)
say "EXPLAIN main $main; merged $(git -C /work/second log -1 --format='%H %s')"
say "EXPLAIN what #14654 changes there: $(git -C "$root" diff --no-index --shortstat "$work/main/packages" /work/second/packages | tail -1)"

# 1. The servers' bytes. .bazelrc has --symlink_prefix=/, so a tree has no bazel-out: read the execution root's.
wanted=(dispatch_current_build/envoy-dispatch dispatch_test_current_/dispatch dispatch_twobuild_plain_/dispatch checkout_builds/envoy-dispatch-newer checkout_builds/envoy-dispatch-observations checkout_builds/envoy-dispatch-runtime-inactive)
for which in main merged; do
  root=${tree[$which]} bz 7200 build "${flags[@]}" "//$d:dispatch_current_build" "//$d:dispatch_test_current" "//$d:dispatch_twobuild_plain" "//$d:checkout_builds" "//$d:dispatch_checkout_builds_test" \
    > "$out/build-$which.log" 2>&1 || fail "$which does not build: $(tail -8 "$out/build-$which.log")"
  execroot=$(root=${tree[$which]} bz 300 info execution_root 2> /dev/null)
  [[ -d $execroot/bazel-out ]] || fail "UNKNOWN: no execution root of $which: '$execroot'"
  (cd "$execroot" && find -L bazel-out/*/bin/"$d" -maxdepth 2 -type f \
    \( -path '*/dispatch_current_build/envoy-dispatch' -o -path '*/dispatch_test_current_/*' -o -path '*/dispatch_twobuild_plain_/*' -o -path '*/checkout_builds/envoy-dispatch-*' \) -size +1M -print0 |
    sort -z | xargs -0 -r sha256sum) | sed -E "s# bazel-out/([^/]*)/bin/$d/# #" > "$out/bytes-$which.txt"
  for want in "${wanted[@]}"; do
    grep -q " $want\$" "$out/bytes-$which.txt" || say "UNKNOWN $which $want: not among the files read, $(awk '{print $2}' "$out/bytes-$which.txt" | tr '\n' ' ' | cut -c1-600)"
  done
  while read -r sum path; do say "BYTES $which $path ${sum:0:16}"; done < "$out/bytes-$which.txt"
  (cd "$execroot" && find -L bazel-out/*/bin/"$d"/checkout_builds -maxdepth 1 -type f -printf '%f %s\n' | sort -u) | while IFS= read -r line; do say "SIZE $which checkout_builds $line"; done
done
for path in $(awk '{print $2}' "$out/bytes-main.txt" "$out/bytes-merged.txt" | sort -u); do
  a=$(awk -v p="$path" '$2 == p {print $1}' "$out/bytes-main.txt" | sort -u) b=$(awk -v p="$path" '$2 == p {print $1}' "$out/bytes-merged.txt" | sort -u)
  if [[ -z $a || -z $b ]]; then say "COMPARED $path: only in $([[ -n $a ]] && echo main || echo merged)"
  elif [[ $a == "$b" ]]; then say "COMPARED $path: SAME"
  else say "COMPARED $path: DIFFERENT"; fi
done

# 2. dispatch_checkout_builds_test in turn, alone and beside eight busy loops.
cpu() { awk '/^usage_usec/ {print int($2 / 1000)}' /sys/fs/cgroup/cpu.stat; }
pair() { # <label> <tree>
  local log=$out/pair-$1-$2.log code=0 before
  before=$(cpu)
  root=${tree[$2]} bz 900 test "${flags[@]}" --nocache_test_results --test_output=all "//$d:dispatch_checkout_builds_test" > "$log" 2>&1 || code=$?
  say "PAIR $1 $2: exit $code, $(grep -E "^//$d:dispatch_checkout_builds_test" "$log" | tail -1 | tr -s ' ' | cut -d' ' -f2-); $((($(cpu) - before) / 1000)) CPU s; $(grep -E '^ *--- (PASS|FAIL): Test(AnOlder|LegionObs)[A-Za-z]* ' "$log" | tr -s ' ' | tr '\n' ' ')"
}
pair warm main
pair warm merged
for round in 1 2 3 4; do
  if ((round % 2)); then order=(main merged); else order=(merged main); fi
  for which in "${order[@]}"; do pair "alone-$round" "$which"; done
done
burners=()
for _ in 1 2 3 4 5 6 7 8; do (while :; do :; done) & burners+=($!); done
for round in 1 2 3 4; do
  if ((round % 2)); then order=(main merged); else order=(merged main); fi
  for which in "${order[@]}"; do pair "loaded-$round" "$which"; done
done
kill "${burners[@]}"
wait "${burners[@]}" 2> /dev/null
for which in main merged; do root=${tree[$which]} bz 120 shutdown > /dev/null 2>&1; done

# 3. On main, without #14654: does a server stopped at /healthz leave a hold on the fill, and how late is the next server's first row then?
# 4. The case as it is, 24 fresh runs beside eight busy loops.
probe_target() { # <name> <size> <deadline> <PROBE_FILL>
  cat << BUILD

dispatch_build_test(
    name = "$1",
    size = "$2",
    builds = {"DISPATCH_PREVIOUS_BUILD": ":dispatch_current_build"},
    data = _CURRENT_DATA,
    deadline = $3,
    declare = _CURRENT_DECLARE,
    env = dict(_CURRENT_ENV, DISPATCH_TEST_LAZY_TEMPLATES = "1", PROBE_FILL = "$4"),
    inner = ":dispatch_twobuild_inner",
    services = ["postgres"],
    tags = ["cpu:2", "resources:memory:3700", "x86_64"],
    test = "$name",
    tools = ["bun"],
)
BUILD
}
{
  probe_target probe_stops_test large 700 stops
  probe_target probe_as_it_is_test medium 120 ""
} >> "$root/$d/BUILD.bazel"
git -C "$root" show "$main:$file" > "$root/$file" || fail "no test of main"
bash "$here/hook.sh" "$root/$file" || fail "no hook"
bz 7200 build "${flags[@]}" "//$d:probe_stops_test" "//$d:probe_as_it_is_test" > "$out/build-stops.log" 2>&1 || fail "the stops do not build: $(tail -12 "$out/build-stops.log")"
load() { burners=(); for _ in 1 2 3 4 5 6 7 8; do (while :; do :; done) & burners+=($!); done; }
unload() { kill "${burners[@]}"; wait "${burners[@]}" 2> /dev/null; }
for loops in none eight; do
  [[ $loops == none ]] || load
  code=0
  bz 1500 test "${flags[@]}" --nocache_test_results --test_output=all "//$d:probe_stops_test" > "$out/stops-$loops.log" 2>&1 || code=$?
  [[ $loops == none ]] || unload
  grep -q 'PROBE stops: [0-9]* boots' "$out/stops-$loops.log" || say "STOPS load $loops: UNKNOWN, no count: $(grep -E 'FAIL|_test\.go:[0-9]+:' "$out/stops-$loops.log" | tail -3 | cut -c1-300 | tr '\n' ' ')"
  say "STOPS load $loops: exit $code (a case over 60 s ends the target red)"
  grep -oE 'PROBE stops: .*' "$out/stops-$loops.log" | while IFS= read -r line; do say "    $line"; done
done
load
code=0
bz 5400 test "${flags[@]}" --keep_going --runs_per_test=24 --nocache_test_results --test_output=errors "//$d:probe_as_it_is_test" > "$out/as-it-is.log" 2>&1 || code=$?
unload
logs=("$(bz 300 info "${flags[@]:0:1}" bazel-testlogs 2> /dev/null)/$d/probe_as_it_is_test"/run_*_of_24/test.log)
[[ -f ${logs[0]} ]] || fail "UNKNOWN: no test log at ${logs[0]}"
say "NATURAL main, 24 runs beside eight loops: exit $code, ${#logs[@]} logs"
for log in "${logs[@]}"; do
  clone=$(grep -oE 'the clone: [0-9]+ cursor' "$log" | sed -n '1s/[^0-9]//gp')
  if grep -q 'reached the next known' "$log"; then how=passes; elif grep -q 'no rows in result set' "$log"; then how='fails "no rows in result set"'; else how="fails otherwise: $(grep -E '_test\.go:[0-9]+: ' "$log" | grep -v 'PROBE\|template\|seeded\|cloned' | tail -1 | cut -c1-200)"; fi
  echo "the clone had ${clone:-UNKNOWN} row, the case $how"
done | sort | uniq -c | while IFS= read -r line; do say "    $line"; done
