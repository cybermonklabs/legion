package main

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

const (
	standInSample   = "sample"
	standInFallback = "fallback"
	standInListener = "listener"
)

const standInServedRoute = "/loadgen/served"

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
	rosterFrontKey        = "session_list"
)

const (
	stubSampleLimit     = 1 << 20
	stubSampleTimeLimit = 60_000
)

type standIn struct {
	AnswerTime  string              `json:"answer_time"`
	Day         string              `json:"day,omitempty"`
	From        string              `json:"from,omitempty"`
	To          string              `json:"to,omitempty"`
	Source      string              `json:"source,omitempty"`
	Answers     int                 `json:"answers,omitempty"`
	P50Seconds  float64             `json:"p50_seconds,omitempty"`
	P95Seconds  float64             `json:"p95_seconds,omitempty"`
	Latency     string              `json:"latency,omitempty"`
	Why         string              `json:"why,omitempty"`
	QueryDelays *standInQueryDelays `json:"query_delays,omitempty"`
	Served      *standInServed      `json:"served,omitempty"`
	Sessions    *rosterSessions     `json:"sessions,omitempty"`
}

type standInQueryDelays struct {
	SHA256 string `json:"sha256"`
	Lines  int    `json:"lines"`
}

type standInServed struct {
	Alive           bool  `json:"alive"`
	Answered        int64 `json:"answered"`
	Refused         int64 `json:"refused"`
	Abandoned       int64 `json:"abandoned"`
	FailedPublishes int64 `json:"failed_publishes"`
	Published       int64 `json:"published,omitempty"`
	// FromBeforeWarmup is what it served from before the warm-up to the replay's end, where its count as
	// the window opened is missing.
	FromBeforeWarmup *standInServed `json:"from_before_warmup,omitempty"`
}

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

func standInFallbackOf(latency time.Duration, why string) standIn {
	return standIn{AnswerTime: standInFallback, Latency: latency.String(), Why: why}
}

type standInAnswerFlags struct {
	prefix   string
	sample   *string
	noRecord *string
	latency  *time.Duration
	atOnce   bool
}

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
	case standInListener:
		if in.Sessions == nil {
			return "proxies the listener and states no added session population"
		}
		if why := in.Sessions.refusal(); why != "" {
			return why
		}
	default:
		return fmt.Sprintf("has the answer time %q, neither %s nor %s", in.AnswerTime, standInSample, standInFallback)
	}
	if s := in.Served; s != nil && (s.Answered < 0 || s.Refused < 0 || s.Abandoned < 0 || s.FailedPublishes < 0 || s.Published < 0) {
		return fmt.Sprintf("served %d answers, %d refusals, %d abandoned calls and %d failed publishes, which are not all counts",
			s.Answered, s.Refused, s.Abandoned, s.FailedPublishes)
	}
	return ""
}

func (in standIn) fallbackTime() string {
	if in.QueryDelays == nil {
		return in.Latency
	}
	return fmt.Sprintf("%s and a draw for each query call from the file of %d lines of SHA-256 %s", in.Latency, in.QueryDelays.Lines, in.QueryDelays.SHA256)
}

func (in standIn) says() string {
	if in.AnswerTime == standInSample {
		return fmt.Sprintf("answer time: drawn from a sample of %d answers of production's on %s (%s), p50 %gs, p95 %gs",
			in.Answers, in.Day, in.Source, in.P50Seconds, in.P95Seconds)
	}
	return fmt.Sprintf("answer time: the fallback %s, since %s", in.Latency, in.Why)
}

func standInLatency(flag string, latency time.Duration) error {
	if latency <= 0 {
		return fmt.Errorf("-%s must be more than 0, not %s: a stand-in that answers at once stands for no service", flag, latency)
	}
	return nil
}

var stubSampleDayRule = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

const stubSampleDraws = 1

type stubSample struct {
	Day    string            `json:"day"`
	From   string            `json:"from,omitempty"`
	To     string            `json:"to,omitempty"`
	Source string            `json:"source"`
	Lines  []json.RawMessage `json:"lines"`

	Introspections *stubSampleTimes `json:"introspections,omitempty"`

	from, to time.Time
}

type stubSampleTimes struct {
	Source       string    `json:"source"`
	Milliseconds []float64 `json:"milliseconds"`
}

func (m *stubSampleTimes) durations() ([]time.Duration, error) {
	if m.Source == "" || len(m.Milliseconds) == 0 {
		return nil, errors.New("its introspections need a source, where their times were read, and milliseconds, the times")
	}
	times := make([]time.Duration, len(m.Milliseconds))
	for i, ms := range m.Milliseconds {
		if ms <= 0 || ms > stubSampleTimeLimit {
			return nil, fmt.Errorf("its introspection time %d is %g ms, and not one above 0 and up to %d", i+1, ms, stubSampleTimeLimit)
		}
		times[i] = time.Duration(ms * float64(time.Millisecond))
	}
	return times, nil
}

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

