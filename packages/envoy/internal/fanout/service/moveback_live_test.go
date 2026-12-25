//go:build natslive

package service_test

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/topology"
)

// On fanouttest's three-server rig with its CLIENTS account under an auth callout, replica-b owns
// both partitions and replica-a, which registers a move-back handler that calls MoveOps.Retire,
// owns none. Once replica-a reports healthy, a retire that the operator entry sends through
// CLIENTS reaches it, and replica-a forwards it on the retire route of the session's partition,
// envoy.fanout.v1.route.retire.<p>, publishing no retirement request itself; replica-b, the
// partition's owner, publishes one retirement request for each of the session's two contexts,
// under its term, whose copy fence it holds, and the answer is not done while its heads view still
// holds a context registered. Once the view holds both retired, retire stays not done while
// replica-b's retire-end hook answers not done, the hook being called on the partition's goroutine
// only after the view holds the retirement, and is done once the hook answers done. A retire that a
// session's client sends through CLIENTS, whose Nats-Request-Info names no operator entry, reaches
// no handler and publishes nothing. With no owner subscribed to the partition's retire route, the
// answer is not done; and once replica-a has stopped serving, a retire gets no answer.
func TestTheMoveBackEndpointRetiresForTheOperatorAloneWhileServing(t *testing.T) {
	const holding = uint32(1)
	w := startHoldWorldOf(t, fanouttest.RigConfig{Clients: true}, 2, fanouttest.Options{})
	sid, other := w.sessionIn(t, "ses_moving", holding), w.sessionIn(t, "ses_other", holding)

	caller := newTurnCaller()
	var partitionRoutine atomic.Uint64
	var endDone atomic.Bool
	var mu sync.Mutex
	var ends []retireEndCall
	b := w.options("replica-b")
	b.HoldHooks.Turn = func(ctx context.Context, partition uint32, p *scan.Partition) {
		if partition != holding {
			return
		}
		partitionRoutine.Store(goroutineID())
		caller.turn(ctx, partition, p)
	}
	owner := w.run(t, 0, b, nil)
	if err := owner.RegisterRetireEnd(func(_ context.Context, s string) (bool, error) {
		call := retireEndCall{sid: s, routine: goroutineID() == partitionRoutine.Load(), retired: retiredIn(caller.current().State(), s)}
		mu.Lock()
		ends = append(ends, call)
		mu.Unlock()
		return endDone.Load(), nil
	}); err != nil {
		t.Fatalf("register replica-b's retire-end hook: %v", err)
	}
	w.awaitOwned(t, owner.Service, "replica-b to run both partitions")

	var handled atomic.Int64
	frontOptions := w.options("replica-a")
	frontOptions.HubGate = hubFactory(t, natsversion.HubRule{General: true, Patched: []natsversion.HubBuild{patchedHub}})
	front := w.run(t, 0, frontOptions, func(proxy *testnats.Proxy) {
		proxy.AnnounceBuild(patchedHub.Version, patchedHub.GitCommit)
		proxy.Cut()
		proxy.Restore()
	})
	if err := front.RegisterMoveBack(func(ctx context.Context, req []byte, ops service.MoveOps) ([]byte, error) {
		handled.Add(1)
		done, err := ops.Retire(ctx, string(req))
		switch {
		case err != nil:
			return []byte("error: " + err.Error()), nil
		case done:
			return []byte("done"), nil
		}
		return []byte("not done"), nil
	}); err != nil {
		t.Fatalf("register replica-a's move-back handler: %v", err)
	}
	testwait.Until(t, "replica-a to report healthy", func() (listenerwire.Health, bool) {
		health := front.Health()
		return health, health.Status == listenerwire.HealthHealthy
	})

	first, second := w.headsOf(t, sid, ctxN(1)), w.headsOf(t, sid, ctxN(2))
	first.Register(alpha)
	second.Register(alpha)
	w.headsOf(t, other, ctxN(1)).Register(alpha)
	statuses := func() map[string]listenerwire.FanoutContextStatus {
		out := map[string]listenerwire.FanoutContextStatus{}
		caller.call(t, func(_ context.Context, p *scan.Partition) {
			for key, st := range p.State().Contexts {
				out[key.Session+"/"+key.Context] = st.Status
			}
		})
		return out
	}
	awaitView := func(what string, want map[*fanouttest.HeadContext]listenerwire.FanoutContextStatus) {
		t.Helper()
		testwait.Until(t, what, func() (map[string]listenerwire.FanoutContextStatus, bool) {
			view := statuses()
			for head, status := range want {
				if view[head.SID+"/"+head.Ctx] != status {
					return view, false
				}
			}
			return view, true
		})
	}
	registered, retired := listenerwire.FanoutContextStatusRegistered, listenerwire.FanoutContextStatusRetired
	awaitView("replica-b's heads view to hold both contexts registered", map[*fanouttest.HeadContext]listenerwire.FanoutContextStatus{first: registered, second: registered})
	if owned := front.Owned(); len(owned) != 0 {
		t.Fatalf("replica-a runs %v, want no partition", owned)
	}

	operator := w.rig.ConnectClient(t, 0, fanouttest.OperatorEntry)
	retire := func(conn *natsgo.Conn, s string) string {
		t.Helper()
		msg, err := conn.RequestWithContext(testwait.Context(t), listenerwire.MoveBackSubject, []byte(s))
		if err != nil {
			t.Fatalf("send retire of %s: %v", s, err)
		}
		return string(msg.Data)
	}
	requireEnds := func(what string) []retireEndCall {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		for _, call := range ends {
			if call.sid != sid || !call.routine || !call.retired {
				t.Fatalf("%s: replica-b's retire-end hook was called with %+v, want it called for %s on partition %d's goroutine once its heads view holds the session retired", what, call, sid, holding)
			}
		}
		return slices.Clone(ends)
	}

	front.proxy.TakeSubjects(t)
	if answer := retire(operator, sid); answer != "not done" {
		t.Fatalf("the first retire of %s answered %q, want not done while replica-b's heads view holds its contexts registered", sid, answer)
	}
	sent := front.proxy.TakeSubjects(t)
	if !slices.Contains(sent, scan.RetireSubject(holding)) {
		t.Fatalf("replica-a published %q, want the forward on %s", sent, scan.RetireSubject(holding))
	}
	if slices.ContainsFunc(sent, func(subject string) bool { return strings.HasPrefix(subject, native.RetirePrefix) }) {
		t.Fatalf("replica-a, which owns no partition, published %q, among it a retirement request", sent)
	}
	term := ownerTerm(t, w, holding, "replica-b")
	requireRequests(t, w, sid, term, map[string]int{first.Ctx: 1, second.Ctx: 1})
	if calls := requireEnds("the first retire"); len(calls) != 0 {
		t.Fatalf("replica-b's retire-end hook was called %d times while its heads view holds the contexts registered", len(calls))
	}

	first.Retire()
	awaitView("replica-b's heads view to hold the first context retired", map[*fanouttest.HeadContext]listenerwire.FanoutContextStatus{first: retired, second: registered})
	if answer := retire(operator, sid); answer != "not done" {
		t.Fatalf("a retire of %s answered %q, want not done while replica-b's heads view holds the second context registered", sid, answer)
	}
	requireRequests(t, w, sid, term, map[string]int{first.Ctx: 1, second.Ctx: 2})

	second.Retire()
	awaitView("replica-b's heads view to hold both contexts retired", map[*fanouttest.HeadContext]listenerwire.FanoutContextStatus{first: retired, second: retired})
	if answer := retire(operator, sid); answer != "not done" {
		t.Fatalf("a retire of %s answered %q, want not done while replica-b's retire-end hook answers not done", sid, answer)
	}
	if calls := requireEnds("a retire while the hook answers not done"); len(calls) == 0 {
		t.Fatalf("replica-b's retire-end hook was not called once its heads view holds both contexts retired")
	}
	endDone.Store(true)
	if answer := retire(operator, sid); answer != "done" {
		t.Fatalf("a retire of %s answered %q, want done once the heads view holds both retirements and the retire-end hook answers done", sid, answer)
	}
	requireEnds("the retire answered done")
	requireRequests(t, w, sid, term, map[string]int{first.Ctx: 1, second.Ctx: 2})

	before := handled.Load()
	front.proxy.TakeSubjects(t)
	client := w.rig.ConnectClient(t, 0, fanouttest.SessionClient(other))
	if answer := retire(client, other); answer != "" {
		t.Fatalf("a retire that %s's client sent answered %q, want an answer with nothing done", other, answer)
	}
	if n := handled.Load(); n != before {
		t.Fatalf("a retire that %s's client sent reached the move-back handler", other)
	}
	if sent := front.proxy.TakeSubjects(t); slices.Contains(sent, scan.RetireSubject(holding)) {
		t.Fatalf("a retire that %s's client sent was forwarded: replica-a published %q", other, sent)
	}
	requireRequests(t, w, other, term, nil)

	owner.crash(t)
	front.proxy.TakeSubjects(t)
	testwait.Until(t, "a retire of "+sid+" with no owner of its partition subscribed to answer not done", func() (string, bool) {
		answer := retire(operator, sid)
		if answer == "done" {
			t.Fatalf("a retire of %s answered done while no owner of partition %d is subscribed to its retire route", sid, holding)
		}
		return answer, answer == "not done"
	})
	if sent := front.proxy.TakeSubjects(t); !slices.Contains(sent, scan.RetireSubject(holding)) {
		t.Fatalf("replica-a published %q, want the forward on %s", sent, scan.RetireSubject(holding))
	}
	requireRequests(t, w, sid, term, map[string]int{first.Ctx: 1, second.Ctx: 2})
	front.proxy.AnnounceBuild("2.15.4", "unlisted")
	front.proxy.Cut()
	front.proxy.Restore()
	testwait.Until(t, "replica-a to report the hub refusal", func() (listenerwire.Health, bool) {
		health := front.Health()
		return health, health.Status == listenerwire.HealthStarting && strings.Contains(health.Error, natsversion.ErrHubNotFixed.Error())
	})
	before = handled.Load()
	notServing, stop := context.WithTimeout(testwait.Context(t), time.Second)
	if msg, err := operator.RequestWithContext(notServing, listenerwire.MoveBackSubject, []byte(sid)); !errors.Is(err, natsgo.ErrNoResponders) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a hub-refused move-back endpoint answered %v, %v", msg, err)
	}
	stop()
	if handled.Load() != before {
		t.Fatal("a hub-refused move-back request reached the handler")
	}

	if err := front.Drain(testnats.Context(t)); err != nil {
		t.Fatalf("drain replica-a: %v", err)
	}
	stopped, cancel := context.WithTimeout(testwait.Context(t), 2*time.Second)
	defer cancel()
	if msg, err := operator.RequestWithContext(stopped, listenerwire.MoveBackSubject, []byte(sid)); !errors.Is(err, natsgo.ErrNoResponders) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a retire sent once replica-a stopped serving was answered %v, %v; want no answer", msg, err)
	}
}

