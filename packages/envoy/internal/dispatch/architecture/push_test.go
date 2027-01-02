package architecture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func waitForPushWorkers(t *testing.T, importer *Importer) {
	t.Helper()
	idle := make(chan struct{})
	go func() {
		importer.running.Wait()
		close(idle)
	}()
	testwait.Receive(t, "every push worker and flight to return", idle)
}

func owedSources(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select project_key || ' ' || repo from architecture_sources where read_owed_at is not null order by project_key, id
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

func drainOwed(t *testing.T, importer *Importer) {
	t.Helper()
	importer.Wake()
	waitForPushWorkers(t, importer)
}

func pushImport(t *testing.T, importer *Importer) {
	t.Helper()
	if err := handPush(context.Background(), importer, archRepo, "main"); err != nil {
		t.Fatalf("Pushed answered %v; want nil", err)
	}
	waitForPushWorkers(t, importer)
}

func grantReaches(t *testing.T, importer *Importer, database *store.Store, installation int64, account string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the grant's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := importer.MarkGranted(ctx, tx, installation, account, nil); err != nil {
		t.Fatalf("MarkGranted answered %v; want nil", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the grant's marks: %v", err)
	}
	drainOwed(t, importer)
}

type gitHubCounts struct{ installations, heads, trees, blobs int }

func countsOf(fake *fakeSource) gitHubCounts {
	installations, heads := fake.lookups()
	trees, blobs := fake.reads()
	return gitHubCounts{installations, heads, trees, blobs}
}

func (c gitHubCounts) since(before gitHubCounts) gitHubCounts {
	return gitHubCounts{c.installations - before.installations, c.heads - before.heads, c.trees - before.trees, c.blobs - before.blobs}
}

// requireNoDayMarkReads moves each source's last answer 23 hours back, makes the hourly mark and
// wakes the reads: a source GitHub answered within the day is read by neither.
func requireNoDayMarkReads(t *testing.T, fake *fakeSource, importer *Importer, database *store.Store, what string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`update architecture_sources set answered_at = answered_at - interval '23 hours'`); err != nil {
		t.Fatalf("move the sources' answers back: %v", err)
	}
	before := countsOf(fake)
	importer.markStale(context.Background())
	drainOwed(t, importer)
	if made := countsOf(fake).since(before); made != (gitHubCounts{}) {
		t.Fatalf("the hourly mark 23 hours after %s and the reads it woke made %+v GitHub calls; want none", what, made)
	}
}

// handPush hands a push of branch on repo to importer as the delivery intake does
// (delivery's eventApply.push): Pushed marks the sources in a transaction of the importer's pool,
// fenced by the intake's hold in ctx as the intake's is (duty.BeginFenced), the transaction commits,
// and only then does the start Pushed answered run.
func handPush(ctx context.Context, importer *Importer, repo, branch string) error {
	tx, err := duty.BeginFenced(ctx, importer.store.Pool, pgx.TxOptions{})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	start, err := importer.Pushed(ctx, tx, repo, branch)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if start != nil {
		start()
	}
	return nil
}

// markPush marks the sources of a push of branch on repo owed a read, as handPush does, and wakes
// no read.
func markPush(ctx context.Context, importer *Importer, repo, branch string) error {
	return pgx.BeginFunc(ctx, importer.store.Pool, func(tx pgx.Tx) error {
		_, err := markDue(ctx, tx, repo, branch)
		return err
	})
}

func capturePushLogs(t *testing.T) *logtest.Buffer {
	t.Helper()
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))
	return logged
}

func pushWarning(t *testing.T, logged *logtest.Buffer, msg string, want map[string]any) {
	t.Helper()
	var found []map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if line["level"] == "WARN" && line["msg"] == msg {
			found = append(found, line)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the log holds %d WARN lines %q; want 1. It holds:\n%s", len(found), msg, logged.String())
	}
	for field, value := range want {
		if got, held := found[0][field]; !held || got != value {
			t.Fatalf("the WARN line %q holds %s=%v; want %v. It is %v", msg, field, got, value, found[0])
		}
	}
	for _, field := range []string{"project", "repo", "branch", "event", "events"} {
		if _, wanted := want[field]; !wanted {
			if got, held := found[0][field]; held {
				t.Fatalf("the WARN line %q holds %s=%v; want no such field. It is %v", msg, field, got, found[0])
			}
		}
	}
}

type headClock struct {
	next http.Handler

	mu     sync.Mutex
	latest time.Time
}

func (c *headClock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/commits/") {
		c.mu.Lock()
		c.latest = time.Now()
		c.mu.Unlock()
	}
	c.next.ServeHTTP(w, r)
}

func (c *headClock) latestLookup() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.latest
}

