package launchercmd

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/requestproof"
)

const (
	parentSession   = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	childSession    = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	fixtureAttempt  = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	fixtureBinding  = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	fixtureTeamRun  = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	fixtureArtifact = "ffffffff-ffff-4fff-8fff-ffffffffffff"
	fixtureNonce    = "fixture-daemon-nonce"
)

type fixtureKey struct{}

type requestSeen struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  string `json:"query"`
	Login  string `json:"login"`
	Agent  string `json:"user_agent"`
	Key    string `json:"key"`
	Body   string `json:"body"`
}

type fixture struct {
	mu                                     sync.Mutex
	dir                                    string
	session                                string
	launcherMode, dispatchMode, daemonMode string
	socketNames                            []string
	notices                                []string
	requests, daemonCalls                  []requestSeen
	accepted                               int
	lastProof                              string
}

func setupFixture(env *testscript.Env) error {
	saved := filepath.Join(env.WorkDir, "saved")
	if err := os.Mkdir(saved, 0o700); err != nil {
		return err
	}
	f := &fixture{dir: saved, session: parentSession}
	env.Values[fixtureKey{}] = f
	d := httptest.NewServer(http.HandlerFunc(f.serveDispatch))
	env.Defer(d.Close)
	l := httptest.NewServer(http.HandlerFunc(f.serveDaemon))
	env.Defer(l.Close)
	path := filepath.Join(env.Getenv("TMPDIR"), "s")
	if len(path) > 100 {
		short, err := os.MkdirTemp("/tmp", "dl-")
		if err != nil {
			return err
		}
		env.Defer(func() { _ = os.Remove(short) })
		path = filepath.Join(short, "s")
	}
	socket, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := socket.Accept()
			if err != nil {
				return
			}
			f.serveLauncher(conn)
		}
	}()
	env.Defer(func() { _ = socket.Close(); <-done })
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	keyFile := filepath.Join(env.WorkDir, "test-key.pem")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		return err
	}
	env.Setenv("LAUNCHER_TEST_PROGRAM", "1")
	env.Setenv("ENVOY_LAUNCHER_SOCKET", path)
	env.Setenv("TEST_SOCKET", path)
	env.Setenv("TEST_DISPATCH_URL", d.URL)
	env.Setenv("LEGION_DAEMON_URL", l.URL)
	env.Setenv("LEGION_PROCESS_KEY_FILE", keyFile)
	env.Setenv("TEST_OPERATION_LOG", filepath.Join(env.WorkDir, "operations.log"))
	return nil
}

func (f *fixture) serveLauncher(conn net.Conn) {
	defer conn.Close()
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return
	}
	req, err := launcherwire.DecodeRequest(line)
	f.mu.Lock()
	defer f.mu.Unlock()
	enc := json.NewEncoder(conn)
	switch req := req.(type) {
	case launcherwire.AgentRequest:
		f.socketNames = append(f.socketNames, "agent")
		_ = enc.Encode(launcherwire.AgentIdentity{ID: req.ID, Role: "worker", Issue: "DSP-1", Session: f.session, Saved: f.dir})
	case launcherwire.DeclareWaitRequest:
		f.socketNames = append(f.socketNames, "declare-wait")
		f.notices = append(f.notices, req.Key)
		if _, err := os.Stat(filepath.Join(f.dir, req.Key+".json")); err != nil {
			_, _ = fmt.Fprintf(conn, "{\"id\":%q,\"state\":\"refused\",\"code\":\"not-readable\"}\n", req.ID)
			return
		}
		switch f.launcherMode {
		case "drop":
			return
		case "malformed":
			_, _ = io.WriteString(conn, "{broken\n")
		case "refuse":
			_, _ = fmt.Fprintf(conn, "{\"id\":%q,\"state\":\"refused\",\"code\":\"not-readable\"}\n", req.ID)
		default:
			_ = enc.Encode(launcherwire.WaitSaved{ID: req.ID})
		}
	default:
		f.socketNames = append(f.socketNames, fmt.Sprintf("unexpected: %s (%v)", line, err))
	}
}

func seen(r *http.Request) requestSeen {
	body, _ := io.ReadAll(r.Body)
	return requestSeen{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), r.UserAgent(), r.Header.Get("Idempotency-Key"), string(body)}
}

