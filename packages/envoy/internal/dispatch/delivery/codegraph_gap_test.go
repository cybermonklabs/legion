package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	gapSourceID      int64 = 4201
	gapOtherSourceID int64 = 4202
	gapNoSourceID    int64 = 4203
)

// codegraphGapRig enrolls two CodeGraph sources, acme/widgets and acme/gadgets, each with a chain of
// one preparing engine, and hands gaps to the CodeGraph scheduler's own write
// (codegraphsched.Admin.Gap) through the same database, as cmd/dispatch wires the hook.
type codegraphGapRig struct {
	t     *testing.T
	ctx   context.Context
	pool  *store.Pool
	admin *codegraphsched.Admin
	calls atomic.Int64
	fail  atomic.Bool
}

func newCodegraphGapRig(t *testing.T, ctx context.Context, pool *store.Pool) *codegraphGapRig {
	t.Helper()
	r := &codegraphGapRig{t: t, ctx: ctx, pool: pool, admin: codegraphsched.NewAdmin(pool, nil)}
	if err := r.admin.AddEngine(ctx, codegraphsched.Engine{Hash: strings.Repeat("a", 64), ArchiveSHA256: strings.Repeat("1", 64),
		Release: "v1.0.0-fork.1", JSON: []byte(`{"version":"1.0.0"}`), Test: true}); err != nil {
		t.Fatalf("add a CodeGraph engine: %v", err)
	}
	for repo, id := range map[string]int64{"acme/widgets": gapSourceID, "acme/gadgets": gapOtherSourceID} {
		if err := r.admin.AddSource(ctx, codegraphsched.Source{Repo: repo, RepositoryID: id, DefaultBranch: "main", Test: true}); err != nil {
			t.Fatalf("add the CodeGraph source %s: %v", repo, err)
		}
	}
	if due := r.due(); len(due) != 2 {
		t.Fatalf("the rig holds chains of %d sources, want 2: an empty population proves nothing", len(due))
	}
	return r
}

// hook is the gap hook cmd/dispatch wires (codegraphGap); while fail is set it fails as a write
// the database refused.
func (r *codegraphGapRig) hook() func(context.Context, CodegraphGap) (int64, error) {
	return func(ctx context.Context, gap CodegraphGap) (int64, error) {
		r.calls.Add(1)
		if r.fail.Load() {
			return 0, errors.New("the gap's transaction failed")
		}
		return r.admin.Gap(ctx, gap.RepositoryID)
	}
}

