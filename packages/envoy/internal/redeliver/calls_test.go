package redeliver_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
)

// callLog records the time of each request a sweep sends GitHub through it, by the harness's
// clock, and the time and cursor of each page of OK attempts it asks for, empty for the newest page.
type callLog struct {
	redeliver.GitHub
	now       func() time.Time
	mu        sync.Mutex
	at        []time.Time
	okAt      []time.Time
	okCursors []string
}

func (c *callLog) DeliveryPage(ctx context.Context, status githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error) {
	c.mu.Lock()
	c.at = append(c.at, c.now())
	if status == githubapp.Successes {
		cursor := ""
		if parsed, err := url.Parse(link); err == nil {
			cursor = parsed.Query().Get("cursor")
		}
		c.okAt = append(c.okAt, c.now())
		c.okCursors = append(c.okCursors, cursor)
	}
	c.mu.Unlock()
	return c.GitHub.DeliveryPage(ctx, status, link)
}

func (c *callLog) Redeliver(ctx context.Context, deliveryID int64) error {
	c.mu.Lock()
	c.at = append(c.at, c.now())
	c.mu.Unlock()
	return c.GitHub.Redeliver(ctx, deliveryID)
}

func (c *callLog) times() []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.at)
}

func (c *callLog) okTimes() []time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.okAt)
}

func (c *callLog) okPages() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.okCursors)
}

// mostInAnHour is the most of at, times in order, that lie within any 60 minutes.
func mostInAnHour(at []time.Time) int {
	most, first := 0, 0
	for last := range at {
		for !at[last].Before(at[first].Add(time.Hour)) {
			first++
		}
		most = max(most, last-first+1)
	}
	return most
}

// perMinute counts at by the minute each time falls in.
func perMinute(at []time.Time) map[string]int {
	counts := map[string]int{}
	for _, t := range at {
		counts[t.UTC().Truncate(time.Minute).Format(time.RFC3339)]++
	}
	return counts
}

// chargedMinutes is the hook's hourly call allowance as the bucket holds it: the calls charged to
// each minute whose calls still count.
func (h *harness) chargedMinutes() map[string]int {
	h.t.Helper()
	entry, err := h.state.Get("calls")
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return map[string]int{}
	}
	if err != nil {
		h.t.Fatalf("read the hook's hourly call allowance: %v", err)
	}
	var window struct {
		Minutes []struct {
			At    time.Time `json:"at"`
			Calls int       `json:"calls"`
		} `json:"minutes"`
	}
	if err := json.Unmarshal(entry.Value(), &window); err != nil {
		h.t.Fatalf("decode the hook's hourly call allowance %q: %v", entry.Value(), err)
	}
	charged := map[string]int{}
	for _, minute := range window.Minutes {
		charged[minute.At.UTC().Format(time.RFC3339)] += minute.Calls
	}
	return charged
}

const readBackStopped = "webhook redelivery read-back of OK attempts stopped at its share of the hook's hourly call allowance; the sweep goes on asking for redeliveries, and a later sweep reads on once calls free"

const listingStopped = "webhook redelivery listing of failed attempts stopped at its share of the hook's hourly call allowance; the sweep goes on asking for redeliveries, and a later sweep lists on once calls free"

const requestsStopped = "webhook redelivery requests stopped at their share of the hook's hourly call allowance; the sweep goes on asking for the deliveries near their expiry, and a later sweep asks for the others once calls free"

// nearExpiry is how long before now a delivery failed that GitHub keeps ten seconds less than
// redeliver.LastCallsWithin more: its redelivery requests are last calls, which may take any call
// the hook's hourly allowance has room for, the floors of the other calls and the reserve with the
// rest.
const nearExpiry = 72*time.Hour - (redeliver.LastCallsWithin - 10*time.Second)

const allowanceSpent = "webhook redelivery sweep stopped at the hook's hourly call allowance; a later sweep takes up where it stopped once calls free"

const allowanceUnread = "webhook redelivery hourly call allowance not read or written; the sweep sends GitHub nothing more and the next sweep takes up where it stopped"

// The sweeps of one hook send GitHub at most 450 requests in any 60 minutes, listing pages and
// redelivery requests together, whichever sweeper sends them: the allowance is kept in the bucket
// (calls), and each sweep here is a new Sweeper, as the next holder of the hook's lease is. The
// listing of failed attempts, the read-back of OK attempts and the redelivery requests each keep a
// floor of 45 calls of every hour, and none of them takes the reserve, 90 calls more, so the
// read-back takes at most 270 calls in an hour the others send nothing. Here a delivery's OK answer lies under 200,000
// OK attempts GitHub logged over two hours at about 28 a second, 2,001 pages: the sweep after the
// request stops reading at the read-back's share, logs the stop, keeps the listing of OK attempts it
// did not finish and leaves the cursor as it was; later sweeps read on from the page the stopped one
// kept as calls free, close the record on the answer, and never ask GitHub for the delivery again.
// Without the allowance the sweep after the request would read 600 pages, and the sweeps of one
// listener about 9,000 an hour.
func TestAReadBackPastItsShareOfTheHourlyCallAllowanceStopsAndResumesAsCallsFree(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed, requested := h.requestAnsweredOK("guid-under-the-allowance")
	early := h.webhook.Listings() + len(h.requests())
	calls := &callLog{GitHub: h.client, now: h.clock.Now}
	sweep := func() redeliver.Report {
		t.Helper()
		sweeper := h.sweeper()
		sweeper.GitHub, sweeper.HourlyCalls = calls, 0
		return sweepOnce(t, "a sweep under the hook's hourly allowance", sweeper)
	}
	sent := func() int { return h.webhook.Listings() + len(h.requests()) - early }

	h.clock.Advance(2 * time.Hour)
	h.deliverEvenly(200_000, "workflow_job", requested, h.clock.Now())
	cursor := h.readCursor()
	report := sweep()
	if report.AllowanceStop != redeliver.AllowanceReadBack || report.Complete {
		t.Fatalf("the sweep after the request: allowance_stop=%q complete=%t, want %q and false", report.AllowanceStop, report.Complete, redeliver.AllowanceReadBack)
	}
	if got := report.AnswerRequests; got == 0 || got > 270 {
		t.Fatalf("the sweep after the request read %d pages of OK attempts, want some and at most 270, the read-back's share of the hook's hourly allowance", got)
	}
	if got := sent(); got > 360 {
		t.Fatalf("the sweep after the request sent GitHub %d requests, want at most 360, the pages' share of the hook's hourly allowance", got)
	}
	stopped := []string{"level=INFO", " floor=45 ", " reserve=90 ", " allowance=450 "}
	if got := h.logs.count(readBackStopped, stopped...); got != 1 {
		t.Fatalf("the read-back's stop was logged %d times with %v, want once:\n%s", got, stopped, h.logs)
	}
	owed := h.answersOwed()
	if len(owed) != 1 || owed[0] == "" {
		t.Fatalf("the stopped sweep left %q of the listing of OK attempts owed, want one stretch with the page it did not read", owed)
	}
	kept := cursorOf(t, owed[0])
	if got := h.readCursor(); !reflect.DeepEqual(got, cursor) {
		t.Fatalf("the stopped sweep moved the cursor from %+v to %+v, want it left where it was", cursor, got)
	}
	if got := h.record("", failed.GUID)["delivered"]; got == true {
		t.Fatal("the stopped sweep closed the record before it read the answer")
	}

	read := len(calls.okPages())
	for range 300 {
		if h.record("", failed.GUID)["delivered"] == true {
			break
		}
		h.clock.Advance(redeliver.Interval)
		sweep()
	}
	h.requireDelivered("ten hours of sweeps after the stop", failed.GUID)
	h.requireAskedFor("every sweep", failed)

	pages := calls.okPages()
	resumed := slices.IndexFunc(pages[read:], func(cursor string) bool { return cursor != "" })
	if resumed < 0 || pages[read+resumed] != kept {
		t.Fatalf("the first page of OK attempts read after the stop is at %q, want %q, the page the stopped sweep kept", pages[read:read+max(resumed+1, 0)], kept)
	}
	if got := len(pages); got < 2001 || got > 2001+20 {
		t.Fatalf("the sweeps read %d pages of OK attempts, want the 2,001 over the answer and the few of the look-back: a sweep that read back from the newest would read hundreds more", got)
	}
	at := calls.times()
	if len(at) != sent() {
		t.Fatalf("the call log holds %d requests and GitHub got %d: the log misses some", len(at), sent())
	}
	if got := mostInAnHour(at); got > 450 {
		t.Fatalf("the sweeps sent GitHub %d requests within 60 minutes at the most, want at most 450, the hook's hourly allowance", got)
	}
	if got := mostInAnHour(calls.okTimes()); got > 270 {
		t.Fatalf("the sweeps read %d pages of OK attempts within 60 minutes at the most, want at most 270, the read-back's share", got)
	}
}

