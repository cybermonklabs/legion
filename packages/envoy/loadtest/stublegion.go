package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/natsconn"
)

const stubLegionWholeReadLine = "legion intake: whole read"

const stubLegionStateRoute = "GET " + legion.StatePath

const stubLegionSchemaVersion int64 = 1

const stubLegionPadding = "loadgenPadding"

const stubLegionIssueKey = "ABCDEFGHIJ-100000"

var stubLegionPhases = []string{legion.PhaseAdmitted, legion.PhasePlanning, legion.PhaseImplementing,
	legion.PhaseTesting, legion.PhaseReviewing, legion.PhaseMerging, legion.PhaseDone}

var stubLegionProjectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

type stubLegionAnswer struct {
	took   time.Duration
	size   int
	failed bool
}

type stubLegionProject struct {
	Project          string  `json:"project"`
	EventsPerDay     float64 `json:"events_per_day"`
	WholeReadsPerDay int     `json:"whole_reads_per_day"`
	Issues           int     `json:"issues"`
}

type stubLegionRead struct {
	at      time.Time
	project string
	ok      bool
	seq     int64
	stateID string
	answer  stubLegionAnswer
}

func stubLegionSample(sample stubSample) ([]stubLegionProject, *stubDraws[stubLegionAnswer], standIn, error) {
	byProject := map[string][]stubLegionRead{}
	draws := newStubDraws[stubLegionAnswer]()
	times := make([]time.Duration, 0, len(sample.Lines))
	for i := range sample.Lines {
		read, err := stubLegionLine(sample, i)
		if err != nil {
			return nil, nil, standIn{}, err
		}
		byProject[read.project] = append(byProject[read.project], read)
		draws.add(read.project, read.answer)
		times = append(times, read.answer.took)
	}
	answerTime, err := standInSampled(sample, times)
	if err != nil {
		return nil, nil, standIn{}, err
	}
	issue := stubLegionIssueBytes()
	var projects []stubLegionProject
	for _, project := range slices.Sorted(maps.Keys(byProject)) {
		reads := byProject[project]
		smallest := -1
		for _, r := range reads {
			if !r.answer.failed && (smallest < 0 || r.answer.size < smallest) {
				smallest = r.answer.size
			}
		}
		projects = append(projects, stubLegionProject{Project: project, EventsPerDay: stubLegionEventsPerDay(reads),
			WholeReadsPerDay: len(reads), Issues: max(smallest/issue, 1)})
	}
	return projects, draws, answerTime, nil
}

var stubLegionSampleFields = []string{"time", "msg", "project", "ok", "error", "stateSeq", "stateId", "bytes", "duration"}

const stubLegionRecordFailure = "record: "

func stubLegionLine(sample stubSample, i int) (stubLegionRead, error) {
	fields, err := sample.textLine(i, "Dispatch's log", stubLegionSampleFields)
	if err != nil {
		return stubLegionRead{}, err
	}
	values := lineValues(fields)
	if values["msg"] != stubLegionWholeReadLine {
		return stubLegionRead{}, fmt.Errorf("line %d says %q, which is not Dispatch's %q line", i+1, values["msg"], stubLegionWholeReadLine)
	}
	at, _ := time.Parse(time.RFC3339, values["time"])
	if err := sample.onDay(i, at); err != nil {
		return stubLegionRead{}, err
	}
	read := stubLegionRead{at: at, project: values["project"], ok: values["ok"] == "true", seq: -1, stateID: values["stateId"]}
	read.answer.failed = !read.ok && !strings.HasPrefix(values["error"], stubLegionRecordFailure)
	if !stubLegionProjectKey.MatchString(read.project) {
		return stubLegionRead{}, fmt.Errorf("line %d names the project %q, which is no Dispatch project key", i+1, read.project)
	}
	if read.answer.took, err = time.ParseDuration(values["duration"]); err != nil || read.answer.took < 0 {
		return stubLegionRead{}, fmt.Errorf("line %d: duration %q is no time a read took", i+1, values["duration"])
	}
	if read.answer.size, err = strconv.Atoi(values["bytes"]); err != nil || read.answer.size < 0 {
		return stubLegionRead{}, fmt.Errorf("line %d: bytes %q is no size of an answer", i+1, values["bytes"])
	}
	if s := values["stateSeq"]; s != "none" {
		if read.seq, err = strconv.ParseInt(s, 10, 64); err != nil || read.seq < 0 {
			return stubLegionRead{}, fmt.Errorf("line %d: stateSeq %q is no sequence", i+1, s)
		}
	}
	return read, nil
}

