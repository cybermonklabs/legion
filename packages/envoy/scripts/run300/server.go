package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	mathrand "math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

type embedder struct {
	vectors     map[string][]float32
	delay       time.Duration
	unknown     atomic.Int64
	certificate []byte
	address     string
	proxy, tls  *http.Server
}

type tunnels struct {
	conns chan net.Conn
	done  chan struct{}
}

func (t *tunnels) Accept() (net.Conn, error) {
	select {
	case conn := <-t.conns:
		return conn, nil
	case <-t.done:
		return nil, net.ErrClosed
	}
}
func (t *tunnels) Close() error   { return nil }
func (t *tunnels) Addr() net.Addr { return &net.TCPAddr{} }

func startEmbedder(host string, vectors map[string][]float32, delay time.Duration) (*embedder, error) {
	name := host
	if bare, _, err := net.SplitHostPort(host); err == nil {
		name = bare
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "run300"}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	e := &embedder{vectors: vectors, delay: delay, address: listener.Addr().String(), certificate: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
	inside := &tunnels{conns: make(chan net.Conn), done: make(chan struct{})}
	secure := &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	e.tls = &http.Server{Handler: http.HandlerFunc(e.embed), ReadHeaderTimeout: time.Minute}
	e.tls.RegisterOnShutdown(func() { close(inside.done) })
	e.proxy = &http.Server{ReadHeaderTimeout: time.Minute, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked, _, err := net.SplitHostPort(r.Host)
		if r.Method != http.MethodConnect || err != nil || asked != name {
			http.Error(w, "only the model's host is answered here", http.StatusForbidden)
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		if _, err := conn.Write([]byte("HTTP/1.1 200 OK\r\n\r\n")); err != nil {
			_ = conn.Close()
			return
		}
		inside.conns <- tls.Server(conn, secure)
	})}
	go func() { _ = e.tls.Serve(inside) }()
	go func() { _ = e.proxy.Serve(listener) }()
	return e, nil
}

func (e *embedder) close() {
	_ = e.proxy.Close()
	bounded, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = e.tls.Shutdown(bounded)
}

