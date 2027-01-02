//go:build testhooks

package closes_test

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestClosingAndReopeningAnswerTheSequenceTheWritePhaseCommitted(t *testing.T) {
	t.Parallel()
	f := testserver.NewCloseAsksFixtureSettlingAfter(t, time.Hour)
	for _, move := range []struct {
		name      string
		status    string
		eventType string
		askEvent  string
	}{
		{name: "the close", status: "done", eventType: "issue.closed", askEvent: "ask.resolved"},
		{name: "the reopen", status: "todo", eventType: "issue.updated", askEvent: "ask.opened"},
	} {
		before := apitest.ReadIssueDetail(t, f.Handler, f.Issue)
		patched := apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+f.Issue, map[string]any{
			"status": move.status,
		}, "alice")
		if patched.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", move.name, patched.Code, patched.Body.String())
		}
		response := apitest.DecodeBody[model.Issue](t, patched)
		event := latestIssueEvent(t, f.Database, f.Issue, move.eventType)
		if moved := eventsWithin(t, f.Database, f.Issue, move.askEvent, before.LastSeq, event.seq); moved != len(f.Open()) {
			t.Fatalf("%s appended %d %s events before its own, want %d, one for each ask that it moved", move.name, moved, move.askEvent, len(f.Open()))
		}
		detail := apitest.ReadIssueDetail(t, f.Handler, f.Issue)
		if response.LastSeq != event.seq || event.payloadLastSeq != event.seq || detail.LastSeq != event.seq {
			t.Fatalf("%s answered last_seq %d and stored %s at seq %d with payload last_seq %d, and a read of the issue answers %d: want all four at %d, the sequence the write phase committed",
				move.name, response.LastSeq, move.eventType, event.seq, event.payloadLastSeq, detail.LastSeq, event.seq)
		}
		if err := f.Documents.SettleIssueDocuments(context.Background(), f.Issue); err != nil {
			t.Fatalf("%s: settle the issue's documents: %v", move.name, err)
		}
	}
}

func TestCloseAndReopenAdviceDescribeTheAsksThePatchLeaves(t *testing.T) {
	t.Parallel()
	f := newCloseAsksFixture(t)
	closed := apitest.SessionRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+f.Issue, map[string]any{
		"status": "done", "actor": apitest.SessionActor(),
	})
	advice := testserver.AdviceFromResponse(t, closed.Code, closed.Body.String())
	if len(advice.YourOpenAsks) != 0 || advice.YourOpenAsks == nil {
		t.Fatalf("the close answered your_open_asks %#v, want []: it withdrew every open ask of the issue", advice.YourOpenAsks)
	}
	reopened := apitest.SessionRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+f.Issue, map[string]any{
		"status": "todo", "actor": apitest.SessionActor(),
	})
	advice = testserver.AdviceFromResponse(t, reopened.Code, reopened.Body.String())
	want := []apitest.TestAdviceAsk{
		{ID: f.ApprovalAsk, Question: "Approve spec.md (version 1)?"},
		{ID: f.PersonAsk, Question: "Which region?"},
	}
	if !reflect.DeepEqual(advice.YourOpenAsks, want) {
		t.Fatalf("the reopen answered your_open_asks %#v, want the two oldest asks it restored for the reopening session, %#v", advice.YourOpenAsks, want)
	}
}

type issueEventRow struct {
	seq            int
	payloadLastSeq int
}

func latestIssueEvent(t *testing.T, database *store.Store, issue, eventType string) issueEventRow {
	t.Helper()
	var row issueEventRow
	if err := database.Pool.QueryRow(context.Background(), `
		select seq, (payload->>'last_seq')::int from events
		where issue_key = $1 and type = $2 order by seq desc limit 1
	`, issue, eventType).Scan(&row.seq, &row.payloadLastSeq); err != nil {
		t.Fatalf("read the latest %s of %s: %v", eventType, issue, err)
	}
	return row
}

func eventsWithin(t *testing.T, database *store.Store, issue, eventType string, after, through int) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events
		where issue_key = $1 and type = $2 and seq > $3 and seq <= $4
	`, issue, eventType, after, through).Scan(&count); err != nil {
		t.Fatalf("count the %s events of %s: %v", eventType, issue, err)
	}
	return count
}
