package legionagents_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldReplies makes each get and write the store makes through the jetstream handle it wraps and
// holds the call's answer back, as a server or a link that answers late does: for held on clk, the
// store's clock, when held is above 0, and until the call's context ends when it is 0. A call whose
// context ends while its answer is held answers that context's error, as nats.go's does. A
// listing's watch is not held.
type heldReplies struct {
	jetstream.KeyValue
	clk  *clocktest.Fake
	held time.Duration
}

// hold holds one call's answer back, and answers ctx's error when ctx ends first.
func (h heldReplies) hold(ctx context.Context) error {
	if h.held == 0 {
		<-ctx.Done()
		return ctx.Err()
	}
	return h.clk.Sleep(ctx, h.held)
}

func (h heldReplies) Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	entry, err := h.KeyValue.Get(ctx, key)
	if held := h.hold(ctx); held != nil {
		return nil, held
	}
	return entry, err
}

func (h heldReplies) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	revision, err := h.KeyValue.Update(ctx, key, value, last)
	if held := h.hold(ctx); held != nil {
		return 0, held
	}
	return revision, err
}

func (h heldReplies) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	revision, err := h.KeyValue.Put(ctx, key, value)
	if held := h.hold(ctx); held != nil {
		return 0, held
	}
	return revision, err
}

// A call of the store whose reply is held stays open while the store's clock stands still, and
// fails with the store's own timeout once that clock has moved ReadTimeout past the call's start:
// each call's bound is the store's, armed on its clock (legionagents.WithClock), and no wait timed
// on the machine's clock ends it first. The held call is a write's first, its read of the session
// key, and the write it ends writes nothing.
func TestAHeldCallEndsAtTheReadTimeoutOnTheStoresClock(t *testing.T) {
	r := openRegistry(t)
	r.store.WrapBucket(func(kv jetstream.KeyValue) jetstream.KeyValue { return heldReplies{KeyValue: kv, clk: r.clock} })
	start := r.clock.Now()
	ended := make(chan error, 1)
	go func() {
		_, err := r.store.Put(testwait.Context(t), agent("acme", "ACME-448", "tester", "ses-held", "2026-10-26T03:15:00Z"))
		ended <- err
	}()
	r.clock.AwaitArmedAt(t, "the ReadTimeout of the write's read of its session key", start.Add(legionagents.ReadTimeout))
	for _, short := range []time.Duration{legionagents.ReadTimeout, time.Millisecond} {
		r.clock.Set(start.Add(legionagents.ReadTimeout - short))
		select {
		case err := <-ended:
			t.Fatalf("the held call ended with the store's clock %s short of its ReadTimeout: %v", short, err)
		default:
		}
	}
	r.clock.Set(start.Add(legionagents.ReadTimeout))
	err := testwait.Receive(t, "the held call to end at its ReadTimeout", ended)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "read legion agent ses-held") {
		t.Fatalf("the held call = %v, want the read of ses-held ended by its ReadTimeout (%v)", err, context.DeadlineExceeded)
	}
	if held := r.contents(t); len(held) != 0 {
		t.Fatalf("the write whose read ended wrote %v", held)
	}
}

// heldReply is how long the batch row below holds each call's reply on the store's clock: under
// ReadTimeout, so no one call meets its bound.
const heldReply = 1500 * time.Millisecond

