#!/usr/bin/env bash
# people-quiet-timeline.sh TARGET...: the live tests of the quiet migrations in CI's form, with the time of each step of a row, two at a time and one at a time
set -uo pipefail
python3 -I - <<'X' || exit 1
import re
p = 'packages/envoy/cmd/cipherd/quiet_migration_live_test.go'
s = open(p).read()
def put(old, new, count=1):
    global s
    assert s.count(old) == count, (old, s.count(old))
    s = s.replace(old, new)
put('type laterChange struct', '''var processBegan = time.Now()

func mark(t *testing.T, step string) {
	fmt.Fprintf(os.Stderr, "TIMELINE %6.2f %s %s\\n", time.Since(processBegan).Seconds(), t.Name()[strings.LastIndex(t.Name(), "/")+1:], step)
}

type laterChange struct''')
put('	r := &rollout{change: change,', '	mark(t, "a-begins")\n	t.Cleanup(func() { mark(t, "z-ended") })\n	r := &rollout{change: change,')
put('	r.pathStand = newPathStandOn(t, databaseURL, pathBuild("7s"))\n	r.watch', '	mark(t, "b-databases")\n	r.pathStand = newPathStandOn(t, databaseURL, pathBuild("7s"))\n	mark(t, "c-hub")\n	r.watch')
put('		for i := range 6 {\n', '		mark(t, "d-two-copies-serve")\n		for i := range 6 {\n')
put('	r.began = time.Now()\n', '	r.began = time.Now()\n	mark(t, "e-third-starts")\n')
put('				wentSilent, silent = time.Now(), nil\n', '				wentSilent, silent = time.Now(), nil\n				mark(t, "f-silent")\n')
put('				spoke = true\n', '				spoke = true\n				mark(t, "g-speaks-again")\n')
put('	r.requireAllServe(t)\n	r.requireNobodyKeptOut', '	mark(t, fmt.Sprintf("h-third-healthy after %d sign-ins; %s", r.signIns, spentBy(t)))\n	r.requireAllServe(t)\n	mark(t, "i-all-serve")\n	r.requireNobodyKeptOut')
put('type refusedSignIn struct', '''var (
	spentLock sync.Mutex
	spent     = [5]map[string]time.Duration{{}, {}, {}, {}, {}}
)

func spend(t *testing.T, on int, began time.Time) {
	spentLock.Lock()
	spent[on][t.Name()] += time.Since(began)
	spentLock.Unlock()
}

func spentBy(t *testing.T) string {
	spentLock.Lock()
	defer spentLock.Unlock()
	return fmt.Sprintf("delete %v, token %v, sign-in %v, scrape %v, health %v", spent[0][t.Name()], spent[1][t.Name()], spent[2][t.Name()], spent[3][t.Name()], spent[4][t.Name()])
}

type refusedSignIn struct''')
put('	"strings"\n	"testing"', '	"strings"\n	"sync"\n	"testing"')
put('	r.signIns++\n', '	r.signIns++\n	step := time.Now()\n')
put('	began := time.Now()\n	if r.change == listChange', '	spend(t, 0, step)\n	began := time.Now()\n	if r.change == listChange')
put('		began = time.Now()\n	}\n	in := ', '		spend(t, 1, began)\n		began = time.Now()\n	}\n	in := ')
put('p.signInMeanwhile(token))\n	if in.err != nil {\n		r.refused', 'p.signInMeanwhile(token))\n	spend(t, 2, began)\n	if in.err != nil {\n		r.refused')
put('		refused, _ := decisions(t, r.third, "refused")\n		healthy := r.thirdIsHealthy(t)\n', '		step := time.Now()\n		refused, _ := decisions(t, r.third, "refused")\n		spend(t, 3, step)\n		step = time.Now()\n		healthy := r.thirdIsHealthy(t)\n		spend(t, 4, step)\n')
open(p, 'w').write(s)
X
gofmt -l packages/envoy/cmd/cipherd/quiet_migration_live_test.go
. .github/scripts/ci-tools.sh
tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"; export PATH="$tools:$PATH"
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
form=(--config=ci --jobs=8 --local_resources=cpu=8 --flaky_test_attempts=1 --spawn_strategy=local --test_output=errors --test_summary=detailed)
echo "QUIET_TIMELINE cpus $(nproc)"
one() { # NAME RUNS JOBS TARGET...
  local name=$1 runs=$2 jobs=$3; shift 3
  "${B[@]}" test "${form[@]}" --runs_per_test="$runs" --local_test_jobs="$jobs" "$@" > /tmp/tl.log 2>&1; echo "QUIET_TIMELINE_$name EXIT $?"
  grep -E '^//|^ERROR|Stats over' /tmp/tl.log | cut -c1-300
  local logs; logs=$("${B[@]}" info --config=ci bazel-testlogs 2>/dev/null)
  for log in $(find -L "$logs" -path '*quiet_migration*' -name test.log | sort -V); do echo "QUIET_TIMELINE_LOG $name ${log#*cmd/cipherd/}"; grep -a '^TIMELINE' "$log" | sort -k3,3 -k2,2n; done
}
one TWO 4 2 "$@"
one ONE 2 1 "$@"
"${B[@]}" shutdown
echo QUIET_TIMELINE_EXIT 0
