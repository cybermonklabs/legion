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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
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

func pendingPushes(importer *Importer) int {
	importer.pushMu.Lock()
	defer importer.pushMu.Unlock()
	return len(importer.pushes)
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

	if err := importer.Pushed(ctx, "Legion/ARCH", "main", nil); err != nil {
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

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := importer.Pushed(cancelled, archRepo, "main", nil); err != nil {
		t.Fatalf("Pushed after Close answered %v; want nil, with the source marked for the next start pass", err)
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
	syncAll(ctx, importer)
	importer.Close()
	if err := importer.Pushed(ctx, archRepo, "main", nil); err != nil {
		t.Fatalf("Pushed after Close answered %v; want nil", err)
	}

	next := NewImporter(database, importer.github, events.NewBroker())
	t.Cleanup(next.Close)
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
	syncAll(ctx, next)
	closing := storetest.NewCommitBetweenReads("architecture_sources")
	importer := NewImporter(storetest.TracedStore(t, database, closing), next.github, events.NewBroker())
	t.Cleanup(importer.Close)
	installations, heads := fake.lookups()

	closing.Arm(importer.Close)
	if err := importer.Pushed(ctx, archRepo, "main", nil); err != nil {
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
	logged := capturePushLogs(t)

	if err := importer.Pushed(context.Background(), archRepo, "main", nil); err != nil {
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
	pushWarning(t, logged, eventsUncoveredMessage,
		map[string]any{"project": "CORE", "repo": archRepo, "branch": "main", "event": "push", "events": float64(1)})
	if sources, err := importer.unreadSources(context.Background()); err != nil || len(sources) != 1 {
		t.Fatalf("after Close a start pass would read %v (err %v); want the pushed source, which its last sync does not cover", sources, err)
	}
	if imported := logged.Lines(importedAfterEventMessage); imported != "" {
		t.Fatalf("the log names an import after the push; want none, since Close cut it short:\n%s", imported)
	}
	if failed := logged.Lines(importAfterEventFailedMessage); failed != "" {
		t.Fatalf("the log names a failed import after the push; want none, since the error is the stop's own:\n%s", failed)
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through capturePushLogs).
func TestAPushWhoseImportFailsWhileTheProcessRunsSaysSo(t *testing.T) {
	fake := &fakeSource{t: t, files: validFiles(), branchMissing: true}
	importer, database := newImporterFixture(t, fake)
	logged := capturePushLogs(t)

	if err := importer.Pushed(context.Background(), archRepo, "main", nil); err != nil {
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
	pushWarning(t, logged, importAfterEventFailedMessage,
		map[string]any{"project": "CORE", "repo": archRepo, "branch": "main", "event": "push", "events": float64(1)})
	if uncovered := logged.Lines(eventsUncoveredMessage); uncovered != "" {
		t.Fatalf("the log names pushes no import covered; want none, since the process did not stop:\n%s", uncovered)
	}
}

func TestAPushWhoseImportFailsOnTheDatabaseLeavesItsSourceDue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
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

	importer.recordEvent(EnabledSource{Project: "CORE", Repo: archRepo}, "main", eventPush)
	if left := pendingPushes(importer); left != 0 {
		t.Fatalf("%d sources hold pushes after a push Close refused; want none", left)
	}
	pushWarning(t, logged, eventRefusedMessage, map[string]any{"project": "CORE", "repo": archRepo, "branch": "main", "event": "push"})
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
					if err := importer.Pushed(ctx, archRepo, "main", nil); err != nil {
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
	publisher *bus.Client
	sent      int
	stop      func()
}

func startPushBus(t *testing.T, importer *Importer, database *store.Store) *pushBus {
	t.Helper()
	_, natsURL := testnats.Start(t)
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	publisher, err := bus.Connect([]string{natsURL})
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
	stop, err := delivery.StartIntakes(ctx, func(name string) (*bus.Client, error) {
		return bus.Connect([]string{natsURL}, bus.WithName(name))
	}, database.Pool, leases, importer.github, events.NewBroker(), nil, importer, delivery.NewAttributor(), nil, nil, nil)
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
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return pushes.durable(), err == nil && info.PushBound
	})
	return pushes
}

func (b *pushBus) push(t *testing.T, owner, name, ref string) {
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
	b.sent++
	id := fmt.Sprintf("push-%d", b.sent)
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
	stream, err := b.publisher.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	last := stream.State.LastSeq
	testwait.UntilPolling(t, 50*time.Millisecond, fmt.Sprintf("the delivery intake to acknowledge through stream sequence %d", last), func() (string, bool) {
		info, err := b.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return b.durable(), err == nil && info.NumPending == 0 && info.NumAckPending == 0 && info.AckFloor.Stream >= last
	})
}

func (b *pushBus) durable() string {
	info, err := b.publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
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

// A source whose last read GitHub refused the App for its access is read by no start pass within
// the day, and once by a grant on its installation or on an installation of its repository's owner;
// a grant elsewhere reads it not at all.
func TestAGrantReadsOnceASourceWhoseReadTheAppWasRefused(t *testing.T) {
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
			requireNoPassReads(t, fake, importer, database, "a read the App was refused")

			before := countsOf(fake)
			if err := importer.Granted(ctx, row.installation, row.account); err != nil {
				t.Fatalf("Granted answered %v; want nil", err)
			}
			waitForPushWorkers(t, importer)
			want := 0
			if row.read {
				want = 1
			}
			if made := countsOf(fake).since(before); made.heads != want {
				t.Fatalf("the grant made %+v GitHub calls; want %d head lookups", made, want)
			}
			if recorded := recordedImport(t, database); row.read != strings.HasPrefix(recorded, commitOne) {
				t.Fatalf("after the grant the source records %s; want an import of %s: %t", recorded, commitOne, row.read)
			}
		})
	}
}

// A grant reads a source whose last read refused its notes, as it reads every source of its
// installation, and reads none of the notes again: the tree it refused is unchanged.
func TestAGrantReadsASourceWhoseNotesFailedWithoutReadingItsNotesAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: unparsableFiles()}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err == nil {
		t.Fatalf("the sync of notes that do not parse answered %+v; want its failure", answer)
	}
	before := countsOf(fake)
	if err := importer.Granted(ctx, 11, "legion"); err != nil {
		t.Fatalf("Granted answered %v; want nil", err)
	}
	waitForPushWorkers(t, importer)
	if made := countsOf(fake).since(before); made.heads != 1 || made.blobs != 0 {
		t.Fatalf("the grant made %+v GitHub calls; want 1 head lookup and no blob read", made)
	}
	if recorded := recordedImport(t, database); !strings.Contains(recorded, "duplicate component id") {
		t.Fatalf("after the grant the source records %s; want the parse failure kept", recorded)
	}
}

