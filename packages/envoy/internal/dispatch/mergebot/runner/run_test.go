package runner

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
)

// fakeBazel is a Bazel client that records each command, keeps a "server" per output base that
// starts again only where the startup options other than --bazelrc change, answers the commands a
// run makes, and, where the test asks, holds each architecture's test command until the other
// architecture's has started.
const fakeBazel = `#!/bin/sh
rec='@REC@'
startup=
while [ $# -gt 0 ]; do
  case "$1" in --*) startup="$startup $1"; shift ;; *) break ;; esac
done
cmd=$1; shift
ob=
for o in $startup; do case "$o" in --output_base=*) ob=${o#--output_base=} ;; esac; done
arch=x86_64; case "$ob" in */arm64/*) arch=arm64 ;; esac
printf '%s|%s %s\n' "$startup" "$cmd" "$*" >> "$rec/$arch.bazel"
key=$(for o in $startup; do case "$o" in --bazelrc=*) ;; *) echo "$o" ;; esac; done | sort | tr '\n' ' ')
mkdir -p "$ob/server"
if [ ! -f "$ob/server/server.pid.txt" ] || [ "$(cat "$ob/server/startup")" != "$key" ]; then
  echo "$key" >> "$rec/$arch.server-starts"
  echo $$ > "$ob/server/server.pid.txt"
  echo "$key" > "$ob/server/startup"
fi
# The downloader config the home's ~/.bazelrc names, as Bazel reads it from $HOME; each command
# records the one it read, and a fetch (the selection's) fails where a block rule holds.
cfg=$(sed -n 's/^common --downloader_config=//p' "$HOME/.bazelrc" 2>/dev/null | tail -n 1)
echo "$cmd ${1:-}|$cfg" >> "$rec/$arch.downloader"
printf 'BAZELISK_HOME=%s BAZELISK_VERIFY_SHA256=%s\n' "${BAZELISK_HOME:-}" "${BAZELISK_VERIFY_SHA256:-}" >> "$rec/$arch.environment"
bep=; patterns=; target=; requested=; prev=
for a; do
  case "$a" in
    --build_event_json_file=*) bep=${a#*=} ;;
    --target_pattern_file=*) patterns=${a#*=} ;;
    //*) [ -n "$target" ] || target=$a ;;
  esac
  [ "$prev" = --requested ] && requested=$a
  prev=$a
done
status() { if [ -f "$rec/fail" ] && grep -qx "$1" "$rec/fail"; then echo FAILED; else echo PASSED; fi; }
case "$cmd:$target" in
  run://tools/bazelci/cmd/ci-executed)
    echo "ci-executed" >> "$rec/$arch.order"
    if [ -z "$cfg" ] || [ ! -f "$cfg" ]; then echo "fake bazel: ~/.bazelrc names no downloader config" >&2; exit 2; fi
    if grep -q '^block ' "$cfg"; then echo "ERROR: Download from https://upstream.example.com/module.tar.gz failed: the downloader config blocks it" >&2; exit 1; fi
    echo '{"Files":[],"Data":[],"Tools":[]}' ;;
  run://tools/bazelci/cmd/bazel-cache)
    case " $* " in *" keys "*)
      echo "keys" >> "$rec/$arch.order"
      printf '{"//a:a_test":"%s"}\n' "$(printf 'a%.0s' $(seq 64))"
      exit 0 ;;
    esac
    echo "verdict" >> "$rec/$arch.order"
    outcome=PASS; [ -f "$rec/fail" ] && outcome=FAIL
    printf '{"outcome":"%s","complete":true,"reasons":[],"targets":[' "$outcome"
    sep=
    while read -r l; do
      s=$(status "$l"); o=PASS; [ "$s" = PASSED ] || o=FAIL
      printf '%s{"label":"%s","outcome":"%s","complete":true,"reasons":[],"status":"%s"}' "$sep" "$l" "$o" "$s"; sep=,
    done < "$requested"
    printf ']}\n' ;;
  run://packages/envoy/cmd/merge-bot-check)
    echo "untouched" >> "$rec/$arch.order" ;;
  test:*)
    mkdir -p "$(dirname "$bep")"
    : > "$bep"
    if [ -f "$rec/hang" ]; then
      trap 'kill $! 2>/dev/null; exit 8' INT
      # An action Bazel completes in its own process, with no executor: no sign of progress.
      printf '{"id":{"actionCompleted":{"primaryOutput":"bazel-out/k8-fastbuild/bin/c/c_test.repo_mapping","label":"//c:c_test"}},"action":{"success":true,"type":"RepoMappingManifest"}}\n' >> "$bep"
      echo "hang" >> "$rec/$arch.order"
      sleep 600 >/dev/null 2>&1 &
      wait
    fi
    if [ -n "$patterns" ]; then
      echo "tests" >> "$rec/$arch.order"
      labels=$(cat "$patterns")
      if [ -f "$rec/actions" ]; then
        printf '{"id":{"testResult":{"label":"//c:c_test"}},"testResult":{"executionInfo":{"cachedRemotely":true}}}\n' >> "$bep"
        touch "$rec/cached"
      fi
      if [ -f "$rec/test-sleep" ]; then
        sleep "$(cat "$rec/test-sleep")"
      fi
      if [ -f "$rec/together" ]; then
        touch "$rec/$arch.testing"
        other=arm64; [ "$arch" = arm64 ] && other=x86_64
        n=0
        while [ ! -f "$rec/$other.testing" ] && [ $n -lt 300 ]; do sleep 0.1; n=$((n+1)); done
        if [ -f "$rec/$other.testing" ]; then echo "beside $other" >> "$rec/$arch.order"; else echo "alone" >> "$rec/$arch.order"; fi
      fi
    else
      echo "test $target" >> "$rec/$arch.order"
      labels=$target
    fi
    exit=0
    for l in $labels; do
      s=$(status "$l"); [ "$s" = PASSED ] || exit=3
      # Each result's test.log and test.xml under the output base's testlogs, named by file://
      # in the build events, as Bazel writes them with --nobuild_event_json_file_path_conversion.
      pkg=${l#//}; pkg=${pkg%%:*}; name=${l##*:}
      logs="$ob/execroot/_main/bazel-out/k8-fastbuild/testlogs/$pkg/$name"
      mkdir -p "$logs"
      echo "$l $s" > "$logs/test.log"
      echo "<testsuites name=\"$l\"/>" > "$logs/test.xml"
      printf '{"id":{"testResult":{"label":"%s"}},"testResult":{"status":"%s","testActionOutput":[{"name":"test.log","uri":"file://%s/test.log"},{"name":"test.xml","uri":"file://%s/test.xml"}]}}\n{"id":{"testSummary":{"label":"%s"}},"testSummary":{"overallStatus":"%s"}}\n' "$l" "$s" "$logs" "$logs" "$l" "$s" >> "$bep"
    done
    if [ -n "$patterns" ] && [ -f "$rec/hang-after-results" ]; then
      trap 'kill $! 2>/dev/null; exit 8' INT
      echo "hang" >> "$rec/$arch.order"
      sleep 600 >/dev/null 2>&1 &
      wait
    fi
    exit $exit ;;
  query:)
    # go-tests.sh's query: each label of its set, as a go_test rule.
    qf=; for a; do case "$a" in --query_file=*) qf=${a#*=} ;; esac; done
    echo "go-tests" >> "$rec/$arch.order"
    for l in $(grep -o '"//[^"]*"' "$qf" | tr -d '"'); do
      printf '{"type":"RULE","rule":{"name":"%s","ruleClass":"go_test","attribute":[]}}\n' "$l"
    done ;;
  *)
    echo "fake bazel: no case for $cmd $target" >&2
    exit 2 ;;
esac
`

