package delivery

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
)

func TestAListenerSettlementJournalsNothingAndTheLaneRunDoes(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo = "acme/widgets"
	head := sha("e")
	window := CIWindow{Repos: []string{repo}}
	seedWindowLanePull(t, ctx, pool, window.Repos, repo, 7, head, "lint")
	listener, records := openJournalCIStore(t, ctx)
	run := contracts.CIObservation{Owner: "acme", Repo: "widgets", Number: "7", SHA: head, CheckName: "lint",
		CheckRunID: 700, AppID: "15368", Status: "completed", Conclusion: "failure", ObservedAt: "2026-01-01T00:17:00Z"}
	if err := listener.Record(ctx, run); err != nil {
		t.Fatal(err)
	}
	state, found, err := records.Head(ctx, "acme", "widgets", "7", head)
	if err != nil || !found {
		t.Fatalf("read the listener's settlement: found=%t, err=%v", found, err)
	}
	runs := cistore.SummaryOf(state).CheckRuns
	payload := map[string]any{"kind": "checks", "repo": repo, "number": "7", "sha": head, "check_runs": runs}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	in := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: window.Repos, heldDurable: heldDurable{tuning: tuningFor(t)}}
	settlement := &contracts.Envelope{SourceEventID: "legacy-check-700", Payload: string(raw)}
	since := journalLastID(t, ctx, pool)
	cieventstest.ActivateLongAgo(t, pool)
	if _, err := in.route(ctx, nil, settlement); err != nil {
		t.Fatal(err)
	}
	if got := journalRowsSince(t, ctx, pool, since); got != "" {
		t.Fatalf("the listener's settlement journalled %q, want no row", got)
	}
	// kept for one release: ci-polling-loops
	if got, want := legacyWindowChecks(t, ctx, pool), "#7 "+head+" runs="+legacyWindowRunRefs(runs)+" apps=[] failed=[] statuses=[]"; got != want {
		t.Fatalf("the listener's settlement left the view the release before reads as:\n%s\nwant\n%s", got, want)
	}
	after := windowLanePosition(t, ctx, pool)
	lane := windowLaneRun{repo: repo, sha: head, name: "lint", id: 701, app: 15368, status: "completed", conclusion: "success"}
	message := windowLaneCompletedAt(t, windowLaneEnvelope(t, lane, "event-check-701"), "2026-01-01T00:18:00Z")
	applyWindowLane(t, ctx, pool, window, repo, head, after, message)
	if want := repo + " #7 check_run head=" + head + " github:701 at=2026-01-01T00:18:00Z"; journalRowsSince(t, ctx, pool, since) != want {
		t.Fatalf("the CI intake did not journal its run: want %q", want)
	}
}
