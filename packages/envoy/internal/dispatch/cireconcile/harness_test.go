package cireconcile

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
)

// The repository every test below reconciles. The row is what a project's default repository or
// an issue's own holds, lower-cased as both are stored; gitHubOwner and gitHubName are what GitHub
// itself answers with, in its own casing, and every record and every settlement is keyed by those
// rather than the row's.
const (
	rowRepository    = "acme/widgets"
	gitHubOwner      = "Acme"
	gitHubName       = "Widgets"
	gitHubRepository = gitHubOwner + "/" + gitHubName
	repositoryID     = 4242

	pullNumber = "7"
	headSHA    = "abcdef1234567890abcdef1234567890abcdef12"

	// The review App's id, and another App's, as GitHub's own JSON carries them: a number.
	reviewerApp = 15368
	otherApp    = 98765

	webhookSecret = "cireconcile-secret"
)

// checksSubject is where the listener publishes the head's settlement: the owner and name GitHub
// gave, which is why a pass keyed from the lower-cased row would settle somewhere else.
const checksSubject = "notifications.github." + gitHubOwner + "." + gitHubName + ".pr." + pullNumber + ".checks"

// checkRunsPath and checkSuitesPath are the paths of the head's two listings, which a pass reads
// page by page and a test counts the reads of.
const (
	checkRunsPath   = "/repos/" + gitHubRepository + "/commits/" + headSHA + "/check-runs"
	checkSuitesPath = "/repos/" + gitHubRepository + "/commits/" + headSHA + "/check-suites"
)

// reviewerAppID is the review App's id as a Reconciler and the listener's webhook take it: the
// text of the number GitHub's own objects carry.
var reviewerAppID = strconv.Itoa(reviewerApp)

// harness is one test's whole stack: the GitHub stand-in, a Postgres of this test's own with no
// delivery_settings row, the package's shared NATS under a JetStream account of this test's own
// (testnats.URL) carrying the listener's real CI store and its real summary loop, the listener's
// real webhook handler over them, and the reconcile pass.
type harness struct {
	t          *testing.T
	ctx        context.Context
	github     *fakeGitHub
	pool       *store.Pool
	bus        *bus.Client
	listener   *cistore.Store
	webhook    http.HandlerFunc
	logs       *syncBuffer
	reconciler *Reconciler
	// reviewer is the review App's id this test's listener and pass were built with, which
	// startListener needs for the webhook handler it mounts.
	reviewer string
	// verdict is the verdict App's id this test's listener was built with, "" for none:
	// startListener gives it to the webhook handler, as cmd/listener does.
	verdict string
	// issues counts the issues issueInRepository has recorded, so each one it records has a key
	// and a number of its own without its caller passing them.
	issues int
	// verify says startListener opens the listener's store with ENVOY_CI_VERIFY on
	// (cistore.WithVerify), so its summary loop publishes only after a verify pass answers.
	verify bool
	// loopLogs is what the listener's summary loop logged.
	loopLogs *syncBuffer
	// defaults counts the projects seedProjectDefault has made, so each one it makes has a key of
	// its own.
	defaults int
	// bound is the fake clock this harness's passes put their own bound on where the test ends
	// that bound rather than the wall clock (boundByTheTest), and nil until a test asks for it.
	bound   *clocktest.Fake
	summary *summaryWitness
}

// newHarness is the whole stack with the listener already running, which every test wants but
// the one about a pass that runs before the listener has made the CI bucket.
func newHarness(t *testing.T, reviewer string) *harness {
	t.Helper()
	h := newHarnessBeforeTheListener(t, reviewer)
	h.startListener()
	return h
}

// newVerifyHarness is newHarness with the listener's ENVOY_CI_VERIFY on. GitHub answers a
// repository's installation and identity under any casing of its name, and a verify request names
// the repository as GitHub spells it, where a pass reads it under its lower-cased row;
// the stand-in answers only the names it was given, so it is given GitHub's spelling too.
func newVerifyHarness(t *testing.T, reviewer string) *harness {
	t.Helper()
	return newVerifyHarnessOn(t, reviewer, testnats.URL(t))
}

// newVerifyHarnessOn is newVerifyHarness on the NATS server at uri: a test that stops and starts
// its server passes one of its own (testnats.Start).
func newVerifyHarnessOn(t *testing.T, reviewer, uri string) *harness {
	t.Helper()
	h := newHarnessOn(t, reviewer, uri)
	h.verify = true
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	h.startListener()
	return h
}

// verifyPass runs one pass of the verify loop (Reconciler.Verify).
func (h *harness) verifyPass() {
	h.t.Helper()
	h.reconciler.Verify(h.ctx)
}

