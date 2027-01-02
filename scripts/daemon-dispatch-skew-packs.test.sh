#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")"/.. && pwd)
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/skew-packs.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.invalid
export GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.invalid

git init -q --template= --object-format=sha1 "$work/src"
printf 'old\n' >"$work/src/file"
git -C "$work/src" add file
git -C "$work/src" commit -qm parent
parent=$(git -C "$work/src" rev-parse HEAD)
printf 'new\n' >"$work/src/file"
git -C "$work/src" add file
git -C "$work/src" commit -qm tip
commit=$(git -C "$work/src" rev-parse HEAD)
tree=$(git -C "$work/src" rev-parse 'HEAD^{tree}')
blob=$(git -C "$work/src" rev-parse HEAD:file)
printf 'extra\n' >"$work/src/second"
git -C "$work/src" add second
git -C "$work/src" commit -qm second
second=$(git -C "$work/src" rev-parse HEAD)
second_tree=$(git -C "$work/src" rev-parse 'HEAD^{tree}')
extra=$(git -C "$work/src" rev-parse HEAD:second)

make_pack=$root/scripts/e2e/make-daemon-dispatch-skew-pack.sh
import_pack=$root/scripts/e2e/import-daemon-dispatch-skew-pack.sh
bash "$make_pack" "$work/src" "$commit" "$work/good.pack"
printf '%s\n' "$commit" "$tree" | git -C "$work/src" pack-objects --stdout >"$work/missing-blob.pack"
printf '%s\n' "$commit" "$tree" "$blob" "$parent" | git -C "$work/src" pack-objects --stdout >"$work/extra-history.pack"
printf '%s\n' "$second" "$second_tree" "$extra" | git -C "$work/src" pack-objects --stdout >"$work/second-missing-blob.pack"

reject() {
  local reason=$1 output
  shift
  output=$(bash "$import_pack" "$@" 2>&1) && { echo "accepted a pack that should fail: $reason" >&2; exit 1; }
  if [[ $output != *"$reason"* ]]; then printf 'expected %s, got\n%s\n' "$reason" "$output" >&2; exit 1; fi
  printf '%s\n' "$output"
}
state() { cat "$1/.git/shallow" 2>/dev/null; ls "$1/.git/objects/pack"; }

git init -q --template= --object-format=sha1 "$work/target"
git init -q --template= --object-format=sha1 "$work/decoy"
reject "missing commit $parent" "$work/target" "$work/good.pack" "$parent" "$tree"
reject "wrong root tree for $commit" "$work/target" "$work/good.pack" "$commit" "$blob"
reject "missing object ?$blob" "$work/target" "$work/missing-blob.pack" "$commit" "$tree"
GIT_ALTERNATE_OBJECT_DIRECTORIES=$work/src/.git/objects reject "missing object ?$blob" "$work/target" "$work/missing-blob.pack" "$commit" "$tree"
reject 'pack includes objects outside the pinned shallow tree' "$work/target" "$work/extra-history.pack" "$commit" "$tree"
GIT_DIR=$work/decoy/.git GIT_OBJECT_DIRECTORY=$work/decoy/.git/objects bash "$import_pack" "$work/target" "$work/good.pack" "$commit" "$tree"
[[ $(git -C "$work/target" rev-parse --is-shallow-repository) = true ]]
[[ $(git -C "$work/target" show "$commit:file") = new ]]
if git -C "$work/target" cat-file -e "$parent" 2>/dev/null; then
  echo 'the pack unexpectedly contains parent history' >&2
  exit 1
fi
if git -C "$work/decoy" cat-file -e "$commit" 2>/dev/null; then
  echo 'an inherited GIT_DIR sent the import to another repository' >&2
  exit 1
fi
before=$(state "$work/target")
reject "missing object ?$blob" "$work/target" "$work/second-missing-blob.pack" "$second" "$second_tree"
[[ $(state "$work/target") == "$before" ]] || { echo 'a rejected second pack changed the scratch repository' >&2; exit 1; }

mkdir "$work/out-dir"
if bash "$make_pack" "$work/src" "$commit" "$work/out-dir" 2>"$work/out-dir.err"; then
  echo 'pack creation accepted an existing directory as its output' >&2
  exit 1
fi
[[ -z $(ls -A "$work/out-dir") ]] || { echo 'pack creation wrote into the existing output directory' >&2; exit 1; }
[[ -z $(compgen -G "$work/out-dir.????????") ]] || { echo 'pack creation left its temporary file beside the output' >&2; exit 1; }
cat "$work/out-dir.err"

launcher=$root/scripts/e2e/daemon-dispatch-skew-live.sh
mkdir -p "$work/bin" "$work/runfiles"
printf '#!/bin/sh\nprintf "%%s\\n" "$*" >>"%s/docker.calls"\nexit 0\n' "$work" >"$work/bin/docker"
chmod +x "$work/bin/docker"
refuse_launch() {
  local want=$1 host=$2 cgroup=$3 arm=${4:-} status=0 output
  rm -rf -- "$work/outputs"
  output=$(PATH="$work/bin:$PATH" TEST_SRCDIR="$work/runfiles" TEST_UNDECLARED_OUTPUTS_DIR="$work/outputs" \
    TEST_TMPDIR="$work" LEGION_TEST_DOCKER_HOST="$host" LEGION_TEST_NET_CGROUP="$cgroup" SKEW_LIVE_ARM="$arm" bash "$launcher" 2>&1) || status=$?
  [[ $status == 1 ]] || { printf 'the launcher exited %s, want 1, for %s:\n%s\n' "$status" "$want" "$output" >&2; exit 1; }
  [[ $output == "daemon-dispatch-skew live: $want" ]] || { printf 'expected the launcher to print only %s, got\n%s\n' "$want" "$output" >&2; exit 1; }
  [[ ! -e $work/docker.calls ]] || { echo "the launcher called Docker before it refused: $want" >&2; exit 1; }
  [[ ! -e $work/outputs ]] || { echo "the launcher wrote evidence before it refused: $want" >&2; exit 1; }
  printf 'launcher refused: %s\n' "$output"
}
host=unix:///run/legion-test-docker/docker.sock cgroup=/init/legion-test-net/tests
isolated='requires the isolated test Docker: LEGION_TEST_DOCKER_HOST unix://<path>/legion-test-docker/docker.sock and LEGION_TEST_NET_CGROUP <prefix>/legion-test-net/tests'
refuse_launch "$isolated" unix:///var/run/docker.sock "$cgroup" pass
refuse_launch "$isolated" "$host" /init/other/tests pass
refuse_launch "$isolated" "$host" /init/legion-test-net/tests/more failure
refuse_launch "$isolated" '' ''
refuse_launch "SKEW_LIVE_ARM is '', not pass or failure" "$host" "$cgroup"
refuse_launch "SKEW_LIVE_ARM is 'both', not pass or failure" "$host" "$cgroup" both
mkdir -p "$work/version-fails"
cat >"$work/version-fails/docker" <<DOCKER
#!/bin/sh
printf '%s\n' "\$*" >>"$work/version.calls"
tries=0
while [ "\$tries" -lt 100 ]; do
  ! grep '^daemon-dispatch-skew live: step tools-ready ' "$work/launcher.log" >>"$work/version.seen" || break
  tries=\$((tries + 1))
  sleep 0.1
done
exit 1
DOCKER
printf '#!/usr/bin/env bash\nexec bash %q "$@"\n' "$launcher" >"$work/runfiles/with-tools.sh"
chmod +x "$work/version-fails/docker" "$work/runfiles/with-tools.sh"
step_form='^daemon-dispatch-skew live: step ([a-z-]+) ([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{3}Z)$'
reach_docker() {
  local cgroup=$1 want=$2 arm=$3 status=0 output steps times
  rm -rf -- "$work/outputs" "$work/version.calls" "$work/version.seen"
  PATH="$work/version-fails:$PATH" TEST_SRCDIR="$work/runfiles" TEST_UNDECLARED_OUTPUTS_DIR="$work/outputs" \
    TEST_TMPDIR="$work" LEGION_TEST_DOCKER_HOST="$host" LEGION_TEST_NET_CGROUP="$cgroup" SKEW_WITH_TOOLS=with-tools.sh \
    SKEW_LIVE_ARM="$arm" bash "$launcher" >"$work/launcher.log" 2>&1 || status=$?
  output=$(<"$work/launcher.log")
  printf '%s\n' "$output"
  [[ $status == 1 ]] || { echo "the launcher exited $status, want 1, with LEGION_TEST_NET_CGROUP $cgroup" >&2; exit 1; }
  grep -Fx 'daemon-dispatch-skew live: cannot read the Docker server version (docker version exited 1)' <<<"$output" ||
    { echo "the launcher did not reach docker version with LEGION_TEST_NET_CGROUP $cgroup" >&2; exit 1; }
  grep -Fx 'version --format {{.Server.Version}}' "$work/version.calls" || { echo 'the stand-in docker did not run docker version' >&2; exit 1; }
  [[ -s $work/version.seen ]] ||
    { echo 'the test log did not hold the step tools-ready while docker version ran, so a run that its deadline kills would leave a log without its steps' >&2; exit 1; }
  grep -E "^process cgroup .+; LEGION_TEST_NET_CGROUP $want; recorded, no verdict\$" "$work/outputs/cgroups-start.txt" ||
    { echo "cgroups-start.txt records no process cgroup beside LEGION_TEST_NET_CGROUP $want" >&2; cat "$work/outputs/cgroups-start.txt" >&2; exit 1; }
  ! grep -Fx "process cgroup $want; LEGION_TEST_NET_CGROUP $want; recorded, no verdict" "$work/outputs/cgroups-start.txt" ||
    { echo "the fixture's own cgroup is $want, so the case shows nothing about a process cgroup unlike it" >&2; exit 1; }
  [[ ! -e $work/outputs/memory-guard.txt ]] || { echo 'the launcher wrote memory-guard.txt' >&2; exit 1; }
  steps=$(sed -En "s/$step_form/\\1/p" "$work/outputs/timing.txt" | paste -sd ' ')
  [[ $steps == 'launcher-start tools-ready exit-steps-start census-done exit-steps-done' ]] ||
    { echo "timing.txt names the steps '$steps', want the launcher start, the tools, and the exit steps around the census" >&2; cat "$work/outputs/timing.txt" >&2; exit 1; }
  [[ $(grep -cvE "$step_form" "$work/outputs/timing.txt") == 0 ]] ||
    { echo 'timing.txt holds a line that is no step with its UTC time to the millisecond' >&2; cat "$work/outputs/timing.txt" >&2; exit 1; }
  [[ $(grep -E "$step_form" <<<"$output") == "$(<"$work/outputs/timing.txt")" ]] ||
    { echo 'the test log and timing.txt hold other step lines' >&2; exit 1; }
  times=$(sed -En "s/$step_form/\\2/p" "$work/outputs/timing.txt")
  sort -C <<<"$times" || { printf 'the step times are out of order:\n%s\n' "$times" >&2; exit 1; }
}
reach_docker /job/legion-test-net/tests /job/legion-test-net/tests pass
reach_docker //legion-test-net/tests /legion-test-net/tests failure

