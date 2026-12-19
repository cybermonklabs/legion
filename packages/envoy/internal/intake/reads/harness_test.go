//go:build unix

package reads_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/reads"
	"github.com/sjawhar/envoy/internal/intake/reconcile"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

// The repository every row reads, in the case GitHub gives it, and its head.
const (
	gitHubOwner      = "Acme"
	gitHubName       = "Widgets"
	gitHubRepository = gitHubOwner + "/" + gitHubName
	pullNumber       = "7"
	headSHA          = "abcdef1234567890abcdef1234567890abcdef12"
	// installation is the installation of the repository's account, by the hook list.
	installation = "4242"
	// App ids as GitHub's JSON carries them.
	otherApp   = 98765
	actionsApp = 15368
	verdictApp = 424242
)

// The paths of the head's two check listings and of its pull request's named read.
const (
	checkRunsPath   = "/repos/" + gitHubRepository + "/commits/" + headSHA + "/check-runs"
	checkSuitesPath = "/repos/" + gitHubRepository + "/commits/" + headSHA + "/check-suites"
	statusesPath    = "/repos/" + gitHubRepository + "/commits/" + headSHA + "/statuses"
	namedPullPath   = "/repos/" + gitHubRepository + "/pulls/" + pullNumber
	pullsListPath   = "/repos/" + gitHubRepository + "/pulls"
)

// The listener's lines a row reads, cistore's own.
const (
	verifyStillWaiting   = "checks verify still unanswered; the listener keeps the head's claim until Dispatch answers"
	listenerVerifyGaveUp = "checks verify gave up; the head is not announced until Dispatch answers a later episode"
	notRetired           = "intake reads did not retire an obsolete verify episode"
)

var verdictAppID = strconv.Itoa(verdictApp)

// harnessStart is the moment the listener's clock of every harness starts at: the test's own.
var harnessStart = time.Date(2026, time.November, 5, 3, 0, 0, 0, time.UTC)

// longAgo is the time a seeded pull request's row names, within the reconcile's reach of closed
// pull requests, and outOfReach one past it: a closed pull request the reconcile does not list.
var (
	longAgo    = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	outOfReach = harnessStart.Add(-reconcile.ClosedReach - 24*time.Hour)
)

// The listener's summary loop's settings, cmd/listener's.
const (
	listenerDebounce = 5 * time.Second
	listenerTick     = time.Second
)

// harness is one row's stack: the fake GitHub, a JetStream account of the row's own carrying the
// listener's real CI store and its real summary loop, both on a clock the row moves (ciClock), and
// the processor's reads and reconcile over the processor's own writer of the fold, as Dispatch's
// cireconcile harness runs Dispatch's verify loop and pass.
type harness struct {
	t          *testing.T
	ctx        context.Context
	giveUp     context.Context
	natsGiveUp context.Context
	github     *proctest.FakeGitHub
	bus        *bus.Client
	listener   *cistore.Store
	summary    *summaryWitness
	ciClock    *clocktest.Fake
	// ci is the test's own handle of the CI bucket, state envoy_intake_state.
	ci    bus.KeyValue
	state bus.KeyValue
	// logs is what the reads and the reconcile logged, loopLogs what the listener's summary loop
	// logged.
	logs     *logtest.Buffer
	loopLogs *logtest.Buffer
	// rows is the processor's record of pull requests the reads read, over pulls.
	rows  *rowRecord
	pulls *reads.Pulls
	// open binds the writer of the reads and the reconcile; transport reaches the fake GitHub.
	mu        sync.Mutex
	open      func() (reads.Writer, error)
	transport http.RoundTripper
	budget    *reads.Budget
	reads     *reads.Reads
	reconcile *reconcile.Reconciler
}

// newHarness is the stack with the listener running with ENVOY_CI_VERIFY on, at options.
func newHarness(t *testing.T, options ...cistore.Option) *harness {
	t.Helper()
	uri := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	t.Cleanup(client.Close)
	h := &harness{
		t: t, ctx: t.Context(), giveUp: testwait.Context(t), natsGiveUp: testnats.Context(t),
		bus: client, ciClock: clocktest.New(harnessStart), logs: &logtest.Buffer{}, loopLogs: &logtest.Buffer{},
	}
	h.github = proctest.NewFakeGitHub(t, h.ciClock.Now)
	h.transport = h.github.Transport()
	h.summary = &summaryWitness{records: map[string]scheduledRecord{}, ended: make(chan struct{})}
	options = append([]cistore.Option{cistore.WithReplicas(1), cistore.WithTTL(time.Hour), cistore.WithClock(h.ciClock),
		cistore.WithVerify(true), cistore.WithSummaryObserver(h.summary)}, options...)
	h.listener, err = cistore.Open(h.ctx, bustest.Fixture(client.Conn), logging.New("listener"), options...)
	if err != nil {
		t.Fatalf("open the listener's CI store: %v", err)
	}
	if h.ci, err = bus.OpenKeyValue(h.giveUp, client.Conn, client.JS(), bus.CIStateBucket); err != nil {
		t.Fatalf("open the CI bucket: %v", err)
	}
	if err := h.listener.WaitForCacheReady(h.giveUp); err != nil {
		t.Fatalf("the listener's cache is not ready: %v", err)
	}
	loop, endLoop := context.WithCancel(h.ctx)
	t.Cleanup(endLoop)
	cistore.StartSummaryLoop(loop, h.listener, client, listenerDebounce, listenerTick,
		metrics.New().NewGauge("held", ""), logging.NewWithWriter("loop", h.loopLogs))
	testnats.CreateKeyValueOn(t, client.Conn, &nats.KeyValueConfig{Bucket: bus.IntakeStateBucket, Storage: nats.FileStorage, Replicas: 1})
	if h.state, err = bus.OpenKeyValue(h.giveUp, client.Conn, client.JS(), bus.IntakeStateBucket); err != nil {
		t.Fatalf("open envoy_intake_state: %v", err)
	}
	h.pulls = reads.NewPulls()
	h.rows = &rowRecord{Pulls: h.pulls}
	h.open = h.openWriter()
	h.reads, h.reconcile = h.processes()
	return h
}

