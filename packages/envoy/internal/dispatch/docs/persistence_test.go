package docs

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// docsTestParallelism is how many of this package's tests run at once when the command line names
// no -parallel. Every test of the package calls t.Parallel but those that change or measure
// something the whole process shares (the default logger, the GC, heap statistics, a package
// variable), which stay serial and run before the rest. go test's default of GOMAXPROCS would run
// hundreds at once on a dev box, each with a database and pools of its own (storetest.Open),
// past the connections testlimits.ServerConnections sizes the test server for, and under the race
// detector past the memory the package's race targets reserve (resources:memory in BUILD.bazel).
//
// Six was chosen before testcleanup.Add, when three runs at eight under the race detector on
// 4 vCPU peaked at 7.0, 7.7 and 7.9 GB of the 8 GB the native race job then allowed, most of it
// memory that finished tests held. Since that fix, runs at six peak at 4.77 to 5.31 GB (the
// build-cluster soak, legion-race-docssoak-*); eight has not been measured again.
//
// go test parses its flags inside m.Run, so a -parallel on the command line still wins.
const docsTestParallelism = 6

const (
	// heapPeerChildEnv makes this test binary run as a Yjs websocket peer for room_heap_test.go,
	// keeping the peer's decoded document out of the measured test process.
	heapPeerChildEnv = "DOCS_HEAP_PEER_CHILD"
	heapPeerURLEnv   = "DOCS_HEAP_PEER_URL"
	heapPeerRoomEnv  = "DOCS_HEAP_PEER_ROOM"
	heapPeerUserEnv  = "DOCS_HEAP_PEER_USER"
)

