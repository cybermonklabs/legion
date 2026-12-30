package outbox

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var bulkDeliverySeed = []string{
	`insert into event_delivery_state (id, published_at, attempt_count, next_attempt_at, published_destinations,
		publish_error, refused_destinations, owed_keys, owed_seq)
	 select id, published_at, attempt_count, next_attempt_at, published_destinations,
		publish_error, refused_destinations, owed_keys, owed_seq
	 from events on conflict (id) do nothing`,
	`insert into event_delivery_queue (id, owner, feed, created_at, next_attempt_at)
	 select e.id, coalesce(e.issue_key, e.artifact_id::text, e.project_key), e.type = 'controller.feed', e.created_at, s.next_attempt_at
	 from events e join event_delivery_state s on s.id = e.id
	 where s.published_at is null and (e.payload ->> 'pending') is distinct from 'true'
	 on conflict (id) do nothing`,
}

func seedMixedCountBacklog(b *testing.B, database *store.Store, marked bool) {
	b.Helper()
	if _, err := database.Pool.Exec(b.Context(), "alter sequence events_id_seq increment by 2"); err != nil {
		b.Fatal(err)
	}
	seedMixedBacklog(b, database, 1000, 100, marked)
	tx, err := database.Pool.Begin(b.Context())
	if err != nil {
		b.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	for _, query := range slices.Concat([]string{
		`set local session_replication_role = replica`,
		`insert into events (id, issue_key, seq, type, actor, payload, notify, published_at, created_at)
		 select id + 1, issue_key, seq + 100, 'message.created', actor, '{"body":"published history"}', false, now(), created_at
		 from events where published_at is null`,
	}, bulkDeliverySeed, []string{
		`update issues set last_seq = 200 where number <= 1000`,
		`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		 select 'plan', 'count-plan-' || n || '-' || generation, 'plan', 'project', 'live',
		        jsonb_build_object('issue', 'TT-' || n, 'project', 'TT', 'generation', generation, 'source', 'default',
		          'tasks', jsonb_build_array(jsonb_build_object('id', 'work', 'role', 'implementer',
		            'qualified_needs', jsonb_build_array(jsonb_build_object('reference', 'dispatch://TT-' || (n % 1000 + 1),
		              'issue', 'TT-' || (n % 1000 + 1)))))),
		        now() + generation * interval '1 second', '{"kind":"user","id":"alice"}', 0
		 from generate_series(1, 1000) n, generate_series(1, 2) generation`,
		`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		 select kind, id, 'part_of', 'issue', attributes ->> 'issue', made_at, made_by, 0
		 from workflow_nodes where kind = 'plan' and id like 'count-plan-%'`,
		`analyze issues, events, event_delivery_state, event_delivery_queue, workflow_nodes, workflow_tuples`,
	}) {
		if _, err := tx.Exec(b.Context(), query); err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(b.Context()); err != nil {
		b.Fatal(err)
	}
	found, err := workflowstore.DependentTaskPlanIssueKeysOfSources(b.Context(), database.Pool, []string{"TT-1", "TT-1000"})
	if err != nil || len(found["TT-1"]) != 1 || found["TT-1"][0] != "TT-1000" || len(found["TT-1000"]) != 1 || found["TT-1000"][0] != "TT-999" {
		b.Fatalf("selected-plan fixture was not reached: %v, %v", found, err)
	}
	b.Log("fixture: 100000 unsent events, 100000 interleaved published events, 1000 roles, 1000 current and 1000 superseded plans")
}

func mixedHolders() map[string]string {
	holders := make(map[string]string, 1000)
	for n := range 1000 {
		holders[fmt.Sprintf("reader-%d", n+1)] = fmt.Sprintf("holder-%d", n+1)
	}
	return holders
}

func seedCountPages(t *testing.T, database *store.Store, count int) {
	t.Helper()
	seedIssue(t, database, "T-1", new("session:s1"))
	if _, err := database.Pool.Exec(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select 'T-1', n, 'message.created', '{"kind":"user","id":"alice"}', '{"body":"count"}', true,
		       timestamptz '2026-12-01 00:00:00+00' + n * interval '1 millisecond'
		from generate_series(1, $1::int) n`, count); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), "update issues set last_seq = $1 where key = 'T-1'", count); err != nil {
		t.Fatal(err)
	}
}
