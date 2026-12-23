package startup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.MainEager(m))
}

const (
	c1 = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	c2 = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
)

var buildKinds = map[string][]string{
	c1: {"in_document", "mentions"},
	c2: {"anchored_to", "in_document", "mentions", "owned_by"},
}

var buildLists = map[string]BuildLists{
	c1: {},
	c2: {Emits: model.RecordEventTypes, EmitsFields: []string{"result.recorded:observed"}},
}

func serving(pool *store.Pool, publisher Publisher, commit string) Deps {
	return Deps{Pool: pool, Publisher: publisher, Commit: commit, TupleKinds: func() []string { return buildKinds[commit] }, Lists: buildLists[commit]}
}

type recordingPublisher struct {
	held         chan struct{}
	entered      chan struct{}
	mu           sync.Mutex
	disconnected bool
	hanging      bool
	failure      error
	published    []contracts.Envelope
	running      int
}

func (p *recordingPublisher) Connected() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.disconnected
}

func (p *recordingPublisher) PublishReportingDuplicateWithin(ctx context.Context, item contracts.Envelope) (bool, error) {
	p.mu.Lock()
	p.running++
	hanging, answered := p.hanging, p.held
	if p.entered != nil {
		close(p.entered)
		p.entered = nil
	}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.running--
	}()
	switch {
	case hanging:
		answered = nil
	case answered == nil:
		answered = make(chan struct{})
		close(answered)
	}
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-answered:
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failure != nil {
		return false, p.failure
	}
	p.published = append(p.published, item)
	return false, nil
}

func (p *recordingPublisher) hang(hanging bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.hanging = hanging
}

func (p *recordingPublisher) release() {
	close(p.held)
}

func (p *recordingPublisher) inFlight() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.running
}

func (p *recordingPublisher) fail(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failure = err
}

func (p *recordingPublisher) envelopes() []contracts.Envelope {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]contracts.Envelope(nil), p.published...)
}

func (p *recordingPublisher) connect(connected bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.disconnected = !connected
}

func register(t *testing.T, database *store.Store, commit string) *processes.Registration {
	t.Helper()
	return registerOn(t, database, commit, nil)
}

func registerStopped(t *testing.T, database *store.Store, commit string) *processes.Registration {
	t.Helper()
	return registerOn(t, database, commit, clocktest.New(time.Now()))
}

func registerOn(t *testing.T, database *store.Store, commit string, heartbeats *clocktest.Fake) *processes.Registration {
	t.Helper()
	keys, err := auth.ParseSigningKeys("startup-test-key")
	if err != nil {
		t.Fatal(err)
	}
	instance := processes.Instance{Commit: commit, SigningKeys: keys.Fingerprints()}
	if heartbeats != nil {
		instance.Clock = heartbeats
	}
	registration, err := processes.Register(context.Background(), database.Pool, instance, nil)
	if err != nil {
		t.Fatalf("register a process serving %q: %v", commit, err)
	}
	t.Cleanup(func() { _ = registration.Deregister(context.Background()) })
	return registration
}

