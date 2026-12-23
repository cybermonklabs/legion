package main

// loadgen stub-legion: the Legion daemons production's Dispatch reads, stood in for a copy of
// production. Production's Dispatch reads each project's daemon whole (GET /legion/v1/state, at
// the URL the project's Legion setting names, presenting the project's read-only bearer) for the
// reasons its Legion state intake names (internal/dispatch/legion, whole_read.go), and takes each
// daemon's state events from its state lane, notifications.legion.<token>.state, on the durable
// legion-state-events; the copy may reach no daemon of production's.
//
// The stand-in is one daemon for each project its sample names, served on one address: it tells
// the projects apart by the bearer Dispatch presents (DISPATCH_LEGION_STATE_TOKEN_DIR holds one
// for each project, and -token-file the same). Each answer is a state document Dispatch's whole
// read takes as a good read, in Dispatch's own types (legion.State): the project's issues, a
// stateSeq, stateId and stateRun, and a dispatch_url, padded with a member no reader decodes to the
// size drawn with its time.
//
// Its sample (-sample) is Dispatch's own "legion intake: whole read" lines of one named day, each
// with the read's duration and bytes. Each answer waits a time and is the size drawn together from
// one line of its project's (or every line's, for a project with none). A line's duration is the
// call's whole time as Dispatch measured it, its own read and decode of the body among it, so the
// copy's whole reads take at least production's time. A line of a failed read is answered as one:
// 503 with a body of its size, which Dispatch's read records as failed, unless only Dispatch's
// record of it failed (its error "record: ..."), where the daemon's answer was a good one. From the
// same lines the stand-in reads each project's day: its whole reads, its events from the stateSeq of
// its first and last good read of one store, and the issues its smallest answer holds. It
// publishes, on the copy's NATS, each project's events of the day and a gap for each of its whole
// reads of the day, both times -multiple, as one Poisson process: each message is one transaction
// of one change event, and a gap skips one sequence, as a stream that lost an event does, so
// Dispatch reads the project whole. Production's record counts events, not the transactions that
// carried them, so the copy applies at least the day's transactions at the multiple. A project with
// fewer than two good reads of one store has no rate of events in the record, and the stand-in
// publishes only its gaps. A message it fails to publish is counted on its served route.
//
// The pre-window phase sets how it publishes (stubLegionPublishingRoute): nothing from the phase's
// step 2, so the worker's stop holds only what the phase feeds; in step 3, each project's day at
// multiple 1 for the phase's time, from a fixed seed, so a phase at multiple M draws the same
// messages as one at multiple 1, each message M times, each copy a transaction of its own and so a
// message id of its own, as the phase sends each write M times; and at -multiple again from step 7.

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

// stubLegionWholeReadLine is the message of the line Dispatch's intake logs for each whole read
// it records (legion's wholeReadLine), the line a sample holds.
const stubLegionWholeReadLine = "legion intake: whole read"

// stubLegionStateRoute is the daemon route a whole read reads (legion.StatePath).
const stubLegionStateRoute = "GET " + legion.StatePath

// stubLegionSchemaVersion is the schema version every state the stand-in serves names: one
// store, never migrated.
const stubLegionSchemaVersion int64 = 1

// stubLegionPadding is the member a state is padded with to its drawn size, which Dispatch's
// loose decode ignores.
const stubLegionPadding = "loadgenPadding"

// stubLegionIssueKey is the longest issue key a state names: the longest project key and a
// six-digit number, so the bytes of one issue never undercount the state a project's answer holds.
const stubLegionIssueKey = "ABCDEFGHIJ-100000"

// stubLegionPhases are the phases a change event moves an issue through, in turn.
var stubLegionPhases = []string{legion.PhaseAdmitted, legion.PhasePlanning, legion.PhaseImplementing,
	legion.PhaseTesting, legion.PhaseReviewing, legion.PhaseMerging, legion.PhaseDone}

var stubLegionProjectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

// stubLegionAnswer is one whole read of the sample: how long it took, how many bytes it read, and
// whether the daemon's answer failed it.
type stubLegionAnswer struct {
	took   time.Duration
	size   int
	failed bool
}

