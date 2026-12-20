package redeliver_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const clientID = "Iv1.redeliver"

type lockedBuffer struct {
	logtest.Buffer
}

// count reports how many log lines carry msg and every one of the attributes.
func (b *lockedBuffer) count(msg string, attrs ...string) int {
	n := 0
	for _, line := range strings.Split(b.String(), "\n") {
		if !strings.Contains(line, `msg="`+msg+`"`) {
			continue
		}
		matched := true
		for _, attr := range attrs {
			if !strings.Contains(line, attr) {
				matched = false
			}
		}
		if matched {
			n++
		}
	}
	return n
}

// harness is one sweeper's world: GitHub's App webhook API, the App client, the redelivery KV
// bucket, and the database holding the GitHub rate limits every process shares, which the client
// and the sweeper both obey. Its clock supplies the sweep's times, the fake GitHub's timestamps
// and the moment against which the client reads a rate-limit reset. Client timers stay real.
// Postgres judges recorded limits on its own clock, so tests stage their ends with
// ratelimittest.PassLimits or HoldLimits rather than advancing the fake clock to pass them.
type harness struct {
	t        *testing.T
	webhook  *githubtest.Webhook
	pemText  string
	client   *githubapp.Client
	state    bus.KeyValue
	database *store.Store
	limits   *ratelimit.Store
	logs     *lockedBuffer
	clock    *clocktest.Fake
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarnessWithoutClient(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: clientID, PEM: h.pemText}, h.webhook.URL(),
		githubapp.WithLimits(h.limits), githubapp.WithRateLimitClock(clocktest.WithNow(clock.Real(), h.clock.Now)))
	if err != nil {
		t.Fatalf("App client: %v", err)
	}
	h.client = client
	return h
}

// newHarnessWithoutClient leaves client construction to its caller.
func newHarnessWithoutClient(t *testing.T) *harness {
	t.Helper()
	database := storetest.Open(t)
	state := openState(t)
	key, pemText := githubtest.Key(t)
	webhook := githubtest.NewWebhook(t, &key.PublicKey, clientID, nil)
	fake := clocktest.New(time.Now().UTC().Truncate(time.Second))
	webhook.SetClock(fake.Now)
	limits := ratelimit.New(database.Pool)
	return &harness{t: t, webhook: webhook, pemText: pemText, state: state, database: database, limits: limits, logs: &lockedBuffer{}, clock: fake}
}

// openState opens the sweep's state bucket on the package's shared NATS server, in a JetStream
// account no other test holds (testnats.URL): the bucket's name is the production one for every
// test, and an account of its own is what keeps one test's bucket out of another's reach. The
// package's TestMain runs both harnesses so this server is shut down after the tests
// (main_test.go).
func openState(tb testing.TB) bus.KeyValue {
	tb.Helper()
	natsURL := testnats.URL(tb)
	nc := testnats.Connect(tb, natsURL)
	tb.Cleanup(nc.Close)
	js, err := nc.JetStream(testnats.MaxWait(tb))
	if err != nil {
		tb.Fatalf("JetStream: %v", err)
	}
	state, err := redeliver.OpenState(tb.Context(), nc, js, 1)
	if err != nil {
		tb.Fatalf("open redelivery state: %v", err)
	}
	return state
}

func (h *harness) sweeper() *redeliver.Sweeper {
	return &redeliver.Sweeper{
		GitHub: h.client,
		Open:   func(context.Context) (bus.KeyValue, error) { return h.state, nil },
		Limits: h.limits,
		Logger: slog.New(slog.NewTextHandler(h.logs, nil)),
		Clock:  h.clock,
	}
}

// stagedAhead puts a limit beyond any test run's deadline on Postgres's clock. It sets up a
// sweep inside a recorded limit without depending on how soon the sweep gets there.
const stagedAhead = 24 * time.Hour

// fail records an attempt GitHub made that the receiver answered with code, ago before now.
func (h *harness) fail(guid string, code int, ago time.Duration) githubtest.Delivery {
	return h.webhook.Record(githubtest.Attempt{GUID: guid, Event: "pull_request_review", Payload: []byte(`{}`)}, "submitted", 7, code, h.clock.Now().Add(-ago))
}

func (h *harness) sweep(opts redeliver.Options) redeliver.Report {
	h.t.Helper()
	report, err := h.sweeper().Sweep(context.Background(), opts)
	if err != nil {
		h.t.Fatalf("sweep: %v", err)
	}
	return report
}

// sweepWith runs one running sweep whose GitHub is github.
func (h *harness) sweepWith(github redeliver.GitHub) redeliver.Report {
	h.t.Helper()
	sweeper := h.sweeper()
	sweeper.GitHub = github
	report, err := sweeper.Sweep(context.Background(), redeliver.Options{})
	if err != nil {
		h.t.Fatalf("sweep: %v", err)
	}
	return report
}

// backoffs is the sweep's doubling backoff from the first request to the sixth: the waits a
// delivery GitHub keeps refusing passes through before its next request is an hour away, which is
// the longest the sweep leaves between two requests.
var backoffs = []time.Duration{2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute}

// toTheLongestBackoff takes every delivery whose redelivery requests GitHub is refusing to the
// longest backoff: a sweep at each due time the doubling leaves, from the first request to the
// sixth, after which the next request is an hour away. A refused request adds no attempt to
// GitHub's log, so each delivery still has only the attempt it started with, which the listing
// stops returning within a few sweeps, once it lies below where the running sweep's listing ends:
// from then on the delivery's index entry is what brings it back at each due time.
func (h *harness) toTheLongestBackoff() {
	h.t.Helper()
	h.sweep(redeliver.Options{})
	for _, wait := range backoffs {
		h.clock.Advance(wait)
		h.sweep(redeliver.Options{})
	}
}

// keys is every key the state bucket holds, read through the scan every listing of a bucket goes
// through (kvwatch.ScanExistingKeys), since bus.KeyValue keeps its legacy handle to itself.
func (h *harness) keys() []string {
	h.t.Helper()
	var held []string
	if _, err := kvwatch.ScanExistingKeys(context.Background(), h.state, jetstream.AllKeys, "redelivery state", kvwatch.ScanIdleTimeout, slog.Default(), func(entry kvwatch.Entry) error {
		held = append(held, entry.Key)
		return nil
	}, kvwatch.ScanMetaOnly()); err != nil {
		h.t.Fatalf("read the state bucket: %v", err)
	}
	return held
}

// storedCursor is the cursor as the bucket records it: the start of the last complete sweep, and
// the newest attempt its listing judged when GitHub listed it any.
type storedCursor struct {
	At     time.Time `json:"at"`
	Judged *struct {
		DeliveredAt time.Time `json:"delivered_at"`
	} `json:"judged"`
}

// readCursor reads the cursor the bucket holds, the zero value when no sweep has written one.
func (h *harness) readCursor() storedCursor {
	h.t.Helper()
	entry, err := h.state.Get("cursor")
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return storedCursor{}
	}
	if err != nil {
		h.t.Fatalf("read the sweep's cursor: %v", err)
	}
	var stored storedCursor
	if err := json.Unmarshal(entry.Value(), &stored); err != nil {
		h.t.Fatalf("decode the sweep's cursor %q: %v", entry.Value(), err)
	}
	return stored
}

// cursor is the start of the last complete sweep as the bucket records it, zero when no sweep has
// written one.
func (h *harness) cursor() time.Time {
	h.t.Helper()
	return h.readCursor().At
}

// judgedAt is the time GitHub gave the newest attempt the cursor says the sweeps judged, zero when
// the bucket holds no cursor or the cursor names none.
func (h *harness) judgedAt() time.Time {
	h.t.Helper()
	if judged := h.readCursor().Judged; judged != nil {
		return judged.DeliveredAt
	}
	return time.Time{}
}

// storedProgress is the running sweeps' listing progress as the bucket records it: the id of the
// newest attempt the sweep that left it judged, and the judged id of each stretch it owes.
type storedProgress struct {
	Judged int64 `json:"judged"`
	Owed   []struct {
		Judged int64 `json:"judged"`
	} `json:"owed"`
}

// readProgress reads the listing progress the bucket holds, failing the test when it holds none.
func (h *harness) readProgress() storedProgress {
	h.t.Helper()
	entry, err := h.state.Get("listing")
	if err != nil {
		h.t.Fatalf("read the listing's progress: %v", err)
	}
	var stored storedProgress
	if err := json.Unmarshal(entry.Value(), &stored); err != nil {
		h.t.Fatalf("decode the listing's progress %q: %v", entry.Value(), err)
	}
	return stored
}

// owedJudged is the judged id of each stretch the listing progress owes, in order.
func (h *harness) owedJudged() []int64 {
	h.t.Helper()
	var judged []int64
	for _, owed := range h.readProgress().Owed {
		judged = append(judged, owed.Judged)
	}
	return judged
}

// putProgress writes progress as the running sweeps' listing progress, as an earlier sweep would
// have left it.
func (h *harness) putProgress(progress map[string]any) {
	h.t.Helper()
	value, err := json.Marshal(progress)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.state.Put("listing", value); err != nil {
		h.t.Fatalf("write the listing's progress: %v", err)
	}
}

// indexEntries counts the index entries the bucket holds for guid: the one its record names, and
// any stray a sweep has yet to repair.
func (h *harness) indexEntries(guid string) int {
	h.t.Helper()
	entries := 0
	for _, key := range h.keys() {
		if strings.HasPrefix(key, redeliver.PendingPrefix) && strings.HasSuffix(key, "."+guid) {
			entries++
		}
	}
	return entries
}

// pendingOf is the index entry the record of guid names, empty when it names none and when the
// bucket holds no record for it at all.
func (h *harness) pendingOf(guid string) string {
	h.t.Helper()
	entry, err := h.state.Get("guid." + guid)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return ""
	}
	if err != nil {
		h.t.Fatalf("read the record of %s: %v", guid, err)
	}
	var stored struct {
		Pending string `json:"pending"`
	}
	if err := json.Unmarshal(entry.Value(), &stored); err != nil {
		h.t.Fatalf("decode the record of %s (%q): %v", guid, entry.Value(), err)
	}
	return stored.Pending
}

func (h *harness) requests() []int64 { return h.webhook.Requests() }

func outcome(report redeliver.Report, guid string) redeliver.Outcome {
	for _, decision := range report.Decisions {
		if decision.GUID == guid {
			return decision.Outcome
		}
	}
	return ""
}

func TestSweepRedeliversAServerFailureOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-a", http.StatusServiceUnavailable, time.Minute)

	report := h.sweep(redeliver.Options{})
	if got := outcome(report, "guid-a"); got != redeliver.Redelivered {
		t.Fatalf("first sweep outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
	if h.logs.count("webhook redelivered", "guid=guid-a", "attempt=1") != 1 {
		t.Fatalf("no redelivery log line for guid-a:\n%s", h.logs)
	}

	// The redelivery succeeded, so GitHub recorded it OK: nothing more to do.
	h.clock.Advance(10 * time.Minute)
	report = h.sweep(redeliver.Options{})
	if got := outcome(report, "guid-a"); got != redeliver.Delivered {
		t.Fatalf("second sweep outcome %q, want %q", got, redeliver.Delivered)
	}
	if got := len(h.requests()); got != 1 {
		t.Fatalf("redelivery requests after a delivered redelivery = %d, want 1", got)
	}
}

// The listener answers a delivery it cannot take now with a 4xx as plainly as with a 5xx (401 for
// a signature it cannot check, 400 for a body it cannot use, 422 for a publish NATS refused), and
// what it cannot take now it may take later. So every failed attempt is asked for again on the
// doubling backoff, past five requests, until GitHub records one OK; the sweep then says once, at
// INFO, how many requests the delivery took. Each request is due nine tenths of its backoff after
// the one before (duty.LeasePeriod), the least time the sweeps that many intervals on can take.
func TestSweepAsksAgainForEveryFailedDeliveryUntilGitHubRecordsItOK(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	answers := []int{
		http.StatusBadRequest, http.StatusUnprocessableEntity, http.StatusUnauthorized,
		http.StatusBadRequest, http.StatusServiceUnavailable, http.StatusUnprocessableEntity, http.StatusOK,
	}
	var redeliveries atomic.Int64
	h.webhook.SetRedeliver(func(githubtest.Attempt) int {
		return answers[min(int(redeliveries.Add(1)), len(answers))-1]
	})
	h.fail("guid-refused", http.StatusUnauthorized, 0)

	if got := outcome(h.sweep(redeliver.Options{}), "guid-refused"); got != redeliver.Redelivered {
		t.Fatalf("first sweep: outcome %q, want %q", got, redeliver.Redelivered)
	}
	for i, backoff := range []time.Duration{2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 32 * time.Minute, time.Hour} {
		due := duty.LeasePeriod(backoff)
		h.clock.Advance(due - time.Second)
		if got := outcome(h.sweep(redeliver.Options{}), "guid-refused"); got != redeliver.Waiting {
			t.Fatalf("a second before nine tenths of backoff %s: outcome %q, want %q", backoff, got, redeliver.Waiting)
		}
		h.clock.Advance(time.Second)
		if got := outcome(h.sweep(redeliver.Options{}), "guid-refused"); got != redeliver.Redelivered {
			t.Fatalf("nine tenths of backoff %s on (the redelivery before it answered %d): outcome %q, want %q", backoff, answers[i], got, redeliver.Redelivered)
		}
		if got, want := len(h.requests()), i+2; got != want {
			t.Fatalf("requests after backoff %s = %d, want %d", backoff, got, want)
		}
	}

	// The seventh redelivery was answered 200, so GitHub recorded it OK.
	h.clock.Advance(time.Minute)
	if got := outcome(h.sweep(redeliver.Options{}), "guid-refused"); got != redeliver.Delivered {
		t.Fatalf("after the redelivery answered 200: outcome %q, want %q", got, redeliver.Delivered)
	}
	h.clock.Advance(time.Hour)
	h.sweep(redeliver.Options{})
	if got := len(h.requests()); got != 7 {
		t.Fatalf("requests %d, want 7: a delivered delivery was asked for again", got)
	}
	recovered := []string{"level=INFO", "guid=guid-refused", "event=pull_request_review", "action=submitted", "repository_id=7", "requests=7"}
	if got := h.logs.count("webhook delivery recovered", recovered...); got != 1 {
		t.Fatalf("recovery logged %d times with %v, want once:\n%s", got, recovered, h.logs)
	}
}

// A record waits the longest backoff, an hour, between its last request and the next, and the
// index brings it back to a sweep when nine tenths of that hour are up and not before. Here GitHub
// refused every request but the last, so its log holds no failed attempt of this delivery inside
// any later listing. What it does hold is the OK attempt GitHub's redelivery made, newer than the
// cursor of the sweep that asked for it, so the sweep that lists that attempt closes the record
// then, and no sweep asks again once the record falls due. A delivery GitHub has delivered would
// otherwise be asked for again every hour until it expired undelivered.
func TestADeliveryRecoveredDuringTheLongestBackoffIsDeliveredAndAskedForNoMore(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-recovered", http.StatusServiceUnavailable, 0)
	h.webhook.Refuse(failed.ID, http.StatusInternalServerError)

	// Six refused requests take the record to the longest backoff. The seventh, an hour after the
	// sixth, is the one GitHub takes, and the receiver answers its redelivery 200.
	if got := outcome(h.sweep(redeliver.Options{}), "guid-recovered"); got != redeliver.RequestRefused {
		t.Fatalf("first sweep: outcome %q, want %q", got, redeliver.RequestRefused)
	}
	for _, wait := range backoffs {
		h.clock.Advance(wait)
		if got := outcome(h.sweep(redeliver.Options{}), "guid-recovered"); got != redeliver.RequestRefused {
			t.Fatalf("after backoff %s: outcome %q, want %q", wait, got, redeliver.RequestRefused)
		}
	}
	h.webhook.Refuse(failed.ID, 0)
	h.clock.Advance(time.Hour)
	if got := outcome(h.sweep(redeliver.Options{}), "guid-recovered"); got != redeliver.Redelivered {
		t.Fatalf("after the longest backoff: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got := len(h.requests()); got != 7 {
		t.Fatalf("requests before the recovery %d, want 7", got)
	}

	// The ticks skipped here would each have moved the cursor, and the first of them would have
	// listed the redelivery and closed the record. Jumping to the last tick before due leaves the
	// cursor at the seventh request instead, so that tick's listing, which on this quiet webhook
	// reaches back to two minutes before the request, still holds the redelivery, and the tick
	// after it is past the due time, when the index brings back a record that is still open.
	//
	// Offset the ticks by a minute so neither lands in the due minute: the loop's tick and jitter
	// can leave the record to a sweep just past that minute.
	last := h.clock.Now()
	due := last.Add(duty.LeasePeriod(time.Hour))
	firstTick := last.Add(time.Minute)
	beforeDue := firstTick.Add(due.Sub(firstTick).Truncate(redeliver.Interval))
	if beforeDue.Equal(due) {
		beforeDue = beforeDue.Add(-redeliver.Interval)
	}
	closed := false
	for _, tick := range [...]time.Time{beforeDue, beforeDue.Add(redeliver.Interval)} {
		h.clock.Advance(tick.Sub(h.clock.Now()))
		report := h.sweep(redeliver.Options{})
		if got := len(h.requests()); got != 7 {
			t.Fatalf("the sweep %s past the due time asked for a delivered delivery: %d requests, want 7", h.clock.Now().Sub(due), got)
		}
		switch got := outcome(report, "guid-recovered"); got {
		case "":
		case redeliver.Delivered:
			closed = true
		default:
			t.Fatalf("the sweep %s past the due time: outcome %q, want %q or none", h.clock.Now().Sub(due), got, redeliver.Delivered)
		}
	}
	if !closed {
		t.Fatalf("no sweep closed the recovered delivery as %q:\n%s", redeliver.Delivered, h.logs)
	}
}

// GitHub keeps a delivery 72 hours. One still failing 72 hours after its first failed attempt is
// expired: the sweep says so once, at ERROR, and never asks for it again.
func TestSweepExpiresADeliveryStillFailingAfter72Hours(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusServiceUnavailable })
	const guid = "guid-down"
	// Seed what the 70th hourly request wrote. The record names the failed attempt that request
	// targeted, one hour older than the request itself.
	last := h.clock.Now()
	first := last.Add(-69 * time.Hour)
	failed := h.fail(guid, http.StatusServiceUnavailable, time.Hour)
	delivery := githubapp.Delivery{
		ID: failed.ID, GUID: guid, DeliveredAt: failed.DeliveredAt, Redelivery: true,
		Status: failed.Status, StatusCode: failed.StatusCode, Event: failed.Event, Action: "submitted", RepositoryID: 7,
	}
	next := last.Add(duty.LeasePeriod(time.Hour))
	entry := redeliver.PendingKey(next, guid)
	data, err := json.Marshal(map[string]any{
		"attempts": 70, "refusals": 0, "last_attempt_at": last,
		"next_attempt_at": next, "first_delivered_at": first, "delivery": delivery, "pending": entry,
	})
	if err != nil {
		t.Fatalf("encode the record after 70 requests: %v", err)
	}
	if _, err := h.state.Put(entry, nil); err != nil {
		t.Fatalf("write the index entry after 70 requests: %v", err)
	}
	if _, err := h.state.Put("guid."+guid, data); err != nil {
		t.Fatalf("write the record after 70 requests: %v", err)
	}

	for request := 71; request <= 72; request++ {
		h.clock.Advance(time.Hour)
		if got := outcome(h.sweep(redeliver.Options{}), guid); got != redeliver.Redelivered {
			t.Fatalf("request %d: outcome %q, want %q", request, got, redeliver.Redelivered)
		}
	}
	if got := len(h.requests()); got != 2 {
		t.Fatalf("requests made after the seeded 70 = %d, want 2", got)
	}
	// The last request's backoff is the hour, so the next is due nine tenths of it on; the sweep a
	// second before that waits, and the one at 72 hours expires the delivery instead.
	h.clock.Advance(duty.LeasePeriod(time.Hour) - time.Second)
	if got := outcome(h.sweep(redeliver.Options{}), guid); got != redeliver.Waiting {
		t.Fatalf("a second before the next request is due: outcome %q, want %q", got, redeliver.Waiting)
	}
	h.clock.Advance(time.Hour - duty.LeasePeriod(time.Hour) + time.Second)
	if got := outcome(h.sweep(redeliver.Options{}), guid); got != redeliver.Expired {
		t.Fatalf("72 hours after the first failed attempt: outcome %q, want %q", got, redeliver.Expired)
	}
	for range 3 {
		h.clock.Advance(time.Hour)
		h.sweep(redeliver.Options{})
	}
	if got := len(h.requests()); got != 2 {
		t.Fatalf("requests made after the seeded 70 = %d, want 2: an expired delivery was asked for again", got)
	}
	expired := []string{
		"level=ERROR", "guid=" + guid, "event=pull_request_review", "action=submitted", "repository_id=7", "requests=72",
		"first_delivered_at=" + first.Format(time.RFC3339), `reason="GitHub keeps a delivery 72 hours"`,
	}
	if got := h.logs.count("webhook delivery expired undelivered", expired...); got != 1 {
		t.Fatalf("expiry logged %d times with %v, want once:\n%s", got, expired, h.logs)
	}
}

// An hourly sweep always finds the next request due, and the backoff never shrinks.
func TestEveryRequestAfterTheFirstIsDueWithinTheHour(t *testing.T) {
	t.Parallel()
	var previous time.Duration
	for n := 1; n <= 72; n++ {
		backoff := redeliver.Backoff(n)
		if due := duty.LeasePeriod(backoff); due > time.Hour {
			t.Fatalf("after %d requests the next is due in %v, want at most an hour", n, due)
		}
		if backoff < previous {
			t.Fatalf("after %d requests the backoff fell from %v to %v", n, previous, backoff)
		}
		previous = backoff
	}
}

// An earlier build closed a delivery for good when the listener answered it 4xx (terminal) or
// after five failed requests (exhausted). Such a record reads as open, so a delivery lost before
// the deploy, and still inside GitHub's 72 hours, is asked for again.
func TestSweepAsksAgainForALegacyTerminalOrExhaustedRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		record func(failed githubtest.Delivery, lastRequest time.Time) string
	}{
		{"terminal", http.StatusBadRequest, func(githubtest.Delivery, time.Time) string {
			return `{"attempts":0,"refusals":0,"terminal":true,"delivery":{"id":0,"guid":"","delivered_at":"0001-01-01T00:00:00Z","redelivery":false,"status":"","status_code":0,"event":"","action":"","repository_id":0}}`
		}},
		{"exhausted", http.StatusServiceUnavailable, func(failed githubtest.Delivery, lastRequest time.Time) string {
			return fmt.Sprintf(`{"attempts":5,"refusals":0,"last_attempt_at":%q,"answered":[%d],"exhausted":true,`+
				`"delivery":{"id":%d,"guid":"guid-legacy","delivered_at":%q,"redelivery":false,"status":%q,"status_code":503,"event":"pull_request_review","action":"submitted","repository_id":7}}`,
				lastRequest.Format(time.RFC3339), failed.ID, failed.ID, failed.DeliveredAt.Format(time.RFC3339), failed.Status)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			failed := h.fail("guid-legacy", tc.status, 30*time.Minute)
			if _, err := h.state.Create("guid.guid-legacy", []byte(tc.record(failed, h.clock.Now().Add(-10*time.Minute)))); err != nil {
				t.Fatalf("write the legacy record: %v", err)
			}
			if got := outcome(h.sweep(redeliver.Options{}), "guid-legacy"); got != redeliver.Redelivered {
				t.Fatalf("outcome %q, want %q", got, redeliver.Redelivered)
			}
			if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
				t.Fatalf("requests %v, want %v", got, want)
			}
		})
	}
}

// acceptingGitHub accepts every redelivery request and never makes the redelivery: GitHub answered
// 202, and its log shows no new attempt.
type acceptingGitHub struct {
	redeliver.GitHub
	mu       sync.Mutex
	requests []int64
}

func (g *acceptingGitHub) Redeliver(_ context.Context, deliveryID int64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests = append(g.requests, deliveryID)
	return nil
}

func (g *acceptingGitHub) requested() []int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

// GitHub answers a redelivery request 202 and makes the redelivery afterwards. A request whose
// redelivery never appears in the log delivered nothing, so the delivery is asked for again when
// its next request is due.
func TestSweepAsksAgainWhenDueForAnAcceptedRequestWithNoNewAttempt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// From the second request on the failed attempt is older than the listing, so the sweep a
	// second before the next request is due reads the delivery through its index entry alone,
	// which is keyed by the minute and read up to the sweep's own (openDue): it reports the
	// delivery waiting only when its own minute is the one the request is due in. Taking the clock
	// to half a minute past the minute keeps each such sweep in that minute, whatever second the
	// test starts on.
	h.clock.Advance(time.Duration((90-h.clock.Now().Second())%60) * time.Second)
	failed := h.fail("guid-dropped", http.StatusServiceUnavailable, time.Minute)
	github := &acceptingGitHub{GitHub: h.client}
	sweeper := h.sweeper()
	sweeper.GitHub = github
	sweep := func() redeliver.Outcome {
		t.Helper()
		report, err := sweeper.Sweep(context.Background(), redeliver.Options{})
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		return outcome(report, "guid-dropped")
	}

	if got := sweep(); got != redeliver.Redelivered {
		t.Fatalf("first sweep: outcome %q, want %q", got, redeliver.Redelivered)
	}
	for _, backoff := range []time.Duration{2 * time.Minute, 4 * time.Minute} {
		due := duty.LeasePeriod(backoff)
		h.clock.Advance(due - time.Second)
		if got := sweep(); got != redeliver.Waiting {
			t.Fatalf("a second before nine tenths of backoff %s: outcome %q, want %q", backoff, got, redeliver.Waiting)
		}
		h.clock.Advance(time.Second)
		if got := sweep(); got != redeliver.Redelivered {
			t.Fatalf("nine tenths of backoff %s on with no new attempt: outcome %q, want %q", backoff, got, redeliver.Redelivered)
		}
	}
	if got, want := github.requested(), []int64{failed.ID, failed.ID, failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("requests %v, want %v", got, want)
	}
}

// A failed attempt leaves the running sweep's listing, which reaches back only to its cursor, long
// before GitHub's 72 hours are up. A delivery whose record is open is decided from that record
// when the listing no longer returns its attempts: here an operator's sweep asked for a failure
// two hours old, GitHub accepted and never made the redelivery, and the next running sweep asks
// again.
func TestSweepDecidesAnOpenDeliveryWhoseAttemptsLeftTheWindowFromItsRecord(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	github := &acceptingGitHub{GitHub: h.client}
	sweeper := h.sweeper()
	sweeper.GitHub = github
	sweep := func(opts redeliver.Options) redeliver.Report {
		t.Helper()
		report, err := sweeper.Sweep(context.Background(), opts)
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		return report
	}
	sweep(redeliver.Options{}) // the cursor
	failed := h.fail("guid-old", http.StatusServiceUnavailable, 2*time.Hour)
	if got := outcome(sweep(redeliver.Options{Since: h.clock.Now().Add(-72 * time.Hour)}), "guid-old"); got != redeliver.Redelivered {
		t.Fatalf("the operator's sweep: outcome %q, want %q", got, redeliver.Redelivered)
	}

	h.clock.Advance(2*time.Minute + time.Second)
	report := sweep(redeliver.Options{})
	if report.Listed != 0 {
		t.Fatalf("the running sweep listed %d failed attempts, want none since its cursor", report.Listed)
	}
	if got := outcome(report, "guid-old"); got != redeliver.Redelivered {
		t.Fatalf("the running sweep: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := github.requested(), []int64{failed.ID, failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("requests %v, want %v", got, want)
	}
}

// GitHub answers a redelivery request 404 when it no longer has the delivery. No later request can
// succeed, so the delivery is expired with that reason, logged once, and never asked for again.
func TestSweepExpiresADeliveryWhoseRequestIsAnswered404(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-gone", http.StatusServiceUnavailable, time.Minute)
	h.webhook.Refuse(failed.ID, http.StatusNotFound)

	if got := outcome(h.sweep(redeliver.Options{}), "guid-gone"); got != redeliver.Expired {
		t.Fatalf("outcome %q, want %q", got, redeliver.Expired)
	}
	h.clock.Advance(2*time.Minute + time.Second)
	if got := outcome(h.sweep(redeliver.Options{}), "guid-gone"); got != redeliver.Closed {
		t.Fatalf("the next sweep: outcome %q, want %q", got, redeliver.Closed)
	}
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("requests %v, want %v", got, want)
	}
	expired := []string{"level=ERROR", "guid=guid-gone", "requests=1", `reason="GitHub no longer has the delivery"`}
	if got := h.logs.count("webhook delivery expired undelivered", expired...); got != 1 {
		t.Fatalf("expiry logged %d times with %v, want once:\n%s", got, expired, h.logs)
	}
}

// A redelivery request GitHub refuses delivered nothing, so it must not read as a redelivery
// that succeeded: it is asked again after the backoff.
func TestARefusedRequestIsRetriedNotMistakenForDelivered(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-refused-request", http.StatusServiceUnavailable, time.Minute)
	h.webhook.Refuse(failed.ID, http.StatusUnprocessableEntity)

	if got := outcome(h.sweep(redeliver.Options{}), "guid-refused-request"); got != redeliver.RequestRefused {
		t.Fatalf("outcome %q, want %q", got, redeliver.RequestRefused)
	}
	if h.logs.count("webhook redelivery request refused", "guid=guid-refused-request", "level=WARN") != 1 {
		t.Fatalf("no refusal warning:\n%s", h.logs)
	}

	h.webhook.Refuse(failed.ID, 0)
	h.clock.Advance(time.Minute)
	if got := outcome(h.sweep(redeliver.Options{}), "guid-refused-request"); got != redeliver.Waiting {
		t.Fatalf("inside the backoff: outcome %q, want %q", got, redeliver.Waiting)
	}
	h.clock.Advance(time.Minute + time.Second)
	if got := outcome(h.sweep(redeliver.Options{}), "guid-refused-request"); got != redeliver.Redelivered {
		t.Fatalf("after the backoff: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{failed.ID, failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("requests %v, want %v", got, want)
	}
}

// readRecorder is a githubreads.Recorder that keeps each attempt it is handed, in the order the
// sweeps recorded them, so a test reads what the running loop gave GET /healthz to answer.
type readRecorder struct {
	mu       sync.Mutex
	recorded []recordedRead
}

// recordedRead is one attempt a readRecorder was handed.
type recordedRead struct {
	read      githubreads.Read
	succeeded bool
	cause     string
}

func (r *readRecorder) record(_ context.Context, read githubreads.Read, succeeded bool, cause string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recorded = append(r.recorded, recordedRead{read: read, succeeded: succeeded, cause: cause})
	return nil
}

// take answers the attempts recorded since the last take, and forgets them.
func (r *readRecorder) take() []recordedRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	taken := r.recorded
	r.recorded = nil
	return taken
}