// logger is the JSON logger of the reads and the reconcile, into logs.
func (h *harness) logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// openWriter is the processor's writer of the fold, as its reads and reconcile bind it: on the CI
// bucket with a watch of the verify requests of its own, stamping on ciClock, its pause after a lost
// compare-and-swap on the wall clock.
func (h *harness) openWriter(watchOptions ...kvwatch.Option) func() (reads.Writer, error) {
	requests := cistore.NewVerifyWatch(logging.New("writer"), watchOptions...)
	h.t.Cleanup(func() { requests.End(h.natsGiveUp) })
	stamps := cistore.WithWriterClock(clocktest.WithNow(clock.Real(), h.ciClock.Now))
	return func() (reads.Writer, error) {
		writer, err := cistore.OpenWriter(h.bus.Connection(), h.bus.JS(), logging.New("writer"), requests, stamps)
		if err != nil {
			return nil, err
		}
		return writer, nil
	}
}

// opener is the harness's current Open, which a row swaps.
func (h *harness) opener() (reads.Writer, error) {
	h.mu.Lock()
	open := h.open
	h.mu.Unlock()
	return open()
}

func (h *harness) setOpen(open func() (reads.Writer, error)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.open = open
}

// grants is the stand-in read grant, which names every repository and reaches the fake GitHub
// through the harness's current transport.
func (h *harness) grants(string) (http.RoundTripper, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.transport, true
}