func TestAPushImportsEveryEnabledSourceOfItsRepositoryAndBranch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	addSource(t, database, fake, infraRepo, commitInfraOne, infraFiles())
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee)
		values ('OPS', 'Operations', 'alice'), ('OLD', 'Retired', 'alice'), ('DEV', 'Development', 'alice'), ('CAPS', 'Capitals', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('OPS', 'legion/arch', 'main', 11, '{"kind":"user","id":"alice"}'),
		       ('OLD', 'legion/arch', 'main', 11, '{"kind":"user","id":"alice"}'),
		       ('DEV', 'legion/arch', 'release', 11, '{"kind":"user","id":"alice"}'),
		       ('CAPS', 'legion/arch', 'Main', 11, '{"kind":"user","id":"alice"}');
		update architecture_sources set enabled = false where project_key = 'OLD';
	`); err != nil {
		t.Fatalf("seed sources: %v", err)
	}

	if err := handPush(ctx, importer, "Legion/ARCH", "main"); err != nil {
		t.Fatalf("Pushed answered %v; want nil", err)
	}
	waitForPushWorkers(t, importer)

	rows, err := database.Pool.Query(ctx, `
		select project_key || ' ' || repo || '@' || branch || ' ' || coalesce(last_commit, 'never imported')
		from architecture_sources order by project_key, id
	`)
	if err != nil {
		t.Fatalf("read sources: %v", err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read sources: %v", err)
	}
	want := []string{
		"CAPS legion/arch@Main never imported",
		"CORE legion/arch@main " + commitOne,
		"CORE acme/infra@main never imported",
		"DEV legion/arch@release never imported",
		"OLD legion/arch@main never imported",
		"OPS legion/arch@main " + commitOne,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after a push of legion/arch's main, the sources are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if installations, heads := fake.lookups(); installations != 2 || heads != 2 {
		t.Fatalf("one push cost %d installation lookups and %d head lookups; want 2 and 2, one each for CORE's and OPS's source", installations, heads)
	}
	requireNothingOwed(t, database, "every read the push woke")
}

// A push the intake handles under a hold that another process has since taken marks nothing: Pushed
// writes its marks only in the intake's transaction, which reads the hold's generation first
// (duty.BeginFenced), as the intake's other writes do. The successor's push of the same branch marks
// the source.
func TestAPushOfAProcessThatLostTheIntakeHoldMarksNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	marks := func() (n int64) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select read_marks from architecture_sources where project_key = 'CORE' and repo = $1`, archRepo).Scan(&n); err != nil {
			t.Fatalf("read the source's marks: %v", err)
		}
		return n
	}
	hold := func() context.Context {
		t.Helper()
		fence, err := duty.AdvanceGeneration(ctx, database.Pool, delivery.PushIntakeHold())
		if err != nil {
			t.Fatalf("take the intake's hold: %v", err)
		}
		handling, end := duty.WithFence(ctx, fence)
		t.Cleanup(end)
		return handling
	}
	before := marks()
	former, successor := hold(), hold()
	if err := handPush(former, importer, archRepo, "main"); !errors.Is(err, duty.ErrFenced) {
		t.Errorf("the push of the process that lost the hold answered %v; want %v", err, duty.ErrFenced)
	}
	if after := marks(); after != before {
		t.Errorf("the push of the process that lost the hold left the source at %d marks; want %d", after, before)
	}
	if err := handPush(successor, importer, archRepo, "main"); err != nil {
		t.Fatalf("control: the successor's push answered %v; want nil", err)
	}
	if after := marks(); after != before+1 {
		t.Errorf("control: the successor's push left the source at %d marks; want %d", after, before+1)
	}
	waitForPushWorkers(t, importer)
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through capturePushLogs).
func TestAPushAfterCloseStartsNothing(t *testing.T) {
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	logged := capturePushLogs(t)
	importer.Close()

	if err := handPush(context.Background(), importer, archRepo, "main"); err != nil {
		t.Fatalf("Pushed after Close answered %v; want nil, with the source marked for the next process", err)
	}
	waitForPushWorkers(t, importer)
	if installations, heads := fake.lookups(); installations != 0 || heads != 0 {
		t.Fatalf("a push after Close cost %d installation lookups and %d head lookups; want none", installations, heads)
	}
	if owed := owedSources(t, database); !reflect.DeepEqual(owed, []string{"CORE " + archRepo}) {
		t.Fatalf("after a push the closed importer read nothing for, the owed sources are %v; want CORE's", owed)
	}
	pushWarning(t, logged, wakeRefusedMessage, map[string]any{})
}

