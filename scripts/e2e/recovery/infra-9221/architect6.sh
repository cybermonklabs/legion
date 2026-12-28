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
printf '%s  %s\n' 13ea58591100f95d269e7fe2d59f1ad0bd89502a5cd2af35e84524cc6a362299 "$report/changed.sha256" | sha256sum --check
wc -l "$report/changed.sha256"
test -s packages/daemon/internal/dispatchtool/delegated_test.go
test -x "$LEGION_TEST_OMP"
"$LEGION_TEST_OMP" --version
psql "$LEGION_TEST_PG_DSN" -At -v ON_ERROR_STOP=1 -c "select current_setting('server_version'),current_setting('scram_iterations'),current_user"
cd packages/daemon
run() {
  env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -count=1 -parallel=2 -timeout=9m -v -run "$@"
}
status=0
cd ../..
cat >"$report/wrong-actor.patch" <<'MUTATION'
--- a/packages/daemon/internal/answerloop/question.go
+++ b/packages/daemon/internal/answerloop/question.go
@@ -690,7 +690,7 @@
 	if l.holdsAnswer(q, ask.Replies, "the ask's thread") {
 		return nil
 	}
-	return l.dispatchReplyError(l.replyDispatch(q.Session).ReplyOnAsk(ctx, origin.Issue, origin.AskID, q.Session, body))
+	return l.dispatchReplyError(l.replyDispatch(q.Session).ReplyOnAsk(ctx, origin.Issue, origin.AskID, q.ID, body))
 }
 
 func (l *Loop) postInThread(ctx context.Context, q store.AnswerQuestion, origin Origin, body string) error {
MUTATION
git apply "$report/wrong-actor.patch"
cd packages/daemon
run '^TestStoppedArchitectAnswersInItsOriginalThread$' ./internal/answerloop >"$report/negative.log" 2>&1 && status=1
cat "$report/negative.log"
if [[ $(grep -c 'reply to the original question' "$report/negative.log") != 2 ]]; then echo 'UNKNOWN: expected file and SQL wrong-actor failures'; status=1; fi
cd ../..
git apply --reverse "$report/wrong-actor.patch"
cat >"$report/other-session.patch" <<'CONTROL'
--- a/packages/daemon/internal/answerloop/engine_test.go
+++ b/packages/daemon/internal/answerloop/engine_test.go
@@ -159,7 +159,7 @@
 	}
 	memory := "Remember this: the code word is plum."
 	if role == claim.RoleArchitect {
-		memory = "The release answer belongs only to this architect: FACT-architect."
+		memory = "This other session holds FACT-other only."
 	}
 	id, err := client.Prompt(ctx, memory)
 	if err != nil {
CONTROL
git apply "$report/other-session.patch"
cd packages/daemon
run '^TestStoppedArchitectAnswersInItsOriginalThread$' ./internal/answerloop >"$report/other.log" 2>&1 && status=1
cat "$report/other.log"
if [[ $(grep -c 'a1-holds-fact' "$report/other.log") != 2 ]]; then echo 'UNKNOWN: expected both wrong-session controls to fail'; status=1; fi
cd ../..
git apply --reverse "$report/other-session.patch"
cat >"$report/bypass.patch" <<'BOUNDARY'
--- a/packages/daemon/internal/answerloop/question.go
+++ b/packages/daemon/internal/answerloop/question.go
@@ -690,7 +690,7 @@
 	if l.holdsAnswer(q, ask.Replies, "the ask's thread") {
 		return nil
 	}
-	return l.dispatchReplyError(l.replyDispatch(q.Session).ReplyOnAsk(ctx, origin.Issue, origin.AskID, q.Session, body))
+	return l.dispatchReplyError(l.cfg.Dispatch.ReplyOnAsk(ctx, origin.Issue, origin.AskID, q.Session, body))
 }
 
 func (l *Loop) postInThread(ctx context.Context, q store.AnswerQuestion, origin Origin, body string) error {
BOUNDARY
git apply "$report/bypass.patch"
cd packages/daemon
run '^TestStoppedArchitectAnswersInItsOriginalThread$' ./internal/answerloop >"$report/bypass.log" 2>&1 && status=1
cat "$report/bypass.log"
if [[ $(grep -c 'stopped-session authorization: 0 writes' "$report/bypass.log") != 2 ]]; then echo 'UNKNOWN: expected file and SQL delegation bypass failures'; status=1; fi
cd ../..
git apply --reverse "$report/bypass.patch"
cd packages/daemon
run '^Test(StoppedArchitectAnswersInItsOriginalThread|A2PreChangeAnswer|A3DispatchReply|EachAnswerIsPosted|A8DoesNot|A8Restart|A9Second|A20Mentioned|AQuestionHandedOffTwice|AQuestionIsAnsweredOnThePinned|ADirectPost|AStartDuringTheAnswer|UnderADatabaseStore|ARefusedReply|AnswerDelegationRefusal|TheDirectReplyRoutes|AClaudeCodeConversation|AThreadReplyThatAsksNothing|ACommentThreadHolding)' ./internal/answerloop >"$report/positive.log" 2>&1 || status=1
cat "$report/positive.log"
for store in files postgres; do grep -q -- "PASS: TestStoppedArchitectAnswersInItsOriginalThread/$store" "$report/positive.log" || status=1; done
if grep -q -- '--- SKIP:' "$report/positive.log"; then status=1; fi
exit "$status"
