package architecture

import (
	"context"
	"encoding/json"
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

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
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

func pendingPushes(importer *Importer) int {
	importer.pushMu.Lock()
	defer importer.pushMu.Unlock()
	return len(importer.pushes)
}

// handPush hands a push of branch on repo to importer as the delivery intake does
// (delivery's eventApply.push): Pushed marks the sources in a transaction of the importer's pool, the
// transaction commits, and only then does the start Pushed answered run.
func handPush(ctx context.Context, importer *Importer, repo, branch string) error {
	tx, err := importer.store.Pool.Begin(ctx)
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
	for _, field := range []string{"project", "repo", "branch", "pushes"} {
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
	if left := pendingPushes(importer); left != 0 {
		t.Fatalf("%d sources still hold pushes after every worker returned; want none", left)
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through capturePushLogs).
func TestAPushAfterCloseStartsNothing(t *testing.T) {
	fake := &fakeSource{t: t, files: validFiles()}
	importer, _ := newImporterFixture(t, fake)
	logged := capturePushLogs(t)
	importer.Close()

	if err := handPush(context.Background(), importer, archRepo, "main"); err != nil {
		t.Fatalf("Pushed after Close answered %v; want nil, with the source marked for the next pass", err)
	}
	waitForPushWorkers(t, importer)
	if left := pendingPushes(importer); left != 0 {
		t.Fatalf("%d sources hold pushes after Close; want none", left)
	}
	if installations, heads := fake.lookups(); installations != 0 || heads != 0 {
		t.Fatalf("a push after Close cost %d installation lookups and %d head lookups; want none", installations, heads)
	}
	pushWarning(t, logged, pushAfterCloseMessage, map[string]any{"repo": archRepo, "branch": "main"})
}

func TestAPushAfterCloseLeavesItsSourceDueAtTheNextPass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	holdPushIntake(t, database, false)
	syncAll(ctx, importer)
	importer.Close()
	if err := handPush(ctx, importer, archRepo, "main"); err != nil {
		t.Fatalf("Pushed after Close answered %v; want nil", err)
	}

	next := NewImporter(database, importer.github, events.NewBroker())
	t.Cleanup(next.Close)
	next.PushIntakeHold = delivery.PushIntakeHold()
	installations, heads := fake.lookups()
	syncAll(ctx, next)
	if moreInstallations, moreHeads := fake.lookups(); moreInstallations-installations != 1 || moreHeads-heads != 1 {
		t.Fatalf("the next process's pass looked up %d installations and %d heads; want 1 of each: the push this importer dropped as it closed is not one the source's last sync covers",
			moreInstallations-installations, moreHeads-heads)
	}
}

func TestAPushWhoseWorkerCloseRefusedLeavesItsSourceDue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	next, database := newImporterFixture(t, fake)
	holdPushIntake(t, database, false)
	syncAll(ctx, next)
	closing := storetest.NewCommitBetweenReads("architecture_sources")
	importer := NewImporter(storetest.TracedStore(t, database, closing), next.github, events.NewBroker())
	t.Cleanup(importer.Close)
	installations, heads := fake.lookups()

	closing.Arm(importer.Close)
	if err := handPush(ctx, importer, archRepo, "main"); err != nil {
		t.Fatalf("Pushed answered %v; want nil", err)
	}
	if !closing.Fired() {
		t.Fatal("Close did not begin as Pushed's read of the sources ended; the test reaches no refused push")
	}
	waitForPushWorkers(t, importer)
	if left := pendingPushes(importer); left != 0 {
		t.Fatalf("%d sources hold pushes after a push Close refused; want none", left)
	}
	if moreInstallations, moreHeads := fake.lookups(); moreInstallations != installations || moreHeads != heads {
		t.Fatalf("a push Close refused cost %d installation lookups and %d head lookups; want none: no worker starts",
			moreInstallations-installations, moreHeads-heads)
	}

	syncAll(ctx, next)
	if moreInstallations, moreHeads := fake.lookups(); moreInstallations-installations != 1 || moreHeads-heads != 1 {
		t.Fatalf("the next process's pass looked up %d installations and %d heads; want 1 of each: the push Close refused is not one the source's last sync covers",
			moreInstallations-installations, moreHeads-heads)
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through capturePushLogs).
func TestAPushWorkerStoppedByCloseSaysWhichPushesNoImportCovered(t *testing.T) {
	fake, importer, database, before := movedSource(t)
	holdPushIntake(t, database, false)
	logged := capturePushLogs(t)

	if err := handPush(context.Background(), importer, archRepo, "main"); err != nil {
		t.Fatalf("Pushed answered %v; want nil", err)
	}
	fake.blobs.waitHeld(t)
	if _, heads := fake.lookups(); heads-before != 1 {
		t.Fatalf("the push's import held in its blob read cost %d head lookups; want 1: it looked the head up before the hold", heads-before)
	}
	testwait.Returns(t, "Close to return after ending the push's held import and waiting for its worker", importer.Close)

	if left := pendingPushes(importer); left != 0 {
		t.Fatalf("%d sources hold pushes after Close; want none", left)
	}
	if recorded := recordedImport(t, database); recorded != commitOne {
		t.Fatalf("after Close cut the push's import short the source records %s; want %s, the import before the push", recorded, commitOne)
	}
	pushWarning(t, logged, pushesUncoveredMessage,
		map[string]any{"project": "CORE", "repo": archRepo, "branch": "main", "pushes": float64(1)})
	if sources, err := importer.scheduledSources(context.Background()); err != nil || len(sources) != 1 || !sources[0].due {
		t.Fatalf("after Close the schedule is %v (err %v); want the pushed source due, which its last sync does not cover", sources, err)
	}
	if imported := logged.Lines(importedAfterPushMessage); imported != "" {
		t.Fatalf("the log names an import after the push; want none, since Close cut it short:\n%s", imported)
	}
	if failed := logged.Lines(importAfterPushFailedMessage); failed != "" {
		t.Fatalf("the log names a failed import after the push; want none, since the error is the stop's own:\n%s", failed)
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
		t.Fatalf("a push whose import failed cost %d head lookups; want 1: one import, which looked the head up and failed", heads)
	}
	if left := pendingPushes(importer); left != 0 {
		t.Fatalf("%d sources hold pushes after the push's import failed; want none, since the failed import covered the push", left)
	}
	if recorded := recordedImport(t, database); !strings.HasPrefix(recorded, "never imported failed: ") {
		t.Fatalf("after the push's import failed the source records %s; want no commit and the failure", recorded)
	}
	pushWarning(t, logged, importAfterPushFailedMessage,
		map[string]any{"project": "CORE", "repo": archRepo, "branch": "main", "pushes": float64(1)})
	if uncovered := logged.Lines(pushesUncoveredMessage); uncovered != "" {
		t.Fatalf("the log names pushes no import covered; want none, since the process did not stop:\n%s", uncovered)
	}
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
			line := strings.ReplaceAll(logged.Lines(importAfterPushFailedMessage), "blob-zebra-plan.md", "{sha}")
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

func TestAPushWhoseImportFailsOnTheDatabaseLeavesItsSourceDue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	holdPushIntake(t, database, false)
	syncAll(ctx, importer)
	if _, err := database.Pool.Exec(ctx, `
		create function refuse_import_failures() returns trigger language plpgsql as $$
		begin
			raise exception 'the test refuses the write of an import failure';
		end $$;
		create trigger refuse_import_failures before update on architecture_sources
			for each row when (new.last_error is not null) execute function refuse_import_failures();
	`); err != nil {
		t.Fatalf("make the database refuse the write of an import failure: %v", err)
	}
	fake.branchMissing = true
	pushImport(t, importer)
	if recorded := recordedImport(t, database); recorded != fake.commit {
		t.Fatalf("after the push's import failed on the database the source records %s; want %s, the import before the push", recorded, fake.commit)
	}

	installations, heads := fake.lookups()
	syncAll(ctx, importer)
	if moreInstallations, moreHeads := fake.lookups(); moreInstallations-installations != 1 || moreHeads-heads != 1 {
		t.Fatalf("the pass after the push's failed import looked up %d installations and %d heads; want 1 of each: an import that recorded nothing covers no push",
			moreInstallations-installations, moreHeads-heads)
	}
}

func seedPush(importer *Importer, at time.Time) string {
	key := syncKey("CORE", archRepo)
	importer.pushMu.Lock()
	defer importer.pushMu.Unlock()
	importer.pushes[key] = &pushedSource{branch: "main", at: []time.Time{at}}
	return key
}

func TestCoverPushesLetsNoAnswerCloseMayHaveCutShortCoverAPush(t *testing.T) {
	t.Parallel()
	pushed := time.Now()
	servedAt := pushed.Add(time.Second)
	for _, c := range []struct {
		name               string
		stopping, whole    bool
		covered, uncovered int
	}{
		{"an answer Close may have cut short, while the process stops", true, false, 0, 1},
		{"a whole answer, while the process stops", true, true, 1, 0},
		{"a failed answer, while the process runs", false, false, 1, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			importer := NewImporter(nil, nil, nil)
			t.Cleanup(importer.Close)
			key := seedPush(importer, pushed)
			if c.stopping {
				importer.abandon()
			}
			covered, uncovered, stopping, again := importer.coverPushes(key, servedAt, c.whole)
			if covered != c.covered || uncovered != c.uncovered || stopping != c.stopping || again {
				t.Fatalf("coverPushes answered covered %d, uncovered %d, stopping %v, again %v; want %d, %d, %v, false",
					covered, uncovered, stopping, again, c.covered, c.uncovered, c.stopping)
			}
			if left := pendingPushes(importer); left != 0 {
				t.Fatalf("%d sources hold pushes after coverPushes answered that the worker returns; want none", left)
			}
		})
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through capturePushLogs).
func TestARefusedBeginSaysThePushIsDropped(t *testing.T) {
	importer := NewImporter(nil, nil, nil)
	logged := capturePushLogs(t)
	importer.Close()

	importer.recordPush(EnabledSource{Project: "CORE", Repo: archRepo}, "main")
	if left := pendingPushes(importer); left != 0 {
		t.Fatalf("%d sources hold pushes after a push Close refused; want none", left)
	}
	pushWarning(t, logged, pushRefusedMessage, map[string]any{"project": "CORE", "repo": archRepo, "branch": "main"})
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
			t.Fatalf("round %d: the last import's head lookup arrived %s before the newest push was asked for; want every push covered by an import whose head lookup came after it",
				round, newest.Sub(looked))
		}
		if left := pendingPushes(importer); left != 0 {
			t.Fatalf("round %d: %d sources still hold pushes after every worker returned; want none", round, left)
		}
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

	t.Run("pushes while the five-minute import runs start one more import", func(t *testing.T) {
		fake, importer, database, before := movedSource(t)
		pushes := startPushBus(t, importer, database)

		timed := syncInBackground(importer)
		fake.blobs.waitHeld(t)
		for range 3 {
			pushes.push(t, "legion", "arch", "refs/heads/main")
		}
		pushes.awaitHandedOver(t)
		if _, heads := fake.lookups(); heads-before != 1 {
			t.Fatalf("while the five-minute import is held, three pushes cost %d head lookups; want 1: the held import's", heads-before)
		}
		fake.blobs.releaseHeld(t)
		if answer := waitForSync(t, timed, "the five-minute import"); answer.err != nil {
			t.Fatalf("the five-minute import answered %v; want nil", answer.err)
		}
		waitForPushWorkers(t, importer)
		if _, heads := fake.lookups(); heads-before != 2 {
			t.Fatalf("three pushes after the five-minute import looked the head up cost %d head lookups with it; want 2: that import, and one more for the three it did not cover", heads-before)
		}
		if recorded := recordedImport(t, database); recorded != commitTwo {
			t.Fatalf("after the imports the source records %s; want %s, the branch's head", recorded, commitTwo)
		}
	})
}

func TestAPassSkipsASyncedSourceOnlyWhileTheDeliveryIntakeHoldsItsDurable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	passReads := func(when string, want int) {
		t.Helper()
		installations, heads := fake.lookups()
		syncAll(ctx, importer)
		if moreInstallations, moreHeads := fake.lookups(); moreInstallations-installations != want || moreHeads-heads != want {
			t.Fatalf("%s, the pass looked up %d installations and %d heads; want %d of each",
				when, moreInstallations-installations, moreHeads-heads, want)
		}
	}
	syncAll(ctx, importer)
	passReads("before the delivery intake took its hold", 1)
	pushes := startPushBus(t, importer, database)
	passReads("while the delivery intake holds its durable", 0)
	pushes.stop()
	passReads("once the delivery intake has stopped", 1)
}

