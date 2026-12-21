package main

// The code every stand-in shares: a stand-in is a loadgen command that serves, in place of a
// service production's Dispatch calls, the routes Dispatch calls there, in the shapes it decodes,
// each answer after a time drawn from a sample of production's record of one named day, or after a
// stated fallback where that record lacks the day. Its record (standIn) is what `loadgen stub-<name>
// -describe` prints, what cluster.sh writes into each step's stand-ins.json with what the stand-in
// served in the window, and what the report renders.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"math/big"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The two kinds of a stand-in's answer time: drawn from a sample of production's answers on a
// named day, or the stated fallback where no record of production's answers holds that day.
const (
	standInSample   = "sample"
	standInFallback = "fallback"
)

// standInServedRoute is where each stand-in answers what it served since it started, by its
// stand-ins.json key; cluster.sh reads it at the window's start and end.
const standInServedRoute = "/loadgen/served"

// The key stand-ins.json names each stand-in by, which its served route answers its counts under:
// the report and cluster.sh's replay_stand_ins name each by the same key.
const (
	stubMergeWindowKey    = "merge_window"
	stubChatKey           = "chat"
	stubGatewayKey        = "model_gateway"
	stubIdentityKey       = "identity"
	stubEmbedKey          = "embed"
	stubEmbedDocumentsKey = "embed_documents"
	stubBrokerKey         = "secrets_broker"
	stubLegionKey         = "legion"
	stubFileStoreKey      = "file_store"
)

// stubSampleLimit is the most bytes a stand-in's sample holds: a ConfigMap carries it into the run
// (run-job's, and stub-merge-window-sample), and Kubernetes holds a ConfigMap's data to 1 MiB.
const stubSampleLimit = 1 << 20

// standIn is one stand-in's record: the answer time it applies, a sample's (its day, the window of
// that day where the sample states one, its source, its count of answers and their p50 and p95 in
// seconds, at their whole precision) or the fallback's (its latency and why), and, in a step's
// stand-ins.json, what it served in the window.
type standIn struct {
	AnswerTime string         `json:"answer_time"`
	Day        string         `json:"day,omitempty"`
	From       string         `json:"from,omitempty"`
	To         string         `json:"to,omitempty"`
	Source     string         `json:"source,omitempty"`
	Answers    int            `json:"answers,omitempty"`
	P50Seconds float64        `json:"p50_seconds,omitempty"`
	P95Seconds float64        `json:"p95_seconds,omitempty"`
	Latency    string         `json:"latency,omitempty"`
	Why        string         `json:"why,omitempty"`
	Served     *standInServed `json:"served,omitempty"`
}

// standInServed is what a stand-in served in the window: the answers it gave, the requests it
// refused, the calls whose caller left before an answer was written, and the messages it failed to
// publish, read at the window's start and end; Alive is false where either read found no stand-in.
type standInServed struct {
	Alive           bool  `json:"alive"`
	Answered        int64 `json:"answered"`
	Refused         int64 `json:"refused"`
	Abandoned       int64 `json:"abandoned"`
	FailedPublishes int64 `json:"failed_publishes"`
}

// standInSampled is the answer time of a sample's answers, at least one: their count and their p50
// and p95 by nearest rank, in seconds at their whole precision. A sample whose p50 is no time at all
// is refused: its stand-in would answer at once.
func standInSampled(sample stubSample, delays []time.Duration) (standIn, error) {
	sorted := slices.Clone(delays)
	slices.Sort(sorted)
	seconds := func(p float64) float64 {
		return sorted[max(int(math.Ceil(p*float64(len(sorted))))-1, 0)].Seconds()
	}
	in := standIn{AnswerTime: standInSample, Day: sample.Day, From: sample.From, To: sample.To, Source: sample.Source, Answers: len(sorted),
		P50Seconds: seconds(0.50), P95Seconds: seconds(0.95)}
	if in.P50Seconds <= 0 {
		return standIn{}, fmt.Errorf("half of its %d answers or more took no time, so its stand-in would answer at once", len(sorted))
	}
	return in, nil
}

// standInFallbackOf is the answer time of a stand-in given no sample, which latency, more than no time,
// states, for the reason why.
func standInFallbackOf(latency time.Duration, why string) standIn {
	return standIn{AnswerTime: standInFallback, Latency: latency.String(), Why: why}
}