func TestAPushAfterCloseLeavesItsSourceOwedToTheNextProcess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("import the source: %v", err)
	}
	importer.Close()
	if err := handPush(ctx, importer, archRepo, "main"); err != nil {
		t.Fatalf("Pushed after Close answered %v; want nil", err)
	}

	next := NewImporter(database, importer.github, events.NewBroker())
	t.Cleanup(next.Close)
	installations, heads := fake.lookups()
	drainOwed(t, next)
	if moreInstallations, moreHeads := fake.lookups(); moreInstallations-installations != 1 || moreHeads-heads != 1 {
		t.Fatalf("the next process's reads looked up %d installations and %d heads; want 1 of each: the push the closed importer read nothing for left its source owed",
			moreInstallations-installations, moreHeads-heads)
	}
	requireNothingOwed(t, database, "the next process's read")
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through capturePushLogs).
func TestAReadStoppedByCloseLeavesItsSourceOwedAndUnclaimed(t *testing.T) {
	fake, importer, database, before := movedSource(t)
	logged := capturePushLogs(t)

	if err := handPush(context.Background(), importer, archRepo, "main"); err != nil {
		t.Fatalf("Pushed answered %v; want nil", err)
	}
	fake.blobs.waitHeld(t)
	if _, heads := fake.lookups(); heads-before != 1 {
		t.Fatalf("the push's read held in its blob read cost %d head lookups; want 1: it looked the head up before the hold", heads-before)
	}
	testwait.Returns(t, "Close to return after ending the push's held read and waiting for its worker", importer.Close)

	if recorded := recordedImport(t, database); recorded != commitOne {
		t.Fatalf("after Close cut the push's read short the source records %s; want %s, the import before the push", recorded, commitOne)
	}
	var owed, claimed bool
	var failures int
	if err := database.Pool.QueryRow(context.Background(), `
		select read_owed_at is not null, read_claim is not null, read_failures
		from architecture_sources where project_key = 'CORE' and repo = $1
	`, archRepo).Scan(&owed, &claimed, &failures); err != nil {
		t.Fatalf("read CORE's source: %v", err)
	}
	if !owed || claimed || failures != 0 {
		t.Fatalf("after Close cut the read short the source is owed %t, claimed %t, with %d failed reads; want owed, unclaimed and no failure: the stop is not GitHub's",
			owed, claimed, failures)
	}
	if stopped := logged.Lines(readStoppedMessage); stopped == "" {
		t.Fatalf("the log holds no line %q; want one for the read Close stopped. It holds:\n%s", readStoppedMessage, logged.String())
	}
	if warned := logged.Lines(readMessage); warned != "" {
		t.Fatalf("the log names a failed read; want none, since the error is the stop's own:\n%s", warned)
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through capturePushLogs).
func TestAPushWhoseImportFailsWhileTheProcessRunsSaysSo(t *testing.T) {
	fake := &fakeSource{t: t, files: validFiles(), branchMissing: true}
	importer, database := newImporterFixture(t, fake)
	logged := capturePushLogs(t)

	if err := handPush(context.Background(), importer, archRepo, "main"); err != nil {
		t.Fatalf("Pushed answered %v; want nil", err)
	}
	waitForPushWorkers(t, importer)

	if _, heads := fake.lookups(); heads != 1 {
		t.Fatalf("a push whose read failed cost %d head lookups; want 1: one read, which looked the head up and failed", heads)
	}
	requireNothingOwed(t, database, "a read GitHub answered with no branch")
	if recorded := recordedImport(t, database); !strings.HasPrefix(recorded, "never imported failed: ") {
		t.Fatalf("after the push's read failed the source records %s; want no commit and the failure", recorded)
	}
	pushWarning(t, logged, readMessage, map[string]any{"project": "CORE", "repo": archRepo})
}

// claimedRow is what a read may write to its source's row: its claim and the claim's end, a failed
// read and the retry time, the failure, the import, the installation and the owed read.
type claimedRow struct {
	claim, claimUntil, retry, lastError, lastCommit, lastSync string
	failures, marks, installation                             int64
	owed                                                      bool
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through capturePushLogs).
func TestAPushWhoseNotesAreRefusedLogsNoComponentOfThem(t *testing.T) {
	for name, tc := range map[string]struct {
		files      map[string]string
		blobStatus int
		want       string
	}{
		"GitHub refuses one note": {
			files:      map[string]string{"zebra-plan.md": "---\ntitle: Zebra\n---\nMine.\n"},
			blobStatus: http.StatusUnprocessableEntity,
			want:       "/git/blobs/{sha}: status 422",
		},
		"another source holds the component": {
			files: map[string]string{"zebra-plan.md": "---\ntitle: Zebra\n---\nMine.\n"},
			want:  "the component notes are refused: component_of_another_source",
		},
		"the notes do not parse": {
			files: map[string]string{"zebra-plan.md": "x\n", "ZEBRA-PLAN.md": "duplicate\n"},
			want:  "are refused: parse",
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			files := validFiles()
			files["zebra-plan.md"] = "---\ntitle: Zebra\n---\nTheirs.\n"
			fake := &fakeSource{t: t, files: files}
			importer, database := newImporterFixture(t, fake)
			addSource(t, database, fake, infraRepo, commitInfraOne, infraFiles())
			if _, err := importer.SyncProject(ctx, "CORE"); err != nil {
				t.Fatalf("first sync: %v", err)
			}
			fake.repos[infraRepo].commit, fake.repos[infraRepo].files = commitInfraTwo, tc.files
			fake.repos[infraRepo].blobStatus = tc.blobStatus
			logged := capturePushLogs(t)
			if err := handPush(ctx, importer, infraRepo, "main"); err != nil {
				t.Fatalf("Pushed answered %v; want nil", err)
			}
			waitForPushWorkers(t, importer)
			line := strings.ReplaceAll(logged.Lines(readMessage), "blob-zebra-plan.md", "{sha}")
			if !strings.Contains(line, tc.want) || strings.Contains(strings.ToLower(line), "zebra") {
				t.Fatalf("the failed import logged %q; want %q and no component's id", line, tc.want)
			}
		})
	}
}

