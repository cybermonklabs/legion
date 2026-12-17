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
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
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

// serving is the Deps of a process of build commit: it announces only that commit, with that
// build's kinds.
func serving(pool *store.Pool, publisher Publisher, commit string) Deps {
	return Deps{Pool: pool, Publisher: publisher, Commit: commit, TupleKinds: func() []string { return buildKinds[commit] }}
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
	registration, err := processes.Register(context.Background(), database.Pool, instance)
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

// announcement is one row of server_build_announcements.
type announcement struct {
	seq         int64
	commit      string
	announcedAt time.Time
	published   bool
	tupleKinds  []string
}

func announcements(t *testing.T, database *store.Store) []announcement {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select seq, commit, announced_at, published_at is not null, tuple_kinds from server_build_announcements order by seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var all []announcement
	for rows.Next() {
		var a announcement
		if err := rows.Scan(&a.seq, &a.commit, &a.announcedAt, &a.published, &a.tupleKinds); err != nil {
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
// published and listing the kinds of the build it names, and the publisher to hold exactly their
// envelopes, each the one Envelope builds from its row.
func requireEnvelopes(t *testing.T, database *store.Store, publisher *recordingPublisher, commits ...string) {
	t.Helper()
	got := publisher.envelopes()
	rows := announcements(t, database)
	if len(got) != len(commits) || len(rows) != len(commits) {
		t.Fatalf("published %d envelopes from %d announcements %+v, want %d naming %v: %+v", len(got), len(rows), rows, len(commits), commits, got)
	}
	for i, row := range rows {
		want, err := Envelope(row.commit, row.seq, row.announcedAt)
		if err != nil {
			t.Fatal(err)
		}
		if row.commit != commits[i] || !row.published || !reflect.DeepEqual(got[i], want) {
			t.Fatalf("announcement %d = %+v published as %+v, want %s published as %+v", i, row, got[i], commits[i], want)
		}
		if !reflect.DeepEqual(row.tupleKinds, buildKinds[row.commit]) {
			t.Fatalf("announcement %d names %s with the kinds %v, want that build's own %v", i, row.commit, row.tupleKinds, buildKinds[row.commit])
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

// fixturePath is the server.started envelope the Legion daemon's intake decodes, shared with it
// and with packages/contracts: the build this package publishes is the one the daemon reads.
const fixturePath = "../../../../daemon/internal/intake/testdata/dispatch/server-started.json"

// The envelope of announcement 7 of commit 0f1e2d3… at a fixed time is, field for field, the
// shared fixture.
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
	built, err := Envelope("0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c", 7, time.Date(2026, 10, 27, 12, 0, 0, 345_000_000, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(built, fixture) {
		t.Fatalf("built envelope = %+v\nwant the fixture %+v", built, fixture)
	}
}

// loopWait is one report of the announcer's loop's Waiting (duty.WokenLoop.Waiting): the moment
// its one timer is armed for, with ok true, or ok false for a rest, in which it holds no timer and
// waits for a wake alone; and how many passes the loop had run before it.
type loopWait struct {
	at     time.Time
	ok     bool
	passes int64
}

// loopRun is a run of the announcer's loop that counts its passes and reports each wait it is
// about to make on waits, where the loop stays until the test lets it go on (release, next): so
// the test reads what the loop did after each pass, and the loop does nothing while the test reads.
type loopRun struct {
	waits  chan loopWait
	resume chan struct{}
	held   bool
	passes atomic.Int64
}

// runLoop runs the loop build makes, of the run's own context, as duty.RunWoken runs it, with its
// passes counted and each wait reported (loopRun), until the test ends, and waits for it to
// return before the test's own cleanups go on.
func runLoop(t *testing.T, build func(ctx context.Context) duty.WokenLoop) *loopRun {
	t.Helper()
	run := &loopRun{waits: make(chan loopWait), resume: make(chan struct{})}
	ctx, stop := context.WithCancel(context.Background())
	loop := build(ctx)
	pass := loop.Pass
	loop.Pass = func(ctx context.Context) time.Time {
		run.passes.Add(1)
		return pass(ctx)
	}
	loop.Waiting = func(at time.Time, ok bool) {
		select {
		case run.waits <- loopWait{at: at, ok: ok, passes: run.passes.Load()}:
		case <-ctx.Done():
			return
		}
		select {
		case <-run.resume:
		case <-ctx.Done():
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		duty.RunWoken(ctx, loop)
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the announcer's loop to return", done)
	})
	return run
}

// release lets the loop go on from the wait the test took last, if the loop is held there.
func (r *loopRun) release(t *testing.T) {
	t.Helper()
	if r.held {
		testwait.Returns(t, "the announcer's loop to go on from its last wait", func() { r.resume <- struct{}{} })
		r.held = false
	}
}

// next lets the loop go on from the wait the test took last, and is its next report: the loop
// stays at that wait until the test's next call, or the test's end.
func (r *loopRun) next(t *testing.T, what string) loopWait {
	t.Helper()
	r.release(t)
	r.held = true
	return testwait.Receive(t, what, r.waits)
}

// waitingWhere takes the loop's waits until one at which it waits for a wake or for a due time
// still ahead on its clock, of which holds is true, and answers it. The loop's clock is a fake
// nothing moves, so a due time a pass asked for never comes, and only a wake runs a pass.
func waitingWhere(t *testing.T, run *loopRun, fake *clocktest.Fake, what string, holds func(loopWait) bool) loopWait {
	t.Helper()
	for {
		wait := run.next(t, what)
		if (!wait.ok || wait.at.After(fake.Now())) && holds(wait) {
			return wait
		}
	}
}

// fakeLoopClock is the fake an announcer's loop runs on in the tests of its waits.
func fakeLoopClock() *clocktest.Fake {
	return clocktest.New(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
}

// statementLog is a tracer (pgx.QueryTracer) of an announcer's pool that keeps every statement the
// announcer sends, so a test reads what each of its passes sent.
type statementLog struct {
	mu   sync.Mutex
	sent []sentStatement
}

// sentStatement is one statement an announcer sent: its text, its white space folded, and its
// arguments.
type sentStatement struct {
	sql  string
	args []any
}

func (s *statementLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, sentStatement{sql: foldSpace(data.SQL), args: data.Args})
	return ctx
}

func (s *statementLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// take is the statements sent since the last take.
func (s *statementLog) take() []sentStatement {
	s.mu.Lock()
	defer s.mu.Unlock()
	sent := s.sent
	s.sent = nil
	return sent
}

// texts is the text of each of sent.
func texts(sent []sentStatement) []string {
	all := make([]string, 0, len(sent))
	for _, s := range sent {
		all = append(all, s.sql)
	}
	return all
}

// foldSpace is sql with each run of white space one space, and none at either end.
func foldSpace(sql string) string {
	return strings.Join(strings.Fields(sql), " ")
}

// relationsRead is every table the plan of sent reads, by name, sorted, once each: the plan
// `explain (format json)` gives sent's text with its arguments, on database's pool, walked through
// its child plans and subplans. A statement's text names what the planner reads only as the plan
// shows it, so a check of what a pass reads reads the plan.
func relationsRead(t *testing.T, database *store.Store, sent sentStatement) []string {
	t.Helper()
	var plan []byte
	if err := database.Pool.QueryRow(testwait.Context(t), "explain (format json) "+sent.sql, sent.args...).Scan(&plan); err != nil {
		t.Fatalf("explain %q: %v", sent.sql, err)
	}
	var roots []map[string]any
	if err := json.Unmarshal(plan, &roots); err != nil {
		t.Fatalf("read the plan of %q: %v", sent.sql, err)
	}
	var names []string
	var walk func(node map[string]any)
	walk = func(node map[string]any) {
		if name, ok := node["Relation Name"].(string); ok {
			names = append(names, name)
		}
		children, _ := node["Plans"].([]any)
		for _, child := range children {
			if child, ok := child.(map[string]any); ok {
				walk(child)
			}
		}
	}
	for _, root := range roots {
		if node, ok := root["Plan"].(map[string]any); ok {
			walk(node)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// requireLapseWait fails unless wait is the loop's timer armed for a lapse of a live member's
// heartbeat after passes passes: ahead of now, and at most processes.LiveWindow ahead.
func requireLapseWait(t *testing.T, what string, wait loopWait, now time.Time, passes int64) {
	t.Helper()
	if !wait.ok || wait.passes != passes || !wait.at.After(now) || wait.at.After(now.Add(processes.LiveWindow)) {
		t.Fatalf("after %s the announcer waits %+v, want its timer armed after %d passes for the next lapse of a live member's heartbeat, "+
			"after %v and at most %v later", what, wait, passes, now, processes.LiveWindow)
	}
}

// A roll's last old process deregisters at the end of its drain, and that delete's notification
// of the registry's members (processes.MembershipChannel) wakes the announcer, which announces the
// new build at once rather than at the next lapse of a member's heartbeat. The announcer runs Run's
// loop on Run's wake (loop, wake), on the database's listener hub, and its clock is a fake nothing
// moves, so no due time it asks for comes and only a wake runs a pass. Its boot pass and the
// passes the hub's LISTENs give its wakes read a C1 process and a C2 process live and announce
// nothing; the C1 process deregisters, and the pass its delete wakes announces C2 and publishes
// it.
func TestTheAnnouncerAnnouncesWhenTheLastOldProcessLeaves(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	old := register(t, database, c1)
	register(t, database, c2)
	publisher := &recordingPublisher{}
	announcer := New(serving(database.Pool, publisher, c2))
	fake := fakeLoopClock()
	announcer.clock = fake
	run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, announcer.wake(ctx)) })
	waitingWhere(t, run, fake, "the wait after the boot pass and the passes the hub's LISTENs owe",
		func(wait loopWait) bool { return wait.passes >= 2 })
	requireEnvelopes(t, database, publisher)
	run.release(t)

	deregister(t, old)
	waitingWhere(t, run, fake, "the wait after the pass the deregistration woke", func(loopWait) bool { return len(announcements(t, database)) > 0 })
	requireEnvelopes(t, database, publisher, c2)
}

// stampHeartbeat sets the registry row of instance to have heartbeated ahead of the database's
// clock (behind it, where ahead is negative), and answers the heartbeat it wrote.
func stampHeartbeat(t *testing.T, database *store.Store, instance string, ahead time.Duration) time.Time {
	t.Helper()
	var stamped time.Time
	if err := database.Pool.QueryRow(testwait.Context(t), `
		update server_processes set heartbeat_at = clock_timestamp() + make_interval(secs => $2) where instance = $1
		returning heartbeat_at`, instance, ahead.Seconds()).Scan(&stamped); err != nil {
		t.Fatalf("stamp process %s's heartbeat %v ahead of the database's clock: %v", instance, ahead, err)
	}
	return stamped
}

// databaseNow reads the database's clock.
func databaseNow(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(testwait.Context(t), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

// A process killed without deregistering stops heartbeating and leaves its row, and leaves the
// fleet the announcer reads once its heartbeat lapses (processes.LiveWindow), long before a prune
// removes the row: each whole pass arms the loop's timer for the earliest lapse of a live process's
// heartbeat, and the pass at that time finds the lapse and announces the build the rest serve. A
// C1 process whose heartbeat ticks on a clock nothing moves, and a live C2 process; the C2
// process's announcer runs Run's loop on a fake clock and no wake. The C1 row is stamped an hour
// ahead through the boot pass, so the pass reads it live however late it runs, and then stamped at
// the database's clock, its last heartbeat. Once that clock has passed the heartbeat's lapse, the
// test moves the fake to the timer the boot pass armed, and C2 is announced at a database time from
// the lapse to a live window after it, with the C1 row still in the registry.
func TestAProcessWhoseHeartbeatStopsLeavesTheFleetAtItsLapse(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	killed := registerStopped(t, database, c1)
	register(t, database, c2)
	stampHeartbeat(t, database, killed.ID, time.Hour)
	publisher := &recordingPublisher{}
	announcer := New(serving(database.Pool, publisher, c2))
	fake := fakeLoopClock()
	announcer.clock = fake
	run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, make(chan struct{})) })
	run.next(t, "the announcer's wait before its boot pass")
	due := run.next(t, "the announcer's wait after its boot pass")
	requireLapseWait(t, "a boot pass that read a C1 and a C2 process live", due, fake.Now(), 1)
	requireEnvelopes(t, database, publisher)

	lapse := stampHeartbeat(t, database, killed.ID, 0).Add(processes.LiveWindow)
	testwait.Until(t, "the database's clock to pass the C1 process's lapse", func() (time.Time, bool) {
		now := databaseNow(t, database)
		return now, !now.Before(lapse)
	})
	run.release(t)
	fake.Set(due.at)
	run.next(t, "the announcer's wait after the pass at the lapse")
	rows := announcements(t, database)
	if len(rows) != 1 || rows[0].commit != c2 {
		t.Fatalf("announcements after the pass at the C1 process's lapse at %v = %+v, want one naming %s", lapse, rows, c2)
	}
	if at := rows[0].announcedAt; at.Before(lapse) || at.After(lapse.Add(processes.LiveWindow)) {
		t.Fatalf("%s was announced at %v, want from the C1 process's lapse at %v to %v later", c2, at, lapse, processes.LiveWindow)
	}
	requireEnvelopes(t, database, publisher, c2)
	var held bool
	if err := database.Pool.QueryRow(testwait.Context(t), `select exists (select from server_processes where instance = $1)`, killed.ID).Scan(&held); err != nil || !held {
		t.Fatalf("the C1 process's row is held: %v (%v), want it still in the registry: no prune ran", held, err)
	}
}

// The cutoff a whole pass keeps for the passes at a lapse is the one it read the live processes by,
// in the same read: a process the pass counted live, whose heartbeat lapses after that read and
// before the pass ends, is found at the next lapse. A C1 process, stamped an hour ahead, and a live
// C2 process, with an announcement of C1 that another process inserted and nobody published; the
// C2 process's announcer runs Run's loop on a fake clock and no wake. Its boot pass reads both
// processes live, announces nothing and publishes C1, whose publish the test holds while it stamps
// the C1 row a live window behind the database's clock: lapsed, after the pass's read. Once the
// publish is released and the pass has armed the loop's timer, the test moves the fake to it, and
// that pass announces C2.
func TestAProcessThatLapsesAfterAPassReadTheFleetIsFoundAtTheNextLapse(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	lapsing := registerStopped(t, database, c1)
	register(t, database, c2)
	stampHeartbeat(t, database, lapsing.ID, time.Hour)
	if _, err := database.Pool.Exec(testwait.Context(t), `insert into server_build_announcements (commit, tuple_kinds) values ($1, $2)`,
		c1, buildKinds[c1]); err != nil {
		t.Fatalf("insert an announcement as another process does: %v", err)
	}
	entered := make(chan struct{})
	publisher := &recordingPublisher{held: make(chan struct{}), entered: entered}
	announcer := New(serving(database.Pool, publisher, c2))
	fake := fakeLoopClock()
	announcer.clock = fake
	run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, make(chan struct{})) })
	run.next(t, "the announcer's wait before its boot pass")
	run.release(t)
	testwait.Receive(t, "the boot pass's publish of C1", entered)
	stampHeartbeat(t, database, lapsing.ID, -processes.LiveWindow)
	publisher.release()
	due := run.next(t, "the announcer's wait after its boot pass")
	requireLapseWait(t, "a boot pass that read a C1 and a C2 process live", due, fake.Now(), 1)
	requireEnvelopes(t, database, publisher, c1)

	run.release(t)
	fake.Set(due.at)
	run.next(t, "the announcer's wait after the pass at the lapse")
	requireEnvelopes(t, database, publisher, c1, c2)
}

// A process whose heartbeat lapsed and then recovers rejoins the registry with no insert (renew),
// and the rejoin's notification of the registry's members (processes.MembershipChannel) wakes the
// announcer, which announces the build the process serves. A C2 process whose heartbeat ticks on a
// fake clock, its row stamped past the live window, and an announcement of C1; the C2 process's
// announcer runs Run's loop on a fake clock nothing moves and on the registry's members' wake,
// taken once its LISTEN stands and the registration's notification is read, so that no wake but
// the rejoin's runs a pass. Its boot pass reads no live process, publishes C1 and rests; the test
// moves the heartbeat's clock to its next tick, whose renew rejoins the row, and the pass that
// wakes announces C2.
func TestALapsedProcessThatRejoinsWakesTheAnnouncer(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	members := database.Pool.Wake(processes.MembershipChannel)
	testwait.Receive(t, "the registry's members' wake once its LISTEN stands", members)
	start := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	heartbeats := clocktest.New(start)
	rejoining := registerOn(t, database, c2, heartbeats)
	testwait.Receive(t, "the registry's members' wake after the C2 process's registration", members)
	stampHeartbeat(t, database, rejoining.ID, -processes.LiveWindow-time.Second)
	if _, err := database.Pool.Exec(testwait.Context(t), `insert into server_build_announcements (commit, tuple_kinds) values ($1, $2)`,
		c1, buildKinds[c1]); err != nil {
		t.Fatalf("insert an announcement as another process does: %v", err)
	}
	publisher := &recordingPublisher{}
	announcer := New(serving(database.Pool, publisher, c2))
	fake := fakeLoopClock()
	announcer.clock = fake
	run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, members) })
	run.next(t, "the announcer's wait before its boot pass")
	if rest := run.next(t, "the announcer's wait after its boot pass"); rest.ok || rest.passes != 1 {
		t.Fatalf("after a boot pass that read no live process the announcer waits %+v, want a rest after one pass", rest)
	}
	requireEnvelopes(t, database, publisher, c1)

	heartbeats.AwaitArmedAt(t, "the C2 process's heartbeat", start.Add(processes.HeartbeatInterval))
	run.release(t)
	heartbeats.Advance(processes.HeartbeatInterval)
	waitingWhere(t, run, fake, "the announcer's wait after the pass the rejoin woke", func(wait loopWait) bool { return wait.passes >= 2 })
	requireEnvelopes(t, database, publisher, c1, c2)
}

// A pass that finds announceLock held decides nothing, since the holder decides only for the
// commit it serves itself, and a holder whose heartbeat lapsed is no member of the fleet it reads:
// the pass asks for its retry announceRetry on, and the retry, with the lock free, announces. A
// live C1 process, and its announcer on a fake clock and no wake; the test holds the lock in a
// transaction of its own through the boot pass, then ends it and moves the fake to the retry.
func TestAPassThatFindsTheAnnounceLockHeldRetries(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	register(t, database, c1)
	ctx := testwait.Context(t)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lock holder's transaction: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1)`, announceLock); err != nil {
		t.Fatalf("take announceLock: %v", err)
	}
	publisher := &recordingPublisher{}
	announcer := New(serving(database.Pool, publisher, c1))
	fake := fakeLoopClock()
	start := fake.Now()
	announcer.clock = fake
	run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, make(chan struct{})) })
	run.next(t, "the announcer's wait before its boot pass")
	due := run.next(t, "the announcer's wait after its boot pass, the lock held")
	if !due.ok || !due.at.Equal(start.Add(announceRetry)) || due.passes != 1 {
		t.Fatalf("after a boot pass that found the lock held the announcer waits %+v, want its timer armed for %v after one pass",
			due, start.Add(announceRetry))
	}
	requireEnvelopes(t, database, publisher)

	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("give back announceLock: %v", err)
	}
	run.release(t)
	fake.Set(due.at)
	requireLapseWait(t, "the retry with the lock free", run.next(t, "the announcer's wait after its retry"), fake.Now(), 2)
	requireEnvelopes(t, database, publisher, c1)
}