func stubLegionEventsPerDay(reads []stubLegionRead) float64 {
	good := func(r stubLegionRead) bool { return r.ok && r.seq >= 0 && r.stateID != "" && r.stateID != "none" }
	var last *stubLegionRead
	for i := range reads {
		if good(reads[i]) && (last == nil || reads[i].at.After(last.at)) {
			last = &reads[i]
		}
	}
	if last == nil {
		return 0
	}
	first := last
	for i := range reads {
		if good(reads[i]) && reads[i].stateID == last.stateID && reads[i].at.Before(first.at) {
			first = &reads[i]
		}
	}
	span := last.at.Sub(first.at).Seconds()
	if span <= 0 || last.seq < first.seq {
		return 0
	}
	return float64(last.seq-first.seq) / span * 86400
}

func stubLegionIssueOf(key string, phase int) legion.Issue {
	released := legion.Claim{State: "released"}
	return legion.Issue{Key: key, Phase: stubLegionPhases[phase], Architect: &released,
		Workers: map[string]legion.Worker{"implementer": {Claim: released}, "reviewer": {Claim: released}}}
}

func stubLegionIssueBytes() int {
	b, err := json.Marshal(map[string]legion.Issue{stubLegionIssueKey: stubLegionIssueOf(stubLegionIssueKey, 0)})
	if err != nil {
		panic(err)
	}
	return len(b) - 1
}

type stubLegionSchedule struct {
	r            *mathrand.Rand
	events, gaps float64
}

func (s *stubLegionSchedule) next() (time.Duration, bool) {
	rate := s.events + s.gaps
	return time.Duration(s.r.ExpFloat64() / rate * float64(time.Second)), s.r.Float64()*rate < s.gaps
}

type stubLegionState struct {
	project, stateID, run string

	mu     sync.Mutex
	seq    int64
	phases []int
}

func newStubLegionState(project string, issues int) *stubLegionState {
	return &stubLegionState{project: project, stateID: stubLegionUUID(), run: stubLegionUUID(), seq: 1, phases: make([]int, issues)}
}

func (s *stubLegionState) currentSeq() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seq
}

func stubLegionUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

type stubLegionMessage struct {
	Project  string             `json:"project"`
	Run      string             `json:"run"`
	StateID  string             `json:"stateId"`
	FirstSeq int64              `json:"firstSeq"`
	Seq      int64              `json:"seq"`
	At       time.Time          `json:"at"`
	Events   []stubLegionChange `json:"events"`
}

type stubLegionChange struct {
	Seq     int64             `json:"seq"`
	Kind    string            `json:"kind"`
	Issue   string            `json:"issue"`
	Changes []json.RawMessage `json:"changes"`
}

func (s *stubLegionState) change(i int, at time.Time, gap bool) stubLegionMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	if gap {
		s.seq++
	}
	s.seq++
	i %= len(s.phases)
	s.phases[i] = (s.phases[i] + 1) % len(stubLegionPhases)
	key := fmt.Sprintf("%s-%d", s.project, i+1)
	change, err := json.Marshal(map[string]string{"field": "phase", "new": stubLegionPhases[s.phases[i]]})
	if err != nil {
		panic(err)
	}
	return stubLegionMessage{Project: s.project, Run: s.run, StateID: s.stateID, FirstSeq: s.seq, Seq: s.seq, At: at,
		Events: []stubLegionChange{{Seq: s.seq, Kind: "change", Issue: key, Changes: []json.RawMessage{change}}}}
}

