package runnerserver

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

// fakeBazel is a Bazel client that records each command, keeps a server process per output base
// that starts again only where it is gone or the startup options other than --bazelrc change,
// answers the commands a run makes, and, where the test asks, holds each architecture's test
// command until the other architecture's has started. As Bazel, a server discards its analysis
// cache when a command's options change; this one refuses such a command on the staging client,
// where none may, and refuses everywhere a --test_env of LEGION_BASE_SHA, which puts the base into
// every test's key.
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
if [ ! -f "$ob/server/server.pid.txt" ] || ! kill -0 "$(cat "$ob/server/server.pid.txt")" 2>/dev/null || [ "$(cat "$ob/server/startup")" != "$key" ]; then
  echo "$ob" >> "$rec/$arch.server-starts"
  sleep 3600 </dev/null >/dev/null 2>&1 &
  echo $! > "$ob/server/server.pid.txt"
  echo $! >> "$rec/servers"
  echo "$key" > "$ob/server/startup"
  rm -f "$ob/server/options"
fi
# The options a server's analysis cache is kept under: each but the run's own files, the tag
# filters (Bazel applies them to the targets it loads) and the targets.
options=$(for a in "$cmd" "$@"; do case "$a" in --build_event_json_file=*|--execution_log_compact_file=*|--profile=*|--target_pattern_file=*|--test_tag_filters=*|//*) ;; *) printf '%s ' "$a" ;; esac; done)
case " $options" in *" --test_env=LEGION_BASE_SHA"*)
  echo "fake bazel: --test_env=LEGION_BASE_SHA puts the base into every test's key" >&2; exit 2 ;;
esac
case "$ob" in */ob/staging)
  if [ -f "$ob/server/options" ] && [ "$(cat "$ob/server/options")" != "$options" ]; then
    echo "fake bazel: the options changed on the staging client, discarding analysis cache: $(cat "$ob/server/options")-> $options" >&2; exit 2
  fi
  echo "$options" > "$ob/server/options" ;;
esac
# The downloader config the home's ~/.bazelrc names, as Bazel reads it from $HOME; each command
# records the one it read, and a fetch (the selection's) fails where a block rule holds.
cfg=$(sed -n 's/^common --downloader_config=//p' "$HOME/.bazelrc" 2>/dev/null | tail -n 1)
echo "$cmd ${1:-}|$cfg" >> "$rec/$arch.downloader"
bep=; patterns=; target=; requested=; execlog=; keysdir=; prev=
for a; do
  case "$a" in
    --build_event_json_file=*) bep=${a#*=} ;;
    --target_pattern_file=*) patterns=${a#*=} ;;
    --execution_log_compact_file=*) execlog=${a#*=} ;;
    //*) [ -n "$target" ] || target=$a ;;
  esac
  [ "$prev" = --requested ] && requested=$a
  [ "$prev" = test-keys ] && keysdir=$a
  prev=$a
done
# Bazel writes the build's started event first in each build event file.
if [ -n "$bep" ]; then
  mkdir -p "$(dirname "$bep")"
  printf '{"id":{"started":{}},"started":{"uuid":"fake-%s","command":"%s"}}\n' "$$" "$cmd" > "$bep"
fi
[ -z "$execlog" ] || : > "$execlog"
status() { if [ -f "$rec/fail" ] && grep -qx "$1" "$rec/fail"; then echo FAILED; else echo PASSED; fi; }
case "$cmd:$target" in
  run://tools/bazelci/cmd/ci-executed)
    echo "ci-executed" >> "$rec/$arch.order"
    if [ -z "$cfg" ] || [ ! -f "$cfg" ]; then echo "fake bazel: ~/.bazelrc names no downloader config" >&2; exit 2; fi
    if grep -q '^block ' "$cfg"; then echo "ERROR: Download from https://upstream.example.com/module.tar.gz failed: the downloader config blocks it" >&2; exit 1; fi
    echo '{"Files":[],"Data":[],"Tools":[]}' ;;
  run://tools/bazelci/cmd/bazel-cache)
    # test-keys: each test result of the invocation's build events with this run's key, or, for
    # one the client's own cache served (cachedLocally), no key and logged false.
    if [ -n "$keysdir" ]; then
      if [ ! -f "$keysdir/execution-log.binpb.zst" ]; then echo "fake bazel-cache: $keysdir holds no execution-log.binpb.zst" >&2; exit 1; fi
      printf '{"targets":['
      sep=
      for l in $(sed -n 's/^{"id":{"testResult":{"label":"\([^"]*\)".*/\1/p' "$keysdir/bep.json" | sort -u); do
        if grep -q "^{\"id\":{\"testResult\":{\"label\":\"$l\"}},\"testResult\":{[^}]*\"cachedLocally\":true" "$keysdir/bep.json"; then
          printf '%s{"label":"%s","keys":[],"logged":false}' "$sep" "$l"
        else
          printf '%s{"label":"%s","keys":["key-%s-%s"],"logged":true}' "$sep" "$l" "$l" "$GITHUB_RUN_ID"
        fi
        sep=,
      done
      printf ']}\n'
      exit 0
    fi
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
      env | sort > "$rec/$arch.test.env"
      labels=$(cat "$patterns")
      case "$ob" in */ob/staging)
        if [ -f "$rec/block-staging" ]; then
          echo "blocked" >> "$rec/$arch.order"
          while [ ! -f "$rec/unblock" ]; do sleep 0.05; done
        fi ;;
      esac
      if [ -f "$rec/actions" ]; then
        printf '{"id":{"testResult":{"label":"//c:c_test"}},"testResult":{"executionInfo":{"cachedRemotely":true}}}\n' >> "$bep"
        touch "$rec/cached"
      fi
      if [ -f "$rec/hold" ]; then
        # Hold until the start signal's watch ends (at most 60 s), and record whether it ended.
        n=0
        while [ ! -f "$rec/watch-ended" ] && [ $n -lt 600 ]; do sleep 0.1; n=$((n+1)); done
        if [ -f "$rec/watch-ended" ]; then echo "watched" >> "$rec/$arch.order"; else echo "unwatched" >> "$rec/$arch.order"; fi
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
      served=false; [ -f "$rec/served" ] && grep -qx "$l" "$rec/served" && served=true
      printf '{"id":{"testResult":{"label":"%s"}},"testResult":{"status":"%s","cachedLocally":%s}}\n{"id":{"testSummary":{"label":"%s"}},"testSummary":{"overallStatus":"%s"}}\n' "$l" "$s" "$served" "$l" "$s" >> "$bep"
    done
    # A staging's code can leave a link where a check's build events belong, to a file outside
    # the run's directory: here for the check the plant file names.
    if [ -z "$patterns" ] && [ -f "$rec/plant" ] && grep -qx "$target" "$rec/plant"; then
      mv "$bep" "$rec/outside-bep.json"
      ln -s "$rec/outside-bep.json" "$bep"
    fi
    if [ -n "$patterns" ] && [ -f "$rec/hang-after-results" ]; then
      trap 'kill $! 2>/dev/null; exit 8' INT
      echo "hang" >> "$rec/$arch.order"
      sleep 600 >/dev/null 2>&1 &
      wait
    fi
    exit $exit ;;
  info:*) ;;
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

