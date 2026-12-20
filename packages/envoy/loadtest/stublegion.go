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
// copy's whole reads take at least production's time. From the same lines the stand-in reads each
// project's day: its whole reads, its events from the stateSeq of its first and last good read of
// one store, and the issues its smallest answer holds. It publishes, on the copy's NATS, each
// project's events of the day and a gap for each of its whole reads of the day, both times
// -multiple, as one Poisson process: each message is one transaction of one change event, and a
// gap skips one sequence, as a stream that lost an event does, so Dispatch reads the project whole.
// Production's record counts events, not the transactions that carried them, so the copy applies
// at least the day's transactions at the multiple. A project with fewer than two good reads of one
// store has no rate of events in the record, and the stand-in publishes only its gaps.

import (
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

// stubLegionKey is the Legion daemons' key in stand-ins.json.
const stubLegionKey = "legion"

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

// stubLegionAnswer is one whole read of the sample: how long it took and how many bytes it read.
type stubLegionAnswer struct {
	took time.Duration
	size int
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
// answer time of every line.
func stubLegionSample(sample stubSample) ([]stubLegionProject, *stubDraws[stubLegionAnswer], standIn, error) {
	byProject := map[string][]stubLegionRead{}
	draws := newStubDraws[stubLegionAnswer]()
	times := make([]time.Duration, 0, len(sample.Lines))
	for i, raw := range sample.Lines {
		read, err := stubLegionLine(sample, i, raw)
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
		smallest := reads[0].answer.size
		for _, r := range reads {
			smallest = min(smallest, r.answer.size)
		}
		projects = append(projects, stubLegionProject{Project: project, EventsPerDay: stubLegionEventsPerDay(reads),
			WholeReadsPerDay: len(reads), Issues: max(smallest/issue, 1)})
	}
	return projects, draws, answerTime, nil
}

// stubLegionLine reads line i of sample as one of Dispatch's whole read lines.
func stubLegionLine(sample stubSample, i int, raw json.RawMessage) (stubLegionRead, error) {
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return stubLegionRead{}, fmt.Errorf("line %d is no text line: %w", i+1, err)
	}
	fields, err := parseLineFields(text)
	if err != nil {
		return stubLegionRead{}, fmt.Errorf("line %d: %w", i+1, err)
	}
	values := make(map[string]string, len(fields))
	for _, f := range fields {
		values[f.Key] = f.Value
	}
	if values["msg"] != stubLegionWholeReadLine {
		return stubLegionRead{}, fmt.Errorf("line %d says %q, which is not Dispatch's %q line", i+1, values["msg"], stubLegionWholeReadLine)
	}
	at, _ := time.Parse(time.RFC3339, values["time"])
	if err := sample.onDay(i, at); err != nil {
		return stubLegionRead{}, err
	}
	read := stubLegionRead{at: at, project: values["project"], ok: values["ok"] == "true", seq: -1, stateID: values["stateId"]}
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

// change moves one issue drawn from r to its next phase in a transaction committed at at, and is
// its message: the sequence after the newest, or, for a gap, the one after that.
func (s *stubLegionState) change(r *mathrand.Rand, at time.Time, gap bool) stubLegionMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	if gap {
		s.seq++
	}
	s.seq++
	i := r.IntN(len(s.phases))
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

// stubLegion is the stand-in: each project's daemon, the project each bearer reads, the answers
// each project's whole read draws from, and what it published.
type stubLegion struct {
	opts    stubLegionOptions
	states  map[string]*stubLegionState
	byToken map[string]string
	lg      *log.Logger

	published, failed atomic.Int64
	lastFailure       atomic.Value
}

func newStubLegion(opts stubLegionOptions, lg *log.Logger) *stubLegion {
	s := &stubLegion{opts: opts, states: map[string]*stubLegionState{}, byToken: map[string]string{}, lg: lg}
	for _, p := range opts.projects {
		s.states[p.Project] = newStubLegionState(p.Project, p.Issues)
	}
	for project, token := range opts.tokens {
		s.byToken[token] = project
	}
	return s
}

// handler serves the state route behind the count of what it answered and refused.
func (s *stubLegion) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(stubLegionStateRoute, s.serveState)
	return countStandIn(mux, s.lg, func(*http.Request) string { return stubLegionKey }, stubLegionKey)
}

// serveState answers a whole read with the state of the project whose bearer it presents, after
// the time and at the size drawn from that project's answers, or 403, as a daemon answers a caller
// presenting none of its credentials.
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
	timer := time.NewTimer(answer.took)
	select {
	case <-timer.C:
	case <-r.Context().Done():
		timer.Stop()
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

// publishOne publishes the next message of state's daemon, a gap or not, its change drawn from r.
func (s *stubLegion) publishOne(publish func(*nats.Msg) error, state *stubLegionState, r *mathrand.Rand, gap bool) error {
	msg, err := state.change(r, time.Now().UTC(), gap).natsMsg()
	if err == nil {
		err = publish(msg)
	}
	if err != nil {
		s.failed.Add(1)
		s.lastFailure.Store(err.Error())
		return err
	}
	s.published.Add(1)
	return nil
}

// publish runs each project's schedule (stubLegionOptions.schedule) until ctx ends, each message
// published with publish, and says each minute what it published.
func (s *stubLegion) publish(ctx context.Context, publish func(*nats.Msg) error) {
	var wg sync.WaitGroup
	for i, p := range s.opts.projects {
		schedule := s.opts.schedule(p, mathrand.New(mathrand.NewPCG(stubSampleDraws, uint64(2*i+1))))
		state, changes := s.states[p.Project], mathrand.New(mathrand.NewPCG(stubSampleDraws, uint64(2*i+2)))
		wg.Go(func() {
			next := time.Now()
			for {
				wait, gap := schedule.next()
				next = next.Add(wait)
				if !sleepUntil(ctx, next) {
					return
				}
				_ = s.publishOne(publish, state, changes, gap)
			}
		})
	}
	wg.Go(func() {
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				last, _ := s.lastFailure.Load().(string)
				s.lg.Printf("published %d state messages, %d failed (the last failure: %s)", s.published.Load(), s.failed.Load(), cmp.Or(last, "none"))
			}
		}
	})
	wg.Wait()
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

// schedule is p's messages a second at the multiple: its events of the day and one gap for each
// of its whole reads of the day, each drawn from r.
func (o stubLegionOptions) schedule(p stubLegionProject, r *mathrand.Rand) stubLegionSchedule {
	return stubLegionSchedule{r: r, events: p.EventsPerDay * o.multiple / 86400, gaps: float64(p.WholeReadsPerDay) * o.multiple / 86400}
}

// stubLegionArgs is what `loadgen stub-legion` was given, its files read, so a test reads what a
// command line resolves to.
func stubLegionArgs(args []string) (stubLegionOptions, error) {
	fs := newCommandFlagSet("stub-legion", "", "")
	listen := fs.String("listen", "127.0.0.1:8782", "address to serve http on: the state_url every project's Legion setting names, which DISPATCH_LEGION_STATE_TOKEN_URLS binds each project's bearer to")
	tokenFile := fs.String("token-file", "", "file holding a JSON object of each project key of -sample to the read-only bearer Dispatch presents for it, the file of that key in DISPATCH_LEGION_STATE_TOKEN_DIR (required, but with -describe)")
	samplePath := fs.String("sample", "", "production's record of the named day (required): JSON {day, source, lines}, each line the textPayload of one of Dispatch's \"legion intake: whole read\" lines")
	natsURL := fs.String("nats", "", "the copy's NATS, whose notification stream takes the state messages (required, but with -describe)")
	multiple := fs.Float64("multiple", 1, "how many times each project's day the stand-in publishes, more than 0")
	dispatchURL := fs.String("dispatch-url", "http://127.0.0.1:8766", "the dispatch_url every state's settings carry, which Dispatch requires of a good read")
	describe := fs.Bool("describe", false, "print the answer time the stand-in applies, as stand-ins.json names it, and each project's day as the sample gives it, and exit")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen stub-legion -sample <file> -token-file <path> -nats <url> [-listen <addr>] [-multiple <m>] [-dispatch-url <url>] [-describe]")
		_, _ = fmt.Fprintln(fs.Output(), "Serves over http the whole read of each project's Legion daemon the sample names, after the time")
		_, _ = fmt.Fprintln(fs.Output(), "and at the size drawn from its whole reads of the named day, and publishes its state events of the day")
		_, _ = fmt.Fprintln(fs.Output(), "and a gap for each of its whole reads, -multiple times: point each project's Legion setting at it.")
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
	lg.Printf("serving http://%s, the Legion daemons of %d projects; %s", ln.Addr(), len(opts.projects), opts.answerTime.says())
	for _, p := range opts.projects {
		lg.Printf("%s: %d issues; of production's day %g events and %d whole reads, which it publishes %g times as events and gaps",
			p.Project, p.Issues, p.EventsPerDay, p.WholeReadsPerDay, opts.multiple)
	}
	if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
