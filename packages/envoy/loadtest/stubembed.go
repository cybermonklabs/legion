package main

import (
	"cmp"
	"context"

	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const (
	stubEmbedRoute      = "/embeddings"
	stubEmbedAPIVersion = "2024-05-01-preview"
	stubEmbedKeyHeader  = "api-key"
	stubEmbedMaxTexts   = 96
	stubEmbedMaxBytes   = 320_000
	stubEmbedDimension  = 1536
)

const stubEmbedRequestLimit = 16 << 20

const (
	stubEmbedDrawEachCall    = "each-call"
	stubEmbedDrawByText      = "by-text"
	stubEmbedDrawSecondApart = "by-text-second-apart"
	stubEmbedDrawBySearch    = "by-search"
)

var stubEmbedDraws = []string{stubEmbedDrawEachCall, stubEmbedDrawByText, stubEmbedDrawSecondApart, stubEmbedDrawBySearch}

type stubEmbedRequest struct {
	Model      string   `json:"model"`
	Input      []string `json:"input"`
	InputType  string   `json:"input_type"`
	Dimensions int      `json:"dimensions"`
}

type stubEmbedVector struct {
	Index     int       `json:"index"`
	Embedding []float32 `json:"embedding"`
}

type stubEmbedResponse struct {
	Data []stubEmbedVector `json:"data"`
}

type stubEmbedRefusal struct {
	Error struct {
		Code string `json:"code"`
	} `json:"error"`
}

type stubEmbedder struct {
	key              string
	throttleEvery    int
	latency          time.Duration
	draws            *stubDraws[time.Duration]
	documentsLatency time.Duration
	queries          *stubEmbedQueryDelays
	documents        bool
	batches          atomic.Int64
	lg               *log.Logger
}

// stubEmbedPairWindow is how far apart the two calls of one search can reach the stub.
const stubEmbedPairWindow = 250 * time.Millisecond

type stubEmbedAnswer struct {
	status    int
	body      any
	model     string
	texts     int
	bytes     int
	inputType string
	waits     string
	text      string
}

type stubEmbedDraw struct {
	at    time.Time
	delay time.Duration
}

type stubEmbedQueryDelays struct {
	times []time.Duration
	draw  string
	pairs bool
	clock clock.Clock

	mu       sync.Mutex
	unpaired map[[sha256.Size]byte]*time.Duration
	dealt    int
	recent   map[string]stubEmbedDraw
}

func (q *stubEmbedQueryDelays) begin(text string) (role string, delay time.Duration, end func()) {
	digest := sha256.Sum256([]byte(text))
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pairs {
		role, delay = q.paired(text, q.clock.Now())
		return role, delay, func() {}
	}
	if first := q.unpaired[digest]; first != nil {
		delete(q.unpaired, digest)
		switch q.draw {
		case stubEmbedDrawBySearch:
			delay = *first
		case stubEmbedDrawSecondApart:
			delay = q.fixed(digest[8:16])
		default:
			delay = q.first(digest)
		}
		return "second", delay, func() {}
	}
	delay = q.first(digest)
	waiting := &delay
	q.unpaired[digest] = waiting
	return "first", delay, func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.unpaired[digest] == waiting {
			delete(q.unpaired, digest)
		}
	}
}

func (q *stubEmbedQueryDelays) first(digest [sha256.Size]byte) time.Duration {
	if q.draw == stubEmbedDrawByText || q.draw == stubEmbedDrawSecondApart {
		return q.fixed(digest[:8])
	}
	return q.deal()
}

// deal gives each time of the file once, in a new random order each time round.
func (q *stubEmbedQueryDelays) deal() time.Duration {
	if q.dealt%len(q.times) == 0 {
		mathrand.Shuffle(len(q.times), func(i, j int) { q.times[i], q.times[j] = q.times[j], q.times[i] })
		q.dealt = 0
	}
	q.dealt++
	return q.times[q.dealt-1]
}

