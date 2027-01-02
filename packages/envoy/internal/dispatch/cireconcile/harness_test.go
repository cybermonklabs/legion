package cireconcile

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/cirecord/cirecordtest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/webhooktest"
)

const (
	rowOwner         = "acme"
	rowName          = "widgets"
	rowRepository    = rowOwner + "/" + rowName
	gitHubOwner      = "Acme"
	gitHubName       = "Widgets"
	gitHubRepository = gitHubOwner + "/" + gitHubName
	repositoryID     = 4242

	pullNumber = "7"
	headSHA    = "abcdef1234567890abcdef1234567890abcdef12"

	fixtureVerdictApp = verdictApp
	otherApp          = 98765

	webhookSecret = "cireconcile-secret"
)

const checksSubject = "notifications.github." + gitHubOwner + "." + gitHubName + ".pr." + pullNumber + ".checks"

const (
	checkRunsPath   = "/repos/" + gitHubRepository + "/commits/" + headSHA + "/check-runs"
	checkSuitesPath = "/repos/" + gitHubRepository + "/commits/" + headSHA + "/check-suites"
)

var verdictAppID = strconv.Itoa(fixtureVerdictApp)

var harnessStart = time.Date(2026, time.November, 5, 3, 0, 0, 0, time.UTC)

const (
	listenerDebounce    = 5 * time.Second
	listenerTick        = time.Second
	listenerExpirySweep = time.Hour
)

type harness struct {
	t              *testing.T
	ctx            context.Context
	github         *fakeGitHub
	pool           *store.Pool
	bus            *envoybustest.Client
	listenerBus    *envoybustest.Client
	listener       *cirecordtest.Store
	webhook        http.HandlerFunc
	logs           *syncBuffer
	reconciler     *Reconciler
	verdict        string
	issues         int
	verify         bool
	mergeWindowApp string
	loopLogs       *syncBuffer
	stopLoop       func()
	defaults       int
	bound          *clocktest.Fake
	ciClock        *clocktest.Fake
	sweepAt        time.Time
	summary        *summaryWitness
	ci             envoybustest.KeyValue
	giveUp         context.Context
	natsGiveUp     context.Context
}

func newHarness(t *testing.T, verdict string) *harness {
	t.Helper()
	h := newHarnessBeforeTheListener(t, verdict)
	h.startListener()
	return h
}

func newVerifyHarness(t *testing.T, verdict string) *harness {
	t.Helper()
	return newVerifyHarnessOn(t, verdict, testnats.URL(t))
}

func newVerifyHarnessOn(t *testing.T, verdict, uri string, options ...envoybustest.ConnectOption) *harness {
	t.Helper()
	h := newHarnessOn(t, verdict, uri, options...)
	h.verify = true
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.startListener()
	return h
}

func (h *harness) verifyPass() {
	h.t.Helper()
	h.reconciler.Verify(h.ctx)
}

func (h *harness) clockAt(start time.Time) (advance func(time.Duration)) {
	now := start
	h.reconciler.now = func() time.Time { return now }
	return func(by time.Duration) { now = now.Add(by) }
}

func newHarnessBeforeTheListener(t *testing.T, verdict string) *harness {
	t.Helper()
	return newHarnessOn(t, verdict, testnats.URL(t))
}

func newHarnessOn(t *testing.T, verdict, uri string, options ...envoybustest.ConnectOption) *harness {
	t.Helper()
	ctx := t.Context()
	database := storetest.Open(t)
	urls := []string{uri}
	envoybustest.ProvisionStream(t, urls, testnatsstream.Settings{})
	client, err := envoybustest.Connect(urls, options...)
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	t.Cleanup(client.Close)

	logs := &syncBuffer{}
	limits := ratelimit.New(database.Pool)
	github := newFakeGitHub(t)
	ciClock := clocktest.New(harnessStart)
	h := &harness{
		t:       t,
		ctx:     ctx,
		github:  github,
		pool:    database.Pool,
		bus:     client,
		logs:    logs,
		verdict: verdict,
		ciClock: ciClock,
		reconciler: &Reconciler{
			Pool:         database.Pool,
			GitHub:       github.client(limits),
			Limits:       limits,
			VerdictAppID: verdict,
			Logger:       slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
			Pace:         0,
			now:          ciClock.Now,
		},
		giveUp:     testwait.Context(t),
		natsGiveUp: testnats.Context(t),
	}
	h.listenerBus = client
	h.reconciler.Open = h.openWriter(h.ciClock.Now)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the Reconciler logged:\n%s", logs.String())
		}
	})
	return h
}