func (s *stubLegionState) document(dispatchURL string, size int) ([]byte, error) {
	s.mu.Lock()
	seq := s.seq
	issues := make(map[string]legion.Issue, len(s.phases))
	for i, phase := range s.phases {
		key := fmt.Sprintf("%s-%d", s.project, i+1)
		issues[key] = stubLegionIssueOf(key, phase)
	}
	s.mu.Unlock()
	schema := stubLegionSchemaVersion
	url, err := json.Marshal(dispatchURL)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(legion.State{Issues: issues, Settings: map[string]json.RawMessage{"dispatch_url": url},
		Daemon: &legion.Daemon{Project: s.project, SchemaVersion: &schema, StateSeq: &seq, StateID: s.stateID, StateRun: s.run}})
	if err != nil {
		return nil, err
	}
	pad := size - len(body) - len(`,"`+stubLegionPadding+`":""`)
	if pad < 0 {
		return body, nil
	}
	padded := make([]byte, 0, size)
	padded = append(padded, body[:len(body)-1]...)
	padded = append(padded, `,"`+stubLegionPadding+`":"`...)
	padded = append(padded, strings.Repeat("x", pad)...)
	return append(padded, `"}`...), nil
}

func (m stubLegionMessage) natsMsg() (*nats.Msg, error) {
	payload, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	text := string(payload)
	token := stubLegionToken(m.Project)
	dedupe := fmt.Sprintf("legion-state-%s-%s-%d", token, m.StateID, m.FirstSeq)
	envelope := contracts.MessageEnvelope(contracts.Message{Source: "legion",
		Text: fmt.Sprintf("%s state events %d-%d", m.Project, m.FirstSeq, m.Seq), Payload: &text},
		contracts.LegionStateSubject(token), dedupe)
	data, err := json.Marshal(envelope)
	if err != nil {
		return nil, err
	}
	msg := &nats.Msg{Subject: envelope.Topic, Data: data, Header: nats.Header{}}
	msg.Header.Set(nats.MsgIdHdr, dedupe)
	return msg, nil
}

func stubLegionToken(project string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			return r
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		}
		return -1
	}, project)
}

const stubLegionPublishingRoute = "/loadgen/publishing"

const (
	stubLegionWindow = "window"
	stubLegionHold   = "hold"
	stubLegionPhase  = "phase"
)

type stubLegionPublishing struct {
	Mode   string        `json:"mode"`
	Copies int           `json:"copies,omitempty"`
	For    time.Duration `json:"-"`
}

type stubLegionTransport struct {
	publish func(context.Context, *nats.Msg) error
	close   func()
	trace   *publicationTrace
}

type stubLegionPublisher struct {
	ctx       context.Context
	cancel    context.CancelFunc
	transport stubLegionTransport
	loops     sync.WaitGroup
	receipts  *phaseReceiptCollector
	tail      uint64
	openError error
}

type stubLegionProjectPublisher struct {
	day                      stubLegionProject
	state                    *stubLegionState
	schedule                 stubLegionSchedule
	changes                  *mathrand.Rand
	phaseDraws, phaseChanges uint64
}

type stubLegion struct {
	opts       stubLegionOptions
	states     map[string]*stubLegionState
	byToken    map[string]string
	lg         *log.Logger
	counts     *standInCounts
	publishMu  sync.Mutex
	publishCtx context.Context
	open       func(context.Context) (stubLegionTransport, error)
	publisher  *stubLegionPublisher
	projects   []stubLegionProjectPublisher
	readyOnce  sync.Once
	ready      chan struct{}

	mu         sync.Mutex
	publishing stubLegionPublishing
	changed    chan struct{}
	phaseCtx   context.Context
	receipts   *phaseReceiptCollector
	phaseTrace *publicationTrace

	lastFailure atomic.Value
}