func (q *stubEmbedQueryDelays) paired(text string, now time.Time) (role string, delay time.Duration) {
	maps.DeleteFunc(q.recent, func(_ string, d stubEmbedDraw) bool { return now.Sub(d.at) >= stubEmbedPairWindow })
	if d, ok := q.recent[text]; ok {
		return "second", d.delay
	}
	if q.recent == nil {
		q.recent = map[string]stubEmbedDraw{}
	}
	d := stubEmbedDraw{at: now, delay: q.deal()}
	q.recent[text] = d
	return "first", d.delay
}

func (q *stubEmbedQueryDelays) fixed(word []byte) time.Duration {
	return q.times[binary.BigEndian.Uint64(word)%uint64(len(q.times))]
}

func (q *stubEmbedQueryDelays) wait(ctx context.Context, text string) (role string, delay time.Duration) {
	role, delay, end := q.begin(text)
	defer end()
	_ = q.clock.Sleep(ctx, delay)
	return role, delay
}

func (q *stubEmbedQueryDelays) waitDocument(ctx context.Context, text string) time.Duration {
	q.mu.Lock()
	delay := q.first(sha256.Sum256([]byte(text)))
	q.mu.Unlock()
	_ = q.clock.Sleep(ctx, delay)
	return delay
}

func stubEmbedRefuse(status int, code string) stubEmbedAnswer {
	var body stubEmbedRefusal
	body.Error.Code = code
	return stubEmbedAnswer{status: status, body: body}
}

// ServeHTTP writes the answer's log line before the answer itself. Dispatch's client decodes the
// JSON and closes the body without reading the chunked end, so it can have its whole answer, and
// send its next request on another connection, while this handler is still between its write and
// its return; a line logged after the write could reach the log after the caller had read it, or
// after a later request's own line. A query call's drawn delay is waited out before both, or
// until its caller gives up, as Dispatch does at its search's embedding bound, and the call is off
// the list of waiting first calls by then, so a next search of its text starts a pair of its own.
// The line names the role and the delay drawn either way, and the model each request named, so that
// a run whose Dispatch sends two deployments can tell their calls apart.
func (s *stubEmbedder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	answer := s.answer(r)
	key, wait := stubEmbedKey, s.latency
	switch {
	case answer.inputType == "document":
		key, wait = stubEmbedDocumentsKey, s.documentsLatency
	case s.draws != nil:
		wait = s.draws.draw("")
	}
	standInCountAs(w, key)
	if !standInWait(r, wait) {
		return
	}
	payload, err := json.Marshal(answer.body)
	if err != nil {
		answer = stubEmbedRefuse(http.StatusInternalServerError, "encode_failed")
		payload, _ = json.Marshal(answer.body)
	}
	drawn := ""
	switch answer.waits {
	case "query":
		role, delay := s.queries.wait(r.Context(), answer.text)
		drawn = fmt.Sprintf(", query role %s, query delay %dus", role, delay.Microseconds())
	case "document":
		drawn = fmt.Sprintf(", document delay %dus", s.queries.waitDocument(r.Context(), answer.text).Microseconds())
	}
	model := ""
	if answer.model != "" {
		model = fmt.Sprintf("model %q, ", answer.model)
	}
	s.lg.Printf("%s %s: %s%d texts, %d bytes, HTTP %d%s", r.Method, r.URL.Path, model, answer.texts, answer.bytes, answer.status, drawn)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(answer.status)
	if _, err := w.Write(payload); err != nil {
		s.lg.Printf("write the answer: %v", err)
	}
}

