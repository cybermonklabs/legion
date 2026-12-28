package architecture

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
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

func sourceState(t *testing.T, database *store.Store) (owed bool, failures int, retryInSeconds *float64) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select read_owed_at is not null, read_failures, extract(epoch from read_retry_at - now())::float8
		from architecture_sources where project_key = 'CORE' and repo = $1
	`, archRepo).Scan(&owed, &failures, &retryInSeconds); err != nil {
		t.Fatalf("read CORE's owed read: %v", err)
	}
	return owed, failures, retryInSeconds
}

// An end of the App's access whose mark of the sources it reaches fails is not applied: its
// transaction, which writes the end itself, rolls back, the intake hands the delivery back, and the
// redelivery marks and reads the source, which records GitHub's refusal. A mark written after the
// end's commit, and lost with it, would leave the source as it was.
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
			for each row when (new.read_marks <> old.read_marks) execute function refuse_the_first_mark();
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

// One grant delivery the intake receives twice marks and reads its sources once: the grant's marks
// commit with the claim of its delivery.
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

// A process whose read stalls past its claim, as a process that hung or lost its network does,
// gives the source to another process's read, and when it wakes it stores nothing and reads
// nothing again: one push costs two read sequences at most, the stalled one and the one that
// stored. The other process reads a newer head than the stalled read holds, so a store by the
// stalled read would show as the older commit.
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
	lapseClaims(t, database)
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

// A read GitHub does not answer leaves its source owed and waits: 1 minute after the first such
// read and 2 after the second, by the database's clock; no wake reads the source before then. Once
// GitHub answers, the read clears the owed read and the backoff.
func TestAReadGitHubFailsBacksOffThenReadsOnceGitHubAnswers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), treeStatus: http.StatusBadGateway}
	importer, database := newImporterFixture(t, fake)
	pushImport(t, importer)
	requireBackoff := func(what string, failures int, wait time.Duration) {
		t.Helper()
		owed, got, retry := sourceState(t, database)
		if !owed || got != failures || retry == nil ||
			*retry < (wait-10*time.Second).Seconds() || *retry > wait.Seconds()+1 {
			t.Fatalf("after %s the source is owed %t with %d failed reads and its retry %v s away; want owed, %d, and about %v",
				what, owed, got, retry, failures, wait)
		}
		before := countsOf(fake)
		drainOwed(t, importer)
		if made := countsOf(fake).since(before); made != (gitHubCounts{}) {
			t.Fatalf("a wake before the retry time after %s made %+v GitHub calls; want none", what, made)
		}
		if _, err := database.Pool.Exec(ctx, `update architecture_sources set read_retry_at = now() - interval '1 second'`); err != nil {
			t.Fatalf("reach the retry time: %v", err)
		}
	}
	requireBackoff("the first read GitHub failed", 1, time.Minute)
	drainOwed(t, importer)
	requireBackoff("the second read GitHub failed", 2, 2*time.Minute)

	fake.treeStatus = 0
	drainOwed(t, importer)
	if recorded := recordedImport(t, database); recorded != commitOne {
		t.Fatalf("after GitHub answered the source records %s; want an import of %s", recorded, commitOne)
	}
	owed, failures, retry := sourceState(t, database)
	if owed || failures != 0 || retry != nil {
		t.Fatalf("after the read GitHub answered the source is owed %t with %d failed reads and retry %v; want none of them", owed, failures, retry)
	}
}

// The hourly mark of two processes whose own clocks stand two days apart from the database's marks
// a source by the database's time, once: each process makes the mark, the second finds the source
// owed or answered already, and one read serves both. The mark counts from GitHub's last answer,
// not the last stored model, so a source whose notes GitHub refused an hour ago is not marked.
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
		update architecture_sources set succeeded_at = now() - interval '30 hours', answered_at = now() - interval '1 hour'
	`); err != nil {
		t.Fatalf("set the source's last success 30 hours and its last answer 1 hour back: %v", err)
	}
	startA, startB := time.Now().Add(-48*time.Hour), time.Now().Add(-47*time.Hour-30*time.Minute)
	clockA, clockB := clocktest.New(startA), clocktest.New(startB)
	a.Clock, b.Clock = clockA, clockB
	done := make(chan struct{}, 2)
	for _, process := range []*Importer{a, b} {
		go func() {
			Run(ctx, process)
			done <- struct{}{}
		}()
	}
	t.Cleanup(func() {
		cancel()
		<-done
		<-done
	})
	clockA.AwaitArmedAt(t, "A's hourly mark to arm", startA.Add(time.Hour))
	clockB.AwaitArmedAt(t, "B's hourly mark to arm", startB.Add(time.Hour))
	waitForPushWorkers(t, a)
	waitForPushWorkers(t, b)
	before := countsOf(fake)
	if _, heads := fake.lookups(); heads != 1 {
		t.Fatalf("the start marks of two processes over a source GitHub answered an hour ago made %d head lookups in all; want 1, the first import's", heads)
	}

	ageSync(t, database, "25 hours")
	clockA.Advance(time.Hour)
	clockA.AwaitArmedAt(t, "A's next hourly mark to arm", startA.Add(2*time.Hour))
	clockB.Advance(time.Hour)
	clockB.AwaitArmedAt(t, "B's next hourly mark to arm", startB.Add(2*time.Hour))
	testwait.Until(t, "the read the hourly marks woke", func() (gitHubCounts, bool) {
		made := countsOf(fake).since(before)
		return made, made.heads >= 1
	})
	waitForPushWorkers(t, a)
	waitForPushWorkers(t, b)
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the hourly marks of two processes over a source GitHub last answered 26 hours ago made %+v GitHub calls; want 1 head lookup", made)
	}
	requireNothingOwed(t, database, "the read the hourly marks woke")
}