func (h *harness) openWriter(now func() time.Time, watchOptions ...cirecordtest.WatchOption) func() (Writer, error) {
	requests := cirecord.NewVerifyWatch(logging.New("writer"), watchOptions...)
	h.t.Cleanup(func() { requests.End(h.natsGiveUp) })
	stamps := cirecord.WithWriterClock(clocktest.TimeoutsAtGiveUp(h.t, clocktest.WithNow(clock.Real(), now)))
	return func() (Writer, error) {
		writer, err := cirecord.OpenWriter(h.bus.Connection(), h.bus.JS(), logging.New("writer"), requests, stamps)
		if err != nil {
			return nil, err
		}
		return writer, nil
	}
}

func (h *harness) boundByTheTest() {
	h.bound = clocktest.New(harnessStart)
	h.reconciler.passClock = checkedPassClock{Clock: h.bound, h: h}
}

type checkedPassClock struct {
	clock.Clock
	h *harness
}

func (c checkedPassClock) WithTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if want := c.h.reconciler.PassTimeout; timeout != want {
		c.h.t.Errorf("the pass bound itself at %s, want its PassTimeout, %s", timeout, want)
	}
	return c.Clock.WithTimeout(ctx, timeout)
}

func (h *harness) boundEndsAtTheStall() {
	h.boundByTheTest()
	h.github.atStall(h.endBound)
}

func (h *harness) endBound() {
	armed, moved := h.bound.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) != 1 {
			return now, false
		}
		return armed[0], true
	})
	if !moved {
		h.t.Errorf("the test ended the pass's bound with %d deadlines pending, want the one its pass armed: %v", len(armed), armed)
	}
}

func (h *harness) startListener(options ...cirecordtest.Option) {
	h.t.Helper()
	h.startListenerWithPublisher(h.bus, options...)
}

func (h *harness) startListenerWithPublisher(publisher cirecordtest.Publisher, options ...cirecordtest.Option) {
	h.t.Helper()
	h.summary = &summaryWitness{records: map[string]scheduledRecord{}, ended: make(chan struct{})}
	options = append([]cirecordtest.Option{cirecordtest.WithReplicas(1), cirecordtest.WithTTL(time.Hour),
		cirecordtest.WithClock(clocktest.TimeoutsAtGiveUp(h.t, h.ciClock)), cirecordtest.WithVerify(h.verify),
		observedBy(h.t, h.summary), cirecordtest.WithMergeWindowApp(h.mergeWindowApp), cirecordtest.WithVerdictApp(h.verdict)}, options...)
	listener := cirecordtest.OpenStore(h.t, envoybustest.Fixture(h.listenerBus.Conn), options...)
	ci, err := envoybustest.OpenKeyValue(h.giveUp, h.bus.Conn, h.bus.JS(), cievidence.BucketName)
	if err != nil {
		h.t.Fatalf("open the CI bucket: %v", err)
	}
	h.ci = ci
	if err := listener.WaitForCacheReady(h.giveUp); err != nil {
		h.t.Fatalf("the listener's cache is not ready: %v", err)
	}
	loop, endLoop := context.WithCancel(h.ctx)
	h.t.Cleanup(endLoop)
	h.loopLogs = &syncBuffer{}
	h.sweepAt = h.ciClock.Now().Add(listenerExpirySweep)
	ended := cirecordtest.StartSummaryLoop(loop, listener, publisher, listenerDebounce, listenerTick,
		metrics.New().NewGauge("held", ""), logging.NewWithWriter("loop", h.loopLogs))
	h.stopLoop = func() {
		endLoop()
		<-ended
	}
	h.ciClock.AwaitArmedAt(h.t, "the listener's expiry sweep's next read of the bucket's MaxAge", h.sweepAt)
	h.listener = listener
	h.webhook = webhooktest.GitHubHandler(webhookSecret, "@legion", h.verdict, h.bus, listener)
}