// TestMain runs this binary as a heap-test websocket peer when heapPeerChildEnv is set, and
// otherwise runs the package's tests and reports any services they left alive (service_leak_test.go):
// the memory a test that never shuts its service down holds for the rest of the binary's run. Only
// TestMain makes a peer of a copy a test starts: in a build of these tests without it, such a copy
// runs the tests, each of which starts copies that run them again. heapPeerCopy refuses to start a
// copy in such a process (heapPeerCopyRefusal), and TestACopyStartedAsAHeapPeerRunsAsThePeer fails
// in such a build by name. A service still alive fails the run - the exit code stays
// storetest.Main's when that is already non-zero, and becomes non-zero when the tests passed and a
// service is still alive. The fix such a run asks for is a testcleanup.Add on the test the report
// names, shutting down the service that test built (testcleanup.Add rather than t.Cleanup: testing
// keeps a finished parallel test's cleanups, and the service each captured, until the run ends).
func TestMain(m *testing.M) {
	if os.Getenv(heapPeerChildEnv) == "1" {
		os.Exit(runHeapPeerChild())
	}
	if err := flag.Set("test.parallel", strconv.Itoa(docsTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	code := storetest.Main(m)
	if reportLeakedServices() && code == 0 {
		code = 1
	}
	os.Exit(code)
}

type heapPeerCommand struct {
	Op          string `json:"op"`
	Scope       string `json:"scope,omitempty"`
	WantSHA256  string `json:"want_sha256,omitempty"`
	Old         string `json:"old,omitempty"`
	Replacement string `json:"replacement,omitempty"`
}

type heapPeerReply struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// heapPeerCopy is the path of this test binary, which a test runs as a heap peer with
// heapPeerChildEnv=1 in the copy's environment. It fails t where heapPeerCopyRefusal refuses.
func heapPeerCopy(t testing.TB) string {
	t.Helper()
	if err := heapPeerCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	return os.Args[0]
}

// heapPeerCopyRefusal is why this process may start no copy of this test binary, nil when it may.
// A process that has heapPeerChildEnv=1 was started as a heap peer, and TestMain runs such a
// process as a peer, so one that runs the tests runs in a build without TestMain, and a copy
// started there would run the tests again.
func heapPeerCopyRefusal() error {
	if os.Getenv(heapPeerChildEnv) == "1" {
		return fmt.Errorf("this process has %s=1, so a test started it as a heap peer, but it runs the tests: this build of the tests has no TestMain that runs the peer, and a copy started here would run the tests again", heapPeerChildEnv)
	}
	return nil
}

// heapPeerCopyRefusal, which heapPeerCopy asks before any copy starts, refuses a process that has
// heapPeerChildEnv=1 and no other. While TestMain is in the build no copy reaches it, so this test
// is what holds the refusal.
func TestAProcessStartedAsAHeapPeerStartsNoCopy(t *testing.T) {
	// Not parallel: it unsets and sets heapPeerChildEnv (fixtureenv.Unset, t.Setenv).
	fixtureenv.Unset(t, heapPeerChildEnv)
	if err := heapPeerCopyRefusal(); err != nil {
		t.Fatalf("with %s unset: %v, want no refusal", heapPeerChildEnv, err)
	}
	t.Setenv(heapPeerChildEnv, "1")
	if err := heapPeerCopyRefusal(); err == nil || !strings.Contains(err.Error(), heapPeerChildEnv+"=1") {
		t.Fatalf("with %s=1: %v, want a refusal that names it", heapPeerChildEnv, err)
	}
}

// A copy started with heapPeerChildEnv=1 runs as a heap peer: with no server configuration in its
// environment it says so on a line of stderr and exits 1. The copy runs with no GODEBUG: a setting
// that traces each collection there (checkfinalizers, gctrace) makes the runtime write its line in
// pieces after the world restarts, while the program runs, so the peer's own line can land inside
// it ("checkfinalizers: queue: heap peer: ..."), and the test, which reads the peer's line and none
// of the runtime's, would miss it. Other runtime lines still may come first, so the test looks for
// that line among them. The peer does not read -h. In a build without TestMain, the testing
// package reads -h before any test runs, prints its own flag usage and exits 0, so this test fails
// there by name and its copy starts no copy of its own.
func TestACopyStartedAsAHeapPeerRunsAsThePeer(t *testing.T) {
	t.Parallel()
	cmd := exec.Command(heapPeerCopy(t), "-h")
	cmd.Env = append(
		withoutEnvKeys(os.Environ(), heapPeerURLEnv, heapPeerRoomEnv, heapPeerUserEnv, "GODEBUG"),
		heapPeerChildEnv+"=1",
	)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	const want = "heap peer: "
	saidSo := false
	for line := range strings.SplitSeq(stderr.String(), "\n") {
		if strings.HasPrefix(line, want) {
			saidSo = true
			break
		}
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !saidSo {
		t.Fatalf("a copy started as a heap peer with -h: %v, stdout %q, stderr %q, want exit 1 and a line of stderr that starts with %q", err, stdout.String(), stderr.String(), want)
	}
}

func withoutEnvKeys(env []string, keys ...string) []string {
	drop := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		drop[key] = struct{}{}
	}
	filtered := make([]string, 0, len(env))
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if _, omit := drop[name]; !omit {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

// runHeapPeerChild runs a standalone Yjs websocket client driven by JSON lines on stdin/stdout,
// configured by heapPeerURLEnv, heapPeerRoomEnv and heapPeerUserEnv.
func runHeapPeerChild() int {
	fail := func(format string, args ...any) int {
		fmt.Fprintf(os.Stderr, "heap peer: "+format+"\n", args...)
		return 1
	}
	serverURL := os.Getenv(heapPeerURLEnv)
	artifactID := os.Getenv(heapPeerRoomEnv)
	login := os.Getenv(heapPeerUserEnv)
	if serverURL == "" || artifactID == "" || login == "" {
		return fail("missing environment (%s, %s, %s)", heapPeerURLEnv, heapPeerRoomEnv, heapPeerUserEnv)
	}

	var peer *docstest.Peer
	defer func() {
		if peer != nil {
			peer.Close()
		}
	}()

	writeReply := func(reply heapPeerReply) error {
		encoded, err := json.Marshal(reply)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(append(encoded, '\n'))
		return err
	}

	reader := bufio.NewReader(os.Stdin)
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) == 0 && errors.Is(err, io.EOF) {
			return 0
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return fail("read command: %v", err)
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			if errors.Is(err, io.EOF) {
				return 0
			}
			continue
		}
		var cmd heapPeerCommand
		if unmarshalErr := json.Unmarshal([]byte(trimmed), &cmd); unmarshalErr != nil {
			_ = writeReply(heapPeerReply{Error: fmt.Sprintf("decode command: %v", unmarshalErr)})
			return fail("decode command: %v", unmarshalErr)
		}
		switch cmd.Op {
		case "connect":
			if peer != nil {
				_ = writeReply(heapPeerReply{Error: "peer already connected"})
				return fail("peer already connected")
			}
			const connectTimeout = 2 * time.Minute
			wsURL := socketURL(serverURL, artifactID)
			ctx, cancel := context.WithTimeout(context.Background(), connectTimeout)
			connected, dialErr := docspeer.DialContext(ctx, wsURL, http.Header{"X-Dispatch-User": []string{login}}, artifactID, crdt.New())
			cancel()
			if dialErr != nil {
				_ = writeReply(heapPeerReply{Error: dialErr.Error()})
				return fail("dial: %v", dialErr)
			}
			peer = &docstest.Peer{Peer: connected}
			granted, authErr := peer.Authenticate(strconv.Itoa(pmdoc.SchemaVersion()), connectTimeout)
			if authErr != nil {
				_ = writeReply(heapPeerReply{Error: fmt.Sprintf("authenticate: %v", authErr)})
				return fail("authenticate: %v", authErr)
			}
			if granted != cmd.Scope {
				msg := fmt.Sprintf("granted scope %q, want %q", granted, cmd.Scope)
				_ = writeReply(heapPeerReply{Error: msg})
				return fail("%s", msg)
			}
			if waitErr := waitForPeerTextSHA256(peer, cmd.WantSHA256, connectTimeout); waitErr != nil {
				_ = writeReply(heapPeerReply{Error: waitErr.Error()})
				return fail("wait for text: %v", waitErr)
			}
			if writeErr := writeReply(heapPeerReply{OK: true}); writeErr != nil {
				return fail("write connect reply: %v", writeErr)
			}
		case "type_over":
			if editErr := peerTypeOverWord(peer, cmd.Old, cmd.Replacement); editErr != nil {
				_ = writeReply(heapPeerReply{Error: editErr.Error()})
				return fail("type_over: %v", editErr)
			}
			if writeErr := writeReply(heapPeerReply{OK: true}); writeErr != nil {
				return fail("write type_over reply: %v", writeErr)
			}
		case "leave":
			if peer != nil {
				peer.Close()
				peer = nil
			}
			if writeErr := writeReply(heapPeerReply{OK: true}); writeErr != nil {
				return fail("write leave reply: %v", writeErr)
			}
			return 0
		default:
			msg := fmt.Sprintf("unknown command %q", cmd.Op)
			_ = writeReply(heapPeerReply{Error: msg})
			return fail("%s", msg)
		}
	}
}

func waitForPeerTextSHA256(peer *docstest.Peer, wantSHA256 string, within time.Duration) error {
	deadline := time.NewTimer(within)
	defer deadline.Stop()
	// DialContext has already sent one SyncStep1, so wait for its answer before asking again.
	asked := true
	for {
		rendered := peerMarkdown(peer)
		if writeCorpusSha256(rendered) == wantSHA256 {
			return nil
		}
		if !asked {
			if err := peer.AskForDocument(); err != nil {
				return fmt.Errorf("ask the room for the document: %w", err)
			}
			asked = true
		}
		select {
		case <-peer.Answers:
			asked = false
		case <-peer.Ended:
			rendered = peerMarkdown(peer)
			if writeCorpusSha256(rendered) == wantSHA256 {
				return nil
			}
			return fmt.Errorf("peer connection closed before expected text arrived (got %d bytes, sha256 %s, want %s)", len(rendered), writeCorpusSha256(rendered), wantSHA256)
		case <-deadline.C:
			rendered = peerMarkdown(peer)
			return fmt.Errorf("peer text did not match within %v (got %d bytes, sha256 %s, want %s)", within, len(rendered), writeCorpusSha256(rendered), wantSHA256)
		}
	}
}

func peerTypeOverWord(peer *docstest.Peer, old, replacement string) error {
	if peer == nil {
		return errors.New("peer is not connected")
	}
	fragment := peer.Doc.GetXmlFragment(fragmentName)
	var target *crdt.YXmlText
	var current string
	for _, text := range textsUnder(fragment, false) {
		if s := text.ToString(); strings.Contains(s, old) {
			target, current = text, s
			break
		}
	}
	if target == nil {
		return fmt.Errorf("document holds no text containing %q", old)
	}
	prefixLen := 0
	for prefixLen < len(old) && prefixLen < len(replacement) && old[prefixLen] == replacement[prefixLen] {
		prefixLen++
	}
	oldTrim, repTrim := old[prefixLen:], replacement[prefixLen:]
	suffixLen := 0
	for suffixLen < len(oldTrim) && suffixLen < len(repTrim) && oldTrim[len(oldTrim)-1-suffixLen] == repTrim[len(repTrim)-1-suffixLen] {
		suffixLen++
	}
	delStr := oldTrim[:len(oldTrim)-suffixLen]
	insStr := repTrim[:len(repTrim)-suffixLen]

	at := strings.Index(current, old)
	if at < 0 {
		return fmt.Errorf("text node does not hold %q", old)
	}
	start := len(utf16.Encode([]rune(current[:at+prefixLen])))
	delLen := len(utf16.Encode([]rune(delStr)))
	if _, err := peer.Send(func(txn *crdt.Transaction) {
		if delLen > 0 {
			target.Delete(txn, start, delLen)
		}
		if insStr != "" {
			target.Insert(txn, start, insStr, nil)
		}
	}); err != nil {
		return fmt.Errorf("send browser edit %q -> %q: %w", old, replacement, err)
	}
	return nil
}

func createDocument(t *testing.T, database *store.Store, markdown string) string {
	t.Helper()
	return createIssueDocument(t, database, 1, markdown)
}

// createIssueDocument creates a document on issue DOC-<number>, creating the issue if need be.
func createIssueDocument(t testing.TB, database *store.Store, number int, markdown string) string {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse test document: %v", err)
	}
	markdown, err = pmdoc.Render(pmdoc.StripAnchorMarks(tree))
	if err != nil {
		t.Fatalf("render test document: %v", err)
	}
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin create document: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('DOC', 'Documents', 'alice')
		on conflict (key) do nothing
	`); err != nil {
		t.Fatalf("create test project: %v", err)
	}
	issueKey := fmt.Sprintf("DOC-%d", number)
	if _, err := tx.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'DOC', $2, 'Document', '{"kind":"user","id":"alice"}', 'U')
		on conflict (key) do nothing
	`, issueKey, number); err != nil {
		t.Fatalf("create test issue: %v", err)
	}
	var artifactID string
	if err := tx.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'DOC', $2, 'document.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`, issueKey, "document-"+genRandomSuffix(t)).Scan(&artifactID); err != nil {
		t.Fatalf("create test artifact: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')
	`, artifactID, markdown); err != nil {
		t.Fatalf("create initial document version: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit create document: %v", err)
	}
	return artifactID
}

func createProjectDocument(t *testing.T, database *store.Store, markdown string) string {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse test project document: %v", err)
	}
	markdown, err = pmdoc.Render(pmdoc.StripAnchorMarks(tree))
	if err != nil {
		t.Fatalf("render test project document: %v", err)
	}
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin create project document: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('DOC', 'Documents', 'alice')
		on conflict (key) do nothing
	`); err != nil {
		t.Fatalf("create test project: %v", err)
	}
	var artifactID string
	if err := tx.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, is_primary, created_by)
		values ('DOC', $1, 'document.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`, "document-"+genRandomSuffix(t)).Scan(&artifactID); err != nil {
		t.Fatalf("create test project artifact: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')
	`, artifactID, markdown); err != nil {
		t.Fatalf("create initial project document version: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit create project document: %v", err)
	}
	return artifactID
}

// genRandomSuffix makes an artifact slug unique: a test can make hundreds of documents on one issue
// in one database, where a slug that repeats fails the insert on artifacts_ref_key_key.
func genRandomSuffix(t testing.TB) string {
	t.Helper()
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		t.Fatalf("random suffix: %v", err)
	}
	return hex.EncodeToString(value[:])
}

func TestPgVersionedConformance(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	persistence.RunConformance(t, func() persistence.VersionedPersistence {
		return newMappedTestPersistence(t, database)
	})
}

type mappedTestPersistence struct {
	t     *testing.T
	store *PgVersioned
	db    *store.Store
	mu    sync.Mutex
	rooms map[string]string
}

func newMappedTestPersistence(t *testing.T, database *store.Store) *mappedTestPersistence {
	t.Helper()
	return &mappedTestPersistence{
		t:     t,
		store: testVersioned(t, database),
		db:    database,
		rooms: make(map[string]string),
	}
}

func (p *mappedTestPersistence) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	return p.store.Load(ctx, p.artifactIDForRoom(room))
}

func (p *mappedTestPersistence) AppendUpdate(ctx context.Context, room string, update []byte) (persistence.Version, error) {
	return p.store.AppendUpdate(ctx, p.artifactIDForRoom(room), update)
}

func (p *mappedTestPersistence) ListVersions(ctx context.Context, room string) ([]persistence.VersionMeta, error) {
	return p.store.ListVersions(ctx, p.artifactIDForRoom(room))
}

func (p *mappedTestPersistence) GetUpdate(ctx context.Context, room string, version persistence.Version) ([]byte, persistence.VersionMeta, bool, error) {
	return p.store.GetUpdate(ctx, p.artifactIDForRoom(room), version)
}

func (p *mappedTestPersistence) MaterializeAt(ctx context.Context, room string, version persistence.Version) ([]byte, error) {
	return p.store.MaterializeAt(ctx, p.artifactIDForRoom(room), version)
}

func (p *mappedTestPersistence) CaptureSnapshot(ctx context.Context, room, name string, state []byte) (persistence.Version, error) {
	return p.store.CaptureSnapshot(ctx, p.artifactIDForRoom(room), name, state)
}

func (p *mappedTestPersistence) RestoreSnapshot(ctx context.Context, room, name string) ([]byte, persistence.Version, bool, error) {
	return p.store.RestoreSnapshot(ctx, p.artifactIDForRoom(room), name)
}

func (p *mappedTestPersistence) PruneAfter(ctx context.Context, room string, target persistence.Version, rolledBack []byte) error {
	return p.store.PruneAfter(ctx, p.artifactIDForRoom(room), target, rolledBack)
}

func (p *mappedTestPersistence) Compact(ctx context.Context, room string, keep int) (int, error) {
	return p.store.Compact(ctx, p.artifactIDForRoom(room), keep)
}

func (p *mappedTestPersistence) Delete(ctx context.Context, room string) error {
	return p.store.Delete(ctx, p.artifactIDForRoom(room))
}

func (p *mappedTestPersistence) artifactIDForRoom(room string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if id, ok := p.rooms[room]; ok {
		return id
	}
	id := createDocument(p.t, p.db, "")
	p.rooms[room] = id
	return id
}

// The rooms pool a load uses belongs to the store that loads through it (PgVersioned's document
// pools) and is released with it (Close). A load after that is an error - a caller that reaches one
// has outlived its store - and never a nil-pool dereference, including when nothing had loaded a
// room before the close.
func TestLoadAfterClosingThePoolErrors(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	unused := NewPgVersioned(database)
	unused.Close()
	if _, err := unused.Load(context.Background(), artifactID); !errors.Is(err, store.ErrPoolClosed) {
		t.Fatalf("load after closing an unused store: %v, want store.ErrPoolClosed", err)
	}

	versioned := NewPgVersioned(database)
	if _, err := versioned.Load(context.Background(), artifactID); err != nil {
		versioned.Close()
		t.Fatalf("load before close: %v", err)
	}
	versioned.Close()
	if _, err := versioned.Load(context.Background(), artifactID); !errors.Is(err, store.ErrPoolClosed) {
		t.Fatalf("load after closing a used store: %v, want store.ErrPoolClosed", err)
	}
}

// A store's close refuses a load and an append from the moment it begins, also while the close of
// its compaction pool waits for a compaction's held connection: the rooms pool and the
// room-appends pool, the one an append asks first (appendRoomTx), take no new work that the close
// would then wait for.
func TestAStoresCloseRefusesALoadAndAnAppendWhileACompactionHoldsIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	versioned := testVersioned(t, database)
	compaction, err := versioned.pools.compaction.Open()
	if err != nil {
		t.Fatal(err)
	}
	held, err := compaction.Acquire(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(held.Release)
	testcleanup.Add(t, release)
	closed := make(chan struct{})
	go func() {
		versioned.Close()
		close(closed)
	}()
	// A load asked for as the close begins can open the rooms pool just before and meet its close at
	// the acquire, which refuses it with an error of the pool's own; the next load is refused at the
	// open (store.ErrPoolClosed).
	var last error
	testcleanup.Add(t, func() {
		if t.Failed() {
			t.Logf("the last load asked for answered %v", last)
		}
	})
	testwait.Eventually(t, "a load refused with store.ErrPoolClosed while the compaction pool's close waits", func() bool {
		_, last = versioned.Load(context.Background(), artifactID)
		return errors.Is(last, store.ErrPoolClosed)
	})
	if _, err := versioned.pools.roomAppends.Open(); !errors.Is(err, store.ErrPoolClosed) {
		t.Errorf("an append's pool asked for while the compaction pool's close waits: %v, want store.ErrPoolClosed", err)
	}
	select {
	case <-closed:
		t.Fatal("the store's close returned while a compaction still held its connection")
	default:
	}
	release()
	testwait.Receive(t, "the store's close once the compaction's connection is released", closed)
}

// testVersioned is NewPgVersioned(database) for a test: the store's document pools close once t
// and its subtests end, before database's own pool closes (storetest.Open's cleanup runs after
// this one), so a test that reads or writes through a store it built leaves no connection open
// for its database's drop to wait on. A test that reads in a loop builds one before the loop.
func testVersioned(t testing.TB, database *store.Store) *PgVersioned {
	t.Helper()
	versioned := NewPgVersioned(database)
	testcleanup.Add(t, versioned.Close)
	return versioned
}