func newStubLegion(opts stubLegionOptions, lg *log.Logger) *stubLegion {
	s := &stubLegion{opts: opts, states: map[string]*stubLegionState{}, byToken: map[string]string{}, lg: lg,
		ready: make(chan struct{}), publishing: stubLegionPublishing{Mode: stubLegionWindow}, changed: make(chan struct{}),
		receipts: newPhaseReceiptCollector("legion")}
	if opts.hold {
		s.publishing = stubLegionPublishing{Mode: stubLegionHold}
	}
	for _, p := range opts.projects {
		s.states[p.Project] = newStubLegionState(p.Project, p.Issues)
	}
	for project, token := range opts.tokens {
		s.byToken[token] = project
	}
	states := http.NewServeMux()
	states.HandleFunc(stubLegionStateRoute, s.serveState)
	s.counts = countStandIn(states, lg, func(*http.Request) string { return stubLegionKey }, stubLegionKey)
	return s
}

func (s *stubLegion) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(stubLegionPublishingRoute, s.control)
	mux.HandleFunc("/loadgen/phase-events", s.servePhaseEvents)
	mux.HandleFunc("/loadgen/phase-receipts", s.servePhaseReceipts)
	mux.Handle("/", s.counts)
	return mux
}

func (s *stubLegion) servePhaseEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "phase events are read with GET", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = fmt.Fprintln(w, phaseEvents.Load())
}

func (s *stubLegion) servePhaseReceipts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "phase receipts are read with GET", http.StatusMethodNotAllowed)
		return
	}
	s.mu.Lock()
	receipts, trace := s.receipts, s.phaseTrace
	s.mu.Unlock()
	ledger := receipts.snapshot()
	attempts := len(ledger.Attempts)
	if attempts > 0 && ledger.Attempts[0].Correlation == phasePublisherTail {
		attempts--
	}
	var lastSent *time.Time
	if trace != nil {
		_, lastSent = trace.snapshot()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(phaseWriterRecord{PhaseReceipts: &ledger, Attempts: attempts, LastSent: lastSent})
}

func (s *stubLegion) control(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "publishing is set with POST", http.StatusMethodNotAllowed)
		return
	}
	query := r.URL.Query()
	next := stubLegionPublishing{Mode: query.Get("mode")}
	var refusal string
	switch next.Mode {
	case stubLegionHold, stubLegionWindow:
		if query.Has("copies") || query.Has("for") {
			refusal = "copies and for are the phase's, and mode is " + next.Mode
		}
	case stubLegionPhase:
		copies, err := strconv.Atoi(query.Get("copies"))
		duration, durationErr := time.ParseDuration(query.Get("for"))
		switch {
		case err != nil || copies < 1:
			refusal = fmt.Sprintf("copies %q is no whole number of copies, 1 or more", query.Get("copies"))
		case durationErr != nil || duration <= 0:
			refusal = fmt.Sprintf("for %q is no time the phase publishes", query.Get("for"))
		}
		next.Copies, next.For = copies, duration
	default:
		refusal = fmt.Sprintf("mode %q is none of %s, %s and %s", next.Mode, stubLegionHold, stubLegionPhase, stubLegionWindow)
	}
	if refusal != "" {
		http.Error(w, refusal, http.StatusBadRequest)
		return
	}
	s.setPublishing(next)
	s.lg.Printf("publishing: %s", next.says())
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(next)
}

func (p stubLegionPublishing) says() string {
	switch p.Mode {
	case stubLegionHold:
		return "nothing, until the window"
	case stubLegionPhase:
		return fmt.Sprintf("each project's day at multiple 1 for %s, each message %d times, then nothing", p.For, p.Copies)
	}
	return "each project's day at the run's multiple"
}

func (s *stubLegion) setPublishing(p stubLegionPublishing) {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	s.stopPublisher()
	s.mu.Lock()
	if p.Mode == stubLegionPhase {
		s.receipts = newPhaseReceiptCollector("legion")
		s.phaseTrace = nil
	}
	s.publishing = p
	s.mu.Unlock()
	s.startPublisher(p)
	s.mu.Lock()
	close(s.changed)
	s.changed = make(chan struct{})
	s.mu.Unlock()
}

