package outbox

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const releaseBeforeAppendSQL = `
	with appended as (
		insert into events (issue_key, artifact_id, project_key, seq, type, actor, payload, notify, published_at)
		values ('T-1', null, null, $1, 'issue.updated', '{"kind":"user","id":"alice"}', '{"changed":["status"]}', false,
			case when $2::boolean then now() end)
		returning id, seq, created_at, published_at
	), delivery as (
		insert into event_delivery_state (id, published_at) select id, published_at from appended
		on conflict (id) do nothing
	)
	select id from appended`

const releaseBeforeWakeSQL = `
	with legacy_ids as materialized (
		select e.id from events e
		where (select legacy_writes from event_delivery_rollout where one)
		  and coalesce(e.issue_key, e.artifact_id::text, e.project_key) = any($1::text[])
		  and e.project_key = any($1::text[]) and e.type = $2
		  and e.published_at is null and e.next_attempt_at > now()
		  and (e.payload ->> 'pending') is distinct from 'true'
		order by e.id for no key update of e
	), ready as (
		update events e set next_attempt_at = now()
		from legacy_ids r where e.id = r.id
	), state_ids as materialized (
		select s.id from event_delivery_state s
		join event_delivery_queue q on q.id = s.id
		where not (select legacy_writes from event_delivery_rollout where one)
		  and q.feed and q.owner = any($1::text[]) and q.next_attempt_at > now()
		  and s.published_at is null and s.next_attempt_at > now()
		order by s.id for no key update of s
	), state_ready as (
		update event_delivery_state s set next_attempt_at = now()
		from state_ids r where s.id = r.id
	)
	update outbox_role_copy_expiries x set next_attempt_at = now()
	from events e where e.id = x.event_id and e.type = $2 and e.project_key = any($1::text[])
	  and x.settled_at is null and x.next_attempt_at > now()`

const releaseBeforeLateCopySQL = `
	with named as materialized (
		select n.event as id, array_agg(n.subject order by n.subject) as subjects
		from unnest($1::bigint[], $2::text[]) as n(event, subject)
		group by n.event
	), legacy as (
		update events e set published_destinations = e.published_destinations || n.subjects
		from named n
		where e.id = n.id and (select legacy_writes from event_delivery_rollout where one)
	)
	update event_delivery_state s set published_destinations = s.published_destinations || n.subjects
	from named n
	where s.id = n.id and not (select legacy_writes from event_delivery_rollout where one)`

const releaseBeforeRefusalSQL = `
	with legacy as (
		update events set refused_destinations = coalesce(refused_destinations, '{}'::jsonb) || jsonb_build_object($2::text, $3::text)
		where id = $1 and (select legacy_writes from event_delivery_rollout where one)
	)
	update event_delivery_state set refused_destinations = coalesce(refused_destinations, '{}'::jsonb) || jsonb_build_object($2::text, $3::text)
	where id = $1 and not (select legacy_writes from event_delivery_rollout where one)`

func TestDeliveryStateTheReleaseBeforeWritesTheStateAlone(t *testing.T) {
	t.Parallel()
	const subject = "notifications.agent.reader"
	for _, row := range []struct {
		name, state, sql string
		args             func(id int64) []any
		want             string
	}{
		{name: "it wakes a controller feed", state: `next_attempt_at = now() + interval '1 hour'`, sql: releaseBeforeWakeSQL,
			args: func(int64) []any { return []any{[]string{"TT"}, model.ControllerFeedEventType} },
			want: `next_attempt_at <= now()`},
		{name: "it names the session of a late copy", state: `published_at = now()`, sql: releaseBeforeLateCopySQL,
			args: func(id int64) []any { return []any{[]int64{id}, []string{subject}} },
			want: `published_destinations = array['notifications.agent.reader']`},
		{name: "it ends a refused send", state: `attempt_count = 1`, sql: releaseBeforeRefusalSQL,
			args: func(id int64) []any { return []any{id, subject, "too large"} },
			want: `refused_destinations = '{"notifications.agent.reader": "too large"}'`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			var id int64
			if err := database.Pool.QueryRow(t.Context(), `insert into events (project_key, seq, type, actor, payload, notify)
				values ('TT', 1, $1, '{"kind":"system","id":"test"}', '{}', false) returning id`, model.ControllerFeedEventType).Scan(&id); err != nil {
				t.Fatalf("append the event: %v", err)
			}
			if _, err := database.Pool.Exec(t.Context(), `update event_delivery_state set `+row.state+` where id = $1`, id); err != nil {
				t.Fatalf("set the event's state: %v", err)
			}
			before := committedEvent(t, database, id)
			if _, err := database.Pool.Exec(t.Context(), row.sql, row.args(id)...); err != nil {
				t.Fatalf("run the statement of the release before: %v", err)
			}
			var changed bool
			if err := database.Pool.QueryRow(t.Context(), `select coalesce(`+row.want+`, false) from event_delivery_state where id = $1`, id).Scan(&changed); err != nil || !changed {
				t.Errorf("the event's state holds %s = %t, want true: %v", row.want, changed, err)
			}
			if after := committedEvent(t, database, id); after != before {
				t.Errorf("the statement changed the event: before %v, after %v", before, after)
			}
		})
	}
}

func TestDeliveryStateSendsWhatTheReleaseBeforeAppended(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	var ids [2]int64
	for index, reachesNobody := range []bool{true, false} {
		if err := database.Pool.QueryRow(t.Context(), releaseBeforeAppendSQL, index+1, reachesNobody).Scan(&ids[index]); err != nil {
			t.Fatalf("append event %d as the release before does: %v", index+1, err)
		}
	}
	if _, err := database.Pool.Exec(t.Context(), `update issues set last_seq = 2 where key = 'T-1'`); err != nil {
		t.Fatalf("set the issue's last event: %v", err)
	}
	if publishedAt(t, database, ids[0]) == nil || publishedAt(t, database, ids[1]) != nil {
		t.Fatal("the appended events do not stand as the release before wrote them: the first published, the second not")
	}
	before := [2][3]string{committedEvent(t, database, ids[0]), committedEvent(t, database, ids[1])}
	publisher := &recordingPublisher{}
	holding(t, Deps{Store: database, Publisher: publisher}).scan(t.Context(), unfenced{})
	want := []string{"notifications.dispatch.issue.T-1.issue.updated", "notifications.dispatch.issue.TT.T-1.issue.updated"}
	if got := topicsOf(publisher.all()); !slices.Equal(got, want) {
		t.Errorf("sent %v, want the second event alone, on %v", got, want)
	}
	if publishedAt(t, database, ids[1]) == nil {
		t.Error("the sent event does not read as published")
	}
	if after := [2][3]string{committedEvent(t, database, ids[0]), committedEvent(t, database, ids[1])}; after != before {
		t.Errorf("the send changed the events: before %v, after %v", before, after)
	}
}
