package redeliver_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/redeliver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

// otherHook is a second App's webhook beside the harness's own: its own delivery log at GitHub,
// whose attempts take ids the harness's App's never do, and its own App client, whose JWT calls are
// held and recorded under that App's own scope.
type otherHook struct {
	name    string
	webhook *githubtest.Webhook
	client  *githubapp.Client
}

// otherAppID is the other App's numeric ID.
const otherAppID = 9

func (h *harness) otherHook(name string) *otherHook {
	h.t.Helper()
	const clientID = "Iv1.redeliver-other"
	key, _ := githubtest.Key(h.t)
	webhook := githubtest.NewWebhook(h.t, &key.PublicKey, clientID, nil)
	webhook.SetClock(h.clock.Now)
	webhook.StartIDsAt(9_000_000_000_000_000_000)
	client, err := githubapp.New(&auth.AppConfig{ClientID: clientID, PEM: h.pemText}, webhook.URL(),
		githubapp.WithLimits(h.limits), githubapptest.WithRateLimitClock(clocktest.WithNow(clock.Real(), h.clock.Now)),
		githubapp.WithAppIDScope(otherAppID))
	if err != nil {
		h.t.Fatalf("App client: %v", err)
	}
	return &otherHook{name: name, webhook: webhook, client: client}
}

// sweep runs one sweep of the other hook over the harness's bucket.
func (o *otherHook) sweep(h *harness, opts redeliver.Options) redeliver.Report {
	h.t.Helper()
	sweeper := h.sweeper()
	sweeper.GitHub, sweeper.Hook, sweeper.AppScope = o.client, o.name, githubapp.AppIDScope(otherAppID)
	report, err := sweeper.Sweep(h.t.Context(), opts)
	if err != nil {
		h.t.Fatalf("sweep of hook %s: %v", o.name, err)
	}
	return report
}

// record is the record a sweeper of hook keeps of guid, decoded to its members.
func (h *harness) record(hook, guid string) map[string]any {
	h.t.Helper()
	entry, err := h.state.Get(redeliver.RecordKey(hook, guid))
	if err != nil {
		h.t.Fatalf("read the record hook %q keeps of %s: %v", hook, guid, err)
	}
	var members map[string]any
	decoder := json.NewDecoder(bytes.NewReader(entry.Value()))
	decoder.UseNumber()
	if err := decoder.Decode(&members); err != nil {
		h.t.Fatalf("decode the record hook %q keeps of %s: %v", hook, guid, err)
	}
	return members
}

// foreign returns the requests of requests that name no attempt of log.
func foreign(requests []int64, log []githubtest.Delivery) []int64 {
	own := map[int64]bool{}
	for _, attempt := range log {
		own[attempt.ID] = true
	}
	var out []int64
	for _, id := range requests {
		if !own[id] {
			out = append(out, id)
		}
	}
	return out
}

func requested(requests []int64, id int64) int {
	return len(slices.DeleteFunc(slices.Clone(requests), func(request int64) bool { return request != id }))
}