// Each statement the announcer sends that reads the registry, at a whole pass and at a pass at a
// lapse, is served by the index of heartbeat_at, so it reads the live rows and those its range
// names, never every row the processes that died without deregistering left until their prune.
// With 2,000 such rows analyzed beside one live process, the plan of each statement a boot pass and
// the pass at the next lapse sent, with the arguments it was sent with, scans no server_processes
// whole.
func TestTheAnnouncersReadsOfTheRegistryUseTheHeartbeatIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into server_processes (instance, heartbeat_at, owner_lock_protocol)
		select gen_random_uuid(), now() - interval '1 minute' - make_interval(secs => n), $1 from generate_series(1, 2000) n`,
		store.OwnerLockProtocol); err != nil {
		t.Fatalf("insert the rows of processes that died: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze server_processes`); err != nil {
		t.Fatalf("analyze server_processes: %v", err)
	}
	register(t, database, c1)
	statements := &statementLog{}
	announcer := New(serving(storetest.Traced(t, database.Pool, statements, nil), &recordingPublisher{}, c1))
	fake := fakeLoopClock()
	announcer.clock = fake
	run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, make(chan struct{})) })
	run.next(t, "the announcer's wait before its boot pass")
	due := run.next(t, "the announcer's wait after its boot pass")
	run.release(t)
	fake.Set(due.at)
	run.next(t, "the announcer's wait after the pass at the lapse")

	read := 0
	for _, sent := range statements.take() {
		if !strings.Contains(sent.sql, "server_processes") {
			continue
		}
		read++
		rows, err := database.Pool.Query(ctx, "explain "+sent.sql, sent.args...)
		if err != nil {
			t.Fatalf("explain %q: %v", sent.sql, err)
		}
		var plan []string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatalf("read the plan of %q: %v", sent.sql, err)
			}
			plan = append(plan, line)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the plan of %q: %v", sent.sql, err)
		}
		if whole := strings.Join(plan, "\n"); strings.Contains(whole, "Seq Scan on server_processes") {
			t.Errorf("%q reads server_processes whole:\n%s", sent.sql, whole)
		}
	}
	if read < 2 {
		t.Fatalf("the boot pass and the pass at the lapse sent %d statements that read server_processes, want one each at least", read)
	}
}

