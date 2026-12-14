//go:build wirecapture

package wirecapture

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// The environment the capture reads: the directories wire-capture.sh builds each commit's programs
// into, and the directory every file of the capture is written to.
const (
	baseBinsVariable    = "WIRE_CAPTURE_BASE_BINS"
	headBinsVariable    = "WIRE_CAPTURE_HEAD_BINS"
	baseCommitVariable  = "WIRE_CAPTURE_BASE_COMMIT"
	headCommitVariable  = "WIRE_CAPTURE_HEAD_COMMIT"
	runVariable         = "WIRE_CAPTURE_RUN"
	cursorProofVariable = "WIRE_CAPTURE_CURSOR_PROOF"
	outVariable         = "WIRE_CAPTURE_OUT"
	postgresVariable    = "LEGION_TEST_PG_DSN"
)

// The bounds of the capture's waits: a program's start (Dispatch migrates a fresh database first),
// a step's effect (a hand-back's redelivery comes 10 s after it, and the listener reads the
// deployed subjects every 60 s), and a program's drain after SIGTERM.
const (
	startBound = 3 * time.Minute
	stepBound  = 2 * time.Minute
	stopBound  = 90 * time.Second
	pollEvery  = 100 * time.Millisecond
)

// The subjects and payloads the capture's waits read off the programs' records.
const (
	serverStartedSubject = "notifications.dispatch.server.started"
	dispatchSubjects     = "notifications.dispatch."
	githubSubjects       = "notifications.github."
	agentSubjects        = "notifications.agent."
	roleSubjects         = "notifications.role."
	exceptionSubjects    = "notifications.envoy.exceptions."
	takeoverSubjects     = "notifications.envoy.takeover."
	acknowledged         = "+ACK"
	handedBack           = "-NAK"
	// narrowedMark is the token a hub move's quiesce writes into the subjects it narrows
	// (bustest.NarrowedAsTheQuiesce), which an answer naming the narrowed subjects holds.
	narrowedMark = "__envoy_move_frozen"
	// notSentPrefix opens the listener's answer to a send the bus refused before it sent anything
	// (contracts.MessageNotSentPrefix), and maybeStored is the code of an answer whose message the
	// stream may hold (listenerwire.CodeMaybeStored).
	notSentPrefix = "envoy: the message was not sent"
	maybeStored   = "maybe_stored"
)

// Both restart paths begin from the same stopped NATS store and PostgreSQL database. A restart
// that the base itself makes (including re-creating an intake durable) is therefore measured
// rather than guessed. Raw transcripts and raw snapshots remain available when comparison fails.
func TestWireCapture(t *testing.T) {
	out := outDir(t)
	base := programsIn(t, os.Getenv(baseBinsVariable), baseBinsVariable)
	head := programsIn(t, os.Getenv(headBinsVariable), headBinsVariable)
	if base.catchup != "" && head.catchup == "" {
		t.Fatalf("%s holds %s and %s does not: the head must run what the baseline carries", baseBinsVariable, catchupProgram, headBinsVariable)
	}
	headCommit := os.Getenv(headCommitVariable)
	baseCommit := os.Getenv(baseCommitVariable)
	if headCommit == "" || baseCommit == "" {
		t.Fatalf("%s and %s must name the compared commits: run scripts/wire-capture.sh", baseCommitVariable, headCommitVariable)
	}
	proof := readCursorProof(t)
	fixture, deltas := readInputs(t), readDeltas(t)

	first := newStore(t, "S1", fixture, base.catchup != "", restartsAfterBase)
	baseCursorBefore := cursorStatistics(t, first, false)
	baseRun := startStack(t, "base", base, first, fixture, out)
	baseRun.run(t)
	x0 := first.snapshot(t)
	writeFile(t, out, "x0.json", x0)
	baseCapture := baseRun.stop(t)
	baseCapture.KeptExpiryCursor = cursorWindow(proof, baseCommit, proof.Base, baseCursorBefore, cursorStatistics(t, first, true))
	baseCapture.StoredMessages = storedMessages(t, first)
	writeFile(t, out, "base.raw.json", baseCapture)

	copy := first.copy(t, "S1b", fixture)
	reference := startStack(t, "base-restart", base, copy, fixture, out)
	reference.startPoint(t)
	referenceCapture := reference.capture(t)
	xb := reference.restartSnapshot(t)
	writeFile(t, out, "xb.json", xb)
	writeFile(t, out, "base-restart.raw.json", referenceCapture)
	writeFile(t, out, "base-restart.json", wirerecord.Normalize(referenceCapture))
	reference.stop(t)

	restart := startStack(t, "head-restart", head, first, fixture, out)
	restart.startPoint(t)
	restartCapture := restart.capture(t)
	x1 := restart.restartSnapshot(t)
	writeFile(t, out, "x1.json", x1)
	leaderReads, err := wirerecord.ReadStoredPast(testnats.Context(t), first.conn, xb.Envoy, x1.Envoy)
	if err != nil {
		t.Fatalf("read the messages S1 holds past xb: %v", err)
	}
	writeFile(t, out, "announcements.json", struct {
		HeadCommit string `json:"head_commit"`
		wirerecord.LeaderReads
	}{headCommit, leaderReads})
	writeFile(t, out, "restart.raw.json", restartCapture)
	writeFile(t, out, "restart.json", wirerecord.Normalize(restartCapture))
	restart.stop(t)

	second := newStore(t, "S2", fixture, base.catchup != "", 0)
	headCursorBefore := cursorStatistics(t, second, false)
	headRun := startStack(t, "head", head, second, fixture, out)
	headRun.run(t)
	headCapture := headRun.stop(t)
	headCapture.KeptExpiryCursor = cursorWindow(proof, headCommit, proof.Head, headCursorBefore, cursorStatistics(t, second, true))
	headCapture.StoredMessages = storedMessages(t, second)

	writeFile(t, out, "base.time-paths.json", wirerecord.StoredTimePaths(*baseCapture.StoredMessages))
	writeFile(t, out, "head.time-paths.json", wirerecord.StoredTimePaths(*headCapture.StoredMessages))
	starts := wirerecord.StoreStarts{HeadCommit: headCommit, Base: referenceCapture, Head: restartCapture, Stored: *baseCapture.StoredMessages, Reads: leaderReads}
	if err := checkRedeliveryFilters(baseCapture, headCapture); err != nil {
		writeFile(t, out, "head.raw.json", headCapture)
		t.Fatal(err)
	}
	verdict(t, out, baseCapture, headCapture, &storeReads{before: x0, reference: xb, after: x1, starts: starts}, deltas)
}

// The capture's comparison fails where no base program ran: the head's programs start and stop on
// a store of their own, and a base capture that recorded no program differs from their capture in
// each program. This is the kept check's missing-surface control: a comparison that passed here
// would pass a capture of nothing.
func TestWireCaptureFailsWithNoBaseline(t *testing.T) {
	head := programsIn(t, os.Getenv(headBinsVariable), headBinsVariable)
	fixture := readInputs(t)
	store := newStore(t, "S", fixture, head.catchup != "", 0)
	run := startStack(t, "head", head, store, fixture, t.TempDir())
	headCapture := run.stop(t)

	differences := differencesOf(wirerecord.Capture{Programs: map[string][]wirerecord.Operation{}}, headCapture, nil, wirerecord.Deltas{}, fixtureSelections(t))
	for _, program := range run.programs() {
		if !slices.ContainsFunc(differences, func(d wirerecord.Difference) bool {
			return d.Where == program && strings.Contains(d.What, "base capture holds no record")
		}) {
			t.Errorf("a capture with no base programs compared as %v, want %s named as a program the base did not record", differences, program)
		}
	}
}

// cursorProof is TestCursorCreationProof's output for this run: each compared commit's measured
// creation contribution and the migration text it was measured from.
type cursorProof struct {
	RunID string                    `json:"run_id"`
	Base  wirerecord.CursorCreation `json:"base"`
	Head  wirerecord.CursorCreation `json:"head"`
}