// stubLegionProject is one project's day as the sample gives it.
type stubLegionProject struct {
	Project          string  `json:"project"`
	EventsPerDay     float64 `json:"events_per_day"`
	WholeReadsPerDay int     `json:"whole_reads_per_day"`
	Issues           int     `json:"issues"`
}

// stubLegionRead is one line of the sample: when, of which project, whether it was a good read,
// the stateSeq (-1 for none) and stateId it found, and its answer.
type stubLegionRead struct {
	at      time.Time
	project string
	ok      bool
	seq     int64
	stateID string
	answer  stubLegionAnswer
}

// stubLegionSample reads sample's lines, each one of Dispatch's whole read lines of the sample's
// day, into each project's day, in project order, the draws of each project's answers and the
// answer time of every line. A project's issues are those its smallest state answer holds; a
// failed read's answer holds no state.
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

// stubLegionSampleFields are the fields of a whole read line the stand-in reads, all a sample's
// line holds: the line also names the read's reasons, its start and, for a read whose bearer is
// bound to no URL, the daemon URLs, which the stand-in does not read.
var stubLegionSampleFields = []string{"time", "msg", "project", "ok", "error", "stateSeq", "stateId", "bytes", "duration"}

// stubLegionRecordFailure starts the error of a read whose daemon answered well and whose record
// Dispatch's database refused (legion's finishWhole).
const stubLegionRecordFailure = "record: "

// stubLegionLine reads line i of sample as one of Dispatch's whole read lines.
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

// stubLegionEventsPerDay is the events a day of a project whose reads these are: the stateSeq its
// last good read found less its first good read's of the same store, over the time between them;
// 0 where the store has fewer than two good reads at different times.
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

// stubLegionIssueOf is the issue key as a state the stand-in serves holds it, at the phase of
// stubLegionPhases phase names: a claim of its architect and of two workers, as a worked issue
// carries.
func stubLegionIssueOf(key string, phase int) legion.Issue {
	released := legion.Claim{State: "released"}
	return legion.Issue{Key: key, Phase: stubLegionPhases[phase], Architect: &released,
		Workers: map[string]legion.Worker{"implementer": {Claim: released}, "reviewer": {Claim: released}}}
}

// stubLegionIssueBytes is how many bytes one issue adds to a state: its entry under the longest
// key a state names, and the comma between entries.
func stubLegionIssueBytes() int {
	b, err := json.Marshal(map[string]legion.Issue{stubLegionIssueKey: stubLegionIssueOf(stubLegionIssueKey, 0)})
	if err != nil {
		panic(err)
	}
	return len(b) - 1
}

// stubLegionSchedule draws a project's messages: events and gaps a second, as one Poisson process
// whose every arrival is a gap with the gaps' share of the rate.
type stubLegionSchedule struct {
	r            *mathrand.Rand
	events, gaps float64
}

// next is how long after the last message the next one comes, and whether it is a gap.
func (s *stubLegionSchedule) next() (time.Duration, bool) {
	rate := s.events + s.gaps
	return time.Duration(s.r.ExpFloat64() / rate * float64(time.Second)), s.r.Float64()*rate < s.gaps
}

// stubLegionState is one project's daemon: its store and run, its newest state sequence, and the
// phase of each of its issues.
type stubLegionState struct {
	project, stateID, run string

	mu     sync.Mutex
	seq    int64
	phases []int
}

// newStubLegionState is project's daemon holding issues issues, its boot committed as sequence 1,
// which a daemon commits before any other event.
func newStubLegionState(project string, issues int) *stubLegionState {
	return &stubLegionState{project: project, stateID: stubLegionUUID(), run: stubLegionUUID(), seq: 1, phases: make([]int, issues)}
}

func (s *stubLegionState) currentSeq() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seq
}

// stubLegionUUID is a fresh random UUID, as a daemon names its store and its run.
func stubLegionUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// stubLegionMessage is one message of a daemon's state lane, in the members Dispatch reads
// (legion's stateMessage).
type stubLegionMessage struct {
	Project  string             `json:"project"`
	Run      string             `json:"run"`
	StateID  string             `json:"stateId"`
	FirstSeq int64              `json:"firstSeq"`
	Seq      int64              `json:"seq"`
	At       time.Time          `json:"at"`
	Events   []stubLegionChange `json:"events"`
}

