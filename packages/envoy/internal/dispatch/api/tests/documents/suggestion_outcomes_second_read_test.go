//go:build testhooks

package documents_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A second read of the same events writes the same outcomes as the first: the load test raises
// the sweep's owed work by moving its cursor back over events it has judged (loadtest's
// raiseSuggestionSweep), which holds only because each rule settles a suggestion still pending.
// Four suggestions of alice's, each from its own source issue to its own target, are judged by one
// read of the events after the cursor: one acted on by a direct update of its target, one cited
// from its source, one overridden by further work on its source, and one left pending by bob's
// message on its target. The cursor then moves back to where it stood before those events, and a
// second read leaves every suggestion of the database as the first read left it, its outcome, its
// detail and the moment it was judged.
func TestASecondReadOfTheSameEventsWritesTheSameOutcomes(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	srv := testserver.DirectServer(deps)
	apitest.CreateSuggestionProject(t, handler, "OAGAIN")
	alice := model.Actor{Kind: "user", ID: "alice"}
	type fixture struct {
		source, target, outcome, detail string
	}
	cases := map[string]*fixture{
		"updated":    {outcome: "acted_on", detail: "the suggested issue was updated directly"},
		"cited":      {outcome: "acted_on", detail: "cited from a message on the source"},
		"overridden": {outcome: "overridden", detail: "further activity on the source did not address the suggestion"},
		"pending":    {outcome: "ignored"},
	}
	for name, c := range cases {
		c.target = apitest.CreateOutcomeIssue(t, handler, "OAGAIN", "Target of the "+name+" suggestion")
		c.source = apitest.CreateOutcomeIssue(t, handler, "OAGAIN", "Source of the "+name+" suggestion")
	}
	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("the sweep's first pass: %v", err)
	}
	start := outcomeCursor(t, database)
	if start == nil {
		t.Fatal("the sweep's first pass left its cursor null")
	}
	for _, c := range cases {
		seedOutcomeSuggestion(t, database, c.source, c.target, alice)
	}
	postOutcomeMessage(t, handler, cases["updated"].target, "alice", "Adding the new detail here instead.")
	postOutcomeMessage(t, handler, cases["cited"].source, "alice", "Closing in favour of dispatch://"+cases["cited"].target)
	postOutcomeMessage(t, handler, cases["overridden"].source, "alice", "Carrying on with this one.")
	postOutcomeMessage(t, handler, cases["pending"].target, "bob", "A note from someone else.")

	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("the first read: %v", err)
	}
	first := readEveryOutcome(t, srv)
	for name, c := range cases {
		row := testserver.ReadSuggestionOutcome(t, srv, c.source, c.target)
		if row.Outcome != c.outcome || row.Detail != c.detail {
			t.Fatalf("the first read judged the %s suggestion %+v, want %s with %q", name, row, c.outcome, c.detail)
		}
	}

	if _, err := database.Pool.Exec(context.Background(), `update suggestion_outcome_cursor set event_id = $1`, *start); err != nil {
		t.Fatalf("move the cursor back to event %d: %v", *start, err)
	}
	if err := sweepSuggestionOutcomes(t, srv); err != nil {
		t.Fatalf("the second read: %v", err)
	}
	second := readEveryOutcome(t, srv)
	for id, judged := range first {
		if again := second[id]; again != judged {
			t.Errorf("the second read of the same events rewrote suggestion %s: %s, after the first %s", id, again, judged)
		}
	}
	if len(second) != len(first) {
		t.Errorf("the database holds %d suggestions after the second read, %d after the first", len(second), len(first))
	}
	if cursor, last := outcomeCursor(t, database), apitest.LastEventID(t, database); cursor == nil || *cursor != last {
		t.Errorf("the second read left the cursor at %v, want the last event id %d", cursor, last)
	}
}

func readEveryOutcome(t *testing.T, srv *api.ServerForTest) map[string]string {
	t.Helper()
	rows, err := api.ServerDepsForTest(srv).Store.Pool.Query(context.Background(), `select id::text, outcome, coalesce(outcome_detail, ''), outcome_at from write_suggestions`)
	if err != nil {
		t.Fatalf("read the suggestions' outcomes: %v", err)
	}
	defer rows.Close()
	outcomes := map[string]string{}
	for rows.Next() {
		var id, outcome, detail string
		var at *time.Time
		if err := rows.Scan(&id, &outcome, &detail, &at); err != nil {
			t.Fatalf("read a suggestion's outcome: %v", err)
		}
		judged := "never"
		if at != nil {
			judged = at.UTC().Format(time.RFC3339Nano)
		}
		outcomes[id] = fmt.Sprintf("%s (%q) judged %s", outcome, detail, judged)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the suggestions' outcomes: %v", err)
	}
	return outcomes
}