// A mark that commits while a read of its source runs, here one the release before writes by
// setting succeeded_at to null during a roll and one this release writes, is not cleared by that
// read's answer: the source stays owed, and the next read covers the mark.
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
		update architecture_sources set read_owed_at = coalesce(read_owed_at, now()), read_marks = read_marks + 1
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

// A mark that reaches several sources of a project locks their rows in the order of project_key and
// id, the order in which a store's lockProjectSources locks a project's rows. The test holds the lower
// row as a store does, starts the mark, then takes the higher row as the store goes on: the mark
// waits on the lower row without holding the higher one, so both commit. The higher row is stored
// ahead of the lower one in the table, so a mark that locked the rows in the order it scans them
// would hold the higher row, and the two would deadlock.
func TestAMarkOfManySourcesAndAStoreLockTheirRowsInOneOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		mark func(ctx context.Context, importer *Importer) error
	}{
		{"an end of access", func(ctx context.Context, importer *Importer) error {
			return pgx.BeginFunc(ctx, importer.store.Pool, func(tx pgx.Tx) error {
				_, err := importer.MarkReached(ctx, tx, 11, "", "")
				return err
			})
		}},
		{"the hourly mark", func(ctx context.Context, importer *Importer) error {
			importer.markStale(ctx)
			return nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			importer, database := newImporterFixture(t, &fakeSource{t: t, files: validFiles()})
			var lower, higher int64
			if err := database.Pool.QueryRow(ctx, `
				insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
				values ('CORE', 'legion/ops', 'main', 11, '{"kind":"user","id":"alice"}') returning id
			`).Scan(&higher); err != nil {
				t.Fatalf("add a second source: %v", err)
			}
			if err := database.Pool.QueryRow(ctx, `
				update architecture_sources set read_owed_at = null, answered_at = null
				where project_key = 'CORE' and repo = $1 returning id
			`, archRepo).Scan(&lower); err != nil {
				t.Fatalf("store the first source after the second: %v", err)
			}
			if lower >= higher {
				t.Fatalf("the first source has id %d, the second %d; want the first lower", lower, higher)
			}
			store, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the store: %v", err)
			}
			defer store.Rollback(ctx)
			lock := `select 1 from architecture_sources where project_key = 'CORE' and id = $1 for update`
			if _, err := store.Exec(ctx, lock, lower); err != nil {
				t.Fatalf("the store's lock of the lower row: %v", err)
			}
			marked := make(chan error, 1)
			go func() { marked <- row.mark(ctx, importer) }()
			testwait.Eventually(t, "the mark to wait on the row the store holds", func() bool {
				var waiting bool
				err := database.Pool.QueryRow(ctx, `
					select exists (select 1 from pg_locks l join pg_stat_activity a on a.pid = l.pid
					               where not l.granted and a.datname = current_database())
				`).Scan(&waiting)
				return err == nil && waiting
			})
			if _, err := store.Exec(ctx, lock, higher); err != nil {
				t.Fatalf("the store's lock of the higher row: %v", err)
			}
			if err := store.Commit(ctx); err != nil {
				t.Fatalf("commit the store: %v", err)
			}
			if err := testwait.Receive(t, "the mark to end", marked); err != nil {
				t.Fatalf("the mark answered %v; want both sources marked", err)
			}
			var owed int
			if err := database.Pool.QueryRow(ctx,
				`select count(*) from architecture_sources where project_key = 'CORE' and read_owed_at is not null`).Scan(&owed); err != nil {
				t.Fatalf("count the owed sources: %v", err)
			}
			if owed != 2 {
				t.Fatalf("the mark left %d sources owed a read; want 2", owed)
			}
		})
	}
}

// A person's sync of a source turned off in Settings marks nothing and asks GitHub nothing.
func TestAPersonsSyncOfATurnedOffSourceReadsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if _, err := database.Pool.Exec(ctx, `update architecture_sources set enabled = false, read_owed_at = null`); err != nil {
		t.Fatalf("turn the source off: %v", err)
	}
	installations, heads := fake.lookups()
	if _, err := importer.Sync(ctx, "CORE", archRepo); !errors.Is(err, ErrNoSource) {
		t.Fatalf("the sync of the turned-off source answered %v; want ErrNoSource", err)
	}
	if moreInstallations, moreHeads := fake.lookups(); moreInstallations != installations || moreHeads != heads {
		t.Fatalf("the sync looked up %d installations and %d heads; want none", moreInstallations-installations, moreHeads-heads)
	}
	var owed bool
	if err := database.Pool.QueryRow(ctx,
		`select read_owed_at is not null from architecture_sources where project_key = 'CORE'`).Scan(&owed); err != nil || owed {
		t.Fatalf("after the sync the turned-off source is owed a read: %v (err %v); want no mark", owed, err)
	}
}
