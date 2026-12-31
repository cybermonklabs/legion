echo "== the changelog fragments and the guides' line breaks"
mkdir -p /tmp/ci-bin && curl -fsSL https://github.com/miniscruff/changie/releases/download/v1.26.0/changie_1.26.0_linux_amd64.tar.gz | tar -xz -C /tmp/ci-bin changie
PATH="/tmp/ci-bin:$PATH" bash .github/scripts/changelog-fragments.test.sh 2>&1 | tail -4
bun install --frozen-lockfile --ignore-scripts >/tmp/bun.log 2>&1 || tail -3 /tmp/bun.log
bun test scripts/semantic-line-breaks.guides.test.ts 2>&1 | tail -6
bun scripts/semantic-line-breaks.ts packages/daemon/ARCHITECTURE.md docs/kubernetes/a-pod-no-reader-can-read.md; echo "exit $?"
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" GOFLAGS=-mod=readonly
cd packages/daemon || exit 1
quiet() { grep -vE '^time=|^\{|^go: downloading'; }
echo "== gofmt -l"
gofmt -l .
echo "== go vet ./..."
go vet ./... 2>&1 | quiet | head -40; echo "exit ${PIPESTATUS[0]}"
echo "== go vet -tags e2e ./internal/daemon ./internal/intake"
go vet -tags e2e ./internal/daemon ./internal/intake 2>&1 | quiet | head -40; echo "exit ${PIPESTATUS[0]}"
files="catch_up_*_test.go closed_child_*_test.go commit_outcome_test.go goal_check_lifecycle_test.go hook_prompt_test.go kept_*_test.go notice_*_test.go outbox_*_test.go outbox_test.go owner_notice_end_test.go phase_ended_test.go podupdate_ask_test.go refusal_key_test.go retired_notice_parity_test.go servicetoken_test.go stored_notices_test.go wake_catch_up_test.go"
names=$(cd internal/daemon && grep -hoE '^func Test[A-Za-z0-9_]+\(t \*testing\.T\)' $files | sed -E 's/^func (Test[A-Za-z0-9_]+).*/\1/' | sort -u | paste -sd'|' -)
echo "== internal/daemon: $(echo "$names" | tr '|' '\n' | wc -l) tests by name in one process"
go test -vet=off -count=1 -timeout 1500s ./internal/daemon -run "^($names)$" >/tmp/daemon.log 2>&1; echo "exit $?"
grep -E '^ *--- FAIL|^ok|^FAIL|^panic|build failed|cannot|undefined|_test.go:[0-9]+:' /tmp/daemon.log | cut -c1-450 | head -60
echo "== the model's reach"
go test -vet=off -count=1 -timeout 900s ./internal/daemon -run '^(TestKeptDecisionsReachTheCurrentArchitectOnce|TestKeptDecisionsRegressionSeeds)$' -v 2>&1 | grep -E 'fault marker|seeds of [0-9]+ steps|seeds reached a failed|^ok|^FAIL|^--- ' | cut -c1-1200
cp -r internal /tmp/internal.clean
mutant() {
	local what="$1" file="$2" from="$3" to="$4" run="$5"
	echo "== mutant: $what"
	FROM="$from" TO="$to" perl -0pi -e 'BEGIN{$n=0} $n+=s/\Q$ENV{FROM}\E/$ENV{TO}/; END{print STDERR "applied $n\n"}' "$file"
	go test -vet=off -count=1 -timeout 600s ./internal/daemon -run "$run" 2>&1 | grep -E '^ *--- FAIL|^ok|^FAIL|build failed|_test.go:[0-9]+:|\.go:[0-9]+:[0-9]+:' | cut -c1-260 | head -14
	cp "/tmp/internal.clean/${file#internal/}" "$file"
}
mutant "endedUnread answers no" internal/daemon/parked_decision.go 'if notice.CatchUp.Kept == nil {
		return false, nil
	}
	_, key' 'if notice.CatchUp.Kept != nil {
		return false, nil
	}
	_, key' '^TestACatchUpThatNobodyReadIsNotSentAgain$'
mutant "the closed child keeps no key" internal/daemon/closed_child_notice_composition.go 'store.KeepPublishedNoticeKey(ctx, r.pool, row.FirstPublish.DedupeKey); err != nil' 'store.KeepPublishedNoticeKey(ctx, r.pool, row.FirstPublish.DedupeKey+"0"); err != nil' '^(TestEachNoticeOfTheClosedChildKeepsItsKey|TestAStoredNoticeEndsAClosedChildCheckNoticeOnlyUnderAKeyTheDaemonKept)$'
mutant "a stored notice under any key ends a notice" internal/daemon/notice_exceptions.go 'if err != nil || !kept {
			return reportedNotice{}, false, err' 'if err != nil {
			return reportedNotice{}, kept, err' '^TestAStoredNoticeEndsAClosedChildCheckNotice'
mutant "the key kept is not the saved one" internal/daemon/outbox.go 'store.KeepPublishedNoticeKey(ctx, r.pool, first.DedupeKey); err != nil {
		return fmt.Errorf("keep the key of the notice' 'store.KeepPublishedNoticeKey(ctx, r.pool, dedupeKey); err != nil {
		return fmt.Errorf("keep the key of the notice' '^TestANoticeTriesItsSavedPublicationAgainUnderTheKeyItKept$'
mutant "a copy writes no wake line" internal/daemon/notice_exceptions.go 'if !payload.PacedAt.IsZero() {' 'if !payload.PacedAt.IsZero() && payload.ResendOf == 0 {' '^TestACopyOfAPacedCatchUpWritesItsOneWakeLine$'
echo "== done"