// pacedGitHub moves the harness's clock a second on before each request it passes to GitHub, as
// the time a request takes to go out does: the request goes out after the sweep decided to send it.
type pacedGitHub struct {
	redeliver.GitHub
	clock *clocktest.Fake
}

func (p pacedGitHub) DeliveryPage(ctx context.Context, status githubapp.DeliveryStatus, link string) (githubapp.DeliveryPage, error) {
	p.clock.Advance(time.Second)
	return p.GitHub.DeliveryPage(ctx, status, link)
}

func (p pacedGitHub) Redeliver(ctx context.Context, deliveryID int64) error {
	p.clock.Advance(time.Second)
	return p.GitHub.Redeliver(ctx, deliveryID)
}

// A call counts against the hook's hourly allowance in the minute it goes out in, by the bucket's
// clock, not the minute the sweep took it from the allowance: a call charged to a minute it was not
// sent in frees a minute early, and lets 60 minutes hold more calls than the allowance. Here the
// sweep starts half a second before a minute ends, and each request goes out a second after the
// sweep decides to send it: every request goes out in the next minute, and the allowance holds
// exactly the calls GitHub received in each minute, none in the minute the sweep started in.
func TestTheAllowanceChargesEachRequestToTheMinuteItGoesOutIn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for i := range 30 {
		h.fail(fmt.Sprintf("guid-paced-%d", i), http.StatusServiceUnavailable, time.Minute)
	}
	startedIn := h.clock.Now().Truncate(time.Minute).Add(time.Minute)
	h.clock.Set(startedIn.Add(time.Minute - 500*time.Millisecond))
	before := len(h.webhook.Served())
	sweeper := h.sweeper()
	sweeper.GitHub, sweeper.HourlyCalls = pacedGitHub{GitHub: h.client, clock: h.clock}, 0
	report := sweepOnce(t, "a sweep half a second before a minute ends", sweeper)
	if got := report.Count(redeliver.Redelivered); got != 30 {
		t.Fatalf("the sweep asked for %d deliveries, want all 30", got)
	}
	served := h.webhook.Served()[before:]
	byMinute := perMinute(served)
	if got := byMinute[startedIn.Format(time.RFC3339)]; got != 0 || len(served) == 0 {
		t.Fatalf("GitHub received %d of %d requests in the minute the sweep started in, want none of some: the test no longer sends them across the minute's end", got, len(served))
	}
	charged := h.chargedMinutes()
	if !maps.Equal(charged, byMinute) {
		t.Fatalf("the allowance charged %v to each minute, want %v, the requests GitHub received in it", charged, byMinute)
	}
}

// A sweeper whose clock runs ahead of the bucket's frees the calls of a minute by the bucket's
// clock, which it reads from the stamp the bucket put on its own write of the allowance: by its own
// clock it would free them early and send more than the allowance in 60 minutes. Here one sweeper
// spends an allowance of 50; the next holder's clock runs two minutes ahead; half a minute before
// the hour is up it sends nothing, and once the spent minute's calls free by the bucket's clock it
// sends again. The first sweep counts allowance_spent on the sweeps counter. The deliveries are near
// their expiry (nearExpiry), so their requests may take the whole allowance, the floors of the
// listing and of the read-back and the reserve with the rest.
func TestASweeperWhoseClockRunsAheadFreesCallsByTheBucketsClock(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusServiceUnavailable })
	for i := range 80 {
		h.fail(fmt.Sprintf("guid-ahead-%d", i), http.StatusServiceUnavailable, nearExpiry)
	}
	start := h.clock.Now().Truncate(time.Minute).Add(time.Minute)
	h.clock.Set(start.Add(10 * time.Second))
	spender := h.sweeper()
	spender.HourlyCalls = 50
	runningSweep(spender)
	if got := len(h.webhook.Served()); got != 50 {
		t.Fatalf("the first sweeper sent GitHub %d requests, want 50, its allowance", got)
	}
	if got := h.sweepCount("allowance_spent"); got != 1 {
		t.Fatalf("the sweep that spent the allowance counted allowance_spent=%d, want 1", got)
	}
	spent := []string{"level=WARN", " allowance=50 ", " spent=50 "}
	if got := h.logs.count(allowanceSpent, spent...); got != 1 {
		t.Fatalf("the spent allowance was logged %d times with %v, want once:\n%s", got, spent, h.logs)
	}

	ahead := h.sweeper()
	ahead.HourlyCalls = 50
	ahead.Clock = clocktest.WithNow(h.clock, func() time.Time { return h.clock.Now().Add(2 * time.Minute) })
	h.clock.Set(start.Add(59*time.Minute + 30*time.Second))
	report := sweepOnce(t, "the sweeper ahead, half a minute before the hour is up", ahead)
	if got := len(h.webhook.Served()); got != 50 || report.AllowanceStop != redeliver.AllowanceSpent {
		t.Fatalf("half a minute before the hour is up by the bucket's clock, GitHub got %d requests and the sweep stopped with %q, want 50 and %q",
			got, report.AllowanceStop, redeliver.AllowanceSpent)
	}
	h.clock.Set(start.Add(redeliver.CallsFreeAfter + time.Second))
	sweepOnce(t, "the sweeper ahead, once the spent minute's calls free", ahead)
	served := h.webhook.Served()
	if len(served) == 50 {
		t.Fatal("once the spent minute's calls free by the bucket's clock, the sweeper ahead sent GitHub nothing")
	}
	if got := mostInAnHour(served); got > 50 {
		t.Fatalf("GitHub received %d requests within 60 minutes at the most, want at most 50, the allowance", got)
	}
}