func (h *harness) driveLoop(until time.Time) bool {
	h.t.Helper()
	ended := h.summary.passEnd()
	var at time.Time
	var swept, passed bool
	_, moved := h.ciClock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 || armed[0].After(until) {
			return now, false
		}
		at = armed[0]
		due := 0
		for _, deadline := range armed {
			if deadline.Equal(at) {
				due++
			}
		}
		swept = at.Equal(h.sweepAt)
		passed = !swept || due > 1
		return at, true
	})
	if !moved {
		return false
	}
	if swept {
		h.sweepAt = at.Add(listenerExpirySweep)
		h.ciClock.AwaitArmedAt(h.t, "the listener's expiry sweep's read after the one at "+at.String(), h.sweepAt)
	}
	if !passed {
		return true
	}
	testwait.Receive(h.t, "the end of the summary loop's pass at the moment its clock was moved to", ended)
	if err := h.bus.Conn.FlushWithContext(h.natsGiveUp); err != nil {
		h.t.Fatalf("flush the bus after a pass of the summary loop: %v", err)
	}
	return true
}

func (h *harness) loopStep() time.Time {
	return h.ciClock.Now().Add(listenerDebounce + listenerTick)
}

func drivenUntil[T any](h *harness, what string, read func() (T, bool)) T {
	h.t.Helper()
	return testwait.Until(h.t, what, func() (drivenRead[T], bool) {
		for {
			value, holds := read()
			if holds {
				return drivenRead[T]{Read: value}, true
			}
			moved := h.driveLoop(h.loopStep())
			if !moved || h.giveUp.Err() != nil {
				return drivenRead[T]{Read: value, Moved: moved, Armed: h.ciClock.Armed()}, false
			}
		}
	}).Read
}

type drivenRead[T any] struct {
	Read  T
	Moved bool
	Armed []time.Time
}

// One answer mints the installation's token and the others wait for it, on no clock. So a simulation
// whose time moves only once every answer waits on its clock needs the token before it starts.
func (h *harness) mintToken(r *Reconciler) {
	h.t.Helper()
	if _, _, err := r.GitHub.RepositoryTokenWithStatuses(h.ctx, gitHubOwner, gitHubName); err != nil {
		h.t.Fatalf("mint the installation token the answers share: %v", err)
	}
}

