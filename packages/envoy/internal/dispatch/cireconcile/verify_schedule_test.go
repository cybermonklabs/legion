package cireconcile

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	persistentHolds = 60

	listenerEpisode = 10 * time.Minute
)

type simClock struct {
	*clocktest.Fake

	mu          sync.Mutex
	running     map[*simBudget]bool
	bounds      []context.Context
	bound       context.Context
	taken       []*simBudget
	waiting     int
	next        simKey
	preparation bool
	preparing   int
	sleeping    map[clock.Timer]time.Time
	prepareWait map[context.Context]bool
	picking     int
}

type simBudget struct {
	clock.Timer
	sim     *simClock
	key     simKey
	takenAt time.Time
	started time.Time
	ended   time.Time
}

func (c *simClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	budget := &simBudget{sim: c, takenAt: c.Now()}
	budget.arm()
	c.mu.Lock()
	budget.key, c.next = c.next, simKey{}
	c.taken = append(c.taken, budget)
	c.waiting = -1
	c.mu.Unlock()
	budget.Timer = c.Fake.AfterFunc(d, f)
	return budget
}

func (c *simClock) takenUp(head contracts.CIHead, read bool) {
	c.mu.Lock()
	c.next = simKey{head: head, read: read}
	c.mu.Unlock()
}

func (c *simClock) answersWait(running int) {
	c.mu.Lock()
	c.waiting = running
	c.mu.Unlock()
	c.wake()
}

func (c *simClock) wake() {
	c.NewTimer(0).Stop()
}

func (b *simBudget) arm() {
	b.sim.mu.Lock()
	defer b.sim.mu.Unlock()
	b.sim.running[b] = true
}

func (b *simBudget) Stop() bool {
	b.sim.mu.Lock()
	stopped := b.Timer.Stop()
	b.ended = b.sim.Now()
	delete(b.sim.running, b)
	b.sim.mu.Unlock()
	if !stopped {
		b.sim.wake()
	}
	return stopped
}

func (b *simBudget) Reset(d time.Duration) bool {
	now := b.sim.Now()
	b.sim.mu.Lock()
	if b.started.IsZero() {
		b.started = now
	}
	b.sim.mu.Unlock()
	b.arm()
	return b.Timer.Reset(d)
}

func (c *simClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	bound, cancel := c.Fake.WithTimeout(ctx, d)
	c.bounds = append(c.bounds, bound)
	c.bound = bound
	return bound, cancel
}

func (c *simClock) settled(armed []time.Time) bool {
	now := c.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	open := c.bounds[:0]
	for _, bound := range c.bounds {
		if bound.Err() == nil {
			open = append(open, bound)
		}
	}
	c.bounds = open
	budgets := len(c.running)
	if c.picking > 0 {
		return len(armed) == 2*budgets+len(open)+c.picking
	}
	if c.preparing > 0 {
		if budgets != 0 || len(open) != 0 || c.preparing != len(c.sleeping) || len(armed) != len(c.sleeping)+len(c.prepareWait) {
			return false
		}
		for _, until := range c.sleeping {
			if !until.After(now) {
				return false
			}
		}
		return true
	}
	if budgets == 0 || len(armed) != 2*budgets+len(open) {
		return false
	}
	return budgets == verifyAnswerConcurrency || c.waiting == budgets || c.bound != nil && c.bound.Err() != nil
}

func (c *simClock) picks() []simPick {
	c.mu.Lock()
	defer c.mu.Unlock()
	picks := make([]simPick, len(c.taken))
	for i, budget := range c.taken {
		picks[i] = simPick{key: budget.key, at: budget.takenAt, started: budget.started, ended: budget.ended}
	}
	return picks
}

func (c *simClock) preparingCall() func() {
	if !c.preparation {
		return func() {}
	}
	c.mu.Lock()
	c.preparing++
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		c.preparing--
		c.mu.Unlock()
		c.wake()
	}
}

func (c *simClock) preparationDelay(ctx context.Context, by time.Duration) error {
	if by <= 0 {
		return ctx.Err()
	}
	if !c.preparation {
		c.Advance(by)
		return ctx.Err()
	}
	c.mu.Lock()
	timer := c.NewTimer(by)
	if c.sleeping == nil {
		c.sleeping = make(map[clock.Timer]time.Time)
	}
	c.sleeping[timer] = c.Now().Add(by)
	c.mu.Unlock()
	defer func() {
		timer.Stop()
		c.mu.Lock()
		delete(c.sleeping, timer)
		c.mu.Unlock()
		c.wake()
	}()
	select {
	case <-timer.C():
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

type simWriterClock struct {
	clock.Clock
	sim *simClock
}

func (c simWriterClock) WithTimeout(ctx context.Context, by time.Duration) (context.Context, context.CancelFunc) {
	if !c.sim.preparation || ctx.Value(simReadListing{}) != true && ctx.Value(simPlacementReads{}) != true {
		return c.Clock.WithTimeout(ctx, by)
	}
	c.sim.mu.Lock()
	bound, cancel := c.sim.Fake.WithTimeout(ctx, by)
	if c.sim.prepareWait == nil {
		c.sim.prepareWait = make(map[context.Context]bool)
	}
	c.sim.prepareWait[bound] = true
	c.sim.mu.Unlock()
	return bound, func() {
		cancel()
		c.sim.mu.Lock()
		delete(c.sim.prepareWait, bound)
		c.sim.mu.Unlock()
		c.sim.wake()
	}
}

func (c *simClock) run(t *testing.T, pass func(), moved func()) {
	t.Helper()
	c.drive(t, c.start(pass), moved)
}

func (c *simClock) start(pass func()) (returned <-chan struct{}) {
	c.mu.Lock()
	c.waiting, c.bound = -1, nil
	c.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer func() {
			close(done)
			c.wake()
		}()
		pass()
	}()
	return done
}

func (c *simClock) drive(t *testing.T, returned <-chan struct{}, moved func()) {
	t.Helper()
	for c.quiet(t, returned) {
		c.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 {
				return now, false
			}
			return armed[0], true
		})
		if moved != nil {
			moved()
		}
	}
}

func (c *simClock) quiet(t *testing.T, returned <-chan struct{}) bool {
	t.Helper()
	var ended bool
	c.AwaitArmedWhere(t, "every running verify answer waiting on the pace clock while the pass takes up no other, or the pass's return", func(armed []time.Time) bool {
		select {
		case <-returned:
			ended = true
			return true
		default:
			return c.settled(armed) && slices.EqualFunc(c.Armed(), armed, time.Time.Equal)
		}
	})
	return !ended
}

type simSend struct {
	at   time.Time
	path string
}

type simFault int

const (
	noFault simFault = iota
	hangs
	slowBadGateway
	badGateway
)

func (f simFault) String() string {
	return [...]string{"answered", "hangs past its budget", "answers 502 after 10s", "answers 502 at once"}[f]
}

type simSends struct {
	base http.RoundTripper
	sim  *simClock

	mu      sync.Mutex
	fault   func(path string, at time.Time) simFault
	faulted []simSend
}

func (s *simSends) RoundTrip(request *http.Request) (*http.Response, error) {
	at, path := s.sim.Now(), githubtest.Path(request.URL.Path)
	s.mu.Lock()
	fault := noFault
	if s.fault != nil {
		fault = s.fault(path, at)
	}
	if fault != noFault {
		s.faulted = append(s.faulted, simSend{at: at, path: path})
	}
	s.mu.Unlock()
	switch fault {
	case hangs:
		return nil, s.sim.Sleep(request.Context(), 24*time.Hour)
	case slowBadGateway:
		if err := s.sim.Sleep(request.Context(), 10*time.Second); err != nil {
			return nil, err
		}
		return badGatewayAnswer(request), nil
	case badGateway:
		return badGatewayAnswer(request), nil
	}
	return s.base.RoundTrip(request)
}

