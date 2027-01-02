package explore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// Request is one request GitHub received, with its answer once released.
type Request struct {
	// Step is the schedule step at which the request was sent; Released the step at which GitHub
	// answered it, -1 while it is held.
	Step, Released int
	// VT is the virtual clock when it was sent.
	VT         time.Duration
	Actor, Hop int
	// Credential is whom GitHub charges (CredentialOf the bearer token).
	Credential string
	Method     string
	URL        string
	Accept     string
	Validator  string
	// Status is the status on the wire; ETag and Location are the answer's.
	Status   int
	ETag     string
	Location string
	// Key and Repository are the model's: main's cache key and whether the design keeps it apart.
	// Bypass is whether main's cache is bypassed (githubapp/conditional.go:64). A run of code under
	// test leaves them empty.
	Key        string
	Repository bool
	Bypass     bool
}

// Charged reports whether GitHub charges the request: every answer but a 304.
func (r Request) Charged() bool { return r.Status != http.StatusNotModified }

// Hour is the virtual hour the request was sent in.
func (r Request) Hour() int { return int(r.VT / time.Hour) }

func (r Request) String() string {
	validator := r.Validator
	if validator == "" {
		validator = "-"
	}
	return fmt.Sprintf("actor %d hop %d %s %s accept=%s validator=%s credential=%s -> %d etag=%s",
		r.Actor, r.Hop, r.Method, strings.TrimPrefix(r.URL, Base), r.Accept, validator, r.Credential, r.Status, r.ETag)
}

// View is what the caller of one op read at the REST layer, as main's model computes it.
type View struct {
	Status int
	Header http.Header
	Body   []byte
	// Err is "too-large" for a body past the read's limit, else "".
	Err string
}

// Stall is an actor that, at a step's end, neither held a request at GitHub nor had returned.
type Stall struct {
	Step, Actor int
}

// Run is one run of a schedule, by the code under test (RunSystem) or by the model (RunModel).
type Run struct {
	Requests []Request
	// Verdicts is each actor's answer, as the system under test renders it (System.Do).
	Verdicts map[int]string
	// Views is each actor's answer at the REST layer, in the model's run.
	Views map[int]View
	// Returned is the step at which each actor returned.
	Returned map[int]int
	Stalls   []Stall
	// Evicted is the model's first step at which its least-recently-used cache dropped an entry
	// for its bound, -1 if it never did. Held is the model's cache bytes at the end.
	Evicted int
	Held    int64
	// RepositoryEntries is the design's repository map at the end, in the model's run.
	RepositoryEntries int
}

// System runs one op of a schedule on the code under test and renders its answer.
type System interface {
	Do(ctx context.Context, op Op) string
}

type actorKey struct{}

// WithActor marks ctx as actor's, so the fake attributes each request the actor's client sends.
func WithActor(ctx context.Context, actor int) context.Context {
	return context.WithValue(ctx, actorKey{}, actor)
}

type heldRequest struct {
	index int
	reply chan Answer
}

type signal struct {
	actor   int
	done    bool
	verdict string
}

// Harness holds every request at the fake until the test releases it, and moves one actor at a
// time: each Start and Release returns once the actor it moved holds a request at GitHub or has
// returned, so no two actors touch the cache at once and a run is a function of its schedule.
type Harness struct {
	github *GitHub
	stall  time.Duration

	mu       sync.Mutex
	step     int
	vt       time.Duration
	log      []Request
	hops     map[int]int
	held     map[int]*heldRequest
	signals  chan signal
	closed   chan struct{}
	ctx      context.Context
	cancel   context.CancelFunc
	started  map[int]bool
	done     map[int]bool
	verdicts map[int]string
	returned map[int]int
	stalls   []Stall
}

// NewHarness holds the requests of github's clients. stall bounds, in real time, how long a step
// waits for the actor it moved: an actor that neither sends nor returns within it waits on
// something other than GitHub (a join), which Run reports as a Stall.
func NewHarness(github *GitHub, stall time.Duration) *Harness {
	ctx, cancel := context.WithCancel(context.Background())
	return &Harness{
		github: github, stall: stall, hops: map[int]int{}, held: map[int]*heldRequest{},
		signals: make(chan signal, 1024), closed: make(chan struct{}), ctx: ctx, cancel: cancel,
		started: map[int]bool{}, done: map[int]bool{}, verdicts: map[int]string{}, returned: map[int]int{},
	}
}

// Transport is the fake GitHub's http.RoundTripper for the clients under test.
func (h *Harness) Transport() http.RoundTripper { return harnessTransport{h} }

type harnessTransport struct{ h *Harness }

func (t harnessTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	h := t.h
	if req.Body != nil {
		_ = req.Body.Close()
	}
	actor, found := req.Context().Value(actorKey{}).(int)
	if !found {
		return nil, errors.New("explore: a request whose context names no actor")
	}
	token, _ := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	held := &heldRequest{reply: make(chan Answer, 1)}
	h.mu.Lock()
	held.index = len(h.log)
	h.log = append(h.log, Request{
		Step: h.step, Released: -1, VT: h.vt, Actor: actor, Hop: h.hops[actor], Credential: CredentialOf(token),
		Method: req.Method, URL: req.URL.String(), Accept: req.Header.Get("Accept"), Validator: req.Header.Get("If-None-Match"),
	})
	h.hops[actor]++
	h.held[actor] = held
	h.mu.Unlock()
	h.send(signal{actor: actor})
	select {
	case answer := <-held.reply:
		return &http.Response{
			Status: fmt.Sprintf("%d %s", answer.Status, http.StatusText(answer.Status)), StatusCode: answer.Status,
			Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: answer.Header,
			Body: io.NopCloser(bytes.NewReader(answer.Body)), ContentLength: int64(len(answer.Body)), Request: req,
		}, nil
	case <-req.Context().Done():
		h.mu.Lock()
		if h.held[actor] == held {
			delete(h.held, actor)
		}
		h.mu.Unlock()
		return nil, req.Context().Err()
	}
}

