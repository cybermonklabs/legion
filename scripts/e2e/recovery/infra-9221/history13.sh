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
printf '%s  %s\n' e6e3aa395fb8f59f5184860b106dea1d60c8baefe6b2c9ae067144325a0f4b27 "$report/changed.sha256" | sha256sum --check
wc -l "$report/changed.sha256"
test -s packages/daemon/internal/dispatchtool/delegated_test.go
test -x "$LEGION_TEST_OMP"
"$LEGION_TEST_OMP" --version
psql "$LEGION_TEST_PG_DSN" -At -v ON_ERROR_STOP=1 -c "select current_setting('server_version'),current_setting('scram_iterations'),current_user"
cat >"$report/negative.patch" <<'CONTROL'
diff --git a/packages/daemon/internal/agenthistory/backfill.go b/packages/daemon/internal/agenthistory/backfill.go
--- a/packages/daemon/internal/agenthistory/backfill.go
+++ b/packages/daemon/internal/agenthistory/backfill.go
@@ -51,7 +51,11 @@
 		content, found, err := ompsessions.Read(ctx, conn, session.Path)
 		switch {
 		case err != nil:
-			return fmt.Errorf("backfill conversation %s: %w", session.Path, err)
+			if ctx.Err() != nil {
+				return ctx.Err()
+			}
+			b.skip(session.Path, fmt.Sprintf("its content could not be read: %v", err))
+			continue
 		case !found:
 			b.skip(session.Path, "the session table no longer holds it")
 			continue
@@ -76,7 +80,8 @@
 			if errors.Is(err, fs.ErrNotExist) && path == dir {
 				return filepath.SkipDir
 			}
-			return fmt.Errorf("list %s: %w", path, err)
+			b.skip(path, fmt.Sprintf("it could not be listed: %v", err))
+			return nil
 		}
 		if ctx.Err() != nil {
 			return ctx.Err()
@@ -90,11 +95,13 @@
 			b.skip(path, subagentSession(parent))
 			return nil
 		case err != nil && !errors.Is(err, fs.ErrNotExist):
-			return fmt.Errorf("check enclosing session of %s: %w", path, err)
+			b.skip(path, fmt.Sprintf("whether it is a subagent's session could not be checked: %v", err))
+			return nil
 		}
 		head, err := ompsessions.DescribeFile(path, false)
 		if err != nil {
-			return fmt.Errorf("read %s: %w", path, err)
+			b.skip(path, fmt.Sprintf("it could not be read: %v", err))
+			return nil
 		}
 		role, issue, why := b.qualify(head)
 		if why != "" {
@@ -103,14 +110,16 @@
 		}
 		switch source, err := fileSeanceSource(path); {
 		case err != nil:
-			return fmt.Errorf("read %s: %w", path, err)
+			b.skip(path, fmt.Sprintf("it could not be read: %v", err))
+			return nil
 		case source != "":
 			b.skip(path, seanceConsult(source))
 			return nil
 		}
 		whole, err := ompsessions.DescribeFile(path, true)
 		if err != nil {
-			return fmt.Errorf("read %s: %w", path, err)
+			b.skip(path, fmt.Sprintf("it could not be read: %v", err))
+			return nil
 		}
 		return b.recordOMP(ctx, path, whole, role, issue)
 	})
diff --git a/packages/daemon/internal/answerloop/answerloop.go b/packages/daemon/internal/answerloop/answerloop.go
--- a/packages/daemon/internal/answerloop/answerloop.go
+++ b/packages/daemon/internal/answerloop/answerloop.go
@@ -424,6 +424,11 @@
 	return env.DedupeKey, fmt.Sprintf("%s sent you, in %s, while you were stopped:\n%s", sender, where, words)
 }
 
