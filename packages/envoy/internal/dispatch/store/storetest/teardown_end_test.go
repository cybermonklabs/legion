package storetest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// teardownEndChildEnv selects TestTheTeardownEndsAtItsBoundChild in a child of this test binary.
const teardownEndChildEnv = "STORETEST_TEARDOWN_END_CHILD"

// teardownEndChildTimeout is the child's -timeout. Its connect end (testdb.ConnectEnd) is 30 s
// into its run, the time its OpenFrom has before that end, as the past-end row's first statement
// has; its teardown's bound is testdb.TeardownGrace past the -timeout, counted from the start of
// its tests (testdb.TeardownDeadline).
const teardownEndChildTimeout = 60 * time.Second

// teardownEndTemplate is the line in which the child names the template it made, whose run is the
// child's: the row drops the child's databases, and only those, whatever the child's Run did.
var teardownEndTemplate = regexp.MustCompile(`the child made the template (dispatch_template_run_[0-9a-f]{16}_[0-9a-f]{16})`)

// teardownEndBound is the line in which the child's Run names a database whose drop was still
// waiting at the teardown's bound, with Run's own record of when that bound came: how long after
// the child's tests began (awaitDrops).
var teardownEndBound = regexp.MustCompile(`storetest: drop database (\S+): still waiting at the teardown's bound, (\S+) after the tests began`)

// TestTheTeardownEndsAtItsBoundWhileADropIsUnanswered: a drop whose statement the server never
// answers held Run, and with it the test binary, until cmd/go's kill ("ran too long", naming no
// drop and no database), or for ever under -timeout 0. The child, under -timeout 60s, opens a
// store cloned from a template of its own (OpenFrom) through a relay that lets every login through
// and holds back each drop's statement (holdDrops): the clone's drop, which its test's cleanup
// starts, and the template's, which Run starts once the tests return. Run must then end at its
// bound, testdb.TeardownGrace past the child's -timeout, with a line naming each of the two
// databases, and exit with its tests' code. When the bound came is Run's own record, the time its
// lines say it came after the child's tests began, not a span this row measures. A Run whose wait
// for the drops has no bound never ends: this row's wait for the child, on the shared wait's
// context, gives up where every shared wait of the binary does, kills the child and fails by name.
// A Run that starts the template's drop only after the clones' drops have ended never sends it
// once a clone's drop reaches the bound, and leaves the template unnamed: the relay then holds no
// template's drop, and the row fails by name. The row fails, too, where Run's lines say its bound
// came before TeardownGrace past the child's -timeout. The child skips, and this row on its skip,
// where its OpenFrom failed on a wait its connect end bounds that ran out (pastEndWait), too slow
// for the row to say anything.
//
// Once the child has ended, any binary's sweep may drop the databases it left. The row drops them
// itself, on the server directly, passing over each that is already gone (dropDatabases), and
// reads only the child's: the drops of the child's run that the relay held, and the template the
// child names, never another statement the relay held. On Linux, where storetest reads run
// records (runs_linux.go), a sweep in this process of the child's records, in a TMPDIR of the
// row's own, drops them first, and the row's drops must still pass.
//
// It waits about 90 s, to the child's bound, and only on its child, so it runs beside this
// package's other rows that only wait on a child (t.Parallel), which Go starts once the package's
// serial rows have run; each CI target that runs it, storetest_test (the race build) and
// storetest_alone_test, then spends those 90 s once, not after the others.
//
// It needs no superuser, only a server it reaches over TCP without TLS, since the relay reads the
// protocol's messages: it skips, by name, where DISPATCH_TEST_DATABASE_URL does not say
// sslmode=disable or names no host of its own, as CI's and the build cluster's both do.
func TestTheTeardownEndsAtItsBoundWhileADropIsUnanswered(t *testing.T) {
	if os.Getenv(teardownEndChildEnv) != "" {
		t.Skip("this is the child's binary")
	}
	t.Parallel()
	ready(t)
	upstream, why := plainServerAddress(shared.server)
	if why != "" {
		t.Skip(why)
	}
	relay := holdDrops(t, upstream)
	server := shared.server
	server.Host = relay.address()
	direct := openPostgresConn(t)
	temp := t.TempDir()
	var output bytes.Buffer
	var left []string
	testcleanup.Add(t, func() { dropDatabases(t, direct, left...) })

	bound := teardownEndChildTimeout + testdb.TeardownGrace
	ctx := testwait.Context(t)
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTheTeardownEndsAtItsBoundChild$", "-test.timeout="+teardownEndChildTimeout.String(), "-test.v")
	child.Env = append(os.Environ(), DatabaseURLEnv+"="+server.String(), teardownEndChildEnv+"=1", "TMPDIR="+temp)
	child.Stdout, child.Stderr = &output, &output
	err := child.Run()
	for _, hold := range relay.holds() {
		t.Logf("the relay held %s", hold)
	}
	if ctx.Err() != nil {
		t.Fatalf("the child was still running where this test's waits give up, so it was killed: Run waits for a drop the server never answers with no bound:\n%s", &output)
	}
	if err != nil {
		t.Fatalf("the child exited %v: Run did not end at its bound with its tests' code:\n%s", err, &output)
	}
	if strings.Contains(output.String(), "--- SKIP: TestTheTeardownEndsAtItsBoundChild (") {
		t.Skipf("the child skipped, so this machine was too slow for the row to say anything:\n%s", &output)
	}
	if !strings.Contains(output.String(), "--- PASS: TestTheTeardownEndsAtItsBoundChild (") {
		t.Fatalf("the child's row did not pass, so it made no database to drop:\n%s", &output)
	}
	match := teardownEndTemplate.FindStringSubmatch(output.String())
	if match == nil {
		t.Fatalf("the child named no template it made:\n%s", &output)
	}
	run := runOf(t, match[1])
	left = append(left, match[1])
	var clones, templateDrops []string
	for _, statement := range relay.heldStatements() {
		name, ok := strings.CutPrefix(statement, "drop database ")
		if found := runName.FindStringSubmatch(name); !ok || found == nil || found[1] != run {
			continue
		}
		if strings.HasPrefix(name, "dispatch_test_") {
			clones = append(clones, name)
		} else {
			templateDrops = append(templateDrops, name)
		}
	}
	left = append(left, clones...)
	if len(clones) == 0 {
		t.Fatalf("the relay held no clone's drop, so nothing kept the child's teardown waiting and this run proves nothing:\n%s", &output)
	}
	if len(templateDrops) == 0 {
		t.Fatalf("the relay held no template's drop: Run sent none by its bound, so the template stays on the server, named by no line:\n%s", &output)
	}
	came := map[string]string{}
	for _, match := range teardownEndBound.FindAllStringSubmatch(output.String(), -1) {
		came[match[1]] = match[2]
	}
	named := append(clones, templateDrops...)
	for _, name := range named {
		after, ok := came[name]
		if !ok {
			t.Fatalf("the child ended without the line %q, so its teardown did not end at its bound naming that database:\n%s", "storetest: drop database "+name+": still waiting at the teardown's bound", &output)
		}
		at, err := time.ParseDuration(after)
		if err != nil {
			t.Fatalf("Run names %s at its teardown's bound %q after the child's tests began, which does not read as a duration:\n%s", name, after, &output)
		}
		if at < bound {
			t.Fatalf("Run names %s at its teardown's bound %s after the child's tests began, before that bound, %s in (testdb.TeardownGrace past the child's -timeout): its wait for the drops ended early:\n%s", name, at, bound, &output)
		}
	}
	t.Logf("the child's Run named %s at its teardown's bound, which its lines say came %s after its tests began (the bound: %s)", strings.Join(named, " and "), came[named[0]], bound)
	if runtime.GOOS != "linux" {
		return
	}
	var swept bytes.Buffer
	sweepOrphans(context.Background(), direct, filepath.Join(temp, "storetest-runs-"+strconv.Itoa(os.Geteuid())), "", &swept)
	for _, name := range named {
		if databaseExists(t, direct, name) {
			t.Fatalf("a sweep of the ended child's records kept %s:\n%s", name, &swept)
		}
	}
}

