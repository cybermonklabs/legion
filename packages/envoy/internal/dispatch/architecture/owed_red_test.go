package architecture

// RED PORTS (INFRA-3663 round 4, never merged): the six architecture design tests of round 4
// (owed_test.go at 2341669f) written against 59d9bdc4's API, each with the new test's observable
// assertion. At 59d9bdc4 a source's mark is succeeded_at = null, a source is owed a read when the
// importer's pass would read it (unreadSources: no success since a mark, or no read for a day),
// and a wake is that pass (syncAll). The old head has no claims, so the new tests' lapse of a
// claim has nothing to move here.

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type headCounter struct {
	next  http.Handler
	heads atomic.Int64
}

func (c *headCounter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/commits/") {
		c.heads.Add(1)
	}
	c.next.ServeHTTP(w, r)
}

// countedProcesses is twoProcesses with a count of the head lookups both processes send.
func countedProcesses(t *testing.T, branch *movingBranch) (a, b *Importer, database *store.Store, heads *headCounter) {
	t.Helper()
	heads = &headCounter{next: branch.handler()}
	client := newGitHubClient(t, heads)
	database = storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('CORE', 'legion/arch', 'main', 11, '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	a, b = NewImporter(database, client, events.NewBroker()), NewImporter(database, client, events.NewBroker())
	t.Cleanup(a.Close)
	t.Cleanup(b.Close)
	return a, b, database, heads
}

// owedWhere is 59d9bdc4's unreadSources condition: the rows its pass reads.
const owedWhere = `enabled and (succeeded_at is null or last_sync_at is null or last_sync_at < now() - interval '24 hours')`

func owedSources(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select project_key || ' ' || repo from architecture_sources where `+owedWhere+` order by project_key, id
	`)
	if err != nil {
		t.Fatalf("read the owed sources: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the owed sources: %v", err)
	}
	return owed
}

func requireNothingOwed(t *testing.T, database *store.Store, what string) {
	t.Helper()
	if owed := owedSources(t, database); len(owed) != 0 {
		t.Fatalf("after %s the sources %v are still owed a read; want none", what, owed)
	}
}

func coreOwed(t *testing.T, database *store.Store) bool {
	t.Helper()
	for _, source := range owedSources(t, database) {
		if source == "CORE "+archRepo {
			return true
		}
	}
	return false
}

// drainOwed is 59d9bdc4's wake: the pass, which reads each source it owes.
func drainOwed(t *testing.T, importer *Importer) {
	t.Helper()
	syncAll(context.Background(), importer)
	waitForPushWorkers(t, importer)
}

func syncedEvents(t *testing.T, database *store.Store) int {
	t.Helper()
	synced := 0
	for _, event := range projectEvents(t, database) {
		if strings.HasPrefix(event, "architecture.synced ") {
			synced++
		}
	}
	return synced
}

// Port of round 4's test 1. The old head's mark of an end of access is its succeeded_at = null,
// written by Revoked after the intake's authority transaction commits; the database refuses that
// mark once.
func TestAnEndOfAccessWhoseMarkFailsIsAppliedAgainAndReadsItsSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	if _, err := database.Pool.Exec(ctx, `
		create sequence refused_marks;
		create function refuse_the_first_mark() returns trigger language plpgsql as $$
		begin
			if nextval('refused_marks') = 1 then
				raise exception 'the test refuses the first mark';
			end if;
			return new;
		end $$;
		create trigger refuse_the_first_mark before update on architecture_sources
			for each row when (new.succeeded_at is null and old.succeeded_at is not null) execute function refuse_the_first_mark();
	`); err != nil {
		t.Fatalf("make the database refuse the first mark: %v", err)
	}
	fake.installationStatus = http.StatusNotFound
	pushes := startPushBus(t, importer, database)
	installation := map[string]any{"id": float64(11), "account": map[string]any{"login": "legion"}}
	arch := map[string]any{"id": float64(7), "name": "arch", "full_name": archRepo, "private": true,
		"owner": map[string]any{"login": "legion"}}
	pushes.publishGitHub(t, "installation", "end-refused-once", "end-refused-once-1",
		map[string]any{"action": "deleted", "installation": installation, "repositories": []any{arch}})
	pushes.awaitHandedOver(t)
	waitForPushWorkers(t, importer)
	if recorded := recordedImport(t, database); !strings.Contains(recorded, " failed: ") {
		t.Fatalf("after the end of access and its redelivery the source records %s; want GitHub's refusal of its read", recorded)
	}
	requireNothingOwed(t, database, "the read the redelivered end of access woke")
}

// Port of round 4's test 2.
func TestAGrantDeliveryReceivedTwiceReadsItsSourcesOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	fake.commit = commitTwo
	pushes := startPushBus(t, importer, database)
	body := map[string]any{"action": "created", "installation": map[string]any{"id": float64(11), "account": map[string]any{"login": "legion"}},
		"repositories": []any{map[string]any{"id": float64(7), "name": "arch", "full_name": archRepo}}}
	before := countsOf(fake)
	pushes.publishGitHub(t, "installation", "grant-once", "grant-once-1", body)
	pushes.awaitHandedOver(t)
	waitForPushWorkers(t, importer)
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the grant made %+v GitHub calls; want 1 head lookup", made)
	}
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Fatalf("after the grant the source holds %s; want %s", got, commitTwo)
	}
	pushes.publishGitHub(t, "installation", "grant-once", "grant-once-2", body)
	pushes.awaitHandedOver(t)
	waitForPushWorkers(t, importer)
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the grant's delivery received twice made %+v GitHub calls; want 1 head lookup, the first receipt's", made)
	}
}

// Port of round 4's test 3. The old head has no claim to lapse: the other process's pass reads
// the source A's push marked.
func TestAFailoverReadsASourceAtMostTwiceForOnePush(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	a, b, database, heads := countedProcesses(t, branch)

	branch.holdNextHeadLookup()
	if err := a.Pushed(ctx, archRepo, "main", nil); err != nil {
		t.Fatalf("Pushed answered %v; want nil", err)
	}
	branch.waitHeld(t)
	branch.moveHead(commitTwo)
	drainOwed(t, b)
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Fatalf("after the other process's read the source holds %q; want %s", got, commitTwo)
	}
	branch.releaseHeld()
	waitForPushWorkers(t, a)

	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Fatalf("after the stalled read woke the source holds %q; want %s: the stalled read, whose claim the other process took, stored its older head", got, commitTwo)
	}
	if got := heads.heads.Load(); got != 2 {
		t.Fatalf("one push across a stalled process cost %d head lookups; want 2: the stalled read's and the one that stored", got)
	}
	if got := syncedEvents(t, database); got != 1 {
		t.Fatalf("one push across a stalled process appended %d architecture.synced events; want 1", got)
	}
	requireNothingOwed(t, database, "both reads")
}

// Port of round 4's test 4. The old head retries a push's import 4 times in memory
// (importer.retryWait, made quick here) and has no retry time on the row, so the port checks
// what the new test's backoff checks rest on: the source stays owed after reads GitHub did not
// answer, and the next wake once GitHub answers reads and stores it.
func TestAReadGitHubFailsBacksOffThenReadsOnceGitHubAnswers(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, files: validFiles(), treeStatus: http.StatusBadGateway}
	importer, database := newImporterFixture(t, fake)
	importer.retryWait = time.Millisecond
	pushImport(t, importer)
	if owed := coreOwed(t, database); !owed {
		t.Errorf("after the reads GitHub failed (%s) the source is owed %t; want owed", recordedImport(t, database), owed)
	}

	fake.treeStatus = 0
	before := countsOf(fake)
	drainOwed(t, importer)
	if recorded := recordedImport(t, database); recorded != commitOne {
		t.Fatalf("after GitHub answered the source records %s, and the wake made %+v GitHub calls; want an import of %s",
			recorded, countsOf(fake).since(before), commitOne)
	}
	if owed := coreOwed(t, database); owed {
		t.Fatalf("after the read GitHub answered the source is owed %t; want not owed", owed)
	}
}

// Port of round 4's test 5. The old head has no answered_at: its last_sync_at is the last read's
// stamp, so the setup moves it 1 hour back and the last success 30 hours back. Each process runs
// 59d9bdc4's Run, its start pass and hourly pass under the architecture-import duty lease, on
// its own frozen clock.
func TestTheHourlyMarkOfTwoProcessesReadsAStaleSourceOnceByTheDatabasesClock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	fake := &fakeSource{t: t, files: validFiles()}
	a, database := newImporterFixture(t, fake)
	b := restartedImporter(t, a)
	if answer := syncCore(ctx, a); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	if _, err := database.Pool.Exec(ctx, `
		update architecture_sources set succeeded_at = now() - interval '30 hours', last_sync_at = now() - interval '1 hour'
	`); err != nil {
		t.Fatalf("set the source's last success 30 hours and its last read 1 hour back: %v", err)
	}
	startA, startB := time.Now().Add(-48*time.Hour), time.Now().Add(-47*time.Hour-30*time.Minute)
	clockA, clockB := clocktest.New(startA), clocktest.New(startB)
	a.Clock, b.Clock = clockA, clockB
	leasesA, leasesB := architectureLeases(t, database), architectureLeases(t, database)
	done := make(chan struct{}, 2)
	for _, process := range []struct {
		importer *Importer
		leases   duty.Leases
	}{{a, leasesA}, {b, leasesB}} {
		go func() {
			Run(ctx, process.importer, process.leases, 0)
			done <- struct{}{}
		}()
	}
	t.Cleanup(func() {
		cancel()
		<-done
		<-done
	})
	clockA.AwaitArmedAt(t, "A's hourly pass to arm", startA.Add(time.Hour))
	clockB.AwaitArmedAt(t, "B's hourly pass to arm", startB.Add(time.Hour))
	waitForPushWorkers(t, a)
	waitForPushWorkers(t, b)
	before := countsOf(fake)
	if _, heads := fake.lookups(); heads != 1 {
		t.Fatalf("the start passes of two processes over a source read an hour ago made %d head lookups in all; want 1, the first import's", heads)
	}

	ageSync(t, database, "25 hours")
	clockA.Advance(time.Hour)
	clockA.AwaitArmedAt(t, "A's next hourly pass to arm", startA.Add(2*time.Hour))
	clockB.Advance(time.Hour)
	clockB.AwaitArmedAt(t, "B's next hourly pass to arm", startB.Add(2*time.Hour))
	testwait.Until(t, "the read the hourly passes made", func() (gitHubCounts, bool) {
		made := countsOf(fake).since(before)
		return made, made.heads >= 1
	})
	waitForPushWorkers(t, a)
	waitForPushWorkers(t, b)
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the hourly passes of two processes over a source last read 26 hours ago made %+v GitHub calls; want 1 head lookup", made)
	}
	requireNothingOwed(t, database, "the read the hourly passes made")
}

// Port of round 4's test 6. The mark during the read is the old head's own (and the release
// before's): succeeded_at = null.
func TestAMarkDuringAReadIsReadAgainAfterIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	a, _, database, heads := countedProcesses(t, branch)

	branch.holdNextHeadLookup()
	if err := a.Pushed(ctx, archRepo, "main", nil); err != nil {
		t.Fatalf("Pushed answered %v; want nil", err)
	}
	branch.waitHeld(t)
	if _, err := database.Pool.Exec(ctx, `
		update architecture_sources set succeeded_at = null
		where project_key = 'CORE' and repo = $1
	`, archRepo); err != nil {
		t.Fatalf("mark the source during the read: %v", err)
	}
	branch.moveHead(commitTwo)
	branch.releaseHeld()
	waitForPushWorkers(t, a)

	if got := heads.heads.Load(); got != 2 {
		t.Fatalf("a push and a mark during its read cost %d head lookups; want 2: the push's read and one more for the mark", got)
	}
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Fatalf("after the reads the source holds %s; want %s, the head after the mark", got, commitTwo)
	}
	requireNothingOwed(t, database, "the read after the mark")
}
