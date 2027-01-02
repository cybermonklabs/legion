package graphcensus

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestDelegatedCommentOwnerCensus(t *testing.T) {
	writes := newAddressingWrites(t)
	writes.createIssue(t, "CENS-1", 1, "U", model.Actor{Kind: "user", ID: "alice"})
	owner := "Carol"
	for _, test := range []struct {
		name  string
		actor model.Actor
	}{
		{"delegated", model.Actor{Kind: "session", ID: "s-delegated", Proven: true, Owner: &owner,
			Act: &model.ActorAct{Session: "legion-daemon:CENS", SessionProven: true}}},
		{"proven owned session without act", model.Actor{Kind: "session", ID: "s-no-act", Proven: true, Owner: &owner}},
		{"proven owned session with unproven foreign act", model.Actor{Kind: "session", ID: "s-unproven-act", Proven: true, Owner: &owner,
			Act: &model.ActorAct{Session: "legion-daemon:CENS"}}},
		{"unproven", model.Actor{Kind: "session", ID: "s-unproven", Owner: &owner,
			Act: &model.ActorAct{Session: "legion-daemon:CENS", SessionProven: true}}},
		{"service", model.Actor{Kind: "session", ID: "s-service", Proven: true,
			Act: &model.ActorAct{Session: "legion-daemon:CENS", SessionProven: true}}},
		{"historical self act", model.Actor{Kind: "session", ID: "s-historical", Owner: &owner,
			Act: &model.ActorAct{Session: "s-historical"}}},
		{"historical person agent", model.Actor{Kind: "user", ID: "carol",
			Act: &model.ActorAct{Session: "s-person-agent"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			at := time.Now().UTC().Truncate(time.Microsecond)
			node, tuples := graphstore.CommentFacts(nil, uuid.NewString(), test.actor, at, graphstore.NoEvent, "", "", "CENS", nil)
			people, authored, _ := graphstore.AuthorFacts(graphstore.KindComment, node.ID, test.actor, at, graphstore.NoEvent)
			if err := pgx.BeginFunc(t.Context(), writes.database.Pool, func(tx pgx.Tx) error {
				if err := graphstore.Write(t.Context(), tx, append(people, node), append(tuples, authored...)); err != nil {
					return err
				}
				_, err := tx.Exec(t.Context(), `insert into comments (id, issue_key, author, body, created_at, node_kind, node_address)
					select n.id::uuid, 'CENS-1', n.made_by, 'Text only.', n.made_at, n.kind, n.id from graph_nodes n where n.kind = $1 and n.id = $2`, graphstore.KindComment, node.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
	var subjectAlias, daemonAlias, daemonAuthor, unprovedAlias bool
	if err := writes.database.Pool.QueryRow(t.Context(), `select
		exists(select 1 from graph_tuples where from_kind = 'session' and from_id = 's-delegated' and kind = 'alias_of' and to_id = 'carol' and asserted),
		exists(select 1 from graph_tuples where from_kind = 'session' and from_id = 'legion-daemon:CENS' and kind = 'alias_of' and asserted),
		exists(select 1 from graph_nodes where kind = 'session' and id = 'legion-daemon:CENS'),
		exists(select 1 from graph_tuples where from_kind = 'session' and from_id in ('s-no-act', 's-unproven-act') and kind = 'alias_of' and asserted)`).Scan(&subjectAlias, &daemonAlias, &daemonAuthor, &unprovedAlias); err != nil {
		t.Fatal(err)
	}
	if !subjectAlias || daemonAlias || daemonAuthor || unprovedAlias {
		t.Errorf("attribution: subject alias=%v daemon alias=%v daemon author=%v unproved alias=%v", subjectAlias, daemonAlias, daemonAuthor, unprovedAlias)
	}
	report := storeCensusOf(t, writes.database)
	if report.Differences() != 0 {
		t.Errorf("census differences = %d, want none", report.Differences())
	}
	if sessions := censusKind(t, report, graphstore.KindSession); sessions.Rows != 6 || sessions.Nodes != 6 {
		t.Errorf("session census = %+v, want the six session subjects without the daemon", sessions)
	}
}