func badGatewayAnswer(request *http.Request) *http.Response {
	return &http.Response{
		StatusCode: http.StatusBadGateway,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"message":"Server Error"}`)),
		Request:    request,
	}
}

func (s *simSends) faults() []simSend {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.faulted)
}

func commitOf(path string) string {
	_, commit, _ := strings.Cut(path, "/commits/")
	sha, _, _ := strings.Cut(commit, "/")
	return sha
}

type simAnswers struct {
	clock *simClock

	mu         sync.Mutex
	asked      map[contracts.CIHead]time.Time
	readAsked  map[contracts.CIHead]time.Time
	verified   map[contracts.CIHead]time.Time
	held       map[contracts.CIHead]time.Time
	heldWait   map[contracts.CIHead]time.Duration
	read       map[contracts.CIHead]time.Time
	served     map[int][]time.Time
	holds      map[contracts.CIHead][]time.Time
	heldWrites map[contracts.CIHead][]time.Time
	listings   []time.Time
}

func (a *simAnswers) at(answers map[contracts.CIHead]time.Time, head contracts.CIHead) (time.Time, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	at, ok := answers[head]
	return at, ok
}

func (a *simAnswers) serve(process int, at time.Time) {
	a.served[process] = append(a.served[process], at)
}

type simWriter struct {
	Writer
	answers      *simAnswers
	process      int
	readRequests map[readFailureKey]contracts.CIReadRequest
	preparation  *simPreparation
}

type simPreparation struct {
	requests bool
	reads    chan struct{}
	places   chan struct{}
}

func (w simWriter) VerifyRequests(ctx context.Context) ([]contracts.CIVerifyRequest, error) {
	requests, err := w.Writer.VerifyRequests(ctx)
	if w.preparation != nil {
		w.preparation.requests = len(requests) > 0
	}
	return requests, err
}

func (w simWriter) VerifyRequest(head contracts.CIHead) (contracts.CIVerifyRequest, time.Time, bool, error) {
	request, written, held, err := w.Writer.VerifyRequest(head)
	if at, ok := w.answers.at(w.answers.asked, head); ok {
		written = at
	}
	return request, written, held, err
}

type simReadListing struct{}

type simPlacementReads struct{}

func (w simWriter) ReadRequests(ctx context.Context) ([]contracts.CIReadRequest, error) {
	defer w.answers.clock.preparingCall()()
	if w.preparation != nil {
		close(w.preparation.reads)
	}
	if w.preparation != nil && w.preparation.requests {
		_, _ = testwait.Within(w.preparation.places, 250*time.Millisecond)
	}
	reads, err := w.Writer.ReadRequests(context.WithValue(ctx, simReadListing{}, true))
	now := w.answers.clock.Now()
	w.answers.mu.Lock()
	defer w.answers.mu.Unlock()
	w.answers.listings = append(w.answers.listings, now)
	for i := range reads {
		original := reads[i]
		if at, ok := w.answers.readAsked[reads[i].Head]; ok {
			reads[i].Created = at
		}
		w.readRequests[readFailureIdentity(reads[i])] = original
	}
	return reads, err
}

func (w simWriter) VerifyPlaces(ctx context.Context, requests []contracts.CIVerifyRequest) ([]cirecord.VerifyPlace, error) {
	defer w.answers.clock.preparingCall()()
	if w.preparation != nil {
		close(w.preparation.places)
		<-w.preparation.reads
	}
	places, err := w.Writer.VerifyPlaces(context.WithValue(ctx, simPlacementReads{}, true), requests)
	w.answers.mu.Lock()
	defer w.answers.mu.Unlock()
	for i, request := range requests {
		if at, ok := w.answers.asked[request.Head]; ok {
			places[i].Written = at
		}
	}
	return places, err
}

func (w simWriter) MarkVerified(ctx context.Context, head contracts.CIHead, revision uint64, stream int64) (bool, error) {
	changed, err := w.Writer.MarkVerified(ctx, head, revision, stream)
	if err == nil {
		now := w.answers.clock.Now()
		w.answers.mu.Lock()
		if _, answered := w.answers.verified[head]; !answered {
			w.answers.verified[head] = now
		}
		w.answers.serve(w.process, now)
		w.answers.mu.Unlock()
	}
	return changed, err
}

func (w simWriter) MarkHeld(ctx context.Context, head contracts.CIHead, revision uint64, stream int64) (bool, error) {
	called := w.answers.clock.Now()
	w.answers.mu.Lock()
	w.answers.heldWrites[head] = append(w.answers.heldWrites[head], called)
	w.answers.mu.Unlock()
	marked, err := w.Writer.MarkHeld(ctx, head, revision, stream)
	if err == nil && marked {
		now := w.answers.clock.Now()
		w.answers.mu.Lock()
		look, held := w.answers.held[head]
		if !held {
			look = w.answers.asked[head]
		}
		w.answers.heldWait[head] = max(w.answers.heldWait[head], now.Sub(look))
		w.answers.held[head] = now
		w.answers.holds[head] = append(w.answers.holds[head], now)
		w.answers.serve(w.process, now)
		w.answers.mu.Unlock()
	}
	return marked, err
}

func (w simWriter) DoneReading(ctx context.Context, request contracts.CIReadRequest) error {
	w.answers.mu.Lock()
	original, captured := w.readRequests[readFailureIdentity(request)]
	w.answers.mu.Unlock()
	if !captured {
		return fmt.Errorf("the simulated writer did not capture read request %+v", request)
	}
	err := w.Writer.DoneReading(ctx, original)
	if err == nil {
		now := w.answers.clock.Now()
		w.answers.mu.Lock()
		if _, answered := w.answers.read[request.Head]; !answered {
			w.answers.read[request.Head] = now
		}
		w.answers.serve(w.process, now)
		w.answers.mu.Unlock()
	}
	return err
}

type simKind int

const (
	openKind simKind = iota
	openHeldKind
	closedKind
	closedHeldKind
	readKind
	simKinds
)

func (k simKind) String() string {
	return [...]string{"open head not held", "open head held", "closed head not held", "closed head held", "read"}[k]
}

type simRequest struct {
	kind     simKind
	pull     fakePull
	head     contracts.CIHead
	revision uint64
	written  time.Time
}

type simArrival struct {
	next    time.Time
	every   time.Duration
	write   func(at time.Time)
	written int
}

type verifySim struct {
	t                *testing.T
	h                *harness
	clock            *simClock
	gitHub           *fakeGitHubLatency
	gitHubAt         string
	sends            *simSends
	answers          *simAnswers
	processes        []*Reconciler
	kv               nats.KeyValue
	turn             int
	lead             int
	start            time.Time
	arrivals         []*simArrival
	arrivalsUntil    time.Time
	unlisted         map[*Reconciler]simRequest
	tested           []simRequest
	stream           int64
	passes           []time.Time
	passProcess      []int
	readWatches      atomic.Int64
	readListingDelay time.Duration
	readMetadata     atomic.Int64
	readBarriers     atomic.Int64
	placementDelay   time.Duration
	placementReads   atomic.Int64

	readListingFailure error
	storage            *simStorage
	placementFailure   error
	recordFirst        bool
}

type slowReadWatches struct {
	jetstream.KeyValue
	clock  *clocktest.Fake
	by     time.Duration
	opened *atomic.Int64
}

func (k slowReadWatches) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	if strings.HasPrefix(keys, "read.") {
		k.opened.Add(1)
		k.clock.Advance(k.by)
	}
	return k.KeyValue.Watch(ctx, keys, opts...)
}

type simSlowReadListing struct {
	nats.KeyValue
	kv  envoybustest.KeyValue
	sim *verifySim
}

func (k simSlowReadListing) LastRevisionFromLeader(ctx context.Context, keys string) (uint64, error) {
	if ctx.Value(simReadListing{}) == true {
		k.sim.readBarriers.Add(1)
		if err := k.sim.clock.preparationDelay(ctx, k.sim.readListingDelay); err != nil {
			return 0, err
		}
	}
	if ctx.Value(simReadListing{}) == true && k.sim.readListingFailure != nil {
		return 0, k.sim.readListingFailure
	}
	return k.kv.LastRevisionFromLeader(ctx, keys)
}

func (k simSlowReadListing) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	if ctx.Value(simPlacementReads{}) == true {
		k.sim.placementReads.Add(1)
		if err := k.sim.clock.preparationDelay(ctx, k.sim.placementDelay); err != nil {
			return nil, err
		}
	}
	if ctx.Value(simPlacementReads{}) == true && k.sim.placementFailure != nil {
		return nil, k.sim.placementFailure
	}
	return k.kv.NewestFromLeader(ctx, key)
}

type simSlowPlacementReads struct {
	jetstream.KeyValue
	sim *verifySim
}

func (k simSlowPlacementReads) Get(ctx context.Context, key string) (jetstream.KeyValueEntry, error) {
	if ctx.Value(simPlacementReads{}) == true {
		k.sim.placementReads.Add(1)
		if err := k.sim.clock.preparationDelay(ctx, k.sim.placementDelay); err != nil {
			return nil, err
		}
	}
	if ctx.Value(simPlacementReads{}) == true && k.sim.placementFailure != nil {
		return nil, k.sim.placementFailure
	}
	return k.KeyValue.Get(ctx, key)
}

type slowReadStreamStates struct {
	jetstream.JetStream
	sim *verifySim
}

func (s slowReadStreamStates) Stream(ctx context.Context, name string) (jetstream.Stream, error) {
	if ctx.Value(simReadListing{}) == true {
		s.sim.readMetadata.Add(1)
		if err := s.sim.clock.preparationDelay(ctx, s.sim.readListingDelay); err != nil {
			return nil, err
		}
	}
	return s.JetStream.Stream(ctx, name)
}

func (s *verifySim) openWriter(readWatchOpens time.Duration) func() (Writer, error) {
	h := s.h
	requests := cirecord.NewVerifyWatch(logging.New("writer"))
	h.t.Cleanup(func() { requests.End(h.natsGiveUp) })
	writerClock := clocktest.TimeoutsAtGiveUp(h.t, clocktest.WithNow(clock.Real(), s.clock.Now))
	options := []cirecord.WriterOption{cirecord.WithWriterClock(simWriterClock{Clock: writerClock, sim: s.clock})}
	options = append(options, bucketWrappedBy(h.t, func(kv envoybustest.KeyValue) envoybustest.KeyValue {
		if s.storage != nil {
			legacy := simStorageLegacy{KeyValue: kv.Legacy(), kv: kv, storage: s.storage}
			watch := simStorageWatch{KeyValue: kv.WatchHandle(), storage: s.storage}
			streams := simStorageStreams{JetStream: kv.Streams(), storage: s.storage}
			return envoybustest.NewKeyValue(legacy, watch, streams)
		}
		if readWatchOpens == 0 && s.readListingDelay == 0 && s.placementDelay == 0 && s.readListingFailure == nil && s.placementFailure == nil {
			return kv
		}
		legacy, watch, streams := kv.Legacy(), kv.WatchHandle(), kv.Streams()
		if readWatchOpens > 0 {
			watch = slowReadWatches{KeyValue: watch, clock: s.clock.Fake, by: readWatchOpens, opened: &s.readWatches}
		}
		if s.placementDelay > 0 || s.placementFailure != nil {
			watch = simSlowPlacementReads{KeyValue: watch, sim: s}
		}
		if s.readListingDelay > 0 || s.placementDelay > 0 || s.readListingFailure != nil || s.placementFailure != nil {
			legacy = simSlowReadListing{KeyValue: legacy, kv: kv, sim: s}
		}
		if s.readListingDelay > 0 {
			streams = slowReadStreamStates{JetStream: streams, sim: s}
		}
		return envoybustest.NewKeyValue(legacy, watch, streams)
	}))
	return func() (Writer, error) {
		if s.storage != nil && s.storage.active.Load() {
			for range 2 {
				s.storage.advance("bind lookup")
			}
		}
		writer, err := cirecord.OpenWriter(h.bus.Connection(), h.bus.JS(), logging.New("writer"), requests, options...)
		if err != nil {
			return nil, err
		}
		return writer, nil
	}
}

func newVerifySim(t *testing.T, processes int) *verifySim {
	t.Helper()
	return newVerifySimWhereAReadWatchOpensIn(t, processes, 0)
}

func newVerifySimWhereAReadWatchOpensIn(t *testing.T, processes int, readWatchOpens time.Duration) *verifySim {
	t.Helper()
	h := newVerifyHarness(t, verdictAppID)
	h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"})
	sim := &simClock{Fake: clocktest.New(harnessStart), running: map[*simBudget]bool{}, waiting: -1}
	server := githubtest.Serve(t, githubtest.Spec{Handle: h.github.serve})
	gitHub := &fakeGitHubLatency{base: inProcess{handler: server.Config.Handler}, clock: sim.Fake, paths: map[string]bool{}}
	s := &verifySim{
		t:        t,
		h:        h,
		clock:    sim,
		gitHub:   gitHub,
		gitHubAt: server.URL,
		sends:    &simSends{base: gitHub, sim: sim},
		answers: &simAnswers{clock: sim, asked: map[contracts.CIHead]time.Time{}, readAsked: map[contracts.CIHead]time.Time{},
			verified: map[contracts.CIHead]time.Time{}, held: map[contracts.CIHead]time.Time{}, heldWait: map[contracts.CIHead]time.Duration{},
			read: map[contracts.CIHead]time.Time{}, served: map[int][]time.Time{}, holds: map[contracts.CIHead][]time.Time{},
			heldWrites: map[contracts.CIHead][]time.Time{}},
		kv:       h.ciBucket(),
		stream:   h.ciStreamInfo().Created.UnixNano(),
		start:    sim.Now(),
		unlisted: map[*Reconciler]simRequest{},
	}
	callers, err := h.pool.Leases()
	if err != nil {
		t.Fatalf("the lease pool: %v", err)
	}
	for i := range processes {
		r := h.reconciler
		if i > 0 {
			r = h.replica()
		}
		leases, err := callers.For(fmt.Sprintf("CI verify simulated process %d", i))
		if err != nil {
			t.Fatalf("reserve process %d's caller of the lease pool: %v", i, err)
		}
		open := s.openWriter(readWatchOpens)
		r.Open = func() (Writer, error) {
			writer, err := open()
			if err != nil {
				return nil, err
			}
			var preparation *simPreparation
			if sim.preparation {
				preparation = &simPreparation{reads: make(chan struct{}), places: make(chan struct{})}
			}
			return simWriter{
				Writer: writer, answers: s.answers, process: i,
				readRequests: map[readFailureKey]contracts.CIReadRequest{},
				preparation:  preparation,
			}, nil
		}
		r.GitHub = h.github.clientAt(server.URL, nil, githubapp.WithHTTPClient(&http.Client{Transport: s.sends}))
		r.VerifyLeases, r.Limits = leases, nil
		r.passClock, r.now, r.VerifyPace = sim, sim.Now, VerifyRequestPace
		setBeforeAnswerWait(t, r, sim.answersWait)
		setAfterTakenUp(t, r, sim.takenUp)
		s.processes = append(s.processes, r)
	}
	return s
}

type inProcess struct {
	handler http.Handler
}

func (p inProcess) RoundTrip(request *http.Request) (*http.Response, error) {
	recorder := httptest.NewRecorder()
	p.handler.ServeHTTP(recorder, request)
	response := recorder.Result()
	response.Request = request
	return response, nil
}

func (s *verifySim) timed(pull fakePull) {
	s.gitHub.time(runsOf(pull), suitesOf(pull), "/repos/"+gitHubRepository+"/commits/"+pull.sha+"/status")
}

func (s *verifySim) row(pull fakePull, state string) {
	if state != "open" {
		s.h.seedHead(gitHubRepository, pull.number, pull.sha, state, longAgo)
	}
}

func (s *verifySim) hold(pull fakePull, state string) {
	s.row(pull, state)
	s.h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, pull.number, "ci-ok", "completed", "success", "2026-12-01T00:05:00Z"))
	suite := atHead(gitHubRepository, pull.sha, checkSuite(pull.number, "in_progress", "", otherApp, "2026-12-01T00:05:01Z"))
	suite["latest_check_runs_count"] = 1
	s.h.github.setCheckSuites(gitHubRepository, pull.sha, suite)
	s.timed(pull)
}

func (s *verifySim) settle(pull fakePull, state string) {
	s.row(pull, state)
	s.h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, pull.number, "ci-ok", "completed", "success", "2026-12-01T00:05:00Z"))
	s.h.github.setCheckSuites(gitHubRepository, pull.sha)
	s.timed(pull)
}

func (s *verifySim) askAt(at time.Time, kind simKind, pulls ...fakePull) []simRequest {
	s.t.Helper()
	asked := make([]simRequest, len(pulls))
	for i, pull := range pulls {
		head := ciHeadOf(pull)
		if s.recordFirst {
			s.h.putRecordAt(gitHubOwner, gitHubName, pull, s.claimedRecord(pull, at))
		}
		s.answers.mu.Lock()
		s.answers.asked[head] = at
		s.answers.mu.Unlock()
		asked[i] = simRequest{kind: kind, pull: pull, head: head, revision: s.h.mustPutVerifyRequest(s.kv, head, 1), written: at}
	}
	if len(asked) > 0 {
		for _, r := range s.processes {
			s.unlisted[r] = asked[len(asked)-1]
		}
	}
	s.tested = append(s.tested, asked...)
	return asked
}

func (s *verifySim) claimedRecord(pull fakePull, at time.Time) cirecord.State {
	s.t.Helper()
	const completed = "2026-12-01T00:05:00Z"
	raw, err := json.Marshal(map[string]any{
		"name": "ci-ok", "check_run_id": pull.number, "url": fmt.Sprintf("https://github.com/%s/runs/%d", gitHubRepository, pull.number),
		"status": "completed", "conclusion": "success", "observed_at": completed, "app_id": strconv.Itoa(otherApp), "suite_id": "900",
		"started_at": completed, "completed_at": completed,
	})
	if err != nil {
		s.t.Fatalf("encode the check run of #%d: %v", pull.number, err)
	}
	var check cirecord.Check
	if err := json.Unmarshal(raw, &check); err != nil {
		s.t.Fatalf("decode the check run of #%d: %v", pull.number, err)
	}
	quiet := at.Add(-listenerDebounce).UnixMilli()
	st := cirecord.State{Checks: map[string]cirecord.Check{"ci-ok": check}, Suites: map[string]cirecord.Suite{}, Generation: 1,
		LastEventAt: quiet, Webhook: true, WebhookAt: quiet}
	st.Claim = &cirecord.SettlementClaim{ID: fmt.Sprintf("claim-%d", pull.number), Hash: st.Hash(), Generation: st.Generation, ClaimedAt: at.UnixMilli(), Verify: true}
	return st
}

func (s *verifySim) ask(kind simKind, pulls ...fakePull) []simRequest {
	s.t.Helper()
	return s.askAt(s.clock.Now(), kind, pulls...)
}

func (s *verifySim) askReadsAt(at time.Time, pulls ...fakePull) []simRequest {
	s.t.Helper()
	asked := make([]simRequest, len(pulls))
	for i, pull := range pulls {
		head := ciHeadOf(pull)
		s.answers.mu.Lock()
		s.answers.readAsked[head] = at
		s.answers.mu.Unlock()
		s.h.writeReadRequest(pull)
		entry, err := s.kv.Get(readRequestKey(head))
		if err != nil {
			s.t.Fatalf("read the request just written for #%d: %v", pull.number, err)
		}
		asked[i] = simRequest{kind: readKind, pull: pull, head: head, revision: entry.Revision(), written: at}
	}
	s.tested = append(s.tested, asked...)
	return asked
}

func (s *verifySim) quietHeads(first int64, count int) []simRequest {
	s.t.Helper()
	quiet := make([]fakePull, count)
	for i := range quiet {
		quiet[i] = head(first + int64(i))
		s.settle(quiet[i], "open")
	}
	return s.askReadsAt(s.clock.Now(), quiet...)
}

func (s *verifySim) opened(first int64, count int, state string, kind simKind) []simRequest {
	s.t.Helper()
	pulls := make([]fakePull, count)
	for i := range pulls {
		pulls[i] = head(first + int64(i))
		s.settle(pulls[i], state)
	}
	return s.ask(kind, pulls...)
}

func (s *verifySim) heldThroughout(first int64, count int, state string, kind simKind) []simRequest {
	s.t.Helper()
	pulls := make([]fakePull, count)
	for i := range pulls {
		pulls[i] = head(first + int64(i))
		s.hold(pulls[i], state)
	}
	return s.ask(kind, pulls...)
}

func (s *verifySim) arriving(first int64, perMinute int) *simArrival {
	every := time.Minute / time.Duration(perMinute)
	next := first
	arrival := &simArrival{next: s.clock.Now(), every: every, write: func(at time.Time) {
		pull := head(next)
		next++
		s.settle(pull, "open")
		s.askAt(at, openKind, pull)
	}}
	s.arrivals = append(s.arrivals, arrival)
	return arrival
}

func (s *verifySim) arrive() {
	now := s.clock.Now()
	for _, arrival := range s.arrivals {
		for ; !arrival.next.After(now) && (s.arrivalsUntil.IsZero() || arrival.next.Before(s.arrivalsUntil)); arrival.next = arrival.next.Add(arrival.every) {
			arrival.write(arrival.next)
			arrival.written++
		}
	}
}

func (s *verifySim) listedBy(r *Reconciler) {
	s.t.Helper()
	newest, unlisted := s.unlisted[r]
	if !unlisted {
		return
	}
	testwait.Until(s.t, fmt.Sprintf("a listing by the process about to take the lease that holds the verify request of %s at revision %d, or its answer", newest.head.SHA, newest.revision), func() (bool, bool) {
		if _, answered := s.answers.at(s.answers.verified, newest.head); answered {
			return true, true
		}
		writer, err := r.Open()
		if err != nil {
			return false, false
		}
		requests, err := writer.VerifyRequests(s.h.ctx)
		return false, err == nil && slices.ContainsFunc(requests, func(request contracts.CIVerifyRequest) bool {
			return request.Head == newest.head && request.Revision >= newest.revision
		})
	})
	delete(s.unlisted, r)
}

func (s *verifySim) pass() {
	s.t.Helper()
	s.passOf((s.turn + s.lead) % len(s.processes))
}

func (s *verifySim) passOf(process int) {
	s.t.Helper()
	r := s.processes[process]
	s.turn++
	s.arrive()
	s.listedBy(r)
	if s.storage != nil {
		s.storage.beginPass()
	}
	started := s.clock.Now()
	s.passes = append(s.passes, started)
	s.passProcess = append(s.passProcess, process)
	var next time.Time
	s.clock.run(s.t, func() { next = r.Verify(s.h.ctx) }, s.arrive)
	if s.storage != nil {
		s.storage.active.Store(false)
	}
	if floor := started.Add(VerifyInterval); next.Before(floor) {
		next = floor
	}
	if s.clock.Now().Before(next) {
		s.clock.Set(next)
	}
}

func (s *verifySim) waitOf(request simRequest, now time.Time) (wait time.Duration, answered bool) {
	a := s.answers
	a.mu.Lock()
	defer a.mu.Unlock()
	if request.kind == readKind {
		at, answered := a.read[request.head]
		if !answered {
			at = now
		}
		return at.Sub(request.written), answered
	}
	look, held := a.held[request.head]
	if !held {
		look = request.written
	}
	at, answered := a.verified[request.head]
	if !answered {
		at = now
	}
	return max(a.heldWait[request.head], at.Sub(look)), answered
}

func (s *verifySim) withinTheBound(requests []simRequest) (left int) {
	s.t.Helper()
	now := s.clock.Now()
	for _, request := range requests {
		wait, answered := s.waitOf(request, now)
		if !answered {
			left++
		}
		if wait <= listenerEpisode {
			continue
		}
		state, from := "was answered", "its write"
		if !answered {
			state = "had no answer"
		}
		if _, held := s.answers.at(s.answers.held, request.head); held {
			from = "a held answer"
		}
		s.t.Fatalf("the request of the %s #%d %s %v after %s, past the listener's %v, %v into the simulation after %d passes; GitHub held %d requests in flight at most",
			request.kind, request.pull.number, state, wait, from, listenerEpisode, now.Sub(s.start), s.turn, s.mostInFlight())
	}
	return left
}

func (s *verifySim) untilAnswered(requests []simRequest, between func()) {
	s.t.Helper()
	for s.withinTheBound(requests) > 0 {
		s.pass()
		if between != nil {
			between()
		}
	}
	s.withinTheBound(requests)
}

func (s *verifySim) longestWaits() {
	s.t.Helper()
	now := s.clock.Now()
	var longest [simKinds]time.Duration
	var whose [simKinds]int64
	var counted [simKinds]int
	for _, request := range s.tested {
		wait, _ := s.waitOf(request, now)
		counted[request.kind]++
		if wait > longest[request.kind] {
			longest[request.kind], whose[request.kind] = wait, request.pull.number
		}
	}
	var lines []string
	for kind := range simKinds {
		if counted[kind] > 0 {
			lines = append(lines, fmt.Sprintf("%d requests of a %s, longest %v (#%d)", counted[kind], kind, longest[kind], whose[kind]))
		}
	}
	s.t.Logf("after %v on the pace clock and %d passes, each kind's longest wait from a write or a held answer: %s",
		now.Sub(s.start), s.turn, strings.Join(lines, "; "))
}

func (s *verifySim) mostInFlight() int {
	_, most := s.gitHub.requests()
	return most
}

func (s *verifySim) verifiedRecord(request simRequest) {
	s.t.Helper()
	if state := s.h.stateAt(gitHubRepository, request.pull.number, request.pull.sha); state == nil || state.VerifiedRev != request.revision || state.VerifiedStream != s.stream {
		s.t.Fatalf("the record of #%d is %+v, want VerifiedRev %d and VerifiedStream %d, its request's revision and stream", request.pull.number, state, request.revision, s.stream)
	}
}

func TestASettledHeadBehindPersistentHoldsIsAnsweredWhileTheLeaseAlternates(t *testing.T) {
	t.Parallel()
	s := newVerifySim(t, 2)
	s.heldThroughout(3000, persistentHolds, "open", openHeldKind)
	request := s.opened(3999, 1, "open", openKind)
	s.untilAnswered(request, nil)
	s.verifiedRecord(request[0])
	wait, _ := s.waitOf(request[0], s.clock.Now())
	t.Logf("the settled open head's request, behind %d persistently held open heads with two processes taking the lease in turn, was answered %v after its write, in pass %d", persistentHolds, wait, s.turn)
}

func TestAClosedHeadBehindPersistentHoldsIsAnsweredWhileTheLeaseAlternates(t *testing.T) {
	t.Parallel()
	s := newVerifySim(t, 2)
	held := s.heldThroughout(3000, persistentHolds, "open", openHeldKind)
	for unheld := held; len(unheld) > 0; {
		s.passOf(0)
		unheld = slices.DeleteFunc(unheld, func(request simRequest) bool {
			_, answered := s.answers.at(s.answers.held, request.head)
			return answered
		})
	}
	s.answers.mu.Lock()
	holder := len(s.answers.served[0])
	s.answers.mu.Unlock()
	request := s.opened(3999, 1, "closed", closedKind)
	written := s.turn
	s.lead = 1 - s.turn%2
	s.untilAnswered(request, nil)
	s.verifiedRecord(request[0])
	s.answers.mu.Lock()
	var after [2]int
	for process := range after {
		for _, at := range s.answers.served[process] {
			if !at.Before(request[0].written) {
				after[process]++
			}
		}
	}
	s.answers.mu.Unlock()
	if after[0] == 0 || after[1] == 0 {
		t.Fatalf("while the closed head's request waited, the process that held the %d open heads wrote %d answers and the other process %d; want both to serve", persistentHolds, after[0], after[1])
	}
	wait, _ := s.waitOf(request[0], s.clock.Now())
	t.Logf("one process held the %d open heads in %d passes and %d answers; the closed head's request, written then, behind those heads for the other process, was answered %v after its write, in pass %d, the processes writing %d and %d answers meanwhile",
		persistentHolds, written, holder, wait, s.turn, after[0], after[1])
}

func TestAHeldHeadThatSettlesBehindABacklogIsAnsweredWithinTenMinutes(t *testing.T) {
	t.Parallel()
	const (
		otherHolds    = 10
		backlog       = 450
		ahead         = 300
		writtenMinute = 63
	)
	s := newVerifySim(t, 1)
	held := s.heldThroughout(4000, otherHolds, "open", openHeldKind)
	settling := s.heldThroughout(4100, 1, "open", openHeldKind)
	waiting := s.opened(5000, backlog, "open", openKind)
	s.arriving(7000, writtenMinute)
	request := settling[0]
	var heldAt, retryAt time.Time
	between := func() {
		if heldAt.IsZero() {
			at, heldOnce := s.answers.at(s.answers.held, request.head)
			if !heldOnce {
				return
			}
			heldAt, retryAt = at, at.Add(verifyRetry)
			s.h.github.setCheckSuites(gitHubRepository, request.pull.sha,
				atHead(gitHubRepository, request.pull.sha, checkSuite(request.pull.number, "completed", "success", otherApp, "2026-12-01T00:06:00Z")))
		}
		if retryAt.IsZero() || s.clock.Now().Before(retryAt) {
			return
		}
		before, atPassEnd := 0, 0
		for _, other := range waiting {
			if !other.written.Before(heldAt) {
				continue
			}
			answeredAt, answered := s.answers.at(s.answers.verified, other.head)
			if !answered || answeredAt.After(retryAt) {
				before++
			}
			if !answered {
				atPassEnd++
			}
		}
		t.Logf("at the held-answer + %v checkpoint, %d older non-held requests waited; at the pass-end observation %v later, %d waited", verifyRetry, before, s.clock.Now().Sub(retryAt), atPassEnd)
		if before < ahead {
			t.Fatalf("at the held-answer + %v checkpoint, %d older non-held requests waited; the state needs at least %d", verifyRetry, before, ahead)
		}
		retryAt = time.Time{}
	}
	s.untilAnswered(settling, between)
	s.verifiedRecord(request)
	wait, _ := s.waitOf(request, s.clock.Now())
	t.Logf("the head held once whose CI then settled, beside %d other heads held throughout and behind %d requests not held with %d more a minute, was answered %v after its last held answer, in pass %d",
		otherHolds, backlog, writtenMinute, wait, s.turn)
	for _, other := range held {
		if _, answered := s.answers.at(s.answers.verified, other.head); answered {
			t.Fatalf("#%d, which GitHub holds throughout, was answered as settled", other.pull.number)
		}
	}
}

func TestAReadBacklogIsAnsweredByMoreThanOnePlace(t *testing.T) {
	t.Parallel()
	s := newVerifySim(t, 1)
	reads := s.quietHeads(8000, 360)
	s.untilAnswered(reads, nil)
	if most := s.mostInFlight(); most < 2 {
		t.Fatalf("the %d read requests were answered with at most %d request to GitHub in flight at once, want more than one place answering them", len(reads), most)
	}
	s.longestWaits()
	t.Logf("the read requests were answered with up to %d requests to GitHub in flight at once", s.mostInFlight())
}

func TestAReadBacklogBesideAnOpenBacklogIsAnsweredWithinTenMinutes(t *testing.T) {
	t.Parallel()
	s := newVerifySim(t, 1)
	s.opened(5000, 300, "open", openKind)
	s.arriving(7000, 63)
	reads := s.quietHeads(8000, 360)
	s.untilAnswered(reads, nil)
	s.longestWaits()
}

func TestAReadBurstJustAfterAnEmptyListingIsAnsweredWithinTenMinutes(t *testing.T) {
	t.Parallel()
	newVerifySim(t, 1).answerAReadBurstJustAfterAnEmptyListing()
}

func TestAReadBurstJustAfterAnEmptyListingIsAnsweredWithinTenMinutesWhenOpeningAReadWatchTakesFourSeconds(t *testing.T) {
	t.Parallel()
	s := newVerifySimWhereAReadWatchOpensIn(t, 1, 4*time.Second)
	s.answerAReadBurstJustAfterAnEmptyListing()
	if opened := s.readWatches.Load(); opened == 0 {
		t.Fatal("no watch of the read requests was opened through the handle that takes four seconds to open one")
	}
}

func TestAReadBurstJustAfterAnEmptyListingIsAnsweredWithinTenMinutesWhenEveryReadListingCallTakesASecond(t *testing.T) {
	t.Parallel()
	s := newVerifySim(t, 1)
	s.readListingDelay = time.Second
	s.answerAReadBurstJustAfterAnEmptyListing()
	if barriers, metadata := s.readBarriers.Load(), s.readMetadata.Load(); barriers < int64(s.turn) || metadata < int64(s.turn) {
		t.Fatalf("%d passes delayed %d leader barriers and %d stream metadata reads, want both recurring paths delayed on every listing", s.turn, barriers, metadata)
	}
	if failed := len(s.h.lines("ci verify did not list the read requests")); failed != 0 {
		t.Fatalf("%d read listings failed, want successful one-second remote reads within the listing's four-second bound", failed)
	}
}

func TestAReadBurstBesideYoungerVerifiesIsAnsweredWithinTenMinutesWithHealthyPreparation(t *testing.T) {
	t.Parallel()
	const (
		readHeads    = 831
		verifyHeads  = 76
		listingCall  = 1500 * time.Millisecond
		placementGet = 50 * time.Millisecond
	)
	s := newVerifySim(t, 1)
	s.clock.preparation = true
	s.readListingDelay, s.placementDelay = listingCall, placementGet
	if _, _, err := s.processes[0].GitHub.RepositoryTokenWithStatuses(s.h.ctx, gitHubOwner, gitHubName); err != nil {
		t.Fatalf("mint the installation token and cache its status permission: %v", err)
	}
	s.pass()
	if len(s.answers.listings) != 1 {
		t.Fatalf("the first pass listed the read requests %d times, want one empty snapshot", len(s.answers.listings))
	}
	reads := s.quietHeads(30000, readHeads)
	s.clock.Advance(time.Millisecond)
	s.recordFirst = true
	younger := s.opened(40000, verifyHeads, "open", openKind)
	for _, request := range younger {
		if request.revision <= reads[len(reads)-1].revision || !request.written.After(reads[len(reads)-1].written) {
			t.Fatalf("verify request %+v is not younger than the complete read snapshot's last request %+v", request, reads[len(reads)-1])
		}
	}
	for s.unanswered(reads) > 0 {
		if s.turn == 32 {
			t.Fatalf("%d reads remain after %d passes", s.unanswered(reads), s.turn)
		}
		s.pass()
	}
	picks := s.clock.picks()
	if len(picks) < len(reads) {
		t.Fatalf("%d read requests were answered after only %d admissions", len(reads), len(picks))
	}
	for i, request := range reads {
		if pick := picks[i]; !pick.key.read || pick.key.head != request.head {
			t.Fatalf("admission %d took %+v, want the older read request %+v at revision %d", i, pick.key, request.head, request.revision)
		}
		for _, path := range []string{runsOf(request.pull), suitesOf(request.pull), "/repos/" + gitHubRepository + "/commits/" + request.pull.sha + "/status"} {
			if calls := s.h.github.countPath(path); calls != 1 {
				t.Fatalf("the current read head #%d used %d GETs of %s, want one", request.pull.number, calls, path)
			}
		}
		if _, err := s.kv.Get(readRequestKey(request.head)); err != nats.ErrKeyNotFound {
			t.Fatalf("the answered read request of #%d remains in the bucket: %v", request.pull.number, err)
		}
	}
	passes := int64(s.turn - 1)
	if barriers, metadata := s.readBarriers.Load(), s.readMetadata.Load(); barriers != int64(s.turn) || metadata != int64(s.turn) {
		t.Fatalf("%d passes delayed %d read barriers and %d metadata calls, want one of each per pass", s.turn, barriers, metadata)
	}
	if gets := s.placementReads.Load(); gets != verifyHeads*passes {
		t.Fatalf("%d answering passes refreshed %d placements, want all %d younger current requests on each pass", passes, gets, verifyHeads)
	}
	for _, message := range []string{
		"ci verify did not list the read requests",
		"ci verify did not read where each of its requests stands; it places those it did not read by what it knew of them",
	} {
		if failed := len(s.h.lines(message)); failed != 0 {
			t.Fatalf("%d preparation batches failed: %s", failed, message)
		}
	}
	var longest time.Duration
	var last simRequest
	for _, request := range reads {
		wait, _ := s.waitOf(request, s.clock.Now())
		if wait > longest {
			longest, last = wait, request
		}
	}
	s.longestWaits()
	t.Logf("%d old distinct read requests used three %v GETs each; %d younger verify placements took %v each and each read listing made two %v calls; the oldest workload ahead of the last read was %d GETs",
		readHeads, gitHubLatency, verifyHeads, placementGet, listingCall, 3*(readHeads-1))
	if longest > listenerEpisode {
		t.Fatalf("read request #%d was answered %v after its write, past %v, with only %d older GETs and no older verify work; %d answering passes paid healthy preparation",
			last.pull.number, longest, listenerEpisode, 3*(readHeads-1), passes)
	}
}

func (s *verifySim) answerAReadBurstJustAfterAnEmptyListing() {
	s.t.Helper()
	for process, r := range s.processes {
		if _, _, err := r.GitHub.RepositoryTokenWithStatuses(s.h.ctx, gitHubOwner, gitHubName); err != nil {
			s.t.Fatalf("mint the installation token process %d's answers share: %v", process, err)
		}
	}
	s.pass()
	if len(s.answers.listings) != 1 {
		s.t.Fatalf("the first pass listed the read requests %d times, want one empty listing", len(s.answers.listings))
	}
	reads := s.quietHeads(30000, 831)
	s.untilAnswered(reads, nil)
	if calls := s.h.github.byRoute(); calls[checkRunsRoute] != 831 || calls[checkSuitesRoute] != 831 || calls[statusRoute] != 831 {
		s.t.Fatalf("the 831 current heads used %d check-run, %d check-suite and %d status GETs, want one of each per head", calls[checkRunsRoute], calls[checkSuitesRoute], calls[statusRoute])
	}
	s.longestWaits()
}

func (s *verifySim) arrivalsOver(window time.Duration, between func()) {
	s.t.Helper()
	s.arrivalsUntil = s.start.Add(window)
	var last time.Time
	for s.clock.Now().Before(s.arrivalsUntil) || s.owed() > 0 || s.clock.Now().Before(last) {
		s.pass()
		s.withinTheBound(s.tested)
		if between != nil {
			between()
		}
		if last.IsZero() && !s.clock.Now().Before(s.arrivalsUntil) {
			for _, request := range s.tested {
				if deadline := request.written.Add(listenerEpisode); deadline.After(last) {
					last = deadline
				}
			}
		}
	}
	s.longestWaits()
	for _, request := range s.tested {
		if request.kind == openKind || request.kind == closedKind {
			s.verifiedRecord(request)
		}
	}
}

func (s *verifySim) owed() int {
	owed := 0
	for _, request := range s.tested {
		if request.kind == openHeldKind || request.kind == closedHeldKind {
			continue
		}
		if _, answered := s.waitOf(request, s.clock.Now()); !answered {
			owed++
		}
	}
	return owed
}

func TestEveryRequestIsAnsweredWithinItsBoundOverThirtyMinutesWithEveryKindWaiting(t *testing.T) {
	t.Parallel()
	s := newVerifySim(t, 2)
	s.recordFirst = true
	s.heldThroughout(10000, 10, "open", openHeldKind)
	s.heldThroughout(11000, 10, "closed", closedHeldKind)
	s.opened(12000, 100, "closed", closedKind)
	s.opened(13000, 150, "open", openKind)
	s.quietHeads(30000, 360)
	arrived := s.arriving(20000, 30)
	s.arrivalsOver(30*time.Minute, nil)
	if arrived.written != 900 {
		t.Fatalf("thirty arrivals a minute wrote %d requests in the thirty minutes, want 900", arrived.written)
	}
}

func TestEveryRequestIsAnsweredWithinItsBoundOverTenMinutesBehindHeldOpenHeads(t *testing.T) {
	t.Parallel()
	s := newVerifySim(t, 2)
	s.recordFirst = true
	s.heldThroughout(10000, 40, "open", openHeldKind)
	s.opened(13000, 450, "open", openKind)
	s.arriving(20000, 63)
	s.arrivalsOver(10*time.Minute, nil)
}

type simFaulty struct {
	request simRequest
	fault   simFault
	always  bool
}

func (s *verifySim) faulty(first int64, count int, read bool, fault simFault, always bool) []simFaulty {
	s.t.Helper()
	var requests []simRequest
	if read {
		requests = s.quietHeads(first, count)
	} else {
		requests = s.opened(first, count, "open", openKind)
	}
	faulty := make([]simFaulty, len(requests))
	for i, request := range requests {
		faulty[i] = simFaulty{request: request, fault: fault, always: always}
	}
	return faulty
}

func (s *verifySim) limitedAfterLongFailures(faulty []simFaulty) {
	s.t.Helper()
	for process, r := range s.processes {
		for _, f := range faulty {
			var failed verifyFailure
			var held bool
			if f.request.kind == readKind {
				failed, held = r.heldReadFailure(contracts.CIReadRequest{Head: f.request.head, Revision: f.request.revision, Created: f.request.written})
			} else {
				failed, held = r.heldFailure(&r.verifyFailed, verifyHeadKey(f.request.head))
			}
			if held && failed.failures > 0 && !failed.limited() {
				s.t.Fatalf("process %d failed the %s request of #%d, whose head %s, %d times in a row and does not limit it, %v into the simulation; want it limited after its first attempt that held its place past %v",
					process, f.request.kind, f.request.pull.number, f.fault, failed.failures, s.clock.Now().Sub(s.start), verifyLimitedAfter)
			}
		}
	}
}

type simAttempt struct {
	at, ended                time.Time
	started, failed, limited bool
}

func lastLimited(attempts []simAttempt, now time.Time) (last simAttempt, failures int, limited bool) {
	for _, attempt := range attempts {
		if now.Before(attempt.ended) {
			break
		}
		if !attempt.started {
			continue
		}
		if attempt.failed {
			failures++
		} else {
			failures = 0
		}
		last = attempt
	}
	return last, failures, last.failed
}

func (s *verifySim) limitedShareFirst(faulty []simFaulty) (started, late int) {
	s.t.Helper()
	keys := map[simKey]bool{}
	answeredAt := map[simKey]time.Time{}
	s.answers.mu.Lock()
	for _, f := range faulty {
		key := simKey{head: f.request.head, read: f.request.kind == readKind}
		keys[key] = true
		answers := s.answers.verified
		if key.read {
			answers = s.answers.read
		}
		if at, answered := answers[key.head]; answered {
			answeredAt[key] = at
		}
	}
	s.answers.mu.Unlock()
	failedAt := map[string][]time.Time{}
	for _, sent := range s.sends.faults() {
		failedAt[commitOf(sent.path)] = append(failedAt[commitOf(sent.path)], sent.at)
	}
	tries := map[int]map[simKey][]simAttempt{}
	for k, pick := range s.clock.picks() {
		pass := 0
		for i, start := range s.passes {
			if !start.After(pick.at) {
				pass = i
			}
		}
		process, passStart := s.passProcess[pass], s.passes[pass]
		passEnd := passStart.Add(verifyPassTimeout)
		if tries[process] == nil {
			tries[process] = map[simKey][]simAttempt{}
		}
		mine := tries[process]
		running, found := 0, false
		var oldest simKey
		var tried time.Time
		for key, attempts := range mine {
			if last := attempts[len(attempts)-1]; !last.ended.Before(pick.at) {
				if last.limited && !last.at.Before(passStart) {
					running++
				}
				continue
			}
			if at, answered := answeredAt[key]; answered && !at.After(pick.at) {
				continue
			}
			last, failures, limited := lastLimited(attempts, pick.at)
			if limited && !pick.at.Before(last.at.Add(verifyRetryAfter(failures))) && (!found || last.at.Before(tried)) {
				oldest, tried, found = key, last.at, true
			}
		}
		pickLast, _, pickLimited := lastLimited(mine[pick.key], pick.at)
		switch {
		case pickLimited && !pick.started.IsZero() && pick.started.Add(verifyRequestTimeout).After(passEnd):
			s.t.Fatalf("take-up %d, %v into the simulation, started a limited request of %s with its first GitHub request %v into a pass of process %d; want no limited request started where its whole %v budget would end after the pass's %v",
				k, pick.at.Sub(s.start), pick.key.head.SHA, pick.started.Sub(passStart), process, verifyRequestTimeout, verifyPassTimeout)
		case found && !pick.at.Add(verifyRequestTimeout).After(passEnd) && running < verifyLimitedPlaces && (!pickLimited || pickLast.at.After(tried)):
			s.t.Fatalf("take-up %d, %v into the simulation, started the request of %s (limited: %v, tried %v in) while process %d ran %d limited requests and the limited request of %s, tried longest ago, %v in, was due; want the limited share filled first, with the request tried longest ago",
				k, pick.at.Sub(s.start), pick.key.head.SHA, pickLimited, pickLast.at.Sub(s.start), process, running, oldest.head.SHA, tried.Sub(s.start))
		}
		switch {
		case !pickLimited:
		case pick.started.IsZero():
			late++
		default:
			started++
		}
		if keys[pick.key] {
			failed := slices.ContainsFunc(failedAt[pick.key.head.SHA], func(at time.Time) bool { return !at.Before(pick.at) && !at.After(pick.ended) })
			mine[pick.key] = append(mine[pick.key], simAttempt{at: pick.at, ended: pick.ended, started: !pick.started.IsZero(), failed: failed, limited: pickLimited})
		}
	}
	return started, late
}

func (s *verifySim) noFailedAttemptHolds(faulty []simFaulty) {
	s.t.Helper()
	failedAt := map[string][]time.Time{}
	for _, sent := range s.sends.faults() {
		failedAt[commitOf(sent.path)] = append(failedAt[commitOf(sent.path)], sent.at)
	}
	picks := s.clock.picks()
	s.answers.mu.Lock()
	defer s.answers.mu.Unlock()
	for _, f := range faulty {
		for _, at := range s.answers.heldWrites[f.request.head] {
			var attempt time.Time
			for _, pick := range picks {
				if pick.key == (simKey{head: f.request.head}) && !pick.at.After(at) {
					attempt = pick.at
				}
			}
			if slices.ContainsFunc(failedAt[f.request.head.SHA], func(sent time.Time) bool { return !sent.Before(attempt) && !sent.After(at) }) {
				s.t.Fatalf("the %s request of #%d, whose head %s, had a held answer written %v into the simulation by its attempt taken up %v in, whose read of GitHub failed; want no failed attempt to write a held answer",
					f.request.kind, f.request.pull.number, f.fault, at.Sub(s.start), attempt.Sub(s.start))
			}
		}
	}
}

func TestHealthyRequestsAreAnsweredWithinTheBoundWhileReadsHangUntilMinuteFifteen(t *testing.T) {
	t.Parallel()
	s := newVerifySim(t, 2)
	s.recordFirst = true
	until := s.start.Add(15 * time.Minute)
	faulty := slices.Concat(
		s.faulty(50000, 10, false, hangs, false),
		s.faulty(50100, 10, false, slowBadGateway, false),
		s.faulty(50200, 10, true, hangs, false),
		s.faulty(50300, 10, true, slowBadGateway, false),
		s.faulty(50400, 3, false, hangs, true),
	)
	heldAfter := simFaulty{request: s.heldThroughout(50500, 1, "open", openHeldKind)[0], fault: hangs}
	marked := append(slices.Clone(faulty), heldAfter)
	s.tested = nil
	bySHA := make(map[string]simFaulty, len(marked))
	for _, f := range marked {
		bySHA[f.request.head.SHA] = f
	}
	s.sends.fault = func(path string, at time.Time) simFault {
		if f, ok := bySHA[commitOf(path)]; ok && (f.always || at.Before(until)) {
			return f.fault
		}
		return noFault
	}
	s.opened(13000, 300, "open", openKind)
	s.arriving(20000, 63)
	heldKey := verifyHeadKey(heldAfter.request.head)
	hungIn := make([]bool, len(s.processes))
	clearedIn := make([]int, len(s.processes))
	holdsSeen := 0
	s.arrivalsOver(30*time.Minute, func() {
		s.limitedAfterLongFailures(marked)
		process := s.passProcess[len(s.passProcess)-1]
		r := s.processes[process]
		failed, known := r.heldFailure(&r.verifyFailed, heldKey)
		s.answers.mu.Lock()
		holds := len(s.answers.holds[heldAfter.request.head])
		s.answers.mu.Unlock()
		if holds > holdsSeen && hungIn[process] {
			if known && failed.limited() {
				t.Fatalf("process %d gave #%d a held answer %v into the simulation after its read hung in that process, and still limits it; want a held answer to clear the mark in the process that gave it",
					process, heldAfter.request.pull.number, s.clock.Now().Sub(s.start))
			}
			clearedIn[process]++
		}
		holdsSeen = holds
		hungIn[process] = hungIn[process] || known && failed.failures > 0
	})
	s.noFailedAttemptHolds(marked)
	var last time.Duration
	for _, f := range faulty {
		if f.always {
			for process, r := range s.processes {
				if failed, known := r.heldFailure(&r.verifyFailed, verifyHeadKey(f.request.head)); !known || !failed.limited() {
					t.Fatalf("at the end process %d does not limit #%d, whose reads hang throughout; want each process that takes the lease to mark it after its first hang there", process, f.request.pull.number)
				}
			}
			continue
		}
		answers := s.answers.verified
		if f.request.kind == readKind {
			answers = s.answers.read
		}
		at, answered := s.answers.at(answers, f.request.head)
		if !answered {
			t.Fatalf("the %s request of #%d, whose head %s until minute 15, had no answer by the end, %v into the simulation", f.request.kind, f.request.pull.number, f.fault, s.clock.Now().Sub(s.start))
		}
		if f.request.kind != readKind {
			s.verifiedRecord(f.request)
		}
		last = max(last, at.Sub(s.start))
	}
	started, late := s.limitedShareFirst(marked)
	if slices.Max(clearedIn) == 0 {
		t.Fatalf("no process gave #%d a held answer after its read hung in that process; the state needs one", heldAfter.request.pull.number)
	}
	t.Logf("%d take-ups started a limited request and %d limited take-ups sent nothing, their budgets ending after the pass; the last of the heads that failed until minute 15 was answered %v into the simulation; the processes gave #%d %v held answers after its read hung there",
		started, late, last, heldAfter.request.pull.number, clearedIn)
}

func TestEveryRequestIsAnsweredWithinTheBoundAfterAThreeMinuteQuickOutage(t *testing.T) {
	t.Parallel()
	s := newVerifySim(t, 2)
	s.recordFirst = true
	for process, r := range s.processes {
		if _, _, err := r.GitHub.RepositoryTokenWithStatuses(s.h.ctx, gitHubOwner, gitHubName); err != nil {
			t.Fatalf("mint the installation token process %d's answers share: %v", process, err)
		}
	}
	outage := s.start.Add(3 * time.Minute)
	s.sends.fault = func(_ string, at time.Time) simFault {
		if at.Before(outage) {
			return badGateway
		}
		return noFault
	}
	s.opened(13000, 300, "open", openKind)
	s.arriving(20000, 63)
	s.arrivalsOver(30*time.Minute, nil)
	failed := len(s.sends.faults())
	if failed == 0 {
		t.Fatal("no request to GitHub failed in the outage; the state needs failed attempts")
	}
	t.Logf("%d requests to GitHub failed at once in the first %v", failed, outage.Sub(s.start))
}

func TestARequestWhoseHeadIsBeingAnsweredHoldsNoOtherBack(t *testing.T) {
	t.Parallel()
	const slow = 20 * time.Second
	s := newVerifySim(t, 1)
	answering, other, closed := head(9500), head(9501), head(9502)
	s.settle(answering, "open")
	s.settle(other, "open")
	s.settle(closed, "closed")
	s.gitHub.slow = map[string]time.Duration{runsOf(answering): slow}
	s.ask(openKind, answering, closed)
	s.askReadsAt(s.clock.Now(), answering, other)
	s.pass()
	answered := func(answers map[contracts.CIHead]time.Time, pull fakePull, what string) time.Time {
		t.Helper()
		at, ok := s.answers.at(answers, ciHeadOf(pull))
		if !ok {
			t.Fatalf("the pass gave %s of #%d no answer", what, pull.number)
		}
		return at
	}
	verified := answered(s.answers.verified, answering, "the verify request")
	for _, behind := range []struct {
		what string
		at   time.Time
	}{
		{fmt.Sprintf("the read request of #%d", other.number), answered(s.answers.read, other, "the read request")},
		{fmt.Sprintf("the verify request of the closed #%d", closed.number), answered(s.answers.verified, closed, "the verify request")},
	} {
		if !behind.at.Before(verified) {
			t.Fatalf("%s was answered at %v, %v after the pass began, behind the verify answer of #%d, whose GitHub read took %v and ended at %v; want it answered while that answer ran",
				behind.what, behind.at, behind.at.Sub(harnessStart), answering.number, slow, verified)
		}
	}
	if read := answered(s.answers.read, answering, "the read request"); read.Before(verified) {
		t.Fatalf("the read request of #%d was answered at %v, before the verify answer of its head ended at %v; want one answer of a head at a time", answering.number, read, verified)
	}
}

type slowPlaces struct {
	Writer
	clock *clocktest.Fake
	once  *sync.Once
}

func (w slowPlaces) VerifyPlaces(ctx context.Context, requests []contracts.CIVerifyRequest) ([]cirecord.VerifyPlace, error) {
	places, err := w.Writer.VerifyPlaces(ctx, requests)
	w.once.Do(func() { w.clock.Advance(verifyPassTimeout) })
	return places, err
}

func TestASlowHoldReadLeavesThePassItsWholeBound(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	pull := head(701)
	h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
	revision := h.askVerify(h.ciBucket(), pull)[0]
	bound := clocktest.New(time.Now())
	h.reconciler.passClock = bound
	opened := h.reconciler.Open
	once := &sync.Once{}
	h.reconciler.Open = func() (Writer, error) {
		writer, err := opened()
		if err != nil {
			return nil, err
		}
		return slowPlaces{Writer: writer, clock: bound, once: once}, nil
	}

	h.verifyPass()
	if got := h.github.countPath(runsOf(pull)); got != 1 {
		t.Fatalf("the pass whose reads of the records took %v read the requested head %d times; want once", verifyPassTimeout, got)
	}
	if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.VerifiedRev != revision {
		t.Fatalf("the record of #%d is %+v, want VerifiedRev at its request's %d", pull.number, state, revision)
	}
}

type smallPages struct {
	base http.RoundTripper
}

func (p smallPages) RoundTrip(request *http.Request) (*http.Response, error) {
	if strings.HasSuffix(githubtest.Path(request.URL.Path), "/check-runs") {
		request = request.Clone(request.Context())
		query := request.URL.Query()
		query.Set("per_page", "1")
		request.URL.RawQuery = query.Encode()
	}
	return p.base.RoundTrip(request)
}

func TestEightHeadsWithSlowPagesEachFinishWithinTheirOwnBudgets(t *testing.T) {
	t.Parallel()
	const (
		pages   = 6
		latency = 3 * time.Second
	)
	s := newVerifySim(t, 1)
	s.gitHub.latency = latency
	r := s.processes[0]
	r.GitHub = s.h.github.clientAt(s.gitHubAt, ratelimit.New(s.h.pool), githubapp.WithHTTPClient(&http.Client{Transport: smallPages{base: s.gitHub}}))
	if _, _, err := r.GitHub.RepositoryTokenWithStatuses(s.h.ctx, gitHubOwner, gitHubName); err != nil {
		t.Fatalf("mint the installation token the answers share: %v", err)
	}
	pulls := make([]fakePull, verifyAnswerConcurrency)
	for i := range pulls {
		pulls[i] = head(int64(9000 + i))
		s.settle(pulls[i], "open")
		runs := make([]object, pages)
		for page := range runs {
			runs[page] = runAt(pulls[i], int64(90000+10*i+page), fmt.Sprintf("job-%d", page), "completed", "success", "2026-12-01T00:05:00Z")
		}
		s.h.github.setCheckRuns(gitHubRepository, pulls[i].sha, runs...)
	}
	requests := s.ask(openKind, pulls...)
	started := s.clock.Now()
	s.pass()
	for _, pull := range pulls {
		if got := s.h.github.countPath(runsOf(pull)); got != pages {
			t.Fatalf("the pass read #%d's check runs in %d pages, want %d", pull.number, got, pages)
		}
	}
	ranOut := len(s.h.lines("ci verify did not answer a verify request: the verify request ran out of time"))
	for i, request := range requests {
		at, answered := s.answers.at(s.answers.verified, request.head)
		if !answered {
			t.Fatalf("#%d, read in %d requests of %v each, had no answer from the pass that took it up at %v; %d of the %d heads ran out of their %v budgets",
				pulls[i].number, pages+2, latency, started, ranOut, len(pulls), verifyRequestTimeout)
		}
		t.Logf("#%d was answered %v after the pass took it up", pulls[i].number, at.Sub(started))
	}
}

type simKey struct {
	head contracts.CIHead
	read bool
}

type simPick struct {
	key     simKey
	at      time.Time
	started time.Time
	ended   time.Time
}

func (s *verifySim) inOrder() (passedHeld, passedBusy int) {
	s.t.Helper()
	a := s.answers
	a.mu.Lock()
	defer a.mu.Unlock()
	requests := map[simKey]simRequest{}
	for _, request := range s.tested {
		requests[simKey{head: request.head, read: request.kind == readKind}] = request
	}
	type admissionState struct {
		maxAdmission  time.Time
		lastAdmission time.Time
	}
	admissions := make(map[simKey]admissionState, len(requests))
	completions := make(map[contracts.CIHead]time.Time, len(requests))
	picks := s.clock.picks()
	for k, pick := range picks {
		passStart := s.passes[0]
		for _, start := range s.passes {
			if !start.After(pick.at) {
				passStart = start
			}
		}
		var listed time.Time
		for _, at := range a.listings {
			if !at.Before(passStart) && !at.After(pick.at) {
				listed = at
			}
		}
		place := func(key simKey, request simRequest) time.Time {
			at := request.written
			if !key.read {
				for _, held := range a.holds[key.head] {
					if !held.After(passStart) {
						at = held
					}
				}
			}
			return at
		}
		var best simKey
		var bestAt time.Time
		found := false
		for key, request := range requests {
			done, answered := a.verified[key.head]
			if key.read {
				done, answered = a.read[key.head]
			}
			if answered && done.Before(passStart) || key.read && (listed.IsZero() || request.written.After(listed)) || !key.read && request.written.After(passStart) {
				continue
			}
			admission, admitted := admissions[key]
			taken := admitted && !admission.maxAdmission.Before(passStart)
			due := !admitted || !pick.at.Before(admission.lastAdmission.Add(verifyRetry))
			ended, seenHead := completions[key.head]
			busy := seenHead && pick.at.Before(ended)
			if taken {
				continue
			}
			at := place(key, request)
			if !due || busy {
				if at.Before(place(pick.key, requests[pick.key])) {
					if busy {
						passedBusy++
					} else if request.kind == openHeldKind || request.kind == closedHeldKind {
						passedHeld++
					}
				}
				continue
			}
			if !found || at.Before(bestAt) {
				best, bestAt, found = key, at, true
			}
		}
		if !found || best != pick.key {
			chosen := requests[pick.key]
			s.t.Fatalf("take-up %d, %v into the simulation, started the %s request of #%d, placed at %v; want the %s request of #%d, due and with no answer of its head running, placed earlier at %v",
				k, pick.at.Sub(s.start), chosen.kind, chosen.pull.number, place(pick.key, chosen).Sub(s.start), requests[best].kind, requests[best].pull.number, bestAt.Sub(s.start))
		}
		admission, admitted := admissions[pick.key]
		if !admitted || pick.at.After(admission.maxAdmission) {
			admission.maxAdmission = pick.at
		}
		admission.lastAdmission = pick.at
		admissions[pick.key] = admission
		if ended, seenHead := completions[pick.key.head]; !seenHead || pick.ended.After(ended) {
			completions[pick.key.head] = pick.ended
		}
	}
	return passedHeld, passedBusy
}

func TestRequestsAreAnsweredOldestFirstPastTheBound(t *testing.T) {
	t.Parallel()
	const each = 200
	s := newVerifySim(t, 1)
	if _, _, err := s.processes[0].GitHub.RepositoryTokenWithStatuses(s.h.ctx, gitHubOwner, gitHubName); err != nil {
		t.Fatalf("mint the installation token the answers share: %v", err)
	}
	later := func() { s.clock.Set(s.clock.Now().Add(10 * time.Millisecond)) }
	for i := range int64(verifyAnswerConcurrency) {
		s.opened(39000+i, 1, "open", openKind)
		later()
	}
	first := s.heldThroughout(40000, 1, "open", openHeldKind)[0]
	s.pass()
	if _, held := s.answers.at(s.answers.held, first.head); !held {
		t.Fatalf("the first pass gave #%d, which another App's suite holds, no held answer", first.pull.number)
	}
	busy, failing := head(41000), head(41001)
	s.settle(busy, "open")
	s.ask(openKind, busy)
	later()
	s.askReadsAt(s.clock.Now(), busy)
	later()
	s.settle(failing, "open")
	s.h.github.failNext(runsOf(failing))
	s.ask(openKind, failing)
	for i := range int64(each) {
		later()
		s.opened(60000+i, 1, "open", openKind)
		later()
		s.heldThroughout(61000+i, 1, "open", openHeldKind)
		later()
		s.opened(62000+i, 1, "closed", closedKind)
		later()
		s.heldThroughout(63000+i, 1, "closed", closedHeldKind)
		later()
		s.quietHeads(64000+i, 1)
	}
	answered := slices.DeleteFunc(slices.Clone(s.tested), func(request simRequest) bool {
		return request.kind == openHeldKind || request.kind == closedHeldKind
	})
	for passes := 0; s.unanswered(answered) > 0; passes++ {
		if passes == 400 {
			t.Fatalf("after %d passes %d requests that are not held had no answer", passes, s.unanswered(answered))
		}
		s.pass()
	}
	passedHeld, passedBusy := s.inOrder()
	var latest time.Duration
	for _, request := range s.tested {
		wait, _ := s.waitOf(request, s.clock.Now())
		latest = max(latest, wait)
	}
	picks := s.clock.picks()
	var tries []simPick
	for _, pick := range picks {
		if pick.key == (simKey{head: ciHeadOf(failing)}) {
			tries = append(tries, pick)
		}
	}
	switch {
	case latest <= listenerEpisode:
		t.Fatalf("the longest wait was %v, within the listener's %v; the state needs more than that of older work", latest, listenerEpisode)
	case passedHeld == 0:
		t.Fatal("no take-up passed over an older held request whose retry was not due; the state needs one")
	case passedBusy == 0:
		t.Fatalf("no take-up passed over an older request of #%d while its head was being answered; the state needs one", busy.number)
	case len(tries) < 2:
		t.Fatalf("the request of #%d, whose first read failed, was taken up %d times; want its failed attempt and its answer", failing.number, len(tries))
	case tries[0].ended.Sub(tries[0].at) > verifyLimitedAfter:
		t.Fatalf("the failed attempt of #%d held its place %v; want its failed read to come back at once, within %v, so the request is not limited", failing.number, tries[0].ended.Sub(tries[0].at), verifyLimitedAfter)
	}
	t.Logf("%d take-ups each started the oldest due request whose head had no answer running, over %v with waits up to %v; they passed over a held request not yet due %d times and a request of a head being answered %d times; the failed attempt of #%d held its place %v",
		len(picks), s.clock.Now().Sub(s.start), latest, passedHeld, passedBusy, failing.number, tries[0].ended.Sub(tries[0].at))
}

func (s *verifySim) unanswered(requests []simRequest) int {
	left := 0
	for _, request := range requests {
		if _, answered := s.waitOf(request, s.clock.Now()); !answered {
			left++
		}
	}
	return left
}
