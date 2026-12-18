package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygows "github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest/schemapage"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/logtest"
)

// openDocsTestServer is a Dispatch as the drive meets it: the issue create and the artifact read
// of its API over an in-memory store, and each document's room on ygo's websocket server with
// Hocuspocus framing, as TestEditorUpdateAppliesOnARoomAndRelays builds one. Each 101 answer
// names the server's process as Dispatch's does (docs.ProcessHeader, put after the status line),
// and each socket's frames from its client are read for a close frame.
type openDocsTestServer struct {
	url     string
	token   string
	process string
	// stored is the size the store records for a created issue's spec.
	stored func(spec string) int64

	// requests counts every request the server took, API and socket alike.
	requests atomic.Int64

	mu      sync.Mutex
	issues  []*openDocsTestIssue
	byID    map[string]*openDocsTestIssue
	conns   map[string]*openDocsTestConn // by the client's address
	sockets []*openDocsTestConn          // the socket requests, in arrival order
}

type openDocsTestConfig struct {
	process         string
	maxPeersPerRoom int
	stored          func(spec string) int64
}

// openDocsTestIssue is one document of the store: an issue's spec, or a document given by id.
type openDocsTestIssue struct {
	project, title string
	force          bool
	actor          map[string]any
	// spec is nil when the create named no spec.
	spec *string
	id   string
	size int64
}

func openDocsTestServe(t *testing.T, cfg openDocsTestConfig) *openDocsTestServer {
	t.Helper()
	s := &openDocsTestServer{
		token: "test-token", process: cfg.process, stored: cfg.stored,
		byID: map[string]*openDocsTestIssue{}, conns: map[string]*openDocsTestConn{},
	}
	if s.stored == nil {
		s.stored = func(spec string) int64 { return int64(len(spec)) }
	}
	schema := strconv.Itoa(pmdoc.SchemaVersion())
	rooms := ygows.NewServer()
	rooms.HocuspocusFraming = true
	rooms.MaxPeersPerRoom = cfg.maxPeersPerRoom
	rooms.OnTokenAuth = func(_, token string) (ygows.ConnectionConfig, error) {
		return ygows.ConnectionConfig{ReadOnly: token != schema}, nil
	}
	rooms.OnLoadDocument = func(_ context.Context, room string, doc *crdt.Doc) error {
		s.mu.Lock()
		is := s.byID[room]
		s.mu.Unlock()
		if is == nil || is.spec == nil || *is.spec == "" {
			return nil
		}
		update, err := openDocsTestDocument(*is.spec)
		if err != nil {
			return err
		}
		return crdt.ApplyUpdateV1(doc, update, nil)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/issues", s.createIssue)
	mux.HandleFunc("GET /api/v1/artifacts/{id}", s.readArtifact)
	mux.HandleFunc("/ws/doc/{room}", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancelCause(r.Context())
		defer cancel(nil)
		s.mu.Lock()
		if c := s.conns[r.RemoteAddr]; c != nil {
			c.room, c.caller, c.at, c.cancel = r.PathValue("room"), r.Header.Get("X-Dispatch-User"), time.Now(), cancel
			s.sockets = append(s.sockets, c)
		}
		s.mu.Unlock()
		rooms.ServeHTTP(w, r.WithContext(ctx))
	})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		mux.ServeHTTP(w, r)
	}))
	server.Listener = &openDocsTestListener{Listener: server.Listener, s: s}
	server.Start()
	t.Cleanup(server.Close)
	t.Cleanup(func() { _ = rooms.Shutdown(context.Background()) })
	s.url = server.URL
	return s
}

// openDocsTestDocument is markdown's document as Dispatch writes one it creates from markdown
// (seededDocument), as a Yjs update.
func openDocsTestDocument(markdown string) ([]byte, error) {
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		return nil, fmt.Errorf("parse a stored spec: %w", err)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment(proofFragment)
	doc.GetMap("marks")
	if err := doc.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
		return nil, fmt.Errorf("write a stored spec: %w", err)
	}
	return crdt.EncodeStateAsUpdateV1(doc, nil), nil
}

func (s *openDocsTestServer) authorized(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Authorization") != "Bearer "+s.token {
		http.Error(w, `{"error":"unauthorized","code":"UNAUTHORIZED"}`, http.StatusUnauthorized)
		return false
	}
	return true
}

func (s *openDocsTestServer) createIssue(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(w, r) {
		return
	}
	var body map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	is := &openDocsTestIssue{}
	_ = json.Unmarshal(body["project"], &is.project)
	_ = json.Unmarshal(body["title"], &is.title)
	_ = json.Unmarshal(body["force"], &is.force)
	_ = json.Unmarshal(body["actor"], &is.actor)
	spec := ""
	if raw, ok := body["spec"]; ok {
		_ = json.Unmarshal(raw, &spec)
		is.spec = &spec
	}
	s.mu.Lock()
	n := len(s.issues) + 1
	is.id = fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
	is.size = s.stored(spec)
	s.issues = append(s.issues, is)
	s.byID[is.id] = is
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{"key": fmt.Sprintf("%s-%d", is.project, n), "primary_artifact_id": is.id})
}

// readArtifact answers an artifact read with two versions: the newest holds the stored size.
func (s *openDocsTestServer) readArtifact(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(w, r) {
		return
	}
	s.mu.Lock()
	is := s.byID[r.PathValue("id")]
	s.mu.Unlock()
	if is == nil {
		http.Error(w, `{"error":"not found","code":"NOT_FOUND"}`, http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": is.id, "versions": []map[string]any{
		{"number": 1, "created_at": "2026-12-02T10:00:00Z", "size": is.size + 1000},
		{"number": 2, "created_at": "2026-12-02T10:00:01.5Z", "size": is.size},
	}})
}

