package main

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

const (
	stubEmbedRoute      = "/embeddings"
	stubThrottleRoute   = "/throttle"
	stubEmbedAPIVersion = "2024-05-01-preview"
	stubEmbedKeyHeader  = "api-key"
	stubEmbedMaxTexts   = 96
	stubEmbedMaxBytes   = 320_000
	stubEmbedDimension  = 1536
)

const stubEmbedRequestLimit = 16 << 20

const stubEmbedCertLife = 30 * 24 * time.Hour

var stubEmbedDefaultHosts = []string{"localhost", "127.0.0.1", "::1"}

type stubEmbedRequest struct {
	Model          string   `json:"model"`
	Input          []string `json:"input"`
	InputType      string   `json:"input_type"`
	Dimensions     int      `json:"dimensions"`
	EncodingFormat string   `json:"encoding_format"`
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

type stubEmbedAnswer struct {
	status  int
	body    any
	texts   int
	bytes   int
	queried int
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

type stubEmbedOptions struct {
	listen, certOut string
	key             string
	hosts           []string
	throttleControl bool
	throttleEvery   int
	queryVectors    map[string][]float32
	lg              *log.Logger
}

type stubEmbed struct {
	server *http.Server
	ln     net.Listener
}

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

type stubEmbedHosts []string

func (h *stubEmbedHosts) String() string { return strings.Join(*h, ",") }

func (h *stubEmbedHosts) Set(value string) error {
	if strings.TrimSpace(value) == "" {
		return errors.New("a host is a name or an IP, not empty")
	}
	*h = append(*h, strings.TrimSpace(value))
	return nil
}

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