// standInAnswerFlags are the flags that give a stand-in's answer time for one kind of call:
// -<prefix>sample FILE, production's record of the named day; -<prefix>no-record WHY, the words that
// state why that record lacks the day, which become the fallback's reason; and -<prefix>latency D,
// the fallback's time. atOnce takes a latency of 0, an answer at once, as the local stack's and the
// VM's embedder answer; a report refuses that fallback (refusal), so a run on the copy gives a time.
type standInAnswerFlags struct {
	prefix   string
	sample   *string
	noRecord *string
	latency  *time.Duration
	atOnce   bool
}

// addStandInAnswerFlags registers a kind of call's answer-time flags on fs: record says what the
// sample's lines are, and fallback what the default latency is. A default latency of 0 answers at
// once (atOnce).
func addStandInAnswerFlags(fs *flag.FlagSet, prefix, record string, latency time.Duration, fallback string) *standInAnswerFlags {
	bound := "more than 0"
	if latency == 0 {
		bound = "0 answers at once, which a run on the copy refuses"
	}
	return &standInAnswerFlags{
		prefix:   prefix,
		sample:   fs.String(prefix+"sample", "", "a sample of production's record of one day, which each answer's time is drawn from: JSON {day, source, lines}, with from and to (RFC 3339) where the named day is a window other than its UTC date, at most 1 MiB, "+record),
		noRecord: fs.String(prefix+"no-record", "", "words that state why production's record lacks the named day, given in place of -"+prefix+"sample: each answer then waits -"+prefix+"latency, and the words are the fallback's reason"),
		latency:  fs.Duration(prefix+"latency", latency, "the fallback: how long each answer waits where no -"+prefix+"sample is given, "+bound+"; "+fallback),
		atOnce:   latency == 0,
	}
}

// resolve is the answer time the flags give, read once fs is parsed: the sample's, which read reads
// (keeping its draws), or the fallback's, with -no-record's words as its reason, or noSample where
// neither was given. A sample beside a fallback flag, and a latency of no time, are refused.
func (f *standInAnswerFlags) resolve(fs *flag.FlagSet, noSample string, read func(stubSample) (standIn, error)) (standIn, error) {
	latencySet := false
	fs.Visit(func(fl *flag.Flag) { latencySet = latencySet || fl.Name == f.prefix+"latency" })
	switch {
	case f.atOnce && *f.latency < 0:
		return standIn{}, fmt.Errorf("-%slatency must be 0 or more, not %s", f.prefix, *f.latency)
	case !f.atOnce:
		if err := standInLatency(f.prefix+"latency", *f.latency); err != nil {
			return standIn{}, err
		}
	}
	switch {
	case *f.sample != "" && (latencySet || *f.noRecord != ""):
		return standIn{}, fmt.Errorf("-%slatency and -%sno-record are the fallback for a stand-in given no -%ssample, and both were given", f.prefix, f.prefix, f.prefix)
	case *f.sample == "" && *f.noRecord != "":
		return standInFallbackOf(*f.latency, strings.TrimSpace(*f.noRecord)), nil
	case *f.sample == "":
		return standInFallbackOf(*f.latency, noSample), nil
	}
	sample, err := readStubSample(*f.sample)
	if err != nil {
		return standIn{}, fmt.Errorf("-%ssample: %w", f.prefix, err)
	}
	in, err := read(sample)
	if err != nil {
		return standIn{}, fmt.Errorf("-%ssample %s: %w", f.prefix, *f.sample, err)
	}
	return in, nil
}