filter=$root/scripts/e2e/daemon-dispatch-skew-event.jq
event_name=TestTheNamedTest event_package=github.com/sjawhar/legion/daemon/internal/daemon
other_package=github.com/example/unrelated/internal/daemon
terminal() { printf '{"Time":"2026-12-31T00:00:09Z","Action":"%s","Package":"%s","Test":"%s","Elapsed":3.1}\n' "$1" "$2" "$3"; }
select_event() {
  local events=$1 want=$2 got status=0
  got=$(jq -Rrse --arg name "$event_name" --arg package "$event_package" -f "$filter" "$events" 2>"$work/jq.err") || status=$?
  if [[ $want == refuse ]]; then
    if ((status == 0)) || ! grep -Fq "$event_name: expected exactly one passing terminal event in $event_package" "$work/jq.err"; then
      echo "the event filter accepted $events (exit $status): $got" >&2
      exit 1
    fi
  elif [[ $status != 0 || $got != "$want" ]]; then
    echo "the event filter printed '$got' (exit $status) for $events, want '$want'" >&2
    exit 1
  fi
}
pass_line=$(terminal pass "$event_package" "$event_name")
{
  printf '{"Action":"start","Package":"%s"}\nnot json\n' "$event_package"
  printf '%s\n' "$pass_line"
  printf '{"Action":"pass","Package":"%s","Elapsed":4.0}\n' "$event_package"
} >"$work/events-pinned"
select_event "$work/events-pinned" "$pass_line"
terminal pass "$other_package" "$event_name" >"$work/events-other-package"
select_event "$work/events-other-package" refuse
{ printf '%s\n' "$pass_line"; terminal pass "$other_package" "$event_name"; } >"$work/events-two-packages"
select_event "$work/events-two-packages" refuse
printf '{"Time":"2026-12-31T00:00:09Z","Action":"pass","Test":"%s","Elapsed":3.1}\n' "$event_name" >"$work/events-no-package"
select_event "$work/events-no-package" refuse
terminal fail "$event_package" "$event_name" >"$work/events-failed"
select_event "$work/events-failed" refuse
terminal pass "$event_package" "$event_name/sub" >"$work/events-subtest"
select_event "$work/events-subtest" refuse

# The pass arm's go-failures.txt: each failed test's output block from the script log, and each
# failed build and failed package from go test's -json events.
failures=$root/scripts/e2e/daemon-dispatch-skew-go-failures.sh
dependency=github.com/sjawhar/legion/daemon/internal/leakguard
event() { printf '{"Time":"2026-12-31T00:00:09Z","Action":"%s","Package":"%s"%s}\n' "$1" "$event_package" "${2:-}"; }
output() { event output ",\"Output\":\"$1\\n\""; }
build_output() { printf '{"ImportPath":"%s","Action":"build-output","Output":"%s\\n"}\n' "$1" "$2"; }
record_has() {
  local name=$1 events=$2 status=$3 got
  shift 3
  got=$(bash "$failures" --status "$status" --package "$event_package" "$work/script-$name.log" "$events") ||
    { echo "the failure record exited $? for $name" >&2; exit 1; }
  for want in "$@"; do
    [[ $got == *"$want"* ]] || { printf 'the failure record of %s lacks %s:\n%s\n' "$name" "$want" "$got" >&2; exit 1; }
  done
  printf '%s\n' "$got"
}
record_empty() {
  local name=$1 events=$2 status=$3 got
  got=$(bash "$failures" --status "$status" --package "$event_package" "$work/script-$name.log" "$events") ||
    { echo "the failure record exited $? for $name" >&2; exit 1; }
  [[ -z $got ]] || { printf 'the failure record of %s is not empty:\n%s\n' "$name" "$got" >&2; exit 1; }
}
missing_mod='github.com/reearth/ygo@v1.49.5 (replaced by github.com/cybermonklabs/ygo@v1.55.1-legion.33): reading file:///proxy/github.com/cybermonklabs/ygo/@v/v1.55.1-legion.33.mod: no such file or directory'
tab=$'\t'
# Run 3's shape: go could not load the package, so no test ran, and the script log holds no failed test,
# only go's package output, which the skew script copies there as text.
printf '# %s\ninternal/leakguard/credentials.go:14:2: %s\nFAIL\t%s [setup failed]\nSUMMARY UNKNOWN: no test reported a result\ngo test exited 1\nSKEW FAIL\n' \
  "$event_package" "$missing_mod" "$event_package" >"$work/script-setup.log"
{
  build_output "$dependency" "# $event_package"
  build_output "$dependency" "internal/leakguard/credentials.go:14:2: $missing_mod"
  printf '{"ImportPath":"%s","Action":"build-fail"}\n' "$dependency"
  event start
  output "FAIL\\t$event_package [setup failed]"
  event fail ",\"Elapsed\":0,\"FailedBuild\":\"$dependency\""
} >"$work/events-setup"
# With no events file, go's package summary line in the script log stands in for the events.
record_has setup "$work/no-events" 1 "FAIL${tab}$event_package [setup failed]"
setup=$(record_has setup "$work/events-setup" 1 "FAIL${tab}$event_package [setup failed]" "$missing_mod" \
  "=== package $event_package failed, at the build of $dependency" "=== build of $dependency failed")
printf '%s\n' "$setup"
[[ ${setup%%$'\n'*} == "FAILED package $event_package, at the build of $dependency" ]] ||
  { echo 'the failure record of a setup failure does not start with its one-line summary' >&2; exit 1; }
# The log's copy of go's FAIL line does not list the package a second time.
[[ $(grep -cFx "FAIL${tab}$event_package [setup failed]" <<<"$setup") == 1 ]] ||
  { echo 'the failure record of a setup failure lists its FAIL line twice' >&2; exit 1; }
cp "$work/script-setup.log" "$work/script-build.log"
{
  build_output "$event_package [$event_package.test]" "# $event_package [$event_package.test]"
  build_output "$event_package [$event_package.test]" 'internal/daemon/skew_test.go:3:1: undefined: gone'
  printf '{"ImportPath":"%s [%s.test]","Action":"build-fail"}\n' "$event_package" "$event_package"
  event start
  output "FAIL\\t$event_package [build failed]"
  event fail ",\"Elapsed\":0,\"FailedBuild\":\"$event_package [$event_package.test]\""
} >"$work/events-build"
record_has build "$work/events-build" 1 "FAIL${tab}$event_package [build failed]" 'skew_test.go:3:1: undefined: gone'
cp "$work/script-setup.log" "$work/script-bare.log"
{
  event start
  event run ",\"Test\":\"$event_name\""
  event output ",\"Test\":\"$event_name\",\"Output\":\"--- PASS: $event_name (3.10s)\\n\""
  terminal pass "$event_package" "$event_name"
  output 'panic: a goroutine outlived its test'
  output "FAIL\\t$event_package\\t0.01s"
  event fail ',"Elapsed":0.01'
} >"$work/events-bare"
bare=$(record_has bare "$work/events-bare" 1 "=== package $event_package failed" 'panic: a goroutine outlived its test' \
  "FAIL${tab}$event_package${tab}0.01s")
printf '%s\n' "$bare"
[[ $bare != *'--- PASS'* ]] || { echo 'the failure record of a bare package failure holds a passing test' >&2; exit 1; }
printf 'SUMMARY PASS: every selected test passed\ngo test exited 0\nSKEW PASS\n' >"$work/script-pass.log"
{
  event start
  terminal pass "$event_package" "$event_name"
  output 'ok'
  event pass ',"Elapsed":4.0'
} >"$work/events-pass"
record_empty pass "$work/events-pass" 0
# A package that printed lines that start with FAIL and a tab, and then passed, did not fail, also when
# the script log holds its copy of those lines.
printf 'FAIL\tcheckpoint\nFAIL\t%s\t0.01s\nSUMMARY PASS: every selected test passed\ngo test exited 0\nSKEW PASS\n' \
  "$event_package" >"$work/script-pass-lines.log"
{
  event start
  output "FAIL\\tcheckpoint"
  output "FAIL\\t$event_package\\t0.01s"
  event pass ',"Elapsed":4.0'
} >"$work/events-pass-lines"
record_empty pass-lines "$work/events-pass-lines" 0
# A stream that stopped before go's terminal event still keeps the package's FAIL line.
cp "$work/script-setup.log" "$work/script-cut.log"
head -n 5 "$work/events-setup" >"$work/events-cut"
record_has cut "$work/events-cut" 1 "=== package $event_package failed" "FAIL${tab}$event_package [setup failed]"
printf '=== output of failed %s\n    skew_test.go:9: wrong version\n=== end of %s\nRESULT %s FAIL\n' \
  "$event_name" "$event_name" "$event_name" >"$work/script-test.log"
{
  event start
  terminal fail "$event_package" "$event_name"
  output FAIL
  event fail ',"Elapsed":4.0'
} >"$work/events-test"
record_has test "$work/events-test" 1 "=== output of failed $event_name" 'skew_test.go:9: wrong version' "RESULT $event_name FAIL" \
  "=== package $event_package failed"