// A redirect is a second request on the wire: the client asks the sweep's permit before each one,
// so a redirect at the last call of the allowance is not followed. Here the allowance is one call
// and GitHub redirects the first request to itself.
func TestARedirectAtTheLastCallOfTheAllowanceIsNotFollowed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-redirected", http.StatusServiceUnavailable, time.Minute)
	h.webhook.RedirectNext(1)
	sweeper := h.sweeper()
	sweeper.HourlyCalls = 1
	report := sweepOnce(t, "a sweep with an allowance of one call", sweeper)
	if got := len(h.webhook.Served()); got != 1 {
		t.Fatalf("GitHub received %d requests, want 1: the redirect was followed past the allowance", got)
	}
	if report.AllowanceStop != redeliver.AllowanceSpent || report.Complete {
		t.Fatalf("the sweep stopped with allowance_stop=%q complete=%t, want %q and false", report.AllowanceStop, report.Complete, redeliver.AllowanceSpent)
	}
	if got := h.requests(); len(got) != 0 {
		t.Fatalf("redelivery requests %v, want none", got)
	}
}

// The read-back of OK attempts leaves the redelivery requests their floor of every hour, a tenth of
// the allowance, so a delivery due for a redelivery request is asked for in the same sweep as a long
// read-back. Here a delivery the
// listener refused 422 comes due from the index while 2,001 pages of OK attempts lie over another
// delivery's answer.
func TestADueRedeliveryIsAskedForWhileTheReadBackTakesItsShare(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	due := h.fail("guid-due-from-index", http.StatusUnprocessableEntity, 10*time.Minute)
	_, requested := h.requestAnsweredOK("guid-under-the-share")
	h.clock.Advance(time.Hour)
	h.deliverEvenly(200_000, "workflow_job", requested, h.clock.Now())
	sweeper := h.sweeper()
	sweeper.HourlyCalls = 0
	report := sweepOnce(t, "a sweep with a long read-back", sweeper)
	if got := outcome(report, "guid-due-from-index"); got != redeliver.Redelivered {
		t.Fatalf("the delivery due from the index: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if !slices.Contains(h.requests(), due.ID) {
		t.Fatalf("redelivery requests %v, want one for the 422's attempt %d", h.requests(), due.ID)
	}
	if report.AllowanceStop != redeliver.AllowanceReadBack || report.AnswerRequests > 270 {
		t.Fatalf("the sweep stopped with allowance_stop=%q after %d pages of OK attempts, want %q and at most 270",
			report.AllowanceStop, report.AnswerRequests, redeliver.AllowanceReadBack)
	}
}

// A sweep that cannot write the hook's hourly allowance, as while NATS reconnects, sends GitHub
// nothing: it cannot know how many calls the allowance holds. It says so in a WARN line and counts
// allowance_unread on the sweeps counter, which tells it from a spent allowance; the next sweep
// once the bucket takes the write sends again.
func TestAnAllowanceTheBucketCannotWriteStopsTheSweepAndSaysSo(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-unread", http.StatusServiceUnavailable, time.Minute)
	var refusing atomic.Bool
	refusing.Store(true)
	sweeper, _ := h.keptSweeper(&refusing, "calls")
	runningSweep(sweeper)
	if got := h.sweepCount("allowance_unread"); got != 1 {
		t.Fatalf("the sweep that could not write the allowance counted allowance_unread=%d, want 1", got)
	}
	if got := h.logs.count(allowanceUnread, "level=WARN"); got != 1 {
		t.Fatalf("the unread allowance was logged %d times, want once:\n%s", got, h.logs)
	}
	if got := len(h.webhook.Served()); got != 0 {
		t.Fatalf("GitHub received %d requests, want none", got)
	}

	refusing.Store(false)
	h.clock.Advance(redeliver.Interval)
	runningSweep(sweeper)
	if got := h.requests(); !slices.Contains(got, failed.ID) {
		t.Fatalf("redelivery requests %v once the bucket takes the write, want one for %d", got, failed.ID)
	}
}

// net/http sends a request again on a new connection where a kept-alive one closed after the
// request went out and before an answer came, and GitHub may have read each send. The client asks
// the sweep's permit before each such send too, so a send again at the last call of the allowance
// is not sent. Here the allowance is two calls, 150 failed attempts lie in two pages, and GitHub
// closes the kept-alive connection the second page goes out on, without an answer.
func TestASendAgainAtTheLastCallOfTheAllowanceIsNotSent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for i := range 150 {
		h.fail(fmt.Sprintf("guid-sent-again-%03d", i), http.StatusServiceUnavailable, time.Minute+time.Duration(i)*time.Second)
	}
	h.webhook.DropNth(2)
	sweeper := h.sweeper()
	sweeper.HourlyCalls = 2
	report := sweepOnce(t, "a sweep with an allowance of two calls", sweeper)
	if got := len(h.webhook.Served()); got != 2 {
		t.Fatalf("GitHub received %d requests, want 2: the transport sent the dropped page again past the allowance", got)
	}
	if report.AllowanceStop != redeliver.AllowanceSpent || report.Complete {
		t.Fatalf("the sweep stopped with allowance_stop=%q complete=%t, want %q and false", report.AllowanceStop, report.Complete, redeliver.AllowanceSpent)
	}
}

// A call goes out up to callSend, 30 seconds, after the reading of the bucket's clock that charged
// it to its minute, so each minute's calls count until the minute after it ends and an hour and ten
// seconds more: each call counts for an hour after it reached GitHub. Here the allowance is one
// call; the sweep charges its first page half a second before a minute ends, and the page reaches
// GitHub 25 seconds later, in the next minute. A minute before its minute's calls free, the next
// sweep sends nothing; once they free, the next sweep sends, and no 60 minutes hold more than one
// call.
func TestACallThatReachesGitHubInTheNextMinuteCountsAnHourAfterItArrived(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-arrives-late", http.StatusServiceUnavailable, time.Minute)
	charged := h.clock.Now().Truncate(time.Minute).Add(time.Minute)
	h.clock.Set(charged.Add(time.Minute - 500*time.Millisecond))
	var late atomic.Bool
	late.Store(true)
	h.webhook.OnArrival(func() {
		if late.CompareAndSwap(true, false) {
			h.clock.Advance(25 * time.Second)
		}
	})
	sweep := func(what string) {
		t.Helper()
		sweeper := h.sweeper()
		sweeper.HourlyCalls = 1
		sweepOnce(t, what, sweeper)
	}
	sweep("the sweep whose page reaches GitHub late")
	served := h.webhook.Served()
	if len(served) != 1 || served[0].Sub(charged) <= time.Minute+10*time.Second {
		t.Fatalf("GitHub received requests at %v, want one more than 70 seconds into the minute charged, %s: the test no longer sends it late", served, charged)
	}
	h.clock.Set(charged.Add(redeliver.CallsFreeAfter - time.Minute + time.Second))
	sweep("a sweep a minute before the charged minute's calls free")
	if got := len(h.webhook.Served()); got != 1 {
		t.Fatalf("a minute before the charged minute's calls free, GitHub had %d requests, want 1: the late page freed early", got)
	}
	h.clock.Set(charged.Add(redeliver.CallsFreeAfter + time.Second))
	sweep("a sweep once the charged minute's calls free")
	served = h.webhook.Served()
	if len(served) != 2 {
		t.Fatalf("once the charged minute's calls free, GitHub had %d requests, want 2", len(served))
	}
	if got := mostInAnHour(served); got > 1 {
		t.Fatalf("GitHub received %d requests within 60 minutes at the most, want at most 1, the allowance", got)
	}
}