// processes is a fresh process's reads and reconcile, as a restarted or replacing processor holds
// them: no memo, no wait and no budget of an earlier one's.
func (h *harness) processes() (*reads.Reads, *reconcile.Reconciler) {
	h.t.Helper()
	logger := h.logger()
	budget, err := reads.NewBudget(reads.BudgetConfig{State: h.state, Installations: map[string]string{gitHubOwner: installation}, Clock: h.ciClock, Logger: logger})
	if err != nil {
		h.t.Fatal(err)
	}
	h.budget = budget
	recorder := github.NewRecorder(github.RecorderConfig{AppID: "123456", Installations: map[string]string{gitHubOwner: installation}, Clock: h.ciClock, Logger: logger})
	caller := func(loop reads.Loop, call string) *reads.Caller {
		// A row's passes run on a clock it moves by minutes, not by seconds, so the pace is one a
		// row never reaches; TestTheReadsRunAtMostEightAtOnceAndTenRequestsASecond holds the reads'.
		c, err := reads.NewCaller(reads.CallerConfig{Loop: loop, Call: call, Grants: h.grants, Recorder: recorder, Budget: budget,
			Installations: map[string]string{gitHubOwner: installation}, APIBase: h.github.URL, Clock: h.ciClock, PerSecond: 1000})
		if err != nil {
			h.t.Fatal(err)
		}
		return c
	}
	answers, err := reads.New(reads.Config{Open: h.opener, GitHub: caller(reads.LoopReads, github.CallRead), Pulls: h.rows,
		VerdictAppID: verdictAppID, Budget: budget, Clock: h.ciClock, Logger: logger})
	if err != nil {
		h.t.Fatal(err)
	}
	reconciler, err := reconcile.New(reconcile.Config{
		Covered: func(context.Context) ([]string, error) { return []string{gitHubRepository}, nil },
		GitHub:  caller(reads.LoopReconcile, github.CallReconcile), Reads: answers, Open: h.opener, Pulls: h.pulls,
		State: h.state, Budget: budget, VerdictAppID: verdictAppID, Clock: h.ciClock, Logger: logger,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return answers, reconciler
}

// replica is a fresh process standing for a restarted or replacing processor (processes), whose
// reads become the harness's.
func (h *harness) replica() *reads.Reads {
	h.t.Helper()
	answers, reconciler := h.processes()
	h.reads, h.reconcile = answers, reconciler
	return answers
}

// verifyPass runs one pass of the reads, pass one pass of the reconcile.
func (h *harness) verifyPass() { h.reads.Pass(h.ctx) }
func (h *harness) pass()       { h.reconcile.Pass(h.ctx) }

// rowRecord is the processor's record of pull requests as a row has the reads read it: the record
// itself, or one that holds no row (missing), or one that cannot be read (hidden).
type rowRecord struct {
	*reads.Pulls
	mu              sync.Mutex
	missing, hidden bool
}

var errHiddenRows = errors.New("the record of pull requests cannot be read")

func (r *rowRecord) Pull(owner, repo, number string) (reads.Pull, bool, error) {
	r.mu.Lock()
	missing, hidden := r.missing, r.hidden
	r.mu.Unlock()
	switch {
	case hidden:
		return reads.Pull{}, false, errHiddenRows
	case missing:
		return reads.Pull{}, false, nil
	}
	return r.Pulls.Pull(owner, repo, number)
}

// seedHead stores one pull request's row as a listing and a pull_request delivery give it: the
// processor's record names it, and the repository's listing names it, closed at eventAt where it
// is not open.
func (h *harness) seedHead(number int64, sha, state string, eventAt time.Time) {
	h.pulls.Delivered(gitHubOwner, gitHubName, reads.Pull{Number: strconv.FormatInt(number, 10), Open: state == "open", SHA: sha})
	listed := proctest.ListedPull{Number: number, State: state, SHA: sha, UpdatedAt: eventAt}
	if state != "open" {
		listed.ClosedAt = eventAt
	}
	h.github.SetListed(gitHubOwner, gitHubName, listed)
}

// removeProofRows drops every row of the record, and the pull requests of the listing, the
// candidacy a head's read needs.
func (h *harness) removeProofRows() {
	h.rows.mu.Lock()
	h.rows.missing = true
	h.rows.mu.Unlock()
	h.github.Unlist(gitHubOwner, gitHubName, 7)
}

// hideProofRows makes every read of the record fail, and the listing too.
func (h *harness) hideProofRows() {
	h.rows.mu.Lock()
	h.rows.hidden = true
	h.rows.mu.Unlock()
	h.github.AnswerStatus(pullsListPath, http.StatusBadGateway)
}

// listHead stores pull request 7 open at the head, its row long ago.
func (h *harness) listHead() { h.seedHead(7, headSHA, "open", longAgo) }

// object is one check object as GitHub's listing answers it.
type object = map[string]any

func checkRun(id int64, name, status, conclusion string, appID int, observedAt string) object {
	run := object{"id": float64(id), "name": name, "status": status, "conclusion": conclusion,
		"app": object{"id": float64(appID)}, "started_at": observedAt, "head_sha": headSHA,
		"html_url": fmt.Sprintf("https://github.com/%s/runs/%d", gitHubRepository, id)}
	if status == "completed" {
		run["completed_at"] = observedAt
	}
	return run
}

func checkSuite(id int64, status, conclusion string, appID int, observedAt string) object {
	return object{"id": float64(id), "status": status, "conclusion": conclusion, "app": object{"id": float64(appID)},
		"updated_at": observedAt, "head_sha": headSHA}
}

// post records run of pull request number as the listener's webhook does.
func (h *harness) post(run object, number int64) {
	h.t.Helper()
	observation, ok := contracts.GithubCIObservation("check_run", run, gitHubOwner, gitHubName, strconv.FormatInt(number, 10))
	if !ok {
		h.t.Fatalf("the run %v maps to no observation", run)
	}
	if _, err := h.listener.Record(h.ctx, observation); err != nil {
		h.t.Fatalf("record the webhook's run: %v", err)
	}
}

// runningSuiteHarness starts the listener's real wait with a finished run and a suite GitHub
// still runs, its pull request open in the record and the listing; settlements observes the head's
// settlements and requests the puts of its verify key.
func runningSuiteHarness(t *testing.T, options ...cistore.Option) (h *harness, settlements, requests *nats.Subscription) {
	t.Helper()
	h = newHarness(t, options...)
	h.listHead()
	settlements = h.subscribeTo(7)
	requests = h.proofRequestObserver(pullNumber)
	run := checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z")
	running := checkSuite(901, "in_progress", "", actionsApp, "2026-11-22T00:05:01Z")
	running["latest_check_runs_count"] = float64(1)
	h.github.SetCheckRuns(gitHubOwner, gitHubName, headSHA, run)
	h.github.SetCheckSuites(gitHubOwner, gitHubName, headSHA, running)
	// New probe inputs alone are derived. The original suite/App/checks stay unchanged, and a
	// queued current-attempt job makes this a genuine hold even with old provider times.
	h.github.Capture("/repos/"+gitHubRepository+"/actions/runs", 1, "actions/repairc-lookup.txt")
	h.github.Capture("/repos/"+gitHubRepository+"/actions/runs/47899819869", 1, "actions/repairc-run.txt")
	h.github.Capture("/repos/"+gitHubRepository+"/actions/runs/47899819869/attempts/1/jobs", 1, "actions/repairc-jobs.txt")
	h.post(checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-22T00:05:00Z"), 7)
	return h, settlements, requests
}

// subscribeTo listens for the settlements of pull request number.
func (h *harness) subscribeTo(number int64) *nats.Subscription {
	h.t.Helper()
	subject := fmt.Sprintf("notifications.github.%s.%s.pr.%d.checks", gitHubOwner, gitHubName, number)
	sub, err := h.bus.Conn.SubscribeSync(subject)
	if err != nil {
		h.t.Fatalf("subscribe to %s: %v", subject, err)
	}
	h.t.Cleanup(func() { _ = sub.Unsubscribe() })
	return sub
}

// scheduledRecord is the summary loop's last decision on one key: the revision of the record it
// decided on, its kind, and the pass it was made in.
type scheduledRecord struct {
	revision uint64
	kind     string
	pass     uint64
}

// summaryWitness receives the summary loop's real decisions and the ends of its passes.
type summaryWitness struct {
	mu        sync.Mutex
	records   map[string]scheduledRecord
	completed uint64
	ended     chan struct{}
}

func (p *summaryWitness) SummaryScheduled(key string, revision uint64, kind string) {
	p.mu.Lock()
	p.records[key] = scheduledRecord{revision: revision, kind: kind, pass: p.completed + 1}
	p.mu.Unlock()
}

func (p *summaryWitness) SummaryPassEnded() {
	p.mu.Lock()
	p.completed++
	close(p.ended)
	p.ended = make(chan struct{})
	p.mu.Unlock()
}

func (p *summaryWitness) passEnd() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ended
}

func (p *summaryWitness) record(key string) (scheduledRecord, bool, uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r, ok := p.records[key]
	return r, ok, p.completed
}

// driveLoop moves the listener's clock to the earliest moment armed on it when that is no later
// than until, waits for the summary pass that move set going, and reports whether it moved.
func (h *harness) driveLoop(until time.Time) bool {
	h.t.Helper()
	ended := h.summary.passEnd()
	_, moved := h.ciClock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 || armed[0].After(until) {
			return now, false
		}
		return armed[0], true
	})
	if !moved {
		return false
	}
	testwait.Receive(h.t, "the end of the summary loop's pass at the moment its clock was moved to", ended)
	if err := h.bus.Conn.FlushWithContext(h.natsGiveUp); err != nil {
		h.t.Fatalf("flush the bus after a pass of the summary loop: %v", err)
	}
	return true
}