// refusal is why in states no answer time a run applied, or "" for one that does.
func (in *standIn) refusal() string {
	switch in.AnswerTime {
	case standInSample:
		if _, err := time.Parse(time.DateOnly, in.Day); err != nil {
			return fmt.Sprintf("names the day %q, which is no date", in.Day)
		}
		if in.Source == "" || in.Answers <= 0 || in.P50Seconds <= 0 || in.P95Seconds < in.P50Seconds {
			return fmt.Sprintf("is a sample without its source, its answers and a p50 at or below its p95 (source %q, %d answers, p50 %g s, p95 %g s)", in.Source, in.Answers, in.P50Seconds, in.P95Seconds)
		}
	case standInFallback:
		if d, err := time.ParseDuration(in.Latency); err != nil || d <= 0 {
			return fmt.Sprintf("is a fallback whose latency %q is no positive duration", in.Latency)
		}
		if in.Why == "" {
			return "is a fallback that gives no reason"
		}
	default:
		return fmt.Sprintf("has the answer time %q, neither %s nor %s", in.AnswerTime, standInSample, standInFallback)
	}
	if s := in.Served; s != nil && (s.Answered < 0 || s.Refused < 0 || s.Abandoned < 0 || s.FailedPublishes < 0) {
		return fmt.Sprintf("served %d answers, %d refusals, %d abandoned calls and %d failed publishes, which are not all counts",
			s.Answered, s.Refused, s.Abandoned, s.FailedPublishes)
	}
	return ""
}

// says is the answer time in one line of the stand-in's log.
func (in standIn) says() string {
	if in.AnswerTime == standInSample {
		return fmt.Sprintf("answer time: drawn from a sample of %d answers of production's on %s (%s), p50 %gs, p95 %gs",
			in.Answers, in.Day, in.Source, in.P50Seconds, in.P95Seconds)
	}
	return fmt.Sprintf("answer time: the fallback %s, since %s", in.Latency, in.Why)
}

// standInLatency refuses a fallback latency flag that states no time: a stand-in that answers at
// once measures no service.
func standInLatency(flag string, latency time.Duration) error {
	if latency <= 0 {
		return fmt.Errorf("-%s must be more than 0, not %s: a stand-in that answers at once stands for no service", flag, latency)
	}
	return nil
}

// stubSampleDayRule is a sample's day, YYYY-MM-DD.
var stubSampleDayRule = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// stubSampleDraws is the fixed seed of a stand-in's draws from its sample, so two runs of one
// sample draw the same answer times, as the GitHub fake's do (drawSeed).
const stubSampleDraws = 1

// stubSample is a stand-in's sample file: production's lines of one named day, as its process
// logged them, and what they were read from. Each stand-in reads its own kind of line from it.
type stubSample struct {
	// Day is the named day the lines were logged on, YYYY-MM-DD.
	Day string `json:"day"`
	// From and To are the named day's window, RFC 3339, where it is not Day's UTC date: the mix's
	// day runs from 04:00Z to 04:00Z. Both or neither; without them a line is of the day where its
	// UTC date is Day.
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	// Source says where the lines were read: the log, the process and how they were taken.
	Source string `json:"source"`
	// Lines are the lines as the process logged them: Cloud Logging's jsonPayload of each for a
	// process that logs JSON, its textPayload for one that logs text.
	Lines []json.RawMessage `json:"lines"`

	from, to time.Time
}

// readStubSample reads the sample file at path: at most stubSampleLimit bytes, its day, its window
// where it states one (one day, starting on Day), its source and at least one line.
func readStubSample(path string) (stubSample, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return stubSample{}, err
	}
	if len(raw) > stubSampleLimit {
		return stubSample{}, fmt.Errorf("%s is %d bytes, over the %d a ConfigMap carries", path, len(raw), stubSampleLimit)
	}
	var sample stubSample
	if err := json.Unmarshal(raw, &sample); err != nil {
		return stubSample{}, fmt.Errorf("%s is no sample: %w", path, err)
	}
	switch {
	case !stubSampleDayRule.MatchString(sample.Day):
		return stubSample{}, fmt.Errorf("%s: day %q is not YYYY-MM-DD, the day its lines were logged on", path, sample.Day)
	case sample.Source == "":
		return stubSample{}, fmt.Errorf("%s names no source: where its lines were read", path)
	case len(sample.Lines) == 0:
		return stubSample{}, fmt.Errorf("%s holds no line", path)
	}
	if _, err := time.Parse(time.DateOnly, sample.Day); err != nil {
		return stubSample{}, fmt.Errorf("%s: day %q is no date", path, sample.Day)
	}
	if sample.From == "" && sample.To == "" {
		return sample, nil
	}
	if sample.From == "" || sample.To == "" {
		return stubSample{}, fmt.Errorf("%s states from without to, or to without from: the named day's window takes both", path)
	}
	from, fromErr := time.Parse(time.RFC3339, sample.From)
	to, toErr := time.Parse(time.RFC3339, sample.To)
	switch {
	case fromErr != nil || toErr != nil:
		return stubSample{}, fmt.Errorf("%s: from %q and to %q are not both RFC 3339 times", path, sample.From, sample.To)
	case to.Sub(from) != 24*time.Hour:
		return stubSample{}, fmt.Errorf("%s: from %s to %s is no day", path, sample.From, sample.To)
	case from.UTC().Format(time.DateOnly) != sample.Day:
		return stubSample{}, fmt.Errorf("%s: the window from %s does not start on the sample's day %s", path, sample.From, sample.Day)
	}
	sample.from, sample.to = from, to
	return sample, nil
}

