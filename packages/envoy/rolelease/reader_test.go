package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/roleholder"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

const (
	rdGeneration    uint64 = 4
	rdLegacySession        = "ses_03legacy"
	rdLegacyEpoch   uint64 = rolelease.MinLegacyCount + 9
)

var (
	rdRequest        = native.RoleLeaseReadRequest{Role: "reviewer", Project: recProject}
	errNoRoleService = errors.New("the stack runs no role service")
	errRDTimeout     = errors.New("nats: timeout")
)

type rdImpl struct {
	public func(rolelease.RoleRecord) (rolelease.PublicAnswer, *rolelease.Active)
	read   func(ctx context.Context, r rolelease.Reader, role string) (rolelease.RoleRead, error)
	route  func(read rolelease.RoleRead, lease rolelease.LeaseRead) (rolelease.SendRouteDecision, error)
}

func rdReal() rdImpl {
	return rdImpl{
		public: rolelease.RoleRecord.Public,
		read: func(ctx context.Context, r rolelease.Reader, role string) (rolelease.RoleRead, error) {
			return r.Read(ctx, role)
		},
		route: func(_ rolelease.RoleRead, lease rolelease.LeaseRead) (rolelease.SendRouteDecision, error) {
			return rolelease.DecideSendRoute(lease, rolelease.NoLeaseCall{}, false)
		},
	}
}

func rdWith(change func(*rdImpl)) rdImpl {
	impl := rdReal()
	change(&impl)
	return impl
}

type rdWorld struct {
	impl           rdImpl
	bucket         *leasetest.Bucket
	executor       *leasetest.Executor
	service        func(ctx context.Context) ([]byte, error)
	serviceSilent  int
	requests       []native.RoleLeaseReadRequest
	listener       rolelease.ListenerAnswer
	listenerErr    error
	listenerSilent int
	asked          []string
	pause          func()
}

func newRDWorld(impl rdImpl) *rdWorld {
	return &rdWorld{
		impl:     impl,
		bucket:   leasetest.NewBucket(rolelease.LeaseBucket, nil),
		executor: leasetest.NewExecutor(nil),
		listener: rdLive(),
	}
}

func (w *rdWorld) reader() rolelease.Reader {
	return rolelease.Reader{ServiceRead: w.serviceRead, ListenerRead: w.listenerRead}
}

func (w *rdWorld) read(ctx context.Context) (rolelease.RoleRead, error) {
	return w.impl.read(ctx, w.reader(), recRole)
}