// loopStep is the furthest one move of driveLoop takes the loop: a debounce and a tick.
func (h *harness) loopStep() time.Time { return h.ciClock.Now().Add(listenerDebounce + listenerTick) }

// drivenUntil waits until read holds, moving the summary loop on within a step after each read that
// does not.
func drivenUntil[T any](h *harness, what string, read func() (T, bool)) T {
	h.t.Helper()
	return testwait.Until(h.t, what, func() (T, bool) {
		for {
			value, holds := read()
			if holds {
				return value, true
			}
			if !h.driveLoop(h.loopStep()) || h.giveUp.Err() != nil {
				return value, false
			}
		}
	})
}

// advanceSummaryTo runs every summary pass due by until, then moves the idle clock to until.
func (h *harness) advanceSummaryTo(until time.Time) {
	h.t.Helper()
	testwait.Until(h.t, "the listener's summary clock at "+until.String(), func() (time.Time, bool) {
		for h.driveLoop(until) {
		}
		_, moved := h.ciClock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if now.After(until) {
				return now, true
			}
			if len(armed) > 0 && !armed[0].After(until) {
				return now, false
			}
			return until, true
		})
		return h.ciClock.Now(), moved
	})
}

// noSettlement waits until the summary loop's decisions on every record of sub's pull request are
// decisive: each made, by a completed pass, on the record the bucket holds, and none a debounce or
// a claim still under way; it moves the loop on within a step only while they are not. It then
// fails where a settlement waits on sub, or where the loop scheduled one.
func (h *harness) noSettlement(sub *nats.Subscription, why string) {
	h.t.Helper()
	parts := strings.Split(sub.Subject, ".")
	number := parts[len(parts)-2]
	var failure error
	drivenUntil(h, why+": decisive passes of the summary loop for pull request "+number, func() (string, bool) {
		var decisive bool
		decisive, failure = h.judgeSubject(why, number)
		return fmt.Sprint(decisive, failure), failure != nil || decisive
	})
	if failure != nil {
		h.t.Fatal(failure)
	}
	if err := h.bus.Conn.FlushWithContext(h.natsGiveUp); err != nil {
		h.t.Fatalf("flush the settlement subscription: %v", err)
	}
	if pending, _, err := sub.Pending(); err != nil || pending != 0 {
		h.t.Fatalf("%s: %d settlements were published, want none (%v)", why, pending, err)
	}
}

// judgeSubject reads every record of pull request number and reports whether the loop's
// decisions on them are decisive, or an error where it scheduled a settlement.
func (h *harness) judgeSubject(why, number string) (bool, error) {
	h.t.Helper()
	keys := cistore.Key(gitHubOwner, gitHubName, number, "") + ">"
	_, records, err := h.ci.HeldEntries(h.giveUp, keys)
	if err != nil {
		return false, fmt.Errorf("%s: list the CI records %s: %w", why, keys, err)
	}
	decisive := true
	for _, entry := range records {
		note, reported, completed := h.summary.record(entry.Key())
		if !reported || note.revision != entry.Revision() || completed < note.pass {
			decisive = false
			continue
		}
		switch note.kind {
		case "attempt":
			return false, fmt.Errorf("%s: the summary loop scheduled a settlement of %s", why, entry.Key())
		case "debounce", "claim":
			decisive = false
		case "verify", "idle", "not-ready", "retry", "held", "stuck":
		default:
			return false, fmt.Errorf("%s: unknown scheduler verdict %q", why, note.kind)
		}
	}
	return decisive, nil
}

