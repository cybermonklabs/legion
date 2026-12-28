# Does TestLinkedLeanFaultsStayWithinTheirInputs still catch what it caught, and what does it cost beside other tests? HEAD^ (the change) against its merge base.
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --test_size_filters= --local_resources=cpu=4 --local_resources=memory=7992)
own=//tools/models/internal/runner:runner_buildgo_test
beside=(//packages/daemon/internal/daemon:daemon_plugin_pack_test //packages/daemon/internal/daemon:daemon_step_models_chain_test //packages/envoy/internal/dispatch/pmdoc:pmdoc_counted_test //packages/pi-legion:bun_test)
head=$(git -C "$root" rev-parse HEAD^)
parent=$(git -C "$root" merge-base "$head" "$(< "$here/base.txt")")
[[ $head != "$parent" ]] || fail "UNKNOWN: the change is not in this tree"
declare -A trees=([main]=$work/parent [change]=$work/change)
git -C "$root" worktree add --quiet --detach "${trees[main]}" "$parent" || fail "no tree of the parent"
git -C "$root" worktree add --quiet --detach "${trees[change]}" "$head" || fail "no tree of the change"
say "RUNNER main $parent, change $head"
declare -A logs=()
for side in main change; do
  root=${trees[$side]} bz 7200 build "${flags[@]}" "$own" "${beside[@]}" > "$out/build-$side.log" 2>&1 || fail "$side does not build: $(tail -5 "$out/build-$side.log")"
  logs[$side]=$(root=${trees[$side]} bz 300 info --config=ci bazel-testlogs 2> /dev/null)
  [[ -n ${logs[$side]} ]] || fail "UNKNOWN: Bazel names no test logs directory for $side"
done
stall() { awk '/^full/ {split($5, total, "="); print total[2]}' "/sys/fs/cgroup/$1.pressure" 2> /dev/null; }
cases() { # <side>: the seconds of the case and of the whole test, from test.xml
  python3 - "${logs[$1]}/tools/models/internal/runner/runner_buildgo_test/test.xml" << 'PYTHON'
import sys, xml.etree.ElementTree as tree
found = {case.get("name"): case for case in tree.parse(sys.argv[1]).iter("testcase")}
if not found:
    print("UNKNOWN: test.xml names no case")
for name in sorted(found):
    if "/" not in name:
        print("%7.1f s %s%s" % (float(found[name].get("time") or 0), name, " FAILED" if found[name].find("failure") is not None else ""))
PYTHON
}
round() { # <name> <side> <target>...
  local name=$1 side=$2 code=0 start io memory
  shift 2
  start=$(date +%s) io=$(stall io) memory=$(stall memory)
  root=${trees[$side]} bz 3600 test "${flags[@]}" --keep_going --nocache_test_results --test_output=errors "$@" > "$out/$name-$side.log" 2>&1 || code=$?
  if [[ -n $io && -n $memory ]]; then
    say "ROUND $name $side: exit $code in $(($(date +%s) - start)) s; the pod stood still $(( ($(stall io) - io) / 10000 / ($(date +%s) - start) )) % for its disk, $(( ($(stall memory) - memory) / 10000 / ($(date +%s) - start) )) % for memory; load $(cut -d' ' -f1-3 /proc/loadavg)"
  else
    say "ROUND $name $side: exit $code in $(($(date +%s) - start)) s; UNKNOWN: no io.pressure to read; load $(cut -d' ' -f1-3 /proc/loadavg)"
  fi
  grep -E '^//' "$out/$name-$side.log" | grep -E 'PASSED|FAILED|TIMEOUT|FLAKY|NO STATUS' | grep -v 'test\.log' | tr -s ' ' | sort -u | while IFS= read -r line; do say "    $line"; done
  cases "$side" | while IFS= read -r line; do say "    case $line"; done
}
plant() { # <name> <file> <text> <replacement>
  local name=$1 file=$2 side
  for side in main change; do
    python3 - "${trees[$side]}/$file" "$3" "$4" << 'PYTHON' || fail "$name is not planted in $side"
import sys
path, old, new = sys.argv[1:]
text = open(path).read()
assert text.count(old) == 1, text.count(old)
open(path, "w").write(text.replace(old, new))
PYTHON
    local code=0
    root=${trees[$side]} bz 3600 test "${flags[@]}" --nocache_test_results --test_output=errors "$own" > "$out/plant-$name-$side.log" 2>&1 || code=$?
    say "PLANT $name $side: exit $code; $(grep -oE -- '--- FAIL: [^ ]+' "$out/plant-$name-$side.log" | sort -u | cut -c11- | tr '\n' ' ')"
    git -C "${trees[$side]}" checkout -q -- "$file"
  done
}
for turn in 1 2 3; do
  round "alone-$turn" main "$own"
  round "alone-$turn" change "$own"
done
tree=tools/models/internal/runner/tree.go
plant nothing "$tree" 'func (s *session) inputs(' 'func (s *session) inputs('
plant inputs_not_hashed "$tree" $'for _, input := range s.inputs(m, "lean-source") {\n\t\tname, err' $'for _, input := range []string(nil) {\n\t\tname, err'
plant no_new_define "$tree" 'cmp.Or(env["CGO_CFLAGS"], "-O2 -g"), hash.Sum(nil))' 'cmp.Or(env["CGO_CFLAGS"], "-O2 -g"), []byte{0})'
go=tools/models/internal/runner/go.go
plant fault_without_define "$go" $'\tvar outputs []checker.Output\n\tcapture := func(args []string' $'\tif row.Fault != "" && m.Lean.Cgo { env["CGO_CFLAGS"] = "-O2 -g" }\n\tvar outputs []checker.Output\n\tcapture := func(args []string'
plant define_from_the_faults_name "$go" $'\tvar outputs []checker.Output\n\tcapture := func(args []string' $'\tif row.Fault != "" && m.Lean.Cgo { env["CGO_CFLAGS"] = "-O2 -g -DLEGION_LEAN_MODEL_BUILD=H" + row.Fault }\n\tvar outputs []checker.Output\n\tcapture := func(args []string'
# A define that changes with each build, as it should, and is wrong for the C code: it renames a symbol that the preamble declares.
plant define_breaks_the_c "$tree" '-DLEGION_LEAN_MODEL_BUILD=H%x' '-Dlegion_direct_answer=H%x'
plant deep_inputs_at_ci "$tree" 'if input.Use == use && manifest.InputAt(input.Depth, s.options.Depth) {' 'if input.Use == use {'
plant cgo_not_required "$tree" 'if strings.TrimSpace(out.Text) != "1" {' 'if false && strings.TrimSpace(out.Text) != "1" {'
plant inactive_source_accepted tools/models/internal/runner/fault.go 'patched && !slices.Contains(active, path) {' 'patched && !slices.Contains(active, path) && false {'
plant link_targets_not_rebuilt tools/models/internal/manifest/models.go $'inputs = append(inputs, m.LinkTargets(inputs)...)\n\tfor p := range paths {' $'for p := range paths {'
for turn in 1 2 3; do
  round "beside-$turn" main "$own" "${beside[@]}"
  round "beside-$turn" change "$own" "${beside[@]}"
done