// slowWrite moves the harness's clock on by delay as the bucket takes the n-th write of key, as a
// bucket slow to answer does.
type slowWrite struct {
	natsgo.KeyValue
	key    string
	n      int32
	delay  time.Duration
	clock  *clocktest.Fake
	writes *atomic.Int32
}

func (w slowWrite) slow(key string) {
	if key == w.key && w.writes.Add(1) == w.n {
		w.clock.Advance(w.delay)
	}
}

func (w slowWrite) Put(key string, value []byte) (uint64, error) {
	w.slow(key)
	return w.KeyValue.Put(key, value)
}

func (w slowWrite) Create(key string, value []byte) (uint64, error) {
	w.slow(key)
	return w.KeyValue.Create(key, value)
}

func (w slowWrite) Update(key string, value []byte, last uint64) (uint64, error) {
	w.slow(key)
	return w.KeyValue.Update(key, value, last)
}

// A sweep sets each GitHub call's deadline before the call asks for its permit, so no send of the
// call goes out later than callSend, 30 seconds, after the reading of the bucket's clock that
// charged it. A permit the allowance grants later than that, as when the bucket is slow to take
// the calls, sends nothing: the sweep says so, sends nothing more, and hands back the calls it
// holds. Here each request goes out a second after the sweep decides to send it, the first page is
// decided half a second before a minute ends, so its permit moves the call the sweep holds to the
// next minute, and the bucket takes that move, its fourth write of the allowance, two minutes and
// fifteen seconds. The next sweep sends.
func TestACallWhosePermitComesAfterItsDeadlineIsNotSent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("guid-slow-grant", http.StatusServiceUnavailable, time.Minute)
	charged := h.clock.Now().Truncate(time.Minute).Add(time.Minute)
	h.clock.Set(charged.Add(time.Minute - 500*time.Millisecond))
	var writes atomic.Int32
	slowed := slowWrite{KeyValue: h.state.Legacy(), key: "calls", n: 4, delay: 2*time.Minute + 15*time.Second, clock: h.clock, writes: &writes}
	sweeper, _ := h.sweeperOver(slowed)
	sweeper.GitHub, sweeper.HourlyCalls = pacedGitHub{GitHub: h.client, clock: h.clock}, 1
	report := sweepOnce(t, "the sweep whose permit the bucket grants late", sweeper)
	if got := writes.Load(); got < 4 {
		t.Fatalf("the bucket took %d writes of the allowance, want at least 4: the test no longer slows the move of the call", got)
	}
	if got := len(h.webhook.Served()); got != 0 {
		t.Fatalf("GitHub received %d requests, want none: a call went out later than its deadline", got)
	}
	if report.AllowanceStop != redeliver.AllowanceUnread || report.Complete {
		t.Fatalf("the sweep stopped with allowance_stop=%q complete=%t, want %q and false", report.AllowanceStop, report.Complete, redeliver.AllowanceUnread)
	}
	if got := h.logs.count(allowanceUnread, "level=WARN", "not within 30s"); got != 1 {
		t.Fatalf("the late permit was logged %d times, want once:\n%s", got, h.logs)
	}
	h.clock.Advance(redeliver.Interval)
	next := h.sweeper()
	next.HourlyCalls = 1
	sweepOnce(t, "the next sweep", next)
	if got := len(h.webhook.Served()); got != 1 {
		t.Fatalf("the next sweep sent GitHub %d requests, want 1: the late sweep did not hand back the call it held", got)
	}
}

// A sweeper reads the bucket's clock again before each take of calls from the allowance, so a
// step of its own clock after it first read the bucket's frees no call early. Here one sweeper
// spends 49 calls of an allowance of 50; 59 minutes later the next holder, whose clock agrees with
// the bucket's as it starts, sends its one call, and its clock then steps five minutes ahead. By
// the stepped clock the spent minute's calls would be free; by the bucket's they are not, and the
// holder sends nothing more. The deliveries are near their expiry from the first sweep, so their
// requests may take the whole allowance, the floors of the listing and of the read-back and the
// reserve with the rest, and GitHub still keeps them ten seconds when the holder's clock has stepped:
// by that clock a delivery that expired would be decided with no call, and the holder would not ask
// the allowance for one.
func TestASweeperWhoseClockStepsAheadFreesNoCallEarly(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusServiceUnavailable })
	start := h.clock.Now().Truncate(time.Minute).Add(time.Minute)
	expires := start.Add(59*time.Minute + 5*time.Minute + 10*time.Second)
	for i := range 80 {
		h.fail(fmt.Sprintf("guid-stepped-%d", i), http.StatusServiceUnavailable, 72*time.Hour-expires.Sub(h.clock.Now()))
	}
	h.clock.Set(start.Add(10 * time.Second))
	spender := h.sweeper()
	spender.HourlyCalls = 49
	sweepOnce(t, "the first sweeper", spender)
	if got := len(h.webhook.Served()); got != 49 {
		t.Fatalf("the first sweeper sent GitHub %d requests, want 49, its allowance", got)
	}

	var step atomic.Int64
	stepping := h.sweeper()
	stepping.HourlyCalls = 50
	stepping.Clock = clocktest.WithNow(h.clock, func() time.Time { return h.clock.Now().Add(time.Duration(step.Load())) })
	h.webhook.OnArrival(func() { step.Store(int64(5 * time.Minute)) })
	h.clock.Set(start.Add(59 * time.Minute))
	report := sweepOnce(t, "the next holder, whose clock steps ahead after its first call", stepping)
	served := h.webhook.Served()
	if len(served) != 50 || report.AllowanceStop != redeliver.AllowanceSpent {
		t.Fatalf("the next holder brought GitHub's requests to %d and stopped with %q, want 50 and %q: its stepped clock freed calls early",
			len(served), report.AllowanceStop, redeliver.AllowanceSpent)
	}
	if got := mostInAnHour(served); got > 50 {
		t.Fatalf("GitHub received %d requests within 60 minutes at the most, want at most 50, the allowance", got)
	}
}