func readCursorProof(t *testing.T) cursorProof {
	t.Helper()
	run, path := os.Getenv(runVariable), os.Getenv(cursorProofVariable)
	if run == "" || path == "" {
		t.Fatalf("%s and %s must name this run and its cursor creation proof: run scripts/wire-capture.sh", runVariable, cursorProofVariable)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the cursor creation proof: %v", err)
	}
	var proof cursorProof
	if err := json.Unmarshal(data, &proof); err != nil {
		t.Fatalf("decode the cursor creation proof: %v", err)
	}
	if proof.RunID != run {
		t.Fatalf("the cursor creation proof is of run %q, not this run %q", proof.RunID, run)
	}
	return proof
}

// cursorStatistics reads the cursor statistics of s's Dispatch database. The final read of a
// window waits until every other client backend has exited, since a backend sends its counts as it
// exits rather than when its client closes.
func cursorStatistics(t *testing.T, s *store, final bool) wirerecord.CursorStatistics {
	t.Helper()
	ctx := testnats.Context(t)
	read := func() (wirerecord.CursorStatistics, bool) {
		statistics, err := wirerecord.ReadCursorStatistics(ctx, s.databaseURL)
		if err != nil {
			t.Fatalf("read the cursor statistics of %s: %v", s.name, err)
		}
		return statistics, !final || statistics.OtherBackends == 0
	}
	return testwait.Until(t, "every Dispatch backend of "+s.name+" to exit", read)
}

// cursorWindow is one Dispatch window's cursor evidence. Only a window that starts without the
// table, which its own commit's migration then creates, is given that commit's measured creation.
func cursorWindow(proof cursorProof, commit string, creation wirerecord.CursorCreation, before, after wirerecord.CursorStatistics) *wirerecord.CursorObservation {
	applied := int64(0)
	if contribution, err := creation.Contribution(proof.RunID, commit); err == nil && !before.Exists {
		applied = contribution
	}
	return &wirerecord.CursorObservation{RunID: proof.RunID, Commit: commit, Before: before, After: after, Creation: &creation, CreationApplied: applied}
}

// storedMessages reads every sequence s's ENVOY_NOTIFICATIONS retains once its programs stopped.
func storedMessages(t *testing.T, s *store) *wirerecord.LeaderReads {
	t.Helper()
	reads, err := wirerecord.ReadStoredMessages(testnats.Context(t), s.conn)
	if err != nil {
		t.Fatalf("read the stored messages of %s: %v", s.name, err)
	}
	return &reads
}

// programs are one commit's built programs; catchup is "" where the commit carries none.
type programs struct {
	listener, dispatch, natstail, catchup string
}

// programsIn reads the programs of dir, which the environment variable named variable gave, and
// fails t where dir is unset or lacks one of the programs every capture runs.
func programsIn(t *testing.T, dir, variable string) programs {
	t.Helper()
	if dir == "" {
		t.Fatalf("%s names no directory of built programs: run scripts/wire-capture.sh, which builds them", variable)
	}
	path := func(name string, required bool) string {
		binary := filepath.Join(dir, name)
		info, err := os.Stat(binary)
		switch {
		case err == nil && info.Mode()&0o111 != 0:
			return binary
		case required || err == nil:
			t.Fatalf("%s holds no runnable %s: %v", variable, name, err)
		}
		return ""
	}
	return programs{
		listener: path(listenerProgram, true),
		dispatch: path(dispatchProgram, true),
		natstail: path(natstailProgram, true),
		catchup:  path(catchupProgram, false),
	}
}

// outDir is WIRE_CAPTURE_OUT, made where it is not there.
func outDir(t *testing.T) string {
	t.Helper()
	out := os.Getenv(outVariable)
	if out == "" {
		t.Fatalf("%s names no directory to write the capture to", outVariable)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatalf("make %s: %v", out, err)
	}
	return out
}

// store is one store the programs run on: a NATS server whose one nkey user, the listener's, may
// publish to anything but the fixture's denied topic while a client with no credential is its
// admin, a Dispatch database, the capture's own connection to the server, which no proxy records,
// and, where the capture runs the catch-up service, a catch-up cluster with its stores. restarts
// are the stacks that start again on its state after its first stack stops, and redeliveryLease
// the webhook-redelivery lease period its first stack's Dispatch swept in, which each of them must
// boot in (bootsInRedeliveryLease).
type store struct {
	name            string
	url             string
	listenerSeed    string
	databaseURL     string
	conn            *natsgo.Conn
	catchup         *testnats.CatchupCluster
	server          *testnats.Server
	config          string
	restarts        int
	redeliveryLease time.Time
}

// newStore makes a fresh store, with a session stand-in on its server and a catch-up cluster where
// withCatchup is set, on whose state restarts stacks start again after its first.
func newStore(t *testing.T, name string, fixture inputs, withCatchup bool, restarts int) *store {
	t.Helper()
	admin := os.Getenv(postgresVariable)
	if admin == "" {
		t.Fatalf("%s names no PostgreSQL server for envoy-dispatch's database", postgresVariable)
	}
	seed, public := testnats.User(t)
	_, adminUser := testnats.User(t)
	config := fmt.Sprintf("jetstream {}\nauthorization {\n users = [{nkey: %q, permissions: {publish: {deny: [%q]}}}, {nkey: %q}]\n}\nno_auth_user: %q\n",
		public, fixture.stepOf(t, "publish_denied").Topic, adminUser, adminUser)
	server, url := testnats.StartConfig(t, config, []string{"-js"}, true)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on %s: %v", name, err)
	}
	ctx := testnats.Context(t)
	for _, bucket := range bus.CopiedBuckets() {
		if _, err := bus.CreateCopiedBucket(ctx, conn, js, bucket, 1); err != nil {
			t.Fatalf("provision %s with the bucket %s: %v", name, bucket, err)
		}
	}
	s := &store{
		name:         name,
		url:          url,
		listenerSeed: seed,
		databaseURL:  testdb.DatabaseOn(t, admin, "", "wire_capture"),
		conn:         conn,
		server:       server,
		config:       config,
		restarts:     restarts,
	}
	s.standIn(t)
	if withCatchup {
		// The cluster's response threshold is the program's own default (listenerwire's), since the
		// capture sets no ENVOY_CATCHUP_RESPONSE_THRESHOLD of its own.
		s.catchup = testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{
			ResponseThreshold: time.Duration(listenerwire.CatchupResponseThresholdDefaultMs) * time.Millisecond,
			SessionIDs:        []string{fixture.Catchup.Session},
			DaemonTokens:      []string{fixture.Catchup.DaemonToken},
		})
		catchuptest.CreateStores(t, s.catchup)
	}
	return s
}

// standIn answers for every registered session on its relay subject, as a plugin does: the
// listener's connection probe with done, and each frame of the session's consumer with received
// and then done.
func (s *store) standIn(t *testing.T) {
	t.Helper()
	_, err := s.conn.Subscribe("notifications.envoy.deliver.>", func(msg *natsgo.Msg) {
		if msg.Reply == "" {
			return
		}
		if msg.Header.Get("Envoy-Probe") == "1" {
			_ = msg.Respond([]byte("done"))
			return
		}
		_ = msg.Respond([]byte("received"))
		_ = msg.Respond([]byte("done"))
	})
	if err != nil {
		t.Fatalf("subscribe the session stand-in on %s: %v", s.name, err)
	}
}

// storeReads holds the original store and its two restarts from the same stopped-store state, with
// the records of the two starts CompareStore reads beside them.
type storeReads struct {
	before, reference, after storeRead
	starts                   wirerecord.StoreStarts
}

// storeRead is one read of a store: the programs' server, and the catch-up cluster's store account
// where the capture runs the catch-up service.
type storeRead struct {
	Envoy   wirerecord.StoreSnapshot  `json:"envoy"`
	Catchup *wirerecord.StoreSnapshot `json:"catchup,omitempty"`
}

func (s *store) snapshot(t *testing.T) storeRead {
	t.Helper()
	read := storeRead{Envoy: settledSnapshot(t, s.name, s.conn)}
	if s.catchup != nil {
		catchupRead := settledSnapshot(t, "the catch-up cluster of "+s.name, s.catchup.Connect(t, 0, s.catchup.Operator))
		read.Catchup = &catchupRead
	}
	return read
}

