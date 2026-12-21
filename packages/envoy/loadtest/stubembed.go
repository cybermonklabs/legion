package main

// loadgen stub-embed: the Azure AI Foundry embeddings endpoint, stood in for a deployment that
// has no Azure resource, so meaning search embeds what the seed writes and a load step measures
// a deployment whose search behaves like itself rather than one that embeds nothing.
//
// Dispatch's own client is the contract (internal/dispatch/embed/azure.go): the stub serves the
// route and api-version that client posts to (azureEmbeddingsRoute, azureAPIVersion), answers one
// vector per input text of embed.Dimension (1536) floats, and refuses what Azure refuses - a batch
// past 96 texts or 320,000 bytes of input (azureMaxBatchTexts, azureMaxBatchBytes), a width other
// than 1536, and a request whose api-key header is not the key the stub was given. Each vector is
// derived from its text alone (stubEmbedVectorOf), so the same text has the same vector in every
// process and on every machine: a seed embedded twice ranks the same both times.
//
// It serves https with a certificate it generates, because Dispatch refuses an endpoint that is
// not an absolute https URL with a host and no query or fragment
// (cmd/dispatch/embedder.go:resolveAzureEmbedder). The certificate is its own root, written as
// PEM where -cert-out names, so whoever starts Dispatch points SSL_CERT_FILE at that file and
// Dispatch trusts the stub with no other change.
//
// The pace is Dispatch's own, never the stub's: DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE, which is
// 1,000,000 for the production deployment, bounds what Dispatch spends, and background work gets
// two thirds of it (internal/dispatch/embed/azure.go:123). The stub answers as fast as it can
// hash, which is faster than that pace, so a seed waits on Dispatch's queue rather than on this
// server; -throttle-every makes it answer 429 on purpose, which is the one way to exercise the
// queue's throttle path without a real quota.

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// What Dispatch's Azure client sends and accepts, held here because the client holds them
// unexported and the load test does not import the server: the route and api-version it posts to
// (internal/dispatch/embed/azure.go:22-23, azureEmbeddingsRoute and azureAPIVersion), the key
// header it sets for the key form of credential (azure.go:211), the batch limits it is built with
// (azure.go:29 azureMaxBatchTexts, azure.go:36 azureMaxBatchBytes) and the width every vector has
// (internal/dispatch/embed/embed.go:23, embed.Dimension, the width of embeddings.embedding and its
// HNSW index), which TestStubEmbedAnswersDispatchsOwnAzureClient holds the stub's to.
const (
	stubEmbedRoute      = "/embeddings"
	stubEmbedAPIVersion = "2024-05-01-preview"
	stubEmbedKeyHeader  = "api-key"
	stubEmbedMaxTexts   = 96
	stubEmbedMaxBytes   = 320_000
	stubEmbedDimension  = 1536
)

// stubEmbedRequestLimit bounds how much of a request body is read. A batch the client means
// carries at most stubEmbedMaxBytes of text plus its JSON, so 16 MiB is generous for anything
// Azure would be asked, and a body past it is refused rather than read without end.
const stubEmbedRequestLimit = 16 << 20

// stubEmbedRequest is what the stub reads of the body Dispatch's client sends: Azure's
// embeddings request, which the decoder inventory holds to the client's own type
// (embed.AzureEmbedRequest).
type stubEmbedRequest struct {
	Input      []string `json:"input"`
	InputType  string   `json:"input_type"`
	Dimensions int      `json:"dimensions"`
}

// stubEmbedVector is one answered vector: the index of the text it embeds, which the client
// places the vector by rather than trusting the order (azure.go:placeAzureVectors).
type stubEmbedVector struct {
	Index     int       `json:"index"`
	Embedding []float32 `json:"embedding"`
}

// stubEmbedResponse is the body of an answered batch (azure.go:azureEmbedResponse).
type stubEmbedResponse struct {
	Data []stubEmbedVector `json:"data"`
}

// stubEmbedRefusal is the body of a refusal: the shape the client reads an error code out of
// (azure.go:azureErrorResponse, azureStatusError). The codes are the stub's own words; the
// client quotes whatever code it is given in the error it returns.
type stubEmbedRefusal struct {
	Error struct {
		Code string `json:"code"`
	} `json:"error"`
}

