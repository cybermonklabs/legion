//go:build natslive

package store_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// A follower that has not stored up to W ends its chunk with an end of batch that echoes W and
// holds none of the subjects asked: the read decides nothing, logs a warning and no Error
// (requireReadAgain), and the read again takes the current state.
func TestAnEndOfBatchEchoWithoutWProvesNoState(t *testing.T) {
	w := startWorld(t)
	a, js, proxy := w.acquire(t, 0, config(0, holderA))
	ctx := testnats.Context(t)
	client := &bus.Client{Conn: js.Conn()}
	key := fanouttest.StateSubject("context.0.s.c")
	if _, err := client.PublishIfLastSubjectSequence(ctx, fanouttest.StateStream, bus.SubjectWrite{Subject: key, Data: []byte("current")}, "", 0); err != nil {
		t.Fatal(err)
	}
	_, witness, err := a.WitnessCheckpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A direct-serving follower can echo W even though its local store lacks W.
	lie := testnats.Answer{Header: []byte(fmt.Sprintf("NATS/1.0 204 EOB\r\nNats-Num-Pending: 0\r\nNats-UpTo-Sequence: %d\r\n\r\n", witness))}
	bad := proxy.StaleAnswers("$JS.API.DIRECT.GET."+fanouttest.StateStream, key, 1, lie)
	var logs logtest.Recorder
	if values, err := store.ReadState(ctx, client, slog.New(&logs), witness, "context.0."); !errors.Is(err, store.ErrUndecided) || values != nil {
		t.Fatalf("EOB echo = %+v, %v; want no state", values, err)
	}
	fanouttest.RequireReplaced(t, "a stale follower's EOB echo", bad)
	requireReadAgain(t, &logs)
	values, err := store.ReadState(ctx, client, slog.Default(), witness, "context.0.")
	if err != nil || string(values["context.0.s.c"]) != "current" {
		t.Fatalf("healthy retry = %+v, %v", values, err)
	}
}

func TestAnExpiredNonceMarkerRejectsThenRelistsTheSnapshot(t *testing.T) {
	w := startWorld(t)
	a, js, proxy := w.acquire(t, 0, config(0, holderA))
	ctx := testnats.Context(t)
	bucket, err := w.ops.JetStream(fanouttest.StateStream).KeyValue(ctx, "envoy_fanout")
	if err != nil {
		t.Fatal(err)
	}
	key := store.NonceKey(0, "expired")
	if err := bucket.Purge(ctx, key, jetstream.PurgeTTL(time.Second)); err != nil {
		t.Fatal(err)
	}
	_, witness, err := a.WitnessCheckpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	held := proxy.Withhold("$JS.API.DIRECT.GET."+fanouttest.StateStream, fanouttest.StateSubject(key))
	done := make(chan error, 1)
	go func() {
		_, err := store.ReadState(ctx, &bus.Client{Conn: js.Conn()}, slog.Default(), witness, "nonce.0.")
		done <- err
	}()
	testwait.Receive(t, "a chunk whose listing includes a purge marker", held.Held())
	testwait.Until(t, "the marker to expire before its chunk", func() (uint64, bool) {
		status, err := w.ops.Leader(fanouttest.StateStream).StreamStatus(ctx, fanouttest.StateStream, fanouttest.StateSubject(key))
		return status.Subjects[fanouttest.StateSubject(key)], err == nil && len(status.Subjects) == 0
	})
	held.Release()
	if err := testwait.Receive(t, "the incomplete chunk", done); !errors.Is(err, store.ErrUndecided) {
		t.Fatalf("expired marker = %v", err)
	}
	values, err := store.ReadState(ctx, &bus.Client{Conn: js.Conn()}, slog.Default(), witness, "nonce.0.")
	if err != nil || len(values) != 0 {
		t.Fatalf("healthy relist = %+v, %v", values, err)
	}
}