func (s *stubEmbedder) answer(r *http.Request) stubEmbedAnswer {
	switch {
	case !strings.HasSuffix(r.URL.Path, stubEmbedRoute):
		return stubEmbedRefuse(http.StatusNotFound, "no_such_route")
	case r.Method != http.MethodPost:
		return stubEmbedRefuse(http.StatusMethodNotAllowed, "method_not_allowed")
	case r.URL.Query().Get("api-version") != stubEmbedAPIVersion:
		return stubEmbedRefuse(http.StatusBadRequest, "unsupported_api_version")
	case r.Header.Get(stubEmbedKeyHeader) != s.key:
		return stubEmbedRefuse(http.StatusUnauthorized, "unauthorized")
	}
	payload, err := io.ReadAll(io.LimitReader(r.Body, stubEmbedRequestLimit+1))
	switch {
	case err != nil:
		return stubEmbedRefuse(http.StatusBadRequest, "unreadable_request")
	case len(payload) > stubEmbedRequestLimit:
		return stubEmbedRefuse(http.StatusRequestEntityTooLarge, "request_too_large")
	}
	var request stubEmbedRequest
	if err := json.Unmarshal(payload, &request); err != nil {
		return stubEmbedRefuse(http.StatusBadRequest, "invalid_request")
	}
	bytesIn := 0
	for _, text := range request.Input {
		bytesIn += len(text)
	}
	batch := func(answer stubEmbedAnswer) stubEmbedAnswer {
		answer.model, answer.texts, answer.bytes, answer.inputType = request.Model, len(request.Input), bytesIn, request.InputType
		return answer
	}
	if n := s.batches.Add(1); s.throttleEvery > 0 && n%int64(s.throttleEvery) == 0 {
		return batch(stubEmbedRefuse(http.StatusTooManyRequests, "rate_limit_exceeded"))
	}
	switch {
	case len(request.Input) == 0:
		return batch(stubEmbedRefuse(http.StatusBadRequest, "no_input"))
	case len(request.Input) > stubEmbedMaxTexts:
		return batch(stubEmbedRefuse(http.StatusBadRequest, "too_many_inputs"))
	case bytesIn > stubEmbedMaxBytes:
		return batch(stubEmbedRefuse(http.StatusRequestEntityTooLarge, "input_too_large"))
	case request.Dimensions != stubEmbedDimension:
		return batch(stubEmbedRefuse(http.StatusBadRequest, "unsupported_dimensions"))
	case request.InputType != "document" && request.InputType != "query":
		return batch(stubEmbedRefuse(http.StatusBadRequest, "unsupported_input_type"))
	}
	data := make([]stubEmbedVector, len(request.Input))
	for i, text := range request.Input {
		data[i] = stubEmbedVector{Index: i, Embedding: stubEmbedVectorOf(text)}
	}
	answer := batch(stubEmbedAnswer{status: http.StatusOK, body: stubEmbedResponse{Data: data}})
	if s.queries != nil && (request.InputType == "query" || s.documents) {
		answer.waits, answer.text = request.InputType, strings.Join(request.Input, "\n")
	}
	return answer
}

func stubEmbedVectorOf(text string) []float32 {
	seed := sha256.Sum256([]byte(text))
	vector := make([]float32, stubEmbedDimension)
	var input [sha256.Size + 8]byte
	copy(input[:sha256.Size], seed[:])
	square := 0.0
	for block := 0; block*8 < len(vector); block++ {
		binary.BigEndian.PutUint64(input[sha256.Size:], uint64(block))
		digest := sha256.Sum256(input[:])
		for i := 0; i < 8 && block*8+i < len(vector); i++ {
			word := binary.BigEndian.Uint32(digest[i*4 : i*4+4])
			component := float32(float64(word)/float64(math.MaxUint32)*2 - 1)
			vector[block*8+i] = component
			square += float64(component) * float64(component)
		}
	}
	norm := math.Sqrt(square)
	if norm == 0 {
		vector[0] = 1
		return vector
	}
	for i, component := range vector {
		vector[i] = float32(float64(component) / norm)
	}
	return vector
}

const stubEmbedDocumentsWhy = "Dispatch logs no line per embedding call, and a meaning search's request line times its query's call alone, " +
	"so production's record holds no time of the embedding queue's document batches: each waits the stated -documents-latency"

type stubEmbedOptions struct {
	listen, certOut     string
	pair                string
	key                 string
	hosts               []string
	throttleEvery       int
	latency             time.Duration
	draws               *stubDraws[time.Duration]
	answerTime          standIn
	documentsLatency    time.Duration
	queryDelays         []time.Duration
	queryPairs          bool
	queryDelayDraw      string
	delayDocuments      bool
	clock               clock.Clock
	documentsAnswerTime standIn
	describe            bool
	lg                  *log.Logger
}

