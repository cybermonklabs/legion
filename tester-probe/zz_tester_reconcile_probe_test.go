package delivery

// The tester's throwaway probe of #12476 (INFRA-8661), never committed: the reconcile row's second
// pass, counting every request the reconcile's client sends to the fake GitHub, not only the
// comparison's page 1 and the gap comparisons that the row counts.

import (
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestTesterProbeTheReconcilesSecondPassAsksNothing(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	const number = 6162
	g := cappedGraph("acme/gadgets", number, 10_844, 10, issues.own)
	fake := newFakeGitHub(t)
	serveGraphHistory(t, fake, g)
	tuning := tuningFor(t)
	tuning.clock = fakeIntakeClock()
	intake := newIntake(tuning, nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	envelope := envelopePayload(t, map[string]any{"action": "opened", "repository": map[string]any{"full_name": g.repo}, "pull_request": g.pullJSON()})
	if _, err := intake.handlePullRequestEnvelope(ctx, nil, envelope); err != nil {
		t.Fatalf("handle the envelope: %v", err)
	}
	var mu sync.Mutex
	var asked []string
	counting := newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Method+" "+r.URL.Path)
		mu.Unlock()
		fake.mux.ServeHTTP(w, r)
	}})
	reconcile := NewReconcile(pool, counting, events.NewBroker(), NewAttributor())
	if err := reconcile.reconcilePullRequestHeads(ctx, time.Now()); err != nil {
		t.Fatalf("the first reconcile pass: %v", err)
	}
	mu.Lock()
	first := append([]string(nil), asked...)
	asked = nil
	mu.Unlock()
	if err := reconcile.reconcilePullRequestHeads(ctx, time.Now()); err != nil {
		t.Fatalf("the second reconcile pass: %v", err)
	}
	mu.Lock()
	second := append([]string(nil), asked...)
	mu.Unlock()
	t.Logf("PROBE first pass asked %d: %s", len(first), strings.Join(first, " | "))
	t.Logf("PROBE second pass asked %d: %s", len(second), strings.Join(second, " | "))
	for _, request := range second {
		if strings.Contains(request, "/pulls/") || strings.Contains(request, "/compare/") || strings.Contains(request, "/graphql") {
			t.Errorf("the second pass asked GitHub %s of #%d's history", request, number)
		}
	}
}