func (h *harness) replica() *Reconciler {
	h.t.Helper()
	limits := ratelimit.New(h.pool)
	return &Reconciler{
		Pool:         h.pool,
		GitHub:       h.github.client(limits),
		Limits:       limits,
		Open:         h.openWriter(h.ciClock.Now),
		VerdictAppID: h.verdict,
		Logger:       slog.New(slog.NewJSONHandler(&syncBuffer{}, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Pace:         0,
		now:          h.ciClock.Now,
	}
}

func (h *harness) restart() {
	h.t.Helper()
	fresh := h.replica()
	fresh.Logger, fresh.now = h.reconciler.Logger, h.reconciler.now
	h.reconciler = fresh
}

var longAgo = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

func (h *harness) databaseTime(ago time.Duration) time.Time {
	h.t.Helper()
	var at time.Time
	if err := h.pool.QueryRow(h.ctx, `select now() - make_interval(secs => $1)`, ago.Seconds()).Scan(&at); err != nil {
		h.t.Fatalf("read the database's clock less %s: %v", ago, err)
	}
	return at
}

func (h *harness) seedHead(repository string, number int64, sha, state string, eventAt time.Time) {
	h.t.Helper()
	read := h.databaseTime(0)
	if err := delivery.UpsertPullRequestHead(h.ctx, h.pool, nil, delivery.PullRequestHead{
		Repo: repository, Number: int(number), HeadSHA: sha, HeadRef: fmt.Sprintf("topic-%d", number), BaseRef: "main",
		State: state, AttributionSource: "none", AttributionComplete: true, Title: "the work",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repository, number), EventAt: &eventAt, CheckedAt: &read,
	}); err != nil {
		h.t.Fatalf("store the head row of %s#%d: %v", repository, number, err)
	}
}

func (h *harness) ciReadSHA(repository string, number int64) string {
	h.t.Helper()
	var sha *string
	if err := h.pool.QueryRow(h.ctx, `select ci_read_sha from pull_request_heads where repo = $1 and number = $2`, repository, number).Scan(&sha); err != nil {
		h.t.Fatalf("read the CI read of %s#%d: %v", repository, number, err)
	}
	if sha == nil {
		return ""
	}
	return *sha
}

func (h *harness) listHead() {
	h.listHeads(fakePull{number: 7, sha: headSHA})
}

func (h *harness) listHeads(pulls ...fakePull) {
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	for _, pull := range pulls {
		h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
	}
}

func head(number int64) fakePull {
	return fakePull{number: number, sha: fmt.Sprintf("%040x", number)}
}

func heads(count int64) []fakePull {
	made := make([]fakePull, 0, count)
	for number := int64(1); number <= count; number++ {
		made = append(made, head(number))
	}
	return made
}

func runsOf(pull fakePull) string {
	return "/repos/" + gitHubRepository + "/commits/" + pull.sha + "/check-runs"
}

func suitesOf(pull fakePull) string {
	return "/repos/" + gitHubRepository + "/commits/" + pull.sha + "/check-suites"
}

func (h *harness) firstRunReads(from int, pulls ...fakePull) []int64 {
	h.t.Helper()
	unread := make(map[string]int64, len(pulls))
	for _, pull := range pulls {
		unread[runsOf(pull)] = pull.number
	}
	var order []int64
	for _, request := range h.github.received()[from:] {
		path, _, _ := strings.Cut(request.url, "?")
		if number, ok := unread[path]; ok {
			order = append(order, number)
			delete(unread, path)
		}
	}
	return order
}

func (h *harness) pass() {
	h.t.Helper()
	h.reconciler.Pass(h.ctx)
}

func (h *harness) clearLimits() {
	h.t.Helper()
	ratelimittest.ClearLimits(h.t, &store.Store{Pool: h.pool})
}

func (h *harness) subscribe() *nats.Subscription {
	h.t.Helper()
	sub, err := h.bus.Conn.SubscribeSync(checksSubject)
	if err != nil {
		h.t.Fatalf("subscribe to %s: %v", checksSubject, err)
	}
	h.t.Cleanup(func() { _ = sub.Unsubscribe() })
	return sub
}

func (h *harness) settlement(sub *nats.Subscription, why string) cirecord.Summary {
	h.t.Helper()
	var message *nats.Msg
	drivenUntil(h, why+": a settlement of the head", func() (string, bool) {
		waiting, _, err := sub.Pending()
		if err != nil {
			h.t.Fatalf("%s: read the settlements waiting: %v", why, err)
		}
		if waiting > 0 {
			next, err := sub.NextMsgWithContext(h.giveUp)
			if err != nil {
				h.t.Fatalf("%s: reading the settlement published failed: %v", why, err)
			}
			message = next
			return "a settlement waiting", true
		}
		return "no settlement waiting", false
	})
	var envelope contracts.Envelope
	if err := json.Unmarshal(message.Data, &envelope); err != nil {
		h.t.Fatalf("%s: the settlement is not an envelope: %v", why, err)
	}
	var summary cirecord.Summary
	if err := json.Unmarshal([]byte(envelope.Payload), &summary); err != nil {
		h.t.Fatalf("%s: the settlement's payload is not JSON: %v\n%s", why, err, envelope.Payload)
	}
	return summary
}

func (h *harness) noSettlement(sub *nats.Subscription, why string) {
	h.t.Helper()
	h.noSettlementAt(sub, why, gitHubOwner, gitHubName, pullNumber)
}

func (h *harness) settledRecord() (cirecord.State, uint64) {
	h.t.Helper()
	return h.settledRecordAt(gitHubRepository, 7, headSHA)
}

func (h *harness) settledRecordAt(repository string, number int64, sha string) (cirecord.State, uint64) {
	h.t.Helper()
	owner, name, _ := strings.Cut(repository, "/")
	key := cirecord.Key(owner, name, strconv.FormatInt(number, 10), sha)
	read := drivenUntil(h, fmt.Sprintf("the record of %s#%d settled, unclaimed, and filed idle at the revision the bucket holds by a completed pass of the summary loop", repository, number),
		func() (settledRead, bool) {
			state, revision := h.recordAt(repository, number, sha)
			note, reported, completed := h.summary.record(key)
			read := settledRead{Revision: revision, Decision: note.kind}
			if state != nil {
				read.State = *state
			}
			settled := state != nil && state.SettledEmitted && state.Claim == nil &&
				reported && note.kind == "idle" && decidedOn(note, completed, revision)
			return read, settled
		})
	return read.State, read.Revision
}

type settledRead struct {
	State    cirecord.State
	Revision uint64
	Decision string
}

func (h *harness) record() (state cirecord.State, revision uint64, ok bool) {
	h.t.Helper()
	entry, err := h.ci.Get(cirecord.Key(gitHubOwner, gitHubName, pullNumber, headSHA))
	if err != nil {
		return cirecord.State{}, 0, false
	}
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		h.t.Fatalf("the record is not JSON: %v", err)
	}
	return state, entry.Revision(), true
}

