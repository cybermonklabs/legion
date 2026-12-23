set -u
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-postgres://postgres:ci@127.0.0.1:5432/postgres?sslmode=disable}"
export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL" GOFLAGS=-p=4
echo "TESTER head $(git rev-parse HEAD)"
D=packages/envoy/internal/dispatch/delivery
cat > $D/zz_tester_reconcile_probe_test.go <<'PROBE_EOF'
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
PROBE_EOF
echo "probe file sha256 $(sha256sum $D/zz_tester_reconcile_probe_test.go | cut -c1-16)"
R='^TestTesterProbeTheReconcilesSecondPassAsksNothing$'
(cd packages/envoy && go test -count=1 -timeout 10m -v -run "$R" ./internal/dispatch/delivery/); echo "== head probe exit=$?"
python3 - "$D/commit_history.go" <<'CTL_EOF'
import sys
p=sys.argv[1]; t=open(p).read()
old=' || errors.Is(err, errNoCountPastCap) || errors.Is(err, errPastCapNeedsResultsRead)\n'
assert t.count(old)==1, 'control anchor'
open(p,'w').write(t.replace(old,' || errors.Is(err, errNoCountPastCap)\n'))
CTL_EOF
echo "== control: a refusal at the cap taken for that read alone"; git diff -U0 -- $D/commit_history.go
(cd packages/envoy && go test -count=1 -timeout 10m -v -run "$R" ./internal/dispatch/delivery/); echo "== control probe exit=$?"
git checkout -- $D/commit_history.go
exit 0
