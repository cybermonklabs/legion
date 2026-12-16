package main

// loadgen stub-embed: the Azure AI Foundry embeddings endpoint, stood in for a deployment that
// has no Azure resource, so meaning search embeds what the seed writes and a load step measures
// a deployment whose search behaves like itself rather than one that embeds nothing.
//
// Dispatch's own client is the contract (internal/dispatch/embed/azure.go): the stub serves the
// route and api-version that client posts to (azureEmbeddingsRoute, azureAPIVersion), answers one
// vector per input text of embed.Dimension floats, and refuses what Azure refuses - a batch past
// 96 texts or 320,000 bytes of input (azureMaxBatchTexts, azureMaxBatchBytes), a width other than
// 1536, and a request whose api-key header is not the key the stub was given. Each vector is
// derived from its text alone (stubEmbedVectorOf), so the same text has the same vector in every
// process and on every machine: a seed embedded twice ranks the same both times.
//
// -query-vectors names the one exception, for a caller whose stored vectors are not the stub's:
// a file that gives a query text the vector to answer for it, so a measurement's search queries
// land in the space of the vectors a seed wrote. It changes only a text Dispatch embeds as a
// query whose text the file names; every other text, a document's of the same words included,
// keeps its hashed vector, and without the flag nothing changes.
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
// queue's throttle path without a real quota. -throttle-control serves POST /throttle beside the
// embeddings route, which arms a 429 for the next batch carrying one text of a given SHA-256,
// once, for stubThrottleArmLife, and answers the arm's own id; DELETE /throttle names an arm by
// its id and cancels it, or answers that it was already consumed, expired or cancelled. Each
// arm's consumption, expiry and cancellation is a log line naming its id, so arming the same text
// again is told apart from the arm before it. A caller that throttles one row's call reaches it
// whatever else reaches the stub, and one that arms nothing changes nothing the stub answers.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// What Dispatch's Azure client sends and accepts, held here because the client holds them
// unexported: the route and api-version it posts to
// (internal/dispatch/embed/azure.go:22-23, azureEmbeddingsRoute and azureAPIVersion), the key
// header it sets for the key form of credential (azure.go:211), the batch limits it is built
// with (azure.go:29 azureMaxBatchTexts, azure.go:36 azureMaxBatchBytes) and the width every
// vector has (internal/dispatch/embed/embed.go:23, embed.Dimension, the width of
// embeddings.embedding and its HNSW index).
const (
	stubEmbedRoute      = "/embeddings"
	stubThrottleRoute   = "/throttle"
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

// stubEmbedCertLife is how long the generated certificate is valid. A load test runs for hours
// and a stack is rebuilt for each one, so 30 days is long for its purpose; nothing renews it.
const stubEmbedCertLife = 30 * 24 * time.Hour

// stubEmbedDefaultHosts is what the certificate covers when -host names nothing: the loopback
// names a Dispatch on the same box dials.
var stubEmbedDefaultHosts = []string{"localhost", "127.0.0.1", "::1"}

// stubEmbedRequest is the body Dispatch's client sends (azure.go:azureEmbedRequest).
type stubEmbedRequest struct {
	Model          string   `json:"model"`
	Input          []string `json:"input"`
	InputType      string   `json:"input_type"`
	Dimensions     int      `json:"dimensions"`
	EncodingFormat string   `json:"encoding_format"`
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
// decoded, which is what throttleEvery counts; queryVectors is what -query-vectors gave, nil
// without it. throttleControl serves stubThrottleRoute; arms holds every arm it made, in the order
// it made them, and armed counts them, which numbers each arm's id; now is its clock, time.Now
// where nil.
type stubEmbedder struct {
	key             string
	throttleEvery   int
	throttleControl bool
	queryVectors    map[string][]float32
	batches         atomic.Int64
	lg              *log.Logger
	mu              sync.Mutex
	arms            []*stubThrottleArm
	armed           int
	now             func() time.Time
}

// stubThrottleArmLife is how long an arm waits for a batch carrying its text: past it the arm
// expires, so an arm whose batch never came throttles no later caller's call.
const stubThrottleArmLife = 120 * time.Second

func (s *stubEmbedder) clock() time.Time {
	if s.now == nil {
		return time.Now()
	}
	return s.now()
}

// stubThrottleRequest is the body of a request to stubThrottleRoute: the SHA-256 of a text, in
// hex, to arm (POST), or the id of the arm to cancel (DELETE).
type stubThrottleRequest struct {
	SHA256 string `json:"sha256,omitempty"`
	Arm    string `json:"arm,omitempty"`
}

// An arm's states: armed until a batch consumes it, it expires or a DELETE cancels it.
const (
	stubArmArmed     = "armed"
	stubArmConsumed  = "consumed"
	stubArmExpired   = "expired"
	stubArmCancelled = "cancelled"
)

// stubThrottleArm is one arming: its id, the digest it throttles, when it expires and its state.
type stubThrottleArm struct {
	id      string
	digest  string
	expires time.Time
	state   string
}

// stubThrottleAnswer answers an arming or a cancellation: the arm's id, its digest and its state.
type stubThrottleAnswer struct {
	Arm    string `json:"arm"`
	SHA256 string `json:"sha256"`
	State  string `json:"state"`
}

// arm arms a digest for stubThrottleArmLife under a new id (POST), refusing one that is no
// SHA-256 in lowercase hex, or cancels the arm a DELETE names: 200 where it stood, 409 with the
// state it had reached where it did not, 404 where the stub made no arm of that id.
func (s *stubEmbedder) arm(r *http.Request) stubEmbedAnswer {
	var request stubThrottleRequest
	payload, err := io.ReadAll(io.LimitReader(r.Body, 1024))
	if err != nil || json.Unmarshal(payload, &request) != nil {
		return stubEmbedRefuse(http.StatusBadRequest, "invalid_request")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expireArms()
	if r.Method == http.MethodDelete {
		for _, one := range s.arms {
			if one.id != request.Arm {
				continue
			}
			if one.state != stubArmArmed {
				return stubEmbedAnswer{status: http.StatusConflict, body: stubThrottleAnswer{Arm: one.id, SHA256: one.digest, State: one.state}}
			}
			one.state = stubArmCancelled
			s.lg.Printf("throttle: cancelled %s %s", one.id, one.digest)
			return stubEmbedAnswer{status: http.StatusOK, body: stubThrottleAnswer{Arm: one.id, SHA256: one.digest, State: one.state}}
		}
		return stubEmbedRefuse(http.StatusNotFound, "no_such_arm")
	}
	if decoded, err := hex.DecodeString(request.SHA256); err != nil || len(decoded) != sha256.Size || strings.ToLower(request.SHA256) != request.SHA256 {
		return stubEmbedRefuse(http.StatusBadRequest, "invalid_sha256")
	}
	s.armed++
	one := &stubThrottleArm{id: fmt.Sprintf("arm-%d", s.armed), digest: request.SHA256, expires: s.clock().Add(stubThrottleArmLife), state: stubArmArmed}
	s.arms = append(s.arms, one)
	s.lg.Printf("throttle: armed %s %s for %s", one.id, one.digest, stubThrottleArmLife)
	return stubEmbedAnswer{status: http.StatusAccepted, body: stubThrottleAnswer{Arm: one.id, SHA256: one.digest, State: one.state}}
}

// expireArms marks each standing arm past its life expired and logs it; the caller holds mu.
func (s *stubEmbedder) expireArms() {
	now := s.clock()
	for _, one := range s.arms {
		if one.state == stubArmArmed && now.After(one.expires) {
			one.state = stubArmExpired
			s.lg.Printf("throttle: expired %s %s", one.id, one.digest)
		}
	}
}

// takeArmed answers whether input carries a text a standing arm throttles, and consumes the
// earliest such arm, so each arming throttles one batch; it expires each arm past its life first.
func (s *stubEmbedder) takeArmed(input []string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expireArms()
	if !slices.ContainsFunc(s.arms, func(one *stubThrottleArm) bool { return one.state == stubArmArmed }) {
		return false
	}
	carried := make(map[string]bool, len(input))
	for _, text := range input {
		digest := sha256.Sum256([]byte(text))
		carried[hex.EncodeToString(digest[:])] = true
	}
	for _, one := range s.arms {
		if one.state == stubArmArmed && carried[one.digest] {
			one.state = stubArmConsumed
			s.lg.Printf("throttle: consumed %s %s", one.id, one.digest)
			return true
		}
	}
	return false
}

// stubEmbedAnswer is one request's outcome: the status and body to write, and the batch the
// request carried and how many of its texts were answered from -query-vectors, which the log
// line reports.
type stubEmbedAnswer struct {
	status  int
	body    any
	texts   int
	bytes   int
	queried int
}

// stubEmbedRefuse is an answer that carries only an error code, as Azure refuses.
func stubEmbedRefuse(status int, code string) stubEmbedAnswer {
	var body stubEmbedRefusal
	body.Error.Code = code
	return stubEmbedAnswer{status: status, body: body}
}

// ServeHTTP writes the answer's log line before the answer itself. Dispatch's client decodes the
// JSON and closes the body without reading the chunked end, so it can have its whole answer, and
// send its next request on another connection, while this handler is still between its write and
// its return; a line logged after the write could reach the log after the caller had read it, or
// after a later request's own line.
func (s *stubEmbedder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	answer := s.answer(r)
	payload, err := json.Marshal(answer.body)
	if err != nil {
		answer = stubEmbedRefuse(http.StatusInternalServerError, "encode_failed")
		payload, _ = json.Marshal(answer.body)
	}
	if s.queryVectors == nil {
		s.lg.Printf("%s %s: %d texts, %d bytes, HTTP %d", r.Method, r.URL.Path, answer.texts, answer.bytes, answer.status)
	} else {
		s.lg.Printf("%s %s: %d texts, %d bytes, %d from -query-vectors, HTTP %d",
			r.Method, r.URL.Path, answer.texts, answer.bytes, answer.queried, answer.status)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(answer.status)
	if _, err := w.Write(payload); err != nil {
		s.lg.Printf("write the answer: %v", err)
	}
}

// answer is what the stub replies to one request, and what that request carried. It refuses in
// the order Azure would notice: the route, the method and the api-version first, then the
// credential, then the batch, so a wrong key never tells the caller anything about its texts.
// With throttleControl, a POST to stubThrottleRoute carrying the key arms a digest and a DELETE
// cancels the arm its id names (arm).
func (s *stubEmbedder) answer(r *http.Request) stubEmbedAnswer {
	if s.throttleControl && strings.HasSuffix(r.URL.Path, stubThrottleRoute) {
		switch {
		case r.Method != http.MethodPost && r.Method != http.MethodDelete:
			return stubEmbedRefuse(http.StatusMethodNotAllowed, "method_not_allowed")
		case r.Header.Get(stubEmbedKeyHeader) != s.key:
			return stubEmbedRefuse(http.StatusUnauthorized, "unauthorized")
		}
		return s.arm(r)
	}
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
	// that carried one, refused or not.
	batch := func(answer stubEmbedAnswer) stubEmbedAnswer {
		answer.texts, answer.bytes = len(request.Input), bytesIn
		return answer
	}
	n := s.batches.Add(1)
	if s.takeArmed(request.Input) || (s.throttleEvery > 0 && n%int64(s.throttleEvery) == 0) {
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
	queried := 0
	for i, text := range request.Input {
		vector, given := s.queryVectors[text]
		if given && request.InputType == "query" {
			queried++
		} else {
			vector = stubEmbedVectorOf(text)
		}
		data[i] = stubEmbedVector{Index: i, Embedding: vector}
	}
	answer := batch(stubEmbedAnswer{status: http.StatusOK, body: stubEmbedResponse{Data: data}})
	answer.queried = queried
	return answer
}

// readStubQueryVectors reads the file -query-vectors names: one JSON object whose every member is
// a query text and the vector the stub answers for it, kept as the file gives it. Meaning search
// ranks by cosine distance, which reads a vector's direction and not its length, so any length
// serves. It refuses a file it cannot read, one that names no text or an empty one, and a vector
// of another width than stubEmbedDimension or with every component zero, which has no direction.
// Every component is finite: JSON holds no NaN or infinity, and the decoder refuses a number past
// float32's range. A refusal quotes nothing of the file or of its path, since a file's texts and
// vectors are its writer's and a path given by mistake can be a credential.
func readStubQueryVectors(path string) (map[string][]float32, error) {
	payload, err := os.ReadFile(path)
	if err != nil {
		// The text of an *os.PathError holds the path; its cause alone does not.
		var cause *os.PathError
		if errors.As(err, &cause) {
			err = cause.Err
		}
		return nil, fmt.Errorf("it cannot be read: %w", err)
	}
	var vectors map[string][]float32
	if json.Unmarshal(payload, &vectors) != nil {
		// The decoder's error can quote the number or the character it stopped at.
		return nil, errors.New("it is no JSON object of query texts and vectors of numbers")
	}
	if len(vectors) == 0 {
		return nil, errors.New("it names no query text")
	}
	for text, vector := range vectors {
		switch {
		case text == "":
			return nil, errors.New("it names an empty query text")
		case len(vector) != stubEmbedDimension:
			return nil, fmt.Errorf("a vector is %d wide, not %d", len(vector), stubEmbedDimension)
		case !slices.ContainsFunc(vector, func(component float32) bool { return component != 0 }):
			return nil, errors.New("a vector has every component zero")
		}
	}
	return vectors, nil
}

// stubEmbedVectorOf is text's vector: SHA-256 of the text, then of that digest with a block
// counter, expanded to stubEmbedDimension floats in [-1, 1) and scaled to unit length. Nothing
// here reads a clock, a map's order or a random source, and SHA-256 and IEEE floats are the same
// everywhere, so one text has one vector in every process and on every machine - which is what
// lets a search over a seed the stub embedded be compared with the same search tomorrow.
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

// stubEmbedCertificate generates the certificate the stub serves and the PEM whoever starts
// Dispatch points SSL_CERT_FILE at. One self-signed certificate is both: marked a CA so it
// verifies as a root, and carrying every name and IP given as a subject alternative name, which
// is what Go's verifier matches the dialed host against (it reads no common name).
func stubEmbedCertificate(hosts []string, now time.Time) (tls.Certificate, []byte, error) {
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
		Subject:               pkix.Name{CommonName: "loadgen stub-embed"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(stubEmbedCertLife),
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

// stubEmbedOptions is what `loadgen stub-embed` was given, as newStubEmbed takes it.
type stubEmbedOptions struct {
	// listen is the address to serve https on, and certOut where the certificate is written as
	// PEM; an empty certOut writes none, which only a test does.
	listen, certOut string
	// key is the api-key every request must carry.
	key string
	// hosts are the names and IPs the certificate covers; empty means stubEmbedDefaultHosts.
	hosts []string
	// throttleEvery answers 429 to every nth batch; 0 never does. throttleControl serves
	// stubThrottleRoute, which arms a 429 for one batch carrying a text of a given digest.
	throttleControl bool
	throttleEvery   int
	// queryVectors is the vector of each query text -query-vectors names; nil without it.
	queryVectors map[string][]float32
	lg           *log.Logger
}

// stubEmbed is a stub that is listening: the server, its listener, and the certificate it wrote.
type stubEmbed struct {
	server  *http.Server
	ln      net.Listener
	certPEM []byte
}

// newStubEmbed takes the port and writes the certificate, so a port already in use or a
// certificate path that cannot be written fails before anything is served. It does not serve:
// the caller calls serve.
func newStubEmbed(opts stubEmbedOptions) (*stubEmbed, error) {
	if opts.key == "" {
		return nil, errors.New("the stub needs the api-key it is to require")
	}
	hosts := opts.hosts
	if len(hosts) == 0 {
		hosts = stubEmbedDefaultHosts
	}
	certificate, certPEM, err := stubEmbedCertificate(hosts, time.Now())
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", opts.listen)
	if err != nil {
		return nil, err
	}
	if opts.certOut != "" {
		if err := os.MkdirAll(filepath.Dir(opts.certOut), 0o755); err != nil {
			_ = ln.Close()
			return nil, err
		}
		if err := os.WriteFile(opts.certOut, certPEM, 0o644); err != nil {
			_ = ln.Close()
			return nil, fmt.Errorf("write %s: %w", opts.certOut, err)
		}
	}
	server := &http.Server{
		Handler:           &stubEmbedder{key: opts.key, throttleEvery: opts.throttleEvery, throttleControl: opts.throttleControl, queryVectors: opts.queryVectors, lg: opts.lg},
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12},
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

// stubEmbedHosts is the repeatable -host flag: each value is a name or an IP the certificate
// covers.
type stubEmbedHosts []string

func (h *stubEmbedHosts) String() string { return strings.Join(*h, ",") }

func (h *stubEmbedHosts) Set(value string) error {
	if strings.TrimSpace(value) == "" {
		return errors.New("a host is a name or an IP, not empty")
	}
	*h = append(*h, strings.TrimSpace(value))
	return nil
}

// stubEmbedArgs is what `loadgen stub-embed` was given, as options newStubEmbed takes: every
// input checked and the key read out of the file -key-file names, before the port is taken. The
// caller sets lg. It is a function of its own so a test reads the options a command line resolves
// to without serving on them.
func stubEmbedArgs(args []string) (stubEmbedOptions, error) {
	fs := flag.NewFlagSet("stub-embed", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:8443", "address to serve https on")
	var key string
	var keyGiven removedFlag
	keyFile := fs.String("key-file", "", "file holding the api-key header every request must carry (required)")
	keyGiven.register(fs, "key", "-key-file")
	certOut := fs.String("cert-out", "", "where the certificate is written as PEM, for Dispatch's SSL_CERT_FILE (default $LOADTEST_ROOT/stub-embed.pem)")
	var hosts stubEmbedHosts
	fs.Var(&hosts, "host", "a name or IP the certificate covers; repeatable (default localhost, 127.0.0.1, ::1)")
	throttleEvery := fs.Int("throttle-every", 0, "answer 429 to every nth batch, to exercise the queue's throttle path; 0 never does")
	throttleControl := fs.Bool("throttle-control", false, "serve POST "+stubThrottleRoute+`, which arms a 429 for the next batch carrying one text whose SHA-256 its body names ({"sha256": hex}), once, for 120 s, and answers the arm's id, and DELETE `+stubThrottleRoute+` ({"arm": id}), which cancels that arm or answers the state it reached`)
	queryVectorsFile := fs.String("query-vectors", "", "a JSON file of query texts and the vector to answer for each when Dispatch embeds it as a query; every other text keeps its hashed vector")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: loadgen stub-embed -key-file <path> [-listen 127.0.0.1:8443] [-cert-out <pem>] [-host <name or ip>]... [-throttle-every 0] [-throttle-control] [-query-vectors <file>]")
		fmt.Fprintln(fs.Output(), "Serves Azure's embeddings route over https with a certificate it generates: point Dispatch's")
		fmt.Fprintln(fs.Output(), "DISPATCH_AZURE_EMBED_ENDPOINT at it and its SSL_CERT_FILE at -cert-out, so Dispatch trusts it.")
		fs.PrintDefaults()
	}
	if err := parseArgs(fs, args); err != nil {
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
	case key == "":
		return stubEmbedOptions{}, fmt.Errorf("-key-file is required: the api-key Dispatch is configured with (DISPATCH_AZURE_EMBED_KEY)")
	case *listen == "":
		return stubEmbedOptions{}, fmt.Errorf("-listen is required")
	case *throttleEvery < 0:
		return stubEmbedOptions{}, fmt.Errorf("-throttle-every must be 0 or more, not %d", *throttleEvery)
	}
	var queryVectors map[string][]float32
	if *queryVectorsFile != "" {
		var err error
		if queryVectors, err = readStubQueryVectors(*queryVectorsFile); err != nil {
			return stubEmbedOptions{}, fmt.Errorf("-query-vectors: %w", err)
		}
	}
	if *certOut == "" {
		*certOut = filepath.Join(loadtestRoot(), "stub-embed.pem")
	}
	return stubEmbedOptions{listen: *listen, certOut: *certOut, key: key, hosts: hosts, throttleEvery: *throttleEvery, throttleControl: *throttleControl, queryVectors: queryVectors}, nil
}

func runStubEmbed(args []string) error {
	opts, err := stubEmbedArgs(args)
	if err != nil {
		return err
	}
	opts.lg = log.New(os.Stderr, "loadgen stub-embed: ", log.LstdFlags)
	stub, err := newStubEmbed(opts)
	if err != nil {
		return err
	}
	opts.lg.Printf("serving https://%s%s?api-version=%s; certificate %s (SSL_CERT_FILE), %d-wide vectors, throttle every %d, throttle control %t",
		stub.addr(), stubEmbedRoute, stubEmbedAPIVersion, opts.certOut, stubEmbedDimension, opts.throttleEvery, opts.throttleControl)
	if opts.queryVectors != nil {
		opts.lg.Printf("answering %d query texts from -query-vectors", len(opts.queryVectors))
	}
	return stub.serve()
}