// stubLegionChange is one change event, of an issue's phase.
type stubLegionChange struct {
	Seq     int64             `json:"seq"`
	Kind    string            `json:"kind"`
	Issue   string            `json:"issue"`
	Changes []json.RawMessage `json:"changes"`
}

// change moves issue i (of its issues, taken modulo their count) to its next phase in a
// transaction committed at at, and is its message: the sequence after the newest, or, for a gap,
// the one after that.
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

// document is the state the daemon serves now, reflecting every event to its newest sequence,
// with dispatchURL in its settings, padded to size bytes where it holds fewer.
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

// natsMsg is m as a daemon's publish leaves it on the notification stream: the envelope the
// listener's publish route builds (contracts.MessageEnvelope) on the project's state lane, its
// payload the message, under a Nats-Msg-Id of its store and sequence.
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

// stubLegionToken is a project's token on the bus, as a daemon names its state lane: its key
// lowercased, every character but a letter or digit dropped.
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

// stubLegionPublishingRoute is where the pre-window phase sets how the stand-in publishes
// (stubLegion.control).
const stubLegionPublishingRoute = "/loadgen/publishing"

// How the stand-in publishes: each project's day at -multiple, as the window takes it; nothing,
// from the pre-window phase's step 2 to its step 7; and the phase's step 3 (stubLegionPublishing).
const (
	stubLegionWindow = "window"
	stubLegionHold   = "hold"
	stubLegionPhase  = "phase"
)

// stubLegionPublishing is how the stand-in publishes: its mode, and for the phase the copies of
// each message and how long it publishes before it holds.
type stubLegionPublishing struct {
	Mode   string        `json:"mode"`
	Copies int           `json:"copies,omitempty"`
	For    time.Duration `json:"-"`
}

// stubLegion is the stand-in: each project's daemon, the project each bearer reads, the answers
// each project's whole read draws from, the count of what it served and failed to publish, how it
// publishes, and what it published.
type stubLegion struct {
	opts      stubLegionOptions
	states    map[string]*stubLegionState
	byToken   map[string]string
	lg        *log.Logger
	counts    *standInCounts
	publishMu sync.Mutex

	mu         sync.Mutex
	publishing stubLegionPublishing
	changed    chan struct{}

	published   atomic.Int64
	lastFailure atomic.Value
}

func newStubLegion(opts stubLegionOptions, lg *log.Logger) *stubLegion {
	s := &stubLegion{opts: opts, states: map[string]*stubLegionState{}, byToken: map[string]string{}, lg: lg,
		publishing: stubLegionPublishing{Mode: stubLegionWindow}, changed: make(chan struct{})}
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

// handler serves the state route behind the count of what it served, and the route that sets how
// it publishes, which no count holds.
func (s *stubLegion) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(stubLegionPublishingRoute, s.control)
	mux.Handle("/", s.counts)
	return mux
}

// control sets how the stand-in publishes, from the query: mode=hold publishes nothing;
// mode=phase&copies=M&for=T publishes each project's day at multiple 1 for T, each message M times,
// then holds; mode=window publishes at -multiple. It answers what it set.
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

// says is how p publishes, in words.
func (p stubLegionPublishing) says() string {
	switch p.Mode {
	case stubLegionHold:
		return "nothing, until the window"
	case stubLegionPhase:
		return fmt.Sprintf("each project's day at multiple 1 for %s, each message %d times, then nothing", p.For, p.Copies)
	}
	return "each project's day at the run's multiple"
}

// setPublishing makes p how the stand-in publishes, and wakes publish to it.
func (s *stubLegion) setPublishing(p stubLegionPublishing) {
	s.publishMu.Lock()
	defer s.publishMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.publishing = p
	close(s.changed)
	s.changed = make(chan struct{})
}

// serveState answers a whole read with the state of the project whose bearer it presents, after
// the time and at the size drawn from that project's answers, or 403, as a daemon answers a caller
// presenting none of its credentials. An answer drawn from a failed read is a 503 of its size,
// which Dispatch records as a failed read, as production's was: the daemon's answer, counted so.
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

