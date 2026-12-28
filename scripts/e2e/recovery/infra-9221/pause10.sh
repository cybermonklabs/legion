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
diff --git a/packages/daemon/internal/store/pause_stops.go b/packages/daemon/internal/store/pause_stops.go
--- a/packages/daemon/internal/store/pause_stops.go
+++ b/packages/daemon/internal/store/pause_stops.go
@@ -135,7 +135,7 @@
 			join project_pause_stops s on s.claim = c.token
 			join project_pauses p on p.id = s.pause_id
 			where c.token = $1 and c.session = $2 and c.state = 'queued' and c.locator is null
-			and p.ended_at is null and (s.ended_at is null or s.ended_as = 'stopped')
+			and p.ended_at is null and false
 		)`, string(token), session).Scan(&held)
 		return held, err
 	})
CONTROL
exercise() (
  cd packages/daemon
  env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=3900MiB go test -count=1 -parallel=2 -timeout=7m -run '^(TestPausedAnswerWakeStaysWithTheStoppedSessionUntilResume)$' -v ./internal/daemon
)
git apply "$report/negative.patch"
status=0
if exercise >"$report/control.log" 2>&1; then echo 'mutant survived'; status=1; fi
cat "$report/control.log"
for match in 'pause stop for ses-'; do
  grep -Fq -- "$match" "$report/control.log" || { echo "UNKNOWN: missing control: $match"; status=1; }
done
git apply --reverse "$report/negative.patch"
sha256sum --check --quiet "$report/changed.sha256"
exercise >"$report/candidate.log" 2>&1 || status=1
cat "$report/candidate.log"
for check in TestPausedAnswerWakeStaysWithTheStoppedSessionUntilResume; do
  grep -q -- "^--- PASS: $check " "$report/candidate.log" || status=1
done
if grep -q -- '--- SKIP:' "$report/candidate.log"; then status=1; fi
exit "$status"