// settledSnapshot reads the store conn reaches once its durables count every stored message they
// take (wirerecord.AwaitPendingCounted), or once that wait's bound has passed.
func settledSnapshot(t *testing.T, name string, conn *natsgo.Conn) wirerecord.StoreSnapshot {
	t.Helper()
	ctx := testnats.Context(t)
	short, err := wirerecord.AwaitPendingCounted(ctx, conn)
	if err != nil {
		t.Fatalf("read the durables' pending counts of %s: %v", name, err)
	}
	if len(short) != 0 {
		t.Logf("%s: pending counts still short when the wait ended: %v", name, short)
	}
	read, err := wirerecord.Snapshot(ctx, conn)
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return read
}

// stack is one commit's programs running on a store, each reaching NATS through a proxy that
// records it as its own, the listener's adding listenerRoundTrip to each round trip.
type stack struct {
	label    string
	bins     programs
	store    *store
	fixture  inputs
	out      string
	recorder *wirerecord.Recorder
	sweep    keptSweepEvidence

	listenerProxy, dispatchProxy, natstailProxy *testnats.Proxy
	listenerURL, dispatchURL                    string
	processes                                   []*process
	// delivered are the GitHub delivery ids the stack has sent, so a second send is a redelivery.
	delivered map[string]bool
}

// process is a program the stack started, with the file its output is written to once it stops.
type process struct {
	name string
	*cmdtest.Process
	log string
}

// The listener's scheduler is private to its main package. Use its hostname seed and
// phase formula here so alignment changes no production setting or clock.
func keptSweepPhase(host string) time.Duration {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(host + " kept role sweep"))
	return time.Duration(hash.Sum64() % uint64(keptSweepInterval))
}

// startStack starts bins on s, the listener first, since it makes the stream, then Dispatch, then
// the catch-up service where bins holds it, and returns once each serves. The first stack on s is
// planned so that it and s's restarts boot Dispatch in one webhook-redelivery lease period, and a
// restart planned outside that period is an invalid fixture.
func startStack(t *testing.T, label string, bins programs, s *store, fixture inputs, out string) *stack {
	t.Helper()
	host, err := os.Hostname()
	if err != nil || host == "" {
		t.Fatalf("INVALID FIXTURE: cannot determine the listener's kept-role sweep phase: hostname %q, %v", host, err)
	}
	first := s.redeliveryLease.IsZero()
	restarts := 0
	if first {
		restarts = s.restarts
	}
	sweep := keptSweepEvidence{Metric: keptSweepMetric, Alignment: planSweepAlignment(time.Now(), keptSweepPhase(host), restarts), ListenerRoundTrip: listenerRoundTrip}
	phaseFile := label + "-" + s.name + ".phase.json"
	writeFile(t, out, phaseFile, sweep)
	if first {
		s.redeliveryLease = sweep.Alignment.RedeliveryLease
	} else {
		err = bootsInRedeliveryLease(sweep.Alignment.StartAt, s.redeliveryLease)
	}
	if err == nil {
		err = sweep.Alignment.wait(testnats.Context(t))
	}
	if err != nil {
		sweep.Invalid = append(sweep.Invalid, err.Error())
	}
	writeFile(t, out, phaseFile, sweep)
	if err != nil {
		t.Fatalf("INVALID FIXTURE: align %s before recording or starting programs: %v", label, err)
	}
	recorder := wirerecord.NewRecorder()
	recorder.Step("startup")
	sweep.Alignment.RecordingAt = time.Now()
	st := &stack{
		label:         label,
		bins:          bins,
		store:         s,
		fixture:       fixture,
		out:           out,
		recorder:      recorder,
		sweep:         sweep,
		listenerProxy: testnats.StartProxy(t, s.url, recorder.Record(listenerProgram), testnats.ProxyLatency(sweep.ListenerRoundTrip)),
		dispatchProxy: testnats.StartProxy(t, s.url, recorder.Record(dispatchProgram)),
		natstailProxy: testnats.StartProxy(t, s.url, recorder.Record(natstailProgram)),
		delivered:     map[string]bool{},
	}
	t.Cleanup(st.writeLogs)
	st.startListener(t)
	st.startDispatch(t)
	if bins.catchup != "" {
		st.startCatchup(t)
	}
	st.checkSweep(t, "startup", 0)
	st.checkSessionWindows(t)
	return st
}

// programs are the names of the programs the stack records.
func (st *stack) programs() []string {
	names := []string{listenerProgram, dispatchProgram, natstailProgram}
	if st.bins.catchup != "" {
		names = append(names, catchupProgram)
	}
	return names
}

// environment is the environment of a program of the stack whose home is home: nothing of the
// capture's own but PATH, so no setting or configuration of the machine reaches it, then extra.
func environment(home string, extra ...string) []string {
	return append([]string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"XDG_CONFIG_HOME=" + home,
		"XDG_DATA_HOME=" + home,
		"XDG_STATE_HOME=" + home,
		"XDG_CACHE_HOME=" + home,
		"TMPDIR=" + home,
	}, extra...)
}

// start starts cmd as the stack's program name, whose output goes to its log once it stops.
func (st *stack) start(t *testing.T, name string, cmd *exec.Cmd) *process {
	t.Helper()
	p := &process{
		name:    name,
		Process: cmdtest.Start(t, st.label+" "+name, cmd),
		log:     filepath.Join(st.out, st.label+"-"+st.store.name+"-"+name+".log"),
	}
	st.processes = append(st.processes, p)
	return p
}

// exited reports whether p has exited.
func (p *process) exited() bool {
	select {
	case <-p.Exited:
		return true
	default:
		return false
	}
}

func (st *stack) startListener(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	cmd := exec.Command(st.bins.listener)
	cmd.Dir = home
	cmd.Env = environment(home,
		"PORT=0",
		"ENVOY_MACHINE_ID="+st.fixture.MachineID,
		"NATS_URLS="+st.listenerProxy.URL(),
		"NATS_NKEY_SEED="+st.store.listenerSeed,
		"ENVOY_WEBHOOKS=github",
		"ENVOY_GITHUB_WEBHOOK_SECRET="+st.fixture.WebhookSecret,
		// The listener refuses to take GitHub webhooks without a verdict App; 2 is an App no
		// fixture names, as scripts/e2e-local.sh gives it.
		"ENVOY_VERDICT_APP_ID=2",
		"ENVOY_SESSION_REAP_INTERVAL=1h",
		sessionWindowSettings[0],
		sessionWindowSettings[1],
	)
	listener := st.start(t, listenerProgram, cmd)
	var addr string
	await(t, startBound, "the listener to log the address it listens on", func() (string, bool) {
		output := listener.Output.String()
		if listener.exited() {
			t.Fatalf("the %s listener exited before it listened:\n%s", st.label, output)
		}
		addr = listeningAddress(output)
		return "no listening line yet", addr != ""
	})
	st.listenerURL = "http://" + addr
	await(t, startBound, "the listener to answer /healthz healthy", func() (string, bool) {
		status, body, err := request(http.MethodGet, st.listenerURL+"/healthz", nil, nil)
		return fmt.Sprintf("%d %s %v", status, body, err), err == nil && status == http.StatusOK && strings.Contains(string(body), `"status":"healthy"`)
	})
}

func (st *stack) checkSweep(t *testing.T, boundary string, step int) {
	t.Helper()
	status, body, err := request(http.MethodGet, st.listenerURL+"/metrics", nil, nil)
	if err == nil && status != http.StatusOK {
		err = fmt.Errorf("GET /metrics answered %d: %s", status, body)
	}
	var passes int64
	var sample string
	if err == nil {
		passes, sample, err = sweepCounter(string(body))
	}
	if err != nil {
		st.invalidFixture(t, "read %s at step %d %s: %v", keptSweepMetric, step, boundary, err)
	}
	err = st.sweep.observe(keptSweepReading{At: time.Now(), Step: step, Boundary: boundary, Passes: passes, Sample: sample})
	writeFile(t, st.out, st.label+"-"+st.store.name+".phase.json", st.sweep)
	if err != nil {
		t.Fatal(err)
	}
}