func TestAnImportThatTheDatabaseEndsNamesNoComponent(t *testing.T) {
	t.Parallel()
	for table, want := range map[string]string{
		"components":        "project component: ERROR: the test ends the write",
		"component_depends": "project dependency: ERROR: the test ends the write",
		"component_facts":   "record the facts of component: ERROR: the test ends the write",
	} {
		t.Run(table, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			importer, database := newImporterFixture(t, &fakeSource{t: t, files: map[string]string{
				"zebra-herd.md": "---\ntitle: Herd\ndepends_on: {zebra-hide: build}\n---\nMine.\n",
				"zebra-hide.md": "---\ntitle: Hide\n---\nMine.\n",
			}})
			if _, err := database.Pool.Exec(ctx, `
				create function end_the_write() returns trigger language plpgsql as $$
				begin
					raise exception 'the test ends the write';
				end $$;
				create trigger end_the_write before insert on `+table+` for each row execute function end_the_write();
			`); err != nil {
				t.Fatalf("make the database end each write of %s: %v", table, err)
			}
			_, err := importer.Sync(ctx, "CORE", "legion/arch")
			if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "zebra") {
				t.Fatalf("the import answered %v; want %q and no component's id", err, want)
			}
		})
	}
}

func claimedRowOf(t *testing.T, database *store.Store) claimedRow {
	t.Helper()
	var row claimedRow
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(read_claim, '-'), coalesce(read_claim_until::text, '-'), coalesce(read_retry_at::text, '-'),
		       coalesce(last_error, '-'), coalesce(last_commit, '-'), coalesce(last_sync_at::text, '-'),
		       read_failures, read_marks, installation_id, read_owed_at is not null
		from architecture_sources where project_key = 'CORE' and repo = $1
	`, archRepo).Scan(&row.claim, &row.claimUntil, &row.retry, &row.lastError, &row.lastCommit, &row.lastSync,
		&row.failures, &row.marks, &row.installation, &row.owed); err != nil {
		t.Fatalf("read CORE's source: %v", err)
	}
	return row
}

func TestAPushDuringAWorkersLastLookIsNotLost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	_, database := newImporterFixture(t, fake)
	heads := &headClock{next: fake.handler()}
	importer := NewImporter(database, newGitHubClient(t, heads), events.NewBroker())
	t.Cleanup(importer.Close)
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("first import: %v", err)
	}

	const rounds, pushers, pushesEach = 10, 8, 20
	for round := range rounds {
		asked := make([]time.Time, pushers)
		var group sync.WaitGroup
		for p := range pushers {
			group.Go(func() {
				for range pushesEach {
					asked[p] = time.Now()
					if err := handPush(ctx, importer, archRepo, "main"); err != nil {
						t.Errorf("round %d: Pushed answered %v; want nil", round, err)
						return
					}
				}
			})
		}
		group.Wait()
		waitForPushWorkers(t, importer)

		newest := slices.MaxFunc(asked, time.Time.Compare)
		if looked := heads.latestLookup(); looked.Before(newest) {
			t.Fatalf("round %d: the last read's head lookup arrived %s before the newest push was asked for; want every push covered by a read whose head lookup came after it",
				round, newest.Sub(looked))
		}
		requireNothingOwed(t, database, fmt.Sprintf("round %d's reads", round))
	}
}

const pushFixture = "../../../scripts/fixtures/github/push.json"

type pushBus struct {
	publisher *envoybustest.Client
	sent      int
	stop      func()
}

func startPushBus(t *testing.T, importer *Importer, database *store.Store) *pushBus {
	t.Helper()
	_, natsURL := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	publisher, err := envoybustest.Connect([]string{natsURL}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	callers, err := database.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	leases, err := delivery.ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatalf("reserve the intakes' callers of the lease pool: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	intakeLog := envoybustest.Logger(t)
	stop, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			return envoybustest.Connect([]string{natsURL}, envoybustest.WithName(name), envoybustest.WithLogger(intakeLog))
		},
		Pool:       database.Pool,
		Leases:     leases,
		GitHub:     importer.github,
		Broker:     events.NewBroker(),
		Pushes:     importer,
		Attributor: delivery.NewAttributor(),
	})
	if err != nil {
		cancel()
		t.Fatalf("start the intakes: %v", err)
	}
	stopIntakes := func() {
		cancel()
		stop()
	}
	t.Cleanup(stopIntakes)
	pushes := &pushBus{publisher: publisher, stop: stopIntakes}
	testwait.UntilPolling(t, 50*time.Millisecond, "the delivery intake to bind its durable", func() (string, bool) {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return pushes.durable(), err == nil && info.PushBound
	})
	return pushes
}

func (b *pushBus) push(t *testing.T, owner, name, ref string) {
	t.Helper()
	b.sent++
	b.deliver(t, fmt.Sprintf("push-%d", b.sent), owner, name, ref)
}

// deliver publishes the push of ref to owner/name as GitHub's delivery id. The same id published
// on the bus of another process is a replay of that delivery, as a take-over's start at an older
// position brings it.
func (b *pushBus) deliver(t *testing.T, id, owner, name, ref string) {
	t.Helper()
	raw, err := os.ReadFile(pushFixture)
	if err != nil {
		t.Fatalf("read the push fixture: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode the push fixture: %v", err)
	}
	body["ref"] = ref
	body["repository"] = map[string]any{
		"name": name, "full_name": owner + "/" + name, "owner": map[string]any{"login": owner},
	}
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: "push", Delivery: id, Body: body, EventID: "event-" + id, TraceID: "trace-" + id,
	}, "@legion")
	if len(items) != 1 {
		t.Fatalf("a push of %s to %s/%s makes %d envelopes, want 1", ref, owner, name, len(items))
	}
	if err := items[0].Validate(); err != nil {
		t.Fatalf("the envelope of a push of %s to %s/%s: %v", ref, owner, name, err)
	}
	if err := b.publisher.Publish(items[0]); err != nil {
		t.Fatalf("publish %s: %v", items[0].Topic, err)
	}
}

func (b *pushBus) awaitHandedOver(t *testing.T) {
	t.Helper()
	stream, err := b.publisher.JS().StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	last := stream.State.LastSeq
	testwait.UntilPolling(t, 50*time.Millisecond, fmt.Sprintf("the delivery intake to acknowledge through stream sequence %d", last), func() (string, bool) {
		info, err := b.publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return b.durable(), err == nil && info.NumPending == 0 && info.NumAckPending == 0 && info.AckFloor.Stream >= last
	})
}

func (b *pushBus) durable() string {
	info, err := b.publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		return err.Error()
	}
	return fmt.Sprintf("push_bound=%t delivered=%d ack_floor=%d pending=%d ack_pending=%d",
		info.PushBound, info.Delivered.Stream, info.AckFloor.Stream, info.NumPending, info.NumAckPending)
}

func recordedImport(t *testing.T, database *store.Store) string {
	t.Helper()
	var recorded string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(last_commit, 'never imported') || coalesce(' failed: ' || last_error, '')
		from architecture_sources where project_key = 'CORE' and repo = $1
	`, archRepo).Scan(&recorded); err != nil {
		t.Fatalf("read CORE's source: %v", err)
	}
	return recorded
}