// While a deployment moves its webhook from one App to another, two sweeps write one bucket: the
// running sweep of the App the server holds and the sweep of the other App, which also runs as a
// sweep given a window of its own and reads every record. GitHub gives an event one GUID on every
// webhook it reaches ("shared with all deliveries for all webhooks that subscribe to this event",
// the REST description of a hook delivery), so with the listener down both webhooks fail a
// delivery of one GUID. Each sweep lists its own App's webhook alone, keeps its own record of that
// GUID, and asks its own App for its own delivery alone: the other's delivery is none its App can
// ask for, GitHub would answer 404, and the sweep would close it as gone while its own hook still
// owes it a request. Here both GitHubs refuse every request, so each delivery stays open and
// leaves its listing within a few sweeps, after which its index entry alone brings it back; the
// other App's first request meets a rate limit, which undoes its claim; and the sweeps take turns
// going first, so each meets the other's record when it falls due.
func TestTwoHooksOverOneBucketNeverTouchEachOthersDeliveries(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	other := h.otherHook("other-app")
	ownFailed := h.fail("guid-shared", http.StatusServiceUnavailable, time.Minute)
	h.webhook.Refuse(ownFailed.ID, http.StatusUnprocessableEntity)
	otherFailed := other.webhook.Record(githubtest.Attempt{GUID: "guid-shared", Event: "check_run", Payload: []byte(`{}`)},
		"completed", 7, http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute))
	other.webhook.Refuse(otherFailed.ID, http.StatusUnprocessableEntity)
	other.webhook.Limit(http.MethodPost, http.StatusTooManyRequests, http.Header{"Retry-After": {"60"}})

	ownSweep := func() {
		listed := other.webhook.Listings()
		h.sweep(redeliver.Options{})
		if got := other.webhook.Listings(); got != listed {
			t.Fatalf("the App hook's sweep sent %d listing requests to the other App's webhook", got-listed)
		}
	}
	otherSweeps := func() {
		other.sweep(h, redeliver.Options{Since: h.clock.Now().Add(-30 * time.Minute)})
		other.sweep(h, redeliver.Options{})
	}
	for turn := range 20 {
		if turn%2 == 0 {
			ownSweep()
			otherSweeps()
		} else {
			otherSweeps()
			ownSweep()
		}
		if turn == 0 {
			// The limits are judged by the database's clock, which the test's clock does not move.
			other.webhook.Limit(http.MethodPost, 0, nil)
			ratelimittest.PassLimits(t, h.database)
		}
		h.clock.Advance(redeliver.Interval)
	}

	ownRequests, otherRequests := h.requests(), other.webhook.Requests()
	if crossed, crossedBack := foreign(ownRequests, h.webhook.Log()), foreign(otherRequests, other.webhook.Log()); len(crossed) != 0 || len(crossedBack) != 0 {
		t.Fatalf("a sweep asked its GitHub for the other hook's delivery: the App hook for %v, the other hook for %v", crossed, crossedBack)
	}
	if requested(ownRequests, ownFailed.ID) < 3 || requested(otherRequests, otherFailed.ID) < 3 {
		t.Fatalf("each hook's delivery was asked for %d and %d times over forty minutes, want each on its backoff past its listing: the App hook's requests %v, the other hook's %v",
			requested(ownRequests, ownFailed.ID), requested(otherRequests, otherFailed.ID), ownRequests, otherRequests)
	}
	own, theirs := h.record("", "guid-shared"), h.record("other-app", "guid-shared")
	if own["expired"] == true || theirs["expired"] == true {
		t.Fatalf("a delivery was closed as gone: the App hook's record %v, the other hook's %v", own, theirs)
	}
	if id := own["delivery"].(map[string]any)["id"]; fmt.Sprint(id) != strconv.FormatInt(ownFailed.ID, 10) {
		t.Fatalf("the App hook's record names the delivery %v, want its own %d", id, ownFailed.ID)
	}
	keys := h.keys()
	for _, key := range []string{"cursor", "other-app.cursor"} {
		if !slices.Contains(keys, key) {
			t.Fatalf("the bucket holds no %s, each hook's own cursor: %v", key, keys)
		}
	}
}

// A hook a sweeper keeps its state under is one key token: letters, digits, '-' and '_', and none
// of the first tokens of the App hook's own keys, so no scan of one hook's keys meets another's.
func TestAHookIsOneKeyToken(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"legion-implementer", "app_5341240", "A1"} {
		if err := redeliver.ValidHook(name); err != nil {
			t.Errorf("ValidHook(%q) = %v, want nil", name, err)
		}
	}
	for _, name := range []string{"", "two.tokens", "a b", "star*", "gt>", strings.Repeat("h", 65), "guid", "pending", "cursor", "index", "listing", "since", "finished"} {
		if err := redeliver.ValidHook(name); err == nil {
			t.Errorf("ValidHook(%q) took it", name)
		}
	}
}

// A named hook's sweep names its hook on the lines it logs, the pass line and the line of a
// delivery it gives up among them, so two Apps' sweeps writing one log are told apart; the App
// hook's lines carry no hook, as they never have.
func TestANamedHooksSweepNamesItsHookOnItsLines(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	other := h.otherHook("other-app")
	gone := other.webhook.Record(githubtest.Attempt{GUID: "guid-gone", Event: "check_run", Payload: []byte(`{}`)},
		"completed", 7, http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute))
	other.webhook.Refuse(gone.ID, http.StatusNotFound)
	sweeper := h.sweeper()
	sweeper.GitHub, sweeper.Hook, sweeper.AppScope = other.client, other.name, githubapp.AppIDScope(otherAppID)
	runningSweep(sweeper)
	for _, msg := range []string{"webhook redelivery sweep", "webhook delivery expired undelivered"} {
		if got := h.logs.count(msg, " hook=other-app"); got != 1 {
			t.Fatalf("%d lines %q name the hook other-app, want one:\n%s", got, msg, h.logs)
		}
	}
	runningSweep(h.sweeper())
	if got := h.logs.count("webhook redelivery sweep", " hook="); got != 1 {
		t.Fatalf("%d pass lines name a hook, want the other hook's alone:\n%s", got, h.logs)
	}
}