// runningSweep runs one sweep of sweeper's running loop -- the pass duty.Exclusive runs, which is
// the one that records its attempt (sweepAndReport) -- under a lease of the test's own that runs
// it once on a live context, and returns once the loop has stopped.
func runningSweep(sweeper *redeliver.Sweeper) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sweeper.RunUnderLease(ctx, time.Hour, func(ctx context.Context, _ *slog.Logger, _ duty.Leases, _ string, _ time.Time, _ time.Duration, pass func(context.Context)) bool {
		pass(ctx)
		cancel()
		return true
	})
}

// Each sweep of the running loop records its attempt at reading GitHub, which GET /healthz
// answers: a sweep whose listing GitHub answered 503 records failed, with that answer as its
// cause; the next sweep, which GitHub answered, records succeeded; and a sweep that asked GitHub
// nothing -- NATS not connected, so it opened no state -- records nothing at all.
func TestEachRunningSweepRecordsItsAttemptAtReadingGitHub(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	reads := &readRecorder{}
	sweeper := h.sweeper()
	sweeper.GitHubReads = reads.record

	// The stand-in answers every listing with the status Limit gives it. A 503 is no rate limit
	// whatever the body says (githubapp.RateLimit reads 403 and 429 alone), so the client notes it
	// as GitHub failing to answer.
	h.webhook.Limit(http.MethodGet, http.StatusServiceUnavailable, nil)
	runningSweep(sweeper)
	got := reads.take()
	if len(got) != 1 || got[0].read != githubreads.WebhookRedelivery || got[0].succeeded ||
		!strings.Contains(got[0].cause, "/app/hook/deliveries") || !strings.Contains(got[0].cause, "status 503") {
		t.Fatalf("the sweep GitHub answered 503 recorded %+v, want one failed %s attempt whose cause is the listing's 503:\n%s", got, githubreads.WebhookRedelivery, h.logs)
	}

	h.webhook.Limit(http.MethodGet, 0, nil)
	runningSweep(sweeper)
	if got := reads.take(); len(got) != 1 || got[0].read != githubreads.WebhookRedelivery || !got[0].succeeded || got[0].cause != "" {
		t.Fatalf("the sweep GitHub answered recorded %+v, want one succeeded %s attempt with no cause:\n%s", got, githubreads.WebhookRedelivery, h.logs)
	}

	unconnected := h.sweeper()
	unconnected.Open = func(context.Context) (bus.KeyValue, error) {
		return bus.KeyValue{}, errors.New("NATS is not connected")
	}
	unconnected.GitHubReads = reads.record
	runningSweep(unconnected)
	if got := reads.take(); len(got) != 0 {
		t.Fatalf("a sweep that asked GitHub nothing recorded %+v, want nothing", got)
	}
	if listings := h.webhook.Listings(); listings != 2 {
		t.Fatalf("GitHub served %d listings, want the two of the sweeps that opened their state", listings)
	}
}

// A running sweep records failed when it gives up part of its read of GitHub on an answer the
// client takes as data and notes nothing of -- a 4xx, or a limit recorded before the request was
// sent -- so in each failed row only the sweep's own note can make the record say so: a listing
// GitHub refused, a redelivery request GitHub refused, and a sweep a rate limit stopped. A
// redelivery request GitHub answers 404 is GitHub saying it no longer has the delivery, which the
// sweep expires as data, and the sweep records succeeded.
func TestARunningSweepRecordsAReadItGaveUpOnAsFailed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// arrange sets up GitHub's answers and the shared limits before the one sweep.
		arrange   func(h *harness)
		succeeded bool
		// causeHas is what the cause of a failed attempt must name.
		causeHas []string
	}{{
		name: "a listing GitHub refuses",
		arrange: func(h *harness) {
			// A 422 is no rate limit whatever the stand-in's body says (githubapp.RateLimit reads
			// 403 and 429 alone), and the client notes no 4xx.
			h.webhook.Limit(http.MethodGet, http.StatusUnprocessableEntity, nil)
		},
		causeHas: []string{"list webhook deliveries since", "status 422"},
	}, {
		name: "a redelivery request GitHub refuses",
		arrange: func(h *harness) {
			failed := h.fail("guid-refused", http.StatusServiceUnavailable, time.Minute)
			h.webhook.Refuse(failed.ID, http.StatusUnprocessableEntity)
		},
		causeHas: []string{"/attempts", "status 422"},
	}, {
		name: "a sweep a recorded rate limit stops",
		arrange: func(h *harness) {
			// The sweep's own backoff, which the sweep reads before each request and the client
			// does not: the sweep stops before it asks GitHub anything. Stage the limit far
			// enough ahead that it is still in force when the sweep reads it.
			if _, err := h.limits.Strike(context.Background(), "redelivery", stagedAhead); err != nil {
				h.t.Fatalf("record the sweep's backoff: %v", err)
			}
			h.fail("guid-held", http.StatusServiceUnavailable, time.Minute)
		},
		causeHas: []string{"rate limit stopped the webhook redelivery sweep"},
	}, {
		name: "a redelivery GitHub no longer has",
		arrange: func(h *harness) {
			failed := h.fail("guid-gone", http.StatusServiceUnavailable, time.Minute)
			h.webhook.Refuse(failed.ID, http.StatusNotFound)
		},
		succeeded: true,
	}} {
		t.Run(row.name, func(t *testing.T) {
			h := newHarness(t)
			row.arrange(h)
			reads := &readRecorder{}
			sweeper := h.sweeper()
			sweeper.GitHubReads = reads.record

			runningSweep(sweeper)

			got := reads.take()
			if len(got) != 1 || got[0].read != githubreads.WebhookRedelivery {
				t.Fatalf("the sweep recorded %+v, want one %s attempt:\n%s", got, githubreads.WebhookRedelivery, h.logs)
			}
			if row.succeeded {
				if !got[0].succeeded || got[0].cause != "" {
					t.Fatalf("the sweep recorded %+v, want succeeded with no cause:\n%s", got[0], h.logs)
				}
				return
			}
			if got[0].succeeded {
				t.Fatalf("the sweep recorded succeeded, want failed:\n%s", h.logs)
			}
			for _, text := range row.causeHas {
				if !strings.Contains(got[0].cause, text) {
					t.Fatalf("the recorded cause %q does not name %q", got[0].cause, text)
				}
			}
		})
	}
}

// An attempt that got no HTTP answer (a listener slower than GitHub's ten seconds, or down) has
// no status code from 400 to 599, which is all GitHub's status=failure filter returns. The sweep
// takes every attempt whose status is not OK, as GitHub's own redelivery script does: such a
// delivery is redelivered, and a redelivery that got no answer is asked again rather than read as
// delivered.
func TestADeliveryThatGotNoAnswerIsRedelivered(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-no-answer", 0, time.Minute)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })

	if got := outcome(h.sweep(redeliver.Options{}), "guid-no-answer"); got != redeliver.Redelivered {
		t.Fatalf("first sweep: outcome %q, want %q", got, redeliver.Redelivered)
	}
	h.clock.Advance(2*time.Minute + time.Second)
	if got := outcome(h.sweep(redeliver.Options{}), "guid-no-answer"); got != redeliver.Redelivered {
		t.Fatalf("after the redelivery got no answer either: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got := len(h.requests()); got != 2 {
		t.Fatalf("redelivery requests %d, want 2", got)
	}
}

// A refused request adds no attempt to GitHub's log, so a delivery the sweep acted on from a
// window wider than its own, which reaches back only to its cursor (a gap resume, or an
// operator's --since), is not listed again. It is still asked again after the backoff, and a
// delivery GitHub keeps refusing is asked for at every due time, past five requests, like one
// listed every time.
func TestARefusedDeliveryOutsideTheWindowIsAskedAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		first func(h *harness) redeliver.Options
	}{
		{"a gap resume", func(h *harness) redeliver.Options {
			h.sweep(redeliver.Options{}) // the cursor, then Dispatch is down for three hours
			h.clock.Advance(3 * time.Hour)
			return redeliver.Options{}
		}},
		{"an operator's --since", func(h *harness) redeliver.Options {
			h.sweep(redeliver.Options{})
			return redeliver.Options{Since: h.clock.Now().Add(-72 * time.Hour)}
		}},
	} {
		t.Run(tc.name+" then accepted", func(t *testing.T) {
			h := newHarness(t)
			opts := tc.first(h)
			old := h.fail("guid-old", http.StatusServiceUnavailable, 2*time.Hour)
			h.webhook.Refuse(old.ID, http.StatusUnprocessableEntity)
			if got := outcome(h.sweep(opts), "guid-old"); got != redeliver.RequestRefused {
				t.Fatalf("first sweep: outcome %q, want %q", got, redeliver.RequestRefused)
			}

			h.webhook.Refuse(old.ID, 0)
			h.clock.Advance(2*time.Minute + time.Second)
			if got := outcome(h.sweep(redeliver.Options{}), "guid-old"); got != redeliver.Redelivered {
				t.Fatalf("the next sweep after the backoff: outcome %q, want %q", got, redeliver.Redelivered)
			}
			if got, want := h.requests(), []int64{old.ID, old.ID}; !slices.Equal(got, want) {
				t.Fatalf("requests %v, want %v", got, want)
			}
		})
		t.Run(tc.name+" then refused past five requests", func(t *testing.T) {
			h := newHarness(t)
			opts := tc.first(h)
			old := h.fail("guid-old", http.StatusServiceUnavailable, 2*time.Hour)
			h.webhook.Refuse(old.ID, http.StatusUnprocessableEntity)
			h.sweep(opts)
			for range 8 {
				h.clock.Advance(time.Hour) // past every backoff
				h.sweep(redeliver.Options{})
			}
			if got := len(h.requests()); got != 9 {
				t.Fatalf("requests %d, want 9: the first and one at each of eight due times", got)
			}
		})
	}
}

// GitHub answers a request over a rate limit with 403 or 429 and says when to try again
// (Retry-After, or x-ratelimit-remaining 0 and x-ratelimit-reset). The sweep stops there, counts
// nothing against the delivery it was asking for, and sends GitHub nothing more, listing
// included, until that time has passed by the database's clock: its own backoff holds at least a
// minute, and the App's limit holds GitHub's wait as given.
func TestARateLimitStopsTheSweepUntilGitHubsRetryTime(t *testing.T) {
	t.Parallel()
	retryAfter := func(*harness) http.Header { return http.Header{"Retry-After": {"3600"}} }
	for _, tc := range []struct {
		name   string
		method string
		status int
		header func(*harness) http.Header
		wait   time.Duration
	}{
		{"a redelivery answered 429 with Retry-After", http.MethodPost, http.StatusTooManyRequests, retryAfter, time.Hour},
		{"a redelivery answered 403 with Retry-After", http.MethodPost, http.StatusForbidden, retryAfter, time.Hour},
		{"a redelivery answered 403 with no requests remaining", http.MethodPost, http.StatusForbidden, func(h *harness) http.Header {
			return http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(h.clock.Now().Add(time.Hour).Unix(), 10)}}
		}, time.Hour},
		// With neither header GitHub asks for a wait of at least one minute.
		{"a redelivery answered 403 naming a secondary rate limit", http.MethodPost, http.StatusForbidden, func(*harness) http.Header { return nil }, time.Minute},
		{"the listing answered 429 with Retry-After", http.MethodGet, http.StatusTooManyRequests, retryAfter, time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			for i := range 3 {
				h.fail(fmt.Sprintf("guid-%d", i), http.StatusServiceUnavailable, time.Minute)
			}
			h.webhook.Limit(tc.method, tc.status, tc.header(h))
			if report := h.sweep(redeliver.Options{}); report.Complete {
				t.Fatalf("a rate-limited sweep reported itself complete: %+v", report)
			}
			wantSent := 0
			if tc.method == http.MethodPost {
				wantSent = 1
			}
			if got := len(h.requests()); got != wantSent {
				t.Fatalf("redelivery requests after the limit = %d, want %d", got, wantSent)
			}
			if got := h.logs.count("webhook redelivery rate-limited by GitHub", "level=WARN"); got != 1 {
				t.Fatalf("rate limit logged %d times, want once:\n%s", got, h.logs)
			}

			// GitHub would answer now, but the sweep does not ask before the time GitHub gave.
			for _, scope := range []string{"redelivery", githubapp.AppScope} {
				if got := ratelimittest.RecordedWait(t, h.database, scope); got != tc.wait {
					t.Fatalf("the %s limit was recorded for %s, want GitHub's %s", scope, got, tc.wait)
				}
			}
			// Stage both limits past the test run so the next sweep cannot outlast them.
			ratelimittest.HoldLimits(t, h.database, stagedAhead, "redelivery", githubapp.AppScope)
			h.webhook.Limit(tc.method, 0, nil)
			listings := h.webhook.Listings()
			h.sweep(redeliver.Options{})
			if got := len(h.requests()); got != wantSent || h.webhook.Listings() != listings {
				t.Fatalf("a sweep before the retry time called GitHub: %d requests (want %d), %d listings (want %d)", got, wantSent, h.webhook.Listings(), listings)
			}

			ratelimittest.PassLimits(t, h.database)
			report := h.sweep(redeliver.Options{})
			for i := range 3 {
				if got := outcome(report, fmt.Sprintf("guid-%d", i)); got != redeliver.Redelivered {
					t.Fatalf("after the retry time: guid-%d outcome %q, want %q", i, got, redeliver.Redelivered)
				}
			}
			if got := h.logs.count("webhook redelivered", "attempt=1"); got != 3 {
				t.Fatalf("%d deliveries redelivered as their first attempt, want 3:\n%s", got, h.logs)
			}
		})
	}
}

// pausedListing is a GitHub whose listing waits to be released and then lists nothing: a sweeper
// that has read the shared state and is still talking to GitHub while another sweeper acts.
type pausedListing struct {
	redeliver.GitHub
	entered, release chan struct{}
}

func (p pausedListing) DeliveryPage(context.Context, string) (githubapp.DeliveryPage, error) {
	close(p.entered)
	// The test defers releasing the listing, even if it fails before the explicit release.
	<-p.release
	return githubapp.DeliveryPage{}, nil
}