// addDocument stores a document the drive is given by id: its markdown and its stored size.
func (s *openDocsTestServer) addDocument(id, markdown string, size int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byID[id] = &openDocsTestIssue{id: id, spec: &markdown, size: size}
}

func (s *openDocsTestServer) wsURL(room string) string {
	return "ws" + strings.TrimPrefix(s.url, "http") + "/ws/doc/" + room + "?" + schemapage.Query()
}

func (s *openDocsTestServer) created() []*openDocsTestIssue {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.issues)
}

// openDocsTestSocket is one socket the server upgraded, as the server saw it.
type openDocsTestSocket struct {
	room, caller string
	at           time.Time
	// closeCode is the code of the first close frame its client sent; 0 when it sent none.
	closeCode int
}

// upgraded is every socket the server upgraded, in arrival order.
func (s *openDocsTestServer) upgraded() []openDocsTestSocket {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []openDocsTestSocket
	for _, c := range s.sockets {
		if c.upgraded.Load() {
			out = append(out, openDocsTestSocket{room: c.room, caller: c.caller, at: c.at, closeCode: int(c.closeCode.Load())})
		}
	}
	return out
}

// closeSocket ends caller's first upgraded socket from the server's side, as a room that drops a
// connection does (no close frame), and returns when it did; false when caller has none.
func (s *openDocsTestServer) closeSocket(caller string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.sockets {
		if c.caller == caller && c.upgraded.Load() {
			at := time.Now()
			c.cancel(fmt.Errorf("the test closes %s", caller))
			return at, true
		}
	}
	return time.Time{}, false
}

// openDocsTestWaitFor polls done every 5 ms for at most 10 s or until ctx ends, from a goroutine
// other than the test's; false when done never held.
func openDocsTestWaitFor(ctx context.Context, done func() bool) bool {
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		if done() {
			return true
		}
		if !sleepUntil(ctx, time.Now().Add(5*time.Millisecond)) {
			return false
		}
	}
	return false
}

type openDocsTestListener struct {
	net.Listener
	s *openDocsTestServer
}

func (l *openDocsTestListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	c := &openDocsTestConn{Conn: conn, process: l.s.process}
	l.s.mu.Lock()
	l.s.conns[conn.RemoteAddr().String()] = c
	l.s.mu.Unlock()
	return c, nil
}

// openDocsTestConn is one accepted connection. Its first write of a 101 answer gains the process
// header after the status line, as Dispatch's processHeaderConn puts it; the bytes its client
// sends after a websocket upgrade request are read as frames, for the first close frame's code.
type openDocsTestConn struct {
	net.Conn
	process   string
	upgraded  atomic.Bool
	closeCode atomic.Int32

	// The read side's state, under readMu.
	readMu sync.Mutex
	head   bool
	ws     bool
	buf    []byte

	// What the socket handler records, under the server's mu.
	room, caller string
	at           time.Time
	cancel       context.CancelCauseFunc
}

func (c *openDocsTestConn) Write(p []byte) (int, error) {
	if !bytes.HasPrefix(p, []byte("HTTP/1.1 101 ")) {
		return c.Conn.Write(p)
	}
	c.upgraded.Store(true)
	if c.process == "" {
		return c.Conn.Write(p)
	}
	status := bytes.Index(p, []byte("\r\n")) + len("\r\n")
	line := []byte("X-Dispatch-Process: " + c.process + "\r\n")
	written, err := c.Conn.Write(slices.Concat(p[:status], line, p[status:]))
	switch {
	case written <= status:
	case written < status+len(line):
		written = status
	default:
		written -= len(line)
	}
	return written, err
}

func (c *openDocsTestConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.scan(p[:n])
	}
	return n, err
}

func (c *openDocsTestConn) scan(b []byte) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	if c.head && !c.ws {
		return
	}
	c.buf = append(c.buf, b...)
	if !c.head {
		end := bytes.Index(c.buf, []byte("\r\n\r\n"))
		if end < 0 {
			return
		}
		c.head = true
		c.ws = bytes.Contains(bytes.ToLower(c.buf[:end]), []byte("upgrade: websocket"))
		c.buf = c.buf[end+len("\r\n\r\n"):]
		if !c.ws {
			c.buf = nil
			return
		}
	}
	for {
		size, code, ok := openDocsTestFrame(c.buf)
		if !ok {
			return
		}
		if code != 0 {
			c.closeCode.CompareAndSwap(0, int32(code))
		}
		c.buf = c.buf[size:]
	}
}

// openDocsTestFrame reads the websocket frame at the start of b (RFC 6455 5.2): its size, and the
// close code when it is a close frame (1005 for one with no code), else 0; ok is false while b
// holds only part of it.
func openDocsTestFrame(b []byte) (size, closeCode int, ok bool) {
	if len(b) < 2 {
		return 0, 0, false
	}
	opcode := b[0] & 0x0f
	length := int(b[1] & 0x7f)
	head := 2
	switch length {
	case 126:
		if len(b) < 4 {
			return 0, 0, false
		}
		length, head = int(binary.BigEndian.Uint16(b[2:4])), 4
	case 127:
		if len(b) < 10 {
			return 0, 0, false
		}
		length, head = int(binary.BigEndian.Uint64(b[2:10])), 10
	}
	var mask []byte
	if b[1]&0x80 != 0 {
		if len(b) < head+4 {
			return 0, 0, false
		}
		mask, head = b[head:head+4], head+4
	}
	if len(b) < head+length {
		return 0, 0, false
	}
	if opcode != 0x8 {
		return head + length, 0, true
	}
	if length < 2 {
		return head + length, 1005, true
	}
	code := [2]byte{b[head], b[head+1]}
	if mask != nil {
		code[0] ^= mask[0]
		code[1] ^= mask[1]
	}
	return head + length, int(binary.BigEndian.Uint16(code[:])), true
}