func (s *stubLegion) serveState(w http.ResponseWriter, r *http.Request) {
	bearer, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	project, ok := s.byToken[bearer]
	if !ok || bearer == "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"the call presents no bearer of the stand-in's projects"}` + "\n"))
		return
	}
	answer := s.opts.draws.draw(project)
	if !standInWait(r, answer.took) {
		return
	}
	if answer.failed {
		standInAnswer(w)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Length", strconv.Itoa(answer.size))
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write(bytes.Repeat([]byte("x"), answer.size))
		s.lg.Printf("%s %s: %s's failed read of production's day, %d bytes after %s", r.Method, r.URL.Path, project, answer.size, answer.took)
		return
	}
	body, err := s.states[project].document(s.opts.dispatchURL, answer.size)
	if err != nil {
		s.lg.Printf("encode %s's state: %v", project, err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if _, err := w.Write(body); err != nil {
		s.lg.Printf("write %s's state: %v", project, err)
		return
	}
	s.lg.Printf("%s %s: %s's state, %d bytes after %s", r.Method, r.URL.Path, project, len(body), answer.took)
}

func (s *stubLegion) publishOne(ctx context.Context, publish func(context.Context, *nats.Msg) error, receipts *phaseReceiptCollector, state *stubLegionState, i, copies int, gap bool) {
	for range copies {
		if ctx.Err() != nil {
			return
		}
		msg, err := state.change(i, time.Now().UTC(), gap).natsMsg()
		var receipt uint64
		if receipts != nil {
			correlation := state.project
			if msg != nil {
				correlation = msg.Header.Get(nats.MsgIdHdr)
			}
			receipt = receipts.begin("legion", "nats", "", correlation, time.Now().UTC())
		}
		if err == nil {
			err = publish(ctx, msg)
		}
		if receipts != nil {
			receipts.finish(receipt, time.Now().UTC(), err)
		}
		if err != nil {
			s.counts.failedPublish(stubLegionKey)
			s.lastFailure.Store(err.Error())
			continue
		}
		s.counts.of(stubLegionKey).published.Add(1)
	}
}

func (s *stubLegion) startPublisher(publishing stubLegionPublishing) {
	if s.publishCtx == nil || s.publishCtx.Err() != nil || publishing.Mode == stubLegionHold {
		return
	}
	run := &stubLegionPublisher{}
	if publishing.Mode == stubLegionPhase {
		run.ctx, run.cancel = context.WithTimeout(s.publishCtx, publishing.For)
		s.mu.Lock()
		run.receipts = s.receipts
		s.phaseCtx = run.ctx
		s.mu.Unlock()
		run.tail = run.receipts.begin("legion", "nats", "", phasePublisherTail, time.Now().UTC())
	} else {
		run.ctx, run.cancel = context.WithCancel(s.publishCtx)
	}
	s.publisher = run
	var opening uint64
	if run.receipts != nil {
		opening = run.receipts.begin("legion", "nats", "", "publisher-open", time.Now().UTC())
	}
	run.transport, run.openError = s.open(run.ctx)
	if run.openError != nil && run.transport.close != nil {
		run.transport.close()
		run.transport = stubLegionTransport{}
	}
	if run.receipts != nil {
		run.receipts.finish(opening, time.Now().UTC(), run.openError)
		s.mu.Lock()
		s.phaseTrace = run.transport.trace
		s.mu.Unlock()
	}
	publish := run.transport.publish
	if run.openError != nil {
		publish = func(context.Context, *nats.Msg) error { return run.openError }
	}
	for i := range s.projects {
		p := &s.projects[i]
		schedule, changes, copies := &p.schedule, p.changes, 1
		if publishing.Mode == stubLegionPhase {
			phase := stubLegionScheduleOf(p.day, 1, mathrand.New(mathrand.NewPCG(stubSampleDraws, p.phaseDraws)))
			schedule, changes, copies = &phase, mathrand.New(mathrand.NewPCG(stubSampleDraws, p.phaseChanges)), publishing.Copies
		}
		run.loops.Go(func() {
			next := time.Now()
			for {
				wait, gap := schedule.next()
				next = next.Add(wait)
				if !sleepUntil(run.ctx, next) {
					return
				}
				s.publishOne(run.ctx, publish, run.receipts, p.state, changes.IntN(len(p.state.phases)), copies, gap)
			}
		})
	}
}

func (s *stubLegion) stopPublisher() {
	run := s.publisher
	if run == nil {
		return
	}
	s.mu.Lock()
	s.phaseCtx = nil
	s.mu.Unlock()
	run.cancel()
	if run.transport.close != nil {
		run.transport.close()
	}
	run.loops.Wait()
	if run.receipts != nil {
		run.receipts.finish(run.tail, time.Now().UTC(), run.openError)
	}
	s.publisher = nil
}

func (s *stubLegion) publish(ctx context.Context, open func(context.Context) (stubLegionTransport, error)) {
	s.publishMu.Lock()
	s.publishCtx, s.open = ctx, open
	s.projects = make([]stubLegionProjectPublisher, len(s.opts.projects))
	for i, p := range s.opts.projects {
		s.projects[i] = stubLegionProjectPublisher{day: p, state: s.states[p.Project],
			schedule: stubLegionScheduleOf(p, s.opts.multiple, mathrand.New(mathrand.NewPCG(stubSampleDraws, uint64(4*i+1)))),
			changes:  mathrand.New(mathrand.NewPCG(stubSampleDraws, uint64(4*i+2))), phaseDraws: uint64(4*i + 3), phaseChanges: uint64(4*i + 4)}
	}
	s.mu.Lock()
	publishing := s.publishing
	s.mu.Unlock()
	s.startPublisher(publishing)
	s.readyOnce.Do(func() { close(s.ready) })
	s.publishMu.Unlock()
	defer func() {
		s.publishMu.Lock()
		defer s.publishMu.Unlock()
		s.stopPublisher()
		s.publishCtx = nil
	}()
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		s.mu.Lock()
		publishing, changed, phase := s.publishing, s.changed, s.phaseCtx
		s.mu.Unlock()
		var ended <-chan struct{}
		if phase != nil {
			ended = phase.Done()
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-ended:
			if ctx.Err() != nil {
				return
			}
			if errors.Is(phase.Err(), context.DeadlineExceeded) {
				s.holdAfter(changed, publishing)
			}
		case <-tick.C:
			last, _ := s.lastFailure.Load().(string)
			s.lg.Printf("published %d state messages, %d failed (the last failure: %s)", s.counts.of(stubLegionKey).published.Load(),
				s.counts.of(stubLegionKey).failedPublishes.Load(), cmp.Or(last, "none"))
		}
	}
}