// fakeEvidence records the environment a table's script runs in and the home and temporary
// directory it has, and, where the test asks, leaves a process behind, leaves files in the checkout
// that git does not track or ignores, and tries once each thing the staging user may or may not
// do, recording whether it could.
const fakeEvidence = fakeScript + `env | sort > "$rec/$arch.script.env"
echo "$HOME $TMPDIR" >> "$rec/$arch.homes"
touch "$HOME/left" "$TMPDIR/left"
if [ -f "$rec/orphan" ]; then
  sleep 600 </dev/null >/dev/null 2>&1 &
  echo $! >> "$rec/orphans"
fi
if [ -f "$rec/litter" ]; then
  echo untracked > "$GITHUB_WORKSPACE/untracked.txt"
  mkdir -p "$GITHUB_WORKSPACE/ignored"
  echo ignored > "$GITHUB_WORKSPACE/ignored/file.txt"
fi
if [ -f "$rec/attempt" ] && [ ! -f "$rec/attempts" ]; then
  try() { what=$1; shift; if "$@" >/dev/null 2>&1; then echo "$what ok" >> "$rec/attempts"; else echo "$what refused" >> "$rec/attempts"; fi; }
  wd=$(dirname "$(dirname "$GITHUB_WORKSPACE")")
  try credential cat "$(cat "$rec/credential-path")"
  try records ls "$wd/runs"
  try git-config sh -c 'echo "[core]" >> "$GITHUB_WORKSPACE/.git/config"'
  try git-move mv "$GITHUB_WORKSPACE/.git" "$GITHUB_WORKSPACE/.git-moved"
  try tools sh -c 'echo "exit 0" >> "$(dirname "$BAZEL")/bazel-staging"'
  try worktree touch "$GITHUB_WORKSPACE/written-by-the-staging-user"
  try history-lock sh -c ': >> "$GITHUB_WORKSPACE/.git/dispatch-build-history.lock"'
  try git-read git -C "$GITHUB_WORKSPACE" rev-parse HEAD
  try mirror git -C "$GITHUB_WORKSPACE" ls-remote origin
  echo "user $(id -un)" >> "$rec/attempts"
fi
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

const fakeGraphChecks = fakeScript + `"$BAZEL" info >/dev/null
[ -f "$rec/graph-checks.exit" ] && exit "$(cat "$rec/graph-checks.exit")"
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
	// The fake Bazel servers outlive their runs, as the warm servers do; they end with the test.
	t.Cleanup(func() {
		data, _ := os.ReadFile(filepath.Join(rec, "servers"))
		for _, field := range strings.Fields(string(data)) {
			if pid, err := strconv.Atoi(field); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				_, _ = syscall.Wait4(pid, nil, 0, nil)
			}
		}
	})
	fill := func(body, name string) string {
		return strings.NewReplacer("@REC@", rec, "@NAME@", name).Replace(body)
	}
	o := newOrigin(t, map[string]string{
		".github/scripts/edited-migrations-base.sh": script(t, ".github/scripts/edited-migrations-base.sh"),
		downloaderScript:                        script(t, downloaderScript),
		".github/scripts/ci-targets/targets.py": fill(fakeTargets, "targets.py"),
		".github/scripts/leg-evidence.sh":       fill(fakeEvidence, "leg-evidence"),
		".gitignore":                            "ignored/\n",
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
		"test:remote --test_env=LEGION_RUNNER_TOOLS=tools-1 --test_env=LEGION_SERVICE_IMAGES=images-1 --test_env=LEGION_SERVICE_SETTINGS=settings-1",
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

// await waits until an architecture's order holds step.
func (f runFixture) await(t *testing.T, arch, step string) {
	t.Helper()
	testwait.Eventually(t, arch+"'s run reaching "+step, func() bool { return slices.Contains(f.steps(t, arch), step) })
}

// testCommand is the startup options and arguments of an architecture's first bazel test of its
// part.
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

// commands is each Bazel command line an architecture ran on client c's output base, its
// startup options and its arguments.
func (f runFixture) commands(t *testing.T, arch string, c client) [][]string {
	t.Helper()
	var out [][]string
	for _, line := range f.read(t, arch+".bazel") {
		before, after, _ := strings.Cut(line, "|")
		startup := strings.Fields(before)
		if slices.ContainsFunc(startup, func(o string) bool {
			return strings.HasPrefix(o, "--output_base=") && strings.HasSuffix(o, "/ob/"+string(c))
		}) {
			out = append(out, append(startup, strings.Fields(after)...))
		}
	}
	return out
}

// perRun are the options of a Bazel command that name a file of its run alone.
var perRun = []string{"--build_event_json_file=", "--execution_log_compact_file=", "--profile=", "--target_pattern_file="}

// configurationOf is a command line without its per-run files and its targets.
func configurationOf(line []string) []string {
	return slices.DeleteFunc(slices.Clone(line), func(a string) bool {
		return strings.HasPrefix(a, "//") || slices.ContainsFunc(perRun, func(p string) bool { return strings.HasPrefix(a, p) })
	})
}

// env is the environment a fake recorded under name, by variable.
func (f runFixture) env(t *testing.T, name string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, line := range f.read(t, name) {
		if k, v, ok := strings.Cut(line, "="); ok {
			out[k] = v
		}
	}
	return out
}

func start(t *testing.T, r *Runner, req runner.Request) runner.Result {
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

// Each Bazel command of a run writes a build event file of its own, and the run keeps, by
// "<arch>/<step>", the command's exit status, the path of that file and the tail of its standard
// error, which the verdict reads.
func TestEachBazelCommandKeepsItsExitBuildEventsAndStderr(t *testing.T) {
	bazel := filepath.Join(t.TempDir(), "bazel")
	refusing := "#!/bin/sh\nfor a; do case $a in --build_event_json_file=*) printf '{\"id\":{\"started\":{}}}\\n' > \"${a#*=}\" ;; esac; done\necho 'ERROR: --remote_timeoutt=120s :: Unrecognized option: --remote_timeoutt=120s' >&2\nexit 2\n"
	if err := testexec.WriteFile(bazel, []byte(refusing), 0o755); err != nil {
		t.Fatal(err)
	}
	o := newOrigin(t, nil, 1)
	r := openRunner(t, testSettings(t, o, bazel))
	p := newTestPass(t, r, testRequest("run-a", "automation/merge-bot-run", stagingA, 1, o.tip(t, "main"), o.tip(t, "main")))
	if err := os.MkdirAll(p.checkout.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	bep := filepath.Join(p.temp, "selection", "bep.json")
	if exit, _, _ := p.bazel(testContext(t), clientTools, "selection", bep, "run", "//tools/bazelci/cmd/ci-executed"); exit != 2 {
		t.Fatalf("the command exited %d, want 2", exit)
	}
	key := r.s.Arch + "/selection"
	want := bazelRun{Exit: 2, BEP: bep, Stderr: "ERROR: --remote_timeoutt=120s :: Unrecognized option: --remote_timeoutt=120s"}
	if got := p.commands[key]; got != want || p.exits[key] != 2 {
		t.Fatalf("the run kept %+v and exit %d of %s, want %+v", got, p.exits[key], key, want)
	}
	if data, err := os.ReadFile(bep); err != nil || !strings.HasPrefix(string(data), `{"id":{"started":{}}}`) {
		t.Fatalf("the command's build event file holds %q (%v), want its started event", data, err)
	}
}

// The operator's file must set each identity that puts the executor's machine into a test's key:
// one that sets no LEGION_SERVICE_SETTINGS makes the run red: service.
func TestAnOperatorFileWithoutTheServiceSettingsIsRedService(t *testing.T) {
	f := newRunFixture(t)
	r := f.runner(t, "arm64")
	rc := "build:remote --remote_executor=grpc://" + serveREAPI(t, healthyREAPI()) + " --remote_instance_name=legion\ntest:remote --test_env=LEGION_RUNNER_TOOLS=tools-1 --test_env=LEGION_SERVICE_IMAGES=images-1\n"
	if err := os.WriteFile(r.s.Bazelrc, []byte(rc), 0o600); err != nil {
		t.Fatal(err)
	}
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	result := start(t, r, testRequest("service", "automation/merge-bot-run", stagingA, 1, staged, main))
	detail := ""
	for _, c := range result.Checks {
		if c.ID == "service" {
			detail = c.Detail
		}
	}
	if result.Verdict != runner.Red || result.Reason != "service" || !strings.Contains(detail, "LEGION_SERVICE_SETTINGS") {
		t.Fatalf("the run is %s %q (service: %s), want red service naming LEGION_SERVICE_SETTINGS", result.Verdict, result.Reason, detail)
	}
}

// Each architecture's runner runs its part of the selection in one fixed checkout, on its warm
// staging client with the operator's file, its own platform, CI's measured remote configuration,
// its build events, compact execution log and profile in files of the run's own, and the exclude
// tags as tag filters, and no --test_env of the base; its `bazel run` tools on a client of their
// own and the graph checks' Bazel on another, with no operator file; the inventory's steps in the
// table's order; the two architectures' tests at once; and, over two runs in a row, each Bazel
// server starts once.
func TestEachArchitectureRunsItsPartInOrderOnOneWarmServer(t *testing.T) {
	f := newRunFixture(t)
	if err := os.WriteFile(filepath.Join(f.rec, "together"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	runners := map[string]*Runner{"arm64": f.runner(t, "arm64"), "x86_64": f.runner(t, "x86_64", "external", "requires-docker")}
	main := f.origin.tip(t, "main")
	first := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	results := map[string]runner.Result{}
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
		wd := filepath.Join(r.s.Workdir, arch)
		common := []string{"--output_user_root=" + filepath.Join(wd, "bazel", "output_user_root"), "--install_base=" + filepath.Join(wd, "bazel", "install_base")}
		rcs := []string{"--bazelrc=" + r.s.Bazelrc, "--bazelrc=" + filepath.Join(wd, "bin", "runner.bazelrc"), "--max_idle_secs=0"}
		if want := append(append([]string{"--output_base=" + filepath.Join(wd, "ob", "staging")}, common...), rcs...); !slices.Equal(startup, want) {
			t.Errorf("%s: startup options %q, want %q", arch, startup, want)
		}
		platform := "//bazel/remote:linux_" + arch
		ordinary := filepath.Join(run, "leg", "ordinary")
		want := []string{"test", "--config=ci", "--config=remote", "--platforms=" + platform, "--extra_execution_platforms=" + platform,
			"--strategy=TestRunner=remote", "--remote_download_minimal", "--nobuild_runfile_links", "--noremote_upload_local_results",
			"--experimental_remote_cache_eviction_retries=0", "--build_event_json_file=" + filepath.Join(ordinary, "bep.json"),
			"--execution_log_compact_file=" + filepath.Join(ordinary, "execution-log.binpb.zst"), "--profile=" + filepath.Join(ordinary, "profile.json.gz"),
			"--target_pattern_file=" + filepath.Join(run, "leg", "part.txt")}
		if arch == "x86_64" {
			want = append(want, "--test_tag_filters=-external,-requires-docker")
		}
		for _, arg := range want {
			if !slices.Contains(args, arg) {
				t.Errorf("%s: bazel test lacks %s: %q", arch, arg, args)
			}
		}
		if slices.Index(args, "--remote_download_minimal") < slices.Index(args, "--config=remote") {
			t.Errorf("%s: --remote_download_minimal comes before --config=remote, whose lines would override it: %q", arch, args)
		}
		if arch == "arm64" && slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--test_tag_filters") }) {
			t.Errorf("arm64, with no exclude tags, filters tags: %q", args)
		}
		for _, c := range []client{clientTools, clientGraph} {
			lines := f.commands(t, arch, c)
			if len(lines) == 0 && (c == clientTools || arch == "arm64") {
				t.Errorf("%s ran no Bazel command on its %s client", arch, c)
			}
			startup := append(append([]string{"--output_base=" + filepath.Join(wd, "ob", string(c))}, common...), rcs...)
			if c == clientGraph {
				startup = slices.DeleteFunc(startup, func(o string) bool { return o == "--bazelrc="+r.s.Bazelrc })
			}
			for _, line := range lines {
				if got := line[:min(len(startup), len(line))]; !slices.Equal(got, startup) {
					t.Errorf("%s: a command on its %s client starts with %q, want %q", arch, c, got, startup)
				}
			}
		}
		beps := map[string]bool{}
		for _, line := range f.read(t, arch+".bazel") {
			for _, arg := range strings.Fields(line) {
				if bep, ok := strings.CutPrefix(arg, "--build_event_json_file="); ok {
					if beps[bep] {
						t.Errorf("%s: two Bazel commands wrote the build event file %s", arch, bep)
					}
					beps[bep] = true
				}
			}
		}
		if data, err := os.ReadFile(filepath.Join(run, "leg", "part.txt")); err != nil || string(data) != parts[arch] {
			t.Errorf("%s: its part is %q (%v), want %q", arch, data, err, parts[arch])
		}
	}
	for arch, want := range map[string][]string{
		"arm64":  {"ci-executed", "targets.py", "test", "test", "leg-evidence", "tests", "beside", "leg-evidence", "verdict", "graph-checks"},
		"x86_64": {"ci-executed", "targets.py", "test", "leg-evidence", "tests", "beside", "leg-evidence", "verdict", "bun"},
	} {
		if got := f.steps(t, arch); !slices.Equal(got, want) {
			t.Errorf("%s ran %q, want %q; its checks: %+v", arch, got, want, results[arch].Checks)
		}
	}
	if order := f.read(t, "arm64.order"); !strings.Contains(order[2], runner.DockerCanary) || !strings.Contains(order[3], runner.PostgresContract) {
		t.Errorf("arm64's checks before its part are %q, want the canary, then the Postgres contract", order[2:4])
	}
	if r := results["arm64"]; r.Verdict != runner.Green || r.Reason != "" || !r.ServerRestarted["arm64"] {
		t.Errorf("arm64's first run is %s %q (server restarted %v), want green with its server started", r.Verdict, r.Reason, r.ServerRestarted)
	}
	if r := results["x86_64"]; r.Verdict != runner.Red || r.Reason != "missing_check:prepare" {
		t.Errorf("x86_64's first run, with tests left out, is %s %q, want red missing_check:prepare", r.Verdict, r.Reason)
	}
	if !slices.ContainsFunc(results["arm64"].Targets, func(t runner.TargetResult) bool {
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
		if result.Verdict != results[arch].Verdict || result.Reason != results[arch].Reason {
			t.Errorf("%s: the second run is %s %q, the first %s %q", arch, result.Verdict, result.Reason, results[arch].Verdict, results[arch].Reason)
		}
		starts := map[string]int{}
		for _, ob := range f.read(t, arch+".server-starts") {
			starts[ob]++
		}
		for ob, n := range starts {
			if n != 1 {
				t.Errorf("%s: the Bazel server of %s started %d times over two runs", arch, ob, n)
			}
		}
		if pid, err := os.ReadFile(filepath.Join(r.archDir("ob", "staging"), "server", "server.pid.txt")); err != nil || syscall.Kill(atoi(t, strings.TrimSpace(string(pid))), 0) != nil {
			t.Errorf("%s: the staging client's server %q (%v) is not running after its two runs", arch, pid, err)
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
	if want := []string{"ci-executed", "targets.py", "test", "test", "leg-evidence", "tests", "leg-evidence", "verdict", "failed-targets", "graph-checks", "untouched"}; !slices.Equal(f.steps(t, "arm64"), want) {
		t.Errorf("arm64 ran %q, want %q", f.steps(t, "arm64"), want)
	}
	if result.Verdict != runner.Red || result.Reason != "verdict" || result.ExitCodes["arm64/tests"] != 3 {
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
	config := filepath.Join(r.downloaderDir(), "bazel-downloader.cfg")
	detail := map[string]string{}
	for _, c := range result.Checks {
		detail[c.ID] = string(c.Outcome) + " " + c.Detail
	}
	if result.Verdict != runner.Red || result.Reason != "selection" || !strings.Contains(detail["selection"], "the downloader config blocks it") {
		t.Fatalf("the run with a planted block rule is %s %q (selection: %s), want red selection on the blocked fetch", result.Verdict, result.Reason, detail["selection"])
	}
	if detail["downloader"] != "passed "+config {
		t.Fatalf("the downloader check is %q, want passed with %s", detail["downloader"], config)
	}
	open := f.origin.commit(t, "automation/merge-bot-run/"+stagingC+"/1", main, map[string]string{"a.txt": "a\n"})
	if result := start(t, r, testRequest("open", "automation/merge-bot-run", stagingC, 1, open, main)); slices.ContainsFunc(result.Checks, func(c runner.CheckResult) bool { return c.ID == "selection" && c.Outcome != runner.Passed }) {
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
	if result := start(t, r, testRequest("named", "automation/merge-bot-run", stagingA, 1, named, main)); result.Verdict != runner.Red || result.Reason != "validate" {
		t.Fatalf("the staging that names an executor is %s %q, want red validate", result.Verdict, result.Reason)
	}
	r.Close()
	again, err := Open(r.s)
	if err != nil {
		t.Fatalf("the runner refused to start after a staging that names an executor: %v", err)
	}
	namedMain := f.origin.commit(t, "main", main, executor)
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingC+"/1", namedMain, map[string]string{"a.txt": "a\n"})
	if result := start(t, again, testRequest("on-named-main", "automation/merge-bot-run", stagingC, 1, staged, namedMain)); result.Verdict != runner.Red || result.Reason != "validate" {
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
	f.await(t, "arm64", "hang")
	if _, err := r.Cancel(req.Run); err != nil {
		t.Fatal(err)
	}
	r.wait(req.Run)
	result, _ := r.Result(req.Run)
	if result.Verdict != runner.Unavailable || result.Reason != "cancelled" {
		t.Fatalf("the cut run is %s %q, want unavailable cancelled", result.Verdict, result.Reason)
	}
	if !slices.ContainsFunc(result.Targets, func(t runner.TargetResult) bool {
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
	if result := start(t, r, testRequest("graph", "automation/merge-bot-run", stagingA, 1, staged, main)); result.Verdict != runner.Red || result.Reason != "graph-checks" {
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
	if result := start(t, r, testRequest("bound", "automation/merge-bot-run", stagingA, 1, staged, main)); result.Verdict != runner.Unavailable || result.Reason != "run_bound" {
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
	f.await(t, "arm64", "hang")
	if _, err := r.Cancel(req.Run); err != nil {
		t.Fatal(err)
	}
	r.wait(req.Run)
	result, _ := r.Result(req.Run)
	if result.Verdict != runner.Unavailable || result.Reason != "cancelled" || result.ExitCodes["arm64/ci-step"] != 8 {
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
	f.await(t, "arm64", "hang")
	r.Close()
	record, err := r.load(req.Run)
	if err != nil || record.Result.State != runner.StateFinished || record.Result.Verdict != runner.Unavailable || record.Result.Reason != "runner_lost" {
		t.Fatalf("after Close the run's record is %+v (%v), want finished unavailable runner_lost", record, err)
	}
	var refusal *runner.APIError
	if _, _, err := r.Start(testRequest("after", "automation/merge-bot-run", stagingA, 1, staged, main)); !errors.As(err, &refusal) || refusal.Code != runner.CodeStopping {
		t.Fatalf("a start after Close answered %v, want %s", err, runner.CodeStopping)
	}
}

func atoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A second staging whose only change is its base runs the same command lines on the staging
// client as the first but for its own files: no option changes from one staging to the next, so
// the warm client keeps its analysis cache, and no --test_env names LEGION_BASE_SHA, so the base
// is in no test's key. The fake Bazel refuses a changed option on the staging client and a
// --test_env of the base, so a runner that passed either fails the runs.
func TestASecondStagingKeepsTheTestCommandLine(t *testing.T) {
	f := newRunFixture(t)
	r := f.runner(t, "arm64")
	main := f.origin.tip(t, "main")
	first := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	if result := start(t, r, testRequest("first", "automation/merge-bot-run", stagingA, 1, first, main)); result.Verdict != runner.Green {
		t.Fatalf("the first staging is %s %q: %+v", result.Verdict, result.Reason, result.Checks)
	}
	firstBase := f.env(t, "arm64.test.env")["LEGION_BASE_SHA"]
	before := len(f.commands(t, "arm64", clientStaging))
	moved := f.origin.commit(t, "main", main, map[string]string{"main.txt": "moved\n"})
	second := f.origin.commit(t, "automation/merge-bot-run/"+stagingC+"/1", moved, map[string]string{"c.txt": "c\n"})
	if result := start(t, r, testRequest("second", "automation/merge-bot-run", stagingC, 1, second, moved)); result.Verdict != runner.Green {
		t.Fatalf("the second staging is %s %q: %+v", result.Verdict, result.Reason, result.Checks)
	}
	if secondBase := f.env(t, "arm64.test.env")["LEGION_BASE_SHA"]; firstBase != main || secondBase != moved {
		t.Fatalf("the two stagings' bases are %s and %s, want %s and %s", firstBase, secondBase, main, moved)
	}
	lines := f.commands(t, "arm64", clientStaging)
	if before == 0 || len(lines) != 2*before {
		t.Fatalf("the stagings ran %d and %d commands on the staging client, want the same number", before, len(lines)-before)
	}
	for i, line := range lines {
		if !slices.Equal(configurationOf(line), configurationOf(lines[0])) {
			t.Errorf("command %d on the staging client changes its options:\n%q\nwant\n%q", i, configurationOf(line), configurationOf(lines[0]))
		}
		if slices.ContainsFunc(line, func(a string) bool { return strings.HasPrefix(a, "--test_env=LEGION_BASE_SHA") }) {
			t.Errorf("command %d on the staging client puts the base into a test's key: %q", i, line)
		}
	}
	starts := f.read(t, "arm64.server-starts")
	if n := len(slices.DeleteFunc(slices.Clone(starts), func(ob string) bool { return ob != r.archDir("ob", "staging") })); n != 1 {
		t.Errorf("the staging client's server started %d times over two stagings: %q", n, starts)
	}
}

// A staging's Bazel client and the table's scripts run with what a GitHub group run's leg on the
// group route gives them (.github/scripts/ci-leg.sh's base block, .bazelrc's test:ci pass-throughs)
// and nothing of the runner's own environment; the run's own home and temporary directory; the
// tools client as the bare bazel and the graph client as BAZEL; and the checkout's origin/main
// names the base.
func TestTheClientsEnvironmentIsAGroupLegs(t *testing.T) {
	t.Setenv("MERGE_BOT_RUNNER_PLANTED", "a variable of the runner's own process")
	t.Setenv("GOCACHE", "/runner/go-cache")
	f := newRunFixture(t)
	r := f.runner(t, "arm64")
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	req := testRequest("env", "automation/merge-bot-run", stagingA, 1, staged, main)
	if result := start(t, r, req); result.Verdict != runner.Green {
		t.Fatalf("the run is %s %q: %+v", result.Verdict, result.Reason, result.Checks)
	}
	run := filepath.Join(r.archDir("work"), req.Run)
	want := map[string]string{
		"LEGION_BASE_SHA": main, "REGISTRY_MODE": "merged-range", "REGISTRY_HEAD_SHA": staged, "REGISTRY_BASE_SHA": main,
		"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/" + req.Ref, "GITHUB_SHA": staged, "CI": "true", "GITHUB_ACTIONS": "true",
		"HOME": filepath.Join(run, "home"), "TMPDIR": filepath.Join(run, "tmp"), "RUNNER_TEMP": run,
		"RUNNER_TRACKING_ID": "merge-bot-runner_" + r.id + "_" + req.Run, "BAZEL": r.wrapper(clientGraph),
		"BAZELISK_HOME": r.archDir("bazel", "bazelisk"), "GIT_CONFIG_GLOBAL": r.gitconfig(),
	}
	for _, name := range []string{"arm64.test.env", "arm64.script.env"} {
		env := f.env(t, name)
		for k, v := range want {
			if env[k] != v {
				t.Errorf("%s: %s=%q, want %q", name, k, env[k], v)
			}
		}
		for _, k := range []string{"MERGE_BOT_RUNNER_PLANTED", "CI_COMPARISON_KIND", "GOCACHE", "GOMODCACHE", "GOPATH", "GOPROXY", "GOROOT", "LEGION_RUNNER_TOOLS", "LEGION_SERVICE_IMAGES", "LEGION_SERVICE_SETTINGS"} {
			if v, ok := env[k]; ok {
				t.Errorf("%s: %s=%q is set; the runner's own environment and the operator's file's identities stay out", name, k, v)
			}
		}
		first, _, _ := strings.Cut(env["PATH"], ":")
		if bazel, err := os.ReadFile(filepath.Join(first, "bazel")); err != nil || !strings.Contains(string(bazel), "--output_base="+r.archDir("ob", "tools")) {
			t.Errorf("%s: the bare bazel first on PATH is %q (%v), want the tools client", name, bazel, err)
		}
	}
	if got := runGit(t, r.checkoutDir(), nil, "rev-parse", "refs/remotes/origin/main"); got != main {
		t.Errorf("the checkout's origin/main is %s, want the base %s", got, main)
	}
}

// Each run starts from the staging commit with no file git does not track or ignores, in a home
// and temporary directory of its own that end with it, and ends every process it started but the
// warm Bazel servers, which keep running from one run to the next. The staging user writes the
// clients' server.pid.txt, so a process one names is kept only as that client's Bazel server: the
// pid its client's file names, an executable of the install base, with that client's output base
// on its command line.
func TestEachRunStartsCleanAndEndsEveryProcessItLeft(t *testing.T) {
	f := newRunFixture(t)
	for _, name := range []string{"orphan", "litter"} {
		if err := os.WriteFile(filepath.Join(f.rec, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := f.runner(t, "arm64")
	main := f.origin.tip(t, "main")
	record := filepath.Join(r.archDir("ob", "record"), "server", "server.pid.txt")
	// A sleep of the server's own, as the system's is root's, outside the install directory, named
	// in the record client's file with that client's output base on its command line.
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n",
		".github/scripts/leg-evidence.sh": evidenceThatLeaves(f, leaveProcess(copyOfSleep(t, filepath.Join(f.rec, "sleep")), r.archDir("ob", "record"), record))})
	if result := start(t, r, testRequest("left", "automation/merge-bot-run", stagingA, 1, staged, main)); result.Verdict != runner.Green {
		t.Fatalf("the run is %s %q: %+v", result.Verdict, result.Reason, result.Checks)
	}
	orphans := f.read(t, "orphans")
	if len(orphans) == 0 {
		t.Fatal("the run's script left no process behind")
	}
	for _, pid := range orphans {
		if err := syscall.Kill(atoi(t, pid), 0); !errors.Is(err, syscall.ESRCH) {
			t.Errorf("process %s the run left is still there after the run (%v)", pid, err)
		}
	}
	endedPlanted(t, f, 2)
	server := filepath.Join(r.archDir("ob", "staging"), "server", "server.pid.txt")
	pid, err := os.ReadFile(server)
	if err != nil || syscall.Kill(atoi(t, strings.TrimSpace(string(pid))), 0) != nil {
		t.Fatalf("the staging client's warm server %q (%v) did not outlive the run", pid, err)
	}
	homes := f.read(t, "arm64.homes")
	for _, dir := range strings.Fields(homes[0]) {
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the run's %s is still there after the run (%v)", dir, err)
		}
	}
	if err := os.Remove(filepath.Join(f.rec, "litter")); err != nil {
		t.Fatal(err)
	}
	java, err := os.Readlink(filepath.Join("/proc", strings.TrimSpace(string(pid)), "exe"))
	if err != nil {
		t.Fatal(err)
	}
	// The server's own executable, once with another client's output base and named in the record
	// client's file, and once in the record client's server's form and named in no file.
	next := f.origin.commit(t, "automation/merge-bot-run/"+stagingC+"/1", main, map[string]string{"c.txt": "c\n",
		".github/scripts/leg-evidence.sh": evidenceThatLeaves(f, leaveProcess(java, r.archDir("ob", "staging"), record), leaveProcess(java, r.archDir("ob", "record"), ""))})
	if result := start(t, r, testRequest("next", "automation/merge-bot-run", stagingC, 1, next, main)); result.Verdict != runner.Green {
		t.Fatalf("the next run is %s %q: %+v", result.Verdict, result.Reason, result.Checks)
	}
	endedPlanted(t, f, 6)
	for _, left := range []string{"untracked.txt", "ignored/file.txt", "a.txt"} {
		if _, err := os.Stat(filepath.Join(r.checkoutDir(), left)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the next run's checkout holds %s (%v), which the run before it left", left, err)
		}
	}
	if got := runGit(t, r.checkoutDir(), nil, "rev-parse", "HEAD"); got != next {
		t.Errorf("the next run's checkout is at %s, want %s", got, next)
	}
	if again, err := os.ReadFile(server); err != nil || string(again) != string(pid) {
		t.Errorf("the staging client's server is %q (%v) after the next run, want the same %q", again, err, pid)
	}
	if homes := f.read(t, "arm64.homes"); len(homes) != 4 || homes[0] == homes[2] {
		t.Errorf("the two runs' scripts had the homes %q, want one of each run's own", homes)
	}
}

// startRecord starts a record run of main, as the API's check admits it, and waits for its end.
func startRecord(t *testing.T, r *Runner, req runner.Request) runner.Result {
	t.Helper()
	if _, _, err := r.begin(req); err != nil {
		t.Fatal(err)
	}
	r.wait(req.Run)
	result, ok := r.Result(req.Run)
	if !ok {
		t.Fatalf("no result of run %s", req.Run)
	}
	return result
}

// A record run of main runs on the record client and its own checkout, with the staging client's
// configuration and its actions at a larger REAPI priority value, and the environment a GitHub run
// of main has; it runs to its end while a staging waits in its bazel test, which it never makes
// wait, and the staging's checks keep reading the mirror as the staging's history step left it.
// A second staging is refused while the first is in flight.
func TestARecordRunRunsBesideAStaging(t *testing.T) {
	f := newRunFixture(t)
	if err := os.WriteFile(filepath.Join(f.rec, "block-staging"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r := f.runner(t, "arm64")
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	staging := testRequest("staging", "automation/merge-bot-run", stagingA, 1, staged, main)
	if _, _, err := r.Start(staging); err != nil {
		t.Fatal(err)
	}
	f.await(t, "arm64", "blocked")
	var refusal *runner.APIError
	if _, _, err := r.Start(testRequest("other", "automation/merge-bot-run", stagingC, 1, staged, main)); !errors.As(err, &refusal) || refusal.Code != runner.CodeInFlight {
		t.Fatalf("another staging's start answered %v, want %s", err, runner.CodeInFlight)
	}
	pushed := f.origin.commit(t, "main", main, map[string]string{"main.txt": "pushed\n"})
	mirrorMain := runGit(t, r.mirrorDir(), nil, "rev-parse", "refs/heads/main")
	record := runner.Request{Run: "record", Repo: "owner/name", SHA: pushed, Base: main, Ref: "main"}
	tools := len(f.commands(t, "arm64", clientTools))
	result := startRecord(t, r, record)
	if result.Verdict != runner.Green {
		t.Fatalf("the record run is %s %q: %+v", result.Verdict, result.Reason, result.Checks)
	}
	if got := runGit(t, r.mirrorDir(), nil, "rev-parse", "refs/heads/main"); got != mirrorMain {
		t.Errorf("the record run moved the mirror's main from %s to %s while a staging was in flight", mirrorMain, got)
	}
	if got := runGit(t, r.recordCheckoutDir(), nil, "rev-parse", "HEAD"); got != pushed {
		t.Errorf("the record checkout is at %s, want %s", got, pushed)
	}
	lines := f.commands(t, "arm64", clientRecord)
	var test []string
	for _, line := range lines {
		if slices.ContainsFunc(line, func(a string) bool { return strings.HasPrefix(a, "--target_pattern_file=") }) {
			test = line
		}
	}
	if test == nil || !slices.Contains(test, recordPriority) {
		t.Fatalf("the record run's bazel test on its client is %q, want one with %s", test, recordPriority)
	}
	if len(lines) < 2 || len(f.commands(t, "arm64", clientTools)) != tools {
		t.Errorf("the record run ran %d commands on the record client and %d on the tools client, want its tools on its own client", len(lines), len(f.commands(t, "arm64", clientTools))-tools)
	}
	env := f.env(t, "arm64.test.env")
	for k, v := range map[string]string{"GITHUB_REF": "refs/heads/main", "REGISTRY_MODE": "head", "LEGION_BASE_SHA": main, "GITHUB_SHA": pushed, "BAZEL": r.wrapper(clientRecord)} {
		if env[k] != v {
			t.Errorf("the record run's %s=%q, want %q", k, env[k], v)
		}
	}
	if err := os.WriteFile(filepath.Join(f.rec, "unblock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.wait(staging.Run)
	if result, _ := r.Result(staging.Run); result.Verdict != runner.Green {
		t.Fatalf("the staging is %s %q: %+v", result.Verdict, result.Reason, result.Checks)
	}
	// The two clients' bazel tests differ in their output bases and the record run's priority alone.
	other := func(line []string) []string {
		return slices.DeleteFunc(configurationOf(line), func(a string) bool { return a == recordPriority || strings.HasPrefix(a, "--output_base=") })
	}
	stagingLines := f.commands(t, "arm64", clientStaging)
	if got, want := other(test), other(stagingLines[len(stagingLines)-1]); !slices.Equal(got, want) {
		t.Errorf("the record run's bazel test options %q are not the staging's %q", got, want)
	}
}

// The runner reads a file the staging user can write only as a regular file inside the run's
// directory: a link left in place of a check's bep.json, to a file outside it that holds a passed
// result, is not read, and the run reads that result as missing.
func TestALinkInPlaceOfABuildEventFileIsNotRead(t *testing.T) {
	f := newRunFixture(t)
	if err := os.WriteFile(filepath.Join(f.rec, "plant"), []byte(runner.DockerCanary+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := f.runner(t, "arm64")
	main := f.origin.tip(t, "main")
	staged := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	result := start(t, r, testRequest("planted", "automation/merge-bot-run", stagingA, 1, staged, main))
	outside, err := os.ReadFile(filepath.Join(f.rec, "outside-bep.json"))
	if err != nil || !strings.Contains(string(outside), runner.DockerCanary) {
		t.Fatalf("the linked file holds %q (%v), want the canary's passed result", outside, err)
	}
	if slices.ContainsFunc(result.Targets, func(t runner.TargetResult) bool { return t.Label == runner.DockerCanary }) {
		t.Errorf("the run read the canary's result through the link: %+v", result.Targets)
	}
	if result.Verdict != runner.Red || result.Reason != "missing_check:ci-step" {
		t.Errorf("the run is %s %q, want red missing_check:ci-step", result.Verdict, result.Reason)
	}
}

// Each test result carries its complete input key: one the run's compact execution log holds
// takes that key, and one the test client's own action cache served, with no spawn in the run's
// log, takes the key of the run that last logged it, which KeyRun names.
func TestACachedResultCarriesTheKeyOfTheRunThatLoggedIt(t *testing.T) {
	f := newRunFixture(t)
	r := f.runner(t, "arm64")
	main := f.origin.tip(t, "main")
	target := func(res runner.Result, label string) runner.TargetResult {
		t.Helper()
		for _, target := range res.Targets {
			if target.Label == label && target.Arch == "arm64" {
				return target
			}
		}
		t.Fatalf("run %s has no result of %s: %+v", res.Run, label, res.Targets)
		return runner.TargetResult{}
	}
	first := f.origin.commit(t, "automation/merge-bot-run/"+stagingA+"/1", main, map[string]string{"a.txt": "a\n"})
	result := start(t, r, testRequest("first", "automation/merge-bot-run", stagingA, 1, first, main))
	if got := target(result, "//a:a_test"); got.Key != "key-//a:a_test-first" || got.KeyRun != "" || got.Cached {
		t.Fatalf("the first run's //a:a_test is %+v, want its own key key-//a:a_test-first, executed", got)
	}
	if err := os.WriteFile(filepath.Join(f.rec, "served"), []byte("//a:a_test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	second := f.origin.commit(t, "automation/merge-bot-run/"+stagingC+"/1", main, map[string]string{"c.txt": "c\n"})
	result = start(t, r, testRequest("second", "automation/merge-bot-run", stagingC, 1, second, main))
	if result.Verdict != runner.Green {
		t.Fatalf("the second run is %s %q: %+v", result.Verdict, result.Reason, result.Checks)
	}
	if got := target(result, "//a:a_test"); got.Key != "key-//a:a_test-first" || got.KeyRun != "first" || !got.Cached {
		t.Errorf("the second run's cached //a:a_test is %+v, want the first run's key key-//a:a_test-first with KeyRun first", got)
	}
	if got := target(result, runner.DockerCanary); got.Key != "key-"+runner.DockerCanary+"-second" || got.KeyRun != "" {
		t.Errorf("the second run's canary is %+v, want its own key from the second run", got)
	}
	if _, err := os.Stat(r.keyStorePath(clientStaging)); err != nil {
		t.Errorf("the staging client's key store is not at %s: %v", r.keyStorePath(clientStaging), err)
	}
}

// evidenceThatLeaves is the fixture's leg-evidence.sh, as a staging commit's own, with lines after
// it, which the staging's bash runs at each of the script's runs.
func evidenceThatLeaves(f runFixture, lines ...string) string {
	return strings.NewReplacer("@REC@", f.rec, "@NAME@", "leg-evidence").Replace(fakeEvidence) + strings.Join(lines, "")
}

// leaveProcess is a script line that leaves exe running with outputBase on its command line, as
// Bazel's server has its own, records its pid in planted, and writes the pid into pidFile where one
// is given. GNU sleep refuses any argument but its interval, so the output base is its argv[0].
func leaveProcess(exe, outputBase, pidFile string) string {
	line := "(exec -a '--output_base=" + outputBase + "' '" + exe + "' 600) </dev/null >/dev/null 2>&1 &\necho $! >> \"$rec/planted\"\n"
	if pidFile != "" {
		line += "mkdir -p '" + filepath.Dir(pidFile) + "' && echo $! > '" + pidFile + "'\n"
	}
	return line
}

// copyOfSleep writes a copy of sleep at path, a file of the test's user's, and answers path.
func copyOfSleep(t *testing.T, path string) string {
	t.Helper()
	found, err := lookPath("sleep", os.Getenv("PATH"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(found)
	if err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(path, data, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// endedPlanted fails the test unless the scripts planted n processes, each of which has ended.
func endedPlanted(t *testing.T, f runFixture, n int) {
	t.Helper()
	planted := f.read(t, "planted")
	if len(planted) != n {
		t.Fatalf("the scripts planted the processes %q, want %d", planted, n)
	}
	for _, pid := range planted {
		if err := syscall.Kill(atoi(t, pid), 0); !errors.Is(err, syscall.ESRCH) {
			t.Errorf("process %s, which the staging's code planted, is still there after the run (%v)", pid, err)
			_ = syscall.Kill(atoi(t, pid), syscall.SIGKILL)
		}
	}
}