// TestTheTeardownEndsAtItsBoundChild is the child of
// TestTheTeardownEndsAtItsBoundWhileADropIsUnanswered. It runs only when the parent re-executes
// this binary, with DISPATCH_TEST_DATABASE_URL naming the parent's relay.
func TestTheTeardownEndsAtItsBoundChild(t *testing.T) {
	if os.Getenv(teardownEndChildEnv) == "" {
		t.Skip(teardownEndChildEnv + " is not set: this test is the child of TestTheTeardownEndsAtItsBoundWhileADropIsUnanswered")
	}
	ready(t)
	_, bounded := testdb.ConnectEnd(t)
	if !bounded {
		t.Fatal("the child runs with no -test.timeout, so its teardown has no bound")
	}
	const key = "teardown-end"
	failure := fatalOf(t, func(t testing.TB) { OpenFrom(t, key, func(string) error { return nil }) })
	templates.Lock()
	if entry := templates.byKey[key]; entry != nil && entry.name != "" {
		t.Logf("the child made the template %s", entry.name)
	}
	templates.Unlock()
	stepRan(t, "the child's OpenFrom", failure)
}

// plainServerAddress is the host and port the relay dials for server, or why the row cannot use
// it: a server reached by TLS, whose messages the relay cannot read, or one the URL does not name
// by its host and port alone.
func plainServerAddress(server url.URL) (string, string) {
	query := server.Query()
	if query.Get("sslmode") != "disable" {
		return "", DatabaseURLEnv + " does not say sslmode=disable, and the relay reads the protocol's messages, which TLS hides"
	}
	if server.Hostname() == "" || query.Has("host") || query.Has("hostaddr") || query.Has("port") {
		return "", DatabaseURLEnv + " does not name its server by the URL's host and port alone"
	}
	port := server.Port()
	if port == "" {
		port = "5432"
	}
	return net.JoinHostPort(server.Hostname(), port), ""
}

