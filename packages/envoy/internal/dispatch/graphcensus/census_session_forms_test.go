package graphcensus

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// TestTheSessionCensusReadsEachPublishedCopyAsTheOutboxNodesIt holds the census's session rows to
// the nodes the outbox writes for the fallback copies it publishes: on a session's own topic, on
// Dispatch's form with no project and under keys of four, five and ten characters and one with a
// digit, and for a session with an equals sign, each a node; on a project's agent subject, which
// the outbox refuses, none. A copy on a malformed form is held published from the start, so the
// census reads it whatever the outbox would make of it, and it names no session.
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
	copies := []struct {
		destination, session, node string
		refused                    bool
	}{
		{destination: contracts.LegacyAgentSubject("ses_census_own"), session: "ses_census_own", node: "ses_census_own"},
		{destination: form(contracts.NoProject, "ses_census_form"), session: "ses_census_form", node: "ses_census_form"},
		{destination: form("CENS", "ses_census_form_in_a_project"), session: "ses_census_form_in_a_project", node: "ses_census_form_in_a_project"},
		{destination: form("INFRA", "ses_census_five"), session: "ses_census_five", node: "ses_census_five"},
		{destination: form("ABCDEFGHIJ", "ses_census_ten"), session: "ses_census_ten", node: "ses_census_ten"},
		{destination: form("C3NS", "ses_census_digit"), session: "ses_census_digit", node: "ses_census_digit"},
		{destination: form("CENS", "ses=census=eq"), session: "ses=census=eq", node: "ses=census=eq"},
		{destination: contracts.AgentSubject("CENS", "ses_census_project"), session: "ses_census_project", refused: true},
		{destination: contracts.AgentSubject(contracts.NoProject, "ses_census_no_project"), session: "ses_census_no_project", refused: true},
		{destination: contracts.LegacyAgentSubject(subagent), session: subagent, node: subagent},
		{destination: "notifications.dispatch.agent.cens.ses_bad_project", session: "ses_bad_project"},
		{destination: "notifications.dispatch.agent.C.ses_short_project", session: "ses_short_project"},
		{destination: "notifications.dispatch.agent.CENS.bad~session", session: "ses_bad_session"},
		{destination: "notifications.dispatch.agent.CENS." + strings.Repeat("s", native.NativeSessionIDMaxBytes+1), session: "ses_long_session"},
	}
	var want []string
	for _, held := range copies {
		malformed := held.node == "" && !held.refused
		if _, err := writes.database.Pool.Exec(ctx, `
			insert into comment_fallback_copies (comment_id, destination, event_id, session_id, settled_at, published)
			values ($1, $2, $3, $4, case when $5 then now() end, $5)
		`, commentID, held.destination, created.ID, held.session, malformed); err != nil {
			t.Fatalf("hold the copy on %s: %v", held.destination, err)
		}
		if held.node != "" {
			want = append(want, held.node)
		}
		if held.refused {
			continue
		}
		var parsed *string
		var reaches bool
		if err := writes.database.Pool.QueryRow(ctx,
			`select `+model.DispatchFormSessionSQL("$1::text")+`, `+reachesANode("$1::text"), held.destination).Scan(&parsed, &reaches); err != nil {
			t.Fatalf("read the stored destination %q: %v", held.destination, err)
		}
		if held.node == "" && (parsed != nil || reaches) {
			t.Errorf("malformed destination %q names session %v and reaches a node %t, want neither", held.destination, parsed, reaches)
		}
	}
	runTheOutbox(t, writes.database, "settle the held copies",
		`select bool_and(settled_at is not null) from comment_fallback_copies`)
	for _, held := range copies {
		if held.node == "" && !held.refused {
			continue
		}
		var published bool
		if err := writes.database.Pool.QueryRow(ctx,
			`select published from comment_fallback_copies where destination = $1`, held.destination).Scan(&published); err != nil {
			t.Fatalf("read the settled copy on %q: %v", held.destination, err)
		}
		if published == held.refused {
			t.Errorf("the copy on %q settled published %t, want %t", held.destination, published, !held.refused)
		}
	}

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