// stubEmbedder answers the embeddings route. key is the api-key every request must carry;
// throttleEvery makes every nth batch a 429, and 0 never does; batches counts the batches that
// decoded, which is what throttleEvery counts. A query's call (input_type query) waits a time drawn
// from draws, or latency where no sample was given; a document batch of the embedding queue
// (input_type document) waits documentsLatency, since no record of production's times one.
type stubEmbedder struct {
	key              string
	throttleEvery    int
	latency          time.Duration
	draws            *stubDraws[time.Duration]
	documentsLatency time.Duration
	batches          atomic.Int64
	lg               *log.Logger
}

// stubEmbedAnswer is one request's outcome: the status and body to write, and the batch the
// request carried, which the log line reports, with its input_type where it decoded.
type stubEmbedAnswer struct {
	status    int
	body      any
	texts     int
	bytes     int
	inputType string
}

// stubEmbedRefuse is an answer that carries only an error code, as Azure refuses.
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
// it, or after a later request's own line.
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
	s.lg.Printf("%s %s: %d texts, %d bytes, HTTP %d", r.Method, r.URL.Path, answer.texts, answer.bytes, answer.status)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(answer.status)
	if _, err := w.Write(payload); err != nil {
		s.lg.Printf("write the answer: %v", err)
	}
}

// answer is what the stub replies to one request, and what that request carried. It refuses in
// the order Azure would notice: the route, the method and the api-version first, then the
// credential, then the batch, so a wrong key never tells the caller anything about its texts.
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
	// Every answer from here on names the batch it saw, so one log line reports every request
	// that carried one, refused or not, and the batch's input_type, which its count and wait take.
	batch := func(answer stubEmbedAnswer) stubEmbedAnswer {
		answer.texts, answer.bytes, answer.inputType = len(request.Input), bytesIn, request.InputType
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
	return batch(stubEmbedAnswer{status: http.StatusOK, body: stubEmbedResponse{Data: data}})
}

// stubEmbedVectorOf is text's vector: SHA-256 of the text, then of that digest with a block
// counter, expanded to stubEmbedDimension floats in [-1, 1) and scaled to unit length. Nothing
// here reads a clock, a map's order or a random source, and SHA-256 and IEEE floats are the same
// everywhere, so one text has one vector in every process and on every machine - which is what
// lets a search over a seed the stub embedded be compared with the same search tomorrow. Unit
// length is what meaning search's cosine distance expects of a model's output; a vector of
// different lengths would make distance depend on text length rather than on text.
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
	// A zero vector would need 1,536 words to be exactly half of 2^32, which SHA-256 does not
	// do; the guard is here so a scale by zero is impossible rather than improbable.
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

// stubEmbedDocumentsWhy is why a document batch's answer time is the stated fallback: no record of
// production's holds one.
const stubEmbedDocumentsWhy = "Dispatch logs no line per embedding call, and a meaning search's request line times its query's call alone, " +
	"so production's record holds no time of the embedding queue's document batches: each waits the stated -documents-latency"

// stubEmbedOptions is what `loadgen stub-embed` was given, as newStubEmbed takes it.
type stubEmbedOptions struct {
	// listen is the address to serve https on, and certOut where the certificate is written as
	// PEM; an empty certOut writes none, which only a test does.
	listen, certOut string
	// key is the api-key every request must carry.
	key string
	// hosts are the names and IPs the certificate covers; empty means standInDefaultHosts.
	hosts []string
	// throttleEvery answers 429 to every nth batch; 0 never does.
	throttleEvery int
	// latency is how long a query's call waits where no sample was given, and documentsLatency how
	// long a document batch waits; 0 answers at once, which a local stack takes and a run on the
	// copy refuses. draws are the sample's answer times, and answerTime and documentsAnswerTime the
	// records -describe prints.
	latency             time.Duration
	draws               *stubDraws[time.Duration]
	answerTime          standIn
	documentsLatency    time.Duration
	documentsAnswerTime standIn
	describe            bool
	lg                  *log.Logger
}

// stubEmbedDescription is what -describe prints: the answer time of each kind of call, under the
// key stand-ins.json names it by.
type stubEmbedDescription struct {
	Embed     standIn `json:"embed"`
	Documents standIn `json:"embed_documents"`
}

// stubEmbed is a stub that is listening: the server, its listener, and the certificate it wrote.
type stubEmbed struct {
	server  *http.Server
	ln      net.Listener
	certPEM []byte
}