// publishOne publishes copies messages of state's daemon, each a transaction of its own changing
// issue i, gaps or not; a message it fails to publish is counted.
func (s *stubLegion) publishOne(publish func(*nats.Msg) error, state *stubLegionState, i, copies int, gap bool) {
	for range copies {
		msg, err := state.change(i, time.Now().UTC(), gap).natsMsg()
		if err == nil {
			err = publish(msg)
		}
		if err != nil {
			s.counts.failedPublish(stubLegionKey)
			s.lastFailure.Store(err.Error())
			continue
		}
		s.published.Add(1)
	}
}

// publish publishes as the stand-in is set to (stubLegionPublishing) until ctx ends, each message
// published with publish, and says each minute what it published. At the window's multiple, each
// project's schedule (stubLegionOptions.schedule) goes on across holds; a phase draws each
// project's day at multiple 1 afresh from fixed seeds, so every phase of one sample draws the same
// messages, and holds once its time is up.
func (s *stubLegion) publish(ctx context.Context, publish func(*nats.Msg) error) {
	type project struct {
		day                      stubLegionProject
		state                    *stubLegionState
		schedule                 stubLegionSchedule
		changes                  *mathrand.Rand
		phaseDraws, phaseChanges uint64
	}
	projects := make([]project, len(s.opts.projects))
	for i, p := range s.opts.projects {
		projects[i] = project{day: p, state: s.states[p.Project],
			schedule: stubLegionScheduleOf(p, s.opts.multiple, mathrand.New(mathrand.NewPCG(stubSampleDraws, uint64(4*i+1)))),
			changes:  mathrand.New(mathrand.NewPCG(stubSampleDraws, uint64(4*i+2))), phaseDraws: uint64(4*i + 3), phaseChanges: uint64(4*i + 4)}
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				last, _ := s.lastFailure.Load().(string)
				s.lg.Printf("published %d state messages, %d failed (the last failure: %s)", s.published.Load(),
					s.counts.of(stubLegionKey).failedPublishes.Load(), cmp.Or(last, "none"))
			}
		}
	})
	defer wg.Wait()
	for {
		s.mu.Lock()
		publishing, changed := s.publishing, s.changed
		s.mu.Unlock()
		var run context.Context
		var stop context.CancelFunc
		if publishing.Mode == stubLegionPhase {
			run, stop = context.WithTimeout(ctx, publishing.For)
		} else {
			run, stop = context.WithCancel(ctx)
		}
		var loops sync.WaitGroup
		for i := range projects {
			p := &projects[i]
			schedule, changes, copies := &p.schedule, p.changes, 1
			switch publishing.Mode {
			case stubLegionHold:
				continue
			case stubLegionPhase:
				phase := stubLegionScheduleOf(p.day, 1, mathrand.New(mathrand.NewPCG(stubSampleDraws, p.phaseDraws)))
				schedule, changes, copies = &phase, mathrand.New(mathrand.NewPCG(stubSampleDraws, p.phaseChanges)), publishing.Copies
			}
			loops.Go(func() {
				next := time.Now()
				for {
					wait, gap := schedule.next()
					next = next.Add(wait)
					if !sleepUntil(run, next) {
						return
					}
					s.publishMu.Lock()
					s.mu.Lock()
					active := s.changed == changed
					s.mu.Unlock()
					if active && run.Err() == nil {
						s.publishOne(publish, p.state, changes.IntN(len(p.state.phases)), copies, gap)
					}
					s.publishMu.Unlock()
				}
			})
		}
		select {
		case <-changed:
		case <-run.Done():
		}
		stop()
		loops.Wait()
		if ctx.Err() != nil {
			return
		}
		if publishing.Mode == stubLegionPhase && errors.Is(run.Err(), context.DeadlineExceeded) {
			s.holdAfter(changed, publishing)
		}
	}
}

// holdAfter holds once the phase publishing set at changed has had its time, unless another
// publishing was set since.
func (s *stubLegion) holdAfter(changed chan struct{}, phase stubLegionPublishing) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.changed != changed {
		return
	}
	s.publishing = stubLegionPublishing{Mode: stubLegionHold}
	close(s.changed)
	s.changed = make(chan struct{})
	s.lg.Printf("publishing: the phase's %s is up, so %s", phase.For, s.publishing.says())
}

