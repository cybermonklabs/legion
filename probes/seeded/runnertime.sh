# What does TestLinkedLeanFaultsStayWithinTheirInputs of runner_buildgo_test spend its time on? On main, with the models runner's commands logged.
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --test_size_filters= --local_resources=cpu=4 --local_resources=memory=7992)
own=//tools/models/internal/runner:runner_buildgo_test
beside=(//packages/daemon/internal/daemon:daemon_plugin_pack_test //packages/daemon/internal/daemon:daemon_step_models_chain_test //packages/envoy/internal/dispatch/pmdoc:pmdoc_counted_test //packages/pi-legion:bun_test)
parent=$(git -C "$root" merge-base "$(git -C "$root" rev-parse HEAD^)" "$(< "$here/base.txt")")
tree=$work/parent
git -C "$root" worktree add --quiet --detach "$tree" "$parent" || fail "no tree of the parent"
python3 - "$tree/tools/models/internal/checker/capture.go" << 'PYTHON' || fail "the commands are not logged"
import sys
path = sys.argv[1]
text = open(path).read()
def sub(old, new):
    global text
    assert text.count(old) == 1, (text.count(old), old)
    text = text.replace(old, new)
sub('''	timeout := command.Timeout
	if timeout == 0 {
		timeout = Timeout
	}
	end := command.Deadline
''', '''	probe := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	number := probeCount.Add(1)
	if probe != "" && len(command.Args) > 1 && command.Args[0] == "go" && command.Args[1] == "test" {
		command.Args = append([]string{"go", "test", fmt.Sprintf("-debug-actiongraph=%s/actions-%03d.json", probe, number)}, command.Args[2:]...)
	}
	timeout := command.Timeout
	if timeout == 0 {
		timeout = Timeout
	}
	end := command.Deadline
''')
sub('''	select {
	case stop := <-problem:
		out.Problem, out.Timeout = stop.problem, stop.timeout
''', '''	if probe != "" && out.CPU != nil {
		if log, err := os.OpenFile(probe+"/commands.txt", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			fmt.Fprintf(log, "%03d %s wall %.2f cpu %.2f exit %d %s flags=%s\\n", number, started.Format("15:04:05.00"), elapsed.Seconds(), out.CPU.Seconds(), out.Code, strings.Join(command.Args, " "), command.Env["CGO_CFLAGS"])
			log.Close()
		}
	}
	select {
	case stop := <-problem:
		out.Problem, out.Timeout = stop.problem, stop.timeout
''')
sub('func Capture(ctx', 'var probeCount atomic.Int64\n\nfunc Capture(ctx')
if '"sync/atomic"' not in text:
    sub('import (\n', 'import (\n\t"sync/atomic"\n')
if '"fmt"' not in text:
    sub('import (\n', 'import (\n\t"fmt"\n')
open(path, "w").write(text)
PYTHON
say "RUNNER main $parent"
root=$tree bz 7200 build "${flags[@]}" "$own" "${beside[@]}" > "$out/build.log" 2>&1 || fail "it does not build: $(tail -5 "$out/build.log")"
testlogs=$(root=$tree bz 300 info --config=ci bazel-testlogs 2> /dev/null)
[[ -n $testlogs ]] || fail "UNKNOWN: Bazel names no test logs directory"
round() { # <name> <target>...
  local name=$1 code=0 dir=$testlogs/tools/models/internal/runner/runner_buildgo_test
  shift
  root=$tree bz 3600 test "${flags[@]}" --keep_going --nocache_test_results --test_output=errors --nozip_undeclared_test_outputs "$@" > "$out/$name.log" 2>&1 || code=$?
  say "RUNNER $name: exit $code; load $(cut -d' ' -f1-3 /proc/loadavg)"
  cp "$dir/test.log" "$out/$name-test.log"
  grep -E '^ *--- (PASS|FAIL): ' "$dir/test.log" | while IFS= read -r line; do say "    $line"; done
  if [[ ! -s $dir/test.outputs/commands.txt ]]; then
    say "    UNKNOWN: no command was logged; $(ls "$dir" "$dir/test.outputs" 2>&1 | tr '\n' ' ')"
    return
  fi
  cp -r "$dir/test.outputs" "$out/$name-commands"
  python3 - "$dir/test.outputs" > "$out/$name-actions.txt" << 'PYTHON'
import collections, datetime, glob, json, os, sys
root = sys.argv[1]
def at(text):
    head, tail = text.split(".") if "." in text else (text[:19], "0Z")
    digits = "".join(c for c in tail if c.isdigit() and True)[:9]
    return datetime.datetime.fromisoformat(head[:19]).timestamp() + float("0." + (tail.rstrip("Z").split("+")[0].split("-")[0] or "0"))
for line in open(os.path.join(root, "commands.txt")):
    line = line.rstrip()
    print(line[:230])
    path = os.path.join(root, "actions-%s.json" % line[:3])
    if not os.path.exists(path):
        continue
    ran = []
    for action in json.load(open(path)):
        if action.get("Cmd"):
            ran.append((at(action["TimeDone"]) - at(action["TimeStart"]), action["Mode"], action.get("Package", ""), len(action["Cmd"]), action.get("CmdReal", 0) / 1e9, (action.get("CmdUser", 0) + action.get("CmdSys", 0)) / 1e9))
    for wall, mode, package, count, real, cpu in sorted(ran, reverse=True)[:5]:
        print("      %6.2f s %-8s %-22s %3d commands, %6.2f s of them, cpu %6.2f" % (wall, mode, package, count, real, cpu))
PYTHON
  while IFS= read -r line; do say "    $line"; done < "$out/$name-actions.txt"
}
round alone-1 "$own"
round alone-2 "$own"
round beside-1 "$own" "${beside[@]}"