// The owner key's compare-and-set starts the raw-state branch beside both fence installs, and
// Activate joins it before it activates: the branch's chunk, which the test holds, goes out before
// either fence is installed; both fences install while it waits; Activate then waits on its own
// context at its join, with the owner key still acquiring; and once the chunk crosses, it
// activates on the snapshot the chunk carried.
func TestRawStateReadAndFenceInstallsOverlapAndJoin(t *testing.T) {
	w := startWorld(t)
	_, js, _ := w.acquire(t, 0, config(0, holderA))
	key := "context.0.s.c"
	if _, err := (&bus.Client{Conn: js.Conn()}).PublishIfLastSubjectSequence(testnats.Context(t), fanouttest.StateStream, bus.SubjectWrite{Subject: fanouttest.StateSubject(key), Data: []byte("current")}, "", 0); err != nil {
		t.Fatal(err)
	}
	b, _, proxy := w.contender(t, 1, config(0, holderB))
	// Close cancels the branch, so a path that fails with the chunk still held ends the branch, and
	// with it an activation that waits for it.
	defer b.Close()
	held := proxy.Withhold("$JS.API.DIRECT.GET."+fanouttest.StateStream, `"multi_last"`)
	takeKey(t, b)
	testwait.Receive(t, "raw state chunk after owner CAS", held.Held())
	installBoth(t, b)
	watch := &joinWatch{Context: testnats.Context(t), joined: make(chan struct{})}
	done := make(chan activated, 1)
	go func() {
		owner, err := b.Activate(watch)
		done <- activated{owner, err}
	}()
	testwait.Until(t, "the activation to wait on its own context at its join", func() (string, bool) {
		select {
		case got := <-done:
			t.Fatalf("activation passed unfinished state: it returned (%v) while its raw state chunk is held", got.err)
		default:
		}
		select {
		case <-watch.joined:
			return "waiting on its context", true
		default:
			return "not waiting on its context", false
		}
	})
	w.requireOwner(t, 0, b.Term(), holderB, listenerwire.FanoutPhaseAcquiring, nil)
	held.Release()
	got := testwait.Receive(t, "activation after both branches joined", done)
	if got.err != nil {
		t.Fatal(got.err)
	}
	w.requireOwner(t, 0, b.Term(), holderB, listenerwire.FanoutPhaseActive, got.owner)
	if state, err := got.owner.RecoveredState(); err != nil || string(state[key]) != "current" {
		t.Fatalf("the activated owner's raw state = %q, %v; want %s = current, which only the held chunk carried", state, err, key)
	}
}

// activated is what an Activate returned.
type activated struct {
	owner *store.Owner
	err   error
}

// joinWatch is the context a test hands Activate. joined closes the first time code of the store
// package itself asks the context for its Done channel, which Activate does only to wait at its
// join of the raw-state branch, before it writes anything. nats.go asks for it too, inside the
// owner key's write, which says nothing of the join.
type joinWatch struct {
	context.Context
	once   sync.Once
	joined chan struct{}
}

func (w *joinWatch) Done() <-chan struct{} {
	var pc [1]uintptr
	if runtime.Callers(2, pc[:]) == 1 {
		if caller, _ := runtime.CallersFrames(pc[:]).Next(); strings.HasPrefix(caller.Function, storePackage+".") {
			w.once.Do(func() { close(w.joined) })
		}
	}
	return w.Context.Done()
}

// storePackage is the import path of the package under test, by which joinWatch tells its code
// from nats.go's.
var storePackage = reflect.TypeFor[store.Contender]().PkgPath()

// roundTrip is the delay the contender's link adds to each round trip in
// TestTheRawStateBranchEndsInsideTheFenceBranchAtA45msRoundTrip: the healthy round trip at which the
// takeover's schedule overlaps its state read with its fence installs.
const roundTrip = 45 * time.Millisecond