// onDay refuses a line logged at at, its index i, that is not of the sample's named day: outside
// its window where it states one, else of another UTC date.
func (s stubSample) onDay(i int, at time.Time) error {
	if at.IsZero() {
		return fmt.Errorf("line %d holds no time", i+1)
	}
	if !s.from.IsZero() {
		if at.Before(s.from) || !at.Before(s.to) {
			return fmt.Errorf("line %d was logged at %s, outside the sample's named day, %s to %s", i+1, at.UTC().Format(time.RFC3339), s.From, s.To)
		}
		return nil
	}
	if day := at.UTC().Format(time.DateOnly); day != s.Day {
		return fmt.Errorf("line %d was logged on %s, not on the sample's day %s", i+1, day, s.Day)
	}
	return nil
}

// keeps refuses line i where it holds a field of keys the stand-in does not read (read): production's
// lines name who called and from where (caller, address, peer, user_agent and the rest), and a
// sample carries only what its stand-in reads into the copy's ConfigMap and runner.
func (s stubSample) keeps(i int, keys, read []string) error {
	for _, key := range keys {
		if !slices.Contains(read, key) {
			return fmt.Errorf("line %d holds %s, which the stand-in does not read: a sample's line holds only %s", i+1, key, strings.Join(read, ", "))
		}
	}
	return nil
}

// textLine reads line i, the textPayload of a line slog's text handler wrote, into its fields, each
// one the stand-in reads (keeps); of names the log the line is of.
func (s stubSample) textLine(i int, of string, read []string) ([]lineField, error) {
	var text string
	if err := json.Unmarshal(s.Lines[i], &text); err != nil {
		return nil, fmt.Errorf("line %d is no text line of %s: %w", i+1, of, err)
	}
	fields, err := parseLineFields(text)
	if err != nil {
		return nil, fmt.Errorf("line %d: %w", i+1, err)
	}
	keys := make([]string, len(fields))
	for j, field := range fields {
		keys[j] = field.Key
	}
	if err := s.keeps(i, keys, read); err != nil {
		return nil, err
	}
	return fields, nil
}

// lineValues is fields by key.
func lineValues(fields []lineField) map[string]string {
	values := make(map[string]string, len(fields))
	for _, field := range fields {
		values[field.Key] = field.Value
	}
	return values
}

// stubDraws are a sample's answer times by kind of call (a route, a kind of model call), which a
// call draws from: one of its own kind's, or of every kind's where its own has none, with the fixed
// seed every stand-in draws with (stubSampleDraws).
type stubDraws[T any] struct {
	byKind map[string][]T
	all    []T

	mu    sync.Mutex
	draws *mathrand.Rand
}

func newStubDraws[T any]() *stubDraws[T] {
	return &stubDraws[T]{byKind: map[string][]T{}, draws: mathrand.New(mathrand.NewPCG(stubSampleDraws, stubSampleDraws))}
}

func (d *stubDraws[T]) add(kind string, v T) {
	d.byKind[kind] = append(d.byKind[kind], v)
	d.all = append(d.all, v)
}