// newStubEmbed takes the port and then writes the certificate (listenStandInTLS), so a port
// already in use or a certificate path that cannot be written fails before anything is served, and
// a certificate on disk means a stub that serves. It does not serve: the caller calls serve.
func newStubEmbed(opts stubEmbedOptions) (*stubEmbed, error) {
	if opts.key == "" {
		return nil, errors.New("the stub needs the api-key it is to require")
	}
	ln, config, certPEM, err := listenStandInTLS(opts.listen, opts.hosts, opts.certOut)
	if err != nil {
		return nil, err
	}
	embedder := &stubEmbedder{key: opts.key, throttleEvery: opts.throttleEvery, latency: opts.latency, draws: opts.draws,
		documentsLatency: opts.documentsLatency, lg: opts.lg}
	server := &http.Server{
		Handler:           countStandIn(embedder, opts.lg, func(*http.Request) string { return stubEmbedKey }, stubEmbedKey, stubEmbedDocumentsKey),
		TLSConfig:         config,
		ReadHeaderTimeout: 10 * time.Second,
	}
	return &stubEmbed{server: server, ln: ln, certPEM: certPEM}, nil
}

// addr is the address the stub listens on, with the port the kernel gave a :0 listen.
func (s *stubEmbed) addr() string { return s.ln.Addr().String() }

// serve answers until close; a closed server is how it ends, not a failure.
func (s *stubEmbed) serve() error {
	if err := s.server.ServeTLS(s.ln, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *stubEmbed) close() error { return s.server.Close() }

// stubEmbedSample reads the embedder's answer times of a query's call from sample: every line must
// be one of Dispatch's request lines of a meaning search (its search_shape starts "meaning"),
// answered 2xx, of the sample's day, each read for its time outside Dispatch's waits
// (stubRequestLines): the query's embedding call and the search's own work around it. Production
// logs no line per embedding call, and a meaning search makes one for its query.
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

// stubEmbedArgs is what `loadgen stub-embed` was given, as options newStubEmbed takes: every
// input checked, its sample read and the key read out of the file -key-file names, before the port
// is taken. The caller sets lg. It is a function of its own so a test reads the options a command
// line resolves to without serving on them.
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
	documentsLatency := fs.Duration("documents-latency", 0, "how long each document batch of the embedding queue (input_type document) waits, which no record of production's times: 0 answers at once, which a run on the copy refuses")
	describe := fs.Bool("describe", false, "print the answer time of each kind of call, as stand-ins.json names it, and exit")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen stub-embed -key-file <path> [-listen <addr>] [-cert-out <pem>] [-host <name or ip>]... [-throttle-every <n>] [-sample <file> | [-no-record <why>] [-latency <duration>]] [-documents-latency <duration>] [-describe]")
		_, _ = fmt.Fprintln(fs.Output(), "Serves Azure's embeddings route over https with a certificate it generates: point Dispatch's")
		_, _ = fmt.Fprintln(fs.Output(), "DISPATCH_AZURE_EMBED_ENDPOINT at it and its SSL_CERT_FILE at -cert-out, so Dispatch trusts it.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return stubEmbedOptions{}, err
	}
	// The key is a credential, so it is read from its file before anything else is judged
	// (readCredentials); -key, given at all, was refused by parseArgs: an api-key on a command
	// line is in the argv of this process and of any ssh that carried it, for as long as the stub
	// serves.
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
	if *certOut == "" {
		*certOut = filepath.Join(loadtestRoot(), "stub-embed.pem")
	}
	opts := stubEmbedOptions{listen: *listen, certOut: *certOut, key: key, hosts: hosts, throttleEvery: *throttleEvery, latency: *answer.latency,
		documentsLatency: *documentsLatency, documentsAnswerTime: standInFallbackOf(*documentsLatency, stubEmbedDocumentsWhy), describe: *describe}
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
	standInServing(opts.lg, "https", stub.ln.Addr(), fmt.Sprintf("%s?api-version=%s; certificate %s (SSL_CERT_FILE), %d-wide vectors, throttle every %d; queries' %s; document batches' %s",
		stubEmbedRoute, stubEmbedAPIVersion, opts.certOut, stubEmbedDimension, opts.throttleEvery, opts.answerTime.says(), opts.documentsAnswerTime.says()))
	return stub.serve()
}