// clockAt sets the clock the Reconciler's waits are timed by (Reconciler.now) to start, and
// answers what moves it on. The passes and the verify loop read it on the test's own goroutine.
func (h *harness) clockAt(start time.Time) (advance func(time.Duration)) {
	now := start
	h.reconciler.now = func() time.Time { return now }
	return func(by time.Duration) { now = now.Add(by) }
}

// newHarnessBeforeTheListener is the stack with no CI bucket: NATS is up, so a pass runs, but
// nothing has made envoy_ci_state yet, which is where a Dispatch process booted ahead of the
// listener stands. startListener then makes the bucket, as `envoy-infra buckets` does in a
// deployment.
func newHarnessBeforeTheListener(t *testing.T, reviewer string) *harness {
	t.Helper()
	return newHarnessOn(t, reviewer, testnats.URL(t))
}

// newHarnessOn is newHarnessBeforeTheListener on the NATS server at uri.
func newHarnessOn(t *testing.T, reviewer, uri string) *harness {
	t.Helper()
	ctx := t.Context()
	database := storetest.Open(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("bus connect: %v", err)
	}
	t.Cleanup(client.Close)

	logs := &syncBuffer{}
	limits := ratelimit.New(database.Pool)
	github := newFakeGitHub(t)
	return &harness{
		t:        t,
		ctx:      ctx,
		github:   github,
		pool:     database.Pool,
		bus:      client,
		logs:     logs,
		reviewer: reviewer,
		reconciler: &Reconciler{
			Pool:   database.Pool,
			GitHub: github.client(limits),
			Limits: limits,
			// The writer is bound by the first pass that finds NATS connected and the bucket
			// made, as the running pass binds it, rather than here.
			Open:          openWriter(t, client),
			ReviewerAppID: reviewer,
			Logger:        slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
			// A test waits for no pace.
			Pace: 0,
		},
	}
}

// openWriter is the Open a Reconciler of this harness binds through: cistore's own writer, which
// creates no bucket and so fails until the listener has made one. Every writer it binds shares one
// watch of the verify requests, as every writer of a Dispatch process does (cistore.VerifyWatch),
// and the test's end ends that watch before it closes the client the test connected first.
func openWriter(t *testing.T, client *bus.Client) func() (Writer, error) {
	requests := cistore.NewVerifyWatch(logging.New("writer"))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		requests.End(ctx)
	})
	return func() (Writer, error) {
		writer, err := cistore.OpenWriter(client.Connection(), client.JS(), logging.New("writer"), requests)
		if err != nil {
			return nil, err
		}
		return writer, nil
	}
}