type stubEmbedDescription struct {
	Embed     standIn `json:"embed"`
	Documents standIn `json:"embed_documents"`
}

type stubEmbed struct {
	server *http.Server
	ln     net.Listener
}

func newStubEmbed(opts stubEmbedOptions) (*stubEmbed, error) {
	if opts.key == "" {
		return nil, errors.New("the stub needs the api-key it is to require")
	}
	ln, config, _, err := listenStandInTLS(opts.listen, opts.hosts, opts.certOut, opts.pair)
	if err != nil {
		return nil, err
	}
	embedder := &stubEmbedder{key: opts.key, throttleEvery: opts.throttleEvery, latency: opts.latency, draws: opts.draws,
		documentsLatency: opts.documentsLatency, documents: opts.delayDocuments, lg: opts.lg}
	if len(opts.queryDelays) > 0 {
		embedder.queries = &stubEmbedQueryDelays{
			times: slices.Clone(opts.queryDelays), draw: opts.queryDelayDraw, pairs: opts.queryPairs,
			clock: cmp.Or[clock.Clock](opts.clock, clock.Real()), unpaired: map[[sha256.Size]byte]*time.Duration{},
		}
	}
	server := &http.Server{
		Handler:           countStandIn(embedder, opts.lg, func(*http.Request) string { return stubEmbedKey }, stubEmbedKey, stubEmbedDocumentsKey),
		TLSConfig:         config,
		ReadHeaderTimeout: 10 * time.Second,
	}
	return &stubEmbed{server: server, ln: ln}, nil
}

func (s *stubEmbed) addr() string { return s.ln.Addr().String() }

