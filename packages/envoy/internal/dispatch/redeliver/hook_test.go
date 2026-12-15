package redeliver_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
)

// otherHook is a second App's webhook beside the harness's own: its own delivery log at GitHub,
// whose attempts take ids the harness's App's never do, and its own App client.
type otherHook struct {
	name    string
	webhook *githubapptest.Webhook
	client  *githubapp.Client
}

func (h *harness) otherHook(name string) *otherHook {
	h.t.Helper()
	const clientID = "Iv1.redeliver-other"
	key, err := appKey()
	if err != nil {
		h.t.Fatalf("generate App key: %v", err)
	}
	webhook := githubapptest.NewWebhook(h.t, key.public, clientID, nil)
	webhook.SetClock(h.clock.Now)
	webhook.StartIDsAt(9_000_000_000_000_000_000)
	client, err := githubapp.New(&auth.AppConfig{ClientID: clientID, PEM: h.pemText}, webhook.URL(),
		githubapp.WithLimits(h.limits), githubapp.WithRateLimitClock(clocktest.WithNow(clock.Real(), h.clock.Now)))
	if err != nil {
		h.t.Fatalf("App client: %v", err)
	}
	return &otherHook{name: name, webhook: webhook, client: client}
}

// sweep runs one sweep of the other hook over the harness's bucket.
func (o *otherHook) sweep(h *harness, opts redeliver.Options) redeliver.Report {
	h.t.Helper()
	sweeper := h.sweeper()
	sweeper.GitHub, sweeper.Hook = o.client, o.name
	report, err := sweeper.Sweep(h.t.Context(), opts)
	if err != nil {
		h.t.Fatalf("sweep of hook %s: %v", o.name, err)
	}
	return report
}

// record is the record of guid as the bucket holds it, decoded to its members.
func (h *harness) record(guid string) map[string]any {
	h.t.Helper()
	entry, err := h.state.Get("guid." + guid)
	if err != nil {
		h.t.Fatalf("read the record of %s: %v", guid, err)
	}
	var members map[string]any
	if err := json.Unmarshal(entry.Value(), &members); err != nil {
		h.t.Fatalf("decode the record of %s: %v", guid, err)
	}
	return members
}

func requested(requests []int64, id int64) int {
	n := 0
	for _, request := range requests {
		if request == id {
			n++
		}
	}
	return n
}

// While a deployment moves its webhook from one App to another, two sweeps write one bucket: the
// running sweep of the App the server holds and the sweep of the other App, which also runs as a
// sweep given a window of its own and reads every record. Each lists its own App's webhook alone,
// and decides and asks GitHub for its own hook's deliveries alone: the other's deliveries are no
// delivery its App can ask for, GitHub would answer 404, and the sweep would close them as gone
// while their own hook still owes them a request. Here both GitHubs refuse every request, so
// each delivery stays open and leaves its listing within a few sweeps, after which its index entry
// alone brings it back, to whichever sweep reads the index; the sweeps take turns going first, so
// each meets the other's delivery when it falls due.
func TestTwoHooksOverOneBucketNeverTouchEachOthersDeliveries(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	other := h.otherHook("other-app")
	ownFailed := h.fail("guid-own", http.StatusServiceUnavailable, time.Minute)
	h.webhook.Refuse(ownFailed.ID, http.StatusUnprocessableEntity)
	otherFailed := other.webhook.Record(githubapptest.Attempt{GUID: "guid-other", Event: "check_run", Payload: []byte(`{}`)},
		"completed", 7, http.StatusServiceUnavailable, h.clock.Now().Add(-time.Minute))
	other.webhook.Refuse(otherFailed.ID, http.StatusUnprocessableEntity)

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
		h.clock.Advance(redeliver.Interval)
	}

	ownRequests, otherRequests := h.requests(), other.webhook.Requests()
	if requested(ownRequests, otherFailed.ID) != 0 || requested(otherRequests, ownFailed.ID) != 0 {
		t.Fatalf("a sweep asked its GitHub for the other hook's delivery: the App hook's requests %v, the other hook's %v", ownRequests, otherRequests)
	}
	if requested(ownRequests, ownFailed.ID) < 4 || requested(otherRequests, otherFailed.ID) < 4 {
		t.Fatalf("each hook's delivery was asked for %d and %d times over forty minutes, want each on its backoff past its listing: the App hook's requests %v, the other hook's %v",
			requested(ownRequests, ownFailed.ID), requested(otherRequests, otherFailed.ID), ownRequests, otherRequests)
	}
	own, theirs := h.record("guid-own"), h.record("guid-other")
	if own["expired"] == true || theirs["expired"] == true {
		t.Fatalf("a delivery was closed as gone: the App hook's record %v, the other hook's %v", own, theirs)
	}
	if _, tagged := own["hook"]; tagged {
		t.Fatalf("the App hook's record carries a hook, which its records have never held: %v", own)
	}
	if theirs["hook"] != "other-app" {
		t.Fatalf("the other hook's record names the hook %v, want other-app", theirs["hook"])
	}
	keys := h.keys()
	for _, key := range []string{"cursor", "cursor.other-app"} {
		if !slices.Contains(keys, key) {
			t.Fatalf("the bucket holds no %s, each hook's own cursor: %v", key, keys)
		}
	}
	for _, key := range keys {
		if strings.HasPrefix(key, "cursor.") && key != "cursor.other-app" {
			t.Fatalf("the bucket holds the cursor %s of a hook no sweep sweeps", key)
		}
	}
}

// A hook a sweeper keeps its state under is one key token: letters, digits, '-' and '_'.
func TestAHookIsOneKeyToken(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"legion-implementer", "app_5341240", "A1"} {
		if err := redeliver.ValidHook(name); err != nil {
			t.Errorf("ValidHook(%q) = %v, want nil", name, err)
		}
	}
	for _, name := range []string{"", "two.tokens", "a b", "star*", "gt>", strings.Repeat("h", 65)} {
		if err := redeliver.ValidHook(name); err == nil {
			t.Errorf("ValidHook(%q) took it", name)
		}
	}
}
