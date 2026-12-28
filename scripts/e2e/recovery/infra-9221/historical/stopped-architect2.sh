set -euo pipefail
report=/work/receipt-evidence
mkdir -p "$report"
test "$(git rev-parse HEAD)" = 21636fee4e01c451bf1b6304a5b23e73b2194103
printf 'Receipt base %s / patch %s
' "$(git rev-parse HEAD)" "$(sha256sum /work/in/answers2.patch)"
test -n "${DISPATCH_TEST_DATABASE_URL:?}"
test -n "${LEGION_TEST_PG_DSN:?}"
git apply /work/in/answers2.patch
cd packages/daemon
run() {
  env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -count=1 -parallel=2 -timeout=9m -v -run "$@"
}
status=0
cd ../..
cat >"$report/wrong-actor.patch" <<'MUTATION'
--- a/packages/daemon/internal/answerloop/question.go
+++ b/packages/daemon/internal/answerloop/question.go
@@ -554,7 +554,7 @@
 func (l *Loop) postOnDispatch(ctx context.Context, q store.AnswerQuestion, origin Origin, body string) error {
 	switch origin.Kind {
 	case KindMessage:
-		return l.dispatchReplyError(l.replyDispatch(q.Session).ReplyToMessage(ctx, origin.MessageID, origin.Attempt, q.Session, body))
+		return l.dispatchReplyError(l.replyDispatch(q.Session).ReplyToMessage(ctx, origin.MessageID, origin.Attempt, q.ID, body))
 	case KindMention:
 		if origin.Direct {
 			return l.dispatchReplyError(l.replyDispatch(q.Session).ReplyToDirectPost(ctx, origin.CommentID, origin.Target, origin.Attempt, q.Session, body))
MUTATION
git apply "$report/wrong-actor.patch"
cd packages/daemon
run '^TestStoppedArchitectAnswersInItsOriginalThread$' ./internal/answerloop >"$report/negative.log" 2>&1 && status=1
cat "$report/negative.log"
if [[ $(grep -c 'reply to the original question' "$report/negative.log") != 2 ]]; then echo 'UNKNOWN: expected file and SQL wrong-actor failures'; status=1; fi
cd ../..
git apply --reverse "$report/wrong-actor.patch"
cd packages/daemon
run '^Test(StoppedArchitectAnswersInItsOriginalThread|A2PreChangeAnswer|A3DispatchReply|EachAnswerIsPosted|A8DoesNot|A8Restart|A9Second|A20Mentioned|AQuestionHandedOffTwice|AQuestionIsAnsweredOnThePinned|ADirectPost|AStartDuringTheAnswer|UnderADatabaseStore|ARefusedReply|AnswerDelegationRefusal|TheDirectReplyRoutes|AClaudeCodeConversation|AThreadReplyThatAsksNothing|ACommentThreadHolding)' ./internal/answerloop >"$report/positive.log" 2>&1 || status=1
cat "$report/positive.log"
for store in files postgres; do grep -q -- "PASS: TestStoppedArchitectAnswersInItsOriginalThread/$store" "$report/positive.log" || status=1; done
if grep -q -- '--- SKIP:' "$report/positive.log"; then status=1; fi
exit "$status"