func (d *stubDraws[T]) draw(kind string) T {
	from := d.byKind[kind]
	if len(from) == 0 {
		from = d.all
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return from[d.draws.IntN(len(from))]
}

// The outcomes of a call a stand-in counts: an answer; a refusal, a request it would not serve; and
// an abandoned call, whose caller left before an answer was written.
const (
	standInAnswered = iota
	standInRefused
	standInAbandoned
)

// standInCount is what a stand-in served under one key: its calls by outcome, and the messages it
// failed to publish.
type standInCount struct {
	calls           [3]atomic.Int64
	failedPublishes atomic.Int64
}

// standInCounts serves a stand-in's handler behind the count of what it served, by its
// stand-ins.json key, and answers standInServedRoute with the counts. Each refusal and each
// abandoned call is logged with its request, so a stand-in's log says what it counted and why.
type standInCounts struct {
	next  http.Handler
	keyOf func(*http.Request) string
	lg    *log.Logger

	mu     sync.Mutex
	counts map[string]*standInCount
}

// countStandIn serves handler behind the count of what it served, each request named by keyOf
// unless its handler names its key (standInCountAs), and every key of keys answered on the served
// route, so a stand-in that served nothing says so.
func countStandIn(handler http.Handler, lg *log.Logger, keyOf func(*http.Request) string, keys ...string) *standInCounts {
	c := &standInCounts{next: handler, keyOf: keyOf, lg: lg, counts: map[string]*standInCount{}}
	for _, key := range keys {
		c.counts[key] = &standInCount{}
	}
	return c
}

// ServeHTTP counts a call once: by the status its handler sends first, or at standInAnswer, and as
// abandoned where the handler returns with nothing counted, which is a caller that left during
// the answer's wait (standInWait) or before a streamed answer's end (standInStream).
func (c *standInCounts) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == standInServedRoute {
		c.serve(w)
		return
	}
	call := &standInCall{ResponseWriter: w, settle: func(call *standInCall, outcome, status int) { c.count(r, call.key, outcome, status) }}
	c.next.ServeHTTP(call, r)
	call.settleOnce(standInAbandoned, 0)
}

// of is key's count, made where none is yet.
func (c *standInCounts) of(key string) *standInCount {
	c.mu.Lock()
	defer c.mu.Unlock()
	count, ok := c.counts[key]
	if !ok {
		count = &standInCount{}
		c.counts[key] = count
	}
	return count
}

// count adds one call of outcome to its key, key or else r's, logged with its request where it
// is no answer.
func (c *standInCounts) count(r *http.Request, key string, outcome, status int) {
	if key == "" {
		key = c.keyOf(r)
	}
	c.of(key).calls[outcome].Add(1)
	switch outcome {
	case standInRefused:
		c.lg.Printf("refused %s %s (%s): HTTP %d", r.Method, r.URL.Path, key, status)
	case standInAbandoned:
		c.lg.Printf("abandoned %s %s (%s): its caller left before an answer was written", r.Method, r.URL.Path, key)
	}
}

// failedPublish counts a message the stand-in failed to publish under key.
func (c *standInCounts) failedPublish(key string) {
	c.of(key).failedPublishes.Add(1)
}