func movedSource(t *testing.T) (*fakeSource, *Importer, *store.Store, int) {
	t.Helper()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if _, err := importer.Sync(context.Background(), "CORE", archRepo); err != nil {
		t.Fatalf("import the source at %s: %v", commitOne, err)
	}
	fake.commit, fake.files, fake.holdArchBlobs = commitTwo, infraFiles(), true
	_, heads := fake.lookups()
	return fake, importer, database, heads
}

func TestAPushToAComponentSourceStartsItsImport(t *testing.T) {
	t.Parallel()
	t.Run("a push to the source's branch imports it once", func(t *testing.T) {
		fake := &fakeSource{t: t, files: validFiles()}
		importer, database := newImporterFixture(t, fake)
		pushes := startPushBus(t, importer, database)

		pushes.push(t, "legion", "arch", "refs/heads/main")
		testwait.UntilPolling(t, 50*time.Millisecond, "an import of legion/arch after a push of its main: a head lookup at the fake GitHub", func() (string, bool) {
			if _, heads := fake.lookups(); heads > 0 {
				return "", true
			}
			return "no head lookup; the intake's durable is " + pushes.durable(), false
		})
		pushes.awaitHandedOver(t)
		waitForPushWorkers(t, importer)
		if _, heads := fake.lookups(); heads != 1 {
			t.Fatalf("one push cost %d head lookups; want 1: one import", heads)
		}
		if recorded := recordedImport(t, database); recorded != fake.commit {
			t.Fatalf("after the push's import the source records %s; want %s, the branch's head", recorded, fake.commit)
		}
	})

	t.Run("a push to another branch, of a tag or of another repository imports nothing", func(t *testing.T) {
		fake := &fakeSource{t: t, files: validFiles()}
		importer, database := newImporterFixture(t, fake)
		pushes := startPushBus(t, importer, database)

		for _, other := range []struct{ owner, name, ref string }{
			{"legion", "arch", "refs/heads/release"},
			{"legion", "arch", "refs/tags/main"},
			{"legion", "other", "refs/heads/main"},
		} {
			pushes.push(t, other.owner, other.name, other.ref)
			pushes.awaitHandedOver(t)
		}
		waitForPushWorkers(t, importer)
		if _, heads := fake.lookups(); heads != 0 {
			t.Fatalf("pushes of legion/arch's release, of its tag main and of legion/other's main cost %d head lookups; want none: no source is on those", heads)
		}

		pushes.push(t, "legion", "arch", "refs/heads/main")
		pushes.awaitHandedOver(t)
		waitForPushWorkers(t, importer)
		if _, heads := fake.lookups(); heads != 1 {
			t.Fatalf("a push of legion/arch's main after them cost %d head lookups; want 1: the import that shows this test sees one", heads)
		}
	})

	t.Run("three pushes while its import runs start one more import", func(t *testing.T) {
		fake, importer, database, before := movedSource(t)
		pushes := startPushBus(t, importer, database)

		pushes.push(t, "legion", "arch", "refs/heads/main")
		fake.blobs.waitHeld(t)
		for range 3 {
			pushes.push(t, "legion", "arch", "refs/heads/main")
		}
		pushes.awaitHandedOver(t)
		if _, heads := fake.lookups(); heads-before != 1 {
			t.Fatalf("while the first push's import is held, four pushes cost %d head lookups; want 1: the held import's", heads-before)
		}
		fake.blobs.releaseHeld(t)
		waitForPushWorkers(t, importer)
		if _, heads := fake.lookups(); heads-before != 2 {
			t.Fatalf("a push and three more after its import looked the head up cost %d head lookups; want 2: that import, and one more for the three it did not cover", heads-before)
		}
		if recorded := recordedImport(t, database); recorded != commitTwo {
			t.Fatalf("after the imports the source records %s; want %s, the branch's head", recorded, commitTwo)
		}
	})

	t.Run("pushes while a person's sync runs start one more import", func(t *testing.T) {
		fake, importer, database, before := movedSource(t)
		pushes := startPushBus(t, importer, database)

		timed := syncInBackground(importer)
		fake.blobs.waitHeld(t)
		for range 3 {
			pushes.push(t, "legion", "arch", "refs/heads/main")
		}
		pushes.awaitHandedOver(t)
		if _, heads := fake.lookups(); heads-before != 1 {
			t.Fatalf("while the person's sync is held, three pushes cost %d head lookups; want 1: the held import's", heads-before)
		}
		fake.blobs.releaseHeld(t)
		if answer := waitForSync(t, timed, "the person's sync"); answer.err != nil {
			t.Fatalf("the person's sync answered %v; want nil", answer.err)
		}
		waitForPushWorkers(t, importer)
		if _, heads := fake.lookups(); heads-before != 2 {
			t.Fatalf("three pushes after the person's sync looked the head up cost %d head lookups with it; want 2: that import, and one more for the three it did not cover", heads-before)
		}
		if recorded := recordedImport(t, database); recorded != commitTwo {
			t.Fatalf("after the imports the source records %s; want %s, the branch's head", recorded, commitTwo)
		}
	})
}