// settlement is the next settlement published on sub, which must arrive.
func (h *harness) settlement(sub *nats.Subscription, why string) cistore.Summary {
	h.t.Helper()
	message := drivenUntil(h, why+": a settlement of the head", func() (*nats.Msg, bool) {
		waiting, _, err := sub.Pending()
		if err != nil {
			h.t.Fatalf("%s: read the settlements waiting: %v", why, err)
		}
		if waiting == 0 {
			return nil, false
		}
		msg, err := sub.NextMsgWithContext(h.giveUp)
		if err != nil {
			h.t.Fatalf("%s: read the settlement published: %v", why, err)
		}
		return msg, true
	})
	var envelope contracts.Envelope
	if err := json.Unmarshal(message.Data, &envelope); err != nil {
		h.t.Fatalf("decode the settlement envelope: %v", err)
	}
	var summary cistore.Summary
	if err := json.Unmarshal([]byte(envelope.Payload), &summary); err != nil {
		h.t.Fatalf("decode the settlement: %v", err)
	}
	return summary
}

// settledRecord waits for the head's record marked settled with no claim.
func (h *harness) settledRecord() cistore.State {
	h.t.Helper()
	return drivenUntil(h, "the head's record marked settled", func() (cistore.State, bool) {
		state, _, ok := h.record()
		return state, ok && state.SettledEmitted && state.Claim == nil
	})
}

// record is the head's record and its revision, ok false where the bucket holds none.
func (h *harness) record() (cistore.State, uint64, bool) {
	h.t.Helper()
	state, revision := h.recordAt(7, headSHA)
	if state == nil {
		return cistore.State{}, 0, false
	}
	return *state, revision, true
}

// recordAt is pull request number's record at sha and its revision, nil where none.
func (h *harness) recordAt(number int64, sha string) (*cistore.State, uint64) {
	h.t.Helper()
	entry, err := h.ci.Get(cistore.Key(gitHubOwner, gitHubName, strconv.FormatInt(number, 10), sha))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return nil, 0
	}
	if err != nil {
		h.t.Fatalf("read record for #%d @ %s: %v", number, sha, err)
	}
	var state cistore.State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		h.t.Fatalf("the record is not JSON: %v", err)
	}
	return &state, entry.Revision()
}

// listed is one listing of the verify requests through the harness's writer.
type listed struct {
	Requests []contracts.CIVerifyRequest
	Err      error
}

func (h *harness) listing() listed {
	h.t.Helper()
	writer, err := h.opener()
	if err != nil {
		return listed{Err: err}
	}
	requests, err := writer.VerifyRequests(h.ctx)
	return listed{Requests: requests, Err: err}
}

func (l listed) holds(head contracts.CIHead, revision uint64) bool {
	return l.Err == nil && slices.ContainsFunc(l.Requests, func(request contracts.CIVerifyRequest) bool {
		return request.Head == head && request.Revision == revision
	})
}

func (l listed) holdsHead(head contracts.CIHead) bool {
	return slices.ContainsFunc(l.Requests, func(request contracts.CIVerifyRequest) bool { return request.Head == head })
}

// requests is every verify request the bucket holds.
func (h *harness) requests() []contracts.CIVerifyRequest {
	h.t.Helper()
	got := h.listing()
	if got.Err != nil {
		h.t.Fatalf("list the verify requests: %v", got.Err)
	}
	return got.Requests
}

// waitForRequest waits for a verify request of the head past after, and answers it.
func (h *harness) waitForRequest(after uint64) contracts.CIVerifyRequest {
	h.t.Helper()
	return h.proofRequest(pullNumber, after)
}

// proofRequest waits for a verify request of pull request number past after.
func (h *harness) proofRequest(number string, after uint64) contracts.CIVerifyRequest {
	h.t.Helper()
	return drivenUntil(h, "the listener's request for pull request "+number, func() (contracts.CIVerifyRequest, bool) {
		for _, request := range h.requests() {
			if request.Head.Number == number && request.Revision > after {
				return request, true
			}
		}
		return contracts.CIVerifyRequest{}, false
	})
}

// waitListed lists the requests until one answers head's request at revision.
func (h *harness) waitListed(head contracts.CIHead, revision uint64) contracts.CIVerifyRequest {
	h.t.Helper()
	return testwait.Until(h.t, fmt.Sprintf("a listing of the verify request at revision %d", revision), func() (contracts.CIVerifyRequest, bool) {
		got := h.listing()
		index := slices.IndexFunc(got.Requests, func(request contracts.CIVerifyRequest) bool {
			return request.Head == head && request.Revision == revision
		})
		if got.Err != nil || index < 0 {
			return contracts.CIVerifyRequest{}, false
		}
		return got.Requests[index], true
	})
}

// verifyRequestKey is the key of head's verify request (cistore's verifyKey).
func verifyRequestKey(head contracts.CIHead) string {
	return "verify." + cistore.Key(head.Owner, head.Repo, head.Number, head.SHA)
}