// fakeScript records its arguments in its architecture's order, as the step that runs it.
const fakeScript = `#!/bin/sh
rec='@REC@'
arch=x86_64; [ "$GITHUB_JOB" = test-arm64 ] && arch=arm64
echo "@NAME@ $*" >> "$rec/$arch.order"
`

const fakeTargets = fakeScript + `out=; prev=
for a; do [ "$prev" = --out ] && out=$a; prev=$a; done
if [ -f "$rec/selection.json" ]; then
  sed "s/@SHA@/$GITHUB_SHA/" "$rec/selection.json" > "$out/selection.json"
else
  cat > "$out/selection.json" <<EOF
{"complete": true, "route": "group", "head_sha": "$GITHUB_SHA", "legs": {
  "test-arm64": {"1": {"labels": ["//a:a_test"], "docker": true}},
  "test-x86_64": {"1": {"labels": ["//b:b_test", "//b:b2_test"], "docker": false}},
  "test-browser": {"1": {"labels": ["//c:c_test"], "docker": false}}}}
EOF
fi
echo '{"targets": [{"label": "//c:c_test", "lane": "full", "shard": 1}]}' > "$out/browser-expected.json"
`

const fakeFailedTargets = fakeScript + `mkdir -p "$RUNNER_TEMP/leg-failed"
echo '{"version": 2, "targets": []}' > "$RUNNER_TEMP/leg-failed/failed-targets.json"
`