func (f *fixture) serveDispatch(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := seen(r)
	f.requests = append(f.requests, call)
	w.Header().Set("Content-Type", "application/json")
	if f.dispatchMode == "drop" || f.dispatchMode == "drop-once" {
		if f.dispatchMode == "drop-once" {
			f.dispatchMode = "ok"
		}
		drop(w)
		return
	}
	if call.Login != "Worker "+f.session && !((call.Path == "/api/v2/issues/DSP-1" || call.Path == "/api/v1/issues/DSP-1/artifacts") && call.Login == "Worker caller") {
		http.Error(w, `{"code":"LOGIN","error":"wrong fixture login"}`, http.StatusForbidden)
		return
	}
	switch {
	case call.Method == "GET" && call.Path == "/api/internal/agents/"+f.session+"/task":
		switch f.dispatchMode {
		case "empty":
			http.Error(w, `{"code":"NO_TASK_READY"}`, http.StatusNotFound)
		case "taken":
			http.Error(w, `{"code":"TASK_LAUNCH_TAKEN","error":"launch was taken","attempt":"`+fixtureAttempt+`","launch":1}`, http.StatusConflict)
		default:
			_, _ = fmt.Fprintf(w, `{"issue":"DSP-1","task_key":"build","attempt":%q,"launch":2,"binding_id":%q,"team_run":%q,"text":"Build the package.","read_at":"1970-01-01T00:00:00Z"}`, fixtureAttempt, fixtureBinding, fixtureTeamRun)
		}
	case call.Method == "GET" && call.Path == "/api/v2/issues/DSP-1":
		_, _ = fmt.Fprintf(w, `{"key":"DSP-1","artifacts":[{"id":%q,"slug":"plan-md","name":"plan.md"}]}`, fixtureArtifact)
	case call.Method == "GET" && call.Path == "/api/v1/issues/DSP-1/artifacts" && call.Query == "include_deleted=true":
		_, _ = fmt.Fprintf(w, `[{"id":%q,"slug":"older-md","name":"older.md"}]`, fixtureArtifact)
	case call.Method == "PUT" && strings.HasPrefix(call.Path, "/api/v2/issues/DSP-1/"):
		if f.dispatchMode == "temporary" {
			http.Error(w, `{}`, http.StatusServiceUnavailable)
			return
		}
		if f.dispatchMode != "missing-key" && f.dispatchMode != "interrupted-without-key" {
			w.Header().Set("Idempotency-Key", call.Key)
		}
		if f.dispatchMode == "wrong-key" {
			w.Header().Set("Idempotency-Key", "other")
		}
		switch f.dispatchMode {
		case "interrupted", "interrupted-without-key":
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, `{"status":`)
		case "refuse":
			http.Error(w, `{"code":"RUN_REPORT_CONFLICT","error":"The assignment has closed."}`, http.StatusConflict)
		case "historical":
			_, _ = io.WriteString(w, `{"status":"historical"}`)
		default:
			_, _ = io.WriteString(w, `{"status":"accepted","id":"fixture-receipt"}`)
		}
	default:
		http.NotFound(w, r)
	}
}

func drop(w http.ResponseWriter) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