+func answeredNote(o Origin) string {
+	return fmt.Sprintf("\n\nThe Legion daemon already answered the question in this message for you, from your conversation, which holds the answer, "+
+		"and posted that answer in your name in %s (%s): do not answer it again.", o.Where, o.Ref)
+}
+
 func (l *Loop) keepForAsker(ctx context.Context, h intake.Handoff, conv store.AgentConversation, d Origin) (dropped bool, err error) {
 	err = l.replyEnvoy(d.Sender).Send(ctx, notify.Message{
 		Target: conv.Session, SourceSession: d.Sender, Text: d.Text, InReplyTo: h.Envelope.InReplyTo,
diff --git a/packages/daemon/internal/answerloop/question.go b/packages/daemon/internal/answerloop/question.go
--- a/packages/daemon/internal/answerloop/question.go
+++ b/packages/daemon/internal/answerloop/question.go
@@ -360,7 +360,7 @@
 	return l.post(ctx, q, origin)
 }
 
-func heldDecision(q store.AnswerQuestion, posted bool) (record.AgentMessageDecision, error) {
+func heldDecision(q store.AnswerQuestion) (record.AgentMessageDecision, error) {
 	h, err := intake.DecodeHandoff(q.Handoff)
 	if err != nil {
 		return record.AgentMessageDecision{}, err
@@ -372,14 +372,6 @@
 	decision, err := readDecision(event)
 	if err != nil {
 		return record.AgentMessageDecision{}, err
-	}
-	if posted {
-		// The resumed conversation already has the complete exchange. Only
-		// selections are separate from the person's free-form question.
-		decision.Text = "Act on the decision in your saved conversation at " + decision.Ref + ". The daemon already answered the question there."
-		if a := event.Payload.Answer; a != nil && len(a.Selected) > 0 {
-			decision.Text = "Selected: " + strings.Join(a.Selected, "; ") + "\n" + decision.Text
-		}
 	}
 	decision.Relayed = q.DecisionRelayed
 	return decision, nil
@@ -553,7 +545,7 @@
 	// owed to the agent after the answer reached its original thread.
 	q.Wake = q.HoldsDecision
 	if q.Wake {
-		if err := l.wakeFor(ctx, q, origin, "", true); err != nil {
+		if err := l.wakeFor(ctx, q, wakeMessage(origin)+answeredNote(origin)); err != nil {
 			return err
 		}
 	}
@@ -678,25 +670,21 @@
 	if err != nil {
 		return fmt.Errorf("read the writes of the question %s, to name them to the released %s: %w", q.ID, q.Session, err)
 	}
-	if err := l.wakeFor(ctx, q, origin, writesNote(writes, dispatchWrites), false); err != nil {
+	if err := l.wakeFor(ctx, q, wakeMessage(origin)+writesNote(writes, dispatchWrites)); err != nil {
 		return err
 	}
 	return l.move(ctx, &q, store.QuestionWoken, store.QuestionAppended)
 }
 
-func (l *Loop) wakeFor(ctx context.Context, q store.AnswerQuestion, origin Origin, note string, posted bool) error {
-	wake := Wake{Key: q.ID, Issue: q.Issue, Role: q.Role, Token: q.Token, Session: q.Session}
+func (l *Loop) wakeFor(ctx context.Context, q store.AnswerQuestion, text string) error {
+	wake := Wake{Key: q.ID, Issue: q.Issue, Role: q.Role, Token: q.Token, Session: q.Session, Text: text}
 	if q.HoldsDecision {
-		decision, err := heldDecision(q, posted)
+		decision, err := heldDecision(q)
 		if err != nil {
 			return fmt.Errorf("read the decision %s holds for its agent's wake: %w", q.ID, err)
 		}
 		wake.Decision = &decision
-		if posted {
-			origin.Text = decision.Text
-		}
-	}
-	wake.Text = wakeMessage(origin) + note
+	}
 	if err := l.cfg.Wakes.Wake(ctx, wake); err != nil {
 		return fmt.Errorf("give the question %s to the released %s: %w", q.ID, q.Session, err)
 	}
CONTROL
exercise() (
  cd packages/daemon
  env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -count=1 -parallel=2 -timeout=8m -run "$1" -v ./internal/answerloop ./internal/agenthistory ./internal/intake
)
git apply "$report/negative.patch"
status=0
if exercise '^(TestIdleReleasedAgentsDecisionThatAlsoAsksIsGivenOnceItsAnswerIsIn|TestPauseStoppedSessionKeepsItsDecisionAndUnansweredWork|TestBackfillDoesNotLoseASessionWhoseFullReadFails|TestBackfillDoesNotLoseAnUnreadableSessionFile)$' >"$report/control.log" 2>&1; then echo 'previous source passed the regression tests'; status=1; fi
cat "$report/control.log"
for match in 'backfill hid the failed full session read' 'backfill ignored an unreadable session file' 'answered question reached the wake a second time' 'paused wake repeated the question or lost its decision'; do
  grep -Fq -- "$match" "$report/control.log" || { echo "UNKNOWN: missing challenge: $match"; status=1; }
done
git apply --reverse "$report/negative.patch"
sha256sum --check --quiet "$report/changed.sha256"
exercise '^(TestIdleReleasedAgentsDecisionThatAlsoAsksIsGivenOnceItsAnswerIsIn|TestPauseStoppedSessionKeepsItsDecisionAndUnansweredWork|TestBackfillDoesNotLoseASessionWhoseFullReadFails|TestBackfillDoesNotLoseAnUnreadableSessionFile|TestBackfillRecordsTitledOMPSessionsOfTheTableAndSkipsTheRest|TestBackfillRecordsTitledOMPSessionFilesAndSkipsTheRest|TestIdleReleasedAgentsWakeNamesTheDecisionItGives|TestReleasedNumberedAgentsHeldDecisionReplyWakesItsOwnClaim|TestBothHandoffPathsWaitForSuccessfulRestoration)$' >"$report/candidate.log" 2>&1 || status=1
cat "$report/candidate.log"
for check in TestIdleReleasedAgentsDecisionThatAlsoAsksIsGivenOnceItsAnswerIsIn TestPauseStoppedSessionKeepsItsDecisionAndUnansweredWork TestBackfillDoesNotLoseASessionWhoseFullReadFails TestBackfillDoesNotLoseAnUnreadableSessionFile TestBackfillRecordsTitledOMPSessionsOfTheTableAndSkipsTheRest TestBackfillRecordsTitledOMPSessionFilesAndSkipsTheRest TestIdleReleasedAgentsWakeNamesTheDecisionItGives TestReleasedNumberedAgentsHeldDecisionReplyWakesItsOwnClaim TestBothHandoffPathsWaitForSuccessfulRestoration; do
  grep -q -- "^--- PASS: $check " "$report/candidate.log" || { echo "UNKNOWN: no pass for $check"; status=1; }
done
if grep -q -- '--- SKIP:' "$report/candidate.log"; then status=1; fi
exit "$status"