const fakeGraphChecks = fakeScript + `[ -f "$rec/graph-checks.exit" ] && exit "$(cat "$rec/graph-checks.exit")"
exit 0
`

// runFixture is an origin of fake scripts and the real base script, a fake bazel and a fake bun,
// all recording into rec, and an operator's file that names a fake executor service.
type runFixture struct {
	origin origin
	rec    string
	bazel  string
	path   string
}

func newRunFixture(t *testing.T) runFixture {
	t.Helper()
	rec := t.TempDir()
	fill := func(body, name string) string {
		return strings.NewReplacer("@REC@", rec, "@NAME@", name).Replace(body)
	}
	o := newOrigin(t, map[string]string{
		".bazelversion": testBazelVersion + "\n",
		".github/scripts/edited-migrations-base.sh": script(t, ".github/scripts/edited-migrations-base.sh"),
		downloaderScript:                        script(t, downloaderScript),
		".github/scripts/go-tests.sh":           script(t, ".github/scripts/go-tests.sh"),
		".github/scripts/ci-targets/targets.py": fill(fakeTargets, "targets.py"),
		".github/scripts/leg-evidence.sh":       fill(fakeScript, "leg-evidence"),
		".github/scripts/leg-failed-targets.sh": fill(fakeFailedTargets, "failed-targets"),
		".github/scripts/graph-checks.sh":       fill(fakeGraphChecks, "graph-checks"),
	}, 3)
	bin := t.TempDir()
	bazel := filepath.Join(bin, "bazel")
	if err := testexec.WriteFile(bazel, []byte(fill(fakeBazel, "")), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(filepath.Join(bin, "bun"), []byte(fill(fakeScript, "bun")), 0o755); err != nil {
		t.Fatal(err)
	}
	f := runFixture{origin: o, rec: rec, bazel: bazel, path: bin + ":" + os.Getenv("PATH")}
	f.useREAPI(t, serveREAPI(t, healthyREAPI()))
	return f
}

// useREAPI writes the operator's file the fixture's runners read: the executor service at
// address, over plain gRPC, the executor's identities, and extra lines.
func (f runFixture) useREAPI(t *testing.T, address string, extra ...string) {
	t.Helper()
	lines := append([]string{
		"build:remote --remote_executor=grpc://" + address + " --remote_instance_name=legion",
		"test:remote --test_env=LEGION_RUNNER_TOOLS=tools-1 --test_env=LEGION_SERVICE_IMAGES=images-1",
	}, extra...)
	if err := os.WriteFile(filepath.Join(f.rec, "operator.bazelrc"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f runFixture) runner(t *testing.T, arch string, exclude ...string) *Runner {
	t.Helper()
	s := testSettings(t, f.origin, f.bazel)
	s.Arch, s.Path, s.ExcludeTags, s.Bazelrc = arch, f.path, exclude, filepath.Join(f.rec, "operator.bazelrc")
	return openRunner(t, s)
}

func (f runFixture) read(t *testing.T, name string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.rec, name))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return slices.DeleteFunc(strings.Split(string(data), "\n"), func(s string) bool { return s == "" })
}

// steps is each line of an architecture's order, its first word alone.
func (f runFixture) steps(t *testing.T, arch string) []string {
	var out []string
	for _, line := range f.read(t, arch+".order") {
		out = append(out, strings.Fields(line)[0])
	}
	return out
}

// testCommand is the arguments of an architecture's one bazel test of its part.
func (f runFixture) testCommand(t *testing.T, arch string) (startup, args []string) {
	t.Helper()
	for _, line := range f.read(t, arch+".bazel") {
		before, after, _ := strings.Cut(line, "|")
		if strings.HasPrefix(after, "test ") && strings.Contains(after, "--target_pattern_file=") {
			return strings.Fields(before), strings.Fields(after)
		}
	}
	t.Fatalf("%s ran no bazel test of its part", arch)
	return nil, nil
}

func start(t *testing.T, r *Runner, req Request) Result {
	t.Helper()
	if _, _, err := r.Start(req); err != nil {
		t.Fatal(err)
	}
	r.wait(req.Run)
	result, ok := r.Result(req.Run)
	if !ok {
		t.Fatalf("no result of run %s", req.Run)
	}
	return result
}

// Each architecture's runner runs its part of the selection in one fixed checkout and output base
// on its volume, with the operator's file and its own platform, the base the script printed, its
// build events and compact execution log, and the exclude tags as tag filters; the inventory's
// steps in the table's order; the two architectures' tests at once; and, over two runs in a row,
// each architecture's Bazel server starts once.
func TestEachArchitectureRunsItsPartInOrderOnOneWarmServer(t *testing.T) {
	f := newRunFixture(t)
	if err := os.WriteFile(filepath.Join(f.rec, "together"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	runners := map[string]*Runner{"arm64": f.runner(t, "arm64"), "x86_64": f.runner(t, "x86_64", "external", "requires-docker")}
	main := f.origin.tip(t, "main")
	first := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	results := map[string]Result{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for arch, r := range runners {
		wg.Go(func() {
			result := start(t, r, testRequest("first-"+arch, "automation/merge-bot-run", stagingA, 1, first, main))
			mu.Lock()
			results[arch] = result
			mu.Unlock()
		})
	}
	wg.Wait()

	parts := map[string]string{"arm64": "//a:a_test\n", "x86_64": "//b:b2_test\n//b:b_test\n//c:c_test\n"}
	for arch, r := range runners {
		run := filepath.Join(r.archDir("work"), "first-"+arch)
		startup, args := f.testCommand(t, arch)
		if want := []string{"--output_base=" + filepath.Join(r.s.Workdir, arch, "output_base"), "--bazelrc=" + r.s.Bazelrc}; !slices.Equal(startup, want) {
			t.Errorf("%s: startup options %q, want %q", arch, startup, want)
		}
		platform := "//bazel/remote:linux_" + arch
		want := []string{"test", "--config=ci", "--config=remote", "--platforms=" + platform, "--extra_execution_platforms=" + platform,
			"--test_env=LEGION_BASE_SHA=" + main, "--build_event_json_file=" + filepath.Join(run, "leg", "ordinary", "bep.json"),
			"--execution_log_compact_file=" + filepath.Join(run, "leg", "ordinary", "exec.log.zst"), "--target_pattern_file=" + filepath.Join(run, "leg", "part.txt")}
		if arch == "x86_64" {
			want = append(want, "--test_tag_filters=-external,-requires-docker")
		}
		for _, arg := range want {
			if !slices.Contains(args, arg) {
				t.Errorf("%s: bazel test lacks %s: %q", arch, arg, args)
			}
		}
		if arch == "arm64" && slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--test_tag_filters") }) {
			t.Errorf("arm64, with no exclude tags, filters tags: %q", args)
		}
		if data, err := os.ReadFile(filepath.Join(run, "leg", "part.txt")); err != nil || string(data) != parts[arch] {
			t.Errorf("%s: its part is %q (%v), want %q", arch, data, err, parts[arch])
		}
	}
	for arch, want := range map[string][]string{
		"arm64":  {"ci-executed", "targets.py", "test", "test", "go-tests", "leg-evidence", "tests", "beside", "leg-evidence", "verdict", "keys", "graph-checks"},
		"x86_64": {"ci-executed", "targets.py", "test", "go-tests", "leg-evidence", "tests", "beside", "leg-evidence", "verdict", "keys", "bun"},
	} {
		if got := f.steps(t, arch); !slices.Equal(got, want) {
			t.Errorf("%s ran %q, want %q; its checks: %+v", arch, got, want, results[arch].Checks)
		}
	}
	if order := f.read(t, "arm64.order"); !strings.Contains(order[2], DockerCanary) || !strings.Contains(order[3], PostgresContract) {
		t.Errorf("arm64's checks before its part are %q, want the canary, then the Postgres contract", order[2:4])
	}
	if r := results["arm64"]; r.Verdict != Green || r.Reason != "" || !r.ServerRestarted["arm64"] {
		t.Errorf("arm64's first run is %s %q (server restarted %v), want green with its server started", r.Verdict, r.Reason, r.ServerRestarted)
	}
	if r := results["x86_64"]; r.Verdict != Red || r.Reason != "missing_check:prepare" {
		t.Errorf("x86_64's first run, with tests left out, is %s %q, want red missing_check:prepare", r.Verdict, r.Reason)
	}
	if !slices.ContainsFunc(results["arm64"].Targets, func(t TargetResult) bool {
		return t.Label == "//a:a_test" && t.Arch == "arm64" && t.Status == "PASSED"
	}) {
		t.Errorf("arm64's targets %v lack //a:a_test PASSED", results["arm64"].Targets)
	}

	second := f.origin.commit(t, "automation/merge-bot-run/"+stagingC+"/1", first, map[string]string{"c.txt": "c\n"})
	for arch, r := range runners {
		result := start(t, r, testRequest("second-"+arch, "automation/merge-bot-run", stagingC, 1, second, first))
		if result.ServerRestarted[arch] {
			t.Errorf("%s: the second run restarted the Bazel server", arch)
		}
		if starts := f.read(t, arch+".server-starts"); len(starts) != 1 {
			t.Errorf("%s: its Bazel server started %d times over two runs: %q", arch, len(starts), starts)
		}
		var workspaces []string
		for _, line := range f.read(t, arch+".bazel") {
			if _, after, _ := strings.Cut(line, "|"); strings.Contains(after, "--workspace") {
				workspaces = append(workspaces, strings.Fields(after)[len(strings.Fields(after))-1])
			}
		}
		if len(workspaces) != 2 || workspaces[0] != r.checkoutDir() || workspaces[1] != r.checkoutDir() {
			t.Errorf("%s: the two runs' checkouts are %q, want both %s", arch, workspaces, r.checkoutDir())
		}
	}
}

// A failed test keeps the failed-target file and the untouched judgment after the verdict, in the
// table's order, and the run is red on its verdict.
func TestAFailedTestRunsTheEvidenceStepsInOrder(t *testing.T) {
	f := newRunFixture(t)
	if err := os.WriteFile(filepath.Join(f.rec, "fail"), []byte("//a:a_test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := f.runner(t, "arm64")
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	result := start(t, r, testRequest("red", "automation/merge-bot-run", stagingA, 1, staged, main))
	if want := []string{"ci-executed", "targets.py", "test", "test", "go-tests", "leg-evidence", "tests", "leg-evidence", "verdict", "keys", "failed-targets", "graph-checks", "untouched"}; !slices.Equal(f.steps(t, "arm64"), want) {
		t.Errorf("arm64 ran %q, want %q", f.steps(t, "arm64"), want)
	}
	if result.Verdict != Red || result.Reason != "verdict" || result.ExitCodes["arm64/tests"] != 3 {
		t.Errorf("the run is %s %q with test exit %d, want red verdict and exit 3", result.Verdict, result.Reason, result.ExitCodes["arm64/tests"])
	}
	untouched := filepath.Join(r.archDir("work"), "red", "untouched.json")
	if data, err := os.ReadFile(untouched); err != nil || !strings.Contains(string(data), `"name":"Judge this leg","status":"completed"`) {
		t.Errorf("the untouched record %s is %s (%v), want the leg's verdict step", untouched, data, err)
	}
}

// The run's Bazel reads the downloader config that the tree's own setup-bazel home-rc.sh writes,
// at one path from run to run: a block rule planted in that script's output fails the selection's
// fetch, red: selection, and the same tree without it passes; every Bazel command read the config.
func TestTheTreesDownloaderConfigHoldsTheRunsFetches(t *testing.T) {
	f := newRunFixture(t)
	r := f.runner(t, "arm64")
	main := f.origin.tip(t, "main")
	planted := strings.Replace(script(t, downloaderScript), "cat > \"$config\" << 'CFG'\n", "cat > \"$config\" << 'CFG'\nblock upstream.example.com\n", 1)
	if planted == script(t, downloaderScript) {
		t.Fatalf("%s writes no heredoc config to plant a block rule in", downloaderScript)
	}
	blocked := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{downloaderScript: planted})
	result := start(t, r, testRequest("blocked", "automation/merge-bot-run", stagingA, 1, blocked, main))
	config := filepath.Join(r.archDir("home"), "bazel-downloader.cfg")
	detail := map[string]string{}
	for _, c := range result.Checks {
		detail[c.ID] = string(c.Outcome) + " " + c.Detail
	}
	if result.Verdict != Red || result.Reason != "selection" || !strings.Contains(detail["selection"], "the downloader config blocks it") {
		t.Fatalf("the run with a planted block rule is %s %q (selection: %s), want red selection on the blocked fetch", result.Verdict, result.Reason, detail["selection"])
	}
	if detail["downloader"] != "passed "+config {
		t.Fatalf("the downloader check is %q, want passed with %s", detail["downloader"], config)
	}
	open := f.origin.commit(t, "automation/merge-bot-run/"+stagingC+"/1", main, map[string]string{"a.txt": "a\n"})
	if result := start(t, r, testRequest("open", "automation/merge-bot-run", stagingC, 1, open, main)); slices.ContainsFunc(result.Checks, func(c CheckResult) bool { return c.ID == "selection" && c.Outcome != Passed }) {
		t.Fatalf("the same tree without the block rule failed its selection: %+v", result.Checks)
	}
	lines := f.read(t, "arm64.downloader")
	if len(lines) == 0 {
		t.Fatal("no Bazel command of the runs recorded a downloader config")
	}
	for _, line := range lines {
		if _, read, _ := strings.Cut(line, "|"); read != config {
			t.Errorf("a Bazel command read the downloader config %q, want %s: %s", read, config, line)
		}
	}
}

// A staging whose .bazelrc names a remote executor is red: validate, and leaves main's tree in the
// checkout, so the runner starts again; a main that names one still stops it at its next start.
func TestAStagingThatNamesAnExecutorDoesNotStopTheRunner(t *testing.T) {
	f := newRunFixture(t)
	r := f.runner(t, "arm64")
	main := f.origin.tip(t, "main")
	executor := map[string]string{".bazelrc": "build:remote --remote_executor=grpcs://executor.example.invalid\n"}
	named := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, executor)
	if result := start(t, r, testRequest("named", "automation/merge-bot-run", stagingA, 1, named, main)); result.Verdict != Red || result.Reason != "validate" {
		t.Fatalf("the staging that names an executor is %s %q, want red validate", result.Verdict, result.Reason)
	}
	r.Close()
	again, err := Open(r.s)
	if err != nil {
		t.Fatalf("the runner refused to start after a staging that names an executor: %v", err)
	}
	namedMain := f.origin.commit(t, "main", main, executor)
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingC+"/1", namedMain, map[string]string{"a.txt": "a\n"})
	if result := start(t, again, testRequest("on-named-main", "automation/merge-bot-run", stagingC, 1, staged, namedMain)); result.Verdict != Red || result.Reason != "validate" {
		t.Fatalf("the staging on a main that names an executor is %s %q, want red validate", result.Verdict, result.Reason)
	}
	again.Close()
	if _, err := Open(r.s); err == nil || !strings.Contains(err.Error(), "names a remote executor") {
		t.Fatalf("the runner started on a main that names an executor: %v", err)
	}
}

// A run its bound cuts while its test command runs keeps each result the command wrote: a failure
// it saw stays among its targets.
func TestACutRunKeepsTheFailuresItSaw(t *testing.T) {
	f := newRunFixture(t)
	for name, content := range map[string]string{"fail": "//a:a_test\n", "hang-after-results": ""} {
		if err := os.WriteFile(filepath.Join(f.rec, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := f.runner(t, "arm64")
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	req := testRequest("cut", "automation/merge-bot-run", stagingA, 1, staged, main)
	if _, _, err := r.Start(req); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Minute)
	for !slices.Contains(f.steps(t, "arm64"), "hang") {
		if time.Now().After(deadline) {
			t.Fatalf("the run's test command never wrote its results: %q", f.steps(t, "arm64"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := r.Cancel(req.Run); err != nil {
		t.Fatal(err)
	}
	r.wait(req.Run)
	result, _ := r.Result(req.Run)
	if result.Verdict != Unavailable || result.Reason != "cancelled" {
		t.Fatalf("the cut run is %s %q, want unavailable cancelled", result.Verdict, result.Reason)
	}
	if !slices.ContainsFunc(result.Targets, func(t TargetResult) bool {
		return t.Label == "//a:a_test" && t.Arch == "arm64" && t.Status == "FAILED"
	}) {
		t.Fatalf("the cut run's targets %+v lack the failure it saw, //a:a_test FAILED", result.Targets)
	}
}

// A graph check that fails makes the run red: graph-checks.
func TestAFailedGraphCheckIsRed(t *testing.T) {
	f := newRunFixture(t)
	if err := os.WriteFile(filepath.Join(f.rec, "graph-checks.exit"), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := f.runner(t, "arm64")
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	if result := start(t, r, testRequest("graph", "automation/merge-bot-run", stagingA, 1, staged, main)); result.Verdict != Red || result.Reason != "graph-checks" {
		t.Fatalf("the run is %s %q, want red graph-checks", result.Verdict, result.Reason)
	}
}

// A run past its bound is cut and unavailable: run_bound.
func TestARunPastItsBoundIsUnavailable(t *testing.T) {
	f := newRunFixture(t)
	r := f.runner(t, "arm64")
	r.s.RunBound = time.Nanosecond
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	if result := start(t, r, testRequest("bound", "automation/merge-bot-run", stagingA, 1, staged, main)); result.Verdict != Unavailable || result.Reason != "run_bound" {
		t.Fatalf("the run is %s %q, want unavailable run_bound", result.Verdict, result.Reason)
	}
}

// A cancel interrupts the run's Bazel command, and the run ends unavailable: cancelled, freeing
// the runner for the next run.
func TestACancelledRunEndsUnavailable(t *testing.T) {
	f := newRunFixture(t)
	if err := os.WriteFile(filepath.Join(f.rec, "hang"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := f.runner(t, "arm64")
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	req := testRequest("cancelled", "automation/merge-bot-run", stagingA, 1, staged, main)
	if _, _, err := r.Start(req); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Minute)
	for !slices.Contains(f.steps(t, "arm64"), "hang") {
		if time.Now().After(deadline) {
			t.Fatalf("the run reached no bazel test: %q", f.steps(t, "arm64"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := r.Cancel(req.Run); err != nil {
		t.Fatal(err)
	}
	r.wait(req.Run)
	result, _ := r.Result(req.Run)
	if result.Verdict != Unavailable || result.Reason != "cancelled" || result.ExitCodes["arm64/ci-step"] != 8 {
		t.Fatalf("the cancelled run is %s %q with exits %v, want unavailable cancelled and Bazel's interrupted exit 8", result.Verdict, result.Reason, result.ExitCodes)
	}
	if err := os.Remove(filepath.Join(f.rec, "hang")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Start(testRequest("next", "automation/merge-bot-run", stagingA, 1, staged, main)); err != nil {
		t.Fatalf("the runner refused the next run after a cancel: %v", err)
	}
	r.wait("next")
}

// Close, as the process stops, interrupts the run in flight, which ends unavailable: runner_lost
// with its record written before Close returns, and refuses every later start.
func TestCloseEndsTheRunInFlightAsLost(t *testing.T) {
	f := newRunFixture(t)
	if err := os.WriteFile(filepath.Join(f.rec, "hang"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := f.runner(t, "arm64")
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	req := testRequest("stopped", "automation/merge-bot-run", stagingA, 1, staged, main)
	if _, _, err := r.Start(req); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Minute)
	for !slices.Contains(f.steps(t, "arm64"), "hang") {
		if time.Now().After(deadline) {
			t.Fatalf("the run reached no bazel test: %q", f.steps(t, "arm64"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	r.Close()
	record, err := r.load(req.Run)
	if err != nil || record.Result.State != StateFinished || record.Result.Verdict != Unavailable || record.Result.Reason != "runner_lost" {
		t.Fatalf("after Close the run's record is %+v (%v), want finished unavailable runner_lost", record, err)
	}
	var refusal *APIError
	if _, _, err := r.Start(testRequest("after", "automation/merge-bot-run", stagingA, 1, staged, main)); !errors.As(err, &refusal) || refusal.Code != CodeStopping {
		t.Fatalf("a start after Close answered %v, want %s", err, CodeStopping)
	}
}

// A cancel interrupts Bazel's client and every process it started: a child that holds the
// command's output open ends with it, so the run ends at once, not when the child would.
func TestACancelInterruptsBazelsWholeProcessGroup(t *testing.T) {
	f := newRunFixture(t)
	if err := os.WriteFile(filepath.Join(f.rec, "test-sleep"), []byte("60"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := f.runner(t, "arm64")
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	req := testRequest("grouped", "automation/merge-bot-run", stagingA, 1, staged, main)
	if _, _, err := r.Start(req); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Minute)
	for !slices.Contains(f.steps(t, "arm64"), "tests") {
		if time.Now().After(deadline) {
			t.Fatalf("the run reached no test command: %q", f.steps(t, "arm64"))
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancelled := time.Now()
	if _, err := r.Cancel(req.Run); err != nil {
		t.Fatal(err)
	}
	r.wait(req.Run)
	if took := time.Since(cancelled); took > 10*time.Second {
		t.Fatalf("the cancelled run ended %s after its cancel, want within 10s: the test command's child kept it waiting", took)
	}
	if result, _ := r.Result(req.Run); result.Verdict != Unavailable || result.Reason != "cancelled" {
		t.Fatalf("the run is %s %q, want unavailable cancelled", result.Verdict, result.Reason)
	}
}

// The runner refuses to start when the seeded Bazel is not the pinned bytes, and every Bazel
// command of a run reads that home and that digest, so no command downloads a Bazel of its own.
func TestAMismatchedBazelRefusesTheStartAndEachCommandReadsThePin(t *testing.T) {
	f := newRunFixture(t)
	r := f.runner(t, "arm64")
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	start(t, r, testRequest("pinned", "automation/merge-bot-run", stagingA, 1, staged, main))
	lines := f.read(t, "arm64.environment")
	if len(lines) == 0 {
		t.Fatal("no Bazel command of the run recorded its bazelisk environment")
	}
	for _, line := range lines {
		if line != "BAZELISK_HOME="+r.s.BazeliskHome+" BAZELISK_VERIFY_SHA256="+r.s.BazelDigest {
			t.Errorf("a Bazel command read %q, want the seeded home and the pinned digest", line)
		}
	}
	// The same home with other bytes under the pinned digest: the runner refuses to start.
	if err := os.WriteFile(SeededBazel(r.s.BazeliskHome, r.s.BazelDigest), []byte("another Bazel\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(r.s); err == nil || !strings.Contains(err.Error(), "and this runner's pin is "+r.s.BazelDigest) {
		t.Fatalf("a runner on a Bazel that is not the pinned bytes started: %v", err)
	}
	if err := os.Remove(SeededBazel(r.s.BazeliskHome, r.s.BazelDigest)); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(r.s); err == nil || !strings.Contains(err.Error(), "the pinned Bazel is not in the bazelisk home") {
		t.Fatalf("a runner with no seeded Bazel started: %v", err)
	}
}

// A staging whose .bazelversion is not the version of the Bazel the image seeded ends unavailable
// before its first Bazel command, naming both versions: bazelisk would fetch the tree's version,
// which BAZELISK_VERIFY_SHA256 refuses, so a Bazel bump would otherwise read as the staging's own
// failure until the runner's image moves to it.
func TestAStagingOnAnotherBazelIsUnavailableAndRunsNoBazel(t *testing.T) {
	f := newRunFixture(t)
	r := f.runner(t, "arm64")
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{".bazelversion": "8.8.0\n"})
	result := start(t, r, testRequest("bumped", "automation/merge-bot-run", stagingA, 1, staged, main))
	if result.Verdict != Unavailable || result.Reason != "bazel_version" {
		t.Fatalf("the run on another Bazel is %s %q, want unavailable bazel_version", result.Verdict, result.Reason)
	}
	want := "the tree's .bazelversion is 8.8.0, and this runner's seeded Bazel is " + testBazelVersion
	if !slices.ContainsFunc(result.Checks, func(c CheckResult) bool { return c.ID == "runner" && c.Detail == want }) {
		t.Errorf("the result's checks %+v do not say %q", result.Checks, want)
	}
	if ran := f.read(t, "arm64.bazel"); len(ran) != 0 {
		t.Errorf("the run on another Bazel ran Bazel commands: %q", ran)
	}
}