// A save of a source in Settings reads it once, at its new head, and no start pass reads it after.
func TestASaveReadsTheSourceOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	fake.commit = commitTwo
	reSaveSource(t, importer)
	before := countsOf(fake)
	importer.Saved("CORE", archRepo, "main")
	waitForPushWorkers(t, importer)
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the save made %+v GitHub calls; want 1 head lookup", made)
	}
	if recorded := recordedImport(t, database); !strings.HasPrefix(recorded, commitTwo) {
		t.Fatalf("after the save the source records %s; want an import of %s", recorded, commitTwo)
	}
	requireNoPassReads(t, fake, importer, database, "the save's import")
}

// A push's import that GitHub fails with a 5xx tries again, 4 times at most, before it records the
// failure; a 4xx is recorded at once.
func TestAPushImportThatGitHubFailsWithA5xxTriesAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		status   int
		failures int
		heads    int
		imported bool
	}{
		{"a 502 that GitHub stops answering after 2 tries", http.StatusBadGateway, 2, 3, true},
		{"a 502 on every try, which the import records after 4 more tries", http.StatusBadGateway, -1, 5, false},
		{"a 422, which the import records at once", http.StatusUnprocessableEntity, -1, 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeSource{t: t, files: validFiles(), treeStatus: row.status}
			importer, database := newImporterFixture(t, fake)
			importer.retryWait = time.Millisecond
			tries := 0
			importer.afterPushSync = func() {
				tries++
				if tries == row.failures {
					fake.treeStatus = 0
				}
			}
			pushImport(t, importer)
			if _, heads := fake.lookups(); heads != row.heads {
				t.Fatalf("the push's import looked the head up %d times; want %d", heads, row.heads)
			}
			if recorded := recordedImport(t, database); row.imported != strings.HasPrefix(recorded, commitOne) {
				t.Fatalf("after the push the source records %s; want an import of %s: %t", recorded, commitOne, row.imported)
			}
		})
	}
}