func (h *harness) recordOf(pull fakePull, number int64) *cirecord.State {
	h.t.Helper()
	return h.stateAt(gitHubRepository, number, pull.sha)
}

func (h *harness) stateAt(repository string, number int64, sha string) *cirecord.State {
	h.t.Helper()
	state, _ := h.recordAt(repository, number, sha)
	return state
}

func (h *harness) recordAt(repository string, number int64, sha string) (*cirecord.State, uint64) {
	h.t.Helper()
	owner, name, ok := strings.Cut(repository, "/")
	if !ok {
		h.t.Fatalf("%q is no owner/name", repository)
	}
	entry, err := h.ci.Get(cirecord.Key(owner, name, strconv.FormatInt(number, 10), sha))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return nil, 0
	}
	if err != nil {
		h.t.Fatalf("read the CI record of %s#%d at %s: %v", repository, number, sha, err)
	}
	var state cirecord.State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		h.t.Fatalf("the record is not JSON: %v", err)
	}
	return &state, entry.Revision()
}

func (h *harness) putRecordAt(owner, repo string, pull fakePull, st cirecord.State) {
	h.t.Helper()
	st.Owner, st.Repo, st.Number, st.SHA = owner, repo, strconv.FormatInt(pull.number, 10), pull.sha
	st.Schema, st.Generation = 1, 1
	raw, err := json.Marshal(st)
	if err != nil {
		h.t.Fatalf("encode the record of %s/%s#%d: %v", owner, repo, pull.number, err)
	}
	if _, err := h.ci.Put(cirecord.Key(owner, repo, st.Number, pull.sha), raw); err != nil {
		h.t.Fatalf("store the record of %s/%s#%d: %v", owner, repo, pull.number, err)
	}
}

