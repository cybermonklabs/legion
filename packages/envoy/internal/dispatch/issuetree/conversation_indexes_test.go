//go:build testhooks

package issuetree

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheConversationOfAnIssueKeepsItsIndexesUnderRowPolicies reads the conversation of an issue, and its supersessions, as the
// tables' owner and as the role of requests, which the row policies hold. Both get the same answer, and no statement of the
// second reads a table whole, or without a column, that the owner's plan searches by.
func TestTheConversationOfAnIssueKeepsItsIndexesUnderRowPolicies(t *testing.T) {
	t.Parallel()
	const ask, branchMark, answerMark = "a0000000-0000-4000-8000-000000000001", "5e000000-0000-4000-8000-000000000001", "5e000000-0000-4000-8000-000000000002"
	database := storetest.Open(t)
	ctx := t.Context()
	var ids map[string]string
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		ids = seedRankedConversation(t, ctx, tx)
		for _, seed := range []struct {
			sql  string
			args []any
		}{
			{`insert into asks (id, issue_key, author, question, created_at) values ($1, $2, $3::jsonb, 'Which way?', timestamptz '2026-12-01 10:00:00+00')`,
				[]any{ask, conversationScaleIssue, conversationScaleAgent}},
			{`insert into comments (issue_key, author, body, created_at, ask_id) values ($1, $2::jsonb, 'This way.', timestamptz '2026-12-01 11:00:00+00', $3)`,
				[]any{conversationScaleIssue, conversationScalePerson, ask}},
			{`insert into comments (issue_key, author, body, created_at, reply_to) values ($1, $2::jsonb, 'A reply.', timestamptz '2026-12-01 11:00:00+00', $3)`,
				[]any{conversationScaleIssue, conversationScaleAgent, ids["post"]}},
			{`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
				select $1, id, $1, 'project', 'settled', '{}', now(), $2::jsonb, 0, 'CONV' from unnest($3::text[]) id`,
				[]any{graphstore.KindSupersession, conversationScaleAgent, []string{branchMark, answerMark}}},
			{`insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				select from_kind, from_id, kind, to_kind, to_id, statement_timestamp(), $1::jsonb, 0, true from (values
					(1, 'ask', $2::text, 'part_of', 'issue', $3::text), (2, 'ask', $2, $4::text, 'value', '2026-12-01T10:30:00Z'),
					(3, $5::text, $6::text, 'of_issue', 'issue', $3), (4, $5, $6, 'part_of', 'comment', $7::text),
					(5, $5, $8::text, 'of_issue', 'issue', $3), (6, $5, $8, 'part_of', 'ask', $2), (7, $5, $8, $9::text, 'value', $10::text))
					as seed (place, from_kind, from_id, kind, to_kind, to_id) order by place`,
				[]any{conversationScaleAgent, ask, conversationScaleIssue, graphstore.TupleAnsweredAt, graphstore.KindSupersession, branchMark, ids["post"],
					answerMark, graphstore.AttributeOf, graphstore.OfAnswer}},
		} {
			if _, err := tx.Exec(ctx, seed.sql, seed.args...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database)
	judged, sent := storetest.WithOwnRequestStatements(ctx)
	viewer := model.Viewer{Person: "alice@example.com", Sees: []string{"CONV"}, Open: true}
	read := func(ctx context.Context, q *store.Pool) ConversationPage {
		page, err := NewStoreSource(q, conversationScaleIssue, model.Actor{Kind: "user", ID: "alice"}, viewer).Conversation(ctx, nil, 50, keepConversationText)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	want := read(ctx, database.Pool)
	if len(want.Nodes) < len(ids) {
		t.Fatalf("the owner reads %d nodes, want at least the %d posts", len(want.Nodes), len(ids))
	}
	got := read(store.WithViewer(judged, store.Viewer{Person: viewer.Person, Sees: viewer.Sees, Open: viewer.Open}), request.Pool)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("as the role of requests the conversation is %+v, want the owner's, %+v", got, want)
	}
	for _, fault := range sent.LostIndexes(t) {
		if fault.Function == "" && fault.SQL != "begin" && fault.SQL != "commit" {
			t.Error(fault)
		}
	}
}