func (f *fixture) serveDaemon(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.daemonCalls = append(f.daemonCalls, seen(r))
	proof, err := requestproof.Read(r.Header.Get("DPoP"), r.Method, "http://"+r.Host+r.URL.EscapedPath())
	if err != nil || !proof.IssuedAt.Equal(testClock{}.Now()) || r.Header.Get("Authorization") != "" {
		http.Error(w, `{"code":"AGENT_PROOF_REFUSED","error":"invalid worker process proof"}`, http.StatusForbidden)
		return
	}
	if f.daemonMode == "nonce" || f.daemonMode == "nonce-twice" {
		if proof.Nonce == "" || f.daemonMode == "nonce-twice" {
			f.lastProof = r.Header.Get("DPoP")
			w.Header().Set("DPoP-Nonce", fixtureNonce)
			http.Error(w, `{"code":"USE_DPOP_NONCE","error":"supply the nonce"}`, http.StatusUnauthorized)
			return
		}
		if proof.Nonce != fixtureNonce || f.lastProof == r.Header.Get("DPoP") {
			http.Error(w, `{"code":"AGENT_PROOF_REFUSED","error":"missing fresh nonce proof"}`, http.StatusForbidden)
			return
		}
	}
	if f.daemonMode == "refuse" {
		http.Error(w, `{"code":"ISSUE_NOT_OWNED","error":"The architect does not own this issue."}`, http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	var answer string
	switch r.URL.Path {
	case "/legion/v1/plans/register":
		answer = `{"plan":{"version":3,"tasks":[]}}`
	case "/legion/v1/tasks/take":
		answer = `{"issue":"DSP-2","task":"build","attempt":"attempt-7"}`
	case "/legion/v1/roots/close":
		answer = `{}`
	default:
		http.NotFound(w, r)
		return
	}
	f.accepted++
	if f.daemonMode == "drop" {
		drop(w)
		return
	}
	_, _ = io.WriteString(w, answer)
}

func fixtureMode(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 2 {
		ts.Fatalf("use fixture-mode SERVICE MODE")
	}
	f := ts.Value(fixtureKey{}).(*fixture)
	f.mu.Lock()
	defer f.mu.Unlock()
	switch args[0] {
	case "dispatch":
		f.dispatchMode = args[1]
	case "daemon":
		f.daemonMode = args[1]
	case "launcher":
		f.launcherMode = args[1]
	case "session":
		f.session = args[1]
	default:
		ts.Fatalf("unknown fixture %s", args[0])
	}
}

func fixtureCounts(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 5 {
		ts.Fatalf("use fixture-counts AGENT NOTICE DISPATCH DAEMON ACCEPTED")
	}
	f := ts.Value(fixtureKey{}).(*fixture)
	f.mu.Lock()
	defer f.mu.Unlock()
	want := make([]int, len(args))
	for i, arg := range args {
		n, err := strconv.Atoi(arg)
		ts.Check(err)
		want[i] = n
	}
	got := [5]int{0, 0, len(f.requests), len(f.daemonCalls), f.accepted}
	for _, name := range f.socketNames {
		switch name {
		case "agent":
			got[0]++
		case "declare-wait":
			got[1]++
		default:
			ts.Fatalf("unexpected launcher request %s", name)
		}
	}
	if got != [5]int(want) {
		ts.Fatalf("counts = %v, want %v", got, want)
	}
}

func fixtureRequests(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 2 {
		ts.Fatalf("use fixture-requests SERVICE FILE")
	}
	f := ts.Value(fixtureKey{}).(*fixture)
	f.mu.Lock()
	defer f.mu.Unlock()
	calls := f.requests
	if args[0] == "daemon" {
		calls = f.daemonCalls
	}
	data, err := json.MarshalIndent(calls, "", "  ")
	ts.Check(err)
	ts.Check(os.WriteFile(ts.MkAbs(args[1]), data, 0o600))
}

func fixtureSaved(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("use fixture-saved COUNT")
	}
	f := ts.Value(fixtureKey{}).(*fixture)
	f.mu.Lock()
	defer f.mu.Unlock()
	want, err := strconv.Atoi(args[0])
	ts.Check(err)
	paths, err := filepath.Glob(filepath.Join(f.dir, "*.json"))
	ts.Check(err)
	count := 0
	for _, name := range paths {
		base := filepath.Base(name)
		if base == "task.json" || strings.HasSuffix(base, ".answer.json") {
			continue
		}
		count++
		data, err := os.ReadFile(name)
		ts.Check(err)
		key := strings.TrimSuffix(base, ".json")
		if _, err := uuid.Parse(key); err != nil {
			ts.Fatalf("saved key %q is not a UUID", key)
		}
		if strings.Contains(string(data), "Worker "+f.session) {
			ts.Fatalf("saved request contains the login")
		}
		request, err := launcherwire.DecodeSavedRequest(data)
		ts.Check(err)
		for _, call := range f.requests {
			if call.Key != key {
				continue
			}
			switch saved := request.(type) {
			case launcherwire.SavedReport:
				if saved.Body != call.Body || saved.Path != call.Path || saved.Key != key {
					ts.Fatalf("report differs from the sent request")
				}
			case launcherwire.SavedWait:
				if saved.Body != call.Body || saved.Path != call.Path || saved.Key != key || !strings.HasSuffix(call.Path, "/"+key) {
					ts.Fatalf("wait differs from the sent request")
				}
			}
		}
	}
	if count != want {
		ts.Fatalf("saved %d requests, want %d", count, want)
	}
}

func fixtureSized(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 3 {
		ts.Fatalf("use fixture-sized report|list|text SIZE FILE")
	}
	n, err := strconv.Atoi(args[1])
	ts.Check(err)
	var body string
	switch args[0] {
	case "report":
		envelope := fmt.Sprintf(`{"v":1,"kind":"report","key":"00000000-0000-0000-0000-000000000000","method":"PUT","path":"/api/v2/issues/DSP-1/runs/%s/reports","body":"{\"summary\":\"\",\"launch\":2,\"binding_id\":\"%s\"}","issue":"DSP-1","attempt":"%s","launch":2,"binding_id":"%s","session":"%s","saved_at":"1970-01-01T00:00:00Z","number":1}`, fixtureAttempt, fixtureBinding, fixtureAttempt, fixtureBinding, parentSession)
		body = fmt.Sprintf(`{"summary":%q,"launch":2,"binding_id":%q}`, strings.Repeat("x", n-len(envelope)), fixtureBinding)
	case "list":
		body = "[]" + strings.Repeat(" ", n-2)
	case "text":
		body = strings.Repeat("x", n)
	default:
		ts.Fatalf("unknown sized fixture %s", args[0])
	}
	ts.Check(os.WriteFile(ts.MkAbs(args[2]), []byte(body), 0o600))
}