// A delivery a sweep gives up at GitHub's three-day keep is logged once with its
// hook, its sender's id and its delivery time. GitHub's sender's id is the X-GitHub-Delivery GUID
// it sends the delivery under, which intake keys its receipts on and the record holds as the
// delivery's GUID; the delivery time is that of the attempt the record holds.
func TestADeliveryGivenUpAtGitHubsKeepIsLoggedWithItsHookSenderIDAndTime(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	other := h.otherHook("other-app")
	failed := other.webhook.Record(githubtest.Attempt{GUID: "guid-kept-too-long", Event: "check_run", Payload: []byte(`{}`)},
		"completed", 7, http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute))
	other.webhook.Refuse(failed.ID, http.StatusUnprocessableEntity)
	other.sweep(h, redeliver.Options{})
	h.clock.Advance(72 * time.Hour)
	if got := outcome(other.sweep(h, redeliver.Options{Since: h.clock.Now().Add(-time.Hour)}), "guid-kept-too-long"); got != redeliver.Expired {
		t.Fatalf("outcome %q 72 hours after the delivery's first failure, want %q", got, redeliver.Expired)
	}
	if got := h.logs.count("webhook delivery expired undelivered", " hook=other-app ", " guid=guid-kept-too-long ",
		" delivered_at="+failed.DeliveredAt.Format(time.RFC3339)+" ", "GitHub keeps a delivery 72 hours"); got != 1 {
		t.Fatalf("%d give-up lines name the hook, the sender's id and the delivery time, want one:\n%s", got, h.logs)
	}
}

// Each App's sweep keeps its own backoff and obeys its own App's limit, so a rate limit one App
// meets holds that App's sweep alone: the other sweep keeps listing and asking, and neither its
// backoff nor its App's limit records the first App's.
func TestOneAppsRateLimitHoldsOnlyItsOwnSweep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	other := h.otherHook("other-app")
	h.fail("guid-own", http.StatusServiceUnavailable, time.Minute)
	other.webhook.Record(githubtest.Attempt{GUID: "guid-other", Event: "check_run", Payload: []byte(`{}`)},
		"completed", 7, http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute))
	other.webhook.Limit(http.MethodPost, http.StatusTooManyRequests, http.Header{"Retry-After": {"600"}})
	if report := other.sweep(h, redeliver.Options{}); report.RateLimitedUntil.IsZero() {
		t.Fatalf("the other App's sweep met no rate limit: %+v", report)
	}
	for _, scope := range []string{"redelivery", githubapp.AppScope} {
		if wait, _, err := h.limits.Wait(t.Context(), scope); err != nil || wait != 0 {
			t.Fatalf("the other App's limit holds %s, the App hook's own, for %s (%v)", scope, wait, err)
		}
	}
	for _, scope := range []string{"redelivery.other-app", githubapp.AppIDScope(otherAppID)} {
		if wait, _, err := h.limits.Wait(t.Context(), scope); err != nil || wait == 0 {
			t.Fatalf("the other App's limit holds nothing under %s, its own (%v)", scope, err)
		}
	}

	listed := h.webhook.Listings()
	if got := outcome(h.sweep(redeliver.Options{}), "guid-own"); got != redeliver.Redelivered || h.webhook.Listings() == listed {
		t.Fatalf("the App hook's sweep after the other App's limit: outcome %q, %d listing requests; want it redelivered, the limit holding only the other App", got, h.webhook.Listings()-listed)
	}
	otherListed := other.webhook.Listings()
	if report := other.sweep(h, redeliver.Options{}); report.RateLimitedUntil.IsZero() || other.webhook.Listings() != otherListed {
		t.Fatalf("the other App's sweep inside its own limit sent %d listing requests: %+v", other.webhook.Listings()-otherListed, report)
	}
}

// A sweep that holds and records its App's limits under that App's own scope also honours a limit
// recorded under the primary App's scope: redeliver-webhooks run in Dispatch's own pod signs as
// the server's App, which GitHub limits as one App whatever scope the server recorded it under.
// Its own limits stay under its own scope (TestOneAppsRateLimitHoldsOnlyItsOwnSweep).
func TestASweepUnderItsAppsOwnScopeHonoursThePrimaryAppsLimit(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	other := h.otherHook("other-app")
	other.webhook.Record(githubtest.Attempt{GUID: "guid-other", Event: "check_run", Payload: []byte(`{}`)},
		"completed", 7, http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute))
	if _, err := h.limits.Record(t.Context(), githubapp.AppScope, 10*time.Minute, githubrate.CausePrimaryLimit); err != nil {
		t.Fatalf("record the primary App's limit: %v", err)
	}
	listed := other.webhook.Listings()
	if report := other.sweep(h, redeliver.Options{}); report.RateLimitedUntil.IsZero() || other.webhook.Listings() != listed || len(other.webhook.Requests()) != 0 {
		t.Fatalf("a sweep under its App's own scope sent %d listing and %d redelivery requests while the primary App's limit stood: %+v",
			other.webhook.Listings()-listed, len(other.webhook.Requests()), report)
	}
}
