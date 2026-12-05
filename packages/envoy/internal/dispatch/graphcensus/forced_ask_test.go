package graphcensus

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheGraphCensusReadsAForcedOpeningsAskID: both EventsOweObjectPass (object_pass_owed.go) and
// BackfillAsks (backfill_asks.go) read the ask id from a forced ask.opened event exactly as from
// an ordinary opening, owing the pass until backfilled and recording the opening event's id as
// source_event on the ask's backfilled facts.
func TestTheGraphCensusReadsAForcedOpeningsAskID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	executeStatements(t, database, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`)
	if _, err := BackfillAsks(ctx, database); err != nil {
		t.Fatalf("seed baseline nodes: %v", err)
	}

	insertOpening := func(seq int, forced *model.ForcedAsk) (string, int64) {
		t.Helper()
		var askID string
		if err := database.Pool.QueryRow(ctx, `
			insert into asks (issue_key, author, question)
			values ('CORE-1', '{"kind":"session","id":"session-1"}', 'Which queue?')
			returning id::text
		`).Scan(&askID); err != nil {
			t.Fatalf("insert ask: %v", err)
		}
		payload := model.NewAskEventPayload(model.Ask{
			ID:       askID,
			IssueKey: new("CORE-1"),
			Kind:     "question",
			Author:   model.Actor{Kind: "session", ID: "session-1"},
			Question: "Which queue?",
			State:    "open",
		}, model.ReferenceChanges{})
		payload.Forced = forced
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("encode ask.opened payload: %v", err)
		}
		var eventID int64
		if err := database.Pool.QueryRow(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify)
			values ('CORE-1', $1, 'ask.opened', '{"kind":"session","id":"session-1"}', $2, false)
			returning id
		`, seq, encoded).Scan(&eventID); err != nil {
			t.Fatalf("insert ask.opened event: %v", err)
		}
		return askID, eventID
	}

	ordinaryAsk, ordinaryEvent := insertOpening(1, nil)
	forcedAsk, forcedEvent := insertOpening(2, &model.ForcedAsk{Past: []model.ForcedMatch{
		{Kind: "ask", Ref: "dispatch://CORE-1/ask/" + ordinaryAsk},
		{Kind: "decision", Ref: "dispatch://CORE-1/artifact/decisions-md@v1", Heading: "Queue", Occurrence: 0},
	}})

	for _, tc := range []struct {
		name  string
		after int64
		id    int64
	}{
		{"ordinary opening", ordinaryEvent - 1, ordinaryEvent},
		{"forced opening", forcedEvent - 1, forcedEvent},
	} {
		owed, err := EventsOweObjectPass(ctx, database.Pool, tc.after, tc.id)
		if err != nil {
			t.Fatalf("EventsOweObjectPass(%s): %v", tc.name, err)
		}
		if !owed {
			t.Fatalf("EventsOweObjectPass(%s) = false before backfill, want true", tc.name)
		}
	}

	if _, err := BackfillAsks(ctx, database); err != nil {
		t.Fatalf("BackfillAsks: %v", err)
	}

	type tupleSummary struct {
		kind, toKind, toID string
		fromOpeningEvent   bool
	}
	readTuples := func(askID string, openingEvent int64) []tupleSummary {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select kind, to_kind, to_id, source_event
			  from graph_tuples
			 where from_kind = 'ask' and from_id = $1
			 order by kind, to_kind, to_id
		`, askID)
		if err != nil {
			t.Fatalf("read tuples of ask %s: %v", askID, err)
		}
		defer rows.Close()
		var out []tupleSummary
		openingCited := 0
		for rows.Next() {
			var kind, toKind, toID string
			var sourceEvent int64
			if err := rows.Scan(&kind, &toKind, &toID, &sourceEvent); err != nil {
				t.Fatalf("scan tuple of ask %s: %v", askID, err)
			}
			if sourceEvent == openingEvent {
				openingCited++
			}
			out = append(out, tupleSummary{
				kind: kind, toKind: toKind, toID: toID,
				fromOpeningEvent: sourceEvent == openingEvent,
			})
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate tuples of ask %s: %v", askID, err)
		}
		if openingCited == 0 {
			t.Fatalf("ask %s has no tuple citing its opening event %d: %+v", askID, openingEvent, out)
		}
		return out
	}

	ordinaryTuples := readTuples(ordinaryAsk, ordinaryEvent)
	forcedTuples := readTuples(forcedAsk, forcedEvent)
	if !reflect.DeepEqual(forcedTuples, ordinaryTuples) {
		t.Fatalf("forced ask tuples = %+v, want ordinary %+v", forcedTuples, ordinaryTuples)
	}

	for _, tc := range []struct {
		name  string
		after int64
		id    int64
	}{
		{"ordinary opening", ordinaryEvent - 1, ordinaryEvent},
		{"forced opening", forcedEvent - 1, forcedEvent},
	} {
		owed, err := EventsOweObjectPass(ctx, database.Pool, tc.after, tc.id)
		if err != nil {
			t.Fatalf("EventsOweObjectPass(%s) after backfill: %v", tc.name, err)
		}
		if owed {
			t.Fatalf("EventsOweObjectPass(%s) = true after backfill, want false", tc.name)
		}
	}
}