// A grant on a source whose last read GitHub refused the App makes one read due once that refusal
// is 5 minutes old, with no push or Refresh: the read finds the access restored and imports the
// source. A grant on another account's installation reaches no source and reads nothing.
func TestAGrantReadsARefusedSourceFiveMinutesAfterTheRefusal(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		installation int64
		account      string
		read         bool
	}{
		{"a grant on the source's installation", 11, "", true},
		{"a grant on another installation of the repository's owner", 12, "Legion", true},
		{"a grant on another installation of another account", 12, "acme", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fake := &fakeSource{t: t, files: validFiles(), installationStatus: http.StatusNotFound}
			importer, database := newImporterFixture(t, fake)
			if answer := syncCore(ctx, importer); answer.err == nil {
				t.Fatalf("the sync of a repository the App is not installed on answered %+v; want its failure", answer)
			}
			fake.installationStatus = 0
			before := countsOf(fake)
			grantReaches(t, importer, database, row.installation, row.account)
			if made := countsOf(fake).since(before); made != (gitHubCounts{}) {
				t.Fatalf("a grant within 5 minutes of the refusal made %+v GitHub calls; want none", made)
			}
			ageSync(t, database, "5 minutes")
			drainOwed(t, importer)
			want := gitHubCounts{}
			if row.read {
				want = gitHubCounts{installations: 1, heads: 1, trees: 2, blobs: len(validFiles())}
			}
			made := countsOf(fake).since(before)
			t.Logf("P1_RECEIVES grant_after_refusal read=%t installations=%d heads=%d trees=%d blobs=%d",
				row.read, made.installations, made.heads, made.trees, made.blobs)
			if made != want {
				t.Fatalf("a claim 5 minutes after the refusal made %+v GitHub calls; want %+v", made, want)
			}
			recorded := recordedImport(t, database)
			if row.read != (recorded == commitOne) || grantMarked(t, database, archRepo) {
				t.Fatalf("the source records %s with a grant mark %t; want an import of %s: %t, and no mark",
					recorded, grantMarked(t, database, archRepo), commitOne, row.read)
			}
		})
	}
}

func TestAWorkerWithoutTheAppMarksAnArchitectureGrantForTheAppWorker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fake := &fakeSource{t: t, files: validFiles(), installationStatus: http.StatusNotFound}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err == nil {
		t.Fatalf("the denied source sync answered %+v", answer)
	}
	fake.installationStatus = 0
	before := countsOf(fake)
	marker := NewImporter(database, nil, events.NewBroker())
	t.Cleanup(marker.Close)
	grantReaches(t, marker, database, 11, "")
	if !grantMarked(t, database, archRepo) || countsOf(fake) != before {
		t.Fatal("the worker without the App did not leave a grant mark with no GitHub read")
	}
	ageSync(t, database, "5 minutes")
	drainOwed(t, importer)
	if got := recordedImport(t, database); got != commitOne || grantMarked(t, database, archRepo) {
		t.Fatalf("the App worker stored %q after the grant, want %q with the mark cleared", got, commitOne)
	}
	if got := countsOf(fake).since(before); got != (gitHubCounts{installations: 1, heads: 1, trees: 2, blobs: len(validFiles())}) {
		t.Fatalf("the App worker's read took %+v GitHub calls", got)
	}
}

