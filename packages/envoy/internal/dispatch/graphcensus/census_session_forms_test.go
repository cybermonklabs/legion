package graphcensus

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The outbox's fallback pass writes the node of the session each copy it published reached
// (outbox's nodeOfSubject, fallbackDelivered), and the census holds every such row to that node
// (recordedSessions): the two read every form of a recorded destination alike. A comment's copies
// are held as fallback rows on a session's own subject, on Dispatch's form with no project and
// under a project, on the project form and the project-less form of an agent subject
// (contracts.AgentSubject), and on a task subagent's address, and the real outbox publishes them.
// The store then holds the node of exactly the session each names - the session itself on its own
// subject and on Dispatch's form, and the name after contracts.AgentTopicPrefix on the others, as
// before Dispatch's form - and the session census reads no difference.
func TestTheSessionCensusReadsEachPublishedCopyAsTheOutboxNodesIt(t *testing.T) {
	ctx := context.Background()
	writes := newAddressingWrites(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	writes.createIssue(t, "CENS-1", 1, "U", alice)
	var commentID string
	created := writes.write(t, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		author, err := json.Marshal(alice)
		if err != nil {
			return model.Event{}, err
		}
		comment := model.Comment{IssueKey: new("CENS-1"), Author: alice, Body: "A word for each form."}
		if err := tx.QueryRow(ctx, `
			insert into comments (issue_key, author, body) values ($1, $2, $3) returning id::text, created_at
		`, comment.IssueKey, author, comment.Body).Scan(&comment.ID, &comment.CreatedAt); err != nil {
			return model.Event{}, err
		}
		commentID = comment.ID
		comment.Mentions, comment.Deliveries = []model.Mention{}, []model.CommentDelivery{}
		return model.Event{IssueKey: new("CENS-1"), Type: "comment.created", Actor: alice, Payload: model.CommentEventPayload{Comment: comment}}, nil
	})
	form := func(project, session string) string {
		subject, err := native.DispatchAgentSubject(project, session)
		if err != nil {
			t.Fatalf("build Dispatch's form of %s under %s: %v", session, project, err)
		}
		return subject
	}
	subagent := contracts.TaskSubagentPrefix + "czE~task1"
	copies := []struct{ destination, session, node string }{
		{contracts.LegacyAgentSubject("ses_census_own"), "ses_census_own", "ses_census_own"},
		{form(contracts.NoProject, "ses_census_form"), "ses_census_form", "ses_census_form"},
		{form("CENS", "ses_census_form_in_a_project"), "ses_census_form_in_a_project", "ses_census_form_in_a_project"},
		{contracts.AgentSubject("CENS", "ses_census_project"), "ses_census_project", "CENS.ses_census_project"},
		{contracts.AgentSubject(contracts.NoProject, "ses_census_no_project"), "ses_census_no_project", "_.ses_census_no_project"},
		{contracts.LegacyAgentSubject(subagent), subagent, subagent},
	}
	var want []string
	for _, held := range copies {
		if _, err := writes.database.Pool.Exec(ctx, `
			insert into comment_fallback_copies (comment_id, destination, event_id, session_id) values ($1, $2, $3, $4)
		`, commentID, held.destination, created.ID, held.session); err != nil {
			t.Fatalf("hold the copy on %s: %v", held.destination, err)
		}
		want = append(want, held.node)
	}
	runTheOutbox(t, writes.database, "publish the held copies",
		`select count(*) = 6 from comment_fallback_copies where published and settled_at is not null`)

	rows, err := writes.database.Pool.Query(ctx, `select id from graph_nodes where kind = $1 order by id`, graphstore.KindSession)
	if err != nil {
		t.Fatalf("read the session nodes: %v", err)
	}
	nodes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the session nodes: %v", err)
	}
	slices.Sort(want)
	slices.Sort(nodes)
	if !slices.Equal(nodes, want) {
		t.Errorf("the outbox wrote the session nodes %v, want %v", nodes, want)
	}
	sessions := censusKind(t, storeCensusOf(t, writes.database), graphstore.KindSession)
	if sessions.RowDifferences != 0 || sessions.NodeDifferences != 0 || sessions.Rows != int64(len(want)) {
		t.Errorf("the session census reads %d row and %d node difference(s) over %d row(s), want none over %d: %+v %+v",
			sessions.RowDifferences, sessions.NodeDifferences, sessions.Rows, len(want), sessions.ReportedRows, sessions.ReportedNodes)
	}
}