func (s *stubLegion) holdAfter(changed chan struct{}, phase stubLegionPublishing) {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	s.mu.Lock()
	active := s.changed == changed
	s.mu.Unlock()
	if !active {
		return
	}
	s.stopPublisher()
	s.mu.Lock()
	s.publishing = stubLegionPublishing{Mode: stubLegionHold}
	close(s.changed)
	s.changed = make(chan struct{})
	s.mu.Unlock()
	s.lg.Printf("publishing: the phase's %s is up, so %s", phase.For, (stubLegionPublishing{Mode: stubLegionHold}).says())
}

type stubLegionOptions struct {
	listen, dispatchURL, natsURL string
	tokens                       map[string]string
	multiple                     float64
	projects                     []stubLegionProject
	draws                        *stubDraws[stubLegionAnswer]
	answerTime                   standIn
	describe                     bool
	hold                         bool
}

func stubLegionScheduleOf(p stubLegionProject, multiple float64, r *mathrand.Rand) stubLegionSchedule {
	return stubLegionSchedule{r: r, events: p.EventsPerDay * multiple / 86400, gaps: float64(p.WholeReadsPerDay) * multiple / 86400}
}

func stubLegionArgs(args []string) (stubLegionOptions, error) {
	fs := newCommandFlagSet("stub-legion", "", "")
	listen := fs.String("listen", "127.0.0.1:8782", "address to serve http on: the state_url every project's Legion setting names, which DISPATCH_LEGION_STATE_TOKEN_URLS binds each project's bearer to")
	tokenFile := fs.String("token-file", "", "file holding a JSON object of each project key of -sample to the read-only bearer Dispatch presents for it, the file of that key in DISPATCH_LEGION_STATE_TOKEN_DIR (required, but with -describe)")
	samplePath := fs.String("sample", "", "production's record of the named day (required): JSON {day, source, lines}, at most 1 MiB, each line the textPayload of one of Dispatch's \"legion intake: whole read\" lines, holding only "+strings.Join(stubLegionSampleFields, ", "))
	natsURL := fs.String("nats", "", "the copy's NATS, whose notification stream takes the state messages (required, but with -describe)")
	multiple := fs.Float64("multiple", 1, "how many times each project's day the stand-in publishes, more than 0, until POST "+stubLegionPublishingRoute+" sets otherwise")
	dispatchURL := fs.String("dispatch-url", "http://127.0.0.1:8766", "the dispatch_url every state's settings carry, which Dispatch requires of a good read")
	describe := fs.Bool("describe", false, "print the answer time the stand-in applies, as stand-ins.json names it, and each project's day as the sample gives it, and exit")
	hold := fs.Bool("hold", false, "publish nothing until POST "+stubLegionPublishingRoute+" sets a mode, as for servers started again with no load")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen stub-legion -sample <file> -token-file <path> -nats <url> [-listen <addr>] [-multiple <m>] [-dispatch-url <url>] [-hold] [-describe]")
		_, _ = fmt.Fprintln(fs.Output(), "Serves over http the whole read of each project's Legion daemon the sample names, after the time")
		_, _ = fmt.Fprintln(fs.Output(), "and at the size drawn from its whole reads of the named day, and publishes its state events of the day")
		_, _ = fmt.Fprintln(fs.Output(), "and a gap for each of its whole reads, -multiple times: point each project's Legion setting at it.")
		_, _ = fmt.Fprintln(fs.Output(), "POST "+stubLegionPublishingRoute+"?mode=hold publishes nothing; ?mode=phase&copies=M&for=T publishes each")
		_, _ = fmt.Fprintln(fs.Output(), "project's day at multiple 1 for T, each message M times as M transactions, then nothing; ?mode=window")
		_, _ = fmt.Fprintln(fs.Output(), "publishes at -multiple again. The pre-window phase sets hold at its step 2, phase at step 3, window at step 7.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return stubLegionOptions{}, err
	}
	switch {
	case fs.NArg() > 0:
		return stubLegionOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *listen == "":
		return stubLegionOptions{}, errors.New("-listen is required")
	case *samplePath == "":
		return stubLegionOptions{}, errors.New("-sample is required: production's record holds the day's whole reads, so the stand-in states no fallback")
	case !(*multiple > 0) || math.IsInf(*multiple, 0):
		return stubLegionOptions{}, fmt.Errorf("-multiple must be more than 0, not %g: a stand-in that publishes nothing stands for no daemon", *multiple)
	case !*describe && *natsURL == "":
		return stubLegionOptions{}, errors.New("-nats is required: the copy's NATS, which takes the state messages")
	}
	sample, err := readStubSample(*samplePath)
	if err != nil {
		return stubLegionOptions{}, fmt.Errorf("-sample: %w", err)
	}
	opts := stubLegionOptions{listen: *listen, dispatchURL: *dispatchURL, natsURL: *natsURL, multiple: *multiple, describe: *describe, hold: *hold}
	if opts.projects, opts.draws, opts.answerTime, err = stubLegionSample(sample); err != nil {
		return stubLegionOptions{}, fmt.Errorf("-sample %s: %w", *samplePath, err)
	}
	if *describe {
		return opts, nil
	}
	if *tokenFile == "" {
		return stubLegionOptions{}, errors.New("-token-file is required: the bearer Dispatch presents for each project (DISPATCH_LEGION_STATE_TOKEN_DIR)")
	}
	raw, err := os.ReadFile(*tokenFile)
	if err != nil {
		return stubLegionOptions{}, fmt.Errorf("-token-file: %w", err)
	}
	if err := json.Unmarshal(raw, &opts.tokens); err != nil {
		return stubLegionOptions{}, fmt.Errorf("-token-file is no object of project key to bearer: %w", err)
	}
	seen := map[string]bool{}
	for _, p := range opts.projects {
		token := opts.tokens[p.Project]
		if strings.TrimSpace(token) == "" || seen[token] {
			return stubLegionOptions{}, fmt.Errorf("-token-file gives %s no bearer of its own, so no whole read of it could be answered", p.Project)
		}
		seen[token] = true
	}
	if len(opts.tokens) != len(opts.projects) {
		return stubLegionOptions{}, fmt.Errorf("-token-file names %d projects, and -sample %d: each bearer is for a project the sample names", len(opts.tokens), len(opts.projects))
	}
	return opts, nil
}

