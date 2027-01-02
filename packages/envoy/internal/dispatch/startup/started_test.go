package startup

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMain runs the package's tests storetest.DefaultParallel at a time (SetDefaultParallel), under
// storetest.MainEager.
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.MainEager(m))
}

// The two builds the fleet rolls between, and the relation kinds each writes as tuples: the two
// lists differ, so an announcement naming one build with the other's kinds is told apart.
const (
	c1 = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	c2 = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
)

var buildKinds = map[string][]string{
	c1: {"in_document", "mentions"},
	c2: {"anchored_to", "in_document", "mentions", "owned_by"},
}

// buildLists is what each build says it emits: C1 stands for a build of an earlier release, which
// writes neither list, and C2 for a later build that publishes the kinds model.RecordEventTypes
// lists and, unlike this release, adds a field to an existing event, so both of its lists are
// non-empty. An announcement naming one build with the other's lists is told apart, and so is one
// whose payload and row disagree.
var buildLists = map[string]BuildLists{
	c1: {},
	c2: {Emits: model.RecordEventTypes, EmitsFields: []string{"result.recorded:observed"}},
}

// serving is the Deps of a process of build commit: it announces only that commit, with that
// build's kinds and that build's lists.
func serving(pool *store.Pool, publisher Publisher, commit string) Deps {
	return Deps{Pool: pool, Publisher: publisher, Commit: commit, TupleKinds: func() []string { return buildKinds[commit] }, Lists: buildLists[commit]}
}