// openDocsTestMix writes a reading file of rows and returns its path.
func openDocsTestMix(t *testing.T, rows ...openDocsMixRow) string {
	t.Helper()
	mix := openDocsMix{Peak: openDocsMixPeak{Documents: len(rows), At: "2026-11-30T23:13:45Z"}, Rows: rows}
	for _, r := range rows {
		mix.Peak.Sockets += r.Sockets
	}
	path := filepath.Join(t.TempDir(), "mix.json")
	if err := openDocsWriteJSON(path, mix); err != nil {
		t.Fatalf("write the mix: %v", err)
	}
	return path
}

// openDocsTestRun is one run of the drive: what it returned, printed and wrote.
type openDocsTestRun struct {
	err            error
	stdout, stderr string
	// report is the written open-docs.json, nil when the drive wrote none; raw its bytes.
	report *openDocsReport
	raw    []byte
}

// openDocsTestDrive runs loadgen open-docs against s with the server's token, project OD and an
// -out of its own, then args. stdout, when not nil, is the drive's stdout.
func openDocsTestDrive(ctx context.Context, t *testing.T, s *openDocsTestServer, stdout *logtest.Buffer, args ...string) openDocsTestRun {
	t.Helper()
	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "token")
	if err := os.WriteFile(tokenFile, []byte(s.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if stdout == nil {
		stdout = &logtest.Buffer{}
	}
	var stderr logtest.Buffer
	all := append([]string{"-url", s.url, "-token-file", tokenFile, "-project", "OD", "-out", out}, args...)
	err := openDocsDriveRunWith(ctx, all, openDocsDriveDeps{stdout: stdout, stderr: &stderr})
	run := openDocsTestRun{err: err, stdout: stdout.String(), stderr: stderr.String()}
	raw, readErr := os.ReadFile(filepath.Join(out, "open-docs.json"))
	if readErr != nil {
		return run
	}
	run.raw = raw
	run.report = &openDocsReport{}
	if err := json.Unmarshal(raw, run.report); err != nil {
		t.Fatalf("decode open-docs.json: %v\n%s", err, raw)
	}
	return run
}

// mustRun fails the test unless the run succeeded and wrote its report.
func (run openDocsTestRun) mustRun(t *testing.T) *openDocsReport {
	t.Helper()
	if run.err != nil {
		t.Fatalf("the drive failed: %v\nstderr:\n%s", run.err, run.stderr)
	}
	if run.report == nil {
		t.Fatalf("the drive wrote no report\nstderr:\n%s", run.stderr)
	}
	return run.report
}

func openDocsTestTime(t *testing.T, what string, s *string) time.Time {
	t.Helper()
	if s == nil {
		t.Fatalf("%s is null", what)
	}
	if !strings.Contains(*s, ".") || !strings.HasSuffix(*s, "Z") {
		t.Errorf("%s %q is not RFC 3339 UTC with fractional seconds", what, *s)
	}
	return openDocsTestMustTime(t, *s)
}

func TestOpenDocsDriveOpensTheMultipleOfEachRow(t *testing.T) {
	t.Run("the committed reading's 35 rows parse", func(t *testing.T) {
		mix, err := openDocsReadMix("open-docs-2026-11-30.json")
		if err != nil {
			t.Fatalf("read the committed reading: %v", err)
		}
		if len(mix.Rows) != 35 {
			t.Fatalf("the committed reading has %d rows, want 35", len(mix.Rows))
		}
	})
	t.Run("with no -mix it holds the committed reading the binary carries, from any directory", func(t *testing.T) {
		committed, err := os.ReadFile("open-docs-2026-11-30.json")
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(committed)
		t.Chdir(t.TempDir())
		s := openDocsTestServe(t, openDocsTestConfig{process: "dispatch-pod-a"})
		rep := openDocsTestDrive(context.Background(), t, s, nil,
			"-multiple", "1", "-warmup", "0s", "-duration", "200ms", "-updates-per-minute", "0").mustRun(t)
		if rep.MixFile != "open-docs-2026-11-30.json (embedded)" || rep.MixSHA256 != hex.EncodeToString(sum[:]) {
			t.Errorf("mix_file %q, mix_sha256 %s; want the embedded open-docs-2026-11-30.json, sha256 %x", rep.MixFile, rep.MixSHA256, sum)
		}
		// The sockets each document is given, not the connections made, which a 200 ms hold need not
		// finish.
		sockets := 0
		for _, doc := range rep.Documents {
			sockets += doc.Sockets
		}
		if len(rep.Documents) != 35 || sockets != 49 {
			t.Errorf("the drive was given %d documents with %d sockets, want the reading's 35 and 49", len(rep.Documents), sockets)
		}
	})
	t.Run("multiple 2 of a 3-row mix", func(t *testing.T) {
		s := openDocsTestServe(t, openDocsTestConfig{process: "dispatch-pod-a"})
		rows := []openDocsMixRow{{Bytes: 3000, Sockets: 1}, {Bytes: 1000, Sockets: 2}, {Bytes: 0, Sockets: 3}}
		rep := openDocsTestDrive(context.Background(), t, s, nil,
			"-mix", openDocsTestMix(t, rows...), "-multiple", "2", "-warmup", "0s", "-duration", "400ms").mustRun(t)
		if got := len(s.created()); got != 6 {
			t.Fatalf("the drive created %d issues, want 6", got)
		}
		if len(rep.Documents) != 6 {
			t.Fatalf("the report has %d documents, want 6: %+v", len(rep.Documents), rep.Documents)
		}
		callers := map[string][]string{}
		for _, sock := range s.upgraded() {
			callers[sock.room] = append(callers[sock.room], sock.caller)
		}
		if len(callers) != 6 {
			t.Fatalf("the server held sockets to %d documents, want 6: %v", len(callers), callers)
		}
		total := 0
		for d, doc := range rep.Documents {
			row := rows[d%len(rows)]
			if doc.Row != d%len(rows) || doc.TargetBytes != row.Bytes || doc.Sockets != row.Sockets {
				t.Errorf("document %d is row %d of %d bytes with %d sockets, want row %d of %d bytes with %d",
					d, doc.Row, doc.TargetBytes, doc.Sockets, d%len(rows), row.Bytes, row.Sockets)
			}
			var want []string
			for k := range row.Sockets {
				want = append(want, fmt.Sprintf("opendocs-%d-%d", d, k))
			}
			got := slices.Sorted(slices.Values(callers[doc.ID]))
			if !slices.Equal(got, want) {
				t.Errorf("document %d (%s) had sockets of %v, want exactly %v", d, doc.ID, got, want)
			}
			total += len(got)
		}
		if total != 12 || rep.Connects != 12 {
			t.Errorf("the server took %d sockets and the report counts %d connects, want 12 each", total, rep.Connects)
		}
	})
	t.Run("a multiple outside 1 to 100 is refused before any request", func(t *testing.T) {
		mix := openDocsTestMix(t, openDocsMixRow{Bytes: 100, Sockets: 1})
		for _, multiple := range []string{"0", "101", "-3"} {
			s := openDocsTestServe(t, openDocsTestConfig{})
			run := openDocsTestDrive(context.Background(), t, s, nil, "-mix", mix, "-multiple", multiple, "-duration", "1s")
			if run.err == nil || !strings.Contains(run.err.Error(), "-multiple") || !strings.Contains(run.err.Error(), "1 to 100") {
				t.Errorf("-multiple %s: the drive answered %v, want a refusal naming -multiple and 1 to 100", multiple, run.err)
			}
			if n := s.requests.Load(); n != 0 {
				t.Errorf("-multiple %s: the server took %d requests, want none", multiple, n)
			}
			if run.report != nil {
				t.Errorf("-multiple %s: the drive wrote a report", multiple)
			}
		}
	})
}

func TestOpenDocsDriveSeedsEachRowWithinItsTolerance(t *testing.T) {
	for _, tc := range []struct {
		name string
		rows []openDocsMixRow
		// delta is what the store adds to each non-empty spec's size.
		delta int64
		// refuse is what the refusal names; nil when the drive holds.
		refuse []string
		// pass is a row the refusal must not name.
		pass string
	}{
		{name: "a size 2% over its row passes", rows: []openDocsMixRow{{Bytes: 10000, Sockets: 1}}, delta: 200},
		{name: "a size 2% under its row passes", rows: []openDocsMixRow{{Bytes: 10000, Sockets: 1}}, delta: -200},
		{name: "a small row passes 64 bytes over", rows: []openDocsMixRow{{Bytes: 1000, Sockets: 1}}, delta: 64},
		{
			name: "a size past 64 bytes of a small row refuses naming the row", delta: 65,
			rows:   []openDocsMixRow{{Bytes: 1000, Sockets: 1}, {Bytes: 10000, Sockets: 1}},
			refuse: []string{"row 0", "1000 bytes", "stores 1065 bytes"}, pass: "row 1",
		},
		{
			name: "a size past 2% of a large row refuses naming the row", delta: -201,
			rows:   []openDocsMixRow{{Bytes: 10000, Sockets: 1}},
			refuse: []string{"row 0", "10000 bytes", "stores 9799 bytes"},
		},
		{name: "the 0-byte row is an issue with no spec", rows: []openDocsMixRow{{Bytes: 0, Sockets: 2}, {Bytes: 500, Sockets: 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openDocsTestServe(t, openDocsTestConfig{stored: func(spec string) int64 {
				if spec == "" {
					return 0
				}
				return int64(len(spec)) + tc.delta
			}})
			run := openDocsTestDrive(context.Background(), t, s, nil,
				"-mix", openDocsTestMix(t, tc.rows...), "-multiple", "1", "-warmup", "0s", "-duration", "200ms")
			if run.report == nil || len(run.report.Documents) != len(tc.rows) {
				t.Fatalf("the report is %s, want one with the %d seeded documents\nerror: %v", run.raw, len(tc.rows), run.err)
			}
			issues := map[string]*openDocsTestIssue{}
			for _, is := range s.created() {
				issues[is.id] = is
				if is.project != "OD" || !is.force || is.actor["kind"] != "session" || is.title == "" {
					t.Errorf("issue %s: project %q, force %v, actor %v, title %q; want OD, true, a session, a title", is.id, is.project, is.force, is.actor, is.title)
				}
			}
			if len(issues) != len(tc.rows) {
				t.Fatalf("the drive created %d issues, want %d", len(issues), len(tc.rows))
			}
			for d, doc := range run.report.Documents {
				is, target := issues[doc.ID], tc.rows[doc.Row].Bytes
				if is == nil || doc.Row != d || doc.TargetBytes != target {
					t.Fatalf("document %d is %+v, want a created issue of row %d's %d bytes", d, doc, d, target)
				}
				want := target
				if target == 0 {
					if is.spec != nil {
						t.Errorf("row %d of 0 bytes was created with a spec %q, want none", d, *is.spec)
					}
				} else {
					want += tc.delta
					if is.spec == nil {
						t.Fatalf("row %d was created with no spec", d)
					}
					spec := *is.spec
					if int64(len(spec)) != target || !strings.HasPrefix(spec, "# ") || strings.Contains(spec, "|") {
						t.Errorf("row %d's spec is %d bytes, want exactly %d, a # heading and no table:\n%.300s", d, len(spec), target, spec)
					}
					if paragraphs := strings.Count(strings.TrimSpace(spec), "\n\n"); paragraphs < 2 {
						t.Errorf("row %d's spec has %d paragraphs after its heading, want 2 or more", d, paragraphs)
					}
				}
				if doc.StoredBytes == nil || *doc.StoredBytes != want {
					t.Errorf("document %d stored_bytes is %v, want %d", d, doc.StoredBytes, want)
				}
			}
			if tc.refuse == nil {
				run.mustRun(t)
				return
			}
			if run.err == nil {
				t.Fatal("the drive held documents outside their tolerance, want a refusal")
			}
			for _, want := range tc.refuse {
				if !strings.Contains(run.err.Error(), want) {
					t.Errorf("the refusal %q does not name %q", run.err, want)
				}
			}
			if tc.pass != "" && strings.Contains(run.err.Error(), tc.pass) {
				t.Errorf("the refusal %q names %s, which is within its tolerance", run.err, tc.pass)
			}
			if n := len(s.upgraded()); n != 0 {
				t.Errorf("the drive opened %d sockets before its refusal, want none", n)
			}
			if run.report.Started != nil || len(run.report.Sockets) != 0 {
				t.Errorf("the refusal's report is %s, want the seeded documents and no start or socket", run.raw)
			}
		})
	}
}

func TestOpenDocsDriveHoldsForItsWarmupAndDuration(t *testing.T) {
	t.Run("it holds to the end and closes each socket with a close frame", func(t *testing.T) {
		s := openDocsTestServe(t, openDocsTestConfig{process: "dispatch-pod-a"})
		mix := openDocsTestMix(t, openDocsMixRow{Bytes: 1500, Sockets: 2})
		run := openDocsTestDrive(context.Background(), t, s, nil, "-mix", mix, "-multiple", "2", "-warmup", "300ms", "-duration", "700ms")
		rep := run.mustRun(t)
		if !strings.Contains(run.stdout, "open-docs: holding 2 documents, 4 sockets\n") {
			t.Errorf("stdout %q lacks the holding line", run.stdout)
		}
		started := openDocsTestTime(t, "started", rep.Started)
		holding := openDocsTestTime(t, "holding_at", rep.HoldingAt)
		ended := openDocsTestTime(t, "ended", rep.Ended)
		if holding.Before(started) || holding.After(started.Add(300*time.Millisecond)) {
			t.Errorf("holding_at %s is not within the warm-up from %s", holding, started)
		}
		if held, want := ended.Sub(started), time.Second+openDocsHoldPastWindow; held < want || held > want+7*time.Second {
			t.Errorf("the drive held for %s, want its warm-up, duration and %s past them, %s", held, openDocsHoldPastWindow, want)
		}
		sockets := s.upgraded()
		if len(sockets) != 4 {
			t.Fatalf("the server took %d sockets, want 4", len(sockets))
		}
		for _, sock := range sockets {
			if sock.closeCode != 1000 {
				t.Errorf("%s's socket ended with close frame %d, want a normal closure (1000) before the close", sock.caller, sock.closeCode)
			}
		}
		if len(rep.Sockets) != 4 {
			t.Fatalf("the report has %d socket records, want 4", len(rep.Sockets))
		}
		for _, rec := range rep.Sockets {
			if closed := openDocsTestTime(t, "closed", &rec.Closed); closed.Before(started.Add(time.Second)) {
				t.Errorf("%s closed at %s, before the hold's end", rec.Caller, closed)
			}
		}
		if len(rep.Closes) != 0 {
			t.Errorf("closes %v, want none: the drive's own closes are not the server's", rep.Closes)
		}
	})
	t.Run("a signal ends the hold early, as cleanly", func(t *testing.T) {
		s := openDocsTestServe(t, openDocsTestConfig{})
		mix := openDocsTestMix(t, openDocsMixRow{Bytes: 1500, Sockets: 2})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stdout := &logtest.Buffer{}
		done := make(chan struct{})
		go func() {
			defer close(done)
			// The full holding line: with a 0 s warm-up the drive may first print what it holds at
			// the warm-up's end, before both sockets are open.
			if !openDocsTestWaitFor(ctx, func() bool { return strings.Contains(stdout.String(), "open-docs: holding 1 documents, 2 sockets\n") }) {
				if ctx.Err() == nil {
					t.Error("the drive printed no holding line")
				}
				return
			}
			cancel()
		}()
		run := openDocsTestDrive(ctx, t, s, stdout, "-mix", mix, "-multiple", "1", "-warmup", "0s", "-duration", "1h")
		cancel()
		<-done
		rep := run.mustRun(t)
		started := openDocsTestTime(t, "started", rep.Started)
		if ended := openDocsTestTime(t, "ended", rep.Ended); ended.Sub(started) > 30*time.Second {
			t.Errorf("the drive held for %s after the signal, want it to end at once", ended.Sub(started))
		}
		sockets := s.upgraded()
		if len(sockets) != 2 {
			t.Fatalf("the server took %d sockets, want 2", len(sockets))
		}
		for _, sock := range sockets {
			if sock.closeCode != 1000 {
				t.Errorf("%s's socket ended with close frame %d, want 1000", sock.caller, sock.closeCode)
			}
		}
	})
	t.Run("the warm-up's end names what it holds when a socket is refused", func(t *testing.T) {
		s := openDocsTestServe(t, openDocsTestConfig{maxPeersPerRoom: 2})
		mix := openDocsTestMix(t, openDocsMixRow{Bytes: 1500, Sockets: 3})
		run := openDocsTestDrive(context.Background(), t, s, nil, "-mix", mix, "-multiple", "1", "-warmup", "300ms", "-duration", "500ms")
		rep := run.mustRun(t)
		if want := "open-docs: holding 1 of 1 documents, 2 of 3 sockets at the warm-up's end\n"; !strings.Contains(run.stdout, want) {
			t.Errorf("stdout %q lacks %q", run.stdout, want)
		}
		if strings.Contains(run.stdout, "open-docs: holding 1 documents, 3 sockets") {
			t.Errorf("stdout %q says every socket was held", run.stdout)
		}
		if rep.HoldingAt != nil {
			t.Errorf("holding_at is %s, want null: a socket never opened", *rep.HoldingAt)
		}
		if rep.ConnectFailures["http 503"] < 1 || rep.Connects != 2 {
			t.Errorf("connects %d and connect_failures %v, want 2 and the refusals as http 503", rep.Connects, rep.ConnectFailures)
		}
	})
}

func TestOpenDocsDriveReconnectsAClosedSocket(t *testing.T) {
	s := openDocsTestServe(t, openDocsTestConfig{process: "dispatch-pod-a"})
	mix := openDocsTestMix(t, openDocsMixRow{Bytes: 1500, Sockets: 2}, openDocsMixRow{Bytes: 300, Sockets: 1})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stdout := &logtest.Buffer{}
	var closedAt time.Time
	done := make(chan struct{})
	go func() {
		defer close(done)
		if !openDocsTestWaitFor(ctx, func() bool { return strings.Contains(stdout.String(), "open-docs: holding") }) {
			if ctx.Err() == nil {
				t.Error("the drive printed no holding line")
			}
			return
		}
		var ok bool
		if closedAt, ok = s.closeSocket("opendocs-0-1"); !ok {
			t.Error("the server holds no socket of opendocs-0-1 to close")
		}
	}()
	run := openDocsTestDrive(ctx, t, s, stdout, "-mix", mix, "-multiple", "1", "-warmup", "200ms", "-duration", "3500ms")
	cancel()
	<-done
	rep := run.mustRun(t)
	var again []openDocsTestSocket
	for _, sock := range s.upgraded() {
		if sock.caller == "opendocs-0-1" {
			again = append(again, sock)
		}
	}
	if len(again) != 2 {
		t.Fatalf("the server took %d sockets of opendocs-0-1, want the first and its reconnect", len(again))
	}
	if back := again[1].at.Sub(closedAt); back < 900*time.Millisecond || back > 3*time.Second {
		t.Errorf("the socket was back %s after the server closed it, want about 1s", back)
	}
	if rep.Connects != 4 || rep.Closes["1006"] != 1 || len(rep.Closes) != 1 {
		t.Errorf("connects %d and closes %v, want 4 and the server's one close (1006)", rep.Connects, rep.Closes)
	}
	var records []openDocsReportSocket
	for _, rec := range rep.Sockets {
		if rec.Caller == "opendocs-0-1" {
			records = append(records, rec)
		}
	}
	if len(records) != 2 {
		t.Fatalf("the report has %d records of opendocs-0-1, want 2: %+v", len(records), rep.Sockets)
	}
	closed := openDocsTestTime(t, "the first record's closed", &records[0].Closed)
	reopened := openDocsTestTime(t, "the second record's opened", &records[1].Opened)
	if gap := reopened.Sub(closed); gap < time.Second-time.Millisecond || gap > 3*time.Second {
		t.Errorf("the second record opened %s after the first closed, want the 1s reconnect", gap)
	}
	if records[0].Doc != records[1].Doc || records[1].Process != "dispatch-pod-a" {
		t.Errorf("the records are %+v, want both of one document, on dispatch-pod-a", records)
	}
}

func TestOpenDocsDriveTypesAtItsRate(t *testing.T) {
	t.Run("each socket's schedule over an hour holds 60 updates within the 99.9% bound", func(t *testing.T) {
		from := openDocsTestMustTime(t, "2026-12-02T10:00:00Z")
		to := from.Add(time.Hour)
		// A Poisson count of mean 60 lies within 60 ± 3.29·√60 with probability 99.9%.
		bound := 3.29 * math.Sqrt(60)
		total := 0
		const sockets = 49
		for i := range sockets {
			var times []time.Time
			openDocsTypingSchedule(1, i, 1, from, to, func(at time.Time, word string) bool {
				if at.Before(from) || !at.Before(to) || word == "" {
					t.Fatalf("socket %d: an update at %s with word %q, outside [%s, %s) or with no word", i, at, word, from, to)
				}
				times = append(times, at)
				return true
			})
			if math.Abs(float64(len(times))-60) > bound {
				t.Errorf("socket %d types %d updates in the hour, want 60 ± %.1f", i, len(times), bound)
			}
			var again []time.Time
			openDocsTypingSchedule(1, i, 1, from, to, func(at time.Time, _ string) bool { again = append(again, at); return true })
			if !slices.Equal(times, again) {
				t.Errorf("socket %d's schedule differs between two walks of one seed", i)
			}
			var other []time.Time
			openDocsTypingSchedule(2, i, 1, from, to, func(at time.Time, _ string) bool { other = append(other, at); return true })
			if slices.Equal(times, other) {
				t.Errorf("socket %d types the same schedule from seeds 1 and 2", i)
			}
			total += len(times)
		}
		if mean := float64(total) / sockets; math.Abs(mean-60) > bound/math.Sqrt(sockets) {
			t.Errorf("the sockets type %.2f updates an hour on average, want 60", mean)
		}
	})
	t.Run("the report names the rate and that the drive chose it", func(t *testing.T) {
		s := openDocsTestServe(t, openDocsTestConfig{})
		rep := openDocsTestDrive(context.Background(), t, s, nil,
			"-mix", openDocsTestMix(t, openDocsMixRow{Bytes: 500, Sockets: 1}), "-multiple", "1", "-warmup", "0s", "-duration", "200ms").mustRun(t)
		if rep.RatePerMinute != 1 || !rep.RateChosenByDrive {
			t.Errorf("rate_per_minute %g, rate_chosen_by_drive %v; want the default 1 and true", rep.RatePerMinute, rep.RateChosenByDrive)
		}
	})
}

func TestOpenDocsDrivePicksDocumentsFromAFileBySize(t *testing.T) {
	const (
		a = "00000000-0000-4000-8000-00000000000a"
		b = "00000000-0000-4000-8000-00000000000b"
		c = "00000000-0000-4000-8000-00000000000c"
		d = "00000000-0000-4000-8000-00000000000d"
		e = "00000000-0000-4000-8000-00000000000e"
		f = "00000000-0000-4000-8000-00000000000f"
		g = "00000000-0000-4000-8000-000000000010"
		h = "00000000-0000-4000-8000-000000000011"
	)
	sizes := map[string]int64{a: 5000, b: 10150, c: 9900, d: 330, e: 10000, f: 6600, g: 6700, h: 6760}
	for _, tc := range []struct {
		name     string
		rows     []openDocsMixRow
		multiple string
		file     []string
		// want is the documents the drive holds, in order; refuse what its refusal names. Each
		// document takes, in order of its tolerance's upper end, the smallest fitting size left.
		want   []string
		refuse []string
	}{
		{
			name: "a fitting document is used once", rows: []openDocsMixRow{{Bytes: 10000, Sockets: 1}, {Bytes: 300, Sockets: 1}},
			multiple: "1", file: []string{a, b, d, e}, want: []string{e, d},
		},
		{
			name: "each copy of a row takes another document", rows: []openDocsMixRow{{Bytes: 10000, Sockets: 1}},
			multiple: "3", file: []string{a, e, b, c, b}, want: []string{c, e, b},
		},
		{
			// The rows' tolerances overlap: 6,672 bytes takes [6,539, 6,805], 6,642 [6,510, 6,774] and
			// 6,509 [6,379, 6,639]. Taking each row's first fitting document in the file's order would
			// give f to the 6,672 row and g to the 6,642 row, and leave none for the 6,509 row.
			name:     "rows whose tolerances overlap each get a document when the file holds enough",
			rows:     []openDocsMixRow{{Bytes: 6672, Sockets: 1}, {Bytes: 6642, Sockets: 1}, {Bytes: 6509, Sockets: 1}},
			multiple: "1", file: []string{f, g, h}, want: []string{h, g, f},
		},
		{
			name: "a row with too few fitting documents refuses naming the row", rows: []openDocsMixRow{{Bytes: 10000, Sockets: 1}, {Bytes: 300, Sockets: 1}},
			multiple: "2", file: []string{a, b, c, d}, refuse: []string{"row 1", "300 bytes", "1 of 2"},
		},
		{
			name: "a row that no document fits refuses naming the row", rows: []openDocsMixRow{{Bytes: 300, Sockets: 1}, {Bytes: 1000, Sockets: 1}},
			multiple: "1", file: []string{a, d, e}, refuse: []string{"row 1", "1000 bytes", "1 of 1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openDocsTestServe(t, openDocsTestConfig{})
			for id, size := range sizes {
				s.addDocument(id, "# A copy's document\n\nthe outbox publishes each committed event to its issue topic.\n", size)
			}
			ids := filepath.Join(t.TempDir(), "ids.txt")
			if err := os.WriteFile(ids, []byte(strings.Join(tc.file, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			run := openDocsTestDrive(context.Background(), t, s, nil,
				"-mix", openDocsTestMix(t, tc.rows...), "-docs", ids, "-multiple", tc.multiple, "-warmup", "0s", "-duration", "200ms")
			if n := len(s.created()); n != 0 {
				t.Errorf("the drive created %d issues from a file of documents, want none", n)
			}
			if tc.refuse != nil {
				if run.err == nil {
					t.Fatal("the drive held documents, want a refusal")
				}
				for _, want := range append(tc.refuse, ids) {
					if !strings.Contains(run.err.Error(), want) {
						t.Errorf("the refusal %q does not name %q", run.err, want)
					}
				}
				if n := len(s.upgraded()); n != 0 {
					t.Errorf("the drive opened %d sockets before its refusal, want none", n)
				}
				return
			}
			rep := run.mustRun(t)
			var got []string
			for i, doc := range rep.Documents {
				got = append(got, doc.ID)
				if doc.StoredBytes == nil || *doc.StoredBytes != sizes[doc.ID] {
					t.Errorf("document %d (%s) stored_bytes %v, want %d", i, doc.ID, doc.StoredBytes, sizes[doc.ID])
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("the drive held %v, want %v", got, tc.want)
			}
			rooms := map[string]bool{}
			for _, sock := range s.upgraded() {
				rooms[sock.room] = true
			}
			if len(rooms) != len(tc.want) {
				t.Errorf("the server held sockets to %d documents, want %d", len(rooms), len(tc.want))
			}
		})
	}
}

func TestOpenDocsDriveWritesItsReport(t *testing.T) {
	s := openDocsTestServe(t, openDocsTestConfig{process: "dispatch-pod-a"})
	rows := []openDocsMixRow{{Bytes: 2000, Sockets: 2}, {Bytes: 0, Sockets: 1}}
	mix := openDocsTestMix(t, rows...)
	run := openDocsTestDrive(context.Background(), t, s, nil, "-mix", mix, "-multiple", "1", "-warmup", "200ms", "-duration", "800ms",
		"-updates-per-minute", "1200", "-rng-seed", "7", "-person-prefix", "lt")
	rep := run.mustRun(t)

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(run.raw, &fields); err != nil {
		t.Fatal(err)
	}
	want := []string{"url", "multiple", "mix_file", "mix_sha256", "rate_per_minute", "rate_chosen_by_drive", "warmup_s", "duration_s",
		"person_prefix", "seeding_started", "seeded_at", "started", "holding_at", "ended", "documents", "sockets", "connects",
		"connect_failures", "closes", "updates"}
	if got := slices.Sorted(maps.Keys(fields)); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
		t.Errorf("the report's fields are %v, want %v", got, want)
	}
	mixBytes, err := os.ReadFile(mix)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(mixBytes)
	if rep.URL != s.url || rep.Multiple != 1 || rep.MixFile != mix || rep.MixSHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("url %q, multiple %d, mix_file %q, mix_sha256 %q; want %q, 1, %q, %x", rep.URL, rep.Multiple, rep.MixFile, rep.MixSHA256, s.url, mix, sum)
	}
	if rep.RatePerMinute != 1200 || !rep.RateChosenByDrive || rep.WarmupS != 0.2 || rep.DurationS != 0.8 || rep.PersonPrefix != "lt" {
		t.Errorf("rate_per_minute %g, rate_chosen_by_drive %v, warmup_s %g, duration_s %g, person_prefix %q; want 1200, true, 0.2, 0.8, lt",
			rep.RatePerMinute, rep.RateChosenByDrive, rep.WarmupS, rep.DurationS, rep.PersonPrefix)
	}
	seeding := openDocsTestTime(t, "seeding_started", rep.SeedingStarted)
	seeded := openDocsTestTime(t, "seeded_at", rep.SeededAt)
	started := openDocsTestTime(t, "started", rep.Started)
	holding := openDocsTestTime(t, "holding_at", rep.HoldingAt)
	ended := openDocsTestTime(t, "ended", rep.Ended)
	if !(!seeded.Before(seeding) && !started.Before(seeded) && !holding.Before(started) && ended.After(holding) && ended.Sub(started) >= time.Second) {
		t.Errorf("seeding_started %s, seeded_at %s, started %s, holding_at %s, ended %s: want them in order, a second of hold", seeding, seeded, started, holding, ended)
	}

	issues := map[string]*openDocsTestIssue{}
	for _, is := range s.created() {
		issues[is.id] = is
	}
	if len(issues) != 2 || len(rep.Documents) != 2 {
		t.Fatalf("%d issues and %d documents, want 2", len(issues), len(rep.Documents))
	}
	for i, doc := range rep.Documents {
		if issues[doc.ID] == nil || doc.Row != i || doc.TargetBytes != rows[i].Bytes || doc.StoredBytes == nil || *doc.StoredBytes != rows[i].Bytes || doc.Sockets != rows[i].Sockets {
			t.Errorf("document %d is %+v, want a created issue, row %d, %d target and stored bytes, %d sockets", i, doc, i, rows[i].Bytes, rows[i].Sockets)
		}
	}
	wantCallers := map[string]string{"lt-0-0": rep.Documents[0].ID, "lt-0-1": rep.Documents[0].ID, "lt-1-0": rep.Documents[1].ID}
	if len(rep.Sockets) != 3 {
		t.Fatalf("the report has %d sockets, want 3: %+v", len(rep.Sockets), rep.Sockets)
	}
	for _, rec := range rep.Sockets {
		opened := openDocsTestTime(t, rec.Caller+"'s opened", &rec.Opened)
		closed := openDocsTestTime(t, rec.Caller+"'s closed", &rec.Closed)
		if rec.Doc != wantCallers[rec.Caller] || rec.Process != "dispatch-pod-a" || opened.Before(started) || closed.Before(opened) || closed.After(ended) {
			t.Errorf("socket %+v: want document %s on dispatch-pod-a, opened after started and closed by ended", rec, wantCallers[rec.Caller])
		}
		delete(wantCallers, rec.Caller)
	}
	if len(wantCallers) != 0 {
		t.Errorf("no socket record of %v", wantCallers)
	}
	if rep.Connects != 3 || rep.ConnectFailures == nil || len(rep.ConnectFailures) != 0 || rep.Closes == nil || len(rep.Closes) != 0 {
		t.Errorf("connects %d, connect_failures %v, closes %v; want 3 and two empty maps", rep.Connects, rep.ConnectFailures, rep.Closes)
	}
	u := rep.Updates
	if u.Sent < 1 || u.Acknowledged < 1 || u.Acknowledged+u.Refused > u.Sent || u.Refused != 0 || u.NotSent["no paragraph"] != 0 {
		t.Errorf("updates %+v: want some sent and acknowledged, none refused, and none as no paragraph: the 0-byte document's socket types too", u)
	}
	// Each update the schedules hold is sent or counted not sent; a socket may lose the one due as
	// the hold ends.
	scheduled := 0
	for i := range 3 {
		openDocsTypingSchedule(7, i, 1200, started, started.Add(time.Second+openDocsHoldPastWindow), func(time.Time, string) bool { scheduled++; return true })
	}
	accounted := u.Sent
	for _, n := range u.NotSent {
		accounted += n
	}
	if accounted > scheduled || accounted < scheduled-3 {
		t.Errorf("%d updates sent or not sent, want the %d the schedules hold", accounted, scheduled)
	}
	if !strings.Contains(run.stderr, "open-docs: seeding 2 documents") || !strings.Contains(run.stderr, "open-docs: seeded 2 documents") ||
		!strings.Contains(run.stderr, "open-docs: ended") {
		t.Errorf("stderr %q lacks the seeding and end lines", run.stderr)
	}
}
