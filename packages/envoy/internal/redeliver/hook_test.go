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

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
)

// otherHook is a second App's webhook beside the harness's own: its own delivery log at GitHub,
// whose attempts take ids the harness's App's never do, and its own App client.
type otherHook struct {
	name    string
	webhook *githubtest.Webhook
	client  *githubapp.Client
}

func (h *harness) otherHook(name string) *otherHook {
	h.t.Helper()
	const clientID = "Iv1.redeliver-other"
	key, _ := githubtest.Key(h.t)
	webhook := githubtest.NewWebhook(h.t, &key.PublicKey, clientID, nil)
	webhook.SetClock(h.clock.Now)
	webhook.StartIDsAt(9_000_000_000_000_000_000)
	client, err := githubapp.New(&auth.AppConfig{ClientID: clientID, PEM: h.pemText}, webhook.URL(),
		githubapp.WithRateLimitClock(clocktest.WithNow(clock.Real(), h.clock.Now)))
	if err != nil {
		h.t.Fatalf("App client: %v", err)
	}
	return &otherHook{name: name, webhook: webhook, client: client}
}

// sweeper is a sweeper of the other hook over the harness's bucket.
func (o *otherHook) sweeper(h *harness) *redeliver.Sweeper {
	sweeper := h.sweeper()
	sweeper.GitHub, sweeper.Hook = o.client, o.name
	return sweeper
}

// sweep runs one sweep of the other hook over the harness's bucket.
func (o *otherHook) sweep(h *harness) redeliver.Report {
	h.t.Helper()
	report, err := o.sweeper(h).Sweep(h.t.Context())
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
// running sweep of the App the listener holds and the sweep of the other App. GitHub gives an
// event one GUID on every webhook it reaches ("shared with all deliveries for all webhooks that
// subscribe to this event", the REST description of a hook delivery), so with the listener down
// both webhooks fail a delivery of one GUID. Each sweep lists its own App's webhook alone, keeps
// its own record of that GUID, and asks its own App for its own delivery alone: the other's
// delivery is none its App can ask for, GitHub would answer 404, and the sweep would close it as
// gone while its own hook still owes it a request. Here both GitHubs refuse every request, so each
// delivery stays open and leaves its listing within a few sweeps, after which its index entry alone
// brings it back; the other App's first request meets a rate limit, which undoes its claim and
// holds that App's sweep a minute; and the sweeps take turns going first, so each meets the other's
// record when it falls due.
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
		h.sweep()
		if got := other.webhook.Listings(); got != listed {
			t.Fatalf("the App hook's sweep sent %d listing requests to the other App's webhook", got-listed)
		}
	}
	for turn := range 20 {
		if turn%2 == 0 {
			ownSweep()
			other.sweep(h)
		} else {
			other.sweep(h)
			ownSweep()
		}
		if turn == 0 {
			// The other hook's hold ends a minute on, before the next turn.
			other.webhook.Limit(http.MethodPost, 0, nil)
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
	for _, name := range []string{"", "two.tokens", "a b", "star*", "gt>", strings.Repeat("h", 65), "guid", "pending", "cursor", "index", "listing", "since", "hold", "answers", "gate"} {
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
	runningSweep(other.sweeper(h))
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
	other.sweep(h)
	h.clock.Advance(72 * time.Hour)
	if got := outcome(other.sweep(h), "guid-kept-too-long"); got != redeliver.Expired {
		t.Fatalf("outcome %q 72 hours after the delivery's first failure, want %q", got, redeliver.Expired)
	}
	if got := h.logs.count("webhook delivery expired undelivered", " hook=other-app ", " guid=guid-kept-too-long ",
		" delivered_at="+failed.DeliveredAt.Format(time.RFC3339)+" ", "GitHub keeps a delivery 72 hours"); got != 1 {
		t.Fatalf("%d give-up lines name the hook, the sender's id and the delivery time, want one:\n%s", got, h.logs)
	}
}

// Each hook's sweep keeps its own hold (Sweeper.key), so a rate limit one App meets holds that
// App's sweep alone: the other sweep keeps listing and asking, and the bucket keeps no hold for
// it. Once the hold ends, the other App's sweep that finishes clear of it deletes it, the hold it
// read under its own key (readHold), so its next limit starts the doubling again.
func TestOneAppsRateLimitHoldsOnlyItsOwnSweep(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	other := h.otherHook("other-app")
	h.fail("guid-own", http.StatusServiceUnavailable, time.Minute)
	other.webhook.Record(githubtest.Attempt{GUID: "guid-other", Event: "check_run", Payload: []byte(`{}`)},
		"completed", 7, http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute))
	other.webhook.Limit(http.MethodPost, http.StatusTooManyRequests, http.Header{"Retry-After": {"600"}})
	report := other.sweep(h)
	if report.RateLimitedUntil.IsZero() {
		t.Fatalf("the other App's sweep met no rate limit: %+v", report)
	}
	if held, kept := h.holdAt("hold"); kept {
		t.Fatalf("the other App's limit holds the App hook too: hold %+v", held)
	}
	if held, kept := h.holdAt("other-app.hold"); !kept || !held.Until.Equal(report.RateLimitedUntil) {
		t.Fatalf("the other App's hold is %+v (kept %t), want one until %s under its own key", held, kept, report.RateLimitedUntil)
	}

	listed := h.webhook.Listings()
	if got := outcome(h.sweep(), "guid-own"); got != redeliver.Redelivered || h.webhook.Listings() == listed {
		t.Fatalf("the App hook's sweep after the other App's limit: outcome %q, %d listing requests; want it redelivered, the hold holding only the other App", got, h.webhook.Listings()-listed)
	}
	otherListed := other.webhook.Listings()
	if inside := other.sweep(h); !inside.RateLimitedUntil.Equal(report.RateLimitedUntil) || other.webhook.Listings() != otherListed {
		t.Fatalf("the other App's sweep inside its own hold sent %d listing requests: %+v", other.webhook.Listings()-otherListed, inside)
	}

	other.webhook.Limit(http.MethodPost, 0, nil)
	h.clock.Advance(11 * time.Minute)
	if after := other.sweep(h); !after.Complete || !after.RateLimitedUntil.IsZero() {
		t.Fatalf("the other App's sweep after its hold: %+v, want complete and clear of any limit", after)
	}
	if held, kept := h.holdAt("other-app.hold"); kept {
		t.Fatalf("the other App's sweep that finished clear of its hold left it in the bucket: %+v", held)
	}
}