func (w *rdWorld) serviceRead(ctx context.Context, request []byte) ([]byte, error) {
	req, err := native.DecodeRoleLeaseReadRequest(request)
	if err != nil {
		return nil, fmt.Errorf("the role service refuses the request %s: %w", request, err)
	}
	w.requests = append(w.requests, req)
	if w.serviceSilent > 0 {
		w.serviceSilent--
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if w.service != nil {
		return w.service(ctx)
	}
	record, err := rolelease.ReadRoleRecord(ctx, w.bucket, rdGeneration, recRole)
	if err != nil {
		return nil, err
	}
	answer, active := w.impl.public(record)
	read := native.RoleLeaseRead{Result: native.LeaseResultNoLease}
	switch answer {
	case rolelease.PublicNoLease:
	case rolelease.PublicLeased:
		read = native.RoleLeaseRead{Result: native.LeaseResultLease, HolderGeneration: active.Pair.Generation, HolderEpoch: active.Pair.Count, ServingSide: native.ServingSide(active.Side)}
		if h := active.Holder; h != nil {
			read.Holder = &native.RoleLeaseHolder{Session: h.Session, ClientInstanceID: h.ClientInstanceID, HolderState: native.HolderLive}
		}
	default:
		return nil, fmt.Errorf("the %s record has no public answer", record.State)
	}
	return native.EncodeRoleLeaseRead(read)
}

func (w *rdWorld) listenerRead(ctx context.Context, role string) (rolelease.ListenerAnswer, error) {
	w.asked = append(w.asked, role)
	if pause := w.pause; pause != nil {
		w.pause = nil
		pause()
	}
	if w.listenerSilent > 0 {
		w.listenerSilent--
		<-ctx.Done()
		return rolelease.ListenerAnswer{}, errRDTimeout
	}
	return w.listener, w.listenerErr
}

func (w *rdWorld) pausedRead(ctx context.Context, between func()) (rolelease.RoleRead, error) {
	paused, resume := make(chan struct{}), make(chan struct{})
	w.pause = func() {
		paused <- struct{}{}
		<-resume
	}
	type answer struct {
		read rolelease.RoleRead
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		read, err := w.read(ctx)
		done <- answer{read, err}
	}()
	select {
	case <-paused:
	case a := <-done:
		return rolelease.RoleRead{}, fmt.Errorf("the Reader answered %s, %v without reading the listener's role route", rdText(a.read), a.err)
	}
	between()
	close(resume)
	a := <-done
	return a.read, a.err
}

func (w *rdWorld) reads(service, listener int) error {
	for _, req := range w.requests {
		if req != rdRequest {
			return fmt.Errorf("the role service got the request %+v, want %+v", req, rdRequest)
		}
	}
	for _, role := range w.asked {
		if role != recRole {
			return fmt.Errorf("the listener's role route was read for %q, want %q", role, recRole)
		}
	}
	if len(w.requests) != service || len(w.asked) != listener {
		return fmt.Errorf("the Reader read the role service %d times and the listener's role route %d times, want %d and %d", len(w.requests), len(w.asked), service, listener)
	}
	return nil
}

func rdEncoded(lease rolelease.Lease) (string, []byte, error) {
	key, err := lease.Key()
	if err != nil {
		return "", nil, err
	}
	value, err := rolelease.EncodeLease(lease)
	return key, value, err
}

func rdPut(b *leasetest.Bucket, lease rolelease.Lease) error {
	key, value, err := rdEncoded(lease)
	if err != nil {
		return err
	}
	b.Put(key, value)
	return nil
}

func rdLeaseRead(ctx context.Context, b *leasetest.Bucket) (rolelease.LeaseRead, error) {
	key, err := rolelease.LeaseKey(rdGeneration, recRole)
	if err != nil {
		return rolelease.LeaseRead{}, err
	}
	read := rolelease.LeaseRead{Key: key}
	entry, err := b.Get(ctx, key)
	switch {
	case err == nil:
		read.Found, read.Entry = true, entry
	case errors.Is(err, rolelease.ErrNotFound):
		read.Absent, err = b.Absent(ctx, key)
	}
	return read, err
}

func rdLease(activating *rolelease.Activating, active *rolelease.Active) rolelease.Lease {
	return rolelease.Lease{Generation: rdGeneration, Role: recRole, Activating: activating, Active: active}
}

func rdVacant(count uint64, side rolelease.Side) *rolelease.Active {
	return &rolelease.Active{Pair: leasetest.Pair(rdGeneration, count), Side: side, Projects: map[string]rolelease.ProjectState{}}
}

func rdHeld(count uint64, side rolelease.Side) *rolelease.Active {
	a := rdVacant(count, side)
	a.Holder = &rolelease.Holder{Session: recSession, ClientInstanceID: "proc-1", LivePushContext: recDigest, ClaimedAt: rolelease.RecordTime(recNow)}
	return a
}

func rdReturned(count uint64) *rolelease.Active {
	a := rdHeld(count, rolelease.SideListener)
	a.SideSeq, a.AdapterCut = 2, &rolelease.AdapterCut{Barrier: rolelease.StreamPosition{StreamID: recStream, Sequence: 57}}
	return a
}

func rdLive() rolelease.ListenerAnswer {
	return rolelease.ListenerAnswer{Holder: &listenerwire.RoleHolder{
		Capabilities: []string{}, ClaimRevision: 31, ClientInstanceID: "proc-9", Holder: rdLegacySession,
		HolderEpoch: rdLegacyEpoch, HolderState: "live", Role: recRole,
	}}
}

func rdLapsed() rolelease.ListenerAnswer {
	return rolelease.ListenerAnswer{Refusal: &listenerwire.RoleRefusal{
		Error: "role " + recRole + " holder " + rdLegacySession + " lapsed; claim retained", Reason: roleholder.HolderLapsed,
		Holder: rdLegacySession, HolderEpoch: rdLegacyEpoch, HolderState: "unresponsive", ClientInstanceID: "proc-9", ClaimRevision: 31,
	}}
}

func rdUnclaimed() rolelease.ListenerAnswer {
	return rolelease.ListenerAnswer{Refusal: &listenerwire.RoleRefusal{Error: "no holder for role " + recRole, Reason: roleholder.Unclaimed}}
}

func rdLegacy(state native.HolderState) rolelease.RoleRead {
	return rolelease.RoleRead{
		Authority:   rolelease.ReadLegacy,
		Holder:      &native.RoleLeaseHolder{Session: rdLegacySession, ClientInstanceID: "proc-9", HolderState: state},
		Pair:        rolelease.Pair{Generation: 0, Count: rdLegacyEpoch},
		ServingSide: native.ServingListener,
	}
}

func rdText(r rolelease.RoleRead) string {
	holder := "no holder"
	if r.Holder != nil {
		holder = fmt.Sprintf("holder %+v", *r.Holder)
	}
	return fmt.Sprintf("{%q, %s, pair (%d, %d), side %q}", r.Authority, holder, r.Pair.Generation, r.Pair.Count, r.ServingSide)
}

func rdWant(what string, got rolelease.RoleRead, err error, want rolelease.RoleRead) error {
	if err != nil || !reflect.DeepEqual(got, want) {
		return fmt.Errorf("%s reads %s, %v; want %s", what, rdText(got), err, rdText(want))
	}
	return nil
}

func rdUnavailable(what string, got rolelease.RoleRead, err error) error {
	if !errors.Is(err, rolelease.ErrReadUnavailable) || !reflect.DeepEqual(got, rolelease.RoleRead{}) {
		return fmt.Errorf("%s reads %s, %v; want ErrReadUnavailable and no answer", what, rdText(got), err)
	}
	return nil
}

func rdKeyExistence(record rolelease.RoleRecord) (rolelease.PublicAnswer, *rolelease.Active) {
	if record.State == rolelease.RecordPrepared || record.State == rolelease.RecordQuiesced {
		return rolelease.PublicLeased, &rolelease.Active{Pair: leasetest.Pair(record.Lease.Generation, 0), Side: rolelease.SideListener}
	}
	return record.Public()
}

func rdEpochZero(ctx context.Context, r rolelease.Reader, role string) (rolelease.RoleRead, error) {
	read, err := r.Read(ctx, role)
	if read.Authority == rolelease.ReadLegacy {
		read.Pair = rolelease.Pair{}
	}
	return read, err
}

func rdReadPermits(read rolelease.RoleRead, lease rolelease.LeaseRead) (rolelease.SendRouteDecision, error) {
	d, err := rdReal().route(read, lease)
	if read.Authority == rolelease.ReadLegacy {
		d = rolelease.SendRouteDecision{Route: rolelease.RouteNoLease, NoLease: &rolelease.NoLeaseDecision{Role: recRole, Directive: rolelease.NoLeaseLegacyBridge}}
	}
	return d, err
}

func rdNoLeaseAsVacant(ctx context.Context, r rolelease.Reader, role string) (rolelease.RoleRead, error) {
	read, err := r.Read(ctx, role)
	if err == nil && read.Authority == rolelease.ReadLegacy {
		read = rolelease.RoleRead{Authority: rolelease.ReadLeased, Pair: leasetest.Pair(rdGeneration, 0), ServingSide: native.ServingListener}
	}
	return read, err
}

func rdAnyReread(ctx context.Context, r rolelease.Reader, role string) (rolelease.RoleRead, error) {
	listener := r.ListenerRead
	r.ListenerRead = func(ctx context.Context, role string) (rolelease.ListenerAnswer, error) {
		answer, err := listener(ctx, role)
		if h := answer.Holder; h != nil && h.HolderGeneration != nil {
			oldest := *h
			oldest.HolderEpoch, oldest.HolderGeneration = 1, new(uint64(1))
			answer.Holder = &oldest
		}
		return answer, err
	}
	return r.Read(ctx, role)
}

func rdAnyClaimCount(ctx context.Context, r rolelease.Reader, role string) (rolelease.RoleRead, error) {
	listener := r.ListenerRead
	r.ListenerRead = func(ctx context.Context, role string) (rolelease.ListenerAnswer, error) {
		answer, err := listener(ctx, role)
		if h := answer.Holder; h != nil && h.HolderEpoch < rolelease.MinLegacyCount {
			raised := *h
			raised.HolderEpoch = rolelease.MinLegacyCount
			answer.Holder = &raised
		}
		return answer, err
	}
	return r.Read(ctx, role)
}

func rdAnyLeaseCount(ctx context.Context, r rolelease.Reader, role string) (rolelease.RoleRead, error) {
	service := r.ServiceRead
	r.ServiceRead = func(ctx context.Context, request []byte) ([]byte, error) {
		answer, err := service(ctx, request)
		if err != nil {
			return nil, err
		}
		lease, err := native.DecodeRoleLeaseRead(answer)
		if err != nil {
			return nil, err
		}
		lease.HolderEpoch = leasetest.Count(lease.HolderGeneration, 6)
		return native.EncodeRoleLeaseRead(lease)
	}
	return r.Read(ctx, role)
}

func rdSkipReread(ctx context.Context, r rolelease.Reader, role string) (rolelease.RoleRead, error) {
	listener := r.ListenerRead
	r.ListenerRead = func(ctx context.Context, role string) (rolelease.ListenerAnswer, error) {
		answer, err := listener(ctx, role)
		if h := answer.Holder; h != nil {
			stripped := *h
			stripped.HolderGeneration = nil
			answer.Holder = &stripped
		}
		if f := answer.Refusal; f != nil {
			stripped := *f
			stripped.HolderGeneration = nil
			answer.Refusal = &stripped
		}
		return answer, err
	}
	return r.Read(ctx, role)
}

func rdFallsBackToListener(ctx context.Context, r rolelease.Reader, role string) (rolelease.RoleRead, error) {
	service := r.ServiceRead
	r.ServiceRead = func(ctx context.Context, request []byte) ([]byte, error) {
		answer, err := service(ctx, request)
		if err != nil {
			return native.EncodeRoleLeaseRead(native.RoleLeaseRead{Result: native.LeaseResultNoLease})
		}
		return answer, nil
	}
	return r.Read(ctx, role)
}

func rdAnswersNoService(ctx context.Context, r rolelease.Reader, role string) (rolelease.RoleRead, error) {
	read, err := r.Read(ctx, role)
	if errors.Is(err, rolelease.ErrReadUnavailable) {
		return rolelease.RoleRead{}, errNoRoleService
	}
	return read, err
}

func rdOneTry(ctx context.Context, r rolelease.Reader, role string) (rolelease.RoleRead, error) {
	service, listener := r.ServiceRead, r.ListenerRead
	r.ServiceRead = func(_ context.Context, request []byte) ([]byte, error) { return service(ctx, request) }
	r.ListenerRead = func(_ context.Context, role string) (rolelease.ListenerAnswer, error) { return listener(ctx, role) }
	return r.Read(ctx, role)
}

func rdAsksAgainAfterNoResponders(ctx context.Context, r rolelease.Reader, role string) (rolelease.RoleRead, error) {
	read, err := r.Read(ctx, role)
	if errors.Is(err, errGuardNoResponders) {
		return r.Read(ctx, role)
	}
	return read, err
}

func rdTriesAtTheDeadline(ctx context.Context, r rolelease.Reader, role string) (rolelease.RoleRead, error) {
	read, err := r.Read(ctx, role)
	if errors.Is(err, context.DeadlineExceeded) {
		request, encodeErr := native.EncodeRoleLeaseReadRequest(rdRequest)
		if encodeErr != nil {
			return read, encodeErr
		}
		_, _ = r.ServiceRead(ctx, request)
	}
	return read, err
}

func TestAReaderOfARoleWithNoLeaseGetsTodaysClaim(t *testing.T) {
	ctx := context.Background()
	deadline := recAt(30 * time.Second)
	prepare := prepared(recActivation, rolelease.MoverFirstUse, deadline)
	quiesce := quiesced(recActivation, rolelease.MoverOperator, deadline, drainEvidence())
	noLease := []struct {
		name       string
		activating *rolelease.Activating
	}{
		{"an absent lease", nil},
		{"a prepared lease", prepare},
		{"a quiesced lease", quiesce},
	}
	world := func(impl rdImpl, activating *rolelease.Activating) (*rdWorld, error) {
		w := newRDWorld(impl)
		if activating == nil {
			return w, nil
		}
		return w, rdPut(w.bucket, rdLease(activating, nil))
	}
	holder := &native.RoleLeaseHolder{Session: recSession, ClientInstanceID: "proc-1", HolderState: native.HolderLive}

	rows := []recRow[rdImpl]{
		{"absent", func(impl rdImpl) error {
			for _, run := range []struct {
				name     string
				listener rolelease.ListenerAnswer
				want     rolelease.RoleRead
			}{
				{"a live holder's claim", rdLive(), rdLegacy(native.HolderLive)},
				{"a lapsed holder's claim", rdLapsed(), rdLegacy(native.HolderUnresponsive)},
			} {
				w := newRDWorld(impl)
				w.listener = run.listener
				read, err := w.read(ctx)
				if err := errors.Join(rdWant("an absent lease with "+run.name, read, err, run.want), w.reads(1, 1)); err != nil {
					return err
				}
			}
			w := newRDWorld(impl)
			w.listenerErr = errors.New("GET /v1/roles/" + recRole + " answered 503")
			read, err := w.read(ctx)
			return errors.Join(rdUnavailable("an absent lease whose listener read fails", read, err), w.reads(1, 1))
		}},
		{"activating", func(impl rdImpl) error {
			for _, run := range noLease[1:] {
				w, err := world(impl, run.activating)
				if err != nil {
					return err
				}
				read, err := w.read(ctx)
				if err := errors.Join(rdWant(run.name+" with today's claim", read, err, rdLegacy(native.HolderLive)), w.reads(1, 1)); err != nil {
					return err
				}
			}
			return nil
		}},
		{"active", func(impl rdImpl) error {
			for _, run := range []struct {
				name   string
				active *rolelease.Active
				want   rolelease.RoleRead
			}{
				{"a held lease the role service serves", rdHeld(6, rolelease.SideRoleService), rolelease.RoleRead{Authority: rolelease.ReadLeased, Holder: holder, Pair: leasetest.Pair(rdGeneration, 6), ServingSide: native.ServingRoleService}},
				{"a held lease the listener serves", rdHeld(6, rolelease.SideListener), rolelease.RoleRead{Authority: rolelease.ReadLeased, Holder: holder, Pair: leasetest.Pair(rdGeneration, 6), ServingSide: native.ServingListener}},
				{"a vacant lease the role service serves", rdVacant(6, rolelease.SideRoleService), rolelease.RoleRead{Authority: rolelease.ReadLeased, Pair: leasetest.Pair(rdGeneration, 6), ServingSide: native.ServingRoleService}},
				{"a vacant lease the listener serves", rdVacant(6, rolelease.SideListener), rolelease.RoleRead{Authority: rolelease.ReadLeased, Pair: leasetest.Pair(rdGeneration, 6), ServingSide: native.ServingListener}},
				{"a held lease returned to the listener side", rdReturned(6), rolelease.RoleRead{Authority: rolelease.ReadLeased, Holder: holder, Pair: leasetest.Pair(rdGeneration, 6), ServingSide: native.ServingListener}},
			} {
				w := newRDWorld(impl)
				if err := rdPut(w.bucket, rdLease(nil, run.active)); err != nil {
					return err
				}
				read, err := w.read(ctx)
				if err := errors.Join(rdWant(run.name, read, err, run.want), w.reads(1, 0)); err != nil {
					return err
				}
				w.service = func(context.Context) ([]byte, error) { return nil, errGuardNoResponders }
				read, err = w.read(ctx)
				if err := errors.Join(rdUnavailable(run.name+" whose next read gets no responders", read, err), w.reads(2, 0)); err != nil {
					return err
				}
			}
			return nil
		}},
		{"malformed", func(impl rdImpl) error {
			held, err := native.EncodeRoleLeaseRead(native.RoleLeaseRead{Result: native.LeaseResultLease, Holder: holder, HolderGeneration: rdGeneration, HolderEpoch: leasetest.Count(rdGeneration, 6), ServingSide: native.ServingRoleService})
			if err != nil {
				return err
			}
			for _, answer := range []string{
				"",
				"null",
				string(held[:len(held)-1]),
				string(held) + "\n",
				`{"protocol":2,"result":"no_lease"}`,
				`{"protocol":1,"result":"vacant"}`,
				`{"protocol":1,"result":"no_lease","holder":null}`,
				`{"protocol":1,"result":"no_lease","serving_side":"listener"}`,
				`{"protocol":1,"result":"lease","holder":null,"holder_generation":0,"holder_epoch":6,"serving_side":"listener"}`,
			} {
				w := newRDWorld(impl)
				w.service = func(context.Context) ([]byte, error) { return []byte(answer), nil }
				read, err := w.read(ctx)
				if err := errors.Join(rdUnavailable(fmt.Sprintf("the role service's answer %q", answer), read, err), w.reads(1, 0)); err != nil {
					return err
				}
			}
			badState := rdLive()
			badState.Holder.HolderState = "asleep"
			for _, run := range []struct {
				name   string
				answer rolelease.ListenerAnswer
			}{
				{"no answer", rolelease.ListenerAnswer{}},
				{"both a holder and a refusal", rolelease.ListenerAnswer{Holder: rdLive().Holder, Refusal: rdUnclaimed().Refusal}},
				{"a 200 that names no holder", rolelease.ListenerAnswer{Holder: &listenerwire.RoleHolder{Capabilities: []string{}, HolderState: "live", Role: recRole}}},
				{"a 404 that is no role lookup's refusal", rolelease.ListenerAnswer{Refusal: &listenerwire.RoleRefusal{Error: "not found"}}},
				{"a holder in no holder state", badState},
			} {
				w := newRDWorld(impl)
				w.listener = run.answer
				read, err := w.read(ctx)
				if err := errors.Join(rdUnavailable("no_lease with the listener's "+run.name, read, err), w.reads(1, 1)); err != nil {
					return err
				}
			}
			w := newRDWorld(impl)
			read, err := impl.read(ctx, w.reader(), "INFRA.re.viewer")
			if !errors.Is(err, rolelease.ErrInvalidRequest) || errors.Is(err, rolelease.ErrReadUnavailable) || !reflect.DeepEqual(read, rolelease.RoleRead{}) {
				return fmt.Errorf("a role that names no role mailbox reads %s, %v; want ErrInvalidRequest", rdText(read), err)
			}
			return w.reads(0, 0)
		}},
		{"activating-read-no-mutation", func(impl rdImpl) error {
			for _, run := range []struct {
				name     string
				lease    *rolelease.Activating
				route    rolelease.SendRoute
				executed int
			}{
				{"an absent lease", nil, rolelease.RouteNoLease, 1},
				{"a prepared lease", prepare, rolelease.RouteUnavailable, 0},
				{"a quiesced lease", quiesce, rolelease.RouteUnavailable, 0},
			} {
				w, err := world(impl, run.lease)
				if err != nil {
					return err
				}
				read, err := w.read(ctx)
				if err := rdWant(run.name+" with today's claim", read, err, rdLegacy(native.HolderLive)); err != nil {
					return err
				}
				lease, err := rdLeaseRead(ctx, w.bucket)
				if err != nil {
					return err
				}
				route, err := impl.route(read, lease)
				if err != nil {
					return err
				}
				if route.NoLease != nil && route.NoLease.Directive == rolelease.NoLeaseLegacyBridge {
					_, _ = w.executor.Execute(ctx, rolelease.ExecutorAction{Target: recRole, MsgID: "legacy-send-1"})
				}
				if calls := w.executor.Calls(); len(calls) != run.executed {
					return fmt.Errorf("%s reads today's claim, and a new legacy send after that read ran %d legacy actions, want %d", run.name, len(calls), run.executed)
				}
				if route.Route != run.route {
					return fmt.Errorf("a new send on %s routes %q, want %q", run.name, route.Route, run.route)
				}
			}
			return nil
		}},
		{"lease-count-of-another-generation", func(impl rdImpl) error {
			for _, count := range []uint64{6, leasetest.Count(rdGeneration, 0) - 1, leasetest.Count(rdGeneration+1, 0)} {
				w := newRDWorld(impl)
				w.service = func(context.Context) ([]byte, error) {
					return native.EncodeRoleLeaseRead(native.RoleLeaseRead{Result: native.LeaseResultLease, HolderGeneration: rdGeneration, HolderEpoch: count, ServingSide: native.ServingListener})
				}
				read, err := w.read(ctx)
				if err := errors.Join(rdUnavailable(fmt.Sprintf("a lease of generation %d with the count %d", rdGeneration, count), read, err), w.reads(1, 0)); err != nil {
					return err
				}
			}
			return nil
		}},
		{"claim-count-below-2^50", func(impl rdImpl) error {
			for _, count := range []uint64{1, leasetest.Count(rdGeneration, 1), rolelease.MinLegacyCount - 1} {
				w := newRDWorld(impl)
				w.listener.Holder.HolderEpoch = count
				read, err := w.read(ctx)
				if err := errors.Join(rdUnavailable(fmt.Sprintf("today's claim with the count %d", count), read, err), w.reads(1, 1)); err != nil {
					return err
				}
			}
			w := newRDWorld(impl)
			w.listener.Holder.HolderEpoch = 0
			want := rdLegacy(native.HolderLive)
			want.Pair = rolelease.Pair{}
			read, err := w.read(ctx)
			return rdWant("a claim from before claims had an epoch", read, err, want)
		}},
		{"no-lease-not-vacant", func(impl rdImpl) error {
			want := rolelease.RoleRead{Authority: rolelease.ReadLegacy, Pair: rolelease.Pair{Generation: 0, Count: 0}, ServingSide: native.ServingListener}
			for _, run := range noLease {
				w, err := world(impl, run.activating)
				if err != nil {
					return err
				}
				w.listener = rdUnclaimed()
				read, err := w.read(ctx)
				if err == nil && read.Authority == rolelease.ReadLeased {
					return fmt.Errorf("%s that no claim holds reads as canonical lease authority %s", run.name, rdText(read))
				}
				if err := errors.Join(rdWant(run.name+" that no claim holds", read, err, want), w.reads(1, 1)); err != nil {
					return err
				}
			}
			return nil
		}},
	}
	faults := []recFault[rdImpl]{
		{"grant authority on the lease key's existence", "activating", rdWith(func(i *rdImpl) { i.public = rdKeyExistence })},
		{"answer epoch 0 for Activating", "activating", rdWith(func(i *rdImpl) { i.read = rdEpochZero })},
		{"treat the no_lease read as permission for new legacy mutation", "activating-read-no-mutation", rdWith(func(i *rdImpl) { i.route = rdReadPermits })},
		{"return vacant Active for the no_lease state", "no-lease-not-vacant", rdWith(func(i *rdImpl) { i.read = rdNoLeaseAsVacant })},
		{"take a claim's count below 2^50", "claim-count-below-2^50", rdWith(func(i *rdImpl) { i.read = rdAnyClaimCount })},
		{"take any count of a lease", "lease-count-of-another-generation", rdWith(func(i *rdImpl) { i.read = rdAnyLeaseCount })},
	}
	recRunRows(t, rdReal(), rows, faults)
}

func TestAReaderPausedAcrossAFirstLeaseAnswersTheLease(t *testing.T) {
	ctx := context.Background()
	quiesce := quiesced(recActivation, rolelease.MoverFirstUse, recAt(30*time.Second), drainEvidence())
	generation := rdGeneration
	rows := []recRow[rdImpl]{
		{"first-lease-between-reads", func(impl rdImpl) error {
			key, first, err := rdEncoded(rdLease(nil, rdHeld(1, rolelease.SideListener)))
			if err != nil {
				return err
			}
			want := rolelease.RoleRead{
				Authority:   rolelease.ReadLeased,
				Holder:      &native.RoleLeaseHolder{Session: recSession, ClientInstanceID: "proc-1", HolderState: native.HolderLive},
				Pair:        leasetest.Pair(rdGeneration, 1),
				ServingSide: native.ServingListener,
			}
			for _, run := range []struct {
				name       string
				activating *rolelease.Activating
			}{
				{"an absent lease", nil},
				{"a quiesced lease", quiesce},
			} {
				w := newRDWorld(impl)
				if run.activating != nil {
					if err := rdPut(w.bucket, rdLease(run.activating, nil)); err != nil {
						return err
					}
				}
				read, err := w.pausedRead(ctx, func() {
					w.bucket.Put(key, first)
					w.listener = rolelease.ListenerAnswer{Holder: &listenerwire.RoleHolder{
						Capabilities: []string{}, ClaimRevision: 32, ClientInstanceID: "proc-1", Holder: recSession,
						HolderEpoch: leasetest.Count(rdGeneration, 1), HolderGeneration: &generation, HolderState: "live", Role: recRole,
					}}
				})
				if err == nil && read.Pair.Generation == 0 {
					return fmt.Errorf("%s whose first lease commits between the reads pairs the lease's count with generation 0: %s", run.name, rdText(read))
				}
				if err := errors.Join(rdWant(run.name+" whose first lease commits between the reads", read, err, want), w.reads(2, 1)); err != nil {
					return err
				}
			}
			return nil
		}},
		{"reread-without-lease", func(impl rdImpl) error {
			w := newRDWorld(impl)
			w.listener.Holder.HolderGeneration = &generation
			read, err := w.read(ctx)
			return errors.Join(rdUnavailable("a holder_generation whose reread answers no_lease", read, err), w.reads(2, 1))
		}},
		{"reread-behind-the-listener", func(impl rdImpl) error {
			key, first, err := rdEncoded(rdLease(nil, rdHeld(1, rolelease.SideListener)))
			if err != nil {
				return err
			}
			w := newRDWorld(impl)
			read, err := w.pausedRead(ctx, func() {
				w.bucket.Put(key, first)
				w.listener.Holder.HolderEpoch, w.listener.Holder.HolderGeneration = leasetest.Count(rdGeneration, 2), &generation
			})
			return errors.Join(rdUnavailable("a reread at count 1 after the listener named count 2", read, err), w.reads(2, 1))
		}},
	}
	faults := []recFault[rdImpl]{
		{"skip the reread", "first-lease-between-reads", rdWith(func(i *rdImpl) { i.read = rdSkipReread })},
		{"answer a lease older than the listener's holder", "reread-behind-the-listener", rdWith(func(i *rdImpl) { i.read = rdAnyReread })},
	}
	recRunRows(t, rdReal(), rows, faults)
}

func rdOf(answer rolelease.ListenerAnswer, record listenerwire.HolderRecord, generation *uint64) rolelease.ListenerAnswer {
	if h := answer.Holder; h != nil {
		h.HolderRecord, h.HolderGeneration = record, generation
	}
	if f := answer.Refusal; f != nil {
		f.HolderRecord, f.HolderGeneration = record, generation
	}
	return answer
}

func rdChanged(change func(record *listenerwire.HolderRecord, generation **uint64, holder string)) rdImpl {
	return rdWith(func(i *rdImpl) {
		i.read = func(ctx context.Context, r rolelease.Reader, role string) (rolelease.RoleRead, error) {
			listener := r.ListenerRead
			r.ListenerRead = func(ctx context.Context, role string) (rolelease.ListenerAnswer, error) {
				answer, err := listener(ctx, role)
				if h := answer.Holder; h != nil {
					change(&h.HolderRecord, &h.HolderGeneration, h.Holder)
				}
				if f := answer.Refusal; f != nil {
					change(&f.HolderRecord, &f.HolderGeneration, f.Holder)
				}
				return answer, err
			}
			return r.Read(ctx, role)
		}
	})
}

func TestAReaderGoesByTheRecordThatTheListenerRead(t *testing.T) {
	ctx := context.Background()
	old := func(generation uint64) *uint64 { return &generation }
	claimOf := func(read rolelease.RoleRead, generation uint64) rolelease.RoleRead {
		read.Pair.Generation = generation
		return read
	}
	claims := func(impl rdImpl, runs map[string]struct {
		answer rolelease.ListenerAnswer
		want   rolelease.RoleRead
	}) error {
		for name, run := range runs {
			w := newRDWorld(impl)
			w.listener = run.answer
			read, err := w.read(ctx)
			if err := errors.Join(rdWant(name, read, err, run.want), w.reads(1, 1)); err != nil {
				return err
			}
		}
		return nil
	}
	type claimRuns = map[string]struct {
		answer rolelease.ListenerAnswer
		want   rolelease.RoleRead
	}
	vacant := func(count uint64) rolelease.ListenerAnswer {
		answer := rdOf(rdUnclaimed(), listenerwire.HolderRecordLease, old(rdGeneration))
		answer.Refusal.HolderEpoch = count
		return answer
	}
	rows := []recRow[rdImpl]{
		{"claim", func(impl rdImpl) error {
			none := rolelease.RoleRead{Authority: rolelease.ReadLegacy, Pair: rolelease.Pair{Generation: 2}, ServingSide: native.ServingListener}
			return claims(impl, claimRuns{
				"a live holder's claim of generation 2":   {rdOf(rdLive(), listenerwire.HolderRecordClaim, old(2)), claimOf(rdLegacy(native.HolderLive), 2)},
				"a lapsed holder's claim of generation 2": {rdOf(rdLapsed(), listenerwire.HolderRecordClaim, old(2)), claimOf(rdLegacy(native.HolderUnresponsive), 2)},
				"a claim that counts for no holder":       {rdOf(rdUnclaimed(), listenerwire.HolderRecordClaim, old(2)), none},
				"a claim that names no generation":        {rdOf(rdLive(), listenerwire.HolderRecordClaim, nil), rdLegacy(native.HolderLive)},
			})
		}},
		{"claim-of-a-generation-with-no-count-of-its-own", func(impl rdImpl) error {
			for name, refused := range map[string]struct{ generation, count uint64 }{
				"a lease's count":                  {2, leasetest.Count(2, 1)},
				"the count below the least":        {2, rolelease.MinLegacyCount - 1},
				"the generation above every claim": {rolelease.MaxGeneration, rdLegacyEpoch},
			} {
				w := newRDWorld(impl)
				w.listener = rdOf(rdLive(), listenerwire.HolderRecordClaim, old(refused.generation))
				w.listener.Holder.HolderEpoch = refused.count
				read, err := w.read(ctx)
				if err := errors.Join(rdUnavailable("a claim with "+name, read, err), w.reads(1, 1)); err != nil {
					return err
				}
			}
			return nil
		}},
		{"no-record-named-and-no-generation", func(impl rdImpl) error {
			return claims(impl, claimRuns{
				"an answer with neither":      {rdOf(rdLive(), "", nil), rdLegacy(native.HolderLive)},
				"an answer with generation 0": {rdOf(rdLive(), "", old(0)), rdLegacy(native.HolderLive)},
			})
		}},
		{"no-record-named-beside-a-generation", func(impl rdImpl) error {
			w := newRDWorld(impl)
			w.listener = rdOf(rdLive(), "", old(2))
			read, err := w.read(ctx)
			return errors.Join(rdUnavailable("a generation beside no record, and a reread with no lease", read, err), w.reads(2, 1))
		}},
		{"vacant-lease", func(impl rdImpl) error {
			key, value, err := rdEncoded(rdLease(nil, rdVacant(2, rolelease.SideListener)))
			if err != nil {
				return err
			}
			for name, run := range map[string]struct {
				named uint64
				want  *rolelease.RoleRead
			}{
				"a lease that was taken and left between the reads": {leasetest.Count(rdGeneration, 2), &rolelease.RoleRead{Authority: rolelease.ReadLeased, Pair: leasetest.Pair(rdGeneration, 2), ServingSide: native.ServingListener}},
				"a reread behind the vacant lease":                  {leasetest.Count(rdGeneration, 3), nil},
			} {
				w := newRDWorld(impl)
				read, err := w.pausedRead(ctx, func() {
					w.bucket.Put(key, value)
					w.listener = vacant(run.named)
				})
				got := rdUnavailable(name, read, err)
				if run.want != nil {
					got = rdWant(name, read, err, *run.want)
				}
				if err := errors.Join(got, w.reads(2, 1)); err != nil {
					return err
				}
			}
			w := newRDWorld(impl)
			w.listener = vacant(leasetest.Count(rdGeneration, 2))
			read, err := w.read(ctx)
			return errors.Join(rdUnavailable("a vacant lease whose reread answers no lease", read, err), w.reads(2, 1))
		}},
		{"unknown-record", func(impl rdImpl) error {
			for _, answer := range []rolelease.ListenerAnswer{rdLive(), rdLapsed(), rdUnclaimed()} {
				w := newRDWorld(impl)
				w.listener = rdOf(answer, "grant", nil)
				read, err := w.read(ctx)
				if err := errors.Join(rdUnavailable("an answer of the record \"grant\"", read, err), w.reads(1, 1)); err != nil {
					return err
				}
			}
			return nil
		}},
	}
	recRunRows(t, rdReal(), rows, []recFault[rdImpl]{
		{"take any count of a claim that names its generation", "claim-of-a-generation-with-no-count-of-its-own", rdWith(func(i *rdImpl) { i.read = rdAnyClaimCount })},
		{"go by the generation alone", "claim", rdChanged(func(record *listenerwire.HolderRecord, _ **uint64, _ string) { *record = "" })},
		{"take an answer with no holder for a role with no record", "vacant-lease", rdChanged(func(record *listenerwire.HolderRecord, generation **uint64, holder string) {
			if holder == "" {
				*record, *generation = "", nil
			}
		})},
		{"take an unknown record for none", "unknown-record", rdChanged(func(record *listenerwire.HolderRecord, _ **uint64, _ string) {
			if *record != listenerwire.HolderRecordLease && *record != listenerwire.HolderRecordClaim {
				*record = ""
			}
		})},
		{"take a generation beside no record for a claim's", "no-record-named-beside-a-generation", rdChanged(func(record *listenerwire.HolderRecord, _ **uint64, _ string) {
			if *record == "" {
				*record = listenerwire.HolderRecordClaim
			}
		})},
	})
}

func TestAReaderOnAStackWithNoRoleServiceAnswersUnavailable(t *testing.T) {
	unavailable := func(what string, w *rdWorld, tries int, read rolelease.RoleRead, err, cause error) error {
		if err := w.reads(tries, 0); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if err := rdUnavailable(what, read, err); err != nil {
			return err
		}
		if !errors.Is(err, cause) {
			return fmt.Errorf("%s reads %v, which does not carry its cause %v", what, err, cause)
		}
		return nil
	}
	rows := []recRow[rdImpl]{
		{"unanswered", func(impl rdImpl) error {
			w := newRDWorld(impl)
			w.service = func(ctx context.Context) ([]byte, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			ctx, cancel := context.WithTimeout(context.Background(), rolelease.ReadTryLimit+time.Second)
			defer cancel()
			read, err := w.read(ctx)
			return unavailable("a read the role service does not answer", w, 2, read, err, context.DeadlineExceeded)
		}},
		{"no-responders", func(impl rdImpl) error {
			w := newRDWorld(impl)
			w.service = func(context.Context) ([]byte, error) { return nil, errGuardNoResponders }
			read, err := w.read(context.Background())
			return unavailable("a read with NATS's no-responders answer", w, 1, read, err, errGuardNoResponders)
		}},
	}
	fallback := rdWith(func(i *rdImpl) { i.read = rdFallsBackToListener })
	noService := rdWith(func(i *rdImpl) { i.read = rdAnswersNoService })
	faults := []recFault[rdImpl]{
		{"call ListenerRead", "unanswered", fallback},
		{"call ListenerRead", "no-responders", fallback},
		{"answer no service", "unanswered", noService},
		{"answer no service", "no-responders", noService},
	}
	recRunRows(t, rdReal(), rows, faults)
}

func TestAReaderAsksAgainAfterASilentTry(t *testing.T) {
	read := func(w *rdWorld) (rolelease.RoleRead, time.Duration, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		start := time.Now()
		got, err := w.read(ctx)
		return got, time.Since(start), err
	}
	took := func(what string, took, want time.Duration) error {
		if took != want {
			return fmt.Errorf("%s answered after %s, want %s", what, took, want)
		}
		return nil
	}
	holder := &native.RoleLeaseHolder{Session: recSession, ClientInstanceID: "proc-1", HolderState: native.HolderLive}
	rows := []recRow[rdImpl]{
		{"silent-then-lease", func(impl rdImpl) error {
			w := newRDWorld(impl)
			if err := rdPut(w.bucket, rdLease(nil, rdHeld(6, rolelease.SideRoleService))); err != nil {
				return err
			}
			w.serviceSilent = 1
			got, after, err := read(w)
			const what = "a read whose first role-service try gets no answer"
			return errors.Join(
				rdWant(what, got, err, rolelease.RoleRead{Authority: rolelease.ReadLeased, Holder: holder, Pair: leasetest.Pair(rdGeneration, 6), ServingSide: native.ServingRoleService}),
				w.reads(2, 0),
				took(what, after, rolelease.ReadTryLimit),
			)
		}},
		{"listener-silent-then-claim", func(impl rdImpl) error {
			w := newRDWorld(impl)
			w.listenerSilent = 1
			got, after, err := read(w)
			const what = "a no_lease read whose first listener try gets no answer"
			return errors.Join(rdWant(what, got, err, rdLegacy(native.HolderLive)), w.reads(1, 2), took(what, after, rolelease.ReadTryLimit))
		}},
		{"always-silent", func(impl rdImpl) error {
			w := newRDWorld(impl)
			w.service = func(ctx context.Context) ([]byte, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			got, after, err := read(w)
			const what = "a read the role service never answers"
			if err := rdUnavailable(what, got, err); err != nil {
				return err
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				return fmt.Errorf("%s reads %v, which does not carry the caller's deadline", what, err)
			}
			return errors.Join(w.reads(15, 0), took(what, after, 30*time.Second))
		}},
		{"no-responders-once", func(impl rdImpl) error {
			w := newRDWorld(impl)
			w.service = func(ctx context.Context) ([]byte, error) {
				if len(w.requests) == 1 {
					return nil, errGuardNoResponders
				}
				<-ctx.Done()
				return nil, ctx.Err()
			}
			got, after, err := read(w)
			const what = "a read with NATS's no-responders answer"
			if err := rdUnavailable(what, got, err); err != nil {
				return err
			}
			if !errors.Is(err, errGuardNoResponders) {
				return fmt.Errorf("%s reads %v, which does not carry its cause", what, err)
			}
			return errors.Join(w.reads(1, 0), took(what, after, 0))
		}},
	}
	oneTry := rdWith(func(i *rdImpl) { i.read = rdOneTry })
	faults := []recFault[rdImpl]{
		{"send each try once under the caller's whole deadline", "silent-then-lease", oneTry},
		{"send each try once under the caller's whole deadline", "listener-silent-then-claim", oneTry},
		{"ask again after a no-responders answer", "no-responders-once", rdWith(func(i *rdImpl) { i.read = rdAsksAgainAfterNoResponders })},
		{"start a try once the caller's deadline is reached", "always-silent", rdWith(func(i *rdImpl) { i.read = rdTriesAtTheDeadline })},
	}
	recRunRows(t, rdReal(), rows, faults)
}