// An announcement another process inserted, as a process whose bus is down announces, is
// published by this process at the insert's notification (AnnouncedChannel). The announcer runs
// Run's loop on Run's wake on the database's listener hub, on a fake clock nothing moves, with a
// connected publisher and no live process, so it announces nothing of its own. Once it waits after
// its boot pass and the passes the hub's LISTENs give its wakes, a row inserted as another process
// inserts one wakes it, and it publishes the row.
func TestAnAnnouncementAnotherProcessInsertedIsPublishedOnItsNotify(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	publisher := &recordingPublisher{}
	announcer := New(serving(database.Pool, publisher, c1))
	fake := fakeLoopClock()
	announcer.clock = fake
	run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, announcer.wake(ctx)) })
	waitingWhere(t, run, fake, "the wait after the boot pass and the passes the hub's LISTENs owe",
		func(wait loopWait) bool { return wait.passes >= 2 })
	run.release(t)

	if _, err := database.Pool.Exec(testwait.Context(t), `insert into server_build_announcements (commit, tuple_kinds) values ($1, $2)`,
		c1, buildKinds[c1]); err != nil {
		t.Fatalf("insert an announcement as another process does: %v", err)
	}
	waitingWhere(t, run, fake, "the wait after the pass the insert woke", func(loopWait) bool { return len(publisher.envelopes()) > 0 })
	requireEnvelopes(t, database, publisher, c1)
}

