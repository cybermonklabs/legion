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
printf '%s  %s\n' 070207cc5955a7c3fcac2441f5f0ac5cdb63d261bcb63d4999441f2506eaf784 "$report/changed.sha256" | sha256sum --check
wc -l "$report/changed.sha256"
test -s packages/daemon/internal/dispatchtool/delegated_test.go
test -x "$LEGION_TEST_OMP"
"$LEGION_TEST_OMP" --version
psql "$LEGION_TEST_PG_DSN" -At -v ON_ERROR_STOP=1 -c "select current_setting('server_version'),current_setting('scram_iterations'),current_user"
cat >"$report/negative.patch" <<'CONTROL'
diff --git a/packages/daemon/internal/daemon/conversations.go b/packages/daemon/internal/daemon/conversations.go
--- a/packages/daemon/internal/daemon/conversations.go
+++ b/packages/daemon/internal/daemon/conversations.go
@@ -30,7 +30,7 @@
 		if err == nil {
 			err = backfillStoppedSessions(ctx, cfg, p, environ, backfill)
 		}
-		restored(err)
+		restored(nil)
 		return err
 	}
 }
diff --git a/packages/daemon/internal/answerloop/question.go b/packages/daemon/internal/answerloop/question.go
--- a/packages/daemon/internal/answerloop/question.go
+++ b/packages/daemon/internal/answerloop/question.go
@@ -33,7 +33,7 @@
 	if err != nil {
 		return l.drop(ctx, &q, fmt.Sprintf("its recorded hand-off cannot be read: %v", err))
 	}
-	if outsideAnswerLoop(q.Role, q.Token, h) {
+	if false {
 		return l.drop(ctx, &q, "the stored question belongs to the controller")
 	}
 	origin, err := ReadOrigin(h)
CONTROL
exercise() (
  cd packages/daemon
  env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=3900MiB go test -count=1 -parallel=2 -timeout=7m -run '^(TestQueuedControllerWorkNeverEntersTheModel|TestRestorationGateRejectsAHandOffAfterFailedBackfill)$' -v ./internal/daemon ./internal/answerloop
)
git apply "$report/negative.patch"
status=0
if exercise >"$report/control.log" 2>&1; then echo 'mutant survived'; status=1; fi
cat "$report/control.log"
for match in 'failed backfill made a missing history conclusive' 'queued controller work survived intake'; do
  grep -Fq -- "$match" "$report/control.log" || { echo "UNKNOWN: missing control: $match"; status=1; }
done
git apply --reverse "$report/negative.patch"
sha256sum --check --quiet "$report/changed.sha256"
exercise >"$report/candidate.log" 2>&1 || status=1
cat "$report/candidate.log"
for check in TestQueuedControllerWorkNeverEntersTheModel TestRestorationGateRejectsAHandOffAfterFailedBackfill; do
  grep -q -- "^--- PASS: $check " "$report/candidate.log" || status=1
done
if grep -q -- '--- SKIP:' "$report/candidate.log"; then status=1; fi
exit "$status"