// The sweep's backoff is one row every sweeper shares. A sweeper that read a backoff already past
// and finished clear of it deletes that row and no other: a limit another sweeper recorded while
// it ran stands, and a third sweeper sends GitHub nothing before it.
func TestASweepClearsOnlyTheRateLimitItRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-limited", http.StatusServiceUnavailable, time.Minute)
	h.webhook.Limit(http.MethodPost, http.StatusTooManyRequests, http.Header{"Retry-After": {"3600"}})
	h.sweep(redeliver.Options{})
	ratelimittest.PassLimits(t, h.database) // the limit has passed, and its row is still there

	paused := pausedListing{GitHub: h.client, entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(paused.release) })
	defer release()
	first := h.sweeper()
	first.GitHub = paused
	done := make(chan error, 1)
	go func() {
		_, err := first.Sweep(context.Background(), redeliver.Options{})
		done <- err
	}()
	testwait.Receive(t, "the first sweeper to reach its paused listing", paused.entered)
	limited := h.sweep(redeliver.Options{})
	if limited.RateLimitedUntil.IsZero() {
		t.Fatalf("the second sweeper was not rate-limited: %+v", limited)
	}
	release()
	if err := testwait.Receive(t, "the first sweeper to return after its listing was released", done); err != nil {
		t.Fatalf("the first sweeper: %v", err)
	}

	h.webhook.Limit(http.MethodPost, 0, nil)
	listings, requests := h.webhook.Listings(), len(h.requests())
	third := h.sweep(redeliver.Options{})
	if h.webhook.Listings() != listings || len(h.requests()) != requests {
		t.Fatalf("a third sweeper called GitHub inside the second's limit: %d listings (was %d), %d requests (was %d)",
			h.webhook.Listings(), listings, len(h.requests()), requests)
	}
	if !third.RateLimitedUntil.Equal(limited.RateLimitedUntil) {
		t.Fatalf("the third sweeper saw a limit until %s, want the second's %s", third.RateLimitedUntil, limited.RateLimitedUntil)
	}
}

// pausedClaim is the sweep's state bucket, whose first Create (a sweeper claiming a delivery)
// waits to be released once it is written: a sweeper preempted between its claim and its request.
type pausedClaim struct {
	natsgo.KeyValue
	once             sync.Once
	entered, release chan struct{}
}

func (p *pausedClaim) Create(key string, value []byte) (uint64, error) {
	revision, err := p.KeyValue.Create(key, value)
	p.once.Do(func() {
		close(p.entered)
		// The test defers releasing the claim, even if it fails before the explicit release.
		<-p.release
	})
	return revision, err
}

// A sweeper reads the shared limits again right before each request it sends GitHub, so one that
// claimed a delivery before another sweeper recorded a limit sends nothing once it is in force,
// and undoes its claim.
func TestASweepPausedBeforeItsRequestSendsNothingUnderANewLimit(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-older", http.StatusServiceUnavailable, 2*time.Minute)
	h.fail("guid-newer", http.StatusServiceUnavailable, time.Minute)
	h.webhook.Limit(http.MethodPost, http.StatusTooManyRequests, http.Header{"Retry-After": {"3600"}})

	paused := &pausedClaim{KeyValue: h.state.Legacy(), entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(paused.release) })
	defer release()
	second := h.sweeper()
	pausedState := bus.NewKeyValue(paused, h.state.WatchHandle(), h.state.Streams())
	second.Open = func(context.Context) (bus.KeyValue, error) { return pausedState, nil }
	reports := make(chan redeliver.Report, 1)
	go func() {
		report, err := second.Sweep(context.Background(), redeliver.Options{})
		if err != nil {
			t.Errorf("the paused sweeper: %v", err)
		}
		reports <- report
	}()
	testwait.Receive(t, "the paused sweeper to claim guid-newer before it asks GitHub for it", paused.entered)
	first := h.sweep(redeliver.Options{})
	if first.RateLimitedUntil.IsZero() || len(h.requests()) != 1 {
		t.Fatalf("the first sweeper sent %d requests and recorded no limit: %+v", len(h.requests()), first)
	}
	release()
	report := testwait.Receive(t, "the paused sweep's report after its claim was released", reports)
	if got := len(h.requests()); got != 1 {
		t.Fatalf("redelivery requests %d, want 1: the paused sweeper asked GitHub inside the new limit", got)
	}
	if report.Complete || !report.RateLimitedUntil.Equal(first.RateLimitedUntil) {
		t.Fatalf("the paused sweeper reported complete=%t until %s, want it stopped at %s", report.Complete, report.RateLimitedUntil, first.RateLimitedUntil)
	}

	// Its claim was undone: once the limit passes, guid-newer is asked for as its first attempt.
	h.webhook.Limit(http.MethodPost, 0, nil)
	h.clock.Advance(2*time.Minute + time.Second)
	ratelimittest.PassLimits(t, h.database)
	if got := outcome(h.sweep(redeliver.Options{}), "guid-newer"); got != redeliver.Redelivered {
		t.Fatalf("after the limit: guid-newer outcome %q, want %q", got, redeliver.Redelivered)
	}
}

// A secondary limit met again and again on redelivery requests doubles the sweep's own backoff
// (one, two, then four minutes), and only the sweep's: the App's limit holds GitHub's minute, so
// once that minute has passed the App's own calls reach GitHub while the sweep still waits.
func TestARedeliveryBackoffHoldsTheSweepAndNotTheApp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-limited", http.StatusServiceUnavailable, time.Minute)
	h.webhook.Limit(http.MethodPost, http.StatusForbidden, nil) // a secondary limit: GitHub asks for a minute
	for strike := 1; strike <= 3; strike++ {
		ratelimittest.PassLimits(t, h.database)
		if report := h.sweep(redeliver.Options{}); report.RateLimitedUntil.IsZero() {
			t.Fatalf("sweep %d was not rate-limited: %+v", strike, report)
		}
	}
	if got := ratelimittest.RecordedWait(t, h.database, "redelivery"); got != 4*time.Minute {
		t.Fatalf("after three limits the sweep's backoff was recorded for %s, want four minutes", got)
	}
	if got := ratelimittest.RecordedWait(t, h.database, githubapp.AppScope); got != time.Minute {
		t.Fatalf("after three limits the App's limit was recorded for %s, want GitHub's minute", got)
	}
	ratelimittest.PassLimits(t, h.database)
	ratelimittest.HoldLimits(t, h.database, stagedAhead, "redelivery")
	listings := h.webhook.Listings()
	if _, err := h.client.DeliveryPage(context.Background(), ""); err != nil {
		t.Fatalf("the App's listing past GitHub's minute: %v", err)
	}
	if h.webhook.Listings() != listings+1 {
		t.Fatalf("the App's listing did not reach GitHub past GitHub's minute")
	}
	h.webhook.Limit(http.MethodPost, 0, nil)
	requests := len(h.requests())
	if report := h.sweep(redeliver.Options{}); report.RateLimitedUntil.IsZero() || len(h.requests()) != requests || h.webhook.Listings() != listings+1 {
		t.Fatalf("a sweep inside its own backoff called GitHub: %+v", report)
	}
}

// A dry run that meets a rate limit reports the backoff it would record and records none.
func TestADryRunAtARateLimitRecordsNoBackoff(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-listed", http.StatusServiceUnavailable, time.Minute)
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"90"}})
	report := h.sweep(redeliver.Options{Since: h.clock.Now().Add(-time.Hour), DryRun: true})
	if report.Complete || report.RateLimitedUntil.IsZero() {
		t.Fatalf("a rate-limited dry run reported complete=%t until %s", report.Complete, report.RateLimitedUntil)
	}
	if _, found, err := h.limits.Get(context.Background(), "redelivery"); err != nil || found {
		t.Fatalf("a dry run recorded a backoff (found %t, %v)", found, err)
	}
}

// A GUID GitHub recorded an OK attempt for is done, whatever its failures: its record is closed
// and it is never asked for again, even once its attempts are older than the window. Here GitHub
// carried out a redelivery request but its answer was lost (a 500), so the sweep first recorded a
// refusal.
func TestADeliveryGitHubRecordsAsDeliveredIsNotAskedAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-answer-lost", http.StatusBadGateway, time.Minute)
	h.webhook.AnswerAfterRedelivering(failed.ID, http.StatusInternalServerError)
	if got := outcome(h.sweep(redeliver.Options{}), "guid-answer-lost"); got != redeliver.RequestRefused {
		t.Fatalf("first sweep: outcome %q, want %q", got, redeliver.RequestRefused)
	}

	h.clock.Advance(2*time.Minute + time.Second)
	if got := outcome(h.sweep(redeliver.Options{}), "guid-answer-lost"); got != redeliver.Delivered {
		t.Fatalf("after GitHub recorded the redelivery OK: outcome %q, want %q", got, redeliver.Delivered)
	}
	h.clock.Advance(2 * time.Hour)
	h.sweep(redeliver.Options{})
	if got := len(h.requests()); got != 1 {
		t.Fatalf("redelivery requests %d, want 1: a delivered GUID was asked for again", got)
	}
}

// A 403 that carries no rate limit (the App lacks a permission) is GitHub refusing that one
// request: the sweep records the refusal and goes on to the next delivery.
func TestAForbiddenAnswerWithoutARateLimitIsARefusal(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for i := range 3 {
		failed := h.fail(fmt.Sprintf("guid-%d", i), http.StatusServiceUnavailable, time.Minute)
		h.webhook.Refuse(failed.ID, http.StatusForbidden)
	}
	report := h.sweep(redeliver.Options{})
	if got := report.Count(redeliver.RequestRefused); got != 3 || !report.Complete {
		t.Fatalf("refused %d of 3, complete=%t; want every delivery asked and refused", got, report.Complete)
	}
}

// Two sweepers over one state bucket (a deploy's overlap) request each delivery once.
func TestConcurrentSweepersRequestEachDeliveryOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for i := range 20 {
		h.fail(fmt.Sprintf("guid-%02d", i), http.StatusServiceUnavailable, time.Minute)
	}

	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := h.sweeper().Sweep(context.Background(), redeliver.Options{}); err != nil {
				t.Errorf("sweep: %v", err)
			}
		}()
	}
	testwait.Returns(t, "both concurrent sweeps to return", wg.Wait)

	requests := h.requests()
	unique := slices.Compact(slices.Sorted(slices.Values(requests)))
	if len(requests) != 20 || len(unique) != 20 {
		t.Fatalf("requests %d (%d distinct), want each of 20 deliveries once", len(requests), len(unique))
	}
}

// claimDeadline is how long a sweeper's claim on a delivery stands: three of the App client's
// request timeouts, longer than a live claimant's request to GitHub can take.
var claimDeadline = 3 * githubapp.RequestTimeout

// diesInRedeliver is the App webhook API as a sweeper sees it when its process is SIGKILLed inside
// a redelivery request: Redeliver ends the sweeping goroutine (runtime.Goexit), so nothing the
// sweeper would do once GitHub answered happens. With landed set the request reaches GitHub
// first, as when the process dies after GitHub accepted it; without, it never leaves the process.
type diesInRedeliver struct {
	redeliver.GitHub
	landed bool
}

func (d diesInRedeliver) Redeliver(ctx context.Context, deliveryID int64) error {
	if d.landed {
		_ = d.GitHub.Redeliver(ctx, deliveryID)
	}
	runtime.Goexit()
	return nil
}

// sweepAndDie runs one sweep, on the harness's bucket and clock, that dies in its first
// redelivery request, and returns once that sweep's goroutine has ended.
func (h *harness) sweepAndDie(landed bool) {
	h.t.Helper()
	dying := h.sweeper()
	dying.GitHub = diesInRedeliver{GitHub: h.client, landed: landed}
	returned := make(chan bool, 1)
	go func() {
		finished := false
		defer func() { returned <- finished }()
		_, _ = dying.Sweep(context.Background(), redeliver.Options{})
		finished = true
	}()
	if testwait.Receive(h.t, "the dying sweep's goroutine to end", returned) {
		h.t.Fatal("the dying sweep returned: it never reached a redelivery request")
	}
}

// A sweeper killed between its claim on a delivery and its request (a SIGKILL, an OOM kill, a
// lost node) never asked GitHub for it. Its claim stands for claimDeadline, longer than any live
// request takes; past that, the next sweep asks GitHub for the delivery as its first attempt.
func TestADeliveryWhoseSweeperDiedBeforeItsRequestIsRequestedPastTheClaimDeadline(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-orphaned", http.StatusServiceUnavailable, time.Minute)
	h.sweepAndDie(false)
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("the killed sweeper's request reached GitHub: %v", got)
	}

	h.clock.Advance(claimDeadline + time.Second)
	if got := outcome(h.sweep(redeliver.Options{}), "guid-orphaned"); got != redeliver.Redelivered {
		t.Fatalf("past the claim deadline: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
	if h.logs.count("webhook redelivered", "guid=guid-orphaned", "attempt=1") != 1 {
		t.Fatalf("the redelivery is not logged as the delivery's first attempt:\n%s", h.logs)
	}
}

// The same once the delivery's failed attempt is older than the sweep's listing, which reaches
// back only to its cursor: the listing no longer returns it, and the dead sweeper's claim is all
// that brings it back. The claim reaches the sweep that comes after because its write put the
// delivery's index entry there first (writeRecord): a claim whose entry the bucket refused leaves
// no record either, and is a delivery the listing still has. The sweeper that died made the first
// sweep, over the 72 hours, and so wrote no cursor; the sweep inside the claim's deadline writes
// the one the sweep an hour on lists from.
func TestADeliveryWhoseSweeperDiedBeforeItsRequestIsRequestedOutsideTheWindow(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-orphaned", http.StatusServiceUnavailable, 50*time.Minute)
	h.sweepAndDie(false)
	if got := outcome(h.sweep(redeliver.Options{}), "guid-orphaned"); got != redeliver.ClaimedElsewhere {
		t.Fatalf("the sweep that writes the cursor, inside the claim deadline: outcome %q, want %q", got, redeliver.ClaimedElsewhere)
	}

	h.clock.Advance(time.Hour)
	report := h.sweep(redeliver.Options{})
	if report.Listed != 0 {
		t.Fatalf("the listing still returned %d failed attempts, so this measures nothing", report.Listed)
	}
	if got := outcome(report, "guid-orphaned"); got != redeliver.Redelivered {
		t.Fatalf("outside the window: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
}

// A sweeper killed after GitHub accepted its request, before it recorded the answer: GitHub made
// the redelivery and logged it OK under the same GUID, so the sweep past the claim deadline finds
// the delivery delivered and asks GitHub nothing more, then or later.
func TestADeliveryWhoseSweeperDiedAfterGitHubAcceptedItsRequestIsNotRequestedAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-landed", http.StatusServiceUnavailable, time.Minute)
	h.sweepAndDie(true)
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("the killed sweeper's requests %v, want %v", got, want)
	}

	h.clock.Advance(claimDeadline + time.Second)
	if got := outcome(h.sweep(redeliver.Options{}), "guid-landed"); got != redeliver.Delivered {
		t.Fatalf("past the claim deadline: outcome %q, want %q", got, redeliver.Delivered)
	}
	h.clock.Advance(2 * time.Hour)
	h.sweep(redeliver.Options{})
	if got := len(h.requests()); got != 1 {
		t.Fatalf("redelivery requests %d, want 1: a delivery GitHub redelivered was asked for again", got)
	}
}

// heldRedeliver is the App webhook API whose redelivery request waits to be released before it
// goes to GitHub: a live sweeper whose request is still in flight.
type heldRedeliver struct {
	redeliver.GitHub
	entered, release chan struct{}
}

func (h heldRedeliver) Redeliver(ctx context.Context, deliveryID int64) error {
	close(h.entered)
	// The test defers releasing the request, even if it fails before the explicit release.
	<-h.release
	return h.GitHub.Redeliver(ctx, deliveryID)
}

// A sweeper whose request is still in flight holds its claim: another sweep inside the claim
// deadline counts the delivery claimed elsewhere and asks GitHub nothing, and GitHub's answer,
// once the claimant has it, is what the record keeps. Here the redelivery fails again, so the
// record's backoff, not the claim, is what the next sweep past the deadline waits on.
func TestALiveClaimantsDeliveryIsClaimedElsewhereInsideTheDeadline(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-in-flight", http.StatusServiceUnavailable, time.Minute)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusServiceUnavailable })
	held := heldRedeliver{GitHub: h.client, entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(held.release) })
	defer release()
	claimant := h.sweeper()
	claimant.GitHub = held
	reports := make(chan redeliver.Report, 1)
	go func() {
		report, err := claimant.Sweep(context.Background(), redeliver.Options{})
		if err != nil {
			t.Errorf("the claimant's sweep: %v", err)
		}
		reports <- report
	}()
	testwait.Receive(t, "the claimant to reach its held redelivery request", held.entered)

	h.clock.Advance(claimDeadline - time.Second)
	if got := outcome(h.sweep(redeliver.Options{}), "guid-in-flight"); got != redeliver.ClaimedElsewhere {
		t.Fatalf("inside the claim deadline: outcome %q, want %q", got, redeliver.ClaimedElsewhere)
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("a sweep asked GitHub for a delivery another sweeper holds: %v", got)
	}

	release()
	report := testwait.Receive(t, "the claimant's report after its request was released", reports)
	if got := outcome(report, "guid-in-flight"); got != redeliver.Redelivered {
		t.Fatalf("the claimant: outcome %q, want %q", got, redeliver.Redelivered)
	}
	h.clock.Advance(2 * time.Second)
	if got := outcome(h.sweep(redeliver.Options{}), "guid-in-flight"); got != redeliver.Waiting {
		t.Fatalf("past the claim deadline, inside the backoff: outcome %q, want %q", got, redeliver.Waiting)
	}
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
}