func (e *embedder) embed(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		Input      []string `json:"input"`
		Dimensions int      `json:"dimensions"`
	}
	if !strings.HasSuffix(r.URL.Path, "/embeddings") || json.NewDecoder(io.LimitReader(r.Body, 1<<24)).Decode(&asked) != nil {
		http.Error(w, "{}", http.StatusBadRequest)
		return
	}
	type item struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	}
	answer := struct {
		Data []item `json:"data"`
	}{}
	for index, text := range asked.Input {
		vector, known := e.vectors[text]
		if !known {
			e.unknown.Add(1)
			vector = make([]float32, asked.Dimensions)
			for i := range vector {
				vector[i] = float32(mathrand.NormFloat64())
			}
		}
		answer.Data = append(answer.Data, item{index, vector})
	}
	select {
	case <-time.After(e.delay):
	case <-r.Context().Done():
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

type server struct {
	command     *exec.Cmd
	folder      string
	address     string
	token, mark string
	client      *http.Client
	sent        atomic.Int64
	ended       chan struct{}
	taken       []taken
}

func startServer(ctx context.Context, s settings, model modelName, e *embedder, mark string) (*server, error) {
	folder, err := os.MkdirTemp(s.work, "run300-server-")
	if err != nil {
		return nil, refuse(exitUsage, "--work: %v", err)
	}
	certificate := filepath.Join(folder, "certificate.pem")
	if err := os.WriteFile(certificate, e.certificate, 0o600); err != nil {
		return nil, err
	}
	address, err := poolAddress(os.Getenv("DATABASE_URL"))
	if err != nil {
		return nil, err
	}
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := free.Addr().(*net.TCPAddr).Port
	_ = free.Close()
	secret := func() string {
		random := make([]byte, 32)
		_, _ = rand.Read(random)
		return hex.EncodeToString(random)
	}
	one := &server{folder: folder, address: fmt.Sprintf("http://127.0.0.1:%d", port), token: secret(), mark: mark, client: &http.Client{Timeout: time.Minute}, ended: make(chan struct{})}
	log, err := os.OpenFile(filepath.Join(folder, "server.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	defer func() { _ = log.Close() }()
	one.command = exec.Command(s.server)
	one.command.Dir, one.command.Stdout, one.command.Stderr = folder, log, log
	one.command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	one.command.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + folder, "TMPDIR=" + folder,
		"DATABASE_URL=" + address,
		"DISPATCH_ROLES=api,rooms", "DISPATCH_FILE_SEARCH=all", "DISPATCH_MEANING_VECTOR_ARMS=off", "DISPATCH_VERSION_PASS=off", "DISPATCH_NATS_DISABLED=1",
		"DISPATCH_POOL_SIZE_SHARED=" + strconv.Itoa(s.pool),
		"DISPATCH_LISTEN_HOST=127.0.0.1", "DISPATCH_PORT=" + strconv.Itoa(port), "DISPATCH_SERVER_URL=" + one.address,
		"DISPATCH_AGENT_TOKEN=" + one.token, "DISPATCH_SIGNING_KEY=" + secret(),
		"DISPATCH_EMBEDDER=azure", "DISPATCH_AZURE_EMBED_ENDPOINT=https://" + model.host + "/models", "DISPATCH_AZURE_EMBED_DEPLOYMENT=" + model.deployment,
		"DISPATCH_AZURE_EMBED_KEY=stand-in", "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE=1000000",
		"HTTPS_PROXY=http://" + e.address, "SSL_CERT_FILE=" + certificate,
	}
	for _, name := range []string{"DISPATCH_WEB_DIST", "DISPATCH_MIGRATE_STEP"} {
		if value, set := os.LookupEnv(name); set {
			one.command.Env = append(one.command.Env, name+"="+value)
		}
	}
	if err := one.command.Start(); err != nil {
		return nil, refuse(exitServer, "the server's program does not start: %v", err)
	}
	go func() { _ = one.command.Wait(); close(one.ended) }()
	began := time.Now()
	for !one.ready(ctx) {
		select {
		case <-one.ended:
			last := one.lastLines(12)
			_ = one.stop()
			return nil, refuse(exitServer, "the server ended before it was ready; the end of its log:\n%s", last)
		case <-ctx.Done():
			_ = one.stop()
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
		if time.Since(began) > 3*time.Minute {
			last := one.lastLines(12)
			_ = one.stop()
			return nil, refuse(exitServer, "the server was not ready after 3 minutes; the end of its log:\n%s", last)
		}
	}
	var health struct {
		Commit string `json:"commit"`
	}
	if answer, err := one.client.Get(one.address + "/healthz"); err == nil {
		_ = json.NewDecoder(answer.Body).Decode(&health)
		_ = answer.Body.Close()
	}
	say("server: ready after %.1f s, commit %s, its own setting for the forms is off, %d connections shared, of which searches read on %d", time.Since(began).Seconds(), orDash(health.Commit), s.pool, s.searchPool())
	return one, nil
}

func poolAddress(address string) (string, error) {
	keep := map[string]string{"application_name": poolName, "pool_max_conn_idle_time": "24h", "pool_max_conn_lifetime": "24h"}
	where, err := url.Parse(address)
	if err != nil || where.Scheme == "" {
		return "", refuse(exitUsage, "DATABASE_URL must have the form postgres://...")
	}
	query := where.Query()
	for name, value := range keep {
		query.Set(name, value)
	}
	where.RawQuery = query.Encode()
	return where.String(), nil
}

func (s *server) ready(ctx context.Context) bool {
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(bounded, http.MethodGet, s.address+"/readyz", nil)
	if err != nil {
		return false
	}
	answer, err := s.client.Do(request)
	if err != nil {
		return false
	}
	_ = answer.Body.Close()
	return answer.StatusCode == http.StatusOK
}

func (s *server) lastLines(n int) string {
	text, _ := os.ReadFile(filepath.Join(s.folder, "server.log"))
	lines := strings.Split(strings.TrimSpace(string(text)), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

func (s *server) stop() error {
	_ = s.command.Process.Signal(syscall.SIGTERM)
	select {
	case <-s.ended:
	case <-time.After(40 * time.Second):
		_ = s.command.Process.Kill()
		<-s.ended
	}
	return os.RemoveAll(s.folder)
}

func (s *server) usage() time.Duration {
	folder := fmt.Sprintf("/proc/%d", s.command.Process.Pid)
	tasks, _ := filepath.Glob(folder + "/task/*/schedstat")
	var sum time.Duration
	for _, task := range tasks {
		text, _ := os.ReadFile(task)
		first, _, _ := strings.Cut(string(text), " ")
		n, _ := strconv.ParseInt(first, 10, 64)
		sum += time.Duration(n)
	}
	if sum > 0 {
		return sum
	}
	text, _ := os.ReadFile(folder + "/stat")
	_, after, _ := strings.Cut(string(text), ") ")
	fields := strings.Fields(after)
	if len(fields) < 13 {
		return -1
	}
	user, _ := strconv.ParseInt(fields[11], 10, 64)
	system, _ := strconv.ParseInt(fields[12], 10, 64)
	return time.Duration(user+system) * 10 * time.Millisecond
}

type answer struct {
	status   int
	took     time.Duration
	id       string
	degraded string
	results  int
	total    int
}

func (s *server) search(ctx context.Context, one *search, form string) answer {
	query := url.Values{"q": {one.text}, "limit": {"20"}}
	if one.project != "" {
		query.Set("project", one.project)
	}
	switch one.Narrow {
	case "none", "":
	case "since":
		query.Set("updated_since", one.since)
	case "status":
		query.Set("status", "done")
	default:
		query.Set("kind", one.Narrow)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.address+"/api/v1/search/results?"+query.Encode(), nil)
	if err != nil {
		return answer{}
	}
	request.Header.Set("Authorization", "Bearer "+s.token)
	request.Header.Set("User-Agent", s.mark)
	if form != "off" {
		request.Header.Set("Dispatch-Meaning-Vector-Arms", form)
	}
	s.sent.Add(1)
	began := time.Now()
	response, err := s.client.Do(request)
	if err != nil {
		return answer{took: time.Since(began)}
	}
	defer func() { _ = response.Body.Close() }()
	text, err := io.ReadAll(response.Body)
	out := answer{status: response.StatusCode, took: time.Since(began)}
	var body struct {
		Results  []json.RawMessage `json:"results"`
		Total    int               `json:"total"`
		SearchID string            `json:"search_id"`
		Degraded string            `json:"degraded"`
	}
	if err != nil || json.Unmarshal(text, &body) != nil {
		if out.status == http.StatusOK {
			out.status = 0
		}
		return out
	}
	out.id, out.degraded, out.results, out.total = body.SearchID, body.Degraded, len(body.Results), body.Total
	return out
}