# Each block keeps the first and the last 30 lines of its body, and the one-line summaries come first.
{
  printf '=== output of failed %s\n' "$event_name"
  for ((line = 1; line <= 100; line++)); do printf '    long test line %s.\n' "$line"; done
  printf '=== end of %s\nRESULT %s FAIL\n' "$event_name" "$event_name"
} >"$work/script-long.log"
{
  for ((line = 1; line <= 100; line++)); do build_output "$dependency" "long build line $line."; done
  printf '{"ImportPath":"%s","Action":"build-fail"}\n' "$dependency"
  event start
  terminal fail "$event_package" "$event_name"
  output "FAIL\\t$event_package\\t4.0s"
  event fail ',"Elapsed":4.0'
} >"$work/events-long"
long=$(record_has long "$work/events-long" 1 "RESULT $event_name FAIL" "FAILED package $event_package" \
  "FAILED build of $dependency" "=== build of $dependency failed" 'long build line 1.' 'long build line 30.' \
  'long build line 71.' 'long build line 100.' "=== end of build of $dependency" "=== output of failed $event_name" \
  'long test line 1.' 'long test line 30.' 'long test line 71.' 'long test line 100.' "=== end of $event_name")
printf '%s\n' "$long"
for left_out in 'long build line 31.' 'long build line 70.' 'long test line 31.' 'long test line 70.'; do
  [[ $long != *"$left_out"* ]] || { echo "the failure record kept $left_out, which its block should leave out" >&2; exit 1; }
done
[[ $long == *'… 40 lines left out'*'… 40 lines left out'* ]] ||
  { echo 'the failure record does not say that each long block left out 40 lines' >&2; exit 1; }
[[ ${long%%$'\n'*} == "RESULT $event_name FAIL" ]] ||
  { echo 'the failure record does not start with its one-line summaries' >&2; exit 1; }
# Events that do not account for the package give way to the script log's copy of go's FAIL line:
# an empty events file, one of text alone, and one with go's start event alone.
: >"$work/events-empty"
record_has setup "$work/events-empty" 1 "FAIL${tab}$event_package [setup failed]"
printf 'FAIL\t%s [setup failed]\n' "$event_package" >"$work/events-text"
record_has setup "$work/events-text" 1 "FAIL${tab}$event_package [setup failed]"
event start >"$work/events-start"
record_has setup "$work/events-start" 1 "FAIL${tab}$event_package [setup failed]"
# A package whose FAIL line the log holds twice gets one line.
printf 'FAIL\t%s [setup failed]\nFAIL\t%s [setup failed]\nSUMMARY UNKNOWN: no test reported a result\ngo test exited 1\nSKEW FAIL\n' \
  "$event_package" "$event_package" >"$work/script-twice.log"
twice=$(record_has twice "$work/events-start" 1 "FAIL${tab}$event_package [setup failed]")
[[ $(grep -cFx "FAIL${tab}$event_package [setup failed]" <<<"$twice") == 1 ]] ||
  { echo 'the failure record lists a FAIL line twice that the log holds twice' >&2; exit 1; }
# When go test exited 0, the log's lines that look like go's FAIL lines are a passing test's output.
cp "$work/script-pass-lines.log" "$work/script-pass-text.log"
record_empty pass-text "$work/no-events" 0
record_empty pass-text "$work/events-start" 0

printf 'go test exited 0\nFAIL\t%s\t0.01s\nSUMMARY UNKNOWN: no test reported a result\nSKEW FAIL\n' "$event_package" >"$work/script-killed.log"
record_has killed "$work/no-events" UNKNOWN "FAIL${tab}$event_package${tab}0.01s"
{
  event start
  output "FAIL\\t$event_package\\t0.01s"
} >"$work/events-summary-only"
printf 'FAIL\t%s\t0.01s\nSUMMARY UNKNOWN: no test reported a result\ngo test exited 0\nSKEW FAIL\n' "$event_package" >"$work/script-summary-only.log"
record_empty summary-only "$work/events-summary-only" 0
{
  printf '=== output of failed %s\n    FAIL\texample.com/never-tested\t0.01s\n=== end of %s\nRESULT %s FAIL\n' \
    "$event_name" "$event_name" "$event_name"
  printf 'FAIL\texample.com/never-tested\t0.01s\n'
} >"$work/script-other-path.log"
other=$(record_has other-path "$work/events-test" 1 "RESULT $event_name FAIL" "FAILED package $event_package")
[[ $(grep -c 'never-tested' <<<"$other") == 1 ]] ||
  { printf 'the failure record lists a path other than the tested package outside its test block:\n%s\n' "$other" >&2; exit 1; }
[[ $(head -n 2 <<<"$other") == "RESULT $event_name FAIL"$'\n'"FAILED package $event_package" ]] ||
  { printf 'the failure record does not start with the failed test and the tested package alone:\n%s\n' "$other" >&2; exit 1; }
cp "$work/script-setup.log" "$work/script-unaccounted.log"
unaccounted=$(record_has unaccounted "$work/events-summary-only" 1 "FAILED package $event_package" "FAIL${tab}$event_package${tab}0.01s")
[[ $(grep -cxF "FAILED package $event_package" <<<"$unaccounted") == 1 ]] ||
  { printf 'the failure record of an unaccounted package does not list it once:\n%s\n' "$unaccounted" >&2; exit 1; }
printf 'RESULT %s SKIP pass=0/1 fail=0 skip=1\n' "$event_name" >"$work/script-skip.log"
{
  event start
  terminal skip "$event_package" "$event_name"
  event pass ',"Elapsed":0.1'
} >"$work/events-skip"
skipped=$(record_has skip "$work/events-skip" 0 "RESULT $event_name SKIP")
[[ $skipped != *'FAILED package'* ]] || { printf 'the failure record of a skipped test lists a package:\n%s\n' "$skipped" >&2; exit 1; }
printf 'SUMMARY UNKNOWN: no test reported a result\nSKEW FAIL\n' >"$work/script-binary.log"
record_has binary "$work/events-start" 2 "FAILED package $event_package: exit 2, no terminal event"

live_go=$root/scripts/e2e/daemon-dispatch-skew-live-go.sh
live=$work/live
mkdir -p "$live"
treesrc=$work/treesrc
git init -q --template= --object-format=sha1 "$treesrc"
mkdir -p "$treesrc/dir"
printf '#!/bin/sh\necho run\n' >"$treesrc/run.sh"
printf 'nested\n' >"$treesrc/dir/file"
ln -s run.sh "$treesrc/link"
chmod 0755 "$treesrc/run.sh" "$treesrc/dir"
chmod 0644 "$treesrc/dir/file"
git -C "$treesrc" add -A
git -C "$treesrc" commit -qm trees
tree_commit=$(git -C "$treesrc" rev-parse HEAD)
tree_tree=$(git -C "$treesrc" rev-parse 'HEAD^{tree}')
bash "$make_pack" "$treesrc" "$tree_commit" "$work/trees.pack"
make_repo=$root/scripts/e2e/make-daemon-dispatch-skew-repo.sh
make_repo() {
  local script=$1 out=$2 daemon_tree=$3
  TMPDIR=$work bash "$script" "$(command -v git)" "$import_pack" "$work/good.pack" "$commit" "$daemon_tree" \
    "$work/trees.pack" "$tree_commit" "$tree_tree" "$out"
}
tree_listing() {
  (cd "$1" && find . -mindepth 1 -path ./.git -prune -o -printf '%y %m %p %l\n' | LC_ALL=C sort &&
    find . -path ./.git -prune -o -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum)
}
repo_refused() {
  local want=$1 script=$2 out=$work/repo-$3 daemon_tree=$4
  if make_repo "$script" "$out" "$daemon_tree" >"$out.log" 2>&1; then echo "the repo script accepted $3" >&2; return 1; fi
  cat "$out.log"
  grep -F -- "$want" "$out.log" || { echo "the repo script refused $3 without $want" >&2; return 1; }
  [[ ! -e $out/shallow && ! -e $out/record && ! -e $out/.work ]] &&
    [[ -z $(find "$out/objects" "$out/daemon_tree" "$out/dispatch_tree" -mindepth 1 -print -quit 2>/dev/null) ]] ||
    { echo "the refused repo script $3 left an output or its work directory" >&2; return 1; }
}
for run in 1 2; do
  make_repo "$make_repo" "$work/repo-$run" "$tree" || { echo 'the repo script refused the two fixture packs' >&2; exit 1; }
done
[[ $(<"$work/repo-1/record") == "skew repo"$'\n'"daemon commit $commit tree $tree files 1"$'\n'"dispatch commit $tree_commit tree $tree_tree files 3" ]] ||
  { echo 'the repo record does not name each kind, commit, root tree and file count' >&2; cat "$work/repo-1/record" >&2; exit 1; }
for file in record shallow; do
  cmp "$work/repo-1/$file" "$work/repo-2/$file" || { echo "two runs of the repo script gave two $file files" >&2; exit 1; }
done
for checkout in daemon_tree dispatch_tree; do
  [[ $(tree_listing "$work/repo-1/$checkout") == "$(tree_listing "$work/repo-2/$checkout")" ]] ||
    { echo "two runs of the repo script gave two $checkout directories" >&2; exit 1; }
done
[[ ! -e $work/repo-1/.work ]] || { echo 'the repo script left its work directory' >&2; exit 1; }
diff -r --exclude=.git "$work/repo-1/dispatch_tree" "$treesrc" ||
  { echo 'dispatch_tree does not hold the files of its commit' >&2; exit 1; }