// A due delivery near its expiry is asked for before the others, and its request may take any call
// the hook's hourly allowance has room for, so it is asked for in the same sweep as a listing that
// would take the whole allowance. Here 101 deliveries failed 503 and GitHub refused the first request
// for each; GitHub keeps one of them ten more minutes. Before the next sweep, 45,000 failed attempts
// of a closed delivery land newer than the cursor, 450 pages. The next sweep lists until the listing
// reaches its share, which leaves the reserve and the read-back's floor, says it stopped the
// listing, asks for the delivery near its expiry, and stops the requests for the 100 fresher ones at
// their share, which the first sweep's 101 requests spent.
func TestADeliveryNearItsExpiryIsAskedForWhileTheListingTakesItsShare(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	near := h.fail("guid-near-its-expiry", http.StatusServiceUnavailable, 72*time.Hour-10*time.Minute)
	h.webhook.Refuse(near.ID, http.StatusUnprocessableEntity)
	refused := []int64{near.ID}
	for i := range 100 {
		fresh := h.fail(fmt.Sprintf("guid-fresh-%03d", i), http.StatusServiceUnavailable, time.Hour-time.Duration(i)*time.Second)
		h.webhook.Refuse(fresh.ID, http.StatusUnprocessableEntity)
		refused = append(refused, fresh.ID)
	}
	sweeper := h.sweeper()
	sweeper.HourlyCalls = 0
	if got := sweepOnce(t, "the sweep whose requests GitHub refused", sweeper).Count(redeliver.RequestRefused); got != 101 {
		t.Fatalf("GitHub refused %d requests, want 101", got)
	}
	for _, id := range refused {
		h.webhook.Refuse(id, 0)
	}
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusServiceUnavailable })
	h.clock.Advance(redeliver.Interval)
	now := h.clock.Now()
	h.failClosedEvenly(45_000, "guid-closed-backlog", now.Add(-time.Minute), now.Add(-time.Second))
	listed := h.webhook.Listings()
	sweeper = h.sweeper()
	sweeper.HourlyCalls = 0
	report := sweepOnce(t, "the sweep under 45,000 failed attempts", sweeper)
	if got := outcome(report, near.GUID); got != redeliver.Redelivered {
		t.Fatalf("the delivery near its expiry: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got := h.webhook.Listings() - listed; got > 270 {
		t.Fatalf("the sweep listed %d pages, want at most 270, the listing's share of the hook's hourly allowance", got)
	}
	if report.AllowanceStop != redeliver.AllowanceListing || report.Complete || report.Count(redeliver.Redelivered) != 1 {
		t.Fatalf("the sweep stopped with allowance_stop=%q complete=%t after %d redelivery requests, want %q, false and 1: the requests for the fresher deliveries took the reserve",
			report.AllowanceStop, report.Complete, report.Count(redeliver.Redelivered), redeliver.AllowanceListing)
	}
	stopped := []string{"level=INFO", " floor=45 ", " reserve=90 ", " allowance=450 "}
	if got := h.logs.count(listingStopped, stopped...); got != 1 {
		t.Fatalf("the listing's stop was logged %d times with %v, want once:\n%s", got, stopped, h.logs)
	}
	if got := h.logs.count(requestsStopped, stopped...); got != 1 {
		t.Fatalf("the requests' stop was logged %d times with %v, want once:\n%s", got, stopped, h.logs)
	}
}