// A source whose access GitHub keeps refusing is read only after a grant, and 5 minutes or more
// after its last answer: with no grant a claim reads nothing, a grant reads it once, and a second
// grant within 5 minutes of that read's refusal waits for those 5 minutes.
func TestARefusedSourceIsReadOnlyAfterAGrantAndAtMostEachFiveMinutes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), installationStatus: http.StatusNotFound}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err == nil {
		t.Fatalf("the sync of a repository the App is not installed on answered %+v; want its failure", answer)
	}
	before := countsOf(fake)
	requireReads := func(what string, installations int) {
		t.Helper()
		if made := countsOf(fake).since(before); made != (gitHubCounts{installations: installations}) {
			t.Fatalf("after %s the source cost %+v GitHub calls; want %d installation lookups and nothing else", what, made, installations)
		}
	}
	ageSync(t, database, "5 minutes")
	drainOwed(t, importer)
	requireReads("a claim 5 minutes after the refusal with no grant", 0)
	grantReaches(t, importer, database, 11, "")
	requireReads("a grant 5 minutes after the refusal", 1)
	if grantMarked(t, database, archRepo) {
		t.Fatal("the read the grant made left its grant mark; want it cleared by the read's answer")
	}
	grantReaches(t, importer, database, 11, "")
	requireReads("a second grant within 5 minutes of the read's refusal", 1)
	ageSync(t, database, "5 minutes")
	drainOwed(t, importer)
	requireReads("a claim 5 minutes after that refusal", 2)
	drainOwed(t, importer)
	requireReads("a claim after the second grant's read", 2)
	if recorded := recordedImport(t, database); !strings.Contains(recorded, " failed: ") {
		t.Fatalf("the source records %s; want GitHub's refusal", recorded)
	}
}

func TestAReadAfterAGrantKeepsTheCachedFailureForUnchangedNotes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: unparsableFiles()}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err == nil {
		t.Fatalf("the sync of notes that do not parse answered %+v; want its failure", answer)
	}
	before := countsOf(fake)
	grantReaches(t, importer, database, 11, "legion")
	if made := countsOf(fake).since(before); made != (gitHubCounts{}) {
		t.Fatalf("the grant made %+v GitHub calls; want zero", made)
	}
	pushImport(t, importer)
	if made := countsOf(fake).since(before); made.heads != 1 || made.blobs != 0 {
		t.Fatalf("the next push made %+v GitHub calls; want 1 head lookup and no blob read", made)
	}
	if recorded := recordedImport(t, database); !strings.Contains(recorded, "duplicate component id") {
		t.Fatalf("the next push records %s; want the parse failure kept", recorded)
	}
}

// The importer marks the sources of a push in the transaction its caller gives it and starts no
// read itself. A transaction that rolls back leaves each source as it was and costs GitHub nothing.
// One that commits leaves the source owed a read, which a claim of any process takes if the start
// never runs, and this process's read begins only when the caller runs the start Pushed answered.
func TestAPushMarksItsSourcesInItsCallersTransactionAndImportsThemOnlyOnceStarted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("import the source: %v", err)
	}
	waitForPushWorkers(t, importer)
	if owed := owedSources(t, database); len(owed) != 0 {
		t.Fatalf("control: the sources %v are owed a read right after the import; the test could not see a mark", owed)
	}
	installations, heads := fake.lookups()

	rolledBack, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hand-off that rolls back: %v", err)
	}
	if _, err := importer.Pushed(ctx, rolledBack, archRepo, "main"); err != nil {
		t.Fatalf("Pushed answered %v; want nil", err)
	}
	if err := rolledBack.Rollback(ctx); err != nil {
		t.Fatalf("roll the hand-off back: %v", err)
	}
	waitForPushWorkers(t, importer)
	if moreInstallations, moreHeads := fake.lookups(); moreInstallations != installations || moreHeads != heads {
		t.Fatalf("a push whose caller's transaction rolled back cost %d installation lookups and %d head lookups; want none: the importer starts no read before its caller commits and runs the start",
			moreInstallations-installations, moreHeads-heads)
	}
	if owed := owedSources(t, database); len(owed) != 0 {
		t.Fatalf("after its caller's transaction rolled back, the sources %v are owed a read; want them as they were: the mark is written in that transaction", owed)
	}

	committed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hand-off that commits: %v", err)
	}
	start, err := importer.Pushed(ctx, committed, archRepo, "main")
	if err != nil {
		_ = committed.Rollback(ctx)
		t.Fatalf("Pushed answered %v; want nil", err)
	}
	if err := committed.Commit(ctx); err != nil {
		t.Fatalf("commit the hand-off: %v", err)
	}
	if owed := owedSources(t, database); !reflect.DeepEqual(owed, []string{"CORE " + archRepo}) {
		t.Fatalf("after its caller's transaction committed, the owed sources are %v; want CORE's, so a claim of any process reads it if the start never runs", owed)
	}
	waitForPushWorkers(t, importer)
	if moreInstallations, moreHeads := fake.lookups(); moreInstallations != installations || moreHeads != heads {
		t.Fatalf("a committed hand-off whose start has not run cost %d installation lookups and %d head lookups; want none",
			moreInstallations-installations, moreHeads-heads)
	}
	if start == nil {
		t.Fatal("Pushed answered no start for a push that marked a source; want the start of its read")
	}
	start()
	waitForPushWorkers(t, importer)
	if moreInstallations, moreHeads := fake.lookups(); moreInstallations-installations != 1 || moreHeads-heads != 1 {
		t.Fatalf("the start of the committed hand-off cost %d installation lookups and %d head lookups; want 1 of each: one read of CORE's source",
			moreInstallations-installations, moreHeads-heads)
	}
	requireNothingOwed(t, database, "the push's read")
}