// A batch whose every call's reply is held 1.5 s of the store's clock, each call under ReadTimeout
// and the batch 48 s in all, is written whole: each call the store makes is bounded on its
// own, and the batch is not. A batch of 8 new sessions makes 32 calls, each held in turn: a read of
// each session key before the first write, then each entry's claim and its two index keys.
func TestABatchWhoseCallsEachStayUnderTheReadTimeoutIsWrittenWhole(t *testing.T) {
	r := openRegistry(t)
	r.store.WrapBucket(func(kv jetstream.KeyValue) jetstream.KeyValue {
		return heldReplies{KeyValue: kv, clk: r.clock, held: heldReply}
	})
	entries := make([]legionagents.Entry, 8)
	for i := range entries {
		entries[i] = agent("acme", "ACME-448", "tester", "ses-batch-"+strconv.Itoa(i), fmt.Sprintf("2026-10-26T03:%02d:00Z", i))
	}
	calls := len(entries) * 4
	start := r.clock.Now()
	type answer struct {
		stored []legionagents.Entry
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		stored, err := r.store.PutAll(testwait.Context(t), entries)
		answered <- answer{stored: stored, err: err}
	}()
	for call := 1; call <= calls; call++ {
		due := start.Add(time.Duration(call) * heldReply)
		r.clock.AwaitArmedAt(t, fmt.Sprintf("the held reply of call %d of the batch's %d", call, calls), due)
		r.clock.Set(due)
	}
	got := testwait.Receive(t, "the batch's answer", answered)
	if got.err != nil || len(got.stored) != len(entries) {
		t.Fatalf("the batch = %d stored, %v; want all %d", len(got.stored), got.err, len(entries))
	}
	if held := r.contents(t); len(held) != 3*len(entries) {
		t.Fatalf("the bucket holds %d keys after the batch, want each entry's three: %v", len(held), held)
	}
	want := []string{
		"ses-batch-7", "ses-batch-6", "ses-batch-5", "ses-batch-4", "ses-batch-3", "ses-batch-2", "ses-batch-1", "ses-batch-0",
	}
	byIssue, err := r.store.ByIssue(ctx(t), "ACME-448")
	if err != nil {
		t.Fatalf("by issue ACME-448: %v", err)
	}
	byRole, err := r.store.ByRoleToken(ctx(t), legionclaim.RoleToken("acme", "ACME-448", "tester"))
	if err != nil {
		t.Fatalf("by role token of ACME-448 tester: %v", err)
	}
	if got := sessionIDs(byIssue); !slices.Equal(got, want) {
		t.Fatalf("ACME-448 lists %v, want %v", got, want)
	}
	if got := sessionIDs(byRole); !slices.Equal(got, want) {
		t.Fatalf("the role token of ACME-448 tester lists %v, want %v", got, want)
	}
}

// observedRegistryCalls is the store's jetstream handle, counting the reads and the claims it is
// handed. Each read reports once the store has handed it to this handle, before the handle calls
// nats.go (began), and once it has returned (ended), so a row knows the read was handed to the
// jetstream handle and joins a read its caller abandoned. began carries the id of the goroutine
// that makes the read (goroutinetest.ID), read on that goroutine as the read begins: bus.Bounded's
// under bus.KeyValue.GetWithin, and the caller's own under a raw call. began does not say that the
// read waits for nats.go's connection lock, which a row that needs it waits for after began,
// reading that goroutine (testnats.AwaitCallParkedOnLock). Each claim waits for gate when gate is
// set, and hands the row the claim's own answer (answer).
type observedRegistryCalls struct {
	jetstream.KeyValue
	reads  atomic.Int64
	claims atomic.Int64
	began  chan uint64
	ended  chan struct{}
	gate   chan struct{}
	answer chan error
}

func (o *observedRegistryCalls) Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	o.reads.Add(1)
	o.began <- goroutinetest.ID()
	defer func() { o.ended <- struct{}{} }()
	return o.KeyValue.Get(ctx, key)
}

