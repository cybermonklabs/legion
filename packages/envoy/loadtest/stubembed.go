package main

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"math/big"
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
	key           string
	throttleEvery int
	batches       atomic.Int64
	queryDelays   []time.Duration
	lg            *log.Logger
}

type stubEmbedAnswer struct {
	status int
	body   any
	model  string
	texts  int
	bytes  int
	delay  time.Duration
	drawn  bool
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
// until its caller gives up, as Dispatch does at its search's embedding bound; the line names the
// delay drawn either way, and the model each request named, so that a run whose Dispatch sends two
// deployments can tell their calls apart.
func (s *stubEmbedder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	answer := s.answer(r)
	payload, err := json.Marshal(answer.body)
	if err != nil {
		answer = stubEmbedRefuse(http.StatusInternalServerError, "encode_failed")
		payload, _ = json.Marshal(answer.body)
	}
	drawn := ""
	if answer.drawn {
		select {
		case <-time.After(answer.delay):
		case <-r.Context().Done():
		}
		drawn = fmt.Sprintf(", query delay %dus", answer.delay.Microseconds())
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
		answer.model, answer.texts, answer.bytes = request.Model, len(request.Input), bytesIn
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
	throttleEvery   int
	queryDelays     []time.Duration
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
		Handler:           &stubEmbedder{key: opts.key, throttleEvery: opts.throttleEvery, queryDelays: opts.queryDelays, lg: opts.lg},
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
	queryDelays := fs.String("query-delays", "", "file of production's query embedding times, one embed_us of /api/v2/search-records a line; each query call is answered after a draw of them (default: at once)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen stub-embed -key-file <path> [-listen 127.0.0.1:8443] [-cert-out <pem>] [-host <name or ip>]... [-throttle-every 0] [-query-delays <file>]")
		_, _ = fmt.Fprintln(fs.Output(), "Serves Azure's embeddings route over https with a certificate it generates: point Dispatch's")
		_, _ = fmt.Fprintln(fs.Output(), "DISPATCH_AZURE_EMBED_ENDPOINT at it and its SSL_CERT_FILE at -cert-out, so Dispatch trusts it.")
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
	return stubEmbedOptions{listen: *listen, certOut: *certOut, key: key, hosts: hosts, throttleEvery: *throttleEvery, queryDelays: delays}, nil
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
	opts.lg = log.New(os.Stderr, "loadgen stub-embed: ", log.LstdFlags)
	stub, err := newStubEmbed(opts)
	if err != nil {
		return err
	}
	opts.lg.Printf("serving https://%s%s?api-version=%s; certificate %s (SSL_CERT_FILE), %d-wide vectors, throttle every %d, query delays drawn from %d times",
		stub.addr(), stubEmbedRoute, stubEmbedAPIVersion, opts.certOut, stubEmbedDimension, opts.throttleEvery, len(opts.queryDelays))
	return stub.serve()
}