func (h *Harness) send(s signal) {
	select {
	case h.signals <- s:
	case <-h.closed:
	}
}

// Step sets the schedule step and the virtual clock the next requests are logged at.
func (h *Harness) Step(step int, vt time.Duration) {
	h.mu.Lock()
	h.step, h.vt = step, vt
	h.mu.Unlock()
}

// Apply changes the fake by one GitHub event.
func (h *Harness) Apply(e Event) {
	h.mu.Lock()
	h.github.Apply(e)
	h.mu.Unlock()
}

// Start runs do as actor in its own goroutine, and returns once the actor holds a request at
// GitHub or has returned. An actor starts once.
func (h *Harness) Start(actor int, do func(ctx context.Context) string) {
	if h.started[actor] {
		return
	}
	h.started[actor] = true
	ctx := WithActor(h.ctx, actor)
	go func() {
		verdict := do(ctx)
		h.send(signal{actor: actor, done: true, verdict: verdict})
	}()
	h.wait(actor)
}

// Holds reports whether actor holds a request at GitHub.
func (h *Harness) Holds(actor int) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, found := h.held[actor]
	return found
}

// Release has GitHub answer actor's held request now, and returns once the actor holds its next
// request or has returned. It reports false, and does nothing, where the actor holds none.
func (h *Harness) Release(actor int) bool {
	h.mu.Lock()
	held, found := h.held[actor]
	if !found {
		h.mu.Unlock()
		return false
	}
	delete(h.held, actor)
	request := &h.log[held.index]
	answer := h.github.Answer(request.URL, request.Accept, request.Validator)
	request.Status, request.ETag, request.Location, request.Released = answer.Status, answer.Header.Get("ETag"), answer.Header.Get("Location"), h.step
	h.mu.Unlock()
	held.reply <- answer
	h.wait(actor)
	return true
}

// Verdict is actor's answer, once it returned.
func (h *Harness) Verdict(actor int) (string, bool) {
	verdict, found := h.verdicts[actor]
	return verdict, found
}

// Requests is every request GitHub received so far.
func (h *Harness) Requests() []Request {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.log)
}

// Stalls is every stall so far.
func (h *Harness) Stalls() []Stall { return slices.Clone(h.stalls) }

func (h *Harness) note(s signal) {
	if s.done {
		h.done[s.actor] = true
		h.verdicts[s.actor] = s.verdict
		h.mu.Lock()
		h.returned[s.actor] = h.step
		h.mu.Unlock()
	}
}

// wait takes signals until actor holds a request at GitHub or has returned, or until the stall
// bound passes, which it records.
func (h *Harness) wait(actor int) {
	timer := time.NewTimer(h.stall)
	defer timer.Stop()
	for {
		if h.done[actor] || h.Holds(actor) {
			return
		}
		select {
		case s := <-h.signals:
			h.note(s)
		case <-timer.C:
			h.mu.Lock()
			h.stalls = append(h.stalls, Stall{Step: h.step, Actor: actor})
			h.mu.Unlock()
			return
		}
	}
}

// Finish releases every held request, lowest actor first, each at a step of its own after the
// schedule's, until none is held; waits for every actor to return; and ends the run.
func (h *Harness) Finish(step int) Run {
	for ; ; step++ {
		h.mu.Lock()
		h.step = step
		actors := make([]int, 0, len(h.held))
		for actor := range h.held {
			actors = append(actors, actor)
		}
		h.mu.Unlock()
		if len(actors) == 0 {
			break
		}
		h.Release(slices.Min(actors))
	}
	started := make([]int, 0, len(h.started))
	for actor := range h.started {
		started = append(started, actor)
	}
	slices.Sort(started)
	for _, actor := range started {
		if !h.done[actor] {
			h.wait(actor)
		}
	}
	h.cancel()
	close(h.closed)
	h.mu.Lock()
	defer h.mu.Unlock()
	run := Run{Requests: slices.Clone(h.log), Verdicts: h.verdicts, Returned: h.returned, Stalls: slices.Clone(h.stalls), Evicted: -1}
	return run
}

// RunSystem runs s on the clients build makes over the fake's transport, and returns the run.
func RunSystem(s Schedule, build func(http.RoundTripper) System, stall time.Duration) Run {
	h := NewHarness(NewGitHub(s.Config), stall)
	system := build(h.Transport())
	var vt time.Duration
	for i, e := range s.Events {
		h.Step(i, vt)
		switch e.Kind {
		case Start:
			op := e.Op
			h.Start(e.Actor, func(ctx context.Context) string { return system.Do(ctx, op) })
		case Release:
			h.Release(e.Actor)
		case Advance:
			vt += e.D
		default:
			h.Apply(e)
		}
	}
	h.Step(len(s.Events), vt)
	return h.Finish(len(s.Events))
}