// At a 45 ms round trip, the raw-state branch that the owner key's compare-and-set starts ends
// inside the fence branch, in the contender's own trace of its socket: the fence branch writes its
// first request before the state branch reads its last answer, and the state branch reads the last
// answer to its witness rewrite, to its listings and to both of its chunks before the fence branch
// reads its last. Both are orders of events in one run that nothing holds back, on a link whose
// every round trip takes the delay; the test logs how long each branch took and asserts no
// duration.
func TestTheRawStateBranchEndsInsideTheFenceBranchAtA45msRoundTrip(t *testing.T) {
	w := startWorld(t)
	_, js, _ := w.acquire(t, 0, config(0, holderA))
	ctx := testnats.Context(t)
	client := &bus.Client{Conn: js.Conn()}
	// A chunk carries the checkpoint and at most 1023 keys, so 1024 keys take two chunks.
	keys := make([]string, 1024)
	for i := range keys {
		keys[i] = fmt.Sprintf("context.0.session.%04d", i)
		if _, err := client.PublishIfLastSubjectSequence(ctx, fanouttest.StateStream, bus.SubjectWrite{Subject: fanouttest.StateSubject(keys[i]), Data: []byte("current")}, "", 0); err != nil {
			t.Fatal(err)
		}
	}
	trace := &fanouttest.SocketTrace{}
	conn, proxy := w.rig.ConnectFanout(t, 1, trace.Dialer())
	b, err := store.NewContender(ctx, conn, config(0, holderB))
	if err != nil {
		t.Fatalf("a contender for partition 0 as %s: %v", holderB, err)
	}
	defer b.Close()
	proxy.SetLatency(roundTrip)
	takeKey(t, b)
	installBoth(t, b)
	fenced := trace.Mark()
	owner, err := b.Activate(ctx)
	if err != nil {
		t.Fatalf("activate: %v", err)
	}
	state, err := owner.RecoveredState()
	if err != nil {
		t.Fatalf("the activated owner's raw state: %v", err)
	}
	if missing := slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return string(state[key]) == "current" }); len(missing) > 0 {
		t.Fatalf("the activated owner's raw state lacks %d of the %d keys, %v among them", len(missing), len(keys), missing[0])
	}

	exchanges := trace.Exchanges()
	ownerSubject := fanouttest.StateSubject(store.OwnerKey(0))
	cas := slices.IndexFunc(exchanges, func(e fanouttest.Exchange) bool { return e.Subject == ownerSubject })
	if cas < 0 || len(exchanges[cas].Replies) == 0 {
		t.Fatalf("the contender's trace holds no answered compare-and-set of the owner key")
	}
	took := exchanges[cas].Replies[0]
	traced := func() string {
		var out strings.Builder
		for _, e := range exchanges[cas:] {
			fmt.Fprintf(&out, "  %v written %s", e.WroteAt.Sub(took.ReadAt).Round(time.Millisecond), e.Subject)
			if last, ok := e.Last(); ok {
				fmt.Fprintf(&out, ", last answer %v %q", last.ReadAt.Sub(took.ReadAt).Round(time.Millisecond), last.Status)
			}
			out.WriteString("\n")
		}
		return out.String()
	}
	// Exchanges after the compare-and-set's own: the raw-state branch's, on envoy_fanout; the fence
	// branch's, written before both installs returned; and the activation's write of the owner key.
	var stateBranch, fenceBranch []fanouttest.Exchange
	for _, e := range exchanges[cas+1:] {
		switch {
		case e.Subject == ownerSubject:
		case stateRequest(e.Subject):
			stateBranch = append(stateBranch, e)
		case e.Wrote < fenced:
			fenceBranch = append(fenceBranch, e)
		}
	}
	end := func(branch string, requests []fanouttest.Exchange) fanouttest.Reply {
		if len(requests) == 0 {
			t.Fatalf("the %s branch sent no request after the owner key's compare-and-set:\n%s", branch, traced())
		}
		last := fanouttest.Reply{Read: -1}
		for _, e := range requests {
			reply, ok := e.Last()
			if !ok {
				t.Fatalf("the %s branch's request on %s drew no answer:\n%s", branch, e.Subject, traced())
			}
			if reply.Read > last.Read {
				last = reply
			}
		}
		return last
	}
	stateEnd, fenceEnd := end("raw-state", stateBranch), end("fence", fenceBranch)
	chunks := 0
	for _, e := range stateBranch {
		if e.Subject == "$JS.API.DIRECT.GET."+fanouttest.StateStream {
			chunks++
			if last, _ := e.Last(); !strings.HasPrefix(last.Status, "NATS/1.0 204") {
				t.Fatalf("a state chunk's last answer is %q, not its end of batch:\n%s", last.Status, traced())
			}
		}
	}
	if chunks != 2 {
		t.Fatalf("the raw-state branch sent %d chunks, want 2:\n%s", chunks, traced())
	}
	if fenceBranch[0].Wrote > stateEnd.Read {
		t.Fatalf("the fence branch wrote its first request only after the raw-state branch read its last answer, so one waited for the other:\n%s", traced())
	}
	if stateEnd.Read >= fenceEnd.Read {
		t.Fatalf("the raw-state branch read its last answer no earlier than the fence branch read its last, so the activation waited for it:\n%s", traced())
	}
	t.Logf("at a %v round trip, from the owner key's compare-and-set: the raw-state branch's %d requests ended after %v, the fence branch's %d after %v",
		roundTrip, len(stateBranch), stateEnd.ReadAt.Sub(took.ReadAt), len(fenceBranch), fenceEnd.ReadAt.Sub(took.ReadAt))
}

// stateRequest reports whether subject is a request on envoy_fanout's stream: a write of one of its
// keys, or a JetStream API request of that stream. A takeover's raw-state branch sends nothing else,
// and its fence branch, on the two other streams, none of them.
func stateRequest(subject string) bool {
	api, ok := strings.CutPrefix(subject, "$JS.API.")
	if !ok {
		return strings.HasPrefix(subject, fanouttest.StateSubject(""))
	}
	return strings.HasSuffix(api, "."+fanouttest.StateStream) || strings.Contains(api, "."+fanouttest.StateStream+".")
}