// checkSessionWindows writes what each program shows of its session windows beside the stack's
// other evidence, and refuses the run unless both run with sessionWindowSettings.
func (st *stack) checkSessionWindows(t *testing.T) {
	t.Helper()
	var listener, dispatch *process
	for _, p := range st.processes {
		switch p.name {
		case listenerProgram:
			listener = p
		case dispatchProgram:
			dispatch = p
		}
	}
	await(t, startBound, "the listener to log its session windows", func() (string, bool) {
		return "no live_window line yet", strings.Contains(listener.Output.String(), `"live_window"`)
	})
	environ, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", dispatch.Cmd.Process.Pid))
	windows := readSessionWindows(listener.Output.String(), environ, dispatch.Output.String())
	if err != nil {
		windows.Invalid = append(windows.Invalid, fmt.Sprintf("read envoy-dispatch's environment: %v", err))
	}
	writeFile(t, st.out, st.label+"-"+st.store.name+".session-windows.json", windows)
	if len(windows.Invalid) != 0 {
		st.invalidFixture(t, "session windows: %s", strings.Join(windows.Invalid, "; "))
	}
}

func (st *stack) invalidFixture(t *testing.T, format string, args ...any) {
	t.Helper()
	message := "INVALID FIXTURE: " + fmt.Sprintf(format, args...)
	st.sweep.Invalid = append(st.sweep.Invalid, message)
	st.writeLogs()
	t.Fatal(message)
}