// While nothing changes, an announcer whose fleet has a live process sends one statement at each
// lapse of a live process's heartbeat, which reads the registry (server_processes) and no other
// table: no read of the announcements and no announcing transaction. Its loop runs as Run runs it
// (loop) on a wake the test signals as the listener hub does, on a fake clock, and on a pool that
// keeps every statement it sends (statementLog). Its boot pass announces the fleet's one build,
// publishes it, and arms the loop's timer for the next lapse; the test then moves the clock to
// three lapses one after another, and each pass sends one statement, whose plan reads the registry
// alone, and arms the timer for the next lapse. A wake then runs the pass whole, whose statements
// read the announcements: the log sees an announcing transaction where one runs.
//
// Control: a lapse read that also reads the announcements table fails the plan check, whatever
// its text.
func TestAnIdleAnnouncerReadsTheRegistryAloneAtEachLapse(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	register(t, database, c1)
	statements := &statementLog{}
	publisher := &recordingPublisher{}
	announcer := New(serving(storetest.Traced(t, database.Pool, statements, nil), publisher, c1))
	fake := fakeLoopClock()
	announcer.clock = fake
	wake := make(chan struct{}, 1)
	run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, wake) })
	run.next(t, "the announcer's wait before its boot pass")
	due := run.next(t, "the announcer's wait after its boot pass")
	requireLapseWait(t, "a boot pass that announced and published the fleet's build", due, fake.Now(), 1)
	requireEnvelopes(t, database, publisher, c1)
	statements.take()

	for lapse := int64(2); lapse <= 4; lapse++ {
		run.release(t)
		fake.Set(due.at)
		due = run.next(t, "the announcer's wait after the pass at a lapse")
		requireLapseWait(t, "a pass at a lapse with nothing changed", due, fake.Now(), lapse)
		sent := statements.take()
		if len(sent) != 1 {
			t.Fatalf("the pass at lapse %d, with nothing changed, sent %q, want one statement", lapse-1, texts(sent))
		}
		if read := relationsRead(t, database, sent[0]); !slices.Equal(read, []string{"server_processes"}) {
			t.Fatalf("the pass at lapse %d, with nothing changed, sent %q, which reads %q, want the registry alone, [server_processes]",
				lapse-1, sent[0].sql, read)
		}
	}
	requireEnvelopes(t, database, publisher, c1)

	wake <- struct{}{}
	run.next(t, "the announcer's wait for the pass the wake owes")
	run.next(t, "the announcer's wait after the woken pass")
	if sent := texts(statements.take()); !slices.ContainsFunc(sent, func(s string) bool { return strings.Contains(s, "server_build_announcements") }) {
		t.Fatalf("the pass a wake ran sent %q, want it whole, reading the announcements", sent)
	}
	requireEnvelopes(t, database, publisher, c1)
}