// The listing of failed attempts leaves the read-back of OK attempts its floor of every hour, and the
// read-back for a due delivery near its expiry may take any call the hook's hourly allowance has
// room for, so the read-back a due delivery waits for goes on however many failed attempts the
// sweeps list. Here GitHub accepted a request for a delivery it keeps twelve
// more minutes, and the redelivery got no HTTP answer, an attempt neither the listing of failed
// attempts nor that of OK attempts shows. When the delivery is due again, 28,000 failed attempts
// of a closed delivery lie newer than the cursor, 280 pages. The sweep stops the listing at its
// share, reads back the OK attempts since the request, finds no answer, and asks for the delivery
// again before it expires.
func TestADueDeliveryIsReadBackAndAskedForWhileTheListingTakesItsShare(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-read-back-under-a-listing", http.StatusServiceUnavailable, 72*time.Hour-12*time.Minute)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	sweeper := h.sweeper()
	sweeper.HourlyCalls = 0
	if got := outcome(sweepOnce(t, "the sweep whose request got no answer", sweeper), failed.GUID); got != redeliver.Redelivered {
		t.Fatalf("the first sweep: outcome %q, want %q", got, redeliver.Redelivered)
	}
	h.clock.Advance(redeliver.Interval)
	now := h.clock.Now()
	h.failClosedEvenly(28_000, "guid-closed-listing", now.Add(-time.Minute), now.Add(-time.Second))
	sweeper = h.sweeper()
	sweeper.HourlyCalls = 0
	report := sweepOnce(t, "the sweep under 28,000 failed attempts", sweeper)
	if report.AnswerRequests == 0 {
		t.Fatal("the sweep read no page of OK attempts: the test no longer makes the delivery wait for its read-back")
	}
	if got := outcome(report, failed.GUID); got != redeliver.Redelivered {
		t.Fatalf("the due delivery: outcome %q, want %q: the listing kept from the allowance the read-back the delivery waits for", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{failed.ID, failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
	if got := report.ListingRequests - report.AnswerRequests; got > 270 {
		t.Fatalf("the sweep listed %d pages of failed attempts, want at most 270, the listing's share of the hook's hourly allowance", got)
	}
	stopped := []string{"level=INFO", " floor=45 ", " reserve=90 ", " allowance=450 "}
	if got := h.logs.count(listingStopped, stopped...); got != 1 {
		t.Fatalf("the listing's stop was logged %d times with %v, want once:\n%s", got, stopped, h.logs)
	}
}

// A due delivery GitHub keeps for less than the calls charged now count, and the pause before the
// next sweep, is near its expiry: its request may take any call the hook's hourly allowance has room
// for, and of such deliveries the one that expires first is asked for first, since the calls it
// charges may hold every permit until it expires. Here 201 deliveries failed 503 and GitHub refused
// the first request for each, long enough before the next sweep that those requests no longer
// count. GitHub keeps the oldest until ten seconds before the next sweep's first calls free, more
// than an hour, and each of the 200 others half a second to 100 seconds longer. That sweep lists
// 270 pages of 45,000 failed attempts of a closed delivery, and the 180 calls left do not cover all
// 201: it asks for the oldest first.
func TestADeliveryThatExpiresBeforeTheFirstCallFreesIsAskedForFirst(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	start := h.clock.Now()
	next := start.Add(redeliver.CallsFreeAfter + 2*time.Minute).Truncate(time.Minute)
	expires := next.Add(redeliver.CallsFreeAfter - 10*time.Second)
	oldest := h.fail("guid-expires-before-a-call-frees", http.StatusServiceUnavailable, 72*time.Hour-expires.Sub(start))
	h.webhook.Refuse(oldest.ID, http.StatusUnprocessableEntity)
	refused := []int64{oldest.ID}
	for i := range 200 {
		fresher := h.fail(fmt.Sprintf("guid-fresher-%03d", i), http.StatusServiceUnavailable, 72*time.Hour-expires.Sub(start)-time.Duration(i+1)*500*time.Millisecond)
		h.webhook.Refuse(fresher.ID, http.StatusUnprocessableEntity)
		refused = append(refused, fresher.ID)
	}
	sweeper := h.sweeper()
	sweeper.HourlyCalls = 0
	if got := sweepOnce(t, "the sweep whose requests GitHub refused", sweeper).Count(redeliver.RequestRefused); got != 201 {
		t.Fatalf("GitHub refused %d requests, want 201", got)
	}
	for _, id := range refused {
		h.webhook.Refuse(id, 0)
	}
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusServiceUnavailable })
	h.clock.Set(next)
	h.failClosedEvenly(45_000, "guid-closed-backlog", next.Add(-time.Minute), next.Add(-time.Second))
	sweeper = h.sweeper()
	sweeper.HourlyCalls = 0
	report := sweepOnce(t, "the sweep under 45,000 failed attempts", sweeper)
	if got := report.Count(redeliver.Redelivered); got <= 100 || got >= 201 {
		t.Fatalf("the sweep asked for %d deliveries, want more than 100, the calls the listing left, and fewer than 201: the deliveries near their expiry did not take the reserve, or the test no longer leaves too few calls for all", got)
	}
	if got := outcome(report, oldest.GUID); got != redeliver.Redelivered {
		t.Fatalf("the delivery that expires before the sweep's first calls free: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got := h.chargedMinutes(); len(got) != 1 || got[next.Format(time.RFC3339)] == 0 {
		t.Fatalf("the allowance holds %v, want only the calls of the sweep's own minute %s: the first sweep's calls still count", got, next.Format(time.RFC3339))
	}
}

// leaderStepRun spends an allowance of 50 unevenly, 1, 1, 1, 22 and 25 calls in five minutes, on 80
// deliveries near their expiry, whose requests may take any call the allowance has room for. Then,
// from about 18 minutes after the first sweep, it sweeps every Interval with the bucket's clock
// step ahead of the sweepers' until the deliveries expire, a little more than 64 minutes after the
// first sweep. It returns the times GitHub received requests, the calls charged to each minute
// before the step, and the minute of the first sweep.
func leaderStepRun(t *testing.T, step time.Duration) ([]time.Time, map[string]int, time.Time) {
	t.Helper()
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusServiceUnavailable })
	start := h.clock.Now().Truncate(time.Minute).Add(time.Minute)
	expires := start.Add(3855 * time.Second)
	for i := range 80 {
		h.fail(fmt.Sprintf("guid-leader-step-%d", i), http.StatusServiceUnavailable, 72*time.Hour-expires.Sub(h.clock.Now()))
	}
	for i, allowance := range []int{1, 2, 3, 25, 50} {
		h.clock.Set(start.Add(time.Duration(i)*time.Minute + 10*time.Second))
		spender := h.sweeper()
		spender.HourlyCalls = allowance
		sweepOnce(t, "a sweep before the step", spender)
	}
	charged := h.chargedMinutes()
	for at := start.Add(1090 * time.Second); at.Before(expires); at = at.Add(redeliver.Interval) {
		h.clock.Set(at)
		sweeper := h.sweeper()
		sweeper.HourlyCalls = 50
		sweeper.StampBucketBy(func() time.Time { return h.clock.Now().Add(step) })
		sweepOnce(t, "a sweep after the step", sweeper)
	}
	return h.webhook.Served(), charged, start
}

// The bucket's clock is the clock of its stream's leader. A forward step of S of that clock, as
// when a replica whose clock runs ahead becomes the leader, frees early only calls charged before
// the step: a call charged to minute M counts until M+CallsFreeAfter by the bucket's clock, which
// comes S sooner in real time, and goes out no later than a minute, CallSend and CallsRead after M,
// 95 seconds. So any 60 real minutes from a hold at most the allowance and the calls charged before
// the step to the minutes M with a-95s < M <= a+S-(CallsFreeAfter-60m), at most ceil(S/60s) minutes
// and none for S of 35 seconds or less; the calls charged after the step count in full. Here
// (leaderStepRun) the leader's clock steps three minutes ahead after an uneven hour, and some 60
// minutes hold 72 requests, more than the allowance and within the bound.
func TestAForwardStepOfTheBucketsClockFreesEarlyOnlyCallsChargedBeforeIt(t *testing.T) {
	t.Parallel()
	const step = 3 * time.Minute
	served, charged, start := leaderStepRun(t, step)
	want := map[string]int{}
	for i, calls := range []int{1, 1, 1, 22, 25} {
		want[start.Add(time.Duration(i)*time.Minute).Format(time.RFC3339)] = calls
	}
	if !maps.Equal(charged, want) {
		t.Fatalf("the sweeps before the step charged %v, want %v: the test no longer spends the allowance unevenly", charged, want)
	}
	requireWithinStepBound(t, served, charged, 50, step)
	if got := mostInAnHour(served); got <= 50 {
		t.Fatalf("GitHub received %d requests within 60 minutes at the most, want more than 50: the test no longer frees calls early", got)
	}
}

// requireWithinStepBound fails t when 60 minutes from a time in served, the times GitHub received
// requests, hold more than allowance and the calls charged by the clock before a forward step of
// step to the minutes M with a-95s < M <= a+step-(CallsFreeAfter-60m), charged holding those calls
// by minute.
func requireWithinStepBound(t *testing.T, served []time.Time, charged map[string]int, allowance int, step time.Duration) {
	t.Helper()
	sent := time.Minute + redeliver.CallSend + redeliver.CallsRead
	late := redeliver.CallsFreeAfter - time.Hour
	for first, from := range served {
		in := 0
		for _, at := range served[first:] {
			if at.Before(from.Add(time.Hour)) {
				in++
			}
		}
		bound := allowance
		for minute, calls := range charged {
			at, err := time.Parse(time.RFC3339, minute)
			if err != nil {
				t.Fatalf("the allowance's minute %q: %v", minute, err)
			}
			if at.After(from.Add(-sent)) && !at.After(from.Add(step-late)) {
				bound += calls
			}
		}
		if in > bound {
			t.Fatalf("GitHub received %d requests in the 60 minutes from %s, want at most %d, the allowance and the calls charged before the step to the minutes it may free early", in, from.Format(time.RFC3339), bound)
		}
	}
}