// stubLegionOptions is what `loadgen stub-legion` was given, its files read.
type stubLegionOptions struct {
	listen, dispatchURL, natsURL string
	tokens                       map[string]string
	multiple                     float64
	projects                     []stubLegionProject
	draws                        *stubDraws[stubLegionAnswer]
	answerTime                   standIn
	describe                     bool
}

// stubLegionScheduleOf is p's messages a second at multiple: its events of the day and one gap for
// each of its whole reads of the day, each drawn from r.
func stubLegionScheduleOf(p stubLegionProject, multiple float64, r *mathrand.Rand) stubLegionSchedule {
	return stubLegionSchedule{r: r, events: p.EventsPerDay * multiple / 86400, gaps: float64(p.WholeReadsPerDay) * multiple / 86400}
}

// stubLegionArgs is what `loadgen stub-legion` was given, its files read, so a test reads what a
// command line resolves to.
func stubLegionArgs(args []string) (stubLegionOptions, error) {
	fs := newCommandFlagSet("stub-legion", "", "")
	listen := fs.String("listen", "127.0.0.1:8782", "address to serve http on: the state_url every project's Legion setting names, which DISPATCH_LEGION_STATE_TOKEN_URLS binds each project's bearer to")
	tokenFile := fs.String("token-file", "", "file holding a JSON object of each project key of -sample to the read-only bearer Dispatch presents for it, the file of that key in DISPATCH_LEGION_STATE_TOKEN_DIR (required, but with -describe)")
	samplePath := fs.String("sample", "", "production's record of the named day (required): JSON {day, source, lines}, at most 1 MiB, each line the textPayload of one of Dispatch's \"legion intake: whole read\" lines, holding only "+strings.Join(stubLegionSampleFields, ", "))
	natsURL := fs.String("nats", "", "the copy's NATS, whose notification stream takes the state messages (required, but with -describe)")
	multiple := fs.Float64("multiple", 1, "how many times each project's day the stand-in publishes, more than 0, until POST "+stubLegionPublishingRoute+" sets otherwise")
	dispatchURL := fs.String("dispatch-url", "http://127.0.0.1:8766", "the dispatch_url every state's settings carry, which Dispatch requires of a good read")
	describe := fs.Bool("describe", false, "print the answer time the stand-in applies, as stand-ins.json names it, and each project's day as the sample gives it, and exit")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen stub-legion -sample <file> -token-file <path> -nats <url> [-listen <addr>] [-multiple <m>] [-dispatch-url <url>] [-describe]")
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
	opts := stubLegionOptions{listen: *listen, dispatchURL: *dispatchURL, natsURL: *natsURL, multiple: *multiple, describe: *describe}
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

// stubLegionDescription is what -describe prints: the answer time, under the stand-in's
// stand-ins.json key, and each project's day.
type stubLegionDescription struct {
	Legion   standIn             `json:"legion"`
	Projects []stubLegionProject `json:"projects"`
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
	nc, err := nats.Connect(opts.natsURL, nats.Name("loadgen-stub-legion"), nats.MaxReconnects(-1))
	if err != nil {
		return fmt.Errorf("nats connect: %w", natsconn.ConnectionError(err))
	}
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		return fmt.Errorf("jetstream: %w", err)
	}
	ln, err := net.Listen("tcp", opts.listen)
	if err != nil {
		return err
	}
	stand := newStubLegion(opts, lg)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	server := &http.Server{Handler: stand.handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = server.Close()
	}()
	go stand.publish(ctx, func(msg *nats.Msg) error { _, err := js.PublishMsg(msg); return err })
	standInServing(lg, "http", ln.Addr(), fmt.Sprintf("the Legion daemons of %d projects; %s", len(opts.projects), opts.answerTime.says()))
	for _, p := range opts.projects {
		lg.Printf("%s: %d issues; of production's day %g events and %d whole reads, which it publishes %g times as events and gaps",
			p.Project, p.Issues, p.EventsPerDay, p.WholeReadsPerDay, opts.multiple)
	}
	if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