// recordingPublisher stands in for the bus client: it records every envelope it is asked to
// publish while it is connected and not failing, and refuses the rest. A held publisher's
// publishes answer only once release is called, as a stream's acknowledgement takes what time it
// takes; a publish whose ctx ends first records nothing and returns ctx's error, as the bus client
// sends nothing once its ctx has ended. A hanging publisher's publish never answers before its ctx
// ends. A publisher made with entered closes it once its first publish has begun, counted as
// running, so a test waits for that publish itself rather than for a span.
type recordingPublisher struct {
	// held, when set, holds every publish until release closes it.
	held chan struct{}
	// entered, when set, is closed by the next publish once running counts it, and then cleared.
	entered      chan struct{}
	mu           sync.Mutex
	disconnected bool
	hanging      bool
	failure      error
	published    []contracts.Envelope
	// running counts the publishes that have not returned.
	running int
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
		answered = nil // a nil channel never answers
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

// release answers every held publish, and lets every later one answer at once.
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

// connect sets whether the publisher reports a live connection.
func (p *recordingPublisher) connect(connected bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.disconnected = !connected
}

// register registers a server process serving commit, and deregisters it when the test ends
// unless the test has.
func register(t *testing.T, database *store.Store, commit string) *processes.Registration {
	t.Helper()
	return registerOn(t, database, commit, nil)
}

// registerStopped registers a process serving commit whose heartbeat ticks on a clock nothing
// moves, so its row stays as the registration wrote it, as a process killed without
// deregistering leaves its row.
func registerStopped(t *testing.T, database *store.Store, commit string) *processes.Registration {
	t.Helper()
	return registerOn(t, database, commit, clocktest.New(time.Now()))
}

// registerOn is register with the registration's heartbeat on heartbeats, the real clock where
// it is nil.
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

func TestFleetCensusKeepsAReportReceivedBeforeTheRoster(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	member := registerStopped(t, database, c1)
	keys := auth.SingleSigningKey("early-pod-report-test-key")
	deps := serving(database.Pool, nil, c1)
	deps.PodReports = &PodReportConfig{SigningKeys: keys}
	a := New(deps)
	body, err := json.Marshal(podReport{ID: member.ID, Pod: "new-pod", DocumentDelete: "project:SDCHECK", At: databaseNow(t, database)})
	if err != nil {
		t.Fatal(err)
	}
	payload := string(body)
	a.NotifyFleetPod(keys.SignFor(fleetPodPurpose, payload) + "." + payload)
	pods := readFleetPods(t, a)
	if len(pods) != 1 || pods[0].Pod != "new-pod" || pods[0].Commit != c1 ||
		pods[0].DocumentDelete == nil || *pods[0].DocumentDelete != "project" {
		t.Fatalf("first roster after a registration reports: %+v, want the new pod and its reported project mode", pods)
	}
}

func TestFleetRosterRetainsTheReportWhileTheRegistryReadWaits(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	member := registerStopped(t, database, c1)
	keys := auth.SingleSigningKey("concurrent-report-test-key")
	readerDB := storetest.SingleConnection(t, database)
	deps := serving(readerDB.Pool, nil, c1)
	deps.PodReports = &PodReportConfig{SigningKeys: keys}
	a := New(deps)
	send := func(flag string) {
		t.Helper()
		body, err := json.Marshal(podReport{ID: member.ID, Pod: "reporting-pod", DocumentDelete: flag, At: databaseNow(t, database)})
		if err != nil {
			t.Fatal(err)
		}
		payload := string(body)
		a.NotifyFleetPod(keys.SignFor(fleetPodPurpose, payload) + "." + payload)
	}
	check := func(pods []FleetPod, want string) {
		t.Helper()
		if len(pods) != 1 || pods[0].Pod != "reporting-pod" || pods[0].Commit != c1 ||
			pods[0].DocumentDelete == nil || *pods[0].DocumentDelete != want {
			t.Fatalf("roster during report replacement = %+v, want reporting-pod with flag %s", pods, want)
		}
	}
	send("on")
	check(readFleetPods(t, a), "on")
	var rosterPID uint32
	if err := readerDB.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&rosterPID); err != nil {
		t.Fatal(err)
	}
	hold, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(context.Background()) }()
	if _, err := hold.Exec(ctx, `lock table server_processes in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		pods []FleetPod
		err  error
	}
	answer := make(chan result, 1)
	go func() {
		pods, err := a.FleetPods(ctx)
		answer <- result{pods, err}
	}()
	if early, answered := storetest.WaitForQueuedBehind(t, hold, rosterPID, answer); answered {
		t.Fatalf("roster answered %+v before its query reached the registry lock", early)
	}
	send("off")
	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the roster after the registry lock clears", answer)
	if got.err != nil {
		t.Fatal(got.err)
	}
	check(got.pods, "on")
	check(readFleetPods(t, a), "off")
}

func readFleetPods(t *testing.T, a *Announcer) []FleetPod {
	t.Helper()
	pods, err := a.FleetPods(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	return pods
}

func TestFleetCensusRejectsUnverifiedAndSupersededFlagReports(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	first, second := registerStopped(t, database, c1), registerStopped(t, database, c2)
	firstCommit, secondCommit := c1, c2
	if first.ID < second.ID {
		first, second, firstCommit, secondCommit = second, first, secondCommit, firstCommit
	}
	now := databaseNow(t, database)
	if _, err := database.Pool.Exec(t.Context(), `update server_processes
		set started_at = case when instance = $1 then $3::timestamptz else $4::timestamptz end
		where instance in ($1, $2)`, first.ID, second.ID, now.Add(-time.Hour), now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	const name = "dispatch-one"
	keys := auth.SingleSigningKey("pod-report-test-key")
	deps := serving(database.Pool, nil, c1)
	deps.PodReports = &PodReportConfig{SigningKeys: keys}
	a := New(deps)

	send := func(keys auth.SigningKeys, id, flag string, at time.Time) {
		t.Helper()
		body, err := json.Marshal(podReport{ID: id, Pod: name, DocumentDelete: flag, At: at})
		if err != nil {
			t.Fatal(err)
		}
		payload := string(body)
		a.NotifyFleetPod(keys.SignFor(fleetPodPurpose, payload) + "." + payload)
	}
	requireFlag := func(stage, podName, commit string, flag *string) {
		t.Helper()
		for _, pod := range readFleetPods(t, a) {
			if pod.Pod != podName || pod.Commit != commit {
				continue
			}
			if reflect.DeepEqual(pod.DocumentDelete, flag) {
				return
			}
			t.Fatalf("%s: pod %+v has flag %v, want %v", stage, pod, pod.DocumentDelete, flag)
		}
		t.Fatalf("%s: fleet has no pod %s serving %s", stage, podName, commit)
	}

	off, on := "off", "on"
	sent := now.Add(-2 * time.Second)
	send(keys, first.ID, on, now.Add(-processes.LiveWindow))
	requireFlag("expired report", first.ID, firstCommit, nil)
	send(keys, first.ID, off, sent)
	requireFlag("valid report", name, firstCommit, &off)
	send(auth.SingleSigningKey("other-test-key"), first.ID, on, sent.Add(time.Second))
	requireFlag("report signed by a different key", name, firstCommit, &off)
	send(keys, first.ID, on, sent.Add(-time.Second))
	requireFlag("older report", name, firstCommit, &off)
	send(keys, second.ID, on, sent)
	requireFlag("report from before the registration", second.ID, secondCommit, nil)
	send(keys, second.ID, on, now)
	requireFlag("new registration for the same pod", name, secondCommit, &on)
	if got := readFleetPods(t, a); len(got) != 1 {
		t.Fatalf("two registrations for one name produce %+v, want one pod", got)
	}
}

// announcement is one row of server_build_announcements.
type announcement struct {
	seq         int64
	commit      string
	announcedAt time.Time
	published   bool
	tupleKinds  []string
	lists       BuildLists
}

func databaseNow(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(testwait.Context(t), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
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

// requireEnvelopes requires one announcement row per commit of commits, in that order, each
// published and listing the kinds and the lists of the build it names, and the publisher to hold
// exactly their envelopes, each the one Envelope builds from its row, whose payload carries the
// row's lists: what a reader holds a build to is in the table and on the bus alike, and a row of a
// build that writes no list leaves the member out of its payload.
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

// The fleet's build is announced once each time every live process comes to serve one commit
// the latest announcement does not name: not while a roll has C1 and C2 live, once when the last
// C1 process goes, not again when every process restarts on C2, and again, under a new seq, when
// the fleet rolls back to C1. Each envelope is the one its row builds, its started_at the
// database's announced_at.
//
// Each build announces through an announcer of its own, as each process does, and only the
// commit it serves itself, with its own build's kinds. The C1 process passes first each time the
// fleet comes to agree on C2, as a C1 process whose heartbeat lapsed would, still running but no
// live process: it announces nothing, and the C2 process announces C2 with C2's kinds.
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

// A build nothing stamped names nothing, so a fleet any of whose live processes carries no commit
// is never announced: not alone, and not beside a stamped one.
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

// Two processes passing at once, each on a pool of its own, announce one build once and publish
// it once between them, though one of them reads the announcement as unpublished while the
// other's publish of it is in flight: the publish answers only once a process has passed
// meanwhile, and that pass finds the lock held, reads the announcement and leaves the publish to
// the lock's holder. Each then names the build as the fleet's.
//
// The test orders the passes by what each has done, never by a span or a count of passes. Both
// processes make their first pass at once, and the one that takes the publishing lock enters the
// held publish (entered). The other's first pass ends without that lock, whether it read the
// announcement or ran before the row committed, so the other makes one more pass: it begins once
// the row has committed, since the held publish read it, and while that publish is in flight. Only
// then is the publish released and the holder's pass awaited. Each process then passes once more,
// as Run would at its next wake, with the lock free and the announcement published, so a later
// pass that announces the build again or publishes it a second time fails requireEnvelopes, which
// wants one row and one envelope.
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
	// Ends a pass only if a regression keeps it from ever returning. It ends at GiveUpAt, the
	// moment at which every Receive and Returns below gives up too, so no wait is sure to fail
	// first: where the context ends first, the pass returns, and the ctx.Err check once every pass
	// has returned reports it.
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
	// The holder's pass waits in its held publish, so the first pass to end is the other's.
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

// An announcement made while the publish fails, or while this process's bus is down, stays
// unpublished, and is published once by the first pass whose publish succeeds, this process's
// or another's.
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

// A publish that does not answer within defaultPublishTimeout, production's ten seconds,
// is abandoned with its context, so nothing of it runs on once its pass has given up and moved
// on: the announcement stays unpublished, and a later pass whose publish answers publishes it.
// The bound is armed on this Announcer's own clock, a fake: the pass runs on a goroutine of its
// own, and once its publish has begun and armed the bound the test moves the fake to the bound's
// deadline, which ends the publish's context with context.DeadlineExceeded at no moment of the
// wall clock. The later pass's bound, armed on the fake nothing moves again, never ends, so that
// pass is judged on the publish's answer alone.
func TestAPublishThatOutlivesItsBoundIsAbandoned(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	register(t, database, c1)
	// Ends the hanging publish if a failure leaves it waiting for a bound the test never reached.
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

// fixturePath is the server.started envelope this package's build publishes, shared with
// packages/contracts, whose schema test reads it; the Legion daemon reads none of it.
const fixturePath = "../../../../daemon/internal/intake/testdata/dispatch/server-started.json"

// The envelope of announcement 7 of commit 0f1e2d3… at a fixed time, of a build that says what this
// one says it emits (step, plan and milestone events, handoff.recorded's waits_for and
// result.recorded's request_id, attempt_id and ran), is, field for field, the shared fixture.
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

// A whole pass's read of whether any announcement is unpublished (passRead) is served by the partial
// index of the unpublished rows (server_build_announcements_unpublished), so it costs the same
// however many announcements the table holds: one a release, and none is ever deleted. With 2,000
// published announcements analyzed, the plan of its statement names the index.
func TestTheUnpublishedReadIsServedByItsPartialIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	for _, statement := range []string{
		`insert into server_build_announcements (commit, published_at) select 'c' || n, now() from generate_series(1, 2000) n`,
		`analyze server_build_announcements`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	rows, err := database.Pool.Query(ctx, `explain `+passRead, processes.LiveWindow.Seconds())
	if err != nil {
		t.Fatalf("explain the read of the announcements: %v", err)
	}
	var plan []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("read the plan: %v", err)
		}
		plan = append(plan, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the plan: %v", err)
	}
	if !strings.Contains(strings.Join(plan, "\n"), "server_build_announcements_unpublished") {
		t.Fatalf("the read of the announcements does not read server_build_announcements_unpublished:\n%s", strings.Join(plan, "\n"))
	}
}