// The importer marks the sources of a push in the transaction its caller gives it and starts no
// import itself. A transaction that rolls back leaves each source as it was and costs GitHub
// nothing. One that commits leaves the source due at the next pass, and its import begins only when
// the caller runs the start Pushed answered.
//
// Fails at BASE, where Pushed marks the sources through the pool in a statement of its own and
// starts their import before it answers: the hand-off whose transaction rolled back cost an
// installation lookup and a head lookup.
func TestAPushMarksItsSourcesInItsCallersTransactionAndImportsThemOnlyOnceStarted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	holdPushIntake(t, database, false)
	syncAll(ctx, importer)
	due := func() bool {
		t.Helper()
		sources, err := importer.scheduledSources(ctx)
		if err != nil || len(sources) != 1 {
			t.Fatalf("the schedule is %v (err %v); want CORE's one source", sources, err)
		}
		return sources[0].due
	}
	if due() {
		t.Fatal("control: the source is due right after its import while the delivery intake holds its durable; the test could not see a mark")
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
		t.Fatalf("a push whose caller's transaction rolled back cost %d installation lookups and %d head lookups; want none: the importer starts no import before its caller commits and runs the start",
			moreInstallations-installations, moreHeads-heads)
	}
	if due() {
		t.Fatal("after its caller's transaction rolled back, the pushed source is due; want it as it was: the mark is written in that transaction")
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
	if !due() {
		t.Fatal("after its caller's transaction committed, the pushed source is not due; want it due, so the next pass imports it if the start never runs")
	}
	waitForPushWorkers(t, importer)
	if moreInstallations, moreHeads := fake.lookups(); moreInstallations != installations || moreHeads != heads {
		t.Fatalf("a committed hand-off whose start has not run cost %d installation lookups and %d head lookups; want none",
			moreInstallations-installations, moreHeads-heads)
	}
	if start == nil {
		t.Fatal("Pushed answered no start for an importer with a GitHub App; want the start of the source's import")
	}
	start()
	waitForPushWorkers(t, importer)
	if moreInstallations, moreHeads := fake.lookups(); moreInstallations-installations != 1 || moreHeads-heads != 1 {
		t.Fatalf("the start of the committed hand-off cost %d installation lookups and %d head lookups; want 1 of each: one import of CORE's source",
			moreInstallations-installations, moreHeads-heads)
	}
	if due() {
		t.Fatal("after the push's import the source is still due; want the import to cover the push")
	}
}