type stubLegionDescription struct {
	Legion   standIn             `json:"legion"`
	Projects []stubLegionProject `json:"projects"`
}

func openStubLegionPublisher(ctx context.Context, url string, options ...nats.Option) (stubLegionTransport, error) {
	if err := ctx.Err(); err != nil {
		return stubLegionTransport{}, err
	}
	trace := &publicationTrace{}
	opts, err := publicationOptions(url, trace, append([]nats.Option{nats.Name("loadgen-stub-legion"), nats.MaxReconnects(-1)}, options...))
	if err != nil {
		return stubLegionTransport{}, fmt.Errorf("nats options: %w", natsconn.ConnectionError(err))
	}
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining <= 0 {
			return stubLegionTransport{}, context.DeadlineExceeded
		} else if remaining < opts.Timeout {
			opts.Timeout = remaining
		}
	}
	nc, err := opts.Connect()
	if err != nil {
		return stubLegionTransport{}, fmt.Errorf("nats connect: %w", natsconn.ConnectionError(err))
	}
	js, err := nc.JetStream()
	if err != nil {
		nc.Close()
		return stubLegionTransport{}, fmt.Errorf("jetstream: %w", err)
	}
	if err := ctx.Err(); err != nil {
		nc.Close()
		return stubLegionTransport{}, err
	}
	var closed sync.Once
	return stubLegionTransport{
		publish: func(callCtx context.Context, msg *nats.Msg) error {
			if nc.IsClosed() {
				return nats.ErrConnectionClosed
			}
			call, cancel := context.WithTimeout(callCtx, 5*time.Second)
			defer cancel()
			_, err := js.PublishMsg(msg, nats.Context(call))
			return err
		},
		close: func() { closed.Do(nc.Close) },
		trace: trace,
	}, nil
}