// mustPutVerifyRequest writes head's verify request for episode as a listener that mints no claim
// ID writes it, and answers its revision.
func (h *harness) mustPutVerifyRequest(head contracts.CIHead, episode uint64) uint64 {
	h.t.Helper()
	value, err := json.Marshal(map[string]any{"kind": "verify", "owner": head.Owner, "repo": head.Repo, "number": head.Number, "sha": head.SHA, "generation": episode})
	if err != nil {
		h.t.Fatal(err)
	}
	revision, err := h.ci.Put(verifyRequestKey(head), value)
	if err != nil {
		h.t.Fatalf("write the verify request: %v", err)
	}
	return revision
}

// proofRequestObserver observes the puts of pull request number's verify key.
func (h *harness) proofRequestObserver(number string) *nats.Subscription {
	h.t.Helper()
	head := contracts.CIHead{Owner: gitHubOwner, Repo: gitHubName, Number: number, SHA: headSHA}
	sub, err := h.bus.Conn.SubscribeSync(testnats.KVSubject(bus.CIStateBucket, verifyRequestKey(head)))
	if err != nil {
		h.t.Fatalf("observe pull request %s's request puts: %v", number, err)
	}
	h.t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := h.bus.Conn.FlushWithContext(h.natsGiveUp); err != nil {
		h.t.Fatalf("flush the request observer: %v", err)
	}
	return sub
}

// verifyRequestWrites counts the verify request puts sub observed.
func (h *harness) verifyRequestWrites(sub *nats.Subscription) int {
	h.t.Helper()
	if err := h.bus.Conn.FlushWithContext(h.natsGiveUp); err != nil {
		h.t.Fatalf("flush observed verify requests: %v", err)
	}
	pending, _, err := sub.Pending()
	if err != nil {
		h.t.Fatalf("count observed verify requests: %v", err)
	}
	writes := 0
	for range pending {
		message, err := sub.NextMsgWithContext(h.giveUp)
		if err != nil {
			h.t.Fatalf("read an observed verify request: %v", err)
		}
		if message.Header.Get("KV-Operation") != "" {
			continue
		}
		var request struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(message.Data, &request); err != nil || request.Kind != "verify" {
			h.t.Fatalf("an observed verify put is not a request: kind %q, error %v", request.Kind, err)
		}
		writes++
	}
	return writes
}

// lines is the fields of every line the reads and the reconcile logged under msg.
func (h *harness) lines(msg string) []map[string]any {
	h.t.Helper()
	var found []map[string]any
	for _, line := range logtest.JSONLines(h.t, h.logs.String()) {
		if line["msg"] == msg {
			found = append(found, line)
		}
	}
	return found
}

// number is one numeric field of a line.
func number(t *testing.T, line map[string]any, field string) int {
	t.Helper()
	value, ok := line[field].(float64)
	if !ok {
		t.Fatalf("the line's %s is %v, not a number: %v", field, line[field], line)
	}
	return int(value)
}

// proofWriter puts a row's change at completed real reads and writes; every call still goes
// through the processor's real writer.
type proofWriter struct {
	reads.Writer
	mu            sync.Mutex
	afterRuns     func()
	afterRequests func()
	deleteRequest func(context.Context, contracts.CIHead, uint64) error
	afterCarriage func(cistore.Carriage)
	afterClear    func(bool)
}

func (w *proofWriter) hook(get func() func()) {
	w.mu.Lock()
	f := get()
	w.mu.Unlock()
	if f != nil {
		f()
	}
}

func (w *proofWriter) RecordRuns(ctx context.Context, observations []contracts.CIObservation) (bool, error) {
	changed, err := w.Writer.RecordRuns(ctx, observations)
	if err == nil {
		w.hook(func() func() { return w.afterRuns })
	}
	return changed, err
}

func (w *proofWriter) VerifyRequests(ctx context.Context) ([]contracts.CIVerifyRequest, error) {
	requests, err := w.Writer.VerifyRequests(ctx)
	if err == nil {
		w.hook(func() func() { return w.afterRequests })
	}
	return requests, err
}

func (w *proofWriter) DoneVerifying(ctx context.Context, head contracts.CIHead, revision uint64) error {
	w.mu.Lock()
	deleteRequest := w.deleteRequest
	w.mu.Unlock()
	if deleteRequest != nil {
		return deleteRequest(ctx, head, revision)
	}
	return w.Writer.DoneVerifying(ctx, head, revision)
}

func (w *proofWriter) CarriesHead(owner, repo, number, sha string) (cistore.Carriage, error) {
	carriage, err := w.Writer.CarriesHead(owner, repo, number, sha)
	w.mu.Lock()
	after := w.afterCarriage
	w.mu.Unlock()
	if err == nil && after != nil {
		after(carriage)
	}
	return carriage, err
}

func (w *proofWriter) ClearVerifyStop(ctx context.Context, head contracts.CIHead, stop cistore.VerifyStop, stream int64) (bool, error) {
	cleared, err := w.Writer.ClearVerifyStop(ctx, head, stop, stream)
	w.mu.Lock()
	after := w.afterClear
	w.mu.Unlock()
	if err == nil && after != nil {
		after(cleared)
	}
	return cleared, err
}

