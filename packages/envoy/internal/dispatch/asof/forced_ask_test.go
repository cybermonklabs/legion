package asof_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheAsksShadowReadsAForcedOpeningAsAnOrdinaryOne: the asks shadow, ask_followers shadow, and
// AsksWordingUnknownStatement derive the exact same ask state, wording, search vector and follower
// from an ask.opened carrying forced as from the same opening without forced.
func TestTheAsksShadowReadsAForcedOpeningAsAnOrdinaryOne(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := context.Background()
	t0 := when(t, "2026-11-10T10:00:00Z")
	t1 := when(t, "2026-11-10T10:05:00Z")
	cut := atCut(t, "2026-11-10T10:10:00Z")

	w.exec(`insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice')`)
	w.exec(`insert into issues (key, project_key, number, title, status, rank, created_by, created_at)
		values ('ACME-1', 'ACME', 1, 'Shadow forced asks', 'in_progress', 'm', $1, $2)`, w.encode(alice), t0)

	asker := sessionActor("session-asker")
	question := "Should the worker drain before rolling?"
	options := []model.AskOption{
		{Label: "Drain", Description: "Finish in-flight jobs."},
		{Label: "Stop", Description: "Abort immediately."},
	}
	insertAsk := func(forced *model.ForcedAsk) string {
		id := uuid.NewString()
		w.exec(`insert into asks (id, issue_key, author, question, options, multiple, urgency, state, kind, created_at)
			values ($1::uuid, 'ACME-1', $2, $3, $4, false, 'high', 'open', 'question', $5)`,
			id, w.encode(asker), question, w.encode(options), t1)
		payload := model.NewAskEventPayload(model.Ask{
			ID:       id,
			IssueKey: new("ACME-1"),
			Author:   asker,
			Kind:     "question",
			Question: question,
			Options:  options,
			Multiple: false,
			Urgency:  "high",
			State:    "open",
		}, model.ReferenceChanges{})
		payload.Forced = forced
		w.event(issueOwned("ACME-1"), "ask.opened", asker, payload, t1)
		return id
	}

	ordinaryID := insertAsk(nil)
	forcedPastID := insertAsk(&model.ForcedAsk{Past: []model.ForcedMatch{
		{Kind: "ask", Ref: "dispatch://ACME-1/ask/" + ordinaryID},
		{Kind: "decision", Ref: "dispatch://ACME-1/artifact/decisions-md@v1", Heading: "Drain policy", Occurrence: 0},
	}})
	forcedNotMadeID := insertAsk(&model.ForcedAsk{Past: []model.ForcedMatch{}, NotMade: true})

	for _, tc := range []struct {
		name string
		id   string
	}{
		{"forced past matches", forcedPastID},
		{"forced not made", forcedNotMadeID},
	} {
		var equal bool
		if err := w.database.Pool.QueryRow(cut, `
			select (f.issue_key, f.author, f.question, f.options, f.multiple, f.urgency, f.anchor,
			        f.state, f.answer, f.created_at, f.resolution, f.artifact_id, f.edited_at,
			        f.kind, f.approval, f.block_id, f.block_artifact_id, f.search,
			        f.handed_back_reply_id, f.asked_of, f.asked_of_by, f.asked_of_at,
			        f.node_kind, f.node_address)
			   is not distinct from
			       (p.issue_key, p.author, p.question, p.options, p.multiple, p.urgency, p.anchor,
			        p.state, p.answer, p.created_at, p.resolution, p.artifact_id, p.edited_at,
			        p.kind, p.approval, p.block_id, p.block_artifact_id, p.search,
			        p.handed_back_reply_id, p.asked_of, p.asked_of_by, p.asked_of_at,
			        p.node_kind, p.node_address)
			from asks f
			join asks p on p.id = $1::uuid
			where f.id = $2::uuid
		`, ordinaryID, tc.id).Scan(&equal); err != nil {
			t.Fatalf("compare %s asks shadow against ordinary: %v", tc.name, err)
		}
		if !equal {
			t.Fatalf("%s asks shadow row differs from the ordinary opening's shadow row", tc.name)
		}

		var sameFollowers bool
		if err := w.database.Pool.QueryRow(cut, `
			select (select array_agg(session_id order by session_id) from ask_followers where ask_id = $1::uuid)
			   is not distinct from
			       (select array_agg(session_id order by session_id) from ask_followers where ask_id = $2::uuid)
		`, ordinaryID, tc.id).Scan(&sameFollowers); err != nil {
			t.Fatalf("compare %s ask_followers shadow against ordinary: %v", tc.name, err)
		}
		if !sameFollowers {
			t.Fatalf("%s ask_followers shadow differs from the ordinary opening's", tc.name)
		}
	}

	rows, err := w.database.Pool.Query(ctx, asof.AsksWordingUnknownStatement,
		[]string{ordinaryID, forcedPastID, forcedNotMadeID}, when(t, "2026-11-10T10:10:00Z"))
	if err != nil {
		t.Fatalf("run AsksWordingUnknownStatement: %v", err)
	}
	defer rows.Close()
	if rows.Next() {
		var unknownID string
		_ = rows.Scan(&unknownID)
		t.Fatalf("AsksWordingUnknownStatement marked ask %s as wording-unknown, want none", unknownID)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read AsksWordingUnknownStatement: %v", err)
	}
}
