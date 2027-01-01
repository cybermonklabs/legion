package cievents

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord/cirecordtest"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// Dispatch's record and the listener's (#6932's cistore.SuiteFacts) keep the same facts of a suite's
// workflow run from the same workflow_run deliveries, whatever order they arrive in: the workflow
// file cut to 1,000 bytes on a UTF-8 boundary, the event, the run's id, and each attempt with the
// first start any delivery gave it: attempt 1's completion, delivered first, gives the start its
// later requested delivery does not move, as the listener's suite facts keep it. Mutant: the first
// start overwritten in Dispatch's handler (attempt 1 reads the requested delivery's start; fails).
func TestTheSuiteFactsEqualTheListenersRecordForTheSameDeliveries(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	listener, err := cirecordtest.Open(ctx, envoybustest.Fixture(conn), logging.New("listener"), cirecordtest.WithReplicas(1), cirecordtest.WithTTL(time.Hour), cirecordtest.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("open the listener's CI store: %v", err)
	}
	t.Cleanup(listener.StopWatch)
	if err := listener.WaitForCacheReady(testnats.Context(t)); err != nil {
		t.Fatalf("the listener's CI cache is not ready: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := cirecord.OpenReader(ctx, conn, js)
	if err != nil {
		t.Fatalf("open a reader of the CI record bucket: %v", err)
	}

	const number, suiteID, runID = "42", int64(7100), int64(9100)
	sha := strings.Repeat("e", 40)
	owner, repo, _ := strings.Cut(testRepo, "/")
	if _, err := listener.Record(ctx, contracts.CIObservation{
		Owner: owner, Repo: repo, Number: number, SHA: sha, AppID: contracts.GithubActionsAppID, CheckName: "build",
		CheckRunID: 71001, SuiteID: strconv.FormatInt(suiteID, 10), URL: "https://example.invalid/runs/71001",
		Status: "completed", Conclusion: "success", ObservedAt: stamp(50).Format(time.RFC3339),
		StartedAt: stamp(20).Format(time.RFC3339), CompletedAt: stamp(50).Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("record the listener's run: %v", err)
	}

	long := ".github/workflows/" + strings.Repeat("a", 981) + "é.yaml"
	attempt := func(n int, started time.Time, status string) []byte {
		a := newTestAttempt(runID, n, suiteID, sha, started)
		a.path, a.status, a.updated = long, status, started.Add(time.Duration(len(status))*time.Second)
		if status != "completed" {
			a.conclusion = nil
		}
		run := a.object(t)
		run["pull_requests"] = []any{map[string]any{"number": 42, "head": map[string]any{"sha": sha}}}
		return mustJSON(t, map[string]any{"action": status, "workflow_run": run, "repository": testRepository("main")})
	}
	bodies := [][]byte{
		attempt(2, stamp(200), "requested"),
		attempt(1, stamp(15), "completed"),
		attempt(1, stamp(10), "requested"),
		attempt(2, stamp(230), "in_progress"),
	}
	var seq sequence
	for _, body := range bodies {
		applyEach(t, pool, deliveryOf(t, contracts.GithubWorkflowRun, body, seq.take()))
		decoded := map[string]any{}
		if err := json.Unmarshal(body, &decoded); err != nil {
			t.Fatal(err)
		}
		observations := contracts.GithubSuiteEventObservations(contracts.GithubWorkflowRun, decoded)
		if len(observations) != 1 {
			t.Fatalf("the delivery maps to %d listener observations, want 1", len(observations))
		}
		if _, err := listener.RecordSuiteEvent(ctx, observations[0]); err != nil {
			t.Fatalf("fold the delivery into the listener's record: %v", err)
		}
	}
	applyEach(t, pool, runDelivery(t, 71001, suiteID, sha, "build", stamp(20), stamp(50), seq.take()),
		newTestSuite(suiteID, sha, 1, stamp(240)).delivery(t, seq.take()))

	listened := testwait.Until(t, "the listener's record to hold both attempts", func() (cirecord.SuiteFacts, bool) {
		state, ok, err := reader.Head(ctx, owner, repo, number, sha)
		facts := state.SuiteFacts[strconv.FormatInt(suiteID, 10)]
		return facts, err == nil && ok && len(facts.Attempts) == 2
	})
	workflow := mustSuite(t, readHead(t, pool, testRepo, sha), suiteID).Workflow
	if workflow == nil {
		t.Fatal("Dispatch's record holds no workflow facts of the suite")
	}
	ours := fmt.Sprintf("path %q event %s run %d", workflow.Path, workflow.Event, workflow.RunID)
	theirs := fmt.Sprintf("path %q event %s run %s", listened.Path, listened.Event, listened.RunID)
	for _, a := range workflow.Attempts {
		ours += fmt.Sprintf(" attempt %d from %s", a.Number, a.StartedAt.UTC().Format(time.RFC3339))
	}
	for _, a := range listened.Attempts {
		theirs += fmt.Sprintf(" attempt %d from %s", a.Number, a.StartedAt)
	}
	if ours != theirs {
		t.Errorf("the two records' facts of the suite differ:\nDispatch: %s\nlistener: %s", ours, theirs)
	}
	if want := fmt.Sprintf("path %q event pull_request run %d attempt 1 from %s attempt 2 from %s", long[:999], runID,
		stamp(15).Format(time.RFC3339), stamp(200).Format(time.RFC3339)); ours != want {
		t.Errorf("Dispatch's facts of the suite = %s, want %s", ours, want)
	}
}
