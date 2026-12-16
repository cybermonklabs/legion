package gateway_test

import (
	"bytes"
	"net/http"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/githubwire/gatewaywire"
)

// TestBurstsOfOneURLInAReplicaAreOneRequest: identical reads that arrive while the first is still
// at GitHub wait for its answer rather than asking again. An exact count is sound here: nothing
// redelivers a request (docs/testing/a-test-asserts-no-count-of-work-a-broker-may-repeat.md), and
// GitHub holds the first request until every other one has joined it.
func TestBurstsOfOneURLInAReplicaAreOneRequest(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	branches := []byte(`[{"name":"main"}]`)
	route := r.hold("GET /repos/acme/widgets/branches", "contents=read", branches)
	const burst = 30
	d := grant("grant-a")
	read := call{method: http.MethodGet, path: "/repos/acme/widgets/branches", bearer: r.delegator(), d: &d}

	answers := make([]answer, burst)
	failures := make([]error, burst)
	var wg sync.WaitGroup
	for i := range burst {
		wg.Go(func() { answers[i], failures[i] = r.exchange(r.gateway, read) })
	}
	merged := func() float64 {
		return metric(t, r.gateway.registry, "github_gateway_merged_total", nil)
	}
	joined := eventually(func() bool { return merged() == burst-1 })
	route.letGo()
	wg.Wait()
	if !joined {
		t.Fatalf("while GitHub held the first read, %v of the %d others joined it and GitHub saw %d requests, want %d joined and 1 request",
			merged(), burst-1, route.calls.Load(), burst-1)
	}
	for i, got := range answers {
		if failures[i] != nil {
			t.Fatalf("read %d of the burst: %v", i, failures[i])
		}
		requireSource(t, "a read of the burst", got, http.StatusOK, gatewaywire.SourceGitHub)
		if !bytes.Equal(got.body, branches) {
			t.Fatalf("read %d of the burst answered %s, want %s", i, got.body, branches)
		}
	}
	if calls := route.calls.Load(); calls != 1 {
		t.Fatalf("GitHub saw %d requests for the burst, want 1", calls)
	}
}

// TestAMergedFollowerIsAuthorizedOnItsOwn: a read that joins another's request gets the shared
// answer only when its own grant holds the permissions GitHub accepted it under.
func TestAMergedFollowerIsAuthorizedOnItsOwn(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	secrets := []byte(`{"total_count":1,"secrets":[{"name":"DEPLOY_KEY"}]}`)
	route := r.hold("GET /repos/acme/widgets/actions/secrets", "secrets=read", secrets)
	const path = "/repos/acme/widgets/actions/secrets"
	leader := grant("grant-admin")
	leader.Profile = "GITHUB_ADMIN_READ"
	follower := grant("grant-reader")
	delete(follower.Permissions, "secrets")
	bearer := r.delegator()

	var wg sync.WaitGroup
	var led, followed answer
	var leaderFailed, followerFailed error
	wg.Go(func() { led, leaderFailed = r.exchange(r.gateway, call{method: http.MethodGet, path: path, bearer: bearer, d: &leader}) })
	route.waitEntered(t)
	wg.Go(func() {
		followed, followerFailed = r.exchange(r.gateway, call{method: http.MethodGet, path: path, bearer: bearer, d: &follower})
	})
	joined := eventually(func() bool { return metric(t, r.gateway.registry, "github_gateway_merged_total", nil) == 1 })
	route.letGo()
	wg.Wait()
	if leaderFailed != nil || followerFailed != nil {
		t.Fatalf("the leader's read: %v; the follower's: %v", leaderFailed, followerFailed)
	}
	if !joined {
		t.Fatal("the follower's read never joined the leader's request at GitHub")
	}
	requireSource(t, "the leader's read", led, http.StatusOK, gatewaywire.SourceGitHub)
	if !bytes.Equal(led.body, secrets) {
		t.Fatalf("the leader's read answered %s, want %s", led.body, secrets)
	}
	requireRefusal(t, "the follower's read, without secrets", followed, http.StatusForbidden, gatewaywire.RefusalPermissionNotHeld)
	if bytes.Contains(followed.body, []byte("DEPLOY_KEY")) {
		t.Fatalf("the follower's refusal carries the shared answer: %s", followed.body)
	}
	if calls := route.calls.Load(); calls != 1 {
		t.Fatalf("GitHub saw %d requests, want 1: the follower's read joined the leader's", calls)
	}
}