func (h *harness) completedRecord() cirecord.State {
	return cirecord.State{
		RunsWhole: true,
		Checks: map[string]cirecord.Check{
			"ci-ok": {Name: "ci-ok", CheckRunID: 1, URL: "https://github.com/" + gitHubRepository + "/runs/1", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-05T03:01:00Z"},
		},
		Suites:      map[string]cirecord.Suite{},
		LastEventAt: h.ciClock.Now().UnixMilli(),
	}
}

const runningRunID = 3000

func (h *harness) runningRecord() cirecord.State {
	return cirecord.State{
		RunsWhole: true,
		Checks: map[string]cirecord.Check{
			"ci-ok": {Name: "ci-ok", CheckRunID: runningRunID, URL: fmt.Sprintf("https://github.com/%s/runs/%d", gitHubRepository, runningRunID), Status: "in_progress", ObservedAt: "2026-11-05T03:01:00Z"},
		},
		Suites:      map[string]cirecord.Suite{},
		LastEventAt: h.ciClock.Now().UnixMilli(),
	}
}

func (h *harness) approvalRecord() cirecord.State {
	return cirecord.State{
		RunsWhole: true,
		Checks:    map[string]cirecord.Check{},
		Suites: map[string]cirecord.Suite{
			"900": {ID: "900", AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "action_required", ObservedAt: "2026-11-05T02:55:00Z", NoPullRequest: true},
		},
		LastEventAt: h.ciClock.Now().UnixMilli(),
	}
}

func (h *harness) marked(st cirecord.State) cirecord.State {
	st.Webhook, st.WebhookAt = true, h.ciClock.Now().UnixMilli()
	return st
}

const (
	startMissingLine = "ci reconcile start: no record for head"
	startSummaryLine = "ci reconcile start: records read"
	startRollupsLine = "ci reconcile start: rollups read"
	repairedLine     = "ci reconcile repaired a head's CI record"
)

func startSummary(t *testing.T, h *harness) map[string]any {
	t.Helper()
	lines := h.lines(startSummaryLine)
	if len(lines) != 1 {
		t.Errorf("the process logged %d start summaries, want one:\n%s", len(lines), h.logs.String())
		return nil
	}
	return lines[0]
}

func wantStartCounts(t *testing.T, summary map[string]any, inspected, missing, uncarried int, complete bool) {
	t.Helper()
	if summary == nil {
		return
	}
	got := [3]int{number(t, summary, "heads_inspected"), number(t, summary, "records_missing"), number(t, summary, "records_uncarried")}
	if got != [3]int{inspected, missing, uncarried} || summary["complete"] != complete {
		t.Errorf("the start summary is %v, want heads_inspected %d, records_missing %d, records_uncarried %d, complete %t",
			summary, inspected, missing, uncarried, complete)
	}
}

func wantStartMissing(t *testing.T, h *harness, numbers ...int64) {
	t.Helper()
	lines := h.lines(startMissingLine)
	named := map[float64]bool{}
	for _, line := range lines {
		pr, _ := line["pr"].(float64)
		named[pr] = true
	}
	ok := len(lines) == len(numbers)
	for _, n := range numbers {
		ok = ok && named[float64(n)]
	}
	if !ok {
		t.Errorf("the start read named %d heads missing: %v; want exactly pull requests %v", len(lines), lines, numbers)
	}
}

type rollupCounts struct {
	heads, queries, concluded, pending, none, unread int
}

func startRollups(t *testing.T, h *harness) map[string]any {
	t.Helper()
	lines := h.lines(startRollupsLine)
	if len(lines) != 1 {
		t.Errorf("the process logged %d rollups lines, want one", len(lines))
		return nil
	}
	return lines[0]
}

func wantRollups(t *testing.T, line map[string]any, want rollupCounts) {
	t.Helper()
	if line == nil {
		return
	}
	got := rollupCounts{
		heads:     number(t, line, "heads"),
		queries:   number(t, line, "queries"),
		concluded: number(t, line, "concluded"),
		pending:   number(t, line, "pending"),
		none:      number(t, line, "none"),
		unread:    number(t, line, "unread"),
	}
	if got != want {
		t.Errorf("the rollups line is %v, want %+v", line, want)
	}
}

func (h *harness) post(event, body, delivery string) {
	h.t.Helper()
	if code, answer := h.serve(event, body, delivery); code != http.StatusOK {
		h.t.Fatalf("the webhook answered %d: %s", code, answer)
	}
}

func (h *harness) serve(event, body, delivery string) (int, string) {
	h.t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(body))
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-GitHub-Event", event)
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write([]byte(body))
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	recorder := httptest.NewRecorder()
	testwait.Returns(h.t, "the listener's webhook handler to answer the "+event+" delivery "+delivery, func() {
		h.webhook.ServeHTTP(recorder, request)
	})
	return recorder.Code, recorder.Body.String()
}

func (h *harness) lines(msg string) []map[string]any {
	h.t.Helper()
	var found []map[string]any
	for _, text := range strings.Split(strings.TrimSpace(h.logs.String()), "\n") {
		if text == "" {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(text), &fields); err != nil {
			h.t.Fatalf("a log line is not JSON: %v\n%s", err, text)
		}
		if fields["msg"] == msg {
			found = append(found, fields)
		}
	}
	return found
}

func (h *harness) passLine() map[string]any {
	h.t.Helper()
	lines := h.lines("ci reconcile pass")
	if len(lines) == 0 {
		h.t.Fatalf("no pass line was logged:\n%s", h.logs.String())
	}
	return lines[len(lines)-1]
}

func (h *harness) logged(text string) bool {
	return strings.Contains(h.logs.String(), text)
}

func number(t *testing.T, line map[string]any, field string) int {
	t.Helper()
	value, ok := line[field].(float64)
	if !ok {
		t.Fatalf("the pass line has no %s: %v", field, line)
	}
	return int(value)
}

type syncBuffer = logtest.Buffer