[[ $(tree_listing "$work/repo-1/dispatch_tree") == "$(tree_listing "$treesrc")" ]] ||
  { echo 'dispatch_tree does not hold the checkout of its commit with its modes and its link' >&2; exit 1; }
[[ $(cd "$work/repo-1/daemon_tree" && find . -mindepth 1) == ./file ]] || { echo 'daemon_tree holds more than the file of its commit' >&2; exit 1; }
repo_refused "cannot import the daemon pack $work/good.pack at commit $commit tree $blob" "$make_repo" wrong-tree "$blob" || exit 1
sed 's#^\(  GIT_INDEX_FILE=.* checkout-index .*\)$#\1\n  find "$checkout" -type l -delete#' "$make_repo" >"$work/repo-files-only.sh"
repo_refused "$work/repo-files-only/dispatch_tree holds 2 files and links, but $tree_commit lists 3" "$work/repo-files-only.sh" files-only "$tree" || exit 1
link_repo() {
  local name=$1 objects=$2 pinned=$3
  git init -q --template= --object-format=sha1 "$live/repo-$name"
  (
    # shellcheck disable=SC2329 # the sourced daemon-dispatch-skew-live-go.sh calls it
    fail() { printf 'fail: %s\n' "$*"; exit 1; }
    # shellcheck source=/dev/null # scripts/e2e/daemon-dispatch-skew-live-go.sh
    source "$live_go"
    link_skew_repo "$live/repo-$name" "$objects" "$work/repo-1/shallow" "$work/repo-1/record" \
      "$pinned" "$tree" "$tree_commit" "$tree_tree" "$live/sources-$name"
  ) >"$live/link-$name" 2>&1
}
link_repo good "$work/repo-1/objects" "$commit" || { echo 'the launcher refused the repository of its pins' >&2; cat "$live/link-good" >&2; exit 1; }
grep -Fx "  dispatch commit $tree_commit tree $tree_tree files 3" "$live/sources-good"
if ! git -C "$live/repo-good" cat-file -e "$commit:file" || ! git -C "$live/repo-good" cat-file -e "$tree_commit:run.sh"; then
  echo 'the linked repository lacks a blob of a pinned commit' >&2
  exit 1
fi
[[ $(git -C "$live/repo-good" rev-parse --is-shallow-repository) == true ]] || { echo 'the linked repository is not shallow' >&2; exit 1; }
if link_repo wrong-pin "$work/repo-1/objects" "$second"; then echo 'the launcher linked a repository whose record names another commit than its pin' >&2; exit 1; fi
grep -F "fail: the daemon tree was checked out from 'daemon commit $commit tree $tree files 1', not from commit $second tree $tree" "$live/link-wrong-pin"
git init -q --template= --object-format=sha1 "$live/empty"
if link_repo no-objects "$live/empty/.git/objects" "$commit"; then echo 'the launcher linked objects that lack the pinned commits' >&2; exit 1; fi
grep -F "fail: the skew repository gives the daemon commit $commit the root tree none, not $tree" "$live/link-no-objects"
mkdir -p "$live/kept" "$live/killed"
printf 'go: downloading example.com/m v1.0.0\nconnecting to postgres://postgres:fixturepassword@192.0.2.2:5432/postgres\n' >"$live/stderr"
printf '1\n' >"$live/setup.exit"
(
  # shellcheck disable=SC2329 # the sourced daemon-dispatch-skew-live-go.sh calls it
  fail() { printf 'fail: %s\n' "$*"; exit 1; }
  # shellcheck source=/dev/null # scripts/e2e/daemon-dispatch-skew-live-go.sh
  source "$live_go"
  keep_go_output "$work/script-setup.log" "$live/stderr" "$live/kept" "$work/events-setup" "$live/setup.exit" "$event_package"
) || { echo 'keep_go_output failed on the setup failure' >&2; exit 1; }
cat "$live/kept/go-failures.txt" "$live/kept/test-binary-stderr.txt"
[[ $(head -n 1 "$live/kept/go-failures.txt") == "FAILED package $event_package, at the build of $dependency" ]] ||
  { echo "the arm's go-failures.txt does not start with the setup failure from go test's events" >&2; exit 1; }
grep -Fx "FAIL${tab}$event_package [setup failed]" "$live/kept/go-failures.txt"
[[ $(<"$live/kept/test-binary-stderr.txt") == 'connecting to postgres://postgres:[redacted]@192.0.2.2:5432/postgres' ]] ||
  { echo "the arm's test-binary-stderr.txt keeps a go: downloading line or the password" >&2; exit 1; }
[[ $(<"$live/kept/test-binary.exit") == 1 ]] || { echo "the arm's test-binary.exit is not the status 1" >&2; exit 1; }
(
  # shellcheck disable=SC2329 # the sourced daemon-dispatch-skew-live-go.sh calls it
  fail() { printf 'fail: %s\n' "$*"; exit 1; }
  # shellcheck source=/dev/null # scripts/e2e/daemon-dispatch-skew-live-go.sh
  source "$live_go"
  keep_go_output "$work/script-killed.log" "$live/no-stderr" "$live/killed" "$work/no-events" "$live/no-status" "$event_package"
) || { echo 'keep_go_output failed on a killed run' >&2; exit 1; }
[[ $(<"$live/killed/test-binary.exit") == UNKNOWN ]] || { echo "a killed run's test-binary.exit is not UNKNOWN" >&2; exit 1; }
grep -Fx "FAIL${tab}$event_package${tab}0.01s" "$live/killed/go-failures.txt" ||
  { echo "a killed run's go-failures.txt lacks go's FAIL line for the tested package" >&2; exit 1; }
# A record of more than 400 lines keeps its first 400 and counts the rest.
for ((build = 1; build <= 20; build++)); do
  for ((line = 1; line <= 100; line++)); do build_output "example.com/b$build" "build $build line $line."; done
  printf '{"ImportPath":"example.com/b%s","Action":"build-fail"}\n' "$build"
done >"$work/events-many"
(
  # shellcheck disable=SC2329 # the sourced daemon-dispatch-skew-live-go.sh calls it
  fail() { printf 'fail: %s\n' "$*"; exit 1; }
  # shellcheck source=/dev/null # scripts/e2e/daemon-dispatch-skew-live-go.sh
  source "$live_go"
  keep_go_output "$work/script-pass.log" "$live/stderr" "$live/kept" "$work/events-many" "$live/setup.exit" "$event_package"
) || { echo 'keep_go_output failed on 20 failed builds' >&2; exit 1; }
[[ $(wc -l <"$live/kept/go-failures.txt") == 401 && $(head -n 1 "$live/kept/go-failures.txt") == 'FAILED build of example.com/b1' &&
  $(sed -n 20p "$live/kept/go-failures.txt") == 'FAILED build of example.com/b9' &&
  $(tail -n 1 "$live/kept/go-failures.txt") =~ ^…\ [0-9]+\ more\ lines\ of\ the\ failure\ record\ left\ out$ ]] ||
  { printf "the arm's go-failures.txt of 20 failed builds is not its first 400 lines and a count:\n" >&2; head -n 25 "$live/kept/go-failures.txt" >&2; exit 1; }

wal() {
  (
    # shellcheck disable=SC2329 # the sourced daemon-dispatch-skew-live-go.sh calls it
    fail() { printf 'fail: %s\n' "$*"; exit 1; }
    # shellcheck source=/dev/null # scripts/e2e/daemon-dispatch-skew-live-go.sh
    source "$live_go"
    "wal_$2" "$3"
  ) >"$work/wal.out" && got=accepted || got=refused
  cat "$work/wal.out"
  [[ $got == "$1" ]] || { echo "the WAL $2 $got '$3' bytes, want $1" >&2; exit 1; }
}
wal accepted floor 23709872
wal accepted floor 23710344
wal refused floor 10485759
wal accepted floor 10485760
wal refused floor 105568
wal refused floor 0
wal refused floor 'UNKNOWN (psql exited 2)'
wal refused floor ''
wal refused floor -5
wal accepted ceiling 105568
wal accepted ceiling 0
wal accepted ceiling 1048576
wal refused ceiling 1048577
wal refused ceiling 23709872
wal refused ceiling 'UNKNOWN (psql exited 2)'
wal refused ceiling ''