// listeningAddress is the address the listener's "envoy-listener listening" line names in output,
// its JSON log, or "".
func listeningAddress(output string) string {
	for line := range strings.SplitSeq(output, "\n") {
		var record struct {
			Msg  string `json:"msg"`
			Addr string `json:"addr"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Msg == "envoy-listener listening" && record.Addr != "" {
			return record.Addr
		}
	}
	return ""
}

// startDispatch starts envoy-dispatch with a GitHub App of the capture's own (appKey) whose GitHub
// is the capture's stand-in (fakeGitHub): without an App key Dispatch leaves its delivery intakes
// idle, and those are the intake the fixture's intake steps drive.
func (st *stack) startDispatch(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(st.bins.dispatch)
	cmd.Dir = home
	cmd.Env = environment(home,
		"DATABASE_URL="+st.store.databaseURL,
		"NATS_URLS="+st.dispatchProxy.URL(),
		"DISPATCH_AGENT_TOKEN="+st.fixture.DispatchToken,
		"DISPATCH_IDENTITY=header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1",
		"DISPATCH_PORT="+strconv.Itoa(held.Port),
		"DISPATCH_WEB_DIST="+home,
		"DISPATCH_APP_CLIENT_ID=Iv1.wire-capture",
		"DISPATCH_APP_ID=1",
		"DISPATCH_APP_PEM_B64="+appKey(t),
		"DISPATCH_GITHUB_API_BASE="+fakeGitHub(t),
		"DISPATCH_TEST_HOOKS=1",
		"DISPATCH_TEST_REDELIVERY_INTERVAL="+redeliveryInterval.String(),
		sessionWindowSettings[0],
		sessionWindowSettings[1],
	)
	held.Pass(cmd, "DISPATCH_LISTEN_FD")
	dispatch := st.start(t, dispatchProgram, cmd)
	st.dispatchURL = "http://" + held.Addr
	listening := `msg="dispatch: listening" addr=` + held.Addr
	await(t, startBound, "envoy-dispatch to serve and answer /healthz", func() (string, bool) {
		output := dispatch.Output.String()
		if dispatch.exited() {
			t.Fatalf("the %s envoy-dispatch exited before it served:\n%s", st.label, output)
		}
		if !strings.Contains(output, listening) {
			return "no listening line yet", false
		}
		status, body, err := request(http.MethodGet, st.dispatchURL+"/healthz", nil, nil)
		return fmt.Sprintf("%d %s %v", status, body, err), err == nil && status == http.StatusOK
	})
}

func (st *stack) startCatchup(t *testing.T) {
	t.Helper()
	cluster := st.store.catchup
	proxy := testnats.StartProxy(t, cluster.Servers[0].URL(), st.recorder.Record(catchupProgram))
	home := t.TempDir()
	seedFile := func(name, seed string) string {
		path := filepath.Join(home, name)
		if err := os.WriteFile(path, []byte(seed+"\n"), 0o600); err != nil {
			t.Fatalf("write the %s seed file: %v", name, err)
		}
		return path
	}
	port := freePort(t)
	cmd := exec.Command(st.bins.catchup)
	cmd.Dir = home
	cmd.Env = environment(home,
		catchup.NATSURLsSetting+"="+proxy.URL(),
		catchup.AnswerCredentialsFileSetting+"="+seedFile("answer", cluster.Answerer.Seed),
		catchup.StoreCredentialsFileSetting+"="+seedFile("store", cluster.Storage.Seed),
		catchup.ContextCapSetting+"="+strconv.Itoa(catchuptest.ContextCap),
		// The admission of catchuptest.Environ, which refuses none of the fixture's writes; a
		// baseline built before the program read these settings ignores them.
		catchup.NotificationsSoftLimitSetting+"="+strconv.FormatUint(catchuptest.UnboundedSoftLimit, 10),
		catchup.ReadingAgeSetting+"="+time.Hour.String(),
		catchup.WriterBytesSetting+"="+strconv.FormatUint(catchuptest.UnboundedSoftLimit, 10),
		catchup.HealthPortSetting+"="+strconv.Itoa(port),
	)
	service := st.start(t, catchupProgram, cmd)
	ready := fmt.Sprintf("http://127.0.0.1:%d/readyz", port)
	await(t, startBound, "envoy-catchup to answer /readyz", func() (string, bool) {
		if service.exited() {
			t.Fatalf("the %s envoy-catchup exited before it was ready:\n%s", st.label, service.Output.String())
		}
		status, body, err := request(http.MethodGet, ready, nil, nil)
		return fmt.Sprintf("%d %s %v", status, body, err), err == nil && status == http.StatusOK
	})
}

// appPEM is the private key of the capture's GitHub App, made once for the whole run.
var appPEM = sync.OnceValues(func() (string, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})), nil
})

// appKey is the capture's GitHub App private key as PEM.
func appKey(t *testing.T) string {
	t.Helper()
	key, err := appPEM()
	if err != nil {
		t.Fatalf("make the GitHub App key: %v", err)
	}
	return key
}

// fakeGitHub is a GitHub of the capture's own for Dispatch's App, so no request reaches
// api.github.com: the App and its webhook deliveries, no installation, and 404 for any other read,
// which every reader of Dispatch takes as a read that found nothing or failed. A pull request's
// head is then written from its envelope alone, as Dispatch writes it when its commit messages
// cannot be read.
func fakeGitHub(t *testing.T) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app":
			_, _ = io.WriteString(w, `{"id":1,"slug":"wire-capture","name":"Wire capture","client_id":"Iv1.wire-capture"}`)
		case "/app/installations", "/app/hook/deliveries":
			_, _ = io.WriteString(w, `[]`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		}
	}})
}

// freePort is a loopback port no socket held when it was read, for a program that opens its port
// itself and takes no socket it inherits.
func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find a free port: %v", err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

// stop sends each program SIGTERM, the last started first, as a deploy stops it, and waits for its
// exit, killing one that outlives stopBound; it returns what the stack's proxies recorded. A fixture
// stack stops at fixtureStopAfter from its aligned start and must have recorded exactly
// roleClaimRereadsWanted re-reads of the role-claims bucket.
func (st *stack) stop(t *testing.T) wirerecord.Capture {
	t.Helper()
	if st.sweep.Fixture {
		st.sweep.FixedStopAt = st.sweep.Alignment.ReleasedAt.Add(fixtureStopAfter)
		if time.Now().After(st.sweep.FixedStopAt) {
			st.invalidFixture(t, "the steps ended at %s, after the fixed stop at %s", time.Now(), st.sweep.FixedStopAt)
		}
		select {
		case <-testnats.Context(t).Done():
			t.Fatalf("wait for the fixed stop at %s: %v", st.sweep.FixedStopAt, testnats.Context(t).Err())
		case <-time.After(time.Until(st.sweep.FixedStopAt)):
		}
	}
	st.checkSweep(t, "stop", 0)
	st.recorder.Step("shutdown")
	for _, p := range slices.Backward(st.processes) {
		if p.exited() {
			t.Logf("%s: %s had exited before the stop", st.label, p.name)
			continue
		}
		if p.name == listenerProgram {
			st.checkSweep(t, "listener_stop", 0)
		}
		p.Terminate(t)
		select {
		case <-p.Exited:
		case <-time.After(stopBound):
			t.Logf("%s: %s did not exit within %s of SIGTERM; killing it", st.label, p.name, stopBound)
			_ = p.Cmd.Process.Kill()
			<-p.Exited
		}
		if p.name == listenerProgram {
			st.sweep.StoppedAt = time.Now()
			limit := st.sweep.Alignment.SweepAt
			if st.sweep.Fixture {
				limit = limit.Add(keptSweepInterval)
			}
			if !st.sweep.StoppedAt.Before(limit) {
				st.invalidFixture(t, "the listener stopped at %s, past its next kept-role sweep at %s", st.sweep.StoppedAt, limit)
			}
		}
	}
	st.writeLogs()
	capture := st.capture(t)
	if st.sweep.Fixture {
		st.sweep.RoleRereads = roleClaimRereads(capture)
		if st.sweep.RoleRereads != roleClaimRereadsWanted {
			st.invalidFixture(t, "the listener re-read its role-claims bucket %d times by the fixed stop, want %d", st.sweep.RoleRereads, roleClaimRereadsWanted)
		}
		st.writeLogs()
	}
	return capture
}

// writeLogs writes each program's output to its log, at the stop and again when the test ends, so
// a failure in a step leaves the output too.
func (st *stack) writeLogs() {
	if encoded, err := json.MarshalIndent(st.recorder.Capture(), "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(st.out, st.label+"-"+st.store.name+".raw.json"), encoded, 0o644)
	}
	if encoded, err := json.MarshalIndent(st.sweep, "", "  "); err == nil {
		_ = os.WriteFile(filepath.Join(st.out, st.label+"-"+st.store.name+".phase.json"), encoded, 0o644)
	}
	for _, p := range st.processes {
		_ = os.WriteFile(p.log, []byte(p.Output.String()), 0o644)
	}
}

// run takes each step of the fixture in order, each waiting for its own effect before the next.
// Each step is a subtest of its own, so a step whose effect never comes fails by its name and the
// steps after it still run, and the capture still compares what they recorded.
func (st *stack) run(t *testing.T) {
	t.Helper()
	if len(st.fixture.Steps) < 19 || st.fixture.Steps[18].Kind != "send_undeployed" {
		st.invalidFixture(t, "step 19 is not the undeployed-send refresh wait")
	}
	st.sweep.Fixture = true
	for i, step := range st.fixture.Steps {
		t.Run(fmt.Sprintf("%s_on_%s_step_%02d_%s", st.label, st.store.name, i+1, step.Kind), func(t *testing.T) {
			st.recorder.Step(fmt.Sprintf("step %02d %s", i+1, step.Kind))
			st.checkSweep(t, "before_step", i+1)
			st.step(t, i, step)
			st.settle(t)
			st.checkSweep(t, "after_step", i+1)
		})
		if len(st.sweep.Invalid) != 0 {
			t.Fatal(st.sweep.Invalid[len(st.sweep.Invalid)-1])
		}
		if i == 18 && st.sweep.WaitFinishedAt.IsZero() {
			st.invalidFixture(t, "step 19 did not validate its refresh wait and before-send sweep count")
		}
	}
}

// step takes step, the fixture's step i, and waits for its effect.
func (st *stack) step(t *testing.T, i int, step step) {
	t.Helper()
	t.Logf("%s on %s: step %d, %s: %s", st.label, st.store.name, i+1, step.Kind, step.Name)
	switch step.Kind {
	case "dispatch_started":
		st.dispatchStarted(t)
	case "register":
		st.register(t, step)
	case "github_webhook":
		st.githubWebhook(t, step)
	case "send":
		st.expectSuccess(t, step, st.send(t, step))
	case "publish":
		st.expectSuccess(t, step, st.publish(t, step))
	case "role_claim":
		st.expect(t, step, st.listener(t, http.MethodPost, "/v1/roles/set", map[string]string{"session_id": step.Session, "role": step.Role}), http.StatusOK)
	case "role_lane_forward":
		st.roleLane(t, step, clientPublish(agentSubjects+step.Session))
	case "role_lane_refused":
		st.roleRefused(t, step)
	case "role_lane_malformed":
		st.roleLaneMalformed(t, step)
	case "takeover_claim":
		st.takeoverClaim(t, step)
	case "dispatch_write":
		st.dispatchWrite(t, step)
	case "intake_acknowledged":
		st.awaitCount(t, dispatchProgram, "envoy-dispatch's intake to acknowledge a delivery", intakeAnswer(acknowledged), 1)
	case "intake_handback":
		st.intakeHandback(t, step)
	case "natstail":
		st.natstail(t, step)
	case "publish_denied":
		st.publishDenied(t, step)
	case "send_unacknowledged":
		st.sendUnacknowledged(t, step)
	case "send_undeployed":
		st.sendUndeployed(t, step)
	case "catchup_endpoints":
		st.catchupEndpoints(t)
	default:
		t.Fatalf("step %d is of the kind %q, which the capture does not run", i+1, step.Kind)
	}
}

// answer is an HTTP answer a step got.
type answer struct {
	status int
	body   []byte
}

func (st *stack) expect(t *testing.T, step step, got answer, status int) {
	t.Helper()
	if got.status != status {
		t.Fatalf("%s: %s (%s) was answered %d %s, want %d", st.label, step.Kind, step.Name, got.status, got.body, status)
	}
}

// expectSuccess fails t unless got is a 2xx: a send's or a publish's answer, 200 or a kept 202.
func (st *stack) expectSuccess(t *testing.T, step step, got answer) {
	t.Helper()
	if got.status < 200 || got.status > 299 {
		t.Fatalf("%s: %s (%s) was answered %d %s, want a success", st.label, step.Kind, step.Name, got.status, got.body)
	}
}

// listener sends the listener's API method on path with body.
func (st *stack) listener(t *testing.T, method, path string, body any) answer {
	t.Helper()
	status, response, err := request(method, st.listenerURL+path, body, nil)
	if err != nil {
		t.Fatalf("%s: %s %s on the listener: %v", st.label, method, path, err)
	}
	return answer{status: status, body: response}
}

func (st *stack) dispatchStarted(t *testing.T) {
	t.Helper()
	st.awaitCount(t, dispatchProgram, "envoy-dispatch's start announcement", clientPublish(serverStartedSubject), 1)
	st.awaitCount(t, dispatchProgram, "envoy-dispatch's bind of its intake durable", func(o wirerecord.Operation) bool {
		return o.Direction == "client" && strings.Contains(o.Subject, consumernames.DispatchDeliveryDurable)
	}, 1)
}

func (st *stack) register(t *testing.T, step step) {
	t.Helper()
	got := st.listener(t, http.MethodPost, "/v1/interests/subscribe", map[string]any{
		"session_id":      step.Session,
		"dir":             "/wire-capture/" + step.Session,
		"title":           "Wire capture " + step.Session,
		"topics":          []string{},
		"driving":         true,
		"self_subscribed": true,
		"delivery":        map[string]any{"consumer": true, "epoch": step.Epoch},
	})
	st.expect(t, step, got, http.StatusOK)
	var registered struct {
		Delivery struct {
			Mode string `json:"mode"`
		} `json:"delivery"`
	}
	if json.Unmarshal(got.body, &registered) != nil || registered.Delivery.Mode != "consumer" {
		t.Fatalf("%s: the registration of %s was answered %s, want a consumer delivery", st.label, step.Session, got.body)
	}
}

func (st *stack) githubWebhook(t *testing.T, step step) {
	t.Helper()
	redelivery := st.delivered[step.Delivery]
	st.delivered[step.Delivery] = true
	before := st.recorder.Count(listenerProgram, clientPublish(githubSubjects))
	st.expectSuccess(t, step, st.postWebhook(t, step))
	if !redelivery {
		st.awaitCount(t, listenerProgram, "the listener's publish of the webhook "+step.Delivery, clientPublish(githubSubjects), before+1)
	}
}

// postWebhook posts step's GitHub fixture to the listener's webhook route under step's event and
// delivery id, signed with the fixture's secret as GitHub signs it.
func (st *stack) postWebhook(t *testing.T, step step) answer {
	t.Helper()
	payload, err := os.ReadFile(filepath.Join("..", "fixtures", "github", step.Fixture))
	if err != nil {
		t.Fatalf("read the GitHub fixture %s: %v", step.Fixture, err)
	}
	mac := hmac.New(sha256.New, []byte(st.fixture.WebhookSecret))
	mac.Write(payload)
	header := http.Header{
		"Content-Type":        {"application/json"},
		"X-GitHub-Event":      {step.Event},
		"X-GitHub-Delivery":   {step.Delivery},
		"X-Hub-Signature-256": {"sha256=" + hex.EncodeToString(mac.Sum(nil))},
	}
	status, body, err := request(http.MethodPost, st.listenerURL+"/webhook/github", payload, header)
	if err != nil {
		t.Fatalf("%s: post the webhook %s: %v", st.label, step.Delivery, err)
	}
	return answer{status: status, body: body}
}

func (st *stack) send(t *testing.T, step step) answer {
	t.Helper()
	return st.listener(t, http.MethodPost, "/v1/messages/send", map[string]string{
		"target_session":  step.Session,
		"source":          "agent",
		"source_session":  step.SourceSession,
		"message":         step.Message,
		"idempotency_key": step.IdempotencyKey,
	})
}

func (st *stack) publish(t *testing.T, step step) answer {
	t.Helper()
	return st.listener(t, http.MethodPost, "/v1/messages/publish", map[string]string{
		"topic":          step.Topic,
		"source_session": step.SourceSession,
		"message":        step.Message,
		"dedupe_key":     step.DedupeKey,
	})
}

// roleLane publishes step's envelope on its role's subject from the capture's own connection, and
// waits for the listener to receive it and to publish what effect says it makes of it.
func (st *stack) roleLane(t *testing.T, step step, effect func(wirerecord.Operation) bool) {
	t.Helper()
	subject := roleSubjects + step.Role
	var envelope bytes.Buffer
	if err := json.Compact(&envelope, step.Envelope); err != nil {
		t.Fatalf("compact the envelope of %s: %v", step.Name, err)
	}
	received := st.recorder.Count(listenerProgram, serverMessage(subject, ""))
	effects := st.recorder.Count(listenerProgram, effect)
	st.corePublish(t, subject, envelope.Bytes())
	st.awaitCount(t, listenerProgram, "the listener to receive the role-lane message on "+subject, serverMessage(subject, ""), received+1)
	st.awaitCount(t, listenerProgram, "the listener's publish for the role-lane message on "+subject, effect, effects+1)
}

// roleRefused publishes step's message to its role through the publish route, asking for nothing to
// be kept, while no session holds the role, and waits for the listener's 404 and for the refusal
// exception it publishes on a goroutine of its own after it.
func (st *stack) roleRefused(t *testing.T, step step) {
	t.Helper()
	exception := clientPublish(exceptionSubjects + roleSubjects + step.Role)
	raised := st.recorder.Count(listenerProgram, exception)
	st.expect(t, step, st.listener(t, http.MethodPost, "/v1/messages/publish", map[string]any{
		"topic":   roleSubjects + step.Role,
		"message": step.Message,
		"keep":    false,
	}), http.StatusNotFound)
	st.awaitCount(t, listenerProgram, "the listener's refusal exception for "+step.Role, exception, raised+1)
}

func (st *stack) roleLaneMalformed(t *testing.T, step step) {
	t.Helper()
	subject := roleSubjects + step.Role
	received := st.recorder.Count(listenerProgram, serverMessage(subject, step.Bytes))
	st.corePublish(t, subject, []byte(step.Bytes))
	st.awaitCount(t, listenerProgram, "the listener to receive the malformed bytes on "+subject, serverMessage(subject, step.Bytes), received+1)
}

// corePublish publishes data on subject from the capture's own connection and waits for the
// server to have read it.
func (st *stack) corePublish(t *testing.T, subject string, data []byte) {
	t.Helper()
	if err := st.store.conn.Publish(subject, data); err != nil {
		t.Fatalf("publish on %s: %v", subject, err)
	}
	if err := st.store.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the publish on %s: %v", subject, err)
	}
}

func (st *stack) takeoverClaim(t *testing.T, step step) {
	t.Helper()
	before := st.recorder.Count(listenerProgram, clientPublish(takeoverSubjects))
	st.expect(t, step, st.listener(t, http.MethodPost, "/v1/roles/set", map[string]string{
		"session_id":          step.Session,
		"role":                step.Role,
		"previous_session_id": step.PreviousSession,
	}), http.StatusOK)
	st.awaitCount(t, listenerProgram, "the listener's take-over record of "+step.Role, clientPublish(takeoverSubjects), before+1)
}

// dispatchWrite makes step's project and an issue in it through Dispatch's API, and waits for
// Dispatch to publish one more event under notifications.dispatch. than before the write.
func (st *stack) dispatchWrite(t *testing.T, step step) {
	t.Helper()
	events := func(o wirerecord.Operation) bool {
		return clientPublish(dispatchSubjects)(o) && o.Subject != serverStartedSubject
	}
	before := st.recorder.Count(dispatchProgram, events)
	header := http.Header{"X-Dispatch-User": {st.fixture.DispatchLogin}}
	for _, write := range []struct {
		path string
		body map[string]string
	}{
		{"/api/v1/projects", map[string]string{"key": step.Project, "name": step.Title}},
		{"/api/v1/issues", map[string]string{"project": step.Project, "title": step.Title}},
	} {
		status, body, err := request(http.MethodPost, st.dispatchURL+write.path, write.body, header)
		if err != nil || status != http.StatusCreated {
			t.Fatalf("%s: POST %s on envoy-dispatch was answered %d %s %v, want %d", st.label, write.path, status, body, err, http.StatusCreated)
		}
	}
	st.awaitCount(t, dispatchProgram, "envoy-dispatch's outbox to publish the issue's event", events, before+1)
}

// intakeHandback has the database refuse the head row of step's pull request (a trigger on
// pull_request_heads that raises for its head), posts its webhook, waits for Dispatch's intake to
// hand the delivery back with its delay, drops the trigger, and waits for the redelivery's
// acknowledgement.
func (st *stack) intakeHandback(t *testing.T, step step) {
	t.Helper()
	ctx := testnats.Context(t)
	conn, err := pgx.Connect(ctx, st.store.databaseURL)
	if err != nil {
		t.Fatalf("connect to envoy-dispatch's database: %v", err)
	}
	defer conn.Close(ctx)
	refuse := []string{
		`create or replace function wire_capture_refuse_head() returns trigger language plpgsql as $$ begin raise exception 'the wire capture refuses this head row'; end $$`,
		fmt.Sprintf(`create trigger wire_capture_refuse_head before insert or update on pull_request_heads for each row when (new.head_sha = '%s') execute function wire_capture_refuse_head()`, step.RefusedHeadSHA),
	}
	for _, statement := range refuse {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("refuse the head row %s: %v", step.RefusedHeadSHA, err)
		}
	}
	acks := st.recorder.Count(dispatchProgram, intakeAnswer(acknowledged))
	backs := st.recorder.Count(dispatchProgram, intakeAnswer(handedBack))
	st.delivered[step.Delivery] = true
	st.expectSuccess(t, step, st.postWebhook(t, step))
	st.awaitCount(t, dispatchProgram, "envoy-dispatch's intake to hand the refused delivery back", intakeAnswer(handedBack), backs+1)
	for _, statement := range []string{
		`drop trigger wire_capture_refuse_head on pull_request_heads`,
		`drop function wire_capture_refuse_head()`,
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("stop refusing the head row %s: %v", step.RefusedHeadSHA, err)
		}
	}
	st.awaitCount(t, dispatchProgram, "envoy-dispatch's intake to acknowledge the redelivery", intakeAnswer(acknowledged), acks+1)
}

// natstail runs natstail on step's subject for one envelope, publishes step's envelope there once
// natstail has subscribed, and requires natstail to print it and exit.
func (st *stack) natstail(t *testing.T, step step) {
	t.Helper()
	subscribed := func(o wirerecord.Operation) bool {
		return o.Direction == "client" && o.Verb == "SUB" && o.Subject == step.Subject
	}
	before := st.recorder.Count(natstailProgram, subscribed)
	home := t.TempDir()
	cmd := exec.Command(st.bins.natstail, "-subject", step.Subject, "-count", "1", "-timeout", stepBound.String())
	cmd.Dir = home
	cmd.Env = environment(home, "NATS_URLS="+st.natstailProxy.URL())
	tail := st.start(t, natstailProgram, cmd)
	st.awaitCount(t, natstailProgram, "natstail to subscribe to "+step.Subject, subscribed, before+1)
	var envelope bytes.Buffer
	if err := json.Compact(&envelope, step.Envelope); err != nil {
		t.Fatalf("compact the envelope of %s: %v", step.Name, err)
	}
	st.corePublish(t, step.Subject, envelope.Bytes())
	await(t, stepBound, "natstail to print the envelope and exit", func() (string, bool) {
		return tail.Output.String(), tail.exited()
	})
	if !tail.Cmd.ProcessState.Success() || !strings.Contains(tail.Output.String(), envelope.String()) {
		t.Fatalf("%s: natstail ended %v, want a success that printed %s:\n%s", st.label, tail.Cmd.ProcessState, envelope.String(), tail.Output.String())
	}
}

func (st *stack) publishDenied(t *testing.T, step step) {
	t.Helper()
	st.expect(t, step, st.publish(t, step), http.StatusForbidden)
	st.awaitCount(t, listenerProgram, "the listener's refused publish on "+step.Topic, clientPublish(step.Topic), 1)
}

// sendUnacknowledged holds back, at the listener's proxy, the publish of step's message, so the
// stream never acknowledges it while the send route waits, and releases it once the route has
// answered that the stream may hold the message.
func (st *stack) sendUnacknowledged(t *testing.T, step step) {
	t.Helper()
	withheld := st.listenerProxy.Withhold(agentSubjects+step.Session, step.Message)
	got := st.send(t, step)
	withheld.Release()
	select {
	case <-withheld.Held():
	default:
		t.Fatalf("%s: the proxy held back no publish of %q, so the send was acknowledged: %d %s", st.label, step.Message, got.status, got.body)
	}
	st.expect(t, step, got, http.StatusServiceUnavailable)
	if !strings.Contains(string(got.body), maybeStored) {
		t.Fatalf("%s: the unacknowledged send was answered %s, want the code %s", st.label, got.body, maybeStored)
	}
}

// sendUndeployed narrows the deployed stream so that it no longer captures step's session's agent
// subject, as a hub move's quiesce does (bustest.NarrowStream), waits for the listener to read the
// narrowed subjects, sends, and puts the stream's configuration back as it was.
func (st *stack) sendUndeployed(t *testing.T, step step) {
	t.Helper()
	js, err := st.store.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on %s: %v", st.store.name, err)
	}
	subject := agentSubjects + step.Session
	connection := 0
	for _, operation := range st.recorder.Capture().Programs[listenerProgram] {
		if operation.Verb != "CONNECT" {
			continue
		}
		var connect struct {
			Name string `json:"name"`
		}
		if json.Unmarshal([]byte(operation.Payload), &connect) == nil && strings.HasPrefix(connect.Name, listenerProgram+" ") {
			connection = operation.Connection
			break
		}
	}
	if connection == 0 {
		t.Fatal("the listener's owning connection was not recorded")
	}
	narrowed := func(operation wirerecord.Operation) bool {
		return operation.Connection == connection && serverPayload(narrowedMark)(operation)
	}
	read := st.recorder.Count(listenerProgram, narrowed)
	original := bustest.NarrowStream(t, js, func(captured string) bool { return !covers(captured, subject) })
	st.checkSweep(t, "wait_start", 19)
	narrowedAt := st.sweep.WaitStartedAt
	// The keeper issues the same read on this connection. One observed response is therefore not
	// evidence that the deployed-subject cache has refreshed; allow its full sixty-second period.
	await(t, stepBound, "a complete deployed-subject refresh interval and an owning-connection read", func() (string, bool) {
		count := st.recorder.Count(listenerProgram, narrowed)
		elapsed := time.Since(narrowedAt)
		return fmt.Sprintf("%d narrowed reads, elapsed %s", count-read, elapsed), count > read && elapsed >= undeployedRefreshWait
	})
	st.checkSweep(t, "before_send", 19)
	sent := st.recorder.Count(listenerProgram, clientPublish(subject))
	got := st.send(t, step)
	if _, err := js.UpdateStream(&original); err != nil {
		t.Fatalf("put the stream's configuration back on %s: %v", st.store.name, err)
	}
	st.expect(t, step, got, http.StatusServiceUnavailable)
	if !strings.Contains(string(got.body), notSentPrefix) {
		t.Fatalf("%s: the undeployed send was answered %s, want %q", st.label, got.body, notSentPrefix)
	}
	if now := st.recorder.Count(listenerProgram, clientPublish(subject)); now != sent {
		t.Fatalf("%s: the listener published the undeployed send on %s", st.label, subject)
	}
}

// catchupEndpoints sends one request to each endpoint of the catch-up service (catchuptest's
// EndpointSubjects) that the program under test serves (servedCatchupEndpoints), each from the user
// its endpoint takes requests from, and requires an answer to each, a refusal among them. A stack
// with no catch-up service sends none.
func (st *stack) catchupEndpoints(t *testing.T) {
	t.Helper()
	cluster := st.store.catchup
	if cluster == nil {
		t.Logf("%s: no catch-up service runs, so no catch-up request is sent", st.label)
		return
	}
	c := st.fixture.Catchup
	session := cluster.Connect(t, 0, cluster.Session(t, c.Session, c.Context))
	daemon := cluster.Connect(t, 0, cluster.Daemon(t, c.DaemonToken))
	operator := cluster.Connect(t, 0, cluster.Operator, natsgo.CustomInboxPrefix("_INBOX_envoy.operator."+c.Operator))
	endpoints := catchuptest.EndpointSubjects()
	served := servedCatchupEndpoints(endpoints, st.recorder.Capture().Programs[catchupProgram])
	if len(served) == 0 {
		t.Fatalf("%s: the catch-up program subscribed none of the endpoints %v in queue group %s", st.label, endpoints, catchupQueueGroup)
	}
	for _, i := range served {
		wildcard := endpoints[i]
		conn, subject := session, ""
		switch {
		case strings.HasSuffix(wildcard, ".session.*.*"):
			subject = strings.TrimSuffix(wildcard, "*.*") + c.Session + "." + c.Context
		case strings.HasSuffix(wildcard, ".daemon.*"):
			conn, subject = daemon, strings.TrimSuffix(wildcard, "*")+c.DaemonToken
		case strings.HasSuffix(wildcard, ".operator.*"):
			conn, subject = operator, strings.TrimSuffix(wildcard, "*")+c.Operator
		default:
			t.Fatalf("the catch-up endpoint %s is of no form the capture asks", wildcard)
		}
		body := fmt.Sprintf(`{"request_id":"%032x"}`, i+1)
		reply, err := conn.Request(subject, []byte(body), stepBound)
		if err != nil {
			t.Fatalf("%s: the catch-up request on %s: %v", st.label, subject, err)
		}
		t.Logf("%s: the catch-up endpoint %s answered %s", st.label, subject, reply.Data)
	}
}

// awaitCount waits until program's record holds at least want operations match says are what it
// waits for, and fails t naming what after stepBound.
func (st *stack) awaitCount(t *testing.T, program, what string, match func(wirerecord.Operation) bool, want int) {
	t.Helper()
	await(t, stepBound, st.label+": "+what, func() (string, bool) {
		got := st.recorder.Count(program, match)
		return fmt.Sprintf("%d of %d", got, want), got >= want
	})
}

// await asks read every pollEvery until it holds, and fails t with what, the bound and the last
// reading once bound has passed.
func await(t *testing.T, bound time.Duration, what string, read func() (string, bool)) {
	t.Helper()
	deadline := time.Now().Add(bound)
	for {
		reading, holds := read()
		if holds {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("waited %s for %s; the last reading: %s", bound, what, reading)
		}
		time.Sleep(pollEvery)
	}
}

// clientPublish matches a publish the program sent on a subject that starts with prefix.
func clientPublish(prefix string) func(wirerecord.Operation) bool {
	return func(o wirerecord.Operation) bool {
		return o.Direction == "client" && (o.Verb == "PUB" || o.Verb == "HPUB") && strings.HasPrefix(o.Subject, prefix)
	}
}

// serverMessage matches a message the program received on subject, holding payload where payload
// is not "".
func serverMessage(subject, payload string) func(wirerecord.Operation) bool {
	return func(o wirerecord.Operation) bool {
		return o.Direction == "server" && (o.Verb == "MSG" || o.Verb == "HMSG") && o.Subject == subject && (payload == "" || o.Payload == payload)
	}
}

// serverPayload matches a message the program received whose payload holds text.
func serverPayload(text string) func(wirerecord.Operation) bool {
	return func(o wirerecord.Operation) bool {
		return o.Direction == "server" && (o.Verb == "MSG" || o.Verb == "HMSG") && strings.Contains(o.Payload, text)
	}
}

// intakeAnswer matches Dispatch's answer to a delivery of its intake durable whose payload starts
// with verb: an acknowledgement or a hand-back.
func intakeAnswer(verb string) func(wirerecord.Operation) bool {
	prefix := "$JS.ACK.ENVOY_NOTIFICATIONS." + consumernames.DispatchDeliveryDurable + "."
	return func(o wirerecord.Operation) bool {
		return clientPublish(prefix)(o) && strings.HasPrefix(o.Payload, verb)
	}
}

// covers reports whether pattern, a stream's subject with its wildcards, matches subject.
func covers(pattern, subject string) bool {
	patterns, subjects := strings.Split(pattern, "."), strings.Split(subject, ".")
	for i, token := range patterns {
		switch {
		case token == ">":
			return len(subjects) > i
		case i >= len(subjects) || token != "*" && token != subjects[i]:
			return false
		}
	}
	return len(patterns) == len(subjects)
}

// stepOf is the fixture's first step of kind, which fails t where it holds none.
func (f inputs) stepOf(t *testing.T, kind string) step {
	t.Helper()
	for _, each := range f.Steps {
		if each.Kind == kind {
			return each
		}
	}
	t.Fatalf("inputs.json holds no %s step", kind)
	return step{}
}

// request sends method on url with body, as it is where it is bytes and as JSON otherwise, and
// header, and answers the status and the body.
func request(method, url string, body any, header http.Header) (int, []byte, error) {
	var reader io.Reader
	switch body := body.(type) {
	case nil:
	case []byte:
		reader = bytes.NewReader(body)
	default:
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(encoded)
	}
	ctx, cancel := context.WithTimeout(context.Background(), stepBound)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, reader)
	if err != nil {
		return 0, nil, err
	}
	for name, values := range header {
		req.Header[name] = values
	}
	if body != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	read, err := io.ReadAll(response.Body)
	return response.StatusCode, read, err
}

// A missing program is not an empty successful capture; it remains a difference even if the
// fixture happens to produce no publication for another program.
func differencesOf(base, head wirerecord.Capture, reads *storeReads, deltas wirerecord.Deltas, steps []wirerecord.StepSelection) []wirerecord.Difference {
	var differences []wirerecord.Difference
	for _, side := range []struct {
		name    string
		capture wirerecord.Capture
	}{{"base", base}, {"head", head}} {
		for _, program := range slices.Sorted(maps.Keys(side.capture.Programs)) {
			if len(side.capture.Programs[program]) == 0 {
				differences = append(differences, wirerecord.Difference{Where: program, What: "the " + side.name + " capture holds no operation of the program"})
			}
		}
	}
	differences = append(differences, wirerecord.CompareSteps(base, head, steps, deltas)...)
	if reads != nil {
		for _, d := range wirerecord.CompareStore(reads.before.Envoy, reads.reference.Envoy, reads.after.Envoy, reads.starts) {
			differences = append(differences, wirerecord.Difference{Where: "S1 " + d.Where, What: d.What})
		}
		switch before, reference, after := reads.before.Catchup, reads.reference.Catchup, reads.after.Catchup; {
		case before != nil && reference != nil && after != nil:
			for _, d := range wirerecord.CompareStore(*before, *reference, *after, reads.starts) {
				differences = append(differences, wirerecord.Difference{Where: "S1 catch-up " + d.Where, What: d.What})
			}
		case before != nil || reference != nil || after != nil:
			differences = append(differences, wirerecord.Difference{Where: "S1 catch-up", What: "one of the three reads lacks the catch-up cluster"})
		}
	}
	return differences
}

// verdict writes base.json and head.json, each normalized (wirerecord.Normalize), and
// differences.json, and fails t on each difference differencesOf answers, logging it.
func verdict(t *testing.T, out string, base, head wirerecord.Capture, reads *storeReads, deltas wirerecord.Deltas) {
	t.Helper()
	writeFile(t, out, "base.raw.json", base)
	writeFile(t, out, "head.raw.json", head)
	writeFile(t, out, "base.timers.json", wirerecord.TimerTraffic(base))
	writeFile(t, out, "head.timers.json", wirerecord.TimerTraffic(head))
	writeFile(t, out, "snapshot-omitted-paths.json", wirerecord.ProjectionPaths())
	writeFile(t, out, "base.stream-bytes.json", wirerecord.ReconcileStreamBytes(base))
	writeFile(t, out, "head.stream-bytes.json", wirerecord.ReconcileStreamBytes(head))
	writeFile(t, out, "base.json", wirerecord.Normalize(base))
	writeFile(t, out, "head.json", wirerecord.Normalize(head))
	steps := fixtureSelections(t)
	writeFile(t, out, "capture-selection.json", steps)
	writeFile(t, out, "base.selected.json", wirerecord.Normalize(wirerecord.Select(base, steps)))
	writeFile(t, out, "head.selected.json", wirerecord.Normalize(wirerecord.Select(head, steps)))
	writeFile(t, out, "base.excluded.json", wirerecord.Excluded(base, steps))
	writeFile(t, out, "head.excluded.json", wirerecord.Excluded(head, steps))
	writeFile(t, out, "shutdown-unsubs.json", struct {
		Base wirerecord.ShutdownUnsubscribes `json:"base"`
		Head wirerecord.ShutdownUnsubscribes `json:"head"`
	}{wirerecord.ShutdownUnsubReport(base, steps), wirerecord.ShutdownUnsubReport(head, steps)})
	differences := differencesOf(base, head, reads, deltas, steps)
	writeFile(t, out, "differences.json", append([]wirerecord.Difference{}, differences...))
	for _, d := range differences {
		t.Errorf("%s", d)
	}
}

// writeFile writes value to out's file name as indented JSON.
func writeFile(t *testing.T, out, name string, value any) {
	t.Helper()
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("encode %s: %v", name, err)
	}
	if err := os.WriteFile(filepath.Join(out, name), append(encoded, '\n'), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}