// A push whose hand-off committed and whose read did not finish leaves its source owed: the process
// stopped before the read ran, or the read failed on GitHub's 500. The next process replays the
// push's delivery and marks nothing for it, so the replay sends GitHub nothing, and a claim of that
// process reads the source: at once after the stop, and at the retry time after GitHub's failure.
func TestAPushWhoseImportDidNotFinishIsImportedByTheNextPassAndNotByAReplayOfItsDelivery(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		before func(fake *fakeSource, importer *Importer)
		failed bool
	}{
		{name: "the process stopped before the import ran", before: func(_ *fakeSource, importer *Importer) { importer.Close() }},
		{name: "the import failed on GitHub's 500", before: func(fake *fakeSource, _ *Importer) { fake.treeStatus = http.StatusInternalServerError }, failed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fake := &fakeSource{t: t, files: validFiles()}
			importer, database := newImporterFixture(t, fake)
			if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
				t.Fatalf("import the source: %v", err)
			}
			waitForPushWorkers(t, importer)
			if recorded := recordedImport(t, database); recorded != commitOne {
				t.Fatalf("control: the first import recorded %s; want %s", recorded, commitOne)
			}
			fake.commit = commitTwo
			row.before(fake, importer)
			first := startPushBus(t, importer, database)
			_, heads := fake.lookups()
			first.deliver(t, "push-1", "legion", "arch", "refs/heads/main")
			first.awaitHandedOver(t)
			waitForPushWorkers(t, importer)
			_, moreHeads := fake.lookups()
			switch recorded := recordedImport(t, database); {
			case row.failed && (moreHeads-heads != 1 || !strings.HasPrefix(recorded, commitOne+" failed: ") || !strings.Contains(recorded, "status 500")):
				t.Fatalf("control: the push's read looked up %d heads and the source records %s; want one read, which failed on GitHub's 500", moreHeads-heads, recorded)
			case !row.failed && (moreHeads != heads || recorded != commitOne):
				t.Fatalf("control: the push to a stopping importer looked up %d heads and the source records %s; want no read and %s", moreHeads-heads, recorded, commitOne)
			}
			first.stop()
			fake.treeStatus = 0

			second := storetest.SecondProcess(t, database)
			next := NewImporter(second, importer.github, events.NewBroker())
			next.PushIntakeHold = delivery.PushIntakeHold()
			t.Cleanup(next.Close)
			replay := startPushBus(t, next, second)
			installations, heads := fake.lookups()
			trees, blobs := fake.reads()
			replay.deliver(t, "push-1", "legion", "arch", "refs/heads/main")
			replay.awaitHandedOver(t)
			waitForPushWorkers(t, next)
			if moreInstallations, moreHeads := fake.lookups(); moreInstallations != installations || moreHeads != heads {
				t.Fatalf("the replay of the push's delivery cost %d installation lookups and %d head lookups; want none: its claim committed with its hand-off",
					moreInstallations-installations, moreHeads-heads)
			}
			if moreTrees, moreBlobs := fake.reads(); moreTrees != trees || moreBlobs != blobs {
				t.Fatalf("the replay of the push's delivery read %d trees and %d blobs; want none", moreTrees-trees, moreBlobs-blobs)
			}
			if owed := owedSources(t, database); !reflect.DeepEqual(owed, []string{"CORE " + archRepo}) {
				t.Fatalf("after the replay the owed sources are %v; want CORE's: no answer covered the push", owed)
			}
			if row.failed {
				if _, err := database.Pool.Exec(ctx, `update architecture_sources set read_retry_at = now() - interval '1 second'`); err != nil {
					t.Fatalf("reach the source's retry time: %v", err)
				}
			}
			drainOwed(t, next)
			if moreInstallations, moreHeads := fake.lookups(); moreInstallations-installations != 1 || moreHeads-heads != 1 {
				t.Fatalf("the next process's read looked up %d installations and %d heads; want 1 of each: the read of the pushed source",
					moreInstallations-installations, moreHeads-heads)
			}
			if recorded := recordedImport(t, database); recorded != commitTwo {
				t.Fatalf("after the next process's read the source records %s; want %s, the pushed head", recorded, commitTwo)
			}
		})
	}
}
