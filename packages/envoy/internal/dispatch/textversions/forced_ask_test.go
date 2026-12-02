package textversions

import (
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// TestAForcedAsksOpeningBuildsTheHistoryOfAnOrdinaryOne: an ask.opened carrying forced builds the
// exact same keyword history version and search vector as the same opening without forced.
func TestAForcedAsksOpeningBuildsTheHistoryOfAnOrdinaryOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()

	issueKey := textversionstest.Issue
	question := "Should the worker drain before rolling?"
	options := []model.AskOption{
		{Label: "Drain first", Description: "Finish in-flight jobs before stopping."},
		{Label: "Stop now", Description: "Abort in-flight jobs and requeue."},
	}
	actor := model.Actor{Kind: "session", ID: "session-forced"}

	makeOpening := func(askID string, forced *model.ForcedAsk) model.Event {
		payload := model.NewAskEventPayload(model.Ask{
			ID:       askID,
			IssueKey: &issueKey,
			Kind:     "question",
			Author:   actor,
			Question: question,
			Options:  options,
			State:    "open",
		}, model.ReferenceChanges{})
		payload.Forced = forced
		return model.Event{
			IssueKey: &issueKey,
			Type:     "ask.opened",
			Actor:    actor,
			Payload:  payload,
		}
	}

	ordinaryID := uuid.NewString()
	forcedPastID := uuid.NewString()
	forcedNotMadeID := uuid.NewString()

	written := textversionstest.CommitEvents(t, database, broker,
		makeOpening(ordinaryID, nil),
		makeOpening(forcedPastID, &model.ForcedAsk{Past: []model.ForcedMatch{
			{Kind: "ask", Ref: "dispatch://" + issueKey + "/ask/" + ordinaryID},
			{Kind: "decision", Ref: "dispatch://" + issueKey + "/artifact/decisions-md@v1", Heading: "Drain policy", Occurrence: 0},
		}}),
		makeOpening(forcedNotMadeID, &model.ForcedAsk{Past: []model.ForcedMatch{}, NotMade: true}),
	)

	var logs logtest.Buffer
	got := decideAndWrite(t, database, &logs, readLoggedEvents(t, database, written[0], written[1], written[2]))
	if logs.Len() != 0 || got.Cut != 0 {
		t.Fatalf("unexpected warnings or cuts: cut=%d logs=%q", got.Cut, logs.String())
	}

	plain := startedBy(t, got, written[0])
	for _, tc := range []struct {
		name    string
		askID   string
		eventID int64
	}{
		{"forced past matches", forcedPastID, written[1]},
		{"forced not made", forcedNotMadeID, written[2]},
	} {
		v := startedBy(t, got, tc.eventID)
		if v.Kind != plain.Kind || v.ProjectKey != plain.ProjectKey || v.Body != plain.Body ||
			v.BodyFrom != plain.BodyFrom || v.BodyTruncated != plain.BodyTruncated {
			t.Fatalf("%s version = %+v, want ordinary version %+v", tc.name, v, plain)
		}
		if (v.IssueKey == nil) != (plain.IssueKey == nil) || (v.IssueKey != nil && *v.IssueKey != *plain.IssueKey) {
			t.Fatalf("%s issue_key = %v, want %v", tc.name, v.IssueKey, plain.IssueKey)
		}

		var sameBody, sameFrom, sameVector bool
		if err := database.Pool.QueryRow(ctx, `
			select f.body = p.body, f.body_from = p.body_from, f.search = p.search
			  from search_text_versions f
			  join search_text_versions p on p.kind = 'ask' and p.id = $1 and p.event_id = $2
			 where f.kind = 'ask' and f.id = $3 and f.event_id = $4
		`, ordinaryID, written[0], tc.askID, tc.eventID).Scan(&sameBody, &sameFrom, &sameVector); err != nil {
			t.Fatalf("compare %s row against ordinary row: %v", tc.name, err)
		}
		if !sameBody || !sameFrom || !sameVector {
			t.Fatalf("%s stored row differs from ordinary row (sameBody=%v sameFrom=%v sameVector=%v)",
				tc.name, sameBody, sameFrom, sameVector)
		}
	}
}