func (c *standInCounts) serve(w http.ResponseWriter) {
	c.mu.Lock()
	out := make(map[string]standInServed, len(c.counts))
	for key, count := range c.counts {
		out[key] = standInServed{Alive: true, Answered: count.calls[standInAnswered].Load(), Refused: count.calls[standInRefused].Load(),
			Abandoned: count.calls[standInAbandoned].Load(), FailedPublishes: count.failedPublishes.Load()}
	}
	c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// standInCall is the response writer of one call countStandIn counts: the call is counted once, by
// the status its handler sends, before any byte of the answer reaches the client, so a client that
// has read an answer reads counts that hold it; a status of 400 or more is a refusal. A streamed
// answer (standInStream) is counted at standInAnswer instead.
type standInCall struct {
	http.ResponseWriter
	settle   func(call *standInCall, outcome, status int)
	settled  bool
	streamed bool
	key      string
}

func (s *standInCall) settleOnce(outcome, status int) {
	if !s.settled {
		s.settled = true
		s.settle(s, outcome, status)
	}
}

func (s *standInCall) WriteHeader(status int) {
	if !s.streamed {
		outcome := standInAnswered
		if status >= http.StatusBadRequest {
			outcome = standInRefused
		}
		s.settleOnce(outcome, status)
	}
	s.ResponseWriter.WriteHeader(status)
}

func (s *standInCall) Write(b []byte) (int, error) {
	if !s.streamed {
		s.settleOnce(standInAnswered, http.StatusOK)
	}
	return s.ResponseWriter.Write(b)
}

func (s *standInCall) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// standInAnswer counts w's call answered now, whatever status it sends: the service's own answer
// that production's service gives too (Cloud Storage's 404 for an object it does not hold, a
// daemon's failed read the record holds), or a streamed answer's end. A writer no count wraps, a
// test's, counts nothing.
func standInAnswer(w http.ResponseWriter) {
	if call, ok := w.(*standInCall); ok {
		call.settleOnce(standInAnswered, 0)
	}
}

// standInStream holds the count of w's call until standInAnswer: a streamed answer sends its
// status and first bytes before its end, and a caller that leaves before the end abandoned it.
func standInStream(w http.ResponseWriter) {
	if call, ok := w.(*standInCall); ok {
		call.streamed = true
	}
}

// standInCountAs counts w's call under key: a stand-in whose calls of two keys share one route
// names the key once it has read the call.
func standInCountAs(w http.ResponseWriter, key string) {
	if call, ok := w.(*standInCall); ok {
		call.key = key
	}
}

// standInWait waits d before an answer, and reports false where r's caller leaves first: its
// handler then returns with nothing written, which countStandIn counts abandoned.
func standInWait(r *http.Request, d time.Duration) bool {
	if d <= 0 {
		return r.Context().Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-r.Context().Done():
		return false
	}
}

// standInServing logs the line that says a stand-in serves, which whoever starts a stand-in waits
// for: it is logged once the stand-in holds its port and, serving https, has written its
// certificate (listenStandInTLS). what says what it serves, with its answer time.
func standInServing(lg *log.Logger, scheme string, addr net.Addr, what string) {
	lg.Printf("serving %s://%s: %s", scheme, addr, what)
}

// standInDefaultHosts is what a stand-in's certificate covers when -host names nothing: the
// loopback names a Dispatch on the same box dials.
var standInDefaultHosts = []string{"localhost", "127.0.0.1", "::1"}

// standInCertLife is how long a generated certificate is valid. A load test runs for hours and a
// stack is rebuilt for each one, so 30 days is long for its purpose; nothing renews it.
const standInCertLife = 30 * 24 * time.Hour

// standInHosts is the repeatable -host flag: each value is a name or an IP the certificate covers.
type standInHosts []string

func (h *standInHosts) String() string { return strings.Join(*h, ",") }

func (h *standInHosts) Set(value string) error {
	if strings.TrimSpace(value) == "" {
		return errors.New("a host is a name or an IP, not empty")
	}
	*h = append(*h, strings.TrimSpace(value))
	return nil
}

// standInCertificate generates the certificate a stand-in serves and the PEM whoever starts
// Dispatch trusts. One self-signed certificate is both: marked a CA so it verifies as a root, and
// carrying every name and IP given as a subject alternative name, which is what Go's verifier
// matches the dialed host against (it reads no common name).
func standInCertificate(hosts []string, now time.Time) (tls.Certificate, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("generate a key: %w", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("generate a serial number: %w", err)
	}
	template := x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "loadgen stand-in"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(standInCertLife),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	for _, host := range hosts {
		if ip := net.ParseIP(host); ip != nil {
			template.IPAddresses = append(template.IPAddresses, ip)
		} else {
			template.DNSNames = append(template.DNSNames, host)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("generate a certificate: %w", err)
	}
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, block, nil
}

// listenStandInTLS takes the port first and only then writes the certificate to certOut (none for
// an empty certOut, which only a test passes), so a certificate on disk always means a stand-in that
// holds its port: whoever waits for the file waits for a stand-in that can answer.
func listenStandInTLS(addr string, hosts []string, certOut string) (net.Listener, *tls.Config, []byte, error) {
	if len(hosts) == 0 {
		hosts = standInDefaultHosts
	}
	certificate, certPEM, err := standInCertificate(hosts, time.Now())
	if err != nil {
		return nil, nil, nil, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, nil, nil, err
	}
	if certOut != "" {
		if err := os.MkdirAll(filepath.Dir(certOut), 0o755); err != nil {
			_ = ln.Close()
			return nil, nil, nil, err
		}
		if err := os.WriteFile(certOut, certPEM, 0o644); err != nil {
			_ = ln.Close()
			return nil, nil, nil, fmt.Errorf("write %s: %w", certOut, err)
		}
	}
	return ln, &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}, certPEM, nil
}