func runStubLegion(args []string) error {
	opts, err := stubLegionArgs(args)
	if err != nil {
		return err
	}
	if opts.describe {
		return json.NewEncoder(os.Stdout).Encode(stubLegionDescription{Legion: opts.answerTime, Projects: opts.projects})
	}
	lg := newLogger("stub-legion")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	initial, err := openStubLegionPublisher(ctx, opts.natsURL)
	if err != nil {
		return err
	}
	defer initial.close()
	ln, err := net.Listen("tcp", opts.listen)
	if err != nil {
		return err
	}
	defer func() { _ = ln.Close() }()
	stand := newStubLegion(opts, lg)
	publisherDone := make(chan struct{})
	server := &http.Server{Handler: stand.handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = server.Close()
	}()
	go func() {
		first := true
		stand.publish(ctx, func(openCtx context.Context) (stubLegionTransport, error) {
			if first {
				first = false
				return initial, nil
			}
			return openStubLegionPublisher(openCtx, opts.natsURL)
		})
		close(publisherDone)
	}()
	select {
	case <-stand.ready:
	case <-publisherDone:
		return ctx.Err()
	}
	standInServing(lg, "http", ln.Addr(), fmt.Sprintf("the Legion daemons of %d projects; %s", len(opts.projects), opts.answerTime.says()))
	for _, p := range opts.projects {
		lg.Printf("%s: %d issues; of production's day %g events and %d whole reads, which it publishes %g times as events and gaps",
			p.Project, p.Issues, p.EventsPerDay, p.WholeReadsPerDay, opts.multiple)
	}
	serveErr := server.Serve(ln)
	stop()
	<-publisherDone
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return serveErr
	}
	return nil
}
