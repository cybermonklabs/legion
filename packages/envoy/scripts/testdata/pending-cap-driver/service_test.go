package pendingcap

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

var (
	brokerPath      = flag.String("broker", "", "supplied broker executable")
	socketPath      = flag.String("socket", "", "private control socket")
	historyPath     = flag.String("history", "", "authoritative bulk_history.sql")
	startUnready    = flag.Bool("start-unready", false, "commit own unready marker before serving constructor")
	numericControls = flag.Bool("budget-controls", false, "write adjacent measurement controls without a stack")
	budgetOutput    = flag.String("budget-output", "", "absolute changed-measurement evidence path")
	observerURLFile = flag.String("observer-url-file", "", "private absolute file for Dispatch's observer URL")
)

// httpForwarder is a transparent loopback HTTP forwarder in front of the actual
// broker binary. It preserves status, headers, and response bytes verbatim and
// records only response-side /v1/pending metadata/bytes during active call
// windows, never request credentials.
type httpForwarder struct {
	mu        sync.Mutex
	backend   string
	recording bool
	exchanges []httpExchange
	transport *http.Transport
}

func newHTTPForwarder(backend string) *httpForwarder {
	return &httpForwarder{
		backend: backend,
		transport: &http.Transport{
			DisableCompression: true,
			Proxy:              nil,
		},
	}
}

func (f *httpForwarder) setBackend(addr string) {
	f.mu.Lock()
	f.backend = addr
	f.mu.Unlock()
}

func (f *httpForwarder) beginWindow() {
	f.mu.Lock()
	f.recording = true
	f.exchanges = nil
	f.mu.Unlock()
}

func (f *httpForwarder) endWindow() []httpExchange {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recording = false
	out := append([]httpExchange(nil), f.exchanges...)
	f.exchanges = nil
	return out
}