type retireEndCall struct {
	sid              string
	routine, retired bool
}

func goroutineID() uint64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	id, _ := strconv.ParseUint(strings.Fields(strings.TrimPrefix(string(buf[:n]), "goroutine "))[0], 10, 64)
	return id
}

func retiredIn(state protocol.State, sid string) bool {
	held := false
	for key, st := range state.Contexts {
		if key.Session != sid {
			continue
		}
		if st.Status == listenerwire.FanoutContextStatusRegistered {
			return false
		}
		held = true
	}
	return held
}

func ownerTerm(t *testing.T, w *holdWorld, partition uint32, holder string) uint64 {
	t.Helper()
	stream := "KV_" + topology.FanoutStateBucket
	msg, err := w.ops.Leader(stream).LastBySubject(testnats.Context(t), stream, "$KV."+topology.FanoutStateBucket+"."+store.OwnerKey(partition))
	if err != nil {
		t.Fatalf("read partition %d's owner key: %v", partition, err)
	}
	owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](msg.Data)
	if err != nil || owner.Holder != holder {
		t.Fatalf("partition %d's owner key holds %+v (%v), want %s's", partition, owner, err, holder)
	}
	return owner.Term
}

func requireRequests(t *testing.T, w *holdWorld, sid string, term uint64, want map[string]int) {
	t.Helper()
	got := map[string]int{}
	for _, request := range w.requestsOf(t, sid) {
		if request.Term != term {
			t.Fatalf("a retirement request of %s names term %d, want the owner's %d: %+v", sid, request.Term, term, request)
		}
		got[request.ContextID]++
	}
	if len(got) != len(want) {
		t.Fatalf("the retirement requests of %s, by context, are %v, want %v", sid, got, want)
	}
	for ctx, n := range want {
		if got[ctx] != n {
			t.Fatalf("the retirement requests of %s, by context, are %v, want %v", sid, got, want)
		}
	}
}