// dropRelay is a TCP relay between a child's admin pool and the Postgres server. It passes every
// byte the server sends, and every message a client sends but one: a simple-protocol query (a Q
// message) whose statement begins "drop database". That message it records and never sends on,
// and it sends the server nothing more of that connection, which stays open both ways. So a drop's
// login is answered, and its statement never reaches the server.
type dropRelay struct {
	*statementRelay
	mu sync.Mutex
	// statements are the statements the relay held, and at when it held each.
	statements []string
	at         []time.Time
}

// holdDrops starts a dropRelay to upstream on a loopback listener (testport.ListenLoopback), and
// closes it and every connection it made when t ends.
func holdDrops(t *testing.T, upstream string) *dropRelay {
	t.Helper()
	relay := &dropRelay{}
	relay.statementRelay = startStatementRelay(t, upstream, "the relay", func(statement string) bool {
		if !strings.HasPrefix(statement, "drop database ") {
			return false
		}
		relay.mu.Lock()
		relay.statements = append(relay.statements, statement)
		relay.at = append(relay.at, time.Now())
		relay.mu.Unlock()
		return true
	})
	testcleanup.Add(t, relay.close)
	return relay
}

// holds says each statement the relay held and when, in the order it held them.
func (r *dropRelay) holds() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	holds := make([]string, len(r.statements))
	for i, statement := range r.statements {
		holds[i] = fmt.Sprintf("%q from %s", statement, r.at[i].UTC().Format(time.RFC3339Nano))
	}
	return holds
}

// heldStatements is each statement the relay held, in the order it held them.
func (r *dropRelay) heldStatements() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.statements)
}

// statementRelay forwards PostgreSQL wire messages, asking statement about each simple-protocol
// query. A true answer holds that message and stops reading the client without closing either
// connection; a false answer forwards it. The callback may block before answering.
type statementRelay struct {
	listener  net.Listener
	statement func(string) bool
	mu        sync.Mutex
	conns     []net.Conn
	closed    bool
}

func startStatementRelay(t *testing.T, upstream, what string, statement func(string) bool) *statementRelay {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for %s: %v", what, err)
	}
	r := &statementRelay{listener: listener, statement: statement}
	go r.serve(upstream)
	return r
}

func (r *statementRelay) address() string { return r.listener.Addr().String() }

// track keeps conn for close, and answers false, closing conn, once the relay is closed.
func (r *statementRelay) track(conn net.Conn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		_ = conn.Close()
		return false
	}
	r.conns = append(r.conns, conn)
	return true
}

func (r *statementRelay) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	_ = r.listener.Close()
	for _, conn := range r.conns {
		_ = conn.Close()
	}
}

func (r *statementRelay) serve(upstream string) {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		go r.relay(client, upstream)
	}
}

// relay carries one client connection to upstream: the server's bytes back as they come, and the
// client's messages on (pass) until the callback holds one.
func (r *statementRelay) relay(client net.Conn, upstream string) {
	if !r.track(client) {
		return
	}
	server, err := net.DialTimeout("tcp", upstream, 10*time.Second)
	if err != nil {
		_ = client.Close()
		return
	}
	if !r.track(server) {
		return
	}
	go func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	}()
	if !r.pass(bufio.NewReader(client), server) {
		_ = server.Close()
	}
}

// pass sends the server each message the client sends: the startup message, which has no type
// byte, then typed messages (a type byte and a length that counts itself). It answers true, leaving
// both connections open, once the callback holds a statement, and false once the client's side ends.
func (r *statementRelay) pass(client *bufio.Reader, server net.Conn) bool {
	length, startup, err := readMessage(client)
	if err != nil {
		return false
	}
	if _, err := server.Write(append(length[:], startup...)); err != nil {
		return false
	}
	for {
		kind, err := client.ReadByte()
		if err != nil {
			return false
		}
		length, body, err := readMessage(client)
		if err != nil {
			return false
		}
		if kind == 'Q' && r.statement(string(bytes.TrimRight(body, "\x00"))) {
			return true
		}
		if _, err := server.Write(append(append([]byte{kind}, length[:]...), body...)); err != nil {
			return false
		}
	}
}

// readMessage reads a message's length, which counts itself, and the body that follows it.
func readMessage(client *bufio.Reader) ([4]byte, []byte, error) {
	var length [4]byte
	if _, err := io.ReadFull(client, length[:]); err != nil {
		return length, nil, err
	}
	size := binary.BigEndian.Uint32(length[:])
	if size < 4 {
		return length, nil, fmt.Errorf("a message length of %d, shorter than the length itself", size)
	}
	body := make([]byte, size-4)
	_, err := io.ReadFull(client, body)
	return length, body, err
}
