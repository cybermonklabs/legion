package graphcensus

import (
	"encoding/json"
	"io"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

func TestDelegatedCommentOwnerCensusAndSizing(t *testing.T) {
	writes := newAddressingWrites(t)
	writes.createIssue(t, "CENS-1", 1, "U", model.Actor{Kind: "user", ID: "alice"})
	owner := "Carol"
	facts.LetRowsDiffer(t, writes.database.Pool)
	for _, test := range []struct {
		name    string
		actor   model.Actor
		aliases int
	}{
		{"delegated", model.Actor{Kind: "session", ID: "s-delegated", Proven: true, Owner: &owner,
			Act: &model.ActorAct{Session: "legion-daemon:CENS", SessionProven: true}}, 1},
		{"proven owned session without act", model.Actor{Kind: "session", ID: "s-no-act", Proven: true, Owner: &owner}, 0},
		{"proven owned session with unproven foreign act", model.Actor{Kind: "session", ID: "s-unproven-act", Proven: true, Owner: &owner,
			Act: &model.ActorAct{Session: "legion-daemon:CENS"}}, 0},
		{"unproven", model.Actor{Kind: "session", ID: "s-unproven", Owner: &owner,
			Act: &model.ActorAct{Session: "legion-daemon:CENS", SessionProven: true}}, 0},
		{"service", model.Actor{Kind: "session", ID: "s-service", Proven: true,
			Act: &model.ActorAct{Session: "legion-daemon:CENS", SessionProven: true}}, 0},
		{"historical self act", model.Actor{Kind: "session", ID: "s-historical", Owner: &owner,
			Act: &model.ActorAct{Session: "s-historical"}}, 1},
		{"historical person agent", model.Actor{Kind: "user", ID: "carol",
			Act: &model.ActorAct{Session: "s-person-agent"}}, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			encoded, err := json.Marshal(test.actor)
			if err != nil {
				t.Fatal(err)
			}
			var id string
			if err := writes.database.Pool.QueryRow(t.Context(), `insert into comments (issue_key, author, body) values ('CENS-1', $1, 'Text only.') returning id::text`, encoded).Scan(&id); err != nil {
				t.Fatal(err)
			}
			var aliases int
			if err := writes.database.Pool.QueryRow(t.Context(), sizingWritesWith+` select aliases from sized_comments where id = $1`, id).Scan(&aliases); err != nil {
				t.Fatal(err)
			}
			if aliases != test.aliases {
				t.Errorf("sizing owner aliases = %d, want %d", aliases, test.aliases)
			}
			var people int
			if err := writes.database.Pool.QueryRow(t.Context(), `select count(*) from (`+actorPeople("$1::jsonb")+`) people (login) where user_threads_login(login) = 'carol'`, encoded).Scan(&people); err != nil {
				t.Fatal(err)
			}
			wantPeople := test.aliases
			if people != wantPeople {
				t.Errorf("census owner people = %d, want %d", people, wantPeople)
			}
		})
	}
	if _, err := Backfill(t.Context(), writes.database, io.Discard); err != nil {
		t.Fatal(err)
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
		t.Errorf("backfilled attribution: subject alias=%v daemon alias=%v daemon author=%v unproved alias=%v", subjectAlias, daemonAlias, daemonAuthor, unprovedAlias)
	}
	report := storeCensusOf(t, writes.database)
	if report.Differences() != 0 {
		t.Errorf("census differences after backfill = %d, want none", report.Differences())
	}
	if sessions := censusKind(t, report, graphstore.KindSession); sessions.Rows != 6 || sessions.Nodes != 6 {
		t.Errorf("session census = %+v, want the six session subjects without the daemon", sessions)
	}
}