relay=$work/relay
mkdir -p "$relay/timing-dir"
cat >"$relay/script.sh" <<'BASH'
#!/usr/bin/env bash
echo 'go: downloading example.com/m v1.0.0'
echo 'daemon-dispatch-skew: step local-start 2027-01-01T00:00:00.000Z'
echo 'daemon-dispatch-skew: step no-time'
echo 'daemon-dispatch-skew: step omp-done UNKNOWN (date exited 1)' >&2
while [[ ! -e $RELAY_RELEASE ]]; do sleep 0.05; done
printf 'daemon-dispatch-skew: step cleanup-done 2027-01-01T00:00:01.000Z'
BASH
relay_early=$'daemon-dispatch-skew: step local-start 2027-01-01T00:00:00.000Z\ndaemon-dispatch-skew: step omp-done UNKNOWN (date exited 1)'
relay_steps=$relay_early$'\ndaemon-dispatch-skew: step cleanup-done 2027-01-01T00:00:01.000Z'
relay_case() {
  local timing=$1 want=$2 stderr
  rm -rf -- "$relay/release" "$relay/test.log" "$relay/script.log" "$relay/stderr" "$relay/timing.txt" "$relay/status"
  (
    # shellcheck disable=SC2329 # the sourced daemon-dispatch-skew-live-go.sh calls it
    fail() { printf 'fail: %s\n' "$*"; exit 1; }
    # shellcheck source=/dev/null # scripts/e2e/daemon-dispatch-skew-live-go.sh
    source "$live_go"
    relayed() {
      [[ -f $relay/test.log && $(<"$relay/test.log") == "$relay_early" ]] &&
        { [[ -d $timing ]] || [[ -f $timing && $(<"$timing") == "$relay_early" ]]; }
    }
    exec {fd}> >(relay_script_output "$timing" 3>"$relay/test.log" >"$relay/script.log" 2>"$relay/stderr")
    pid=$!
    RELAY_RELEASE=$relay/release bash "$relay/script.sh" >&"$fd" 2>&1 {fd}>&- &
    script=$!
    exec {fd}>&-
    for ((tries = 0; tries < 200; tries++)); do
      ! relayed || break
      sleep 0.05
    done
    relayed || { printf 'the relay did not pass the step lines on while the script still ran:\n' >&2; cat "$relay/test.log" >&2; exit 1; }
    kill -TERM "$pid"
    touch "$relay/release"
    wait "$script"
    status=0
    wait "$pid" || status=$?
    printf '%s\n' "$status" >"$relay/status"
  ) || { echo "the step relay fixture failed with timing.txt at $timing" >&2; exit 1; }
  [[ $(<"$relay/status") == "$want" ]] || { echo "the relay exited $(<"$relay/status"), want $want, with timing.txt at $timing" >&2; exit 1; }
  [[ $(<"$relay/script.log") == $'go: downloading example.com/m v1.0.0\ndaemon-dispatch-skew: step local-start 2027-01-01T00:00:00.000Z\ndaemon-dispatch-skew: step no-time\ndaemon-dispatch-skew: step omp-done UNKNOWN (date exited 1)\ndaemon-dispatch-skew: step cleanup-done 2027-01-01T00:00:01.000Z' ]] ||
    { echo 'the script log lacks a line of the script, or holds them out of order:' >&2; cat "$relay/script.log" >&2; exit 1; }
  [[ $(<"$relay/test.log") == "$relay_steps" ]] ||
    { echo 'the test log holds other lines than the three step lines after SIGTERM to the relay:' >&2; cat "$relay/test.log" >&2; exit 1; }
  stderr=$(<"$relay/stderr")
  if [[ $want == 0 ]]; then
    [[ $(<"$timing") == "$relay_steps" && -z $stderr ]] ||
      { echo 'timing.txt holds other lines than the three step lines, or the relay printed an error:' >&2; cat "$timing" "$relay/stderr" >&2; exit 1; }
  else
    [[ $stderr == $'daemon-dispatch-skew live: cannot write the step local-start to timing.txt\ndaemon-dispatch-skew live: cannot write the step omp-done to timing.txt\ndaemon-dispatch-skew live: cannot write the step cleanup-done to timing.txt' ]] ||
      { printf 'the relay did not name each step it could not write to timing.txt:\n%s\n' "$stderr" >&2; exit 1; }
  fi
  printf 'step relay with timing.txt at %s: exit %s; test log:\n%s\n' "${timing#"$relay"/}" "$want" "$(<"$relay/test.log")"
}
relay_case "$relay/timing.txt" 0
relay_case "$relay/timing-dir" 1