// boundByTheTest gives the pass a fake clock. The test ends its deadline at a held read or write,
// and checkedPassClock checks that production requested the configured PassTimeout.
func (h *harness) boundByTheTest() {
	h.bound = clocktest.New(time.Now())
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

// boundEndsAtTheStall is boundByTheTest with the bound ended at the moment GitHub begins holding
// an answer back (stall, stallQuery): what a GitHub slower than the pass has left comes to, with
// no wait for PassTimeout to pass.
func (h *harness) boundEndsAtTheStall() {
	h.boundByTheTest()
	h.github.atStall(h.endBound)
}

// endBound ends the bound of the pass running now: it moves the fake clock to the one deadline
// pending on it, which that pass armed as it began (boundByTheTest). It fails the test where no
// deadline is pending, which is a pass that put no bound on itself, and where more than one is.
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

// holdWriteUntilTheBoundFalls makes the nth check-run write of this harness's passes, each the
// runs of one head, end the pass's own bound (boundByTheTest, endBound) and wait until the pass
// making it has run out of it. It is a CI bucket slower to answer than the pass has left, which
// is the one thing that can take a pass past its bound in the middle of a page its query
// answered whole: those heads cost no request of their own, so nothing else about them can be
// slow.
//
// The count is the harness's rather than one pass's, so the pass after the one that was held
// writes every head of its own without waiting.
func (h *harness) holdWriteUntilTheBoundFalls(nth int) {
	h.boundByTheTest()
	open := h.reconciler.Open
	writes := 0
	h.reconciler.Open = func() (Writer, error) {
		writer, err := open()
		if err != nil {
			return nil, err
		}
		return &holdingWriter{Writer: writer, hold: func(ctx context.Context) {
			if writes++; writes == nth {
				h.endBound()
				testwait.Receive(h.t, "the end of the pass's context at its bound", ctx.Done())
			}
		}}, nil
	}
}

// holdingWriter is the CI record writer with hold run before each write of a head's check runs
// (holdWriteUntilTheBoundFalls).
type holdingWriter struct {
	Writer
	hold func(ctx context.Context)
}

func (w *holdingWriter) RecordRuns(ctx context.Context, observations []contracts.CIObservation) (bool, error) {
	w.hold(ctx)
	return w.Writer.RecordRuns(ctx, observations)
}

// startListener opens the listener's own store, on a fixture's connection (bustest.Fixture) so it
// makes the bucket, and watches it, and its real summary loop, and mounts the listener's real
// webhook handler over them: the pass's job is to make this listener settle, and a record alone
// does not prove that.
func (h *harness) startListener() {
	h.t.Helper()
	h.summary = &summaryWitness{records: map[string]scheduledRecord{}, wake: make(chan struct{}, 1)}
	listener, err := cistore.Open(h.ctx, bustest.Fixture(h.bus.Conn), logging.New("listener"), cistore.WithReplicas(1), cistore.WithTTL(time.Hour), cistore.WithVerify(h.verify), cistore.WithSummaryObserver(h.summary))
	if err != nil {
		h.t.Fatalf("open the listener's CI store: %v", err)
	}
	if err := listener.WaitForCacheReady(testwait.Context(h.t)); err != nil {
		h.t.Fatalf("the listener's cache is not ready: %v", err)
	}
	loop, endLoop := context.WithCancel(h.ctx)
	h.t.Cleanup(endLoop)
	h.loopLogs = &syncBuffer{}
	cistore.StartSummaryLoop(loop, listener, h.bus, summaryDebounce, 20*time.Millisecond,
		metrics.New().NewGauge("held", ""), logging.NewWithWriter("loop", h.loopLogs))
	h.listener = listener
	h.webhook = webhook.GitHubHandler(webhookSecret, "@legion", h.reviewer, h.verdict, h.bus, listener, webhook.NewBodyBudget(webhook.DefaultBodyBudget, nil))
}

// replica is a second Reconciler standing for the other Dispatch process of a deployment: a
// GitHub client of its own over the one stand-in, and a log of its own, over the database, the
// NATS and the shared rate limits this harness's own Reconciler uses.
func (h *harness) replica() *Reconciler {
	h.t.Helper()
	limits := ratelimit.New(h.pool)
	return &Reconciler{
		Pool:          h.pool,
		GitHub:        h.github.client(limits),
		Limits:        limits,
		Open:          openWriter(h.t, h.bus),
		ReviewerAppID: h.reviewer,
		Logger:        slog.New(slog.NewJSONHandler(&syncBuffer{}, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Pace:          0,
	}
}

// longAgo is the event time a seeded head row carries: older than UnreadGrace, so a pass takes the
// head up at once.
var longAgo = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

// seedHead stores one pull request's head row as a `pull_request` event's write stores it
// (delivery.UpsertPullRequestHead), in state, with its event at eventAt: the row a pass takes up
// once its head is unread for CI. The repository is GitHub's own spelling, which is what the
// intake stores and every CI record is keyed by.
func (h *harness) seedHead(repository string, number int64, sha, state string, eventAt time.Time) {
	h.t.Helper()
	read := time.Now()
	if err := delivery.UpsertPullRequestHead(h.ctx, h.pool, nil, delivery.PullRequestHead{
		Repo: repository, Number: int(number), HeadSHA: sha, HeadRef: fmt.Sprintf("topic-%d", number), BaseRef: "main",
		State: state, AttributionSource: "none", AttributionComplete: true, Title: "the work",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repository, number), EventAt: &eventAt, CheckedAt: &read,
	}); err != nil {
		h.t.Fatalf("store the head row of %s#%d: %v", repository, number, err)
	}
}

// ciReadSHA is the head commit a pass last took up for one row (pull_request_heads.ci_read_sha),
// and "" where no pass has.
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

// listHead makes the App installed on the harness's repository and stores one open pull request
// at one head, its event long ago, so a pass takes it up.
func (h *harness) listHead() {
	h.listHeads(fakePull{number: 7, sha: headSHA})
}

// listHeads is listHead for each of these open pull requests of the harness's repository.
func (h *harness) listHeads(pulls ...fakePull) {
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	for _, pull := range pulls {
		h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
	}
}

// head is open pull request number of the harness's repository, at a head commit of its own.
func head(number int64) fakePull {
	return fakePull{number: number, sha: fmt.Sprintf("%040x", number)}
}

// heads is the open pull requests 1..count.
func heads(count int64) []fakePull {
	made := make([]fakePull, 0, count)
	for number := int64(1); number <= count; number++ {
		made = append(made, head(number))
	}
	return made
}

// atHead is item, a check object, as GitHub lists it for sha of repository.
func atHead(repository, sha string, item object) object {
	item["head_sha"] = sha
	item["html_url"] = fmt.Sprintf("https://github.com/%s/runs/%v", repository, item["id"])
	return item
}

// runsOf and suitesOf are the paths the stand-in lists one head's check runs and check suites at.
func runsOf(pull fakePull) string {
	return "/repos/" + gitHubRepository + "/commits/" + pull.sha + "/check-runs"
}

func suitesOf(pull fakePull) string {
	return "/repos/" + gitHubRepository + "/commits/" + pull.sha + "/check-suites"
}

// pass runs one reconcile pass.
func (h *harness) pass() {
	h.t.Helper()
	h.reconciler.Pass(h.ctx)
}

// subscribe listens for the head's settlements before anything can publish one.
func (h *harness) subscribe() *nats.Subscription {
	h.t.Helper()
	sub, err := h.bus.Conn.SubscribeSync(checksSubject)
	if err != nil {
		h.t.Fatalf("subscribe to %s: %v", checksSubject, err)
	}
	h.t.Cleanup(func() { _ = sub.Unsubscribe() })
	return sub
}

// settlement is the next settlement published for the head, which must arrive.
func (h *harness) settlement(sub *nats.Subscription, why string) cistore.Summary {
	h.t.Helper()
	message, err := sub.NextMsgWithContext(testwait.Context(h.t))
	if err != nil {
		h.t.Fatalf("%s: no settlement was published: %v", why, err)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(message.Data, &envelope); err != nil {
		h.t.Fatalf("%s: the settlement is not an envelope: %v", why, err)
	}
	var summary cistore.Summary
	if err := json.Unmarshal([]byte(envelope.Payload), &summary); err != nil {
		h.t.Fatalf("%s: the settlement's payload is not JSON: %v\n%s", why, err, envelope.Payload)
	}
	return summary
}

// noSettlement waits for completed summary decisions for this harness's default pull request.
func (h *harness) noSettlement(sub *nats.Subscription, why string) {
	h.t.Helper()
	h.noSettlementAt(sub, why, gitHubOwner, gitHubName, pullNumber)
}

// settledRecord is the head's record once the summary loop has finished with it. Publishing a
// settlement is itself two writes of the record -- the claim, and the mark that says it was
// emitted -- so a revision read the moment a settlement arrives still moves afterwards, and a
// test comparing revisions across a pass has to start from one that has stopped.
func (h *harness) settledRecord() (cistore.State, uint64) {
	h.t.Helper()
	return h.settledRecordAt(gitHubRepository, 7, headSHA, testwait.Poll)
}

// settledRecordAt waits for the named head's settled record and a revision stable over poll.
func (h *harness) settledRecordAt(repository string, number int64, sha string, poll time.Duration) (cistore.State, uint64) {
	h.t.Helper()
	var revision uint64
	state := testwait.UntilPolling(h.t, poll, "the head's settled record with a stable revision", func() (*cistore.State, bool) {
		next, nextRevision := h.recordAt(repository, number, sha)
		settled := next != nil && next.SettledEmitted && next.Claim == nil && nextRevision == revision
		revision = nextRevision
		return next, settled
	})
	return *state, revision
}

// record is the head's record as the bucket holds it, with its revision, and ok false when the
// bucket holds none.
func (h *harness) record() (state cistore.State, revision uint64, ok bool) {
	h.t.Helper()
	kv, err := h.bus.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		h.t.Fatalf("open the CI bucket: %v", err)
	}
	entry, err := kv.Get(cistore.Key(gitHubOwner, gitHubName, pullNumber, headSHA))
	if err != nil {
		return cistore.State{}, 0, false
	}
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		h.t.Fatalf("the record is not JSON: %v", err)
	}
	return state, entry.Revision(), true
}

// recordOf is the record of any head of the harness's repository, and nil when the bucket holds
// none: record answers for the one head most tests reconcile, and a test of the cursor reads
// heads the pass reached at other pages.
func (h *harness) recordOf(pull fakePull, number int64) *cistore.State {
	h.t.Helper()
	return h.stateAt(gitHubRepository, number, pull.sha)
}

// stateAt is the record of one head of any repository, keyed as the pass keys it: the owner and
// name GitHub itself gives the repository, the pull request number and the head commit. It is
// nil when the bucket holds no such record.
func (h *harness) stateAt(repository string, number int64, sha string) *cistore.State {
	h.t.Helper()
	state, _ := h.recordAt(repository, number, sha)
	return state
}

// recordAt is stateAt with the record's revision beside it, which is what a test comparing a
// record across a pass reads.
func (h *harness) recordAt(repository string, number int64, sha string) (*cistore.State, uint64) {
	h.t.Helper()
	owner, name, ok := strings.Cut(repository, "/")
	if !ok {
		h.t.Fatalf("%q is no owner/name", repository)
	}
	kv, err := h.bus.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		h.t.Fatalf("open the CI bucket: %v", err)
	}
	entry, err := kv.Get(cistore.Key(owner, name, strconv.FormatInt(number, 10), sha))
	if err != nil {
		return nil, 0
	}
	var state cistore.State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		h.t.Fatalf("the record is not JSON: %v", err)
	}
	return &state, entry.Revision()
}