// interposeProofWriter binds the real writer once and puts a proofWriter over it in the way of the
// reads and the reconcile.
func (h *harness) interposeProofWriter() *proofWriter {
	h.t.Helper()
	writer, err := h.opener()
	if err != nil {
		h.t.Fatalf("bind the real proof writer: %v", err)
	}
	interposed := &proofWriter{Writer: writer}
	h.setOpen(func() (reads.Writer, error) { return interposed, nil })
	return interposed
}

// putProofRecord writes state as the head's record, as another writer would.
func (h *harness) putProofRecord(state cistore.State) uint64 {
	h.t.Helper()
	body, err := json.Marshal(state)
	if err != nil {
		h.t.Fatalf("encode the interleaved record: %v", err)
	}
	revision, err := h.ci.Put(cistore.Key(state.Owner, state.Repo, state.Number, state.SHA), body)
	if err != nil {
		h.t.Fatalf("write the interleaved record: %v", err)
	}
	return revision
}

// requireProofHold requires request's unanswered hold: its claim, its episode, no answer, no stop,
// no settlement, and the request listed.
func (h *harness) requireProofHold(request contracts.CIVerifyRequest) {
	h.t.Helper()
	number, _ := strconv.ParseInt(request.Head.Number, 10, 64)
	state, _ := h.recordAt(number, request.Head.SHA)
	if state == nil || state.Claim == nil || state.Claim.ID != request.ClaimID || state.Generation != request.Episode ||
		state.VerifiedRev != 0 || state.VerifyStopped != "" || state.SettledEmitted || !h.listing().holds(request.Head, request.Revision) {
		h.t.Fatalf("request %+v lost its unanswered hold: %+v", request, state)
	}
}

// requireProofStop requires request's episode stopped without an answer.
func (h *harness) requireProofStop(request contracts.CIVerifyRequest) cistore.State {
	h.t.Helper()
	state, _, ok := h.record()
	if !ok || state.Claim != nil || state.Generation <= request.Episode || state.VerifyStopped == "" || state.VerifiedRev != 0 || state.SettledEmitted {
		h.t.Fatalf("request %+v was not stopped without an answer: %+v", request, state)
	}
	return state
}

// requireProofRequestGone waits for request to leave the listing.
func (h *harness) requireProofRequestGone(request contracts.CIVerifyRequest) {
	h.t.Helper()
	testwait.Until(h.t, "the retired request to leave the listing", func() (listed, bool) {
		got := h.listing()
		return got, got.Err == nil && !got.holds(request.Head, request.Revision)
	})
}

// proofEpisodeErrors counts the listener's ERRORs that name request revision.
func (h *harness) proofEpisodeErrors(revision uint64) int {
	h.t.Helper()
	count := 0
	for _, line := range logtest.JSONLines(h.t, h.loopLogs.String()) {
		if line["level"] == "ERROR" && line["request"] != nil && number(h.t, line, "request") == int(revision) {
			count++
		}
	}
	return count
}

// requireNoProofErrors requires that the listener logged no ERROR.
func (h *harness) requireNoProofErrors() {
	h.t.Helper()
	for _, line := range logtest.JSONLines(h.t, h.loopLogs.String()) {
		if line["level"] == "ERROR" {
			h.t.Fatalf("retired episodes logged an ERROR:\n%s", h.loopLogs.String())
		}
	}
}

// duringProofRead holds the GitHub request of path until change has run, while pass runs.
func (h *harness) duringProofRead(path string, pass func(), change func()) {
	h.t.Helper()
	entered, released, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var enter, release sync.Once
	unhold := func() { release.Do(func() { close(released) }) }
	h.t.Cleanup(unhold)
	h.github.Before(func(request *http.Request) {
		if request.URL.Path == path {
			enter.Do(func() {
				close(entered)
				select {
				case <-released:
				case <-request.Context().Done():
				}
			})
		}
	})
	go func() {
		defer close(ended)
		pass()
	}()
	testwait.Receive(h.t, "the GitHub read at "+path, entered)
	change()
	unhold()
	testwait.Receive(h.t, "the pass after the interleaved GitHub read", ended)
	h.github.Before(nil)
}

// pullTimeout fails the named pull request's read as its own deadline would, and sends every other
// request to base: a failed attempt, not the pass's end.
type pullTimeout struct{ base http.RoundTripper }

func (p pullTimeout) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := p.base.RoundTrip(request)
	if request.URL.Path != namedPullPath || err != nil {
		return response, err
	}
	_ = response.Body.Close()
	return nil, fmt.Errorf("the named pull request's read gave up at its deadline: %w", os.ErrDeadlineExceeded)
}

func (h *harness) timeoutProofPull() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.transport = pullTimeout{base: h.github.Transport()}
}

// requireProofReads pins every complete base/probe read and this PR's named-pull reads.
// other is declared by the row: reconcile list calls and another PR's named read, never traffic
// observed by the fake. Partial reads have their own explicit path/total assertions.
func (h *harness) requireProofReads(whole, probes, pulls, other int) {
	h.t.Helper()
	h.requireActionsProbes(probes)
	for path, want := range map[string]int{checkRunsPath: whole, checkSuitesPath: whole, statusesPath: whole, namedPullPath: pulls} {
		if got := h.github.Count(path); got != want {
			h.t.Errorf("GitHub received %d reads of %s, want %d", got, path, want)
		}
	}
	if got, want := len(h.github.Received()), 3*whole+3*probes+pulls+other; got != want {
		h.t.Errorf("GitHub received %d requests, want %d", got, want)
	}
}