// A dry run reports a dead sweeper's claim inside its deadline as claimed elsewhere and a void
// one as a redelivery it would request, and requests nothing and writes nothing over the claim.
func TestADryRunReportsAClaimByItsDeadline(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-orphaned", http.StatusServiceUnavailable, time.Minute)
	h.sweepAndDie(false)
	dryRun := func() redeliver.Report {
		return h.sweep(redeliver.Options{Since: h.clock.Now().Add(-time.Hour), DryRun: true})
	}

	h.clock.Advance(claimDeadline - time.Second)
	if got := outcome(dryRun(), "guid-orphaned"); got != redeliver.ClaimedElsewhere {
		t.Fatalf("inside the claim deadline: outcome %q, want %q", got, redeliver.ClaimedElsewhere)
	}
	h.clock.Advance(2 * time.Second)
	if got := outcome(dryRun(), "guid-orphaned"); got != redeliver.WouldRedeliver {
		t.Fatalf("past the claim deadline: outcome %q, want %q", got, redeliver.WouldRedeliver)
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("a dry run requested %v", got)
	}

	if got := outcome(h.sweep(redeliver.Options{}), "guid-orphaned"); got != redeliver.Redelivered {
		t.Fatalf("the sweep after the dry runs: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
}

// With no cursor the sweep looks back the 72 hours GitHub keeps, so the first failed attempt of
// every delivery GitHub still has is in its listing. After a gap it resumes from its cursor, so a
// failure while it was not running is still caught.
func TestFirstSweepLooksBack72HoursThenResumesFromItsCursor(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-gone", http.StatusServiceUnavailable, 73*time.Hour)
	backlog := h.fail("guid-backlog", http.StatusServiceUnavailable, 50*time.Hour)
	recent := h.fail("guid-recent", http.StatusServiceUnavailable, 30*time.Minute)

	h.sweep(redeliver.Options{})
	if got, want := h.requests(), []int64{recent.ID, backlog.ID}; !slices.Equal(got, want) {
		t.Fatalf("first sweep requested %v, want the failures inside the 72 hours %v", got, want)
	}

	h.clock.Advance(3 * time.Hour)
	inGap := h.fail("guid-in-gap", http.StatusServiceUnavailable, 2*time.Hour)
	h.sweep(redeliver.Options{})
	if got, want := h.requests(), []int64{recent.ID, backlog.ID, inGap.ID}; !slices.Equal(got, want) {
		t.Fatalf("after a gap requested %v, want %v", got, want)
	}
	if h.logs.count("webhook redelivery sweep resuming after a gap") != 1 {
		t.Fatalf("no gap warning:\n%s", h.logs)
	}
}

// A sweep that stops at its request cap leaves its cursor where it was, so the next sweep lists
// the same window and takes the rest.
func TestASweepCutShortKeepsItsCursor(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep(redeliver.Options{}) // sets the cursor
	h.clock.Advance(3 * time.Hour)
	for i := range 3 {
		h.fail(fmt.Sprintf("guid-gap-%d", i), http.StatusServiceUnavailable, 2*time.Hour)
	}

	capped := h.sweeper()
	capped.MaxRequests = 2
	if _, err := capped.Sweep(context.Background(), redeliver.Options{}); err != nil {
		t.Fatalf("capped sweep: %v", err)
	}
	if got := len(h.requests()); got != 2 {
		t.Fatalf("capped sweep made %d requests, want 2", got)
	}
	h.clock.Advance(2 * time.Minute)
	h.sweep(redeliver.Options{})
	if got := len(slices.Compact(slices.Sorted(slices.Values(h.requests())))); got != 3 {
		t.Fatalf("after the next sweep %d distinct deliveries requested, want 3", got)
	}
}

// Several failed attempts under one GUID are one delivery: it is requested once, by its newest id.
func TestOneDeliveryFailedTwiceIsRequestedOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-twice", http.StatusServiceUnavailable, 2*time.Minute)
	newest := h.fail("guid-twice", http.StatusServiceUnavailable, time.Minute)

	h.sweep(redeliver.Options{})
	if got, want := h.requests(), []int64{newest.ID}; !slices.Equal(got, want) {
		t.Fatalf("requests %v, want %v", got, want)
	}
}

// A dry run reports what a sweep over the window would do and changes nothing: no request, no
// state, no alarm line, no cursor. The continuous sweep that follows is a first sweep, and what
// it leaves in the bucket is the whole of what a sweep writes: its cursor, the index's back-fill
// marker, a record for every delivery it decided and an index entry for every one still open.
func TestDryRunReportsWithoutActing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-expiring", http.StatusServiceUnavailable, 72*time.Hour)
	h.fail("guid-backlog", http.StatusServiceUnavailable, 2*time.Hour)
	h.fail("guid-refused", http.StatusBadRequest, 10*time.Minute)

	report := h.sweep(redeliver.Options{Since: h.clock.Now().Add(-72 * time.Hour), DryRun: true})
	for guid, want := range map[string]redeliver.Outcome{
		"guid-expiring": redeliver.Expired,
		"guid-backlog":  redeliver.WouldRedeliver,
		"guid-refused":  redeliver.WouldRedeliver,
	} {
		if got := outcome(report, guid); got != want {
			t.Fatalf("%s outcome %q, want %q", guid, got, want)
		}
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("a dry run requested %v", got)
	}
	var written []string
	if _, err := kvwatch.ScanExistingKeys(context.Background(), h.state, jetstream.AllKeys, "redelivery state", kvwatch.ScanIdleTimeout, slog.New(slog.DiscardHandler), func(entry kvwatch.Entry) error {
		written = append(written, entry.Key)
		return nil
	}, kvwatch.ScanMetaOnly()); err != nil || len(written) != 0 {
		t.Fatalf("a dry run wrote state %v (listing: %v)", written, err)
	}
	if h.logs.count("webhook delivery expired undelivered") != 0 {
		t.Fatalf("a dry run logged the alarm line:\n%s", h.logs)
	}

	h.sweep(redeliver.Options{})
	if got := len(h.requests()); got != 2 {
		t.Fatalf("the continuous sweep made %d requests, want 2: a first sweep over the 72 hours", got)
	}
	if got := h.logs.count("webhook delivery expired undelivered", "guid=guid-expiring"); got != 1 {
		t.Fatalf("the continuous sweep logged the expiry %d times, want once:\n%s", got, h.logs)
	}
	// The two deliveries it redelivered are next looked at nine tenths of the first backoff on,
	// at the next sweep (duty.LeasePeriod), and the expired one is asked for no more, so no entry
	// is owed it.
	due := h.clock.Now().Add(duty.LeasePeriod(2 * time.Minute))
	want := []string{
		"cursor", "index",
		"guid.guid-expiring", "guid.guid-backlog", "guid.guid-refused",
		redeliver.PendingKey(due, "guid-backlog"), redeliver.PendingKey(due, "guid-refused"),
	}
	slices.Sort(want)
	if got := slices.Sorted(slices.Values(h.keys())); !slices.Equal(got, want) {
		t.Fatalf("the continuous sweep left %v in the bucket, want %v", got, want)
	}
}

// The running sweep repairs its index as it reads it: an entry no open record names is what a
// sweeper that died mid-write left behind, and the sweep that reads it deletes it (openDue). A dry
// run writes nothing at all, so it leaves that entry where it is and the next sweep that acts is
// what repairs it.
func TestAContinuousDryRunLeavesAStrayIndexEntry(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// The key is the index's own (redeliver.PendingKey): a minute inside the sweep's window and
	// older than the margin the repair leaves an entry another sweeper may be about to name
	// (cursorOverlap), and a GUID the bucket holds no record for.
	stray := redeliver.PendingKey(h.clock.Now().Add(-5*time.Minute), "guid-gone")
	if _, err := h.state.Put(stray, nil); err != nil {
		t.Fatalf("write the stray index entry: %v", err)
	}
	h.fail("guid-backlog", http.StatusServiceUnavailable, time.Minute)

	if got := outcome(h.sweep(redeliver.Options{DryRun: true}), "guid-backlog"); got != redeliver.WouldRedeliver {
		t.Fatalf("the dry run: outcome %q, want %q", got, redeliver.WouldRedeliver)
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("a dry run requested %v", got)
	}
	// A bucket with nothing in it answers ErrNoKeysFound rather than an empty list, and that is
	// just what a dry run that deleted the entry leaves, so the keys are read through the harness
	// and the failures below name the defect rather than the read.
	if held := h.keys(); !slices.Contains(held, stray) {
		t.Fatalf("a dry run deleted the stray index entry %s, leaving %v", stray, held)
	}

	h.sweep(redeliver.Options{})
	if held := h.keys(); slices.Contains(held, stray) {
		t.Fatalf("the running sweep left the stray index entry %s", stray)
	}
}

// What the running sweep reads is the index entries its window holds, and nothing else: a
// delivery whose next request is an hour away costs it nothing until that hour is up. That is the
// whole of why the index exists -- reading every record in the bucket, three days of them, every
// two minutes, is what it saves -- so a delivery that is not due is absent from the report
// altogether rather than reported as waiting, and the entries the index watch delivered are
// counted (Report.IndexEntries) so the cost of a window is something a test can hold.
func TestASweepReadsOnlyDuePendingEntries(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep(redeliver.Options{}) // the cursor, so the sweeps below list back to it and not 72 hours
	for _, guid := range []string{"guid-later-1", "guid-later-2"} {
		failed := h.fail(guid, http.StatusServiceUnavailable, 0)
		h.webhook.Refuse(failed.ID, http.StatusUnprocessableEntity)
	}
	h.toTheLongestBackoff()

	// The due delivery fails half a minute after the last sweep above, and the next sweep comes
	// two and a half minutes after that: its listing, which on this quiet webhook reaches back to
	// two minutes before the last sweep, holds the failed attempt, so it requests the delivery.
	// The sweep eight minutes on lists back only to two minutes before that request, which is after
	// the failed attempt, so by the time the delivery is due its index entry is all that brings it
	// back.
	h.clock.Advance(30 * time.Second)
	due := h.fail("guid-due", http.StatusServiceUnavailable, 0)
	h.webhook.Refuse(due.ID, http.StatusUnprocessableEntity)
	h.clock.Advance(150 * time.Second)
	if got := outcome(h.sweep(redeliver.Options{}), "guid-due"); got != redeliver.RequestRefused {
		t.Fatalf("the sweep that first requested guid-due: outcome %q, want %q", got, redeliver.RequestRefused)
	}
	h.webhook.Refuse(due.ID, 0)
	h.clock.Advance(8 * time.Minute)

	report := h.sweep(redeliver.Options{})
	if report.Listed != 0 {
		t.Fatalf("the sweep listed %d failed attempts, so it is not the index under test", report.Listed)
	}
	if report.IndexEntries != 1 {
		t.Fatalf("the sweep's index watch delivered %d entries, want 1: only guid-due is due", report.IndexEntries)
	}
	if got := outcome(report, "guid-due"); got != redeliver.Redelivered {
		t.Fatalf("guid-due outcome %q, want %q", got, redeliver.Redelivered)
	}
	for _, guid := range []string{"guid-later-1", "guid-later-2"} {
		if got := outcome(report, guid); got != "" {
			t.Fatalf("%s is due in an hour and the sweep decided it %q: it read a record it was not owed", guid, got)
		}
	}
}

// refusingIndex is the sweep's state bucket whose index entries NATS will not take: every Put of
// a `pending.` key fails, and every other write is the bucket's own.
type refusingIndex struct {
	natsgo.KeyValue
	refused error
}

func (r refusingIndex) Put(key string, value []byte) (uint64, error) {
	if strings.HasPrefix(key, redeliver.PendingPrefix) {
		return 0, r.refused
	}
	return r.KeyValue.Put(key, value)
}