// putUnmarkedRecord writes the head's record as a writer that does not know the webhook mark
// leaves it: one check run, named test, of id and conclusion, and no `webhook` field. Every record
// in the bucket when this release is deployed is such a record, and so is one a listener or a
// Dispatch of the release before writes again.
func (h *harness) putUnmarkedRecord(id int, conclusion string) {
	h.t.Helper()
	kv, err := h.bus.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		h.t.Fatalf("open the CI bucket: %v", err)
	}
	raw := fmt.Sprintf(`{"owner":%q,"repo":%q,"number":%q,"sha":%q,`+
		`"checks":{"test":{"name":"test","check_run_id":%d,"url":"","status":"completed","conclusion":%q,"observed_at":"2026-11-05T03:01:00Z"}},`+
		`"suites":{},"last_event_at":%d,"generation":1,"emitted_count":0,"settled_emitted":false,"schema":1}`,
		gitHubOwner, gitHubName, pullNumber, headSHA, id, conclusion, time.Now().UnixMilli())
	if _, err := kv.Put(cistore.Key(gitHubOwner, gitHubName, pullNumber, headSHA), []byte(raw)); err != nil {
		h.t.Fatalf("store the record written without the webhook mark: %v", err)
	}
}

// post sends the listener's real webhook handler one GitHub event, as GitHub sends it, and fails
// the test unless the handler answers 200.
func (h *harness) post(event, body, delivery string) {
	h.t.Helper()
	if code, answer := h.serve(event, body, delivery); code != http.StatusOK {
		h.t.Fatalf("the webhook answered %d: %s", code, answer)
	}
}

