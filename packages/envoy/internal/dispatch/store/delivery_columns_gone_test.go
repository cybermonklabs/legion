package store

import (
	"fmt"
	"slices"
	"testing"
)

const deliveryColumnsGoneVersion = 20270101190000

const standingDeliveryColumns = `select attname::text from pg_attribute where attrelid = 'public.events'::regclass and not attisdropped
	and attname in ('published_at', 'attempt_count', 'next_attempt_at', 'published_destinations', 'publish_error', 'refused_destinations', 'owed_keys', 'owed_seq')`

const standingDeliveryTriggers = `select tgname::text from pg_trigger where tgrelid = 'public.events'::regclass and tgname like 'event\_delivery\_%'`

func TestTheEventLogHoldsNoDeliveryColumn(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for _, row := range []struct {
		what, query string
		want        []string
	}{
		{"delivery columns of events", standingDeliveryColumns, nil},
		{"delivery triggers of events", standingDeliveryTriggers,
			[]string{"event_delivery_inserted", "event_delivery_removed", "event_delivery_source_changed", "event_delivery_truncated"}},
		{"indexes of the outbox and of a person's words on events", `select indexname::text from pg_indexes
			where schemaname = 'public' and tablename = 'events' and (indexname like 'events\_outbox\_%' or indexname like 'events\_person\_words%')`,
			[]string{"events_person_words_with_declines"}},
		{"functions that read what is gone", `select proname::text from pg_proc where pronamespace = 'public'::regnamespace
			and (proname in ('event_delivery_from_legacy', 'dispatch_person_words_event_keys') or prosrc ~ 'event_delivery_rollout|legacy_writes')`, nil},
		{"rollout tables", `select relname::text from pg_class where relnamespace = 'public'::regnamespace and relname = 'event_delivery_rollout'`, nil},
	} {
		got := catalogList(t, t.Context(), database, row.query)
		slices.Sort(got)
		if !slices.Equal(got, row.want) {
			t.Errorf("the %s are %q, want %q", row.what, got, row.want)
		}
	}
}

func TestAControllerFeedEventHasItsStateAndItsPlaceInTheQueue(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `select public.append_controller_feed('SEEDA', 1, 'issue.created', '{"kind":"user","id":"carol"}', '[]', 'Created KEYCASE-1')`)
	got := readText(t, database, `select concat_ws(' | ', coalesce(s.published_at::text, '-'), s.attempt_count, coalesce(s.next_attempt_at::text, '-'),
			s.published_destinations, coalesce(s.publish_error, '-'), coalesce(s.refused_destinations::text, '-'), coalesce(s.owed_keys::text, '-'),
			coalesce(s.owed_seq::text, '-'), q.owner, q.feed, q.created_at = e.created_at, coalesce(q.next_attempt_at::text, '-'),
			(select count(*) from event_delivery_publications p where p.id = e.id))
		from events e join event_delivery_state s using (id) join event_delivery_queue q using (id) where e.type = 'controller.feed'`)
	if want := "- | 0 | - | {} | - | - | - | - | SEEDA | t | t | - | 0"; got != want {
		t.Errorf("the feed event has the state, the place in the queue and the count of publications %q, want %q", got, want)
	}
}

func TestAChangedEventKeepsItsDeliveryAndRefreshesItsSchedule(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, state, change, before, after string }{
		{
			name:   "another owner",
			state:  `attempt_count = 2, next_attempt_at = '2026-12-01T11:00:00Z'`,
			change: `issue_key = 'KEYCASE-2'`,
			before: "KEYCASE-1 f 2026-12-01 10:00:00 2026-12-01 11:00:00",
			after:  "KEYCASE-2 f 2026-12-01 10:00:00 2026-12-01 11:00:00",
		},
		{
			name:   "another time",
			state:  `attempt_count = 2, next_attempt_at = '2026-12-01T11:00:00Z'`,
			change: `created_at = '2026-12-01T09:00:00Z'`,
			before: "KEYCASE-1 f 2026-12-01 10:00:00 2026-12-01 11:00:00",
			after:  "KEYCASE-1 f 2026-12-01 09:00:00 2026-12-01 11:00:00",
		},
		{
			name:   "another payload once it is published",
			state:  `published_at = '2026-12-01T10:30:00Z'`,
			change: `payload = '{"edited":true}'`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedContentProjects(t, database)
			var id int64
			if err := database.Pool.QueryRow(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
				values ('KEYCASE-1', 1, 'ask.resolved', '{"kind":"user","id":"carol"}', '{}', false, '2026-12-01T10:00:00Z') returning id`).Scan(&id); err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, `update event_delivery_state set `+row.state+` where id = $1`, id)
			state := func() string {
				t.Helper()
				return readText(t, database, fmt.Sprintf(`select concat_ws(' ', s.xmin, s.ctid, s) from event_delivery_state s where id = %d`, id))
			}
			schedule := func() string {
				t.Helper()
				return readText(t, database, fmt.Sprintf(`select coalesce(string_agg(concat_ws(' ', owner, feed, created_at at time zone 'UTC',
					next_attempt_at at time zone 'UTC'), ', '), '') from event_delivery_queue where id = %d`, id))
			}
			stood := state()
			if got := schedule(); got != row.before {
				t.Fatalf("before the change the queue holds %q, want %q", got, row.before)
			}
			changeRow(t, database, `update events set `+row.change+` where id = $1`, id)
			if got := schedule(); got != row.after {
				t.Errorf("after the change the queue holds %q, want %q", got, row.after)
			}
			if got := state(); got != stood {
				t.Errorf("the change wrote the event's state again, from %q to %q", stood, got)
			}
		})
	}
}

func TestTheColumnDropRefusesAHeldReaderWithoutPartialChange(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, migrationBefore(t, deliveryColumnsGoneVersion))
	state := func() string {
		t.Helper()
		return readText(t, database, fmt.Sprintf(`select concat_ws(' ', (select count(*) from (%s) c),
			(select string_agg(tgname, ',' order by tgname) from (%s) t), to_regprocedure('public.event_delivery_inserted()') is not null,
			to_regclass('public.event_delivery_rollout') is not null,
			(select string_agg(version::text, ',' order by version) from schema_migrations where version >= %d))`,
			standingDeliveryColumns, standingDeliveryTriggers, deliveryColumnsGoneVersion))
	}
	const triggers = "event_delivery_inserted,event_delivery_removed,event_delivery_source_changed,event_delivery_truncated"
	requireEachRemovalWaitsForItsReader(t, database, state,
		"8 event_delivery_emptied,event_delivery_insert,event_delivery_legacy,event_delivery_removed,event_delivery_truncated f t",
		heldRemoval[string]{"events", "20270101190000_events_delivery_columns_gone", "0 " + triggers + " t t 20270101190000"},
		heldRemoval[string]{"event_delivery_rollout", "20270101190001_drop_event_delivery_rollout", "0 " + triggers + " t f 20270101190000,20270101190001"})
}