// A record is written after the index entry that names it, so a delivery whose entry the bucket
// refused is left exactly as it was: no record, a sweep that reports itself incomplete, and a
// cursor that stays where it is, which is what makes the sweep after it read the same window and
// decide the delivery again. A record written with no entry behind it would be a delivery nothing
// ever looks at again once its failed attempt leaves the listing's window.
func TestAFailedIndexWriteLeavesTheDeliveryForTheNextSweep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep(redeliver.Options{}) // the cursor the failed write must leave where it is
	cursor := h.cursor()
	h.clock.Advance(redeliver.Interval)
	failed := h.fail("guid-unwritten", http.StatusServiceUnavailable, time.Minute)

	refused := errors.New("nats: no responders available for request")
	sweeper := h.sweeper()
	sweeper.Open = func(context.Context) (bus.KeyValue, error) {
		refusing := refusingIndex{KeyValue: h.state.Legacy(), refused: refused}
		return bus.NewKeyValue(refusing, h.state.WatchHandle(), h.state.Streams()), nil
	}
	report, err := sweeper.Sweep(context.Background(), redeliver.Options{})
	if err != nil {
		t.Fatalf("the sweep whose index entry was refused: %v", err)
	}
	if report.Complete {
		t.Fatalf("the sweep reported itself complete: %+v", report)
	}
	if _, err := h.state.Get("guid.guid-unwritten"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("reading the record of guid-unwritten gave %v, want %v: it was written over an entry that was not", err, natsgo.ErrKeyNotFound)
	}
	if got := h.cursor(); !got.Equal(cursor) {
		t.Fatalf("the cursor moved to %s, want the %s it was at", got, cursor)
	}

	if got := outcome(h.sweep(redeliver.Options{}), "guid-unwritten"); got != redeliver.Redelivered {
		t.Fatalf("the sweep after it: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
}

// refusingRecord is the sweep's state bucket whose record writes NATS will not take: every write
// of a `guid.` key fails with an error that is not a conflict, and every other write is the
// bucket's own. Such a refusal is not a compare-and-set lost to another sweeper: no other writer
// moved the delivery on, and the record keeps exactly what it held.
type refusingRecord struct {
	natsgo.KeyValue
	refused error
}

func (r refusingRecord) Create(key string, value []byte) (uint64, error) {
	if strings.HasPrefix(key, "guid.") {
		return 0, r.refused
	}
	return r.KeyValue.Create(key, value)
}

func (r refusingRecord) Update(key string, value []byte, last uint64) (uint64, error) {
	if strings.HasPrefix(key, "guid.") {
		return 0, r.refused
	}
	return r.KeyValue.Update(key, value, last)
}

// A record write the bucket refused moved nothing: the record keeps the Pending it had, and that
// entry is behind the floor of a sweep whose cursor moved on. The delivery below is in no sweep's
// listing, its failed attempt being two hours old, and the index entry its record names is keyed
// a minute before the cursor, so the index is the only thing that brings it back and only a
// cursor left where it was reaches that far. A sweep that read the refusal as another sweeper's
// compare-and-set -- which really does move the delivery on -- would count itself complete and
// carry its cursor past the entry, and nothing would read that delivery again. So a refused write
// leaves the sweep incomplete, its cursor where it was, and the delivery to the sweep after it.
func TestARefusedRecordWriteLeavesTheDeliveryForTheNextSweep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep(redeliver.Options{}) // the cursor the refused write must leave where it is
	cursor := h.cursor()
	h.clock.Advance(redeliver.Interval)
	failed := h.fail("guid-unwritten", http.StatusServiceUnavailable, 2*time.Hour)
	due := cursor.Add(-time.Minute)
	entry := redeliver.PendingKey(due, "guid-unwritten")
	stored, err := json.Marshal(map[string]any{
		"attempts": 1, "refusals": 0, "last_attempt_at": due.Add(-2 * time.Minute),
		"next_attempt_at": due, "first_delivered_at": failed.DeliveredAt,
		"delivery": failed, "pending": entry,
	})
	if err != nil {
		t.Fatalf("encode the record the index brings back: %v", err)
	}
	if _, err := h.state.Create("guid.guid-unwritten", stored); err != nil {
		t.Fatalf("write the record the index brings back: %v", err)
	}
	if _, err := h.state.Put(entry, nil); err != nil {
		t.Fatalf("write the index entry that names it: %v", err)
	}

	refused := errors.New("nats: no responders available for request")
	sweeper := h.sweeper()
	sweeper.Open = func(context.Context) (bus.KeyValue, error) {
		refusing := refusingRecord{KeyValue: h.state.Legacy(), refused: refused}
		return bus.NewKeyValue(refusing, h.state.WatchHandle(), h.state.Streams()), nil
	}
	report, err := sweeper.Sweep(context.Background(), redeliver.Options{})
	if err != nil {
		t.Fatalf("the sweep whose record write was refused: %v", err)
	}
	if report.Listed != 0 {
		t.Fatalf("the sweep listed %d failed attempts, so the index is not what found the delivery", report.Listed)
	}
	if report.Complete {
		t.Fatalf("the sweep reported itself complete: %+v", report)
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("the sweep asked GitHub for %v under a claim the bucket refused", got)
	}
	if got := h.cursor(); !got.Equal(cursor) {
		t.Fatalf("the cursor moved to %s, want the %s it was at", got, cursor)
	}

	if got := outcome(h.sweep(redeliver.Options{}), "guid-unwritten"); got != redeliver.Redelivered {
		t.Fatalf("the sweep after it: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
}

// A stray index entry is what a sweeper that died mid-write leaves: one written before a record
// write that never landed, or one a record has moved away from whose delete never reached NATS.
// The sweep that reads a stray deletes it and decides nothing from it, whether the record it
// names is closed or names an entry of its own, and the delivery the same window really does owe
// a sweep is acted on all the same.
func TestAStaleIndexEntryIsDeletedAndTheDeliveryIsNotLost(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep(redeliver.Options{})                            // the cursor
	h.fail("guid-closed", http.StatusServiceUnavailable, 0) // its redelivery succeeds, so the sweep after closes it
	waiting := h.fail("guid-waiting", http.StatusServiceUnavailable, 0)
	h.webhook.Refuse(waiting.ID, http.StatusUnprocessableEntity)
	h.toTheLongestBackoff()

	// As in TestASweepReadsOnlyDuePendingEntries: the sweep below lists guid-due's failed attempt
	// and requests it, and the one eight minutes on lists it no more.
	h.clock.Advance(30 * time.Second)
	due := h.fail("guid-due", http.StatusServiceUnavailable, 0)
	h.webhook.Refuse(due.ID, http.StatusUnprocessableEntity)
	h.clock.Advance(150 * time.Second)
	if got := outcome(h.sweep(redeliver.Options{}), "guid-due"); got != redeliver.RequestRefused {
		t.Fatalf("the sweep that first requested guid-due: outcome %q, want %q", got, redeliver.RequestRefused)
	}
	h.webhook.Refuse(due.ID, 0)
	h.clock.Advance(8 * time.Minute)
	// Both strays fall in the window the sweep below reads: one names a record the sweep closed
	// five minutes after its first request, the other a record whose own entry is an hour on.
	strays := []string{
		redeliver.PendingKey(h.clock.Now().Add(-5*time.Minute), "guid-closed"),
		redeliver.PendingKey(h.clock.Now().Add(-5*time.Minute), "guid-waiting"),
	}
	for _, stray := range strays {
		if _, err := h.state.Put(stray, nil); err != nil {
			t.Fatalf("write the stray index entry %s: %v", stray, err)
		}
	}

	report := h.sweep(redeliver.Options{})
	if report.IndexEntries != 3 {
		t.Fatalf("the sweep's index watch delivered %d entries, want 3: the two strays and guid-due", report.IndexEntries)
	}
	if got := outcome(report, "guid-due"); got != redeliver.Redelivered {
		t.Fatalf("guid-due outcome %q, want %q: a stray entry beside it stopped the sweep acting", got, redeliver.Redelivered)
	}
	for _, guid := range []string{"guid-closed", "guid-waiting"} {
		if got := outcome(report, guid); got != "" {
			t.Fatalf("the stray entry of %s was decided %q, want no decision at all", guid, got)
		}
	}
	held := h.keys()
	for _, stray := range strays {
		if slices.Contains(held, stray) {
			t.Fatalf("the sweep left the stray index entry %s", stray)
		}
	}
	if entries := h.indexEntries("guid-waiting"); entries != 1 {
		t.Fatalf("guid-waiting has %d index entries after the sweep, want the one its record names: %v", entries, held)
	}
}

// A stray is deleted only once its key is older than the margin the repair leaves. An entry is
// written before the record that names it, so an entry keyed inside the margin may be one another
// sweeper has just written and is about to name, and deleting it would leave that record naming a
// key that is gone. A key is truncated to its minute, so the margin is cursorOverlap and a minute:
// an entry keyed at the minute cursorOverlap before now may have been written at any moment up to
// a minute after that key, which is inside the overlap, and so is kept.
//
// Here the clock is taken to half a minute past the minute, so each key falls on its own side of
// the margin: one stray is keyed in the sweep's own minute, one at the minute cursorOverlap
// before it, which the margin keeps, and one five minutes back, which it deletes. The record of
// the delivery all three name is waiting out the longest backoff, so it names none of them.
func TestAStrayIndexEntryIsDeletedOnlyPastTheMargin(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// The margin is measured from now against a key truncated to its minute, so it stands clear
	// of a key only on a clock that is not on a minute boundary. The harness starts on whatever
	// second the test began at; this takes it forward to the next :30. The sweeper's own clock is
	// all this moves -- a recorded rate limit is judged by the database's clock, and this test
	// records none.
	h.clock.Advance(time.Duration((90-h.clock.Now().Second())%60) * time.Second)
	h.sweep(redeliver.Options{}) // the cursor
	waiting := h.fail("guid-waiting", http.StatusServiceUnavailable, 0)
	h.webhook.Refuse(waiting.ID, http.StatusUnprocessableEntity)
	h.toTheLongestBackoff()
	own := h.pendingOf("guid-waiting")
	if own == "" {
		t.Fatalf("the record of guid-waiting names no index entry: %v", h.keys())
	}

	// Eight minutes on, the sweep's window reaches back past all three strays and its minute is
	// not the one the record's own entry, an hour out, is keyed in.
	h.clock.Advance(8 * time.Minute)
	fresh := redeliver.PendingKey(h.clock.Now(), "guid-waiting")
	// cursorOverlap before the sweep's own minute: the oldest key an entry another sweeper is
	// about to name can carry. The margin is read from the sweep's own constant, so the test
	// cannot hold one margin while the sweep keeps another.
	edge := redeliver.PendingKey(h.clock.Now().Truncate(time.Minute).Add(-redeliver.CursorOverlap), "guid-waiting")
	old := redeliver.PendingKey(h.clock.Now().Add(-5*time.Minute), "guid-waiting")
	for _, stray := range []string{fresh, edge, old} {
		if _, err := h.state.Put(stray, nil); err != nil {
			t.Fatalf("write the stray index entry %s: %v", stray, err)
		}
	}

	report := h.sweep(redeliver.Options{})
	if report.Listed != 0 {
		t.Fatalf("the sweep listed %d failed attempts, so the record may have been rewritten under the strays", report.Listed)
	}
	held := h.keys()
	if !slices.Contains(held, fresh) {
		t.Fatalf("the sweep deleted %s, an entry keyed in its own minute that another sweeper may be about to name: %v", fresh, held)
	}
	if !slices.Contains(held, edge) {
		t.Fatalf("the sweep deleted %s, an entry whose writer may be inside the overlap a cursor leaves: %v", edge, held)
	}
	if slices.Contains(held, old) {
		t.Fatalf("the sweep left the stray index entry %s, keyed before the margin: %v", old, held)
	}
	if !slices.Contains(held, own) {
		t.Fatalf("the sweep deleted %s, the entry the record of guid-waiting names: %v", own, held)
	}
}

// countingBucket is the sweep's state bucket as its scans reach it, the jetstream handle, counting
// the two reads a sweep makes of it: the scan of every record the bucket holds (Watch, one pattern)
// and the index's own window (WatchFiltered, one watch carrying one pattern per minute of it).
type countingBucket struct {
	jetstream.KeyValue
	mu      sync.Mutex
	scans   int
	windows int
}

func (c *countingBucket) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	c.mu.Lock()
	c.scans++
	c.mu.Unlock()
	return c.KeyValue.Watch(ctx, keys, opts...)
}

func (c *countingBucket) WatchFiltered(ctx context.Context, keys []string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	c.mu.Lock()
	c.windows++
	c.mu.Unlock()
	return c.KeyValue.WatchFiltered(ctx, keys, opts...)
}

func (c *countingBucket) counts() (scans, windows int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.scans, c.windows
}

// A record an older build wrote names no index entry, so an index read would never return it and
// its delivery is lost the moment its failed attempt leaves the listing's window. The first sweep
// of a build that writes entries gives every such record one, and marks the bucket so the scan of
// every record that costs is not repeated: the marker holds the moment that sweep worked from,
// and no sweep inside the Lookback after it scans again, so the repair stands without being paid
// for every two minutes.
func TestARecordWithNoIndexEntryIsBackfilledOnTheFirstSweep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// The bucket as an older build left it: its cursor, and an open record that names no index
	// entry, whose failed attempt is two hours old and so outside every window these sweeps list.
	now := h.clock.Now().UTC()
	if _, err := h.state.Put("cursor", fmt.Appendf(nil, `{"at":%q}`, now.Format(time.RFC3339))); err != nil {
		t.Fatalf("write the cursor an older build left: %v", err)
	}
	failed := h.fail("guid-unindexed", http.StatusServiceUnavailable, 2*time.Hour)
	stored, err := json.Marshal(map[string]any{
		"attempts": 1, "refusals": 0, "last_attempt_at": now.Add(-2 * time.Hour),
		"next_attempt_at": now.Add(-time.Hour), "first_delivered_at": failed.DeliveredAt,
		"delivery": failed,
	})
	if err != nil {
		t.Fatalf("encode the record an older build wrote: %v", err)
	}
	if _, err := h.state.Create("guid.guid-unindexed", stored); err != nil {
		t.Fatalf("write the record an older build wrote: %v", err)
	}

	counting := &countingBucket{KeyValue: h.state.WatchHandle()}
	sweeper := h.sweeper()
	sweeper.Open = func(context.Context) (bus.KeyValue, error) {
		return bus.NewKeyValue(h.state.Legacy(), counting, h.state.Streams()), nil
	}
	report, err := sweeper.Sweep(context.Background(), redeliver.Options{})
	if err != nil {
		t.Fatalf("the first sweep: %v", err)
	}
	if report.Listed != 0 {
		t.Fatalf("the sweep listed %d failed attempts, so the back-fill is not what found the delivery", report.Listed)
	}
	if got := outcome(report, "guid-unindexed"); got != redeliver.Redelivered {
		t.Fatalf("guid-unindexed outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
	if _, err := h.state.Get("index"); err != nil {
		t.Fatalf("read the index marker the back-fill writes: %v", err)
	}
	if entries := h.indexEntries("guid-unindexed"); entries != 1 {
		t.Fatalf("guid-unindexed has %d index entries after the back-fill, want one: %v", entries, h.keys())
	}
	if scans, windows := counting.counts(); scans != 1 || windows != 1 {
		t.Fatalf("the first sweep made %d whole-bucket scans and %d index reads, want 1 and 1", scans, windows)
	}

	h.clock.Advance(redeliver.Interval)
	if _, err := sweeper.Sweep(context.Background(), redeliver.Options{}); err != nil {
		t.Fatalf("the second sweep: %v", err)
	}
	if scans, windows := counting.counts(); scans != 1 || windows != 2 {
		t.Fatalf("after two sweeps the bucket was scanned whole %d times and read by window %d, want 1 and 2: the second sweep scanned it again", scans, windows)
	}
}

// recordWithoutPending is a delivery's record in the shape a build without the sweep's index
// writes it: the JSON carries no `pending` field at all, since that build's record has none. It
// is written out as the other build's own JSON rather than taken from a record this build
// encodes, so what the test holds is the shape a rolling deploy really leaves behind.
func recordWithoutPending(tb testing.TB, now time.Time, failed githubtest.Delivery) []byte {
	tb.Helper()
	stored, err := json.Marshal(map[string]any{
		"attempts": 1, "refusals": 0, "last_attempt_at": now.Add(-2 * time.Hour),
		"next_attempt_at": now.Add(-time.Hour), "first_delivered_at": failed.DeliveredAt,
		"delivery": failed,
	})
	if err != nil {
		tb.Fatalf("encode the record a build without the index wrote: %v", err)
	}
	return stored
}

// The back-fill's marker holds the whole-record scan off for a Lookback, so a back-fill that did
// not write a record must leave the bucket unmarked whatever stopped the write: the next sweep
// reads every record again rather than the one an hour on. A write the bucket refused indexed
// nothing at all, and a compare-and-set it lost may have been lost to a build that writes no
// index entry.
func TestABackfillWhoseRecordWriteIsRefusedLeavesTheIndexUnmarked(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// The bucket as a build without the index left it: its cursor, and an open record that names
	// no index entry, whose failed attempt is two hours old and so outside the window this sweep
	// lists.
	now := h.clock.Now().UTC()
	if _, err := h.state.Put("cursor", fmt.Appendf(nil, `{"at":%q}`, now.Format(time.RFC3339))); err != nil {
		t.Fatalf("write the cursor a build without the index left: %v", err)
	}
	failed := h.fail("guid-unindexed", http.StatusServiceUnavailable, 2*time.Hour)
	if _, err := h.state.Create("guid.guid-unindexed", recordWithoutPending(t, now, failed)); err != nil {
		t.Fatalf("write the record a build without the index wrote: %v", err)
	}

	refused := errors.New("nats: no responders available for request")
	sweeper := h.sweeper()
	sweeper.Open = func(context.Context) (bus.KeyValue, error) {
		refusing := refusingRecord{KeyValue: h.state.Legacy(), refused: refused}
		return bus.NewKeyValue(refusing, h.state.WatchHandle(), h.state.Streams()), nil
	}
	report, err := sweeper.Sweep(context.Background(), redeliver.Options{})
	if err != nil {
		t.Fatalf("the sweep whose back-fill write was refused: %v", err)
	}
	if report.Listed != 0 {
		t.Fatalf("the sweep listed %d failed attempts, so the back-fill is not what read the record", report.Listed)
	}
	if _, err := h.state.Get("index"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("reading the index marker gave %v, want %v: a back-fill that indexed no record marked the bucket, and nothing reads that record again for about 68 minutes", err, natsgo.ErrKeyNotFound)
	}
	if report.Complete {
		t.Fatalf("the sweep reported itself complete: %+v", report)
	}
}

// conflictingRecord is the sweep's state bucket whose first record write loses its
// compare-and-set, as one whose record another writer moved between the read and the write does:
// NATS answers a write over a revision that is no longer the last with a wrong last sequence
// error, which nats.go v1.55.0 wraps in nats.ErrKeyRevisionMismatch. Every write after that first
// one is the bucket's own.
type conflictingRecord struct {
	natsgo.KeyValue
	lost atomic.Bool
}

func (c *conflictingRecord) Update(key string, value []byte, last uint64) (uint64, error) {
	if strings.HasPrefix(key, "guid.") && c.lost.CompareAndSwap(false, true) {
		moved := &natsgo.APIError{Code: 400, ErrorCode: natsgo.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence: 1"}
		return 0, fmt.Errorf("%w: %w", moved, natsgo.ErrKeyRevisionMismatch)
	}
	return c.KeyValue.Update(key, value, last)
}

// A back-fill write that lost its compare-and-set indexed nothing it can count on: the writer that
// won the race may be a build that keeps no Pending, which leaves the record with no index entry
// at all. Marking the bucket over that write would hide the record from every read the sweep makes
// until the marker went stale, about 68 minutes on, so a lost race leaves the bucket unmarked
// exactly as a refused write does.
func TestABackfillThatLosesItsRecordRaceLeavesTheIndexUnmarked(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// The bucket as a build without the index left it: its cursor, and an open record that names
	// no index entry, whose failed attempt is two hours old and so outside the window this sweep
	// lists.
	now := h.clock.Now().UTC()
	if _, err := h.state.Put("cursor", fmt.Appendf(nil, `{"at":%q}`, now.Format(time.RFC3339))); err != nil {
		t.Fatalf("write the cursor a build without the index left: %v", err)
	}
	failed := h.fail("guid-unindexed", http.StatusServiceUnavailable, 2*time.Hour)
	if _, err := h.state.Create("guid.guid-unindexed", recordWithoutPending(t, now, failed)); err != nil {
		t.Fatalf("write the record a build without the index wrote: %v", err)
	}

	sweeper := h.sweeper()
	sweeper.Open = func(context.Context) (bus.KeyValue, error) {
		return bus.NewKeyValue(&conflictingRecord{KeyValue: h.state.Legacy()}, h.state.WatchHandle(), h.state.Streams()), nil
	}
	report, err := sweeper.Sweep(context.Background(), redeliver.Options{})
	if err != nil {
		t.Fatalf("the sweep whose back-fill lost its record race: %v", err)
	}
	if report.Listed != 0 {
		t.Fatalf("the sweep listed %d failed attempts, so the back-fill is not what read the record", report.Listed)
	}
	if _, err := h.state.Get("index"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("reading the index marker gave %v, want %v: a back-fill whose write another writer won marked the bucket, and nothing reads that record again for about 68 minutes", err, natsgo.ErrKeyNotFound)
	}
	if report.Complete {
		t.Fatalf("the sweep reported itself complete: %+v", report)
	}
}

// A build without the sweep's index creates a record at its first claim: no index entry, and no
// Pending to name one. A refused request adds no attempt to GitHub's log, so once that delivery's
// failed attempt is older than Lookback nothing lists it, and the back-fill's whole-record scan is
// all that can find it. A marker a sweep of this build left holds that scan off for a Lookback,
// so such a record would wait about 68 minutes for the sweep that scans again, while the older
// build goes on creating more; a cursor an older build wrote -- one without the mark every sweep
// of this build writes -- runs the back-fill whatever the marker says.
func TestABackfillRunsUnderAnOlderBuildsCursorWhateverTheMarkerSays(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	// The bucket as a rollback leaves it: a fresh marker, one whose moment is inside this
	// sweep's Lookback, so the marker alone would hold the whole-record scan off, a cursor the
	// older build has rewritten since, and an open record that older build created, naming no
	// index entry, whose failed attempt is two hours old and so outside the window this sweep
	// lists.
	now := h.clock.Now().UTC()
	if _, err := h.state.Put("index", fmt.Appendf(nil, `{"at":%q}`, now.Format(time.RFC3339))); err != nil {
		t.Fatalf("write the index marker a sweep of this build left: %v", err)
	}
	if _, err := h.state.Put("cursor", fmt.Appendf(nil, `{"at":%q}`, now.Format(time.RFC3339))); err != nil {
		t.Fatalf("write the cursor the older build left: %v", err)
	}
	failed := h.fail("guid-unindexed", http.StatusServiceUnavailable, 2*time.Hour)
	if _, err := h.state.Create("guid.guid-unindexed", recordWithoutPending(t, now, failed)); err != nil {
		t.Fatalf("write the record the older build created: %v", err)
	}

	report := h.sweep(redeliver.Options{})
	if report.Listed != 0 {
		t.Fatalf("the sweep listed %d failed attempts, so the back-fill is not what found the delivery", report.Listed)
	}
	if got := outcome(report, "guid-unindexed"); got != redeliver.Redelivered {
		t.Fatalf("guid-unindexed outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
	if entries := h.indexEntries("guid-unindexed"); entries != 1 {
		t.Fatalf("guid-unindexed has %d index entries after the back-fill, want one: %v", entries, h.keys())
	}
}

// A build without the sweep's index rewrites a record without the Pending that names its index
// entry, which an ordinary rolling deploy makes and a rollback and roll-forward inside the
// marker's Lookback makes again. The entry naming such a record is not a stray: a record that
// names no entry disowns none, so the entry is adopted, its delivery is decided like any other
// due one, and the write that decides it gives the record an entry of its own again. Deleting it
// as a stray would lose the delivery until the marker went stale and a back-fill found the
// record, about 68 minutes later.
func TestAnIndexEntryWhoseRecordNamesNoneIsAdopted(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep(redeliver.Options{}) // the cursor, and the marker that says every open record is indexed
	if _, err := h.state.Get("index"); err != nil {
		t.Fatalf("read the index marker the first sweep writes: %v", err)
	}
	// The delivery's failed attempt is two hours old, so no window this sweep lists returns it:
	// its index entry is all that brings it back.
	now := h.clock.Now().UTC()
	failed := h.fail("guid-rewritten", http.StatusServiceUnavailable, 2*time.Hour)
	if _, err := h.state.Create("guid.guid-rewritten", recordWithoutPending(t, now, failed)); err != nil {
		t.Fatalf("write the record the other build rewrote: %v", err)
	}
	entry := redeliver.PendingKey(now.Add(-time.Minute), "guid-rewritten")
	if _, err := h.state.Put(entry, nil); err != nil {
		t.Fatalf("write the index entry that names it: %v", err)
	}

	report := h.sweep(redeliver.Options{})
	if report.Listed != 0 {
		t.Fatalf("the sweep listed %d failed attempts, so the index is not what found the delivery", report.Listed)
	}
	if got := outcome(report, "guid-rewritten"); got != redeliver.Redelivered {
		t.Fatalf("guid-rewritten outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
	pending := h.pendingOf("guid-rewritten")
	if pending == "" {
		t.Fatalf("the record names no index entry after the sweep, so nothing brings its delivery back: %v", h.keys())
	}
	if held := h.keys(); !slices.Contains(held, pending) {
		t.Fatalf("the record names the index entry %s, which the bucket does not hold: %v", pending, held)
	}
}

// A build without the sweep's index claims a delivery by rewriting its record without the Pending
// that names its index entry, and a process killed between that claim and its outcome write
// leaves the claim standing until it is void. The entry naming that record is adopted rather than
// deleted, but a sweep that reported the live claim and moved on would leave nothing behind: its
// cursor passes the entry it read, the record names none of its own, and the back-fill's marker
// holds the whole-record scan off for a Lookback. So the sweep that meets a live claim over a
// record naming no entry writes the entry the claim's end is owed, and the sweep after the claim
// is void asks GitHub for the delivery.
//
// Here the older build's process holds the lease and claims the delivery late in its paced sweep,
// this build sweeps five minutes after the entry was written and ten minutes before the next
// sweep, and the delivery's failed attempt is two hours old, so nothing but the index brings it
// back.
func TestALiveClaimOverARecordNamingNoIndexEntryIsIndexedAtItsClaimEnd(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.sweep(redeliver.Options{}) // the cursor, and the marker that says every open record is indexed
	h.clock.Advance(5 * time.Minute)
	now := h.clock.Now().UTC()
	failed := h.fail("guid-claimed", http.StatusServiceUnavailable, 2*time.Hour)
	// The record as the older build's claim left it: everything it held before, no `pending`
	// field, and the claim it died under.
	claimed, err := json.Marshal(map[string]any{
		"attempts": 1, "refusals": 0, "last_attempt_at": now.Add(-2 * time.Hour),
		"next_attempt_at": now.Add(-time.Hour), "first_delivered_at": failed.DeliveredAt,
		"delivery": failed, "in_flight": true, "claimed_at": now,
	})
	if err != nil {
		t.Fatalf("encode the record the older build claimed: %v", err)
	}
	if _, err := h.state.Create("guid.guid-claimed", claimed); err != nil {
		t.Fatalf("write the record the older build claimed: %v", err)
	}
	entry := redeliver.PendingKey(now.Add(-3*time.Minute), "guid-claimed")
	if _, err := h.state.Put(entry, nil); err != nil {
		t.Fatalf("write the index entry that names it: %v", err)
	}

	report := h.sweep(redeliver.Options{})
	if report.Listed != 0 {
		t.Fatalf("the sweep listed %d failed attempts, so the index is not what found the delivery", report.Listed)
	}
	if got := outcome(report, "guid-claimed"); got != redeliver.ClaimedElsewhere {
		t.Fatalf("inside the claim: outcome %q, want %q", got, redeliver.ClaimedElsewhere)
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("a sweep asked GitHub for a delivery another sweeper holds: %v", got)
	}

	// Ten minutes on the claim is void, and the entry this sweep read is behind the window the
	// cursor leaves: only an entry written for the claim's end brings the delivery back.
	h.clock.Advance(10 * time.Minute)
	report = h.sweep(redeliver.Options{})
	if report.Listed != 0 {
		t.Fatalf("the sweep past the claim listed %d failed attempts, so the index is not what found the delivery", report.Listed)
	}
	if got := outcome(report, "guid-claimed"); got != redeliver.Redelivered {
		t.Fatalf("past the claim: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
}

// refusingPending is the sweep's state bucket whose index entry writes NATS will not take: every
// write of a `pending.` key fails with an error that is not a conflict, and every other write,
// the marker's included, is the bucket's own.
type refusingPending struct {
	natsgo.KeyValue
	refused error
}

func (r refusingPending) Put(key string, value []byte) (uint64, error) {
	if strings.HasPrefix(key, redeliver.PendingPrefix) {
		return 0, r.refused
	}
	return r.KeyValue.Put(key, value)
}

// The back-fill meets a live claim the way the sweep's index read does: it writes the index entry
// the claim's end is owed and no record at all. The claimant writes GitHub's answer over the
// revision it claimed at, so a record write here would move that revision out from under it, the
// answer would be refused, and the attempts, refusals and next request it earned would be lost --
// after which the delivery is asked for a second time once the claim ends.
//
// That entry is also the whole of what the back-fill does for such a claim, so a bucket that
// refuses it has carried the delivery nowhere: the first sweep below meets that refusal, and
// must leave the marker unwritten and report itself incomplete, as a refused record write does.
//
// Here the bucket is as an older build leaves it: a cursor without this build's mark, so the
// back-fill runs whatever the marker says, and a record that build created and then claimed, with
// no `pending` field. Its failed attempt is two hours old, so nothing but the back-fill's scan
// reads it, and its claimant is still waiting on GitHub while this sweep runs.
func TestABackfillLeavesALiveClaimToItsClaimant(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now().UTC()
	if _, err := h.state.Put("cursor", fmt.Appendf(nil, `{"at":%q}`, now.Format(time.RFC3339))); err != nil {
		t.Fatalf("write the cursor the older build left: %v", err)
	}
	failed := h.fail("guid-claimed", http.StatusServiceUnavailable, 2*time.Hour)
	claimed, err := json.Marshal(map[string]any{
		"attempts": 1, "refusals": 0, "last_attempt_at": now.Add(-2 * time.Hour),
		"next_attempt_at": now.Add(-time.Hour), "first_delivered_at": failed.DeliveredAt,
		"delivery": failed, "in_flight": true, "claimed_at": now,
	})
	if err != nil {
		t.Fatalf("encode the record the older build claimed: %v", err)
	}
	claimRevision, err := h.state.Create("guid.guid-claimed", claimed)
	if err != nil {
		t.Fatalf("write the record the older build claimed: %v", err)
	}

	refusing := h.sweeper()
	refusing.Open = func(context.Context) (bus.KeyValue, error) {
		refusing := refusingPending{KeyValue: h.state.Legacy(), refused: errors.New("nats: no responders available for request")}
		return bus.NewKeyValue(refusing, h.state.WatchHandle(), h.state.Streams()), nil
	}
	refused, err := refusing.Sweep(context.Background(), redeliver.Options{})
	if err != nil {
		t.Fatalf("the sweep whose entry for the live claim was refused: %v", err)
	}
	if _, err := h.state.Get("index"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("reading the index marker gave %v, want %v: a back-fill whose entry for a live claim was refused marked the bucket, and nothing reads that record again for about 68 minutes", err, natsgo.ErrKeyNotFound)
	}
	if refused.Complete {
		t.Fatalf("the sweep whose entry for the live claim was refused reported itself complete: %+v", refused)
	}

	report := h.sweep(redeliver.Options{})
	if report.Listed != 0 {
		t.Fatalf("the sweep listed %d failed attempts, so the back-fill is not what read the record", report.Listed)
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("the sweep asked GitHub for a delivery the older build's claim holds: %v", got)
	}
	entry, err := h.state.Get("guid.guid-claimed")
	if err != nil {
		t.Fatalf("read the claimed record after the back-fill: %v", err)
	}
	if entry.Revision() != claimRevision {
		t.Fatalf("the back-fill wrote the claimed record, moving it from revision %d to %d: the claimant's outcome write is refused over that", claimRevision, entry.Revision())
	}
	want := redeliver.PendingKey(now.Add(claimDeadline), "guid-claimed")
	if held := h.keys(); !slices.Contains(held, want) {
		t.Fatalf("the back-fill wrote no index entry at the claim's end (%s), so nothing brings the delivery back: %v", want, held)
	}

	// The claimant's own outcome write, over the revision it claimed at: GitHub refused its
	// request, so the record carries a refusal and its next request is four minutes out.
	answered, err := json.Marshal(map[string]any{
		"attempts": 1, "refusals": 1, "last_attempt_at": now,
		"next_attempt_at": now.Add(4 * time.Minute), "first_delivered_at": failed.DeliveredAt,
		"delivery": failed,
	})
	if err != nil {
		t.Fatalf("encode the claimant's outcome: %v", err)
	}
	if _, err := h.state.Update("guid.guid-claimed", answered, claimRevision); err != nil {
		t.Fatalf("the claimant's outcome write over the revision it claimed at: %v: GitHub's answer is lost and the delivery is asked for again", err)
	}

	// Once the claim is void the entry the back-fill wrote brings the delivery back, and the
	// record the claimant wrote says its next request is not due, so GitHub is asked nothing.
	h.clock.Advance(claimDeadline + time.Minute)
	report = h.sweep(redeliver.Options{})
	if got := outcome(report, "guid-claimed"); got != redeliver.Waiting {
		t.Fatalf("past the claim: outcome %q, want %q", got, redeliver.Waiting)
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("the delivery was asked for a second time after the claim ended: %v", got)
	}
}

// The cursor is written only by a sweep that ran whole, so an older build whose every sweep is
// cut short -- a SIGTERM in the pace wait, the cap of 300 requests, a rate limit -- writes no
// cursor at all, and this build's own cursor and its back-fill's marker both stand while that
// build creates records with no index entry. The marker holds the moment the back-fill that
// wrote it worked from, its own sweep's start, and a sweep back-fills again once that moment is
// further behind than Lookback, so such a record is found within the hour whatever any build
// wrote or failed to write.
//
// Here the bucket holds this build's cursor, a marker from a back-fill Lookback and four minutes
// ago, and a record an older build created at a claim whose request GitHub refused: no `pending`
// field, and a failed attempt four minutes older than Lookback, which no sweep lists any more.
func TestAMarkerOlderThanTheLookbackIsBackfilledAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := h.clock.Now().UTC()
	if _, err := h.state.Put("cursor", fmt.Appendf(nil, `{"at":%q,"indexed":true}`, now.Format(time.RFC3339))); err != nil {
		t.Fatalf("write this build's cursor: %v", err)
	}
	stale := now.Add(-redeliver.Lookback - 4*time.Minute)
	if _, err := h.state.Put("index", fmt.Appendf(nil, `{"at":%q}`, stale.Format(time.RFC3339))); err != nil {
		t.Fatalf("write the marker of the last back-fill: %v", err)
	}
	ago := redeliver.Lookback + 4*time.Minute
	failed := h.fail("guid-unlisted", http.StatusServiceUnavailable, ago)
	// The record as the older build's refused request left it: one refusal, no attempt GitHub
	// logged, the next request due two minutes after that one, and no `pending` field.
	refused, err := json.Marshal(map[string]any{
		"attempts": 0, "refusals": 1, "last_attempt_at": now.Add(-ago),
		"next_attempt_at": now.Add(-ago + 2*time.Minute), "first_delivered_at": failed.DeliveredAt,
		"delivery": failed,
	})
	if err != nil {
		t.Fatalf("encode the record the older build wrote: %v", err)
	}
	if _, err := h.state.Create("guid.guid-unlisted", refused); err != nil {
		t.Fatalf("write the record the older build wrote: %v", err)
	}

	counting := &countingBucket{KeyValue: h.state.WatchHandle()}
	sweeper := h.sweeper()
	sweeper.Open = func(context.Context) (bus.KeyValue, error) {
		return bus.NewKeyValue(h.state.Legacy(), counting, h.state.Streams()), nil
	}
	report, err := sweeper.Sweep(context.Background(), redeliver.Options{})
	if err != nil {
		t.Fatalf("the sweep past the stale marker: %v", err)
	}
	if report.Listed != 0 {
		t.Fatalf("the sweep listed %d failed attempts, so the back-fill is not what found the delivery", report.Listed)
	}
	if got := outcome(report, "guid-unlisted"); got != redeliver.Redelivered {
		t.Fatalf("guid-unlisted outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
	if entries := h.indexEntries("guid-unlisted"); entries != 1 {
		t.Fatalf("guid-unlisted has %d index entries after the back-fill, want one: %v", entries, h.keys())
	}
	// The marker this back-fill wrote holds the moment its own sweep started, not the moment the
	// marker it replaced held, so the next whole-bucket scan falls due a Lookback after this
	// sweep: one just inside that reads the index alone, and the one past it scans again.
	if scans, windows := counting.counts(); scans != 1 || windows != 1 {
		t.Fatalf("the back-fill's sweep made %d whole-bucket scans and %d index reads, want 1 and 1", scans, windows)
	}
	h.clock.Advance(redeliver.Lookback - time.Minute)
	if _, err := sweeper.Sweep(context.Background(), redeliver.Options{}); err != nil {
		t.Fatalf("the sweep just inside the new marker's Lookback: %v", err)
	}
	if scans, _ := counting.counts(); scans != 1 {
		t.Fatalf("the bucket was scanned whole %d times, want 1: a sweep inside the new marker's Lookback scanned it again", scans)
	}
	h.clock.Advance(2 * time.Minute)
	if _, err := sweeper.Sweep(context.Background(), redeliver.Options{}); err != nil {
		t.Fatalf("the sweep past the new marker's Lookback: %v", err)
	}
	if scans, _ := counting.counts(); scans != 2 {
		t.Fatalf("the bucket was scanned whole %d times, want 2: the sweep past the new marker's Lookback did not back-fill again", scans)
	}
}

// The running sweep's summary line counts every outcome, so each delivery it lists is under one of
// them. A failure GitHub has since recorded OK is counted closed for as long as the listing still
// returns its failed attempt, which reaches back 30 seconds below the newest attempt the sweep
// before judged: the failure here is 10 seconds older than its redelivery, the newest attempt the
// second sweep judged, so the third still lists it.
func TestTheSweepSummaryCountsEveryOutcome(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-settled", http.StatusServiceUnavailable, 10*time.Second)
	if got := outcome(h.sweep(redeliver.Options{}), "guid-settled"); got != redeliver.Redelivered {
		t.Fatalf("first sweep: outcome %q, want %q", got, redeliver.Redelivered)
	}
	h.clock.Advance(time.Minute)
	if got := outcome(h.sweep(redeliver.Options{}), "guid-settled"); got != redeliver.Delivered {
		t.Fatalf("second sweep: outcome %q, want %q", got, redeliver.Delivered)
	}
	h.clock.Advance(time.Minute)

	// One sweep of the running loop, under a lease of the test's own (runningSweep), so no
	// statement of a real lease, each bounded by duty's five-second leaseCallTimeout, can skip the
	// one sweep this test reads; that the running sweep takes the real lease is
	// sweep_lease_test.go's.
	runningSweep(h.sweeper())

	want := []string{
		" failed_attempts=1", " deliveries=1",
		" redelivered=0", " would_redeliver=0", " request_refused=0", " rate_limited=0",
		" waiting=0", " delivered=0", " expired=0",
		" closed=1", " claimed_elsewhere=0", " complete=true",
	}
	if h.logs.count("webhook redelivery sweep", want...) != 1 {
		t.Fatalf("summary line does not carry %v:\n%s", want, h.logs)
	}
}

// listingGitHub lists the same failed attempts, one page, on every call and counts the
// redelivery requests made.
type listingGitHub struct {
	listed   []githubapp.Delivery
	requests atomic.Int64
}

func (g *listingGitHub) DeliveryPage(context.Context, string) (githubapp.DeliveryPage, error) {
	return githubapp.DeliveryPage{Attempts: g.listed}, nil
}

func (g *listingGitHub) Redeliver(context.Context, int64) error {
	g.requests.Add(1)
	return nil
}

// BenchmarkSweepWithLongPendingRecords is one running sweep over n open deliveries, none of them
// due: each has a record whose next request is an hour away and the index entry the sweep itself
// would have written for it. GitHub lists nothing and is asked for nothing, so what is measured
// is the sweep's read of its bucket and nothing else. The two sub-benchmarks are the two reads
// there are: index is the running sweep, which reads the window its cursor leaves and so should
// cost the same whatever n is, and fullScan is the sweep an operator's --since still gets, which
// reads every record the bucket holds and so should cost ten times as much at ten times the
// records. The full scan beside the index read is what shows the benchmark can detect growth at
// all: it is the live path of `envoy-dispatch redeliver-webhooks`, and its cost rises with n where
// the index read's does not.
func BenchmarkSweepWithLongPendingRecords(b *testing.B) {
	for _, n := range []int{1_000, 10_000} {
		b.Run(fmt.Sprintf("records=%d", n), func(b *testing.B) {
			state := openState(b)
			now := time.Now().UTC().Truncate(time.Second)
			github := &listingGitHub{listed: nil}
			next := now.Add(time.Hour)
			for i := range n {
				delivery := githubapp.Delivery{
					ID: int64(i + 1), GUID: fmt.Sprintf("guid-%05d", i), DeliveredAt: now.Add(-time.Hour),
					Status: "Invalid HTTP Response: 503", StatusCode: http.StatusServiceUnavailable,
					Event: "pull_request", Action: "opened", RepositoryID: 7,
				}
				entry := redeliver.PendingKey(next, delivery.GUID)
				data, err := json.Marshal(map[string]any{
					"attempts": 1, "refusals": 1, "last_attempt_at": now.Add(-time.Minute),
					"next_attempt_at": next, "first_delivered_at": delivery.DeliveredAt,
					"delivery": delivery, "pending": entry,
				})
				if err != nil {
					b.Fatalf("encode record: %v", err)
				}
				if _, err := state.Create("guid."+delivery.GUID, data); err != nil {
					b.Fatalf("write record %d: %v", i, err)
				}
				if _, err := state.Put(entry, nil); err != nil {
					b.Fatalf("write index entry %d: %v", i, err)
				}
			}
			sweeper := &redeliver.Sweeper{GitHub: github, Open: func(context.Context) (bus.KeyValue, error) { return state, nil }, Logger: slog.New(slog.DiscardHandler), Clock: clocktest.New(now)}
			// The warm-up leaves the cursor every later index sweep reads its window from, and
			// the marker that says the records are indexed, so no sweep under the clock below
			// pays for the back-fill.
			if _, err := sweeper.Sweep(context.Background(), redeliver.Options{}); err != nil {
				b.Fatalf("the warm-up sweep: %v", err)
			}
			for _, tc := range []struct {
				name string
				opts redeliver.Options
				want int
			}{
				{"index", redeliver.Options{}, 0},
				{"fullScan", redeliver.Options{Since: now.Add(-72 * time.Hour)}, n},
			} {
				b.Run(tc.name, func(b *testing.B) {
					for b.Loop() {
						report, err := sweeper.Sweep(context.Background(), tc.opts)
						if err != nil {
							b.Fatalf("sweep: %v", err)
						}
						if got := report.Count(redeliver.Waiting); got != tc.want {
							b.Fatalf("%d of %d deliveries waiting, want %d", got, n, tc.want)
						}
						// Every entry is an hour ahead of the sweep, so the index read is a
						// window with nothing in it however many records the bucket holds.
						if report.IndexEntries != 0 {
							b.Fatalf("the index watch delivered %d entries, want none due", report.IndexEntries)
						}
					}
				})
			}
			if got := github.requests.Load(); got != 0 {
				b.Fatalf("the sweeps made %d redelivery requests, want none", got)
			}
		})
	}
}

// A sweeper opens its state when it sweeps, as envoy-dispatch builds it for both the running loop
// and the redeliver-webhooks command, and only once: the command calls Sweep directly, with no
// loop ahead of it to open the bucket.
func TestASweepOpensTheStateItWasBuiltWithout(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-a", http.StatusServiceUnavailable, time.Minute)
	sweeper := h.sweeper()
	opens := 0
	sweeper.Open = func(context.Context) (bus.KeyValue, error) {
		opens++
		return h.state, nil
	}

	report, err := sweeper.Sweep(context.Background(), redeliver.Options{Since: h.clock.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if got := outcome(report, "guid-a"); got != redeliver.Redelivered {
		t.Fatalf("outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
	if _, err := sweeper.Sweep(context.Background(), redeliver.Options{Since: h.clock.Now().Add(-time.Hour)}); err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if opens != 1 {
		t.Fatalf("the state was opened %d times over two sweeps, want once", opens)
	}
}

// A sweep whose state cannot be opened returns the error and asks GitHub nothing.
func TestASweepWhoseStateWillNotOpenFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-a", http.StatusServiceUnavailable, time.Minute)
	sweeper := h.sweeper()
	refused := errors.New("NATS is not connected")
	sweeper.Open = func(context.Context) (bus.KeyValue, error) { return bus.KeyValue{}, refused }

	if _, err := sweeper.Sweep(context.Background(), redeliver.Options{}); !errors.Is(err, refused) {
		t.Fatalf("sweep error %v, want %v", err, refused)
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("a sweep without its state requested %v", got)
	}
}

// A delivery's next request is due a backoff after its own request, not after the sweep began: a
// sweep paces its requests a second apart, up to five minutes for its 300, and a due time taken
// from its start would already be past for its last requests, which a sweep overlapping it would
// ask for again at once. Here GitHub takes a minute over each request.
func TestANextRequestIsDueABackoffAfterItsOwnRequest(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-second", http.StatusServiceUnavailable, 2*time.Minute)
	h.fail("guid-first", http.StatusServiceUnavailable, time.Minute)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int {
		h.clock.Advance(time.Minute)
		return http.StatusOK
	})
	start := h.clock.Now()
	h.sweep(redeliver.Options{})
	for i, guid := range []string{"guid-first", "guid-second"} {
		raw, _ := h.record("", guid)["next_attempt_at"].(string)
		due, err := time.Parse(time.RFC3339Nano, raw)
		if want := start.Add(time.Duration(i)*time.Minute + duty.LeasePeriod(redeliver.Backoff(1))); err != nil || !due.Equal(want) {
			t.Fatalf("%s's next request is due at %q (%v), want %s, a backoff after its own request", guid, raw, err, want.Format(time.RFC3339))
		}
	}
}