// serve sends the listener's real webhook handler one GitHub event, as GitHub sends it, and
// answers the status and body the handler answered.
func (h *harness) serve(event, body, delivery string) (int, string) {
	h.t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(body))
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-GitHub-Event", event)
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write([]byte(body))
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	recorder := httptest.NewRecorder()
	h.webhook.ServeHTTP(recorder, request)
	return recorder.Code, recorder.Body.String()
}

// lines is the fields of every line the pass logged under msg, oldest first.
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

// passLine is the fields of the last "ci reconcile pass" line the pass logged.
func (h *harness) passLine() map[string]any {
	h.t.Helper()
	lines := h.lines("ci reconcile pass")
	if len(lines) == 0 {
		h.t.Fatalf("no pass line was logged:\n%s", h.logs.String())
	}
	return lines[len(lines)-1]
}

// logged reports whether any line the pass logged carries text.
func (h *harness) logged(text string) bool {
	return strings.Contains(h.logs.String(), text)
}

// number is one field of the pass line, which JSON decodes as a float.
func number(t *testing.T, line map[string]any, field string) int {
	t.Helper()
	value, ok := line[field].(float64)
	if !ok {
		t.Fatalf("the pass line has no %s: %v", field, line)
	}
	return int(value)
}

// syncBuffer is a log buffer two goroutines may write, since a pass and the test read and write
// it from their own.
type syncBuffer = logtest.Buffer

// checkRun is one check run object as GitHub's listing answers it, and as its webhook carries it.
func checkRun(id int64, name, status, conclusion string, appID int, observedAt string) object {
	return object{
		"id":           id,
		"name":         name,
		"status":       status,
		"conclusion":   conclusion,
		"head_sha":     headSHA,
		"completed_at": observedAt,
		"started_at":   observedAt,
		"html_url":     fmt.Sprintf("https://github.com/%s/runs/%d", gitHubRepository, id),
		"app":          object{"id": appID},
		"check_suite":  object{"id": 900, "head_branch": "feature/x"},
	}
}

// checkSuite is one check suite object as GitHub's listing answers it.
func checkSuite(id int64, status, conclusion string, appID int, observedAt string) object {
	return object{
		"id":         id,
		"status":     status,
		"conclusion": conclusion,
		"head_sha":   headSHA,
		"app":        object{"id": appID},
		"updated_at": observedAt,
	}
}
