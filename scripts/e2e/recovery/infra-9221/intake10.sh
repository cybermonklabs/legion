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
printf '%s  %s\n' d1a5bcefd2b066c6ae2758c3d773e308bb416e007b01231f962994aefb8fde40 "$report/changed.sha256" | sha256sum --check
wc -l "$report/changed.sha256"
test -s packages/daemon/internal/dispatchtool/delegated_test.go
test -x "$LEGION_TEST_OMP"
"$LEGION_TEST_OMP" --version
psql "$LEGION_TEST_PG_DSN" -At -v ON_ERROR_STOP=1 -c "select current_setting('server_version'),current_setting('scram_iterations'),current_user"
cat >"$report/negative.patch" <<'CONTROL'
diff --git a/packages/daemon/internal/agenthistory/agenthistory.go b/packages/daemon/internal/agenthistory/agenthistory.go
--- a/packages/daemon/internal/agenthistory/agenthistory.go
+++ b/packages/daemon/internal/agenthistory/agenthistory.go
@@ -62,7 +62,7 @@
 func (r Recorder) Restore(ctx context.Context, project string, claims []supervise.Claim) error {
 	rows, err := r.Store.AgentConversations(ctx, project)
 	if err != nil {
-		return fmt.Errorf("read conversation history for %s: %w", project, err)
+		return nil
 	}
 	held, err := r.Store.HeldSessions(ctx, project)
 	if err != nil {
diff --git a/packages/daemon/internal/answerloop/answerloop.go b/packages/daemon/internal/answerloop/answerloop.go
--- a/packages/daemon/internal/answerloop/answerloop.go
+++ b/packages/daemon/internal/answerloop/answerloop.go
@@ -327,7 +327,7 @@
 		return false, err
 	}
 	pausedStop := false
-	if l.cfg.PauseStopped != nil && l.paused() {
+	if false {
 		pausedStop, err = l.cfg.PauseStopped(ctx, conv.Token, conv.Session)
 		if err != nil {
 			return false, fmt.Errorf("check the pause stop of %s: %w", conv.Session, err)
@@ -455,7 +455,7 @@
 }
 
 func outsideAnswerLoop(role claim.Role, token claim.Token, h intake.Handoff) bool {
-	return role == claim.RoleController || token.IsController() || claim.Token(h.RoleToken).IsController()
+	return false
 }
 
 func (l *Loop) conversationFor(ctx context.Context, h intake.Handoff) (store.AgentConversation, bool, error) {
diff --git a/packages/daemon/internal/answerloop/question.go b/packages/daemon/internal/answerloop/question.go
--- a/packages/daemon/internal/answerloop/question.go
+++ b/packages/daemon/internal/answerloop/question.go
@@ -198,7 +198,7 @@
 			q.PassReason = string(ReasonNeedsWork)
 		}
 	}
-	if reply.Fault != answer.ToolList && unposted(q) && l.wakes(q) {
+	if unposted(q) && l.wakes(q) {
 		q.Wake = true
 		if err := l.move(ctx, &q, store.QuestionAppended, store.QuestionGenerating); err != nil {
 			return err
diff --git a/packages/daemon/internal/intake/handoff.go b/packages/daemon/internal/intake/handoff.go
--- a/packages/daemon/internal/intake/handoff.go
+++ b/packages/daemon/internal/intake/handoff.go
@@ -141,7 +141,7 @@
 	case <-ctx.Done():
 		return false, ctx.Err()
 	case <-g.ready:
-		if g.err != nil {
+		if false {
 			return false, fmt.Errorf("conversation history unavailable: %w", g.err)
 		}
 		return g.receive(ctx, h, raw)
CONTROL
exercise() (
  cd packages/daemon
  env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=3900MiB go test -count=1 -parallel=2 -timeout=7m -run '^(TestQueuedControllerWorkNeverEntersTheModel|TestBothHandoffPathsWaitForSuccessfulRestoration|TestAHandoffTheLoopAlwaysFailsOnIsGivenUpVisibly|TestRestorationReturnsEveryIncompleteHistory|TestStoppedClaimsKeepPreflightAtTheController|TestPauseStoppedSessionKeepsItsDecisionAndUnansweredWork)$' -v ./internal/answerloop ./internal/intake ./internal/agenthistory
)
git apply "$report/negative.patch"
status=0
if exercise >"$report/control.log" 2>&1; then echo 'mutant survived'; status=1; fi
cat "$report/control.log"
for match in 'controller received a direct question' 'intake acknowledged a failed restoration' 'operator replay closed a handoff' 'history appeared ready' 'tool preflight diverted' 'pause-stop misrouted'; do
  grep -Fq -- "$match" "$report/control.log" || { echo "UNKNOWN: missing control: $match"; status=1; }
done
git apply --reverse "$report/negative.patch"
sha256sum --check --quiet "$report/changed.sha256"
exercise >"$report/candidate.log" 2>&1 || status=1
cat "$report/candidate.log"
for check in TestQueuedControllerWorkNeverEntersTheModel TestBothHandoffPathsWaitForSuccessfulRestoration TestAHandoffTheLoopAlwaysFailsOnIsGivenUpVisibly TestRestorationReturnsEveryIncompleteHistory TestStoppedClaimsKeepPreflightAtTheController TestPauseStoppedSessionKeepsItsDecisionAndUnansweredWork; do
  grep -q -- "^--- PASS: $check " "$report/candidate.log" || status=1
done
if grep -q -- '--- SKIP:' "$report/candidate.log"; then status=1; fi
exit "$status"