func deregister(t *testing.T, registrations ...*processes.Registration) {
	t.Helper()
	for _, r := range registrations {
		if err := r.Deregister(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

type announcement struct {
	seq         int64
	commit      string
	announcedAt time.Time
	published   bool
	tupleKinds  []string
	lists       BuildLists
}

func announcements(t *testing.T, database *store.Store) []announcement {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select seq, commit, announced_at, published_at is not null, tuple_kinds, emits, emits_fields from server_build_announcements order by seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var all []announcement
	for rows.Next() {
		var a announcement
		if err := rows.Scan(&a.seq, &a.commit, &a.announcedAt, &a.published, &a.tupleKinds, &a.lists.Emits, &a.lists.EmitsFields); err != nil {
			t.Fatal(err)
		}
		all = append(all, a)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return all
}

func requireEnvelopes(t *testing.T, database *store.Store, publisher *recordingPublisher, commits ...string) {
	t.Helper()
	got := publisher.envelopes()
	rows := announcements(t, database)
	if len(got) != len(commits) || len(rows) != len(commits) {
		t.Fatalf("published %d envelopes from %d announcements %+v, want %d naming %v: %+v", len(got), len(rows), rows, len(commits), commits, got)
	}
	for i, row := range rows {
		want, err := Envelope(row.commit, row.seq, row.announcedAt, row.lists)
		if err != nil {
			t.Fatal(err)
		}
		if row.commit != commits[i] || !row.published || !reflect.DeepEqual(got[i], want) {
			t.Fatalf("announcement %d = %+v published as %+v, want %s published as %+v", i, row, got[i], commits[i], want)
		}
		if !reflect.DeepEqual(row.tupleKinds, buildKinds[row.commit]) {
			t.Fatalf("announcement %d names %s with the kinds %v, want that build's own %v", i, row.commit, row.tupleKinds, buildKinds[row.commit])
		}
		if !reflect.DeepEqual(row.lists, buildLists[row.commit]) {
			t.Fatalf("announcement %d names %s with the lists %+v, want that build's own %+v", i, row.commit, row.lists, buildLists[row.commit])
		}
		var payload struct {
			Emits       *[]string `json:"emits"`
			EmitsFields *[]string `json:"emits_fields"`
		}
		if err := json.Unmarshal([]byte(got[i].Payload), &payload); err != nil {
			t.Fatalf("decode announcement %d's payload: %v", i, err)
		}
		for _, list := range []struct {
			name    string
			row     []string
			carried *[]string
		}{{"emits", row.lists.Emits, payload.Emits}, {"emits_fields", row.lists.EmitsFields, payload.EmitsFields}} {
			switch {
			case list.row == nil && list.carried != nil:
				t.Fatalf("announcement %d's payload carries %s %v, its row none: the bus and the table disagree", i, list.name, *list.carried)
			case list.row != nil && (list.carried == nil || !slices.Equal(*list.carried, list.row)):
				t.Fatalf("announcement %d's payload carries %s %v, its row %v: the bus and the table disagree", i, list.name, list.carried, list.row)
			}
		}
	}
}

func requireFleetCommit(t *testing.T, a *Announcer, want string) {
	t.Helper()
	got := a.FleetCommit()
	switch {
	case want == "" && got != nil:
		t.Fatalf("FleetCommit = %q, want nil", *got)
	case want != "" && (got == nil || *got != want):
		t.Fatalf("FleetCommit = %v, want %q", got, want)
	}
}

func TestTheFleetsBuildIsAnnouncedOnceEachTimeItChanges(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	publisher := &recordingPublisher{}
	onC1 := New(serving(database.Pool, publisher, c1))
	onC2 := New(serving(database.Pool, publisher, c2))
	ctx := context.Background()

	old := register(t, database, c1)
	rolled := register(t, database, c2)
	onC1.pass(ctx)
	onC2.pass(ctx)
	requireEnvelopes(t, database, publisher)
	requireFleetCommit(t, onC2, "")

	deregister(t, old)
	onC1.pass(ctx)
	if rows := announcements(t, database); len(rows) != 0 {
		t.Fatalf("a process serving %s announced %+v for a fleet serving %s alone; a process announces only the commit it serves", c1, rows, c2)
	}
	onC2.pass(ctx)
	requireEnvelopes(t, database, publisher, c2)
	requireFleetCommit(t, onC2, c2)

	deregister(t, rolled)
	restarted := []*processes.Registration{register(t, database, c2), register(t, database, c2)}
	onC2.pass(ctx)
	onC2.pass(ctx)
	requireEnvelopes(t, database, publisher, c2)

	deregister(t, restarted...)
	register(t, database, c1)
	onC2.pass(ctx)
	requireEnvelopes(t, database, publisher, c2)
	onC1.pass(ctx)
	requireEnvelopes(t, database, publisher, c2, c1)
	requireFleetCommit(t, onC1, c1)
}

func TestAnUnstampedBuildIsNeverAnnounced(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	publisher := &recordingPublisher{}
	announcer := New(serving(database.Pool, publisher, c1))
	unstamped := register(t, database, "")
	announcer.pass(context.Background())
	requireEnvelopes(t, database, publisher)

	register(t, database, c1)
	announcer.pass(context.Background())
	requireEnvelopes(t, database, publisher)
	requireFleetCommit(t, announcer, "")

	deregister(t, unstamped)
	announcer.pass(context.Background())
	requireEnvelopes(t, database, publisher, c1)
}

func TestTwoAnnouncersAtOnceAnnounceAndPublishOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	register(t, database, c1)
	entered := make(chan struct{})
	publisher := &recordingPublisher{held: make(chan struct{}), entered: entered}
	announcers := []*Announcer{
		New(serving(database.Pool, publisher, c1)),
		New(serving(storetest.SecondProcess(t, database).Pool, publisher, c1)),
	}
	ctx := testwait.Context(t)
	start := make(chan struct{})
	finished := make(chan int, len(announcers))
	for i, a := range announcers {
		go func() {
			<-start
			a.pass(ctx)
			finished <- i
		}()
	}
	close(start)
	testwait.Receive(t, "one process's publish of the announcement", entered)
	other := announcers[testwait.Receive(t, "the first pass of the process whose publish is not held", finished)]
	if running := publisher.inFlight(); running != 1 {
		t.Fatalf("%d publishes in flight once the other process's first pass ended, want the held one", running)
	}
	testwait.Returns(t, "a pass of the other process made while the holder's publish is held", func() { other.pass(ctx) })
	if rows := announcements(t, database); len(rows) != 1 || rows[0].published {
		t.Fatalf("announcements while the holder's publish is held = %+v, want one unpublished", rows)
	}
	if got := publisher.envelopes(); len(got) != 0 {
		t.Fatalf("published %+v before the held publish was released", got)
	}
	requireFleetCommit(t, other, c1)
	publisher.release()
	testwait.Receive(t, "the pass of the process whose publish was held", finished)
	for _, a := range announcers {
		a.pass(ctx)
	}
	if err := ctx.Err(); err != nil {
		t.Errorf("the passes ran until the bound ended them: %v", err)
	}
	requireEnvelopes(t, database, publisher, c1)
	for _, a := range announcers {
		requireFleetCommit(t, a, c1)
	}
}

func TestAnAnnouncementIsPublishedOnceAPublishSucceeds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	register(t, database, c1)
	ctx := context.Background()

	down := &recordingPublisher{disconnected: true}
	New(serving(database.Pool, down, c1)).pass(ctx)
	if rows := announcements(t, database); len(rows) != 1 || rows[0].published {
		t.Fatalf("announcements after a pass with the bus down = %+v, want one unpublished", rows)
	}

	failing := &recordingPublisher{}
	failing.fail(errors.New("stream unavailable"))
	announcer := New(serving(database.Pool, failing, c1))
	announcer.pass(ctx)
	announcer.pass(ctx)
	if rows := announcements(t, database); len(rows) != 1 || rows[0].published {
		t.Fatalf("announcements after failed publishes = %+v, want one unpublished", rows)
	}
	requireFleetCommit(t, announcer, c1)

	failing.fail(nil)
	announcer.pass(ctx)
	announcer.pass(ctx)
	requireEnvelopes(t, database, failing, c1)
	if got := down.envelopes(); len(got) != 0 {
		t.Fatalf("a publisher with no connection was asked to publish %+v", got)
	}
}

func TestAPublishThatOutlivesItsBoundIsAbandoned(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	register(t, database, c1)
	ctx := testwait.Context(t)

	entered := make(chan struct{})
	publisher := &recordingPublisher{entered: entered}
	publisher.hang(true)
	announcer := New(serving(database.Pool, publisher, c1))
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	bound := clocktest.New(start)
	announcer.clock = bound
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		announcer.pass(ctx)
	}()
	testwait.Receive(t, "the pass's publish of the announcement", entered)
	bound.AwaitArmedAt(t, "the publish's bound, production's ten seconds", start.Add(10*time.Second))
	bound.Advance(10 * time.Second)
	testwait.Receive(t, "the pass whose publish outlived its bound", passed)
	if running := publisher.inFlight(); running != 0 {
		t.Fatalf("%d publishes still running after the pass that gave up on them", running)
	}
	if rows := announcements(t, database); len(rows) != 1 || rows[0].published {
		t.Fatalf("announcements after an abandoned publish = %+v, want one unpublished", rows)
	}
	if got := publisher.envelopes(); len(got) != 0 {
		t.Fatalf("an abandoned publish published %+v", got)
	}

	publisher.hang(false)
	announcer.pass(ctx)
	requireEnvelopes(t, database, publisher, c1)
}

const fixturePath = "../../../../daemon/internal/intake/testdata/dispatch/server-started.json"

func TestTheBuiltEnvelopeIsTheSharedFixture(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatal(err)
	}
	var fixture contracts.Envelope
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	built, err := Envelope("0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c", 7, time.Date(2026, 10, 27, 12, 0, 0, 345_000_000, time.UTC),
		BuildLists{Emits: model.RecordEventTypes, EmitsFields: model.RecordEventFields})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(built, fixture) {
		t.Fatalf("built envelope = %+v\nwant the fixture %+v", built, fixture)
	}
}