// due reads the due version of each source's chain, by repository ID.
func (r *codegraphGapRig) due() map[int64]int64 {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select repository_id, due_version from codegraph_chains where test`)
	if err != nil {
		r.t.Fatalf("read the chains: %v", err)
	}
	defer rows.Close()
	due := map[int64]int64{}
	for rows.Next() {
		var id, version int64
		if err := rows.Scan(&id, &version); err != nil {
			r.t.Fatal(err)
		}
		due[id] = version
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return due
}

// awaitMarked waits until each chain is marked due want[id] times more than in base, and fails
// where any other count holds once the wait ends.
func (r *codegraphGapRig) awaitMarked(base map[int64]int64, want map[int64]int64, what string) {
	r.t.Helper()
	var got map[int64]int64
	marked := func() bool {
		got = r.due()
		for id, version := range base {
			if got[id]-version != want[id] {
				return false
			}
		}
		return true
	}
	deadline := time.Now().Add(20 * time.Second)
	for !marked() {
		if time.Now().After(deadline) {
			r.t.Fatalf("%s: the chains' due versions went from %v to %v, want %v more", what, base, got, want)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// blockingPushes is an importer whose hand-off waits until release is closed, so each push the
// intake takes stays unacknowledged.
type blockingPushes struct {
	release chan struct{}
	mu      sync.Mutex
	handed  int
}

func (b *blockingPushes) Pushed(ctx context.Context, _, _ string) error {
	select {
	case <-b.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.handed++
	return nil
}

func (b *blockingPushes) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.handed
}

// A push that is the last message of a quiet repository, lost from the stream while no intake runs,
// has no later delivery that could reveal it; the take-over that finds the durable's saved start
// before the stream's first message records the gap. The repository of a durable-level loss is
// unknown, so each enabled CodeGraph source's chain is marked due, with no merge window configured.
// Control: a restart with nothing lost marks nothing.
//
// Fails where the take-over records a gap only for the merge window (recordCreatedPast returns
// when no repository is in the window): no chain is marked.
func TestAPushLostWhileNoIntakeRunsMarksEachCodegraphSourceDue(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	rig := newCodegraphGapRig(t, ctx, pool)
	logs := captureIntakeLogs(t)
	github := newFakeGitHub(t).newTestClient()
	start := func() func() {
		in := newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
		in.codegraphGap = rig.hook()
		return runIntake(t, in)
	}
	observer := intakeTestClient(t)
	stop := start()
	awaitBoundDurable(t, observer)
	if err := observer.Publish(pushEnvelopeWithRepositoryID(t, "acme", "widgets", "refs/heads/main", gapSourceID)); err != nil {
		t.Fatal(err)
	}
	awaitAcknowledged(t, observer)
	stop()
	base := rig.due()
	stop = start()
	awaitBoundDurable(t, observer)
	awaitAcknowledged(t, observer)
	stop()
	if got := rig.due(); got[gapSourceID] != base[gapSourceID] || got[gapOtherSourceID] != base[gapOtherSourceID] {
		t.Fatalf("control: a restart with nothing lost moved the due versions %v -> %v", base, got)
	}

	if err := observer.Publish(pushEnvelopeWithRepositoryID(t, "acme", "widgets", "refs/heads/main", gapSourceID)); err != nil {
		t.Fatal(err)
	}
	if err := observer.JS().PurgeStream(testnatsstream.NotificationsStream); err != nil {
		t.Fatalf("lose the final push while no intake runs: %v", err)
	}
	stop = start()
	defer stop()
	awaitBoundDurable(t, observer)
	rig.awaitMarked(base, map[int64]int64{gapSourceID: 1, gapOtherSourceID: 1}, "the take-over after the loss")
	testwait.Eventually(t, "the gap's ERROR line", func() bool { return loggedGap(logs(), 0) })
}

// loggedGap reports whether an ERROR line of a CodeGraph gap names repositoryID.
func loggedGap(records []map[string]any, repositoryID int64) bool {
	for _, record := range records {
		if record["msg"] == codegraphGapLine && record["level"] == "ERROR" && record["repository_id"] == float64(repositoryID) {
			return true
		}
	}
	return false
}

// holdFourPushes starts an intake whose importer holds every push it takes, publishes nine pushes
// of acme/widgets, the fifth to seventh of branch two and the rest of branch one, and waits until the
// durable holds four deliveries outstanding and delivers nothing more. It returns the importer and
// the intake's stop.
func holdFourPushes(t *testing.T, ctx context.Context, pool *store.Pool, observer *envoybustest.Client,
	hook func(context.Context, CodegraphGap) (int64, error)) (*blockingPushes, func()) {
	t.Helper()
	github := newFakeGitHub(t).newTestClient()
	in := newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	stop := runIntake(t, in)
	awaitBoundDurable(t, observer)
	stop()
	for i := 1; i <= 9; i++ {
		branch := "one"
		if i >= 5 && i <= 7 {
			branch = "two"
		}
		if err := observer.Publish(pushEnvelopeWithRepositoryID(t, "acme", "widgets", "refs/heads/"+branch, gapNoSourceID)); err != nil {
			t.Fatal(err)
		}
	}
	pushes := &blockingPushes{release: make(chan struct{})}
	in = newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	in.pushes = pushes
	in.codegraphGap = hook
	stop = runIntake(t, in)
	testwait.Eventually(t, "the durable to hold four deliveries outstanding", func() bool {
		info, err := observer.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.NumAckPending == 4
	})
	return pushes, stop
}

func purgeBranchTwo(t *testing.T, observer *envoybustest.Client) {
	t.Helper()
	if err := observer.JS().PurgeStream(testnatsstream.NotificationsStream, &natsgo.StreamPurgeRequest{Subject: contracts.GithubTopicPrefix + "acme.widgets.push.branch.two"}); err != nil {
		t.Fatalf("purge the undelivered pushes of branch two: %v", err)
	}
}

// A purge that takes messages the durable has not delivered is a loss the next delivery reveals
// (checkMissed). With no merge window configured, the loss still records a CodeGraph gap, and its
// repository is unknown, so each enabled source's chain is marked due. Control: no chain is marked
// before the purge, with the same deliveries outstanding.
//
// Fails where the loss records a gap only for the merge window (recordMissedGap returns when no
// repository is in the window): no chain is marked.
func TestALossTheNextDeliveryRevealsMarksEachCodegraphSourceDueWithNoMergeWindow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	rig := newCodegraphGapRig(t, ctx, pool)
	observer := intakeTestClient(t)
	pushes, stop := holdFourPushes(t, ctx, pool, observer, rig.hook())
	defer stop()
	base := rig.due()
	if calls := rig.calls.Load(); calls != 0 {
		t.Fatalf("control: %d gaps handed before the purge, want none", calls)
	}
	purgeBranchTwo(t, observer)
	close(pushes.release)
	awaitAcknowledged(t, observer)
	rig.awaitMarked(base, map[int64]int64{gapSourceID: 1, gapOtherSourceID: 1}, "the delivery after the purge")
	if got := pushes.count(); got != 6 {
		t.Errorf("the importer took %d pushes, want the six the purge left", got)
	}
}

// A gap whose write fails is not lost: the delivery that revealed the loss is not handled or
// acknowledged while the write fails, and the write is tried again until it lands; then that
// delivery and the rest are handled.
//
// Fails where the gap is written once in the background and its failure only logged: the chains
// are never marked, and the revealing delivery is acknowledged at once.
func TestAGapWhoseWriteFailsHoldsItsDeliveryUntilTheGapLands(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	rig := newCodegraphGapRig(t, ctx, pool)
	rig.fail.Store(true)
	observer := intakeTestClient(t)
	pushes, stop := holdFourPushes(t, ctx, pool, observer, rig.hook())
	defer stop()
	base := rig.due()
	revealing := streamLastSeq(t, observer) - 1
	purgeBranchTwo(t, observer)
	close(pushes.release)
	testwait.Eventually(t, "the gap's write to fail twice", func() bool { return rig.calls.Load() >= 2 })
	info, err := observer.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		t.Fatal(err)
	}
	if info.AckFloor.Stream >= revealing || pushes.count() != 4 {
		t.Fatalf("while the gap's write fails the durable's floor is %d and the importer took %d pushes, want the revealing delivery %d unacknowledged and only the four pushes before it taken",
			info.AckFloor.Stream, pushes.count(), revealing)
	}
	if got := rig.due(); got[gapSourceID] != base[gapSourceID] {
		t.Fatalf("control: a failed write marked the chains %v -> %v", base, got)
	}
	rig.fail.Store(false)
	rig.awaitMarked(base, map[int64]int64{gapSourceID: 1, gapOtherSourceID: 1}, "the gap once its write can land")
	awaitAcknowledged(t, observer)
	if got := pushes.count(); got != 6 {
		t.Errorf("the importer took %d pushes, want the six the purge left", got)
	}
}

// dataExceptionPushes is an importer that refuses every push with a value PostgreSQL cannot
// store, which the intake gives up (fateOf).
type dataExceptionPushes struct{}

func (dataExceptionPushes) Pushed(context.Context, string, string) error {
	return fmt.Errorf("import: %w", &pgconn.PgError{Code: "22021", Message: "invalid byte sequence"})
}

// A push of a CodeGraph source that the intake gives up records a gap of that source: its chain is
// marked due and the other source's is not. A given-up push of a repository that is no source
// marks nothing, and one whose envelope GitHub did not send names no repository CodeGraph trusts.
//
// Fails where a given-up push records no gap: no chain is marked.
func TestAGivenUpPushMarksItsCodegraphSourceDue(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	rig := newCodegraphGapRig(t, ctx, pool)
	logs := captureIntakeLogs(t)
	observer := intakeTestClient(t)
	in := newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	in.pushes = dataExceptionPushes{}
	in.codegraphGap = rig.hook()
	stop := runIntake(t, in)
	defer stop()
	awaitBoundDurable(t, observer)
	base := rig.due()
	calls := rig.calls.Load()

	agent := pushEnvelopeWithRepositoryID(t, "acme", "widgets", "refs/heads/main", gapSourceID)
	agent.Source = "agent"
	for _, envelope := range []contracts.Envelope{agent, pushEnvelopeWithRepositoryID(t, "acme", "other", "refs/heads/main", gapNoSourceID)} {
		if err := observer.Publish(envelope); err != nil {
			t.Fatal(err)
		}
	}
	awaitAcknowledged(t, observer)
	if got := rig.due(); got[gapSourceID] != base[gapSourceID] || got[gapOtherSourceID] != base[gapOtherSourceID] {
		t.Fatalf("control: a given-up push of another envelope source or of no CodeGraph source moved the due versions %v -> %v", base, got)
	}
	if err := observer.Publish(pushEnvelopeWithRepositoryID(t, "acme", "widgets", "refs/heads/main", gapSourceID)); err != nil {
		t.Fatal(err)
	}
	awaitAcknowledged(t, observer)
	rig.awaitMarked(base, map[int64]int64{gapSourceID: 1, gapOtherSourceID: 0}, "the given-up push of the source")
	if got := rig.calls.Load() - calls; got != 2 {
		t.Errorf("%d gaps handed, want two: the push of no source and the source's", got)
	}
	if !loggedGap(logs(), gapSourceID) {
		t.Errorf("no ERROR line %q names repository %d", codegraphGapLine, gapSourceID)
	}
}

// A push the intake kept records a gap of its source when the reconcile gives it up: when it
// expires unapplied, and when its replay fails for good. A gap whose write fails leaves the kept
// push owed, so the next pass records it.
//
// Fails where an expired or given-up kept push records no gap: no chain is marked.
func TestAKeptPushThatExpiresOrIsGivenUpMarksItsCodegraphSourceDue(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	rig := newCodegraphGapRig(t, ctx, pool)
	intake := newIntake(tuningFor(t), nil, pool, nil, newFakeGitHub(t).newTestClient(), events.NewBroker(), nil, NewAttributor())
	keep := func(envelope contracts.Envelope) {
		t.Helper()
		if saved, err := intake.keepPart(ctx, envelope.Topic, &envelope, partFailure{partPush, errors.New("the importer was away")}); err != nil || !saved {
			t.Fatalf("keep the push %s: saved %t, %v", envelope.SourceEventID, saved, err)
		}
	}
	reconcile := NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).
		ImportPushes(dataExceptionPushes{}).MarkCodegraphGaps(rig.hook())

	keep(pushEnvelopeWithRepositoryID(t, "acme", "widgets", "refs/heads/main", gapSourceID))
	base := rig.due()
	if _, err := reconcile.replayOwedDeliveries(ctx, nil, []string{"push"}, time.Now().Add(time.Minute), false, nil); err != nil {
		t.Fatalf("replay the kept push: %v", err)
	}
	rig.awaitMarked(base, map[int64]int64{gapSourceID: 1, gapOtherSourceID: 0}, "the kept push given up at its replay")
	if owed := owedCount(t, ctx, pool); owed != 0 {
		t.Fatalf("%d pushes owed after the replay gave the push up, want none", owed)
	}

	keep(pushEnvelopeWithRepositoryID(t, "acme", "gadgets", "refs/heads/main", gapOtherSourceID))
	if _, err := pool.Exec(ctx, `update delivery_owed_envelopes set owed_since = now() - interval '60 days'`); err != nil {
		t.Fatal(err)
	}
	base = rig.due()
	rig.fail.Store(true)
	if err := reconcile.expireOwedDeliveries(ctx, time.Now().Add(-BackfillWindow)); err == nil {
		t.Fatal("the expiry whose gap failed returned no error")
	}
	if owed := owedCount(t, ctx, pool); owed != 1 {
		t.Fatalf("%d pushes owed after the expiry whose gap failed, want the push still owed", owed)
	}
	rig.fail.Store(false)
	if err := reconcile.expireOwedDeliveries(ctx, time.Now().Add(-BackfillWindow)); err != nil {
		t.Fatalf("expire the kept push: %v", err)
	}
	rig.awaitMarked(base, map[int64]int64{gapSourceID: 0, gapOtherSourceID: 1}, "the kept push that expired")
	if owed := owedCount(t, ctx, pool); owed != 0 {
		t.Fatalf("%d pushes owed after the expiry, want none", owed)
	}
}