func (o *observedRegistryCalls) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	o.claims.Add(1)
	if o.gate != nil {
		select {
		case <-o.gate:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	stored, err := o.KeyValue.Update(ctx, key, value, revision)
	o.answer <- err
	return stored, err
}

// observeRegistry wraps r's bucket handle in an observedRegistryCalls whose claims wait for gate.
func observeRegistry(r *registry, gate chan struct{}) *observedRegistryCalls {
	observed := &observedRegistryCalls{began: make(chan uint64, 8), ended: make(chan struct{}, 8), gate: gate, answer: make(chan error, 8)}
	r.store.WrapBucket(func(kv jetstream.KeyValue) jetstream.KeyValue {
		observed.KeyValue = kv
		return observed
	})
	return observed
}

// A read of the registry answers at its call's bound on the store's clock while nats.go holds its
// connection lock through a reconnect's handshake: the store's get waits for nats.go only within
// that bound (bus.KeyValue.GetWithin), however long the handshake holds the lock.
//
// The registry is on a bus client through a handshake hold. The row holds the reconnect's handshake
// until it ends it (HoldReconnectUntilEnded), then reads a session through the store (Get). Once the
// get has been handed to the jetstream handle (began), the row waits until the get waits for
// nats.go's connection lock, which the held handshake holds (testnats.AwaitCallParkedOnLock): a get
// whose context ended before nats.go's request read it would answer that end without waiting for
// the lock. It then requires no answer, moves the store's clock to the call's bound
// (legionagents.ReadTimeout), and requires context.DeadlineExceeded naming the read, within the
// handshake attempt held when the get began (HandshakeHold.AnswersWithinAttempt). It then releases
// the hold and joins the abandoned get.
//
// The negative control makes the get on the caller's goroutine: then no answer comes while the
// attempt is held, and the wait for it fails the row naming it.
func TestRegistryReturnsAtItsReadBoundDuringAHeldHandshake(t *testing.T) {
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	r := openRegistryAt(t, hold.URL())
	// Registered after the client's close, so they run before it: nats.go's Close waits for the
	// lock a held handshake holds.
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	observed := observeRegistry(r, nil)
	conn := r.client.Connection()
	hold.HoldReconnectUntilEnded(t, conn)
	answered := make(chan error, 1)
	go func() {
		_, err := r.store.Get(testwait.Context(t), "ses-held")
		answered <- err
	}()
	getter := testwait.Receive(t, "the registry's get to be handed to the jetstream handle during the held handshake", observed.began)
	testnats.AwaitCallParkedOnLock(t, getter)
	select {
	case err := <-answered:
		t.Fatalf("the registry's get answered before its bound: %v", err)
	default:
	}
	r.clock.Advance(legionagents.ReadTimeout)
	answers := hold.AnswersWithinAttempt(t, conn, "the registry's get at its bound", func() error { return <-answered })
	if !errors.Is(answers[0], context.DeadlineExceeded) || !strings.Contains(answers[0].Error(), "read legion agent ses-held") {
		t.Fatalf("the registry's get at its bound during the held handshake = %v, want the read of ses-held ended by its bound (%v)", answers[0], context.DeadlineExceeded)
	}
	hold.Release()
	testwait.Receive(t, "the abandoned get to return once the hold was released", observed.ended)
}

// A write whose claim the stream refuses over a delete marker, and whose create cannot read that
// marker, fails with the read's failure and claims no more: it is no conflict, so the write does
// not read the session again and claim it again as it would after another writer's claim
// (claimAttempts). A store that answered the failed read as a conflict would read and claim three
// times and fail naming a key that moved under three claims, which no writer moved.
//
// The session key holds a real delete marker. The write's read of the key answers absent; the row
// then withholds the direct get of the key at the proxy, lets the claim go, requires the stream's
// own refusal of the claim's write at revision 0 (API 10071), waits until the create's read of the
// marker is withheld, and moves the store's clock to the claim's bound. The write must answer
// context.DeadlineExceeded, no conflict, after one read and one claim.
//
// The negative control answers a failed marker read with the claim's conflict: then the write
// reads the session again, and the row fails at that read.
func TestRegistryDoesNotRetryATimedOutCreateProbe(t *testing.T) {
	proxy := testnats.StartProxy(t, testnats.URL(t))
	r := openRegistryAt(t, proxy.URL())
	const sessionKey = "session.ses-probe"
	if _, err := r.raw.Put(sessionKey, []byte(`{}`)); err != nil {
		t.Fatalf("put %s: %v", sessionKey, err)
	}
	if err := r.raw.Delete(sessionKey); err != nil {
		t.Fatalf("delete %s: %v", sessionKey, err)
	}
	gate := make(chan struct{})
	observed := observeRegistry(r, gate)
	answered := make(chan error, 1)
	go func() {
		_, err := r.store.Put(testwait.Context(t), agent("acme", "ACME-448", "tester", "ses-probe", "2026-10-26T03:15:00Z"))
		answered <- err
	}()
	testwait.Receive(t, "the write's read of its session key to begin", observed.began)
	testwait.Receive(t, "the write's read of its session key to answer", observed.ended)
	// The create's marker read is the direct get the write's read was: withheld only from here.
	probe := proxy.Withhold("$JS.API.DIRECT.GET.KV_"+bus.LegionAgentBucket+".$KV."+bus.LegionAgentBucket+"."+sessionKey, "")
	defer probe.Release()
	close(gate)
	first := testwait.Receive(t, "the stream's answer to the claim's write", observed.answer)
	var refused *jetstream.APIError
	if !errors.As(first, &refused) || refused.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequence {
		t.Fatalf("the claim's write over the delete marker = %v, want the stream's wrong-last-sequence refusal", first)
	}
	testwait.Receive(t, "the create's read of the delete marker to be withheld", probe.Held())
	r.clock.Advance(legionagents.ReadTimeout)
	err := testwait.Until(t, "the write to answer its create's failed read without reading its session again", func() (error, bool) {
		select {
		case <-observed.began:
			t.Fatal("the write read its session again after its create's read failed: it took that failure for another writer's claim")
		default:
		}
		select {
		case err := <-answered:
			return err, true
		default:
			return nil, false
		}
	})
	if !errors.Is(err, context.DeadlineExceeded) || bus.IsCASConflict(err) {
		t.Fatalf("the write whose create could not read the marker = %v, want its read's %v and no conflict", err, context.DeadlineExceeded)
	}
	if reads, claims := observed.reads.Load(), observed.claims.Load(); reads != 1 || claims != 1 {
		t.Fatalf("the write made %d reads and %d claims, want 1 and 1", reads, claims)
	}
}

// A listing of a bucket that stops delivering ends at its scan's idle bound, on the scan's own
// clock (legionagents.WithScanClock), while its caller's context is still live: the scan's bound
// and the caller's are independent, and TestAStalledListingFailsWithinTheReadTimeout ends the same
// listings at the caller's alone.
//
// Each row is a read that lists (Get, which lists its role token's keys, ByIssue and ByRoleToken)
// on a registry of its own whose watch delivers nothing (stalledWatchKV). The caller's bound is on
// the store's clock, which the row never moves, under no other deadline, so the caller's context
// stays live however long the row waits. Once the watch has started and the scan has armed its idle
// bound, the row requires no answer, moves the scan clock by ReadTimeout and requires
// kvwatch.ErrScanTimedOut, not context.DeadlineExceeded, with the caller's context live.
//
// The negative control gives the scan an idle bound it never reaches: then the listing does not end
// when the scan clock moves, and the wait for its answer fails the row; the caller's context, which
// does not end at the shared give-up, cannot answer the read in its place.
func TestAStalledListingEndsOnItsScanClock(t *testing.T) {
	for name, read := range map[string]func(*legionagents.Store, context.Context) error{
		"Get": func(s *legionagents.Store, c context.Context) error { _, err := s.Get(c, "ses-scan"); return err },
		"ByIssue": func(s *legionagents.Store, c context.Context) error {
			_, err := s.ByIssue(c, "ACME-448")
			return err
		},
		"ByRoleToken": func(s *legionagents.Store, c context.Context) error {
			_, err := s.ByRoleToken(c, legionclaim.RoleToken("acme", "ACME-448", "tester"))
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := openRegistry(t)
			if _, err := r.store.Put(testwait.Context(t), agent("acme", "ACME-448", "tester", "ses-scan", "2026-10-26T03:15:00Z")); err != nil {
				t.Fatalf("put: %v", err)
			}
			watching := make(chan struct{}, 1)
			r.store.WrapBucket(func(kv jetstream.KeyValue) jetstream.KeyValue {
				return stalledWatchKV{KeyValue: kv, watching: watching}
			})
			c, cancel := clock.WithShownTimeout(r.clock, context.Background(), legionagents.ReadTimeout)
			defer cancel()
			answered := make(chan error, 1)
			go func() { answered <- read(r.store, c) }()
			testwait.Receive(t, name+" to start its watch of the stalled bucket", watching)
			r.scanClock.AwaitArmed(t, "the idle bound of "+name+"'s scan", 1)
			select {
			case err := <-answered:
				t.Fatalf("%s on a stalled watch answered before its scan's idle bound: %v", name, err)
			default:
			}
			r.scanClock.Advance(legionagents.ReadTimeout)
			err := testwait.Receive(t, name+" to answer at its scan's idle bound while its caller's context is live", answered)
			if !errors.Is(err, kvwatch.ErrScanTimedOut) || errors.Is(err, context.DeadlineExceeded) || c.Err() != nil {
				t.Fatalf("%s on a stalled watch = %v with its caller's context ended: %v; want %v at the scan's idle bound and the caller's context live",
					name, err, c.Err(), kvwatch.ErrScanTimedOut)
			}
		})
	}
}