// A forward step of the bucket's clock between a sweep's reading of it and the take that reading
// dates frees that take's calls early too: the take charges its calls to the minute of the reading,
// before the step, so the bound counts the calls charged by the clock before the step, a take
// written after the step from an earlier reading among them. Here the allowance is one call; the
// first sweep reads the bucket's clock 59 seconds into a minute, the leader's clock then steps 180
// seconds ahead, and the sweep takes and sends its call. A sweep 3,551 seconds after that minute
// began reads the stepped clock, finds the call free, and sends one more: 60 real minutes hold the
// allowance and the call charged by the clock before the step, and no more.
func TestAStepOfTheBucketsClockBetweenAReadingAndItsTakeFreesEarlyOnlyThatTakesCalls(t *testing.T) {
	t.Parallel()
	const step = 3 * time.Minute
	h := newHarness(t)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return http.StatusServiceUnavailable })
	for i := range 3 {
		h.fail(fmt.Sprintf("guid-step-in-a-take-%d", i), http.StatusServiceUnavailable, time.Minute)
	}
	start := h.clock.Now().Truncate(time.Minute).Add(time.Minute)
	var readings atomic.Int32
	stamp := func() time.Time {
		if readings.Add(1) == 1 {
			return h.clock.Now()
		}
		return h.clock.Now().Add(step)
	}
	sweep := func(what string) {
		t.Helper()
		sweeper := h.sweeper()
		sweeper.HourlyCalls = 1
		sweeper.StampBucketBy(stamp)
		sweepOnce(t, what, sweeper)
	}
	h.clock.Set(start.Add(59 * time.Second))
	sweep("the sweep whose take the step comes between")
	charged := h.chargedMinutes()
	if got := charged[start.Format(time.RFC3339)]; got != 1 || len(charged) != 1 {
		t.Fatalf("the first sweep charged %v, want one call to %s, the minute of its reading before the step", charged, start.Format(time.RFC3339))
	}
	h.clock.Set(start.Add(3551 * time.Second))
	sweep("the sweep that reads the stepped clock")
	served := h.webhook.Served()
	requireWithinStepBound(t, served, charged, 1, step)
	if got := mostInAnHour(served); got != 2 {
		t.Fatalf("GitHub received %d requests within 60 minutes at the most, want 2, the allowance and the call charged before the step: the test no longer frees that call early", got)
	}
}