func (s stubSample) keeps(i int, keys, read []string) error {
	for _, key := range keys {
		if !slices.Contains(read, key) {
			return fmt.Errorf("line %d holds %s, which the stand-in does not read: a sample's line holds only %s", i+1, key, strings.Join(read, ", "))
		}
	}
	return nil
}

func (s stubSample) textLine(i int, of string, read []string) ([]lineField, error) {
	var text string
	if err := json.Unmarshal(s.Lines[i], &text); err != nil {
		return nil, fmt.Errorf("line %d is no text line of %s: %w", i+1, of, err)
	}
	return s.lineFields(i, text, read)
}

func (s stubSample) lineFields(i int, line string, read []string) ([]lineField, error) {
	fields, err := parseLineFields(line)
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

func lineValues(fields []lineField) map[string]string {
	values := make(map[string]string, len(fields))
	for _, field := range fields {
		values[field.Key] = field.Value
	}
	return values
}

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

const (
	standInAnswered = iota
	standInRefused
	standInAbandoned
)

type standInCount struct {
	calls           [3]atomic.Int64
	failedPublishes atomic.Int64
	published       atomic.Int64
}

type standInCounts struct {
	next  http.Handler
	keyOf func(*http.Request) string
	lg    *log.Logger

	mu     sync.Mutex
	counts map[string]*standInCount
}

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

func (c *standInCounts) failedPublish(key string) {
	c.of(key).failedPublishes.Add(1)
}

func (c *standInCounts) serve(w http.ResponseWriter) {
	c.mu.Lock()
	out := make(map[string]standInServed, len(c.counts))
	for key, count := range c.counts {
		out[key] = standInServed{Alive: true, Answered: count.calls[standInAnswered].Load(), Refused: count.calls[standInRefused].Load(),
			Abandoned: count.calls[standInAbandoned].Load(), FailedPublishes: count.failedPublishes.Load(), Published: count.published.Load()}
	}
	c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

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

func standInAnswer(w http.ResponseWriter) {
	if call, ok := w.(*standInCall); ok {
		call.settleOnce(standInAnswered, 0)
	}
}

func standInStream(w http.ResponseWriter) {
	if call, ok := w.(*standInCall); ok {
		call.streamed = true
	}
}

func standInCountAs(w http.ResponseWriter, key string) {
	if call, ok := w.(*standInCall); ok {
		call.key = key
	}
}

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

func standInServing(lg *log.Logger, scheme string, addr net.Addr, what string) {
	lg.Printf("serving %s://%s: %s", scheme, addr, what)
}

var standInDefaultHosts = []string{"localhost", "127.0.0.1", "::1"}

const standInCertLife = 30 * 24 * time.Hour

type standInHosts []string

func (h *standInHosts) String() string { return strings.Join(*h, ",") }

func (h *standInHosts) Set(value string) error {
	if strings.TrimSpace(value) == "" {
		return errors.New("a host is a name or an IP, not empty")
	}
	*h = append(*h, strings.TrimSpace(value))
	return nil
}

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

// standInPair is the certificate and key that file holds, made there when it holds none: a server
// reads its roots once, so a stand-in that starts again under it must serve the certificate it had.
func standInPair(file string, hosts []string, now time.Time) (tls.Certificate, []byte, error) {
	held, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		certificate, certPEM, err := standInCertificate(hosts, now)
		if err != nil {
			return tls.Certificate{}, nil, err
		}
		key, err := x509.MarshalPKCS8PrivateKey(certificate.PrivateKey)
		if err != nil {
			return tls.Certificate{}, nil, err
		}
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return tls.Certificate{}, nil, err
		}
		return certificate, certPEM, os.WriteFile(file, slices.Concat(certPEM, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})), 0o600)
	}
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	certificate, err := tls.X509KeyPair(held, held)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("%s: %w", file, err)
	}
	for _, host := range hosts {
		if err := certificate.Leaf.VerifyHostname(host); err != nil {
			return tls.Certificate{}, nil, fmt.Errorf("%s: %w", file, err)
		}
	}
	return certificate, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate.Certificate[0]}), nil
}

func listenStandInTLS(addr string, hosts []string, certOut, pair string) (net.Listener, *tls.Config, []byte, error) {
	if len(hosts) == 0 {
		hosts = standInDefaultHosts
	}
	certificate, certPEM, err := standInCertificate(hosts, time.Now())
	if pair != "" {
		certificate, certPEM, err = standInPair(pair, hosts, time.Now())
	}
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