// assertRunningSuiteReads requires whole reads of the head's three lists and pulls reads of its
// pull request, and no other GitHub request: the processor mints no token, Cipher does.
func (h *harness) assertRunningSuiteReads(whole, probes, pulls int) {
	h.t.Helper()
	h.requireProofReads(whole, probes, pulls, 0)
}

// Every row declares probes from its intended verify path, not received traffic. Ordinary and
// restoration whole reads have zero probes. Each one-page probe always costs exactly three GETs.
func (h *harness) requireActionsProbes(probes int) {
	h.t.Helper()
	root := "/repos/" + gitHubRepository + "/actions/runs"
	for _, path := range []string{root, root + "/47899819869", root + "/47899819869/attempts/1/jobs"} {
		if got := h.github.Count(path); got != probes {
			h.t.Errorf("GitHub received %d Actions reads of %s, want %d", got, path, probes)
		}
	}
	if got := h.github.CountWhere(func(request proctest.Received) bool { return strings.Contains(request.Path, "/actions/") }); got != 3*probes {
		h.t.Errorf("GitHub received %d Actions requests, want 3*%d", got, probes)
	}
}

// makeProofTTLOld makes the head's last observation an hour old, the bucket's TTL in these rows.
func (h *harness) makeProofTTLOld() {
	h.t.Helper()
	state, _, ok := h.record()
	if !ok || state.Claim == nil {
		h.t.Fatal("the TTL-old schedule needs the listener's real claim")
	}
	state.LastEventAt = h.ciClock.Now().Add(-time.Hour).UnixMilli()
	h.putProofRecord(state)
}

// recreateProofBucket deletes the CI bucket and makes it again as the listener makes it, and moves
// the test's handle to it. It moves no listener.
func (h *harness) recreateProofBucket() {
	h.t.Helper()
	if err := h.bus.JS().DeleteKeyValue(bus.CIStateBucket); err != nil {
		h.t.Fatalf("delete the CI bucket: %v", err)
	}
	testnats.RecreateKeyValue(h.t, h.bus.JS(), &nats.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: nats.FileStorage, TTL: time.Hour})
	ci, err := bus.OpenKeyValue(h.ctx, h.bus.Conn, h.bus.JS(), bus.CIStateBucket)
	if err != nil {
		h.t.Fatalf("bind the recreated CI bucket: %v", err)
	}
	h.ci = ci
}

// ciStream is the CI bucket's stream identity now.
func (h *harness) ciStream() int64 {
	h.t.Helper()
	info, err := h.bus.JS().StreamInfo("KV_" + bus.CIStateBucket)
	if err != nil {
		h.t.Fatalf("read the CI bucket's stream: %v", err)
	}
	return info.Created.UnixNano()
}

// closeProofGate closes one gate a GitHub read must pass: "cancellation" ends the pass's context,
// "installation" holds the installation's shared backoff an hour, and "stop" gives the budget an
// answer that shows 90% of the installation's limit used, its reset an hour on (the 80% stop).
func (h *harness) closeProofGate(gate string, cancel context.CancelFunc) {
	h.t.Helper()
	switch gate {
	case "cancellation":
		cancel()
	case "installation":
		if err := h.budget.Hold(installation, h.ciClock.Now().Add(time.Hour)); err != nil {
			h.t.Fatalf("hold the installation's backoff: %v", err)
		}
	case "stop":
		header := http.Header{}
		header.Set("X-RateLimit-Limit", "100")
		header.Set("X-RateLimit-Used", "90")
		header.Set("X-RateLimit-Remaining", "10")
		header.Set("X-RateLimit-Reset", strconv.FormatInt(h.ciClock.Now().Add(time.Hour).Unix(), 10))
		h.budget.Answered(installation, http.StatusOK, header, nil)
	default:
		h.t.Fatalf("no gate %q", gate)
	}
}

// head is pull request number at a head commit of its own.
func headOf(number int64) string { return fmt.Sprintf("%040x", number) }

// unrecordedRetryAfter is the reconcile's wait after the reads-th read in a row of a head whose
// record carries nothing.
func unrecordedRetryAfter(reads int) time.Duration {
	wait := reconcile.UnrecordedRetry
	for i := 1; i < reads && wait < reconcile.UnrecordedRetryMax; i++ {
		wait *= 2
	}
	return min(wait, reconcile.UnrecordedRetryMax)
}

// callLines is the call lines the reads and the reconcile logged of path.
func (h *harness) callLines(path string) []map[string]any {
	h.t.Helper()
	var found []map[string]any
	template := github.Template(path)
	for _, line := range h.lines(github.CallLine) {
		if line["template"] == template {
			found = append(found, line)
		}
	}
	return found
}

// contains reports whether the reads' and the reconcile's logs hold text.
func (h *harness) logged(text string) bool { return strings.Contains(h.logs.String(), text) }