// A read-back for a due delivery near its expiry does not stop at half the sweep's page cap while
// the listing owes older pages: the hook's hourly allowance and the page cap bound it. Here GitHub
// accepted a request for a delivery it keeps three and a half more minutes, and the redelivery got no
// HTTP answer. By the next sweep, 90 seconds before the delivery expires, 32,000 failed attempts of a
// closed delivery lie newer than the cursor, 320 pages, and GitHub logged 5,000 OK attempts since the
// request, 50 pages. The listing stops at its share and owes the rest, and the read-back reads all
// 50 pages, past 300 pages in the sweep, and the sweep asks for the delivery again before it expires.
func TestALastReadBackIsNotStoppedAtTheBacklogShareOfTheSweepsPages(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-last-past-the-backlog-share", http.StatusServiceUnavailable, 72*time.Hour-(redeliver.Interval+90*time.Second))
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	sweeper := h.sweeper()
	sweeper.HourlyCalls = 0
	if got := outcome(sweepOnce(t, "the sweep whose request got no answer", sweeper), failed.GUID); got != redeliver.Redelivered {
		t.Fatalf("the first sweep: outcome %q, want %q", got, redeliver.Redelivered)
	}
	requested := h.clock.Now()
	h.clock.Advance(redeliver.Interval)
	now := h.clock.Now()
	h.failClosedEvenly(32_000, "guid-closed-over-the-share", now.Add(-time.Minute), now.Add(-time.Second))
	h.deliverEvenly(5_000, "workflow_job", requested, now)
	sweeper = h.sweeper()
	sweeper.HourlyCalls = 0
	report := sweepOnce(t, "the sweep 90 seconds before the delivery expires", sweeper)
	if report.ListingRequests <= 300 || report.AnswerRequests < 50 {
		t.Fatalf("the sweep read %d pages, %d of them of OK attempts, want more than 300 and at least 50: the read-back stopped at half the sweep's page cap", report.ListingRequests, report.AnswerRequests)
	}
	if got := outcome(report, failed.GUID); got != redeliver.Redelivered {
		t.Fatalf("the due delivery: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{failed.ID, failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
}

// Without a step of the bucket's clock the uneven hour of leaderStepRun holds no 60 minutes with
// more than the allowance, and the calls of its first minute free and go out again before the
// deliveries expire: the step, not the schedule, is what lets 60 minutes hold more.
func TestWithoutAStepOfTheBucketsClockAnUnevenHourStaysWithinTheAllowance(t *testing.T) {
	t.Parallel()
	served, _, start := leaderStepRun(t, 0)
	if got := mostInAnHour(served); got > 50 {
		t.Fatalf("GitHub received %d requests within 60 minutes at the most, want at most 50, the allowance", got)
	}
	if last := served[len(served)-1]; last.Before(start.Add(redeliver.CallsFreeAfter)) {
		t.Fatalf("the last request went out at %s, want at or after %s, once the first minute's calls free: the test no longer reaches the end of the hour", last.Format(time.RFC3339), start.Add(redeliver.CallsFreeAfter).Format(time.RFC3339))
	}
}

// A due delivery near its expiry is read back and asked for again after earlier requests spent the
// requests' floor and a long listing took its share: the pages of its read-back and its request are
// last calls, which may take the floors and the reserve. Here GitHub accepted a request for a
// delivery it keeps ten more minutes, and the redelivery got no HTTP answer; in the same sweep
// GitHub refused the requests for 100 fresher deliveries. When the delivery is due again, 45,000
// failed attempts of a closed delivery lie newer than the cursor, 450 pages.
func TestADueDeliveryIsReadBackAndAskedForAfterEarlierRequestsAndALongListing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	near := h.fail("guid-near-after-requests", http.StatusServiceUnavailable, 72*time.Hour-10*time.Minute)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	for i := range 100 {
		fresh := h.fail(fmt.Sprintf("guid-refused-%03d", i), http.StatusServiceUnavailable, time.Hour-time.Duration(i)*time.Second)
		h.webhook.Refuse(fresh.ID, http.StatusUnprocessableEntity)
	}
	sweeper := h.sweeper()
	sweeper.HourlyCalls = 0
	first := sweepOnce(t, "the sweep whose requests GitHub refused but one", sweeper)
	if got := first.Count(redeliver.RequestRefused); got != 100 {
		t.Fatalf("GitHub refused %d requests, want 100", got)
	}
	if got := outcome(first, near.GUID); got != redeliver.Redelivered {
		t.Fatalf("the first sweep: outcome %q for the delivery near its expiry, want %q", got, redeliver.Redelivered)
	}
	h.clock.Advance(redeliver.Interval)
	now := h.clock.Now()
	h.failClosedEvenly(45_000, "guid-closed-after-requests", now.Add(-time.Minute), now.Add(-time.Second))
	sweeper = h.sweeper()
	sweeper.HourlyCalls = 0
	report := sweepOnce(t, "the sweep under 45,000 failed attempts", sweeper)
	if report.AnswerRequests == 0 {
		t.Fatal("the sweep read no page of OK attempts: the test no longer makes the delivery wait for its read-back")
	}
	if got := outcome(report, near.GUID); got != redeliver.Redelivered {
		t.Fatalf("the due delivery: outcome %q, want %q: the earlier requests and the listing kept from it the calls of its read-back or its request", got, redeliver.Redelivered)
	}
	asked := 0
	for _, id := range h.requests() {
		if id == near.ID {
			asked++
		}
	}
	if asked != 2 {
		t.Fatalf("the delivery near its expiry was asked for %d times, want 2: %v", asked, h.requests())
	}
	if got := mostInAnHour(h.webhook.Served()); got > 450 {
		t.Fatalf("GitHub received %d requests within 60 minutes at the most, want at most 450, the hook's hourly allowance", got)
	}
}

// The read-back for a due delivery near its expiry may read more pages than the read-back's share of
// the hour, 270 calls: its pages are last calls. Here GitHub accepted a request for a delivery it
// keeps ten more minutes, and the redelivery got no HTTP answer; by the next sweep GitHub logged
// 27,100 OK attempts since the request, 271 pages.
func TestAReadBackForADeliveryNearItsExpiryReadsPastTheReadBacksShare(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-long-read-back", http.StatusServiceUnavailable, 72*time.Hour-10*time.Minute)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	sweeper := h.sweeper()
	sweeper.HourlyCalls = 0
	if got := outcome(sweepOnce(t, "the sweep whose request got no answer", sweeper), failed.GUID); got != redeliver.Redelivered {
		t.Fatalf("the first sweep: outcome %q, want %q", got, redeliver.Redelivered)
	}
	requested := h.clock.Now()
	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(27_100, "workflow_job", requested, h.clock.Now())
	sweeper = h.sweeper()
	sweeper.HourlyCalls = 0
	report := sweepOnce(t, "the sweep under 271 pages of OK attempts", sweeper)
	if got := report.AnswerRequests; got <= 270 {
		t.Fatalf("the sweep read %d pages of OK attempts, want more than 270: the read-back for the delivery near its expiry stopped at the ordinary share", got)
	}
	if got := outcome(report, failed.GUID); got != redeliver.Redelivered {
		t.Fatalf("the due delivery: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got, want := h.requests(), []int64{failed.ID, failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
}

// A delivery near its expiry whose read-back needs more pages than the hour has room for expires
// with no second request: its pages may take any call the hook's hourly allowance has room for, and
// no more. Here the allowance is 50 calls; GitHub accepted a request for a delivery it keeps ten
// more minutes, the redelivery got no HTTP answer, and by the next sweep GitHub logged 6,000 OK
// attempts since the request, 60 pages. The read-back takes every call the hour has left, and the
// delivery expires before calls free.
func TestADeliveryWhoseReadBackNeedsMoreThanTheHoursRoomExpiresWithNoSecondRequest(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	failed := h.fail("guid-read-back-past-the-room", http.StatusServiceUnavailable, 72*time.Hour-10*time.Minute)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	sweep := func(what string) redeliver.Report {
		t.Helper()
		sweeper := h.sweeper()
		sweeper.HourlyCalls = 50
		return sweepOnce(t, what, sweeper)
	}
	if got := outcome(sweep("the sweep whose request got no answer"), failed.GUID); got != redeliver.Redelivered {
		t.Fatalf("the first sweep: outcome %q, want %q", got, redeliver.Redelivered)
	}
	requested := h.clock.Now()
	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(6_000, "workflow_job", requested, h.clock.Now())
	report := sweep("the sweep under 60 pages of OK attempts")
	if got := len(h.webhook.Served()); report.AnswerRequests == 0 || got != 50 || report.AllowanceStop != redeliver.AllowanceSpent {
		t.Fatalf("the sweep read %d pages of OK attempts, brought GitHub's requests to %d and stopped with %q, want some, 50 and %q: the read-back did not take every call the hour had room for",
			report.AnswerRequests, got, report.AllowanceStop, redeliver.AllowanceSpent)
	}
	for range 6 {
		h.clock.Advance(redeliver.Interval)
		sweep("a sweep before calls free")
	}
	if !h.clock.Now().After(failed.DeliveredAt.Add(72 * time.Hour)) {
		t.Fatal("the test no longer sweeps past the delivery's expiry")
	}
	if got, want := h.requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("redelivery requests %v, want %v", got, want)
	}
	if got := mostInAnHour(h.webhook.Served()); got > 50 {
		t.Fatalf("GitHub received %d requests within 60 minutes at the most, want at most 50, the allowance", got)
	}
}

// No call of the listing, the read-back or the ordinary requests takes the reserve of the hook's
// hourly allowance, a fifth of it, so a delivery near its expiry finds it free for its request.
// Here the allowance is 5 calls, which leaves each kind no floor and a reserve of one call. GitHub
// refuses the first request for a delivery it keeps thirty more minutes, and accepts one for a fresh
// delivery whose redelivery gets no HTTP answer. By the next sweep GitHub logged 150 OK attempts
// since then, two pages: that sweep lists a page, reads back none, as the call left is the reserve,
// and asks for the delivery near its expiry with it.
func TestTheReserveOfTheAllowanceIsLeftForADeliveryNearItsExpiry(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	near := h.fail("guid-near-for-the-reserve", http.StatusServiceUnavailable, 72*time.Hour-30*time.Minute)
	h.webhook.Refuse(near.ID, http.StatusUnprocessableEntity)
	fresh := h.fail("guid-fresh-without-an-answer", http.StatusServiceUnavailable, time.Minute)
	h.webhook.SetRedeliver(func(githubtest.Attempt) int { return 0 })
	sweep := func(what string) redeliver.Report {
		t.Helper()
		sweeper := h.sweeper()
		sweeper.HourlyCalls = 5
		return sweepOnce(t, what, sweeper)
	}
	first := sweep("the sweep that asks for both")
	nearOutcome, freshOutcome, served := outcome(first, near.GUID), outcome(first, fresh.GUID), len(h.webhook.Served())
	if nearOutcome != redeliver.RequestRefused || freshOutcome != redeliver.Redelivered || served != 3 {
		t.Fatalf("the first sweep: outcomes %q and %q after %d requests, want %q, %q and 3", nearOutcome, freshOutcome, served, redeliver.RequestRefused, redeliver.Redelivered)
	}
	h.webhook.Refuse(near.ID, 0)
	requested := h.clock.Now()
	h.clock.Advance(redeliver.Interval)
	h.deliverEvenly(150, "workflow_job", requested, h.clock.Now())
	report := sweep("the sweep with only the reserve left after its listing")
	if report.AnswerRequests != 0 {
		t.Fatalf("the sweep read %d pages of OK attempts, want none: the read-back took the reserve", report.AnswerRequests)
	}
	if got := outcome(report, near.GUID); got != redeliver.Redelivered {
		t.Fatalf("the delivery near its expiry: outcome %q, want %q", got, redeliver.Redelivered)
	}
	if got := len(h.webhook.Served()); got != 5 {
		t.Fatalf("GitHub received %d requests, want 5, the allowance", got)
	}
}