sampler=$work/sampler
mkdir -p "$sampler/bin" "$sampler/evidence" "$sampler/private"
cat >"$sampler/bin/psql" <<'BASH'
#!/usr/bin/env bash
printf '%s\n' "${PGPASSWORD:-}" >"$SAMPLER/psql.password"
printf '%s\n' "$@" >"$SAMPLER/psql.args"
[[ $SAMPLER_MODE != fail ]] || { echo 'psql: error: fixture refusal' >&2; exit 2; }
printf 'postgres\t3\t10\t0\t42\ntemplate1\t0\t1\t0\t0\n'
BASH
cat >"$sampler/bin/timeout" <<'BASH'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$SAMPLER/timeout.args"
exec "$SAMPLER_TIMEOUT" "$@"
BASH
cat >"$sampler/bin/docker" <<'BASH'
#!/usr/bin/env bash
printf '%s\n' "$DOCKER_HOST" "$@" >"$SAMPLER/docker.args"
echo skew-live-fixture-pass-0badc0de
BASH
chmod +x "$sampler/bin/psql" "$sampler/bin/timeout" "$sampler/bin/docker"
sampler_password=0123456789abcdef0123456789abcdef
sample() {
  rm -f -- "$sampler/psql.args" "$sampler/psql.password" "$sampler/timeout.args"
  (
    # shellcheck disable=SC2329 # the sourced daemon-dispatch-skew-live-go.sh calls it
    fail() { printf 'fail: %s\n' "$*"; exit 1; }
    # shellcheck source=/dev/null # scripts/e2e/daemon-dispatch-skew-live-go.sh
    source "$2"
    export PATH="$sampler/bin:$PATH" SAMPLER=$sampler SAMPLER_MODE=$1 SAMPLER_TIMEOUT
    export SKEW_ARM_EVIDENCE=$sampler/evidence SKEW_ARM_PRIVATE=$sampler/private
    sample_rows
  ) >"$sampler/out" && sampled=yes || sampled=no
}
SAMPLER_TIMEOUT=$(command -v timeout)
printf 'container=skew-live-fixture-pass-0badc0de\nbridge_address=192.0.2.7\n' >"$sampler/evidence/postgres-limits.txt"
printf '%s\n' "$sampler_password" >"$sampler/private/password"
sample ok "$live_go"
[[ $sampled == yes && $(sed 1d "$sampler/out") == $'datname\tnumbackends\txact_commit\ttup_inserted\ttup_returned\npostgres\t3\t10\t0\t42\ntemplate1\t0\t1\t0\t0' &&
  $(head -n 1 "$sampler/out") =~ ^sample_utc$'\t'[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] ||
  { printf 'sample_rows did not print the time, the header and the rows:\n' >&2; cat "$sampler/out" >&2; exit 1; }
[[ $(<"$sampler/psql.password") == "$sampler_password" ]] || { echo 'sample_rows did not give psql the password through PGPASSWORD' >&2; exit 1; }
grep -qxF 'postgres://postgres@192.0.2.7:5432/postgres?sslmode=disable' "$sampler/psql.args" ||
  { echo 'sample_rows did not reach the bridge_address of postgres-limits.txt' >&2; exit 1; }
! grep -qF "$sampler_password" "$sampler/psql.args" "$sampler/timeout.args" || { echo 'sample_rows put the password in an argument' >&2; exit 1; }
[[ $(<"$sampler/timeout.args") == '--foreground -k 0.2 5 psql '* ]] || { echo 'sample_rows does not bound psql by 5 s' >&2; exit 1; }
sed 's#postgres://postgres@\$bridge#postgres://postgres:$password@$bridge#' "$live_go" >"$sampler/mutant-live-go.sh"
grep -qF 'postgres://postgres:$password@$bridge' "$sampler/mutant-live-go.sh" || { echo 'the sampler mutant changed nothing' >&2; exit 1; }
sample ok "$sampler/mutant-live-go.sh"
grep -qF "$sampler_password" "$sampler/psql.args" || { echo 'the check of the arguments for the password does not see a sampler that puts it in the URL' >&2; exit 1; }
sample fail "$live_go"
[[ $sampled == no && ! -s $sampler/out ]] || { echo 'sample_rows kept a sample of a psql that failed' >&2; exit 1; }
printf 'not a password\n' >"$sampler/private/password"
sample ok "$live_go"
[[ $sampled == no && ! -e $sampler/psql.args ]] || { echo 'sample_rows ran psql without a usable private copy of the password' >&2; exit 1; }
printf '%s\n' "$sampler_password" >"$sampler/private/password"
printf 'container=skew-live-fixture-pass-0badc0de\nbridge_address=UNKNOWN (fixture)\n' >"$sampler/evidence/postgres-limits.txt"
sample ok "$live_go"
[[ $sampled == no && ! -e $sampler/psql.args ]] || { echo 'sample_rows ran psql with no bridge_address' >&2; exit 1; }
echo 'sample_rows: samples with PGPASSWORD at the bridge address within 5 s; keeps no sample of a failed psql; runs no psql without a password or an address'
listed=$(
  # shellcheck disable=SC2329 # the sourced daemon-dispatch-skew-live-go.sh calls it
  fail() { printf 'fail: %s\n' "$*"; exit 1; }
  # shellcheck source=/dev/null # scripts/e2e/daemon-dispatch-skew-live-go.sh
  source "$live_go"
  export PATH="$sampler/bin:$PATH" SAMPLER=$sampler SAMPLER_TIMEOUT SKEW_DOCKER=$sampler/bin/docker
  export LEGION_TEST_DOCKER_HOST=unix:///fixture/legion-test-docker/docker.sock DAEMON_DISPATCH_SKEW_PG_PREFIX=skew-live-fixture-pass
  rm -f -- "$sampler/timeout.args"
  list_arm_containers
) || { echo 'list_arm_containers failed' >&2; exit 1; }
[[ $listed == skew-live-fixture-pass-0badc0de &&
  $(<"$sampler/docker.args") == $'unix:///fixture/legion-test-docker/docker.sock\nps\n-a\n--filter\nname=^/skew-live-fixture-pass-\n--format\n{{.Names}}' &&
  $(<"$sampler/timeout.args") == "--foreground -k 1 5 $sampler/bin/docker ps "* ]] ||
  { echo 'list_arm_containers did not list by the arm prefix at LEGION_TEST_DOCKER_HOST within 5 s' >&2; cat "$sampler/docker.args" "$sampler/timeout.args" >&2; exit 1; }
echo 'list_arm_containers: lists every container under the arm prefix at LEGION_TEST_DOCKER_HOST within 5 s'
census=$work/census
mkdir -p "$census/pass" "$census/failure"
settled() {
  (
    # shellcheck source=/dev/null # scripts/e2e/daemon-dispatch-skew-live-go.sh
    source "$live_go"
    census_settled "$census" "$1" "$2"
  ) >"$census/out" && settled=yes || settled=no
}
census_is() {
  [[ $settled == "$1" && $(<"$census/out") == "$2" ]] || { printf 'census_settled, %s: said %s, want %s\n' "$3" "$settled" "$1" >&2; cat "$census/out" >&2; exit 1; }
}
one_listing="census: each start recorded its verified container and the test's process group has ended, so no create is in flight and one listing covers the census"
settled '' ''
census_is yes "$one_listing" 'no arm started'
printf 'skew-live-fixture-pass-0badc0de\n' >"$census/pass/intended-container"
settled '' ''
census_is no "census: the pass arm's start recorded no verified container skew-live-fixture-pass-0badc0de, so a create may still be in flight and it lists again every second until its deadline" \
  'a start that named its container and verified none'
cp "$census/pass/intended-container" "$census/pass/container"
printf 'skew-live-fixture-failure-0badc0de\n' >"$census/failure/intended-container"
printf 'skew-live-fixture-failure-feedface\n' >"$census/failure/container"
settled '' ''
census_is no "census: the failure arm's start recorded no verified container skew-live-fixture-failure-0badc0de, so a create may still be in flight and it lists again every second until its deadline" \
  'a verified container of another name'
cp "$census/failure/intended-container" "$census/failure/container"
settled '' ''
census_is yes "$one_listing" 'both arms verified the containers they named'
settled '' 1767225600000000
census_is no 'census: a signal stopped the run, so it lists again every second until its deadline' 'a signal'
setsid sleep 60 &
held=$!
for _ in {1..50}; do
  ! kill -0 -- "-$held" 2>/dev/null || break
  sleep 0.1
done
kill -0 -- "-$held" 2>/dev/null || { echo "the fixture process group $held did not start within 5 s" >&2; exit 1; }
settled "$held" ''
census_is no "census: the test's process group $held still runs, so it lists again every second until its deadline" 'a live test process group'
kill -- "-$held"
wait "$held" 2>/dev/null || true
settled "$held" ''
census_is yes "$one_listing" 'the same process group after it ended'
echo "census_settled: one listing only when no signal came, the test's process group has ended and each arm that named its container verified it; else the listings every second"
events_clean() {
  (
    # shellcheck source=/dev/null # scripts/e2e/daemon-dispatch-skew-live-go.sh
    source "$live_go"
    memory_events_clean "$1"
  ) && echo yes || echo no
}
events='memory.events=low 0; high 0; max 0; oom 0'
for line in "$events; oom_kill 0; oom_group_kill 0" "$events; oom_kill 0; oom_group_kill 0; sock_throttled 0" \
  'memory.events=low 3; high 1; max 2; oom 4; oom_kill 0; oom_group_kill 0; sock_throttled 7'; do
  [[ $(events_clean "$line") == yes ]] || { printf 'memory_events_clean refused %s\n' "$line" >&2; exit 1; }
done
for line in "$events; oom_kill 1; oom_group_kill 0; sock_throttled 0" "$events; oom_kill 0; oom_group_kill 1" \
  "$events; oom_kill 0; oom_group_kill 0; sock_throttled x" "$events; oom_kill 0; oom_group_kill 0;" "$events; oom_kill 0" ''; do
  [[ $(events_clean "$line") == no ]] || { printf 'memory_events_clean accepted %s\n' "$line" >&2; exit 1; }
done
echo 'memory_events_clean: accepts oom_kill 0 and oom_group_kill 0 with or without further fields such as sock_throttled; refuses an OOM kill, a field that is no count and a cut line'

# Each pack's Go modules: the commit's go.work files and the go.mod and go.sum of each module it uses,
# fetched by module-proxy.sh with the real go, from a local stand-in for the module proxy.
module_files=$root/scripts/e2e/daemon-dispatch-skew-pack-module-files.sh
module_proxy=$root/bazel/go/module-proxy.sh
pinned=$root/bazel/tools/go-module-pinned.sh
goroot=$(GOENV=off GOTOOLCHAIN=local go env GOROOT) || { echo 'the go tool is not on PATH' >&2; exit 1; }
go=$goroot/bin/go
# Each go command below gets its own scratch module cache, so no build reads modules an earlier one fetched.
go_env() {
  local dir=$work/gohome/$1
  mkdir -p "$dir/home"
  export HOME=$dir/home GOPATH=$dir/path GOMODCACHE=$dir/modcache GOCACHE=$dir/cache GOENV=off GOTOOLCHAIN=local \
    GOWORK='' GOFLAGS=-modcacherw GOSUMDB=off GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE='' CGO_ENABLED=0 GOPROXY=$2
}
module_zip() {
  local proxy=$1 version=$2 dir=$1/example.com/skewdep/@v
  mkdir -p "$dir"
  printf 'module example.com/skewdep\n\ngo 1.22\n' >"$dir/$version.mod"
  printf '{"Version":"%s","Time":"2026-12-31T00:00:00Z"}\n' "$version" >"$dir/$version.info"
  printf '%s\n' "$version" >>"$dir/list"
  python3 -I - "$dir/$version.zip" "example.com/skewdep@$version" "$version" <<'PY'
import sys, zipfile
out, prefix, version = sys.argv[1:]
body = 'package skewdep\n\nfunc Version() string { return "%s" }\n' % version
if version == "v1.2.0":
    body += '\nfunc OnlyInTwo() bool { return true }\n'
with zipfile.ZipFile(out, "w") as z:
    z.writestr(prefix + "/go.mod", "module example.com/skewdep\n\ngo 1.22\n")
    z.writestr(prefix + "/skewdep.go", body)
PY
}
# upstream stands in for the module proxy; main-like holds only v1.1.0, as main's tree lacks the version a pack pins.
module_zip "$work/upstream" v1.1.0
module_zip "$work/upstream" v1.2.0
module_zip "$work/main-like" v1.1.0
mkdir -p "$work/gowrap/bin"
printf '#!/usr/bin/env bash\nGOROOT=%q GOPROXY=file://%q GOSUMDB=off exec %q "$@"\n' "$goroot" "$work/upstream" "$go" >"$work/gowrap/bin/go"
chmod +x "$work/gowrap/bin/go"

git init -q --template= --object-format=sha1 "$work/modsrc"
mkdir -p "$work/modsrc/app" "$work/modsrc/testdata/x"
printf 'go 1.22\n\nuse ./app\n' >"$work/modsrc/go.work"
: >"$work/modsrc/go.work.sum"
printf 'module example.com/app\n\ngo 1.22\n\nrequire example.com/skewdep v1.2.0\n' >"$work/modsrc/app/go.mod"
printf 'package main\n\nimport "example.com/skewdep"\n\nfunc main() { println(skewdep.Version(), skewdep.OnlyInTwo()) }\n' >"$work/modsrc/app/main.go"
# A module outside go.work, which no build of the commit reads: go 1.99 fails any download in it.
printf 'module example.com/fixture\n\ngo 1.99\n' >"$work/modsrc/testdata/x/go.mod"
(go_env tidy "file://$work/upstream" && cd "$work/modsrc/app" && GOWORK=off "$go" mod tidy)
grep -q '^example.com/skewdep v1.2.0 h1:' "$work/modsrc/app/go.sum" || { echo 'go mod tidy pinned no example.com/skewdep v1.2.0' >&2; exit 1; }
git -C "$work/modsrc" add -A
git -C "$work/modsrc" commit -qm modules
mod_commit=$(git -C "$work/modsrc" rev-parse HEAD)
mod_tree=$(git -C "$work/modsrc" rev-parse 'HEAD^{tree}')
bash "$make_pack" "$work/modsrc" "$mod_commit" "$work/modules.pack"
awk '$1 == "example.com/skewdep" && $2 == "v1.2.0" {$3 = "h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="} {print}' \
  "$work/modsrc/app/go.sum" >"$work/go.sum.wrong"
cp "$work/go.sum.wrong" "$work/modsrc/app/go.sum"
git -C "$work/modsrc" commit -qam 'wrong sum'
wrong_commit=$(git -C "$work/modsrc" rev-parse HEAD)
wrong_tree=$(git -C "$work/modsrc" rev-parse 'HEAD^{tree}')
bash "$make_pack" "$work/modsrc" "$wrong_commit" "$work/wrong-sum.pack"

made=$(TMPDIR=$work bash "$module_files" "$work/modules.pack" "$mod_commit" "$mod_tree" "$work/modfiles" "$go" "$import_pack")
[[ $made == "$mod_commit $mod_tree" ]] || { echo "the module files came from '$made', not commit $mod_commit tree $mod_tree" >&2; exit 1; }
[[ -f $work/modfiles/go.work && -f $work/modfiles/go.work.sum && -f $work/modfiles/app/go.mod && -f $work/modfiles/app/go.sum ]] ||
  { echo 'the module files lack go.work, go.work.sum, app/go.mod or app/go.sum' >&2; exit 1; }
[[ ! -e $work/modfiles/testdata ]] || { echo 'the module files hold a go.mod that go.work does not use' >&2; exit 1; }
[[ ! -e $work/modfiles/app/main.go ]] || { echo 'the module files hold a source file' >&2; exit 1; }
TMPDIR=$work bash "$module_proxy" "$work/gowrap/bin/go" "$pinned" "$work/modfiles" "$work/modtree" 'skew pack fixture'
[[ -f $work/modtree/example.com/skewdep/@v/v1.2.0.zip && ! -e $work/modtree/example.com/skewdep/@v/v1.1.0.zip ]] ||
  { echo 'the module tree lacks v1.2.0 or holds v1.1.0, which the pack does not pin' >&2; exit 1; }
skew_build() {
  local name=$1 proxy=$2
  rm -rf -- "$work/build"
  git init -q --template= --object-format=sha1 "$work/build" &&
    bash "$import_pack" "$work/build" "$work/modules.pack" "$mod_commit" "$mod_tree" >/dev/null &&
    git -C "$work/build" -c advice.detachedHead=false checkout -q "$mod_commit" || return 1
  (go_env "$name" "$proxy" && cd "$work/build/app" && GOFLAGS='-modcacherw -mod=readonly' "$go" build -o "$work/build/app.bin" .)
}
skew_build pack "file://$work/main-like,file://$work/modtree" ||
  { echo 'the pack did not build from its own module tree' >&2; exit 1; }
# Control: main's tree alone, as the skew test read it before.
if skew_build main "file://$work/main-like" 2>"$work/main-build.err"; then
  echo 'the pack built from a tree that lacks the version its go.sum pins' >&2
  exit 1
fi
grep -F 'example.com/skewdep/@v/v1.2.0.mod: no such file or directory' "$work/main-build.err" ||
  { printf 'the build from the main-like tree failed another way:\n' >&2; cat "$work/main-build.err" >&2; exit 1; }
TMPDIR=$work bash "$module_files" "$work/wrong-sum.pack" "$wrong_commit" "$wrong_tree" "$work/wrongfiles" "$go" "$import_pack" >/dev/null
if TMPDIR=$work bash "$module_proxy" "$work/gowrap/bin/go" "$pinned" "$work/wrongfiles" "$work/wrongtree" 'skew pack fixture' \
  2>"$work/wrong-sum.err"; then
  echo 'module-proxy.sh fetched a module whose download does not match its go.sum' >&2
  exit 1
fi
grep -F 'app/go.sum:1: go refused this pin of example.com/skewdep v1.2.0: its download does not match' "$work/wrong-sum.err" ||
  { printf 'module-proxy.sh refused the wrong sum without naming its pin:\n' >&2; cat "$work/wrong-sum.err" >&2; exit 1; }
if TMPDIR=$work bash "$module_files" "$work/good.pack" "$commit" "$tree" "$work/nofiles" "$go" "$import_pack" 2>"$work/no-work.err"; then
  echo 'the module files of a commit with no go.work were accepted' >&2
  exit 1
fi
grep -F "skew pack modules: $commit has no go.work" "$work/no-work.err"
if TMPDIR=$work bash "$module_files" "$work/extra-history.pack" "$commit" "$tree" "$work/twofiles" "$go" "$import_pack" 2>"$work/two.err"; then
  echo 'the module files of a pack with two commits were accepted' >&2
  exit 1
fi
grep -F 'holds 2 commits, not 1' "$work/two.err"
if TMPDIR=$work bash "$module_files" "$work/missing-blob.pack" "$commit" "$tree" "$work/blobfiles" "$go" "$import_pack" 2>"$work/blob.err"; then
  echo 'the module files of a pack that lacks a blob of its commit were accepted' >&2
  exit 1
fi
grep -F "missing object ?$blob" "$work/blob.err"
[[ ! -e $work/blobfiles ]] || { echo 'the module files of an incomplete pack were written' >&2; exit 1; }
# A complete pack of another commit, or of the pinned commit under another tree, is refused before any download.
if TMPDIR=$work bash "$module_files" "$work/modules.pack" "$commit" "$tree" "$work/otherfiles" "$go" "$import_pack" 2>"$work/other.err"; then
  echo 'the module files of a pack of another commit than the pinned one were accepted' >&2
  exit 1
fi
grep -F "holds commit $mod_commit, not the pinned commit $commit" "$work/other.err"
if TMPDIR=$work bash "$module_files" "$work/modules.pack" "$mod_commit" "$tree" "$work/otherfiles" "$go" "$import_pack" 2>"$work/other-tree.err"; then
  echo 'the module files of a pack whose commit has another root tree than the pinned one were accepted' >&2
  exit 1
fi
grep -F "wrong root tree for $mod_commit" "$work/other-tree.err"
[[ ! -e $work/otherfiles ]] || { echo 'the module files of a pack of another commit or tree were written' >&2; exit 1; }
cp "$work/gowrap/bin/go" "$work/gowrap/bin/not-go"
for bad_go in source go "$work/gowrap/bin/not-go" "$work/absent/bin/go"; do
  if TMPDIR=$work bash "$module_files" "$work/absent.pack" "$commit" "$tree" "$work/badgofiles" "$bad_go" "$import_pack" 2>"$work/bad-go.err"; then
    echo "the module files were read with the go command '$bad_go'" >&2
    exit 1
  fi
  grep -F "skew pack modules: the go command '$bad_go' is not an absolute path to an executable file named go" "$work/bad-go.err" ||
    { printf 'the go command %s was refused another way:\n' "$bad_go" >&2; cat "$work/bad-go.err" >&2; exit 1; }
  [[ ! -e $work/badgofiles ]] || { echo "the module files were written with the go command '$bad_go'" >&2; exit 1; }
done
fetch_pack=$root/scripts/e2e/fetch-daemon-dispatch-skew-pack.sh
archiver=$root/bazel/change-base-archive.sh
git -C "$work/modsrc" config uploadpack.allowAnySHA1InWant true
fetch() {
  local script=$1 out=$2 commit=$3 tree=$4
  SKEW_PACK_RETRY_WAIT=0 TMPDIR=$work bash "$script" 60 "file://$work/modsrc" "$commit" "$tree" "$(command -v git)" \
    "$(command -v tar)" "$work/gowrap/bin/go" "$make_pack" "$module_files" "$import_pack" "$module_proxy" "$pinned" "$archiver" "$out"
}
fetch_refused() {
  local want=$1 script=$2 out=$work/fetch-$3
  shift 3
  if fetch "$script" "$out" "$@" 2>"$out.err"; then echo "the fetch accepted $*" >&2; return 1; fi
  grep -F -- "$want" "$out.err" || { printf 'the fetch refused %s without %s:\n' "$*" "$want" >&2; cat "$out.err" >&2; return 1; }
  [[ ! -e $out/pack && ! -e $out/files.tar && ! -e $out/commit && ! -e $out.work ]] ||
    { echo "the refused fetch of $* left an output or its work directory" >&2; return 1; }
}
for run in 1 2; do
  fetch "$fetch_pack" "$work/fetched-$run" "$mod_commit" "$mod_tree" || { echo "the fetch of $mod_commit failed" >&2; exit 1; }
done
[[ $(<"$work/fetched-1/commit") == "$mod_commit $mod_tree" ]] || { echo 'the fetched commit file does not name the commit and its tree' >&2; exit 1; }
git init -q --template= --object-format=sha1 "$work/fetched-import"
bash "$import_pack" "$work/fetched-import" "$work/fetched-1/pack" "$mod_commit" "$mod_tree"
tar -tf "$work/fetched-1/files.tar" | grep -Fx './example.com/skewdep/@v/v1.2.0.zip' ||
  { echo 'the fetched files.tar lacks the module zip that the commit pins' >&2; exit 1; }
! tar -tf "$work/fetched-1/files.tar" | grep -F 'v1.1.0' || { echo 'the fetched files.tar holds a version the commit does not pin' >&2; exit 1; }
for file in pack files.tar commit; do
  cmp "$work/fetched-1/$file" "$work/fetched-2/$file" || { echo "two fetches of $mod_commit gave two $file files" >&2; exit 1; }
done
[[ ! -e $work/fetched-1.work ]] || { echo 'the fetch left its work directory' >&2; exit 1; }
fetch_refused "fetch-daemon-dispatch-skew-pack: cannot fetch $blob from file://$work/modsrc in 3 tries" "$fetch_pack" absent "$blob" "$mod_tree"
fetch_refused "fetch-daemon-dispatch-skew-pack: $mod_commit has root tree $mod_tree, not the pinned $tree" "$fetch_pack" tree "$mod_commit" "$tree" ||
  exit 1
fetch_refused 'app/go.sum:1: go refused this pin of example.com/skewdep v1.2.0: its download does not match' "$fetch_pack" sum "$wrong_commit" "$wrong_tree" ||
  exit 1
sed '/has root tree/d' "$fetch_pack" >"$work/fetch-no-tree-check.sh"
if fetch_refused "fetch-daemon-dispatch-skew-pack: $mod_commit has root tree $mod_tree, not the pinned $tree" "$work/fetch-no-tree-check.sh" mutant "$mod_commit" "$tree" 2>"$work/mutant.err"; then
  echo 'control: the test accepted a fetch script without its own tree check' >&2
  exit 1
fi
grep -F "wrong root tree for $mod_commit" "$work/fetch-mutant.err" ||
  { echo 'control: the fetch script without its tree check failed another way' >&2; cat "$work/fetch-mutant.err" >&2; exit 1; }

build_script=$root/scripts/e2e/daemon-dispatch-skew-build.sh
git init -q --template= --object-format=sha1 "$work/buildsrc"
mkdir -p "$work/buildsrc/packages/envoy/cmd/dispatch"
printf 'go 1.22\n\nuse ./packages/envoy\n' >"$work/buildsrc/go.work"
: >"$work/buildsrc/go.work.sum"
printf 'module example.com/envoy\n\ngo 1.22\n\nrequire example.com/skewdep v1.2.0\n' >"$work/buildsrc/packages/envoy/go.mod"
git -C "$work/modsrc" show "$mod_commit:app/go.sum" >"$work/buildsrc/packages/envoy/go.sum"
printf 'package main\n\nimport "example.com/skewdep"\n\nfunc main() { println(skewdep.Version(), skewdep.OnlyInTwo()) }\n' \
  >"$work/buildsrc/packages/envoy/cmd/dispatch/main.go"
git -C "$work/buildsrc" add -A
git -C "$work/buildsrc" commit -qm dispatch
build_commit=$(git -C "$work/buildsrc" rev-parse HEAD)
build_tree=$(git -C "$work/buildsrc" rev-parse 'HEAD^{tree}')
bash "$make_pack" "$work/buildsrc" "$build_commit" "$work/build.pack"
printf '%s %s\n' "$build_commit" "$build_tree" >"$work/build.commit"
mkdir -p "$work/mainlike-stage/files" "$work/stand-in/zig-cache" "$work/gosums/bin"
cp -R "$work/main-like/." "$work/mainlike-stage/files/"
bash "$archiver" "$work/mainlike-stage"
printf '#!/bin/sh\necho "the stand-in cc ran: $*" >&2\nexit 1\n' >"$work/stand-in/zig-cc.sh"
printf '#!/bin/sh\necho "the stand-in zig ran: $*" >&2\nexit 1\n' >"$work/stand-in/zig"
chmod +x "$work/stand-in/zig-cc.sh" "$work/stand-in/zig"
printf '#!/usr/bin/env bash\nGOROOT=%q %q "$@" || exit\n[[ $1 != build ]] || printf "example.com/unpinned v1.0.0 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\\n" >>../../go.work.sum\n' \
  "$goroot" "$go" >"$work/gosums/bin/go"
chmod +x "$work/gosums/bin/go"
go_build() {
  local name=$1 archive=$2 made=$3 go_command=$4
  TMPDIR=$work bash "$build_script" dispatch "$build_commit" "$build_tree" "$work/build.pack" "$archive" "$made" "$go_command" \
    "$(command -v git)" "$(command -v tar)" "$import_pack" "$work/stand-in/zig-cc.sh" "$work/stand-in/zig" "$work/stand-in/zig-cache" \
    "$work/built-$name/dispatch" "$work/built-$name/record"
}
go_build_refused() {
  local name=$1 want_status=$2 want=$3 status=0
  shift 3
  go_build "$name" "$@" 2>"$work/built-$name.err" || status=$?
  cat "$work/built-$name.err"
  [[ $status == "$want_status" ]] || { echo "the build script exited $status, want $want_status, for $name" >&2; exit 1; }
  grep -F -- "$want" "$work/built-$name.err" || { echo "the build script refused $name without $want" >&2; exit 1; }
  [[ ! -e $work/built-$name/dispatch && ! -e $work/built-$name/record && ! -e $work/built-$name/dispatch.work ]] ||
    { echo "the refused build $name left an output or its work directory" >&2; exit 1; }
}
go_build good "$work/fetched-1/files.tar" "$work/build.commit" "$go" || { echo 'the build script did not build the fixture pack from its own modules' >&2; exit 1; }
cat "$work/built-good/record"
[[ ! -e $work/built-good/dispatch.work ]] || { echo 'the build script left its work directory' >&2; exit 1; }
built_sum=$(sha256sum "$work/built-good/dispatch")
[[ $(sed -n '1p;2p;6p;$p' "$work/built-good/record") == "skew build dispatch"$'\n'"commit $build_commit tree $build_tree"$'\n''sums unchanged'$'\n'"sha256 ${built_sum%% *}" ]] ||
  { echo 'the build record does not name the kind, the commit, unchanged sums and the sha256 of the binary' >&2; exit 1; }
grep -Fx 'command go build -tags testhooks -o dispatch ./cmd/dispatch in packages/envoy' "$work/built-good/record"
grep -Fx 'build -tags=testhooks' "$work/built-good/record"
grep -Fx "build vcs.revision=$build_commit" "$work/built-good/record"
grep -Fx 'build -trimpath=true' "$work/built-good/record"
go_build_refused main-like 1 'example.com/skewdep' "$work/mainlike-stage/files.tar" "$work/build.commit" "$go"
go_build_refused sums 3 'go.work.sum' "$work/fetched-1/files.tar" "$work/build.commit" "$work/gosums/bin/go"
go_build_refused other-commit 1 "come from '$mod_commit $mod_tree', not from commit $build_commit tree $build_tree" \
  "$work/fetched-1/files.tar" "$work/fetched-1/commit" "$go"
cp "$work/built-good/dispatch" "$work/swapped"
printf 'x' >>"$work/swapped"
record_check() {
  local script=$1 binary=$2 commit=$3
  (
    # shellcheck disable=SC2329 # the sourced daemon-dispatch-skew-live-go.sh calls it
    fail() { printf 'fail: %s\n' "$*"; exit 1; }
    # shellcheck source=/dev/null # scripts/e2e/daemon-dispatch-skew-live-go.sh
    source "$script"
    check_build_record dispatch "$binary" "$work/built-good/record" "$commit" "$build_tree" "$work/record-sources"
  ) >"$work/record-check.out" 2>&1
}
record_refused() {
  local want=$1
  shift
  if record_check "$@"; then printf 'the launcher accepted %s %s:\n' "$2" "$3" >&2; cat "$work/record-check.out" >&2; return 1; fi
  cat "$work/record-check.out"
  grep -F -- "$want" "$work/record-check.out" || { printf 'the launcher refused %s without %s\n' "$2" "$want" >&2; return 1; }
}
record_check "$live_go" "$work/built-good/dispatch" "$build_commit" ||
  { echo 'the launcher refused the binary of its build record' >&2; cat "$work/record-check.out" >&2; exit 1; }
grep -Fx "  sha256 ${built_sum%% *}" "$work/record-sources"
record_refused "has sha256 $(sha256sum <"$work/swapped" | cut -d ' ' -f1), not the ${built_sum%% *} of its build record" \
  "$live_go" "$work/swapped" "$build_commit" || exit 1
record_refused "was built from 'commit $build_commit tree $build_tree', not from commit $mod_commit tree $build_tree" \
  "$live_go" "$work/built-good/dispatch" "$mod_commit" || exit 1
sed '/has sha256/d' "$live_go" >"$work/live-go-no-sha256.sh"
if record_refused 'has sha256' "$work/live-go-no-sha256.sh" "$work/swapped" "$build_commit" 2>"$work/record-mutant.err"; then
  echo 'control: the test accepted a launcher without its sha256 comparison' >&2
  exit 1
fi
cat "$work/record-mutant.err"
grep -F 'the launcher accepted' "$work/record-mutant.err" ||
  { echo 'control: the launcher without its sha256 comparison failed another way' >&2; exit 1; }
printf 'skew repo fixture: imported two fixture packs and checked out each commit into its own directory, the same files twice, with a record of each kind, commit, root tree and file count; the Dispatch directory matches the checkout of its commit by diff -r and by names, types, modes, link target and contents; refused a wrong root tree and a copy that drops the links of its checkout, with no output\n'
printf 'skew pack fixture: verified good pack and rejected wrong commit, wrong tree, missing blob, missing blob behind an inherited alternate, extra history, a second pack that relies on the first import, and a directory as output; an inherited GIT_DIR left the import in place\n'
printf 'skew launcher fixture: refused a Docker that is not the test Docker, a cgroup that is not <prefix>/legion-test-net/tests, neither, and a SKEW_LIVE_ARM that is empty or not pass or failure, each before any Docker call or evidence; reached docker version with /job/legion-test-net/tests in the pass arm and with //legion-test-net/tests in the failure arm, each recording the process cgroup, which is not that cgroup, with no verdict and no memory-guard.txt, and writing the same step lines, the launcher start, the tools, and the exit steps around the census, each with its UTC time to the millisecond and in order, to the test log and timing.txt\n'
printf 'skew event filter fixture: kept the one passing event of the named test in %s, and refused the same event in another package, events in two packages, an event with no package, a failed event and a subtest event alone\n' "$event_package"
printf 'skew failure record fixture: listed a setup failure, a build failure and a package that failed with no failed test, each with its go output, kept the failed test block, printed nothing for a passing run or for a package that printed FAIL lines and passed, kept the FAIL line of a stream cut before its fail event, kept the FAIL line of the script log of run 3 with no events file, an empty one or one of text alone, started each record with one line for each failure, kept the first and last 30 lines of each long block, kept the FAIL line of the tested package in a killed run after a copied go test exited 0, printed nothing for a summary line alone at exit 0, listed no path but the tested package outside a test block, and named exit 2 with no terminal event\n'
printf 'skew launcher Go fixture: linked a scratch repository to the objects of the repo script, shallow and with the blobs of both pins, and refused a record of another commit and objects that lack the pinned commits; kept a go-failures.txt that starts with the setup failure from the events, a test-binary-stderr.txt with no download line and no password, the first 400 lines and a count of a longer record, the exit status or UNKNOWN in test-binary.exit, a WAL floor that refuses a pass arm under 10 MiB, 105568 and 0 bytes among them, and a WAL ceiling that refuses a failure arm over 1 MiB, 23709872 bytes among them\n'
printf 'skew step relay fixture: passed each step line of a running script on to the test log and timing.txt before the script went on, went on after SIGTERM until the script ended, kept every line in the script log, the last one without a newline too, and with timing.txt a directory still printed each step line to the test log, named each step it could not write and exited 1\n'
printf 'skew pack fetch fixture: fetched a commit by its ID into a pack that the import accepts and a files.tar of the modules it pins, the same bytes twice; refused an absent ID, a root tree that is not the pinned tree, and a go.sum that does not match, with no output; a copy without its own tree check failed the test\n'
printf 'skew build fixture: built a Dispatch-shaped pack from its own files.tar with a record of its kind, commit, command, unchanged sums, testhooks, vcs.revision and sha256; refused a main-like files.tar with go naming example.com/skewdep, a build that wrote go.work.sum with exit 3, and a module archive of another commit, with no output; the launcher kept the record, refused a swapped binary by sha256 and a record of another commit; a launcher without its sha256 comparison failed the test\n'
printf 'skew pack modules fixture: took go.work, go.work.sum and the used module go.mod and go.sum from a pack commit, skipping a go.mod outside go.work; built it from that tree behind one that lacks the pinned version; failed from the main-like tree alone with v1.2.0.mod: no such file or directory; refused a go.sum that does not match the download at its pin; refused a commit with no go.work, a pack of two commits, a pack that lacks a blob of its commit, a pack of another commit than the pinned one and a pack whose commit has another tree than the pinned one, before any download; refused a go command that is not an absolute path to an executable file named go\n'
