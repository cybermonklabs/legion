set -euo pipefail
report=/work/receipt-evidence
mkdir -p "$report"
test "$(git rev-parse HEAD)" = 9d3ea86770b742b1b3668387187841616107e638
printf 'Receipt base %s / patch %s
' "$(git rev-parse HEAD)" "$(sha256sum /work/in/task62.patch)"
test -n "${DISPATCH_TEST_DATABASE_URL:?}"
test -n "${LEGION_TEST_PG_DSN:?}"
git apply /work/in/task62.patch
git apply --numstat /work/in/task62.patch | cut -f3 | LC_ALL=C sort | xargs sha256sum >"$report/changed.sha256"
printf '%s  %s\n' db0b2792381c76a9dbb9d04330f257a33be42623da2b53954c50b6f12048a211 "$report/changed.sha256" | sha256sum --check
wc -l "$report/changed.sha256"
test -s packages/daemon/internal/dispatchtool/delegated_test.go
test -x "$LEGION_TEST_OMP"
"$LEGION_TEST_OMP" --version
psql "$LEGION_TEST_PG_DSN" -At -v ON_ERROR_STOP=1 -c "select current_setting('server_version'),current_setting('scram_iterations'),current_user"
cat >"$report/legacy.patch" <<'ENDLEGACY'
diff --git a/packages/daemon/internal/daemon/pause_held_role_message_test.go b/packages/daemon/internal/daemon/pause_held_role_message_test.go
--- a/packages/daemon/internal/daemon/pause_held_role_message_test.go
+++ b/packages/daemon/internal/daemon/pause_held_role_message_test.go
@@ -769,7 +769,7 @@
 // TestPauseAcrossSupervisorUpgrade runs the writer in a separate binary
 // with the previous supervisor. Only the test's own database crosses over.
 func TestPauseAcrossSupervisorUpgrade(t *testing.T) {
-	type fixture struct{ Project, Database string }
+	type fixture struct{ Project, Database, Issue, Session, SessionFile string }
 	if os.Getenv("LEGION_TEST_PAUSE_WRITER") == "1" {
 		var f fixture
 		if err := json.NewDecoder(os.Stdin).Decode(&f); err != nil || f.Database == "" || f.Project == "" {
@@ -777,7 +777,16 @@
 		}
 		r := pauseRigOn(t, nil, f.Project, f.Database)
 		issue := r.issue(1)
+		if f.Issue != "" {
+			issue = f.Issue
+		}
 		working := r.running(issue, claim.RoleArchitect, supervise.StateWorking)
+		if f.Issue != "" {
+			if f.Session == "" || f.SessionFile == "" {
+				t.Fatal("missing registered native fixture")
+			}
+			working.Session, working.SessionFile = f.Session, f.SessionFile
+		}
 		idle := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
 		queued := r.stopped(issue, claim.RoleTester)
 		r.seed(r.root(issue, phase.Implementing), working, idle, queued)
@@ -807,7 +816,7 @@
 	// Allocate the scratch database now and acquire NATS only after the old
 	// binary exits and releases its lease.
 	pool := isolatedOutboxPool(t)
-	f := fixture{"T" + randomSuffix(t)[:9], pool.Config().ConnString()}
+	f := fixture{Project: "T" + randomSuffix(t)[:9], Database: pool.Config().ConnString()}
 	cmd := exec.CommandContext(t.Context(), writer, "-test.v", "-test.run=^TestPauseAcrossSupervisorUpgrade$")
 	cmd.Env = append(os.Environ(), "LEGION_TEST_PAUSE_WRITER=1")
 	input, err := json.Marshal(f)
diff --git a/packages/daemon/internal/answerloop/registered_architect_live_test.go b/packages/daemon/internal/answerloop/registered_architect_live_test.go
--- a/packages/daemon/internal/answerloop/registered_architect_live_test.go
+++ b/packages/daemon/internal/answerloop/registered_architect_live_test.go
@@ -3,7 +3,9 @@
 package answerloop
 
 import (
+	"context"
 	"encoding/json"
+	"errors"
 	"os"
 	"os/exec"
 	"strconv"
@@ -14,6 +16,7 @@
 	"github.com/sjawhar/legion/daemon/internal/dispatch"
 	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
 	"github.com/sjawhar/legion/daemon/internal/ghrepo"
+	"github.com/sjawhar/legion/daemon/internal/store"
 	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
 )
 
@@ -42,7 +45,35 @@
 	if err != nil {
 		t.Fatal(err)
 	}
-	session, _ := e.agentSessionFor("architect", e.cfg.Project, seed.Issue, claim.RoleArchitect, token)
+	session, file := e.agentSessionFor("architect", e.cfg.Project, seed.Issue, claim.RoleArchitect, token)
+	// Have the pre-witness supervisor end this exact native session with a
+	// pause already pending. Only this test's scratch database crosses over.
+	writer := exec.CommandContext(t.Context(), os.Getenv("LEGION_TEST_PREVIOUS_SUPERVISOR"), "-test.v", "-test.run=^TestPauseAcrossSupervisorUpgrade$")
+	writer.Dir = "../daemon"
+	writer.Env = append(os.Environ(), "LEGION_TEST_PAUSE_WRITER=1")
+	seedData, err := json.Marshal(map[string]string{"Project": seed.Project, "Database": e.st.Pool().Config().ConnString(), "Issue": seed.Issue, "Session": session, "SessionFile": file})
+	if err != nil { t.Fatal(err) }
+	writer.Stdin = strings.NewReader(string(seedData))
+	writer.Stdout, writer.Stderr = os.Stdout, os.Stderr
+	if err := writer.Run(); err != nil { t.Fatal(err) }
+	if on, err := e.st.PauseStoppedSession(t.Context(), token, session+"-other"); on || err != nil {
+		t.Fatalf("unselected session marked paused: %v %v", on, err)
+	}
+	pauseState := func(ctx context.Context, who claim.Token, id string) (bool,error) {
+		on, err := e.st.PauseStoppedSession(ctx, who, id)
+		if id != session || who != token || on || !errors.Is(err,store.ErrPauseCauseUnknown) {
+			t.Fatalf("expected unresolved legacy cause for %s session %s: %v %v", who, id, on, err)
+		}
+		return on, err
+	}
+	pauseState(t.Context(), token, session)
+	reads := 0
+	e.cfg.Paused = func() bool { return true }
+	e.cfg.PauseStopped = func(ctx context.Context, who claim.Token, id string) (bool,error) {
+		reads++
+		return pauseState(ctx, who, id)
+	}
+	t.Logf("verified unselected control and ambiguous legacy SQL row before submission: %s %s", seed.Issue,session)
 	// The observer must see this boundary before the parent can submit the
 	// question. Native setup above launches its own RPC processes.
 	if err := exec.CommandContext(t.Context(), "/bin/true", "begin-architect-delivery", seed.Issue).Run(); err != nil {
@@ -74,6 +105,11 @@
 	e.beforeStart = func(cmd *exec.Cmd) { child = cmd }
 	before := len(e.endpoint.requestBodies())
 	e.receive(h)
+	beforeRestart := e.only()
+	if beforeRestart.State != store.QuestionReceived || !beforeRestart.Wake || beforeRestart.Session != session || e.starts.Load() != 0 {
+		t.Fatal("the legacy question did not persist before the worker ran")
+	}
+	e.restart()
 	e.drain()
 	e.restart()
 	e.receive(h)
@@ -86,6 +122,9 @@
 		t.Fatal(err)
 	}
 	calls, q := e.endpoint.requestBodies()[before:], e.only()
+	pauseState(t.Context(), token, session)
+	if reads != 2 || beforeRestart.ID != q.ID { t.Fatalf("legacy replay mismatch reads=%d", reads) }
+	t.Logf("legacy completion store=%s issue=%s session=%s question=%s state=%s pause reads=%d answer starts=%d wakes=%d", seed.Store, seed.Issue, session, q.ID, q.State, reads, e.starts.Load(),len(e.rec.wakes))
 	if q.State != "posted" || q.Session != session || e.starts.Load() != 1 || len(e.rec.wakes) != 0 || len(calls) != 1 ||
 		!strings.Contains(calls[0], "The release answer belongs only to this architect: FACT-architect.") || !strings.Contains(calls[0], turn.Body) {
 		t.Fatalf("registered architect: state=%s, reason=%s, actor=%s, starts=%d, wakes=%d, calls=%d", q.State, q.PassReason, q.Session, e.starts.Load(), len(e.rec.wakes), len(calls))
ENDLEGACY
printf '%s  %s\n' 9429df1dad5bdacc3e5fd531677d1c1bb10885c974621f1f6ff2475f76e731bb "$report/legacy.patch" | sha256sum --check
git apply "$report/legacy.patch"
printf '%s  %s\n' 46401d478a7f4c9b90017e15da0ccd7acb4810b63f287abdfe553117804087ba packages/daemon/internal/daemon/pause_held_role_message_test.go b10b015ea97091201b8ef65ab2ac52306d4a06df4dfe3155074df3f55b4500bd packages/daemon/internal/answerloop/registered_architect_live_test.go | sha256sum --check
cp packages/daemon/internal/daemon/pause_held_role_message_test.go packages/daemon/internal/answerloop/registered_architect_live_test.go "$report/"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
old="$TMPDIR/pre-witness"
mkdir -p "$old"
git show HEAD:packages/daemon/internal/supervise/end.go >"$old/end.go"
printf '%s  %s\n' 7a53ae0c3f753b1ea060033f9c56a92e4198f0e525a62092813c1c4cce3090bc "$old/end.go" | sha256sum --check
git show HEAD:packages/daemon/internal/supervise/pause.go >"$old/pause.go"
printf '%s  %s\n' 7a77c49fbf12a89916d1abbaae1a79ccb793f039f08ca42ce5618bbaf69397a7 "$old/pause.go" | sha256sum --check
git show HEAD:packages/daemon/internal/supervise/sessionrun.go >"$old/sessionrun.go"
printf '%s  %s\n' 336729f22a8a86e00441d1f1b9fdc72982cc083da8c810c3ce38c3eb8c871b39 "$old/sessionrun.go" | sha256sum --check
cat >"$old/overlay.json" <<EOF
{"Replace":{"$PWD/packages/daemon/internal/supervise/end.go":"$old/end.go","$PWD/packages/daemon/internal/supervise/pause.go":"$old/pause.go","$PWD/packages/daemon/internal/supervise/sessionrun.go":"$old/sessionrun.go"}}
EOF
cd packages/daemon
env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -c -overlay "$old/overlay.json" -o "$old/previous" ./internal/daemon
build="$TMPDIR/registered-architect"
env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=3600MiB go test -c -tags=e2e -o "$build" ./internal/answerloop
status=0
env LEGION_TEST_PREVIOUS_SUPERVISOR="$old/previous" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" LEGION_E2E_ANSWER_PROOF_BINARY="$build" GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=3600MiB go test -tags=e2e -timeout 15m -count=1 -v -run '^TestStoppedArchitectAtTheBroker$' ./internal/daemon >"$report/positive.log" 2>&1 || status=1
cat "$report/positive.log"
for backend in files postgres; do
  grep -Fq -- "PASS: TestStoppedArchitectAtTheBroker/$backend" "$report/positive.log" || status=1
  grep -Fq -- "$backend: foreign registrar refused, native session" "$report/positive.log" || status=1
done
if [[ $(grep -c 'foreign registrar denied twice; neither delivery acknowledged' "$report/positive.log") != 2 ]]; then echo 'missing unchanged-registrar controls'; status=1; fi
if grep -q -- '--- SKIP:' "$report/positive.log"; then status=1; fi
for check in 'legacy completion store=files' 'legacy completion store=postgres'; do
 grep -Fq -- "$check" "$report/positive.log" || status=1
done
exit "$status"