func (f *httpForwarder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	backend := f.backend
	f.mu.Unlock()
	if backend == "" {
		http.Error(w, "broker backend not bound", http.StatusBadGateway)
		return
	}
	outReq := r.Clone(r.Context())
	outReq.RequestURI = ""
	outReq.URL.Scheme = "http"
	outReq.URL.Host = backend
	resp, err := f.transport.RoundTrip(outReq)
	if err != nil {
		// Never include request headers or URL query values in error text.
		http.Error(w, "downstream broker unavailable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		http.Error(w, "downstream broker response unreadable", http.StatusBadGateway)
		return
	}

	if r.Method == http.MethodGet && r.URL.Path == "/v1/pending" {
		f.mu.Lock()
		if f.recording {
			f.exchanges = append(f.exchanges, httpExchange{
				Status:      resp.StatusCode,
				ContentType: resp.Header.Get("Content-Type"),
				RetryAfter:  resp.Header.Get("Retry-After"),
				Body:        append([]byte(nil), body...),
			})
		}
		f.mu.Unlock()
	}

	dst := w.Header()
	for k, vals := range resp.Header {
		dst[k] = append([]string(nil), vals...)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

type brokerOutput struct {
	mu          sync.Mutex
	tail        string
	forwarder   *httpForwarder
	backendAddr string
	metricsAddr string
}

func (b *brokerOutput) resetBackend() {
	b.mu.Lock()
	b.backendAddr = ""
	b.metricsAddr = ""
	b.mu.Unlock()
}

func (b *brokerOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tail += string(p)
	for {
		line, rest, ok := strings.Cut(b.tail, "\n")
		if !ok {
			break
		}
		b.tail = rest
		b.observeLineLocked(line)
		if _, err := os.Stdout.WriteString(line + "\n"); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func (b *brokerOutput) observeLineLocked(line string) {
	var rec map[string]any
	if json.Unmarshal([]byte(line), &rec) == nil {
		msg, _ := rec["message"].(string)
		addr, _ := rec["addr"].(string)
		switch msg {
		case "broker listening":
			if addr != "" {
				b.backendAddr = addr
				if b.forwarder != nil {
					b.forwarder.setBackend(addr)
				}
			}
		case "broker metrics listening":
			if addr != "" {
				b.metricsAddr = addr
			}
		}
	}
}

func (b *brokerOutput) addresses() (string, string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.backendAddr, b.metricsAddr
}

type service struct {
	mu          sync.Mutex
	t           *testing.T
	raw         string
	relayURL    string
	forwarder   *httpForwarder
	begin       string
	relay       *pgrelay.Relay
	cmd         *exec.Cmd
	exited      chan error
	stopping    *atomic.Bool
	failed      chan error
	output      *brokerOutput
	history     string
	bootUnready bool
	bootFrom    uint64
	hidden      hiddenFixture
}

func (s *service) start() error {
	if s.cmd != nil {
		return errors.New("owned broker already running")
	}
	if s.bootUnready {
		conn, err := pgx.Connect(s.t.Context(), s.raw)
		if err != nil {
			return errors.New("connect startup readiness seam")
		}
		_, err = conn.Exec(s.t.Context(), `update pending_membership_generations set ready=false,completed_at=null where generation=$1`, store.PendingMembershipGeneration)
		conn.Close(s.t.Context())
		if err != nil {
			return errors.New("set startup readiness seam")
		}
	}
	backend, _ := s.output.addresses()
	s.output.resetBackend()
	s.bootFrom = s.relay.Snapshot().Through
	cmd := exec.Command(*brokerPath)
	env := os.Environ()
	env = setEnv(env, "BROKER_DATABASE_URL", s.relayURL)
	// The first boot keeps the supplied public URL untouched. A fixture restart
	// binds the original actual broker address, keeping every approve_url,
	// audience and existing client endpoint intact. Only Dispatch's wrapper
	// routes through the separate HTTP observer.
	if backend != "" {
		env = setEnv(env, "BROKER_LISTEN_ADDR", backend)
		publicURL := os.Getenv("BROKER_PUBLIC_URL")
		if strings.HasSuffix(publicURL, ":0") {
			publicURL = "http://" + backend
		}
		env = setEnv(env, "BROKER_PUBLIC_URL", publicURL)
	}
	cmd.Env = s.hiddenEnvironment(env)
	cmd.Stdout = s.output
	cmd.Stderr = s.output
	if err := cmd.Start(); err != nil {
		return errors.New("supplied broker failed to start")
	}
	s.cmd = cmd
	s.exited = make(chan error, 1)
	s.stopping = &atomic.Bool{}
	exited, stopping := s.exited, s.stopping
	go func() {
		err := cmd.Wait()
		if !stopping.Load() {
			s.failed <- errors.New("supplied broker exited unexpectedly")
		}
		exited <- err
	}()
	return nil
}

func setEnv(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, v := range env {
		if !strings.HasPrefix(v, key+"=") {
			out = append(out, v)
		}
	}
	return append(out, key+"="+value)
}

func (s *service) stop(ctx context.Context) error {
	if s.cmd == nil {
		return errors.New("owned broker is not running")
	}
	s.stopping.Store(true)
	_ = s.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-s.exited:
		s.cmd = nil
		return nil
	case <-ctx.Done():
		_ = s.cmd.Process.Kill()
		<-s.exited
		s.cmd = nil
		return errors.New("owned broker did not quiesce before deadline")
	}
}

func (s *service) sentinel(ctx context.Context) (string, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	sql := "select 'pending_cap_nonce_" + hex.EncodeToString(nonce[:]) + "'"
	conn, err := pgx.Connect(ctx, s.relayURL)
	if err != nil {
		return "", errors.New("cannot connect in-band nonce client")
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := conn.Exec(ctx, sql); err != nil {
		return "", errors.New("in-band nonce did not complete")
	}
	return sql, nil
}

func (s *service) fixture(ctx context.Context, kind, approver string, boundary int) error {
	if err := s.stop(ctx); err != nil {
		return err
	}
	st, err := store.Open(ctx, s.raw)
	if err != nil {
		return errors.New("offline fixture connection failed")
	}
	defer st.Close()
	completed := s.t.Run("offline-"+kind, func(t *testing.T) {
		// Each kind registers every record it inserts or updates in bulk_fixture_affected:
		// BulkFixture derives membership anchors for exactly those records.
		storetest.BulkFixture(t, st, func(tx pgx.Tx) error {
			switch kind {
			case "history":
				raw, err := os.ReadFile(s.history)
				if err != nil {
					return errors.New("authoritative history SQL unavailable")
				}
				if _, err := tx.Exec(ctx, string(raw)); err != nil {
					return err
				}
				return storetest.RegisterBulkHistoryKeys(ctx, tx)
			case "other":
				_, err := tx.Exec(ctx, `set local session_replication_role=replica;
					with changed as (update credential_requests set approver='other@example.com' returning id)
					insert into bulk_fixture_affected(record_id) select id from changed on conflict do nothing`)
				return err
			case "ties":
				if boundary < 3 {
					return errors.New("invalid tie boundary")
				}
				if _, err := tx.Exec(ctx, `create temporary table boundary_ties on commit drop as
					with ranked as (select id,created_at,row_number() over(order by created_at desc,id desc) n from credential_requests where approver=$1)
					select * from ranked where n between $2::int-2 and $2::int+2`, approver, boundary); err != nil {
					return err
				}
				var valid bool
				if err := tx.QueryRow(ctx, `select count(*)=5 and max(created_at)-min(created_at)<interval '20 seconds' from boundary_ties`).Scan(&valid); err != nil || !valid {
					return errors.New("tie fixture has missing or stale signed rows")
				}
				if _, err := tx.Exec(ctx, `set local session_replication_role=replica; update credential_requests set created_at=(select min(created_at) from boundary_ties) where id in(select id from boundary_ties)`); err != nil {
					return err
				}
				if err := tx.QueryRow(ctx, `select count(*)=5 and count(distinct cr.created_at)=1 from credential_requests cr join boundary_ties t on t.id=cr.id`).Scan(&valid); err != nil || !valid {
					return errors.New("tie fixture did not update all boundary records")
				}
				_, err := tx.Exec(ctx, `insert into bulk_fixture_affected(record_id) select id from boundary_ties on conflict do nothing`)
				return err
			default:
				return errors.New("unsupported offline fixture")
			}
		})
	})
	if !completed {
		return errors.New("offline reconciliation did not complete")
	}
	if err := s.start(); err != nil {
		return err
	}
	return s.awaitReady(ctx)
}

func (s *service) awaitReady(ctx context.Context) error {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		backend, _ := s.output.addresses()
		if backend != "" {
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+backend+"/healthz", nil)
			res, err := http.DefaultClient.Do(req)
			if err == nil {
				res.Body.Close()
				if res.StatusCode == http.StatusOK {
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return errors.New("owned broker did not resume ready")
		case <-ticker.C:
		}
	}
}

func decodeConstructorReady(reads []pgrelay.Execution) []bool {
	m := pgtype.NewMap()
	var out []bool
	for _, e := range reads {
		if len(e.Results) != 1 || len(e.Results[0].Rows) != 1 || len(e.Results[0].Fields) != 1 {
			continue
		}
		vals, err := values(m, e.Results[0])
		if err != nil || len(vals) != 1 || len(vals[0]) != 1 {
			continue
		}
		if b, ok := vals[0][0].(bool); ok {
			out = append(out, b)
		}
	}
	return out
}

func (s *service) handler(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	emit := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	failure := func(reason string) { emit(unknown(reason)) }
	switch r.URL.Path {
	case "/begin":
		if s.begin != "" {
			failure("a nonce window is already active")
			return
		}
		begin, err := s.sentinel(r.Context())
		if err != nil {
			failure(err.Error())
			return
		}
		s.begin = begin
		s.forwarder.beginWindow()
		emit(map[string]string{"status": "PASS"})
	case "/end":
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32<<20))
		if err != nil || !json.Valid(body) {
			failure("missing or malformed actual HTTP response")
			return
		}
		status, err := strconv.Atoi(r.URL.Query().Get("status"))
		if err != nil || status < 100 || status > 599 {
			failure("missing actual HTTP status")
			return
		}
		expected, err := strconv.Atoi(r.URL.Query().Get("pages"))
		if err != nil || expected < 0 || s.begin == "" {
			failure("missing call metadata or begin nonce")
			return
		}
		exchanges := s.forwarder.endWindow()
		begin := s.begin
		s.begin = ""
		end, err := s.sentinel(r.Context())
		if err != nil {
			failure(err.Error())
			return
		}
		window, err := s.relay.Snapshot().Window(begin, end)
		if err != nil {
			failure(err.Error())
			return
		}
		answer := unknown("shared replay measurement did not complete")
		s.t.Run("replay", func(t *testing.T) {
			answer = replay(t, r.Context(), s.raw, window, expected, r.URL.Query().Get("probe") == "true")
		})
		answer.recordResponse(status, body)
		answer.CallBegin = begin
		answer.CallEnd = end
		if r.URL.Query().Get("compare_v1") == "true" {
			j, comp := compareSameCallHTTP(exchanges, status, r.URL.Query().Get("retry_after"), body)
			answer.V1Comparison = comp
			answer.Judgments = append(answer.Judgments, j)
		}
		emit(answer)
	case "/fixture":
		boundary, _ := strconv.Atoi(r.URL.Query().Get("boundary"))
		if err := s.fixture(r.Context(), r.URL.Query().Get("kind"), r.URL.Query().Get("approver"), boundary); err != nil {
			failure("offline fixture failed: " + err.Error())
			return
		}
		emit(map[string]string{"status": "PASS"})
	case "/hidden":
		var err error
		switch r.URL.Query().Get("action") {
		case "enable":
			err = s.enableHidden(r.Context(), r.URL.Query().Get("approver"))
		case "clear":
			err = s.clearHidden(r.Context())
		case "read":
		default:
			err = errors.New("unsupported private fixture action")
		}
		if err != nil {
			failure(err.Error())
			return
		}
		emit(s.hiddenEvidence())
	case "/state":
		backend, metrics := s.output.addresses()
		if metrics == "" {
			failure("broker metrics port unavailable")
			return
		}
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, "http://"+metrics+"/metrics", nil)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			failure("broker metric unavailable")
			return
		}
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != http.StatusOK {
			failure("broker metric incomplete")
			return
		}
		count := int64(0)
		prefix := `broker_pending_generation_unready_total{generation="` + strconv.FormatInt(store.PendingMembershipGeneration, 10) + `"} `
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, prefix) {
				count, err = strconv.ParseInt(strings.TrimPrefix(line, prefix), 10, 64)
				if err != nil {
					failure("broker metric malformed")
					return
				}
			}
		}
		if s.cmd == nil {
			failure("owned broker not running")
			return
		}
		emit(map[string]any{
			"status":             "PASS",
			"pid":                s.cmd.Process.Pid,
			"address":            "http://" + backend,
			"own_generation":     store.PendingMembershipGeneration,
			"generation_unready": count,
		})
	case "/boot":
		snapshot := s.relay.Snapshot()
		var reads []pgrelay.Execution
		for _, e := range snapshot.Executions {
			if e.Start > s.bootFrom &&
				strings.Contains(strings.ToLower(e.SQL), "pending_membership_generations") &&
				strings.HasPrefix(strings.ToLower(strings.TrimSpace(e.SQL)), "select") {
				reads = append(reads, e)
			}
		}
		emit(map[string]any{
			"own_generation":           store.PendingMembershipGeneration,
			"started_unready":          s.bootUnready,
			"constructor_reads":        reads,
			"constructor_ready_values": decodeConstructorReady(reads),
		})
	default:
		w.WriteHeader(http.StatusNotFound)
		failure("unsupported adapter operation")
	}
}

