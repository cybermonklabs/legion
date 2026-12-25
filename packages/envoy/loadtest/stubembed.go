package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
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
	queryDelays      []time.Duration
	batches          atomic.Int64
	lg               *log.Logger
}

type stubEmbedAnswer struct {
	status    int
	body      any
	model     string
	texts     int
	bytes     int
	inputType string
	delay     time.Duration
	drawn     bool
}

func stubEmbedRefuse(status int, code string) stubEmbedAnswer {
	var body stubEmbedRefusal
	body.Error.Code = code
	return stubEmbedAnswer{status: status, body: body}
}

// ServeHTTP counts a document batch under stubEmbedDocumentsKey and every other call under
// stubEmbedKey, and writes the answer's log line before the answer itself. Dispatch's client
// decodes the JSON and closes the body without reading the chunked end, so it can have its whole
// answer, and send its next request on another connection, while this handler is still between its
// write and its return; a line logged after the write could reach the log after the caller had read
// it, or after a later request's own line. A query call's drawn delay is waited out before both, or
// until its caller gives up, as Dispatch does at its search's embedding bound; the line names the
// delay drawn either way, and the model each request named, so that a run whose Dispatch sends two
// deployments can tell their calls apart.
func (s *stubEmbedder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	answer := s.answer(r)
	key, wait := stubEmbedKey, s.latency
	switch {
	case answer.inputType == "document":
		key, wait = stubEmbedDocumentsKey, s.documentsLatency
	case answer.drawn:
		wait = answer.delay
	case s.draws != nil:
		wait = s.draws.draw("")
	}
	standInCountAs(w, key)
	waited := standInWait(r, wait)
	if !waited && !answer.drawn {
		return
	}
	payload, err := json.Marshal(answer.body)
	if err != nil {
		answer = stubEmbedRefuse(http.StatusInternalServerError, "encode_failed")
		payload, _ = json.Marshal(answer.body)
	}
	drawn := ""
	if answer.drawn {
		drawn = fmt.Sprintf(", query delay %dus", answer.delay.Microseconds())
	}
	model := ""
	if answer.model != "" {
		model = fmt.Sprintf("model %q, ", answer.model)
	}
	s.lg.Printf("%s %s: %s%d texts, %d bytes, HTTP %d%s", r.Method, r.URL.Path, model, answer.texts, answer.bytes, answer.status, drawn)
	if !waited {
		return
	}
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
	if request.InputType == "query" && len(s.queryDelays) > 0 {
		answer.delay, answer.drawn = s.queryDelays[mathrand.IntN(len(s.queryDelays))], true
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
	key                 string
	hosts               []string
	throttleEvery       int
	latency             time.Duration
	draws               *stubDraws[time.Duration]
	answerTime          standIn
	documentsLatency    time.Duration
	documentsAnswerTime standIn
	queryDelays         []time.Duration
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
	ln, config, _, err := listenStandInTLS(opts.listen, opts.hosts, opts.certOut)
	if err != nil {
		return nil, err
	}
	embedder := &stubEmbedder{key: opts.key, throttleEvery: opts.throttleEvery, latency: opts.latency, draws: opts.draws,
		documentsLatency: opts.documentsLatency, queryDelays: opts.queryDelays, lg: opts.lg}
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
	var hosts standInHosts
	fs.Var(&hosts, "host", "a name or IP the certificate covers; repeatable (default localhost, 127.0.0.1, ::1)")
	throttleEvery := fs.Int("throttle-every", 0, "answer 429 to every nth batch, to exercise the queue's throttle path; 0 never does")
	answer := addStandInAnswerFlags(fs, "", "each line the textPayload of one of Dispatch's \"dispatch: request\" lines of a meaning search, answered 2xx, "+
		"holding only "+strings.Join(append(append([]string{}, stubRequestLineFields...), "search_shape"), ", ")+"; it times a query's call (input_type query)",
		0, "the default answers at once, as the local stack's embedder does")
	queryDelays := fs.String("query-delays", "", "file of production's query embedding times, one embed_us of /api/v2/search-records a line; each query call answered with vectors waits a draw of them in place of -sample's or -latency's time (default: none)")
	documentsLatency := fs.Duration("documents-latency", 0, "how long each document batch of the embedding queue (input_type document) waits, which no record of production's times: 0 answers at once, which a run on the copy refuses")
	describe := fs.Bool("describe", false, "print the answer time of each kind of call, as stand-ins.json names it, and exit")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen stub-embed -key-file <path> [-listen <addr>] [-cert-out <pem>] [-host <name or ip>]... [-throttle-every <n>] [-sample <file> | [-no-record <why>] [-latency <duration>]] [-query-delays <file>] [-documents-latency <duration>] [-describe]")
		_, _ = fmt.Fprintln(fs.Output(), "Serves Azure's embeddings route over https with a certificate it generates: point Dispatch's")
		_, _ = fmt.Fprintln(fs.Output(), "DISPATCH_AZURE_EMBED_ENDPOINT at it and its SSL_CERT_FILE at -cert-out, so Dispatch trusts it.")
		_, _ = fmt.Fprintln(fs.Output(), "-query-delays names production's query embedding times, one a line in whole microseconds: the embed_us of")
		_, _ = fmt.Fprintln(fs.Output(), "each record of GET /api/v2/search-records in the window read, leaving out the records whose embed_us is null,")
		_, _ = fmt.Fprintln(fs.Output(), "which made no call; the route answers at most 500 records a page, so a whole window is every page of it")
		_, _ = fmt.Fprintln(fs.Output(), "(jq -r '.items[].embed_us // empty' over each page's body). Each query call (input_type query) the stub")
		_, _ = fmt.Fprintln(fs.Output(), "answers with vectors then waits a time drawn from them uniformly at random, or until its caller gives up, and")
		_, _ = fmt.Fprintln(fs.Output(), "its log line ends \", query delay <n>us\" with the time drawn, so a run's count and percentiles of what the")
		_, _ = fmt.Fprintln(fs.Output(), "stub drew come from its log. A line that is not a whole number of microseconds, 0 or more, and a file with")
		_, _ = fmt.Fprintln(fs.Output(), "no time in it are refused naming the file and the line, before the port is taken. Each request whose body")
		_, _ = fmt.Fprintln(fs.Output(), "the stub read names its model (deployment) on its line, as model \"<name>\", so a run whose Dispatch sends")
		_, _ = fmt.Fprintln(fs.Output(), "two deployments, as a hedged embedding call does, can tell their calls apart.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return stubEmbedOptions{}, err
	}
	if err := readCredentials(credentialFile{"-key", "-key-file", *keyFile, &key}); err != nil {
		return stubEmbedOptions{}, err
	}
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
	}
	var delays []time.Duration
	if *queryDelays != "" {
		read, err := readStubEmbedQueryDelays(*queryDelays)
		if err != nil {
			return stubEmbedOptions{}, err
		}
		delays = read
	}
	if *certOut == "" {
		*certOut = filepath.Join(loadtestRoot(), "stub-embed.pem")
	}
	opts := stubEmbedOptions{listen: *listen, certOut: *certOut, key: key, hosts: hosts, throttleEvery: *throttleEvery, latency: *answer.latency,
		queryDelays: delays, documentsLatency: *documentsLatency, documentsAnswerTime: standInFallbackOf(*documentsLatency, stubEmbedDocumentsWhy), describe: *describe}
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

func readStubEmbedQueryDelays(path string) ([]time.Duration, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("-query-delays %s: %w", path, err)
	}
	defer func() { _ = file.Close() }()
	var delays []time.Duration
	lines := bufio.NewScanner(file)
	for number := 1; lines.Scan(); number++ {
		line := strings.TrimSpace(lines.Text())
		if line == "" {
			continue
		}
		us, err := strconv.ParseInt(line, 10, 64)
		if err != nil || us < 0 || us > math.MaxInt64/int64(time.Microsecond) {
			return nil, fmt.Errorf("-query-delays %s line %d: %q is not a whole number of microseconds, 0 or more", path, number, line)
		}
		delays = append(delays, time.Duration(us)*time.Microsecond)
	}
	if err := lines.Err(); err != nil {
		return nil, fmt.Errorf("-query-delays %s: %w", path, err)
	}
	if len(delays) == 0 {
		return nil, fmt.Errorf("-query-delays %s holds no time", path)
	}
	return delays, nil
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
	standInServing(opts.lg, "https", stub.ln.Addr(), fmt.Sprintf("%s?api-version=%s; certificate %s (SSL_CERT_FILE), %d-wide vectors, throttle every %d, query delays drawn from %d times; queries' %s; document batches' %s",
		stubEmbedRoute, stubEmbedAPIVersion, opts.certOut, stubEmbedDimension, opts.throttleEvery, len(opts.queryDelays), opts.answerTime.says(), opts.documentsAnswerTime.says()))
	return stub.serve()
}