// An announcement this process could publish is tried again announceRetry after each pass that
// left it unpublished, and only then: while the publisher is disconnected, and while it is
// connected but its publish fails. The pass whose publish succeeds waits for a wake alone. A
// process with no publisher, where NATS is disabled, retries nothing: another process publishes at
// the insert's notification. The announcement is one another process inserted, and no process is
// live, so no lapse of a heartbeat arms a timer. Each loop runs as Run runs it (loop), on a wake
// nothing signals and on a fake clock the test moves to each due time the loop arms.
func TestAnUnpublishedAnnouncementIsRetriedOnlyWhileNATSIsDown(t *testing.T) {
	t.Parallel()
	announced := func(t *testing.T, database *store.Store) {
		t.Helper()
		if _, err := database.Pool.Exec(testwait.Context(t), `insert into server_build_announcements (commit, tuple_kinds) values ($1, $2)`,
			c1, buildKinds[c1]); err != nil {
			t.Fatalf("insert an announcement as another process does: %v", err)
		}
	}
	t.Run("a publisher disconnected, then failing, then publishing", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		announced(t, database)
		publisher := &recordingPublisher{disconnected: true}
		announcer := New(serving(database.Pool, publisher, c1))
		fake := fakeLoopClock()
		start := fake.Now()
		announcer.clock = fake
		run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, make(chan struct{})) })
		run.next(t, "the announcer's wait before its boot pass")
		due := run.next(t, "the announcer's wait after its boot pass, with the bus down")
		if !due.ok || !due.at.Equal(start.Add(announceRetry)) || due.passes != 1 {
			t.Fatalf("after a boot pass with the bus down the announcer waits %+v, want its timer armed for %v after one pass",
				due, start.Add(announceRetry))
		}
		run.release(t)
		fake.Set(due.at)
		due = run.next(t, "the announcer's wait after its retry with the bus still down")
		if !due.ok || !due.at.Equal(start.Add(2*announceRetry)) || due.passes != 2 {
			t.Fatalf("after a retry with the bus still down the announcer waits %+v, want its timer armed for %v after two passes",
				due, start.Add(2*announceRetry))
		}

		publisher.connect(true)
		publisher.fail(errors.New("stream unavailable"))
		run.release(t)
		fake.Set(due.at)
		due = run.next(t, "the announcer's wait after a retry whose publish failed")
		if !due.ok || !due.at.Equal(start.Add(3*announceRetry)) || due.passes != 3 {
			t.Fatalf("after a retry whose publish failed the announcer waits %+v, want its timer armed for %v after three passes",
				due, start.Add(3*announceRetry))
		}

		publisher.fail(nil)
		run.release(t)
		fake.Set(due.at)
		if rest := run.next(t, "the announcer's wait after the retry that published"); rest.ok || rest.passes != 4 {
			t.Fatalf("after the retry that published the announcer waits %+v, want a rest after four passes", rest)
		}
		requireEnvelopes(t, database, publisher, c1)
	})
	t.Run("no publisher", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		announced(t, database)
		announcer := New(serving(database.Pool, nil, c1))
		announcer.clock = fakeLoopClock()
		run := runLoop(t, func(ctx context.Context) duty.WokenLoop { return announcer.loop(ctx, make(chan struct{})) })
		run.next(t, "the announcer's wait before its boot pass")
		if rest := run.next(t, "the announcer's wait after its boot pass, with no publisher"); rest.ok || rest.passes != 1 {
			t.Fatalf("after a boot pass with no publisher the announcer waits %+v, want a rest after one pass", rest)
		}
		if rows := announcements(t, database); len(rows) != 1 || rows[0].published {
			t.Fatalf("announcements after a pass with no publisher = %+v, want one unpublished", rows)
		}
	})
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