func TestPendingCapService(t *testing.T) {
	if *numericControls {
		if !filepath.IsAbs(*budgetOutput) {
			t.Fatal("budget controls require an explicit absolute output path")
		}
		raw, err := json.Marshal(budgetControls())
		if err != nil || os.WriteFile(*budgetOutput, append(raw, '\n'), 0o600) != nil {
			t.Fatal("write measurement controls")
		}
		return
	}
	if !filepath.IsAbs(*brokerPath) || !filepath.IsAbs(*socketPath) || !filepath.IsAbs(*historyPath) {
		t.Fatal("explicit broker, socket and history paths are required")
	}
	raw := os.Getenv("BROKER_DATABASE_URL")
	u, err := pgx.ParseConfig(raw)
	if err != nil {
		t.Fatal("missing disposable broker database")
	}
	cfg, err := pgrelay.CaptureConfig(raw, u.Database)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(cfg.Database, "dev_stack_broker_") {
		t.Fatal("adapter requires this stack's disposable broker database")
	}
	relay, err := pgrelay.StartCapture(t, raw, cfg.Database)
	if err != nil {
		t.Fatal(err)
	}
	relayURL, err := relay.URL(raw)
	if err != nil {
		t.Fatal(err)
	}
	migrate := exec.Command(*brokerPath, "migrate")
	migrate.Env = os.Environ()
	migrate.Stdout = os.Stdout
	migrate.Stderr = os.Stderr
	if err := migrate.Run(); err != nil {
		t.Fatal("supplied broker explicit migrate failed")
	}

	httpListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal("listen transparent loopback HTTP observer")
	}
	defer httpListener.Close()
	frontAddr := httpListener.Addr().String()
	forwarder := newHTTPForwarder("")
	frontServer := &http.Server{Handler: forwarder, ReadHeaderTimeout: 30 * time.Second}
	defer frontServer.Close()
	go func() { _ = frontServer.Serve(httpListener) }()
	if !filepath.IsAbs(*observerURLFile) {
		t.Fatal("explicit private observer URL file is required")
	}
	if err := os.WriteFile(*observerURLFile, []byte("http://"+frontAddr+"\n"), 0o600); err != nil {
		t.Fatal("write private observer URL")
	}
	defer os.Remove(*observerURLFile)

	output := &brokerOutput{forwarder: forwarder}
	s := &service{
		t:           t,
		raw:         raw,
		relayURL:    relayURL,
		forwarder:   forwarder,
		relay:       relay,
		output:      output,
		history:     *historyPath,
		bootUnready: *startUnready,
		failed:      make(chan error, 1),
	}
	listener, err := net.Listen("unix", *socketPath)
	if err != nil {
		t.Fatal("listen private adapter socket")
	}
	if err := os.Chmod(*socketPath, 0o600); err != nil {
		t.Fatal("protect adapter socket")
	}
	server := &http.Server{Handler: http.HandlerFunc(s.handler), ReadHeaderTimeout: 10 * time.Second}
	defer server.Close()
	defer os.Remove(*socketPath)
	go func() { _ = server.Serve(listener) }()

	if err := s.start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s.cmd != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			_ = s.stop(ctx)
		}
	}()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(signals)
	select {
	case <-signals:
		s.mu.Lock()
		defer s.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if s.cmd != nil {
			if err := s.stop(ctx); err != nil {
				t.Error(err)
			}
		}
	case err := <-s.failed:
		t.Fatal(err)
	}
}