// A push whose hand-off committed and whose import did not finish leaves its source due: the
// process stopped before the import ran, or the import failed on GitHub's 500. The next process
// replays the push's delivery and starts no import for it, so the replay sends GitHub nothing, and
// that process's next pass imports the source.
//
// A regression test, which passes at BASE by design: there the claim commits after the mark, and a
// process that stops after the claim, or an import that fails, leaves the source due as here.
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
			syncAll(ctx, importer)
			if recorded := recordedImport(t, database); recorded != commitOne {
				t.Fatalf("control: the first pass recorded %s; want %s", recorded, commitOne)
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
				t.Fatalf("control: the push's import looked up %d heads and the source records %s; want one import, which failed on GitHub's 500", moreHeads-heads, recorded)
			case !row.failed && (moreHeads != heads || recorded != commitOne):
				t.Fatalf("control: the push to a stopping importer looked up %d heads and the source records %s; want no import and %s", moreHeads-heads, recorded, commitOne)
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
			if sources, err := next.scheduledSources(ctx); err != nil || len(sources) != 1 || !sources[0].due {
				t.Fatalf("after the replay the schedule is %v (err %v); want the pushed source due: no import covered the push", sources, err)
			}
			syncAll(ctx, next)
			if moreInstallations, moreHeads := fake.lookups(); moreInstallations-installations != 1 || moreHeads-heads != 1 {
				t.Fatalf("the next process's pass looked up %d installations and %d heads; want 1 of each: the import of the pushed source",
					moreInstallations-installations, moreHeads-heads)
			}
			if recorded := recordedImport(t, database); recorded != commitTwo {
				t.Fatalf("after the next process's pass the source records %s; want %s, the pushed head", recorded, commitTwo)
			}
		})
	}
}