func (s *stubEmbed) serve() error {
	if err := s.server.ServeTLS(s.ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *stubEmbed) close() error { return s.server.Close() }

func stubEmbedSample(sample stubSample) (*stubDraws[time.Duration], standIn, error) {
	lines, err := stubRequestLines(sample, "search_shape")
	if err != nil {
		return nil, standIn{}, err
	}
	draws := newStubDraws[time.Duration]()
	for i, line := range lines {
		switch {
		case !strings.HasPrefix(line.line.SearchShape, "meaning"):
			return nil, standIn{}, fmt.Errorf("line %d is a request of %s %s of search shape %q, which is no meaning search", i+1, line.line.Method, line.line.Route, line.line.SearchShape)
		case line.line.Status < 200 || line.line.Status > 299:
			return nil, standIn{}, fmt.Errorf("line %d answered %d, so its embedding call may not have been made", i+1, line.line.Status)
		}
		draws.add("", line.outside)
	}
	answerTime, err := standInSampled(sample, draws.all)
	return draws, answerTime, err
}

func stubEmbedArgs(args []string) (stubEmbedOptions, error) {
	fs := newCommandFlagSet("stub-embed", "", "")
	listen := fs.String("listen", "127.0.0.1:8443", "address to serve https on")
	var key string
	var keyGiven removedFlag
	keyFile := fs.String("key-file", "", "file holding the api-key header every request must carry (required, but with -describe)")
	keyGiven.register(fs, "key", "-key-file")
	certOut := fs.String("cert-out", "", "where the certificate is written as PEM, for Dispatch's SSL_CERT_FILE (default $LOADTEST_ROOT/stub-embed.pem)")
	pair := fs.String("pair", "", "the file that keeps the certificate and its key, made when it is not there, so that a stub that starts again serves the certificate its servers already trust (default: a new certificate at each start)")
	var hosts standInHosts
	fs.Var(&hosts, "host", "a name or IP the certificate covers; repeatable (default localhost, 127.0.0.1, ::1)")
	throttleEvery := fs.Int("throttle-every", 0, "answer 429 to every nth batch, to exercise the queue's throttle path; 0 never does")
	answer := addStandInAnswerFlags(fs, "", "each line the textPayload or jsonPayload of one of Dispatch's \"dispatch: request\" lines of a meaning search, answered 2xx, "+
		"holding only "+strings.Join(append(append([]string{}, stubRequestLineFields...), "search_shape"), ", ")+"; it times a query's call (input_type query)",
		0, "the default answers at once, as the local stack's embedder does")
	documentsLatency := fs.Duration("documents-latency", 0, "how long each document batch of the embedding queue (input_type document) waits, which no record of production's times: 0 answers at once, which a run on the copy refuses")
	describe := fs.Bool("describe", false, "print the answer time of each kind of call, as stand-ins.json names it, and exit")
	queryDelays := fs.String("query-delays", "", "file of production's query embedding times, one embed_us of /api/v2/search-records a line; each successful query call also waits a draw of them, and where the file's first line is "+queryDelaysOfPairs+", the calls of one text within "+stubEmbedPairWindow.String()+" wait one draw (default: no added wait)")
	queryDelayDraw := fs.String("query-delay-draw", stubEmbedDrawEachCall, "how -query-delays draws a query call's time:\n"+
		stubEmbedDrawEachCall+": each call draws at random, apart from every other\n"+
		stubEmbedDrawByText+": the call's text fixes the time, the same in every run with the same file\n"+
		stubEmbedDrawSecondApart+": as "+stubEmbedDrawByText+", but a search's second call takes another time its text fixes\n"+
		stubEmbedDrawBySearch+": both calls of one search share one time, drawn at random for each search\n")

	delayDocuments := fs.Bool("delay-documents", false, "answer each document call after a draw of -query-delays too, for a measurement whose requests wait for one, as a comparison of a new question with the stored ones does")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen stub-embed -key-file <path> [-listen <addr>] [-cert-out <pem>] [-host <name or ip>]... [-throttle-every <n>] [-sample <file> | [-no-record <why>] [-latency <duration>]] [-documents-latency <duration>] [-query-delays <file> [-query-delay-draw each-call] [-delay-documents]] [-describe]")

		_, _ = fmt.Fprintln(fs.Output(), "Serves Azure's embeddings route over https with a certificate it generates: point Dispatch's")
		_, _ = fmt.Fprintln(fs.Output(), "DISPATCH_AZURE_EMBED_ENDPOINT at it and its SSL_CERT_FILE at -cert-out, so Dispatch trusts it.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return stubEmbedOptions{}, err
	}
	if err := readCredentials(credentialFile{"-key", "-key-file", *keyFile, &key}); err != nil {
		return stubEmbedOptions{}, err
	}
	var drawGiven bool
	fs.Visit(func(f *flag.Flag) { drawGiven = drawGiven || f.Name == "query-delay-draw" })
	switch {
	case fs.NArg() > 0:
		return stubEmbedOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case key == "" && !*describe:
		return stubEmbedOptions{}, fmt.Errorf("-key-file is required: the api-key Dispatch is configured with (DISPATCH_AZURE_EMBED_KEY)")
	case *listen == "":
		return stubEmbedOptions{}, fmt.Errorf("-listen is required")
	case *throttleEvery < 0:
		return stubEmbedOptions{}, fmt.Errorf("-throttle-every must be 0 or more, not %d", *throttleEvery)
	case *documentsLatency < 0:
		return stubEmbedOptions{}, fmt.Errorf("-documents-latency must be 0 or more, not %s", *documentsLatency)
	case !slices.Contains(stubEmbedDraws, *queryDelayDraw):
		return stubEmbedOptions{}, fmt.Errorf("-query-delay-draw must be one of %s, not %q", strings.Join(stubEmbedDraws, ", "), *queryDelayDraw)
	case drawGiven && *queryDelays == "":
		return stubEmbedOptions{}, fmt.Errorf("-query-delay-draw needs -query-delays, the file of times it draws from")
	case *delayDocuments && *queryDelays == "":
		return stubEmbedOptions{}, fmt.Errorf("-delay-documents needs -query-delays, the file of times it draws from")
	}
	var delays []time.Duration
	pairs := false
	if *queryDelays != "" {
		us, ofPairs, err := readQueryDelays("-query-delays", *queryDelays)
		if err != nil {
			return stubEmbedOptions{}, err
		}
		if len(us) == 0 {
			return stubEmbedOptions{}, fmt.Errorf("-query-delays %s holds no time", *queryDelays)
		}
		for _, n := range us {
			delays = append(delays, time.Duration(n)*time.Microsecond)
		}
		if ofPairs && drawGiven {
			return stubEmbedOptions{}, fmt.Errorf("-query-delay-draw applies to a file of single calls' times, and -query-delays %s holds the times of pairs", *queryDelays)
		}
		pairs = ofPairs
	}
	if *certOut == "" {
		*certOut = filepath.Join(loadtestRoot(), "stub-embed.pem")
	}
	opts := stubEmbedOptions{listen: *listen, certOut: *certOut, pair: *pair, key: key, hosts: hosts, throttleEvery: *throttleEvery, latency: *answer.latency,
		documentsLatency: *documentsLatency, documentsAnswerTime: standInFallbackOf(*documentsLatency, stubEmbedDocumentsWhy),
		queryDelays: delays, queryPairs: pairs, queryDelayDraw: *queryDelayDraw, delayDocuments: *delayDocuments, describe: *describe}
	var err error
	opts.answerTime, err = answer.resolve(fs, "no sample of Dispatch's meaning searches was given (-sample), so each query's embeddings call waits the stated -latency",
		func(sample stubSample) (standIn, error) {
			var in standIn
			var err error
			opts.draws, in, err = stubEmbedSample(sample)
			return in, err
		})
	if err != nil {
		return stubEmbedOptions{}, err
	}
	return opts, nil
}

// queryDelaysOfPairs is the first line of a delays file whose times are those of a server that sends each
// search's text twice at once and takes the first answer.
const queryDelaysOfPairs = "pairs"

// queryDelaysPairsLeast is how many of production's searches such a file holds at least.
const queryDelaysPairsLeast = 1000

func readQueryDelays(flagName, path string) (us []int64, pairs bool, err error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, false, fmt.Errorf("%s %s: %w", flagName, path, err)
	}
	for i, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
			continue
		case i == 0 && line == queryDelaysOfPairs:
			pairs = true
			continue
		}
		n, err := strconv.ParseInt(line, 10, 64)
		if err != nil || n < 0 || n > math.MaxInt64/int64(time.Microsecond) {
			return nil, false, fmt.Errorf("%s %s line %d: %q is not a whole number of microseconds, 0 or more", flagName, path, i+1, line)
		}
		us = append(us, n)
	}
	if pairs && len(us) < queryDelaysPairsLeast {
		return nil, false, fmt.Errorf("%s %s holds %d times of pairs of calls, want those of at least %d searches", flagName, path, len(us), queryDelaysPairsLeast)
	}
	return us, pairs, nil
}

func runStubEmbed(args []string) error {
	opts, err := stubEmbedArgs(args)
	if err != nil {
		return err
	}
	if opts.describe {
		return json.NewEncoder(os.Stdout).Encode(stubEmbedDescription{Embed: opts.answerTime, Documents: opts.documentsAnswerTime})
	}
	opts.lg = newLogger("stub-embed")
	stub, err := newStubEmbed(opts)
	if err != nil {
		return err
	}
	standInServing(opts.lg, "https", stub.ln.Addr(), fmt.Sprintf("%s?api-version=%s; certificate %s (SSL_CERT_FILE), %d-wide vectors, throttle every %d; queries' %s; document batches' %s; query delays drawn from %d times, one for each text of a pair: %t",
		stubEmbedRoute, stubEmbedAPIVersion, opts.certOut, stubEmbedDimension, opts.throttleEvery, opts.answerTime.says(), opts.documentsAnswerTime.says(), len(opts.queryDelays), opts.queryPairs))
	return stub.serve()
}
