package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const deliveriesInEvents = `
	drop view public.event_delivery, public.event_delivery_outstanding, public.event_delivery_published;
	do $$
	declare
		named name;
	begin
		for named in select tgname from pg_trigger
			where tgrelid = 'public.events'::regclass and not tgisinternal and starts_with(tgname::text, 'event_delivery_') loop
			execute format('drop trigger %I on public.events', named);
		end loop;
	end
	$$;
	alter table public.events
		add column if not exists published_at timestamptz,
		add column if not exists attempt_count integer not null default 0,
		add column if not exists next_attempt_at timestamptz,
		add column if not exists published_destinations text[] not null default '{}',
		add column if not exists publish_error text;
	drop table public.event_delivery_state cascade`

const sentTopic = "notifications.dispatch.project.ACME"

type deliveryFixture struct {
	database                        *store.Store
	url, table, relation            string
	sent, retried, pending, waiting int64
}

type deliveryForm struct{ name, schema, table, relation string }

var (
	deliveriesBefore = deliveryForm{name: "before the move", schema: deliveriesInEvents, table: "events", relation: "events"}
	deliveriesAfter  = deliveryForm{name: "after the move", table: "event_delivery_state", relation: "event_delivery"}
)

func eachDeliveryForm(t *testing.T, check func(t *testing.T, f deliveryFixture)) {
	t.Helper()
	for _, form := range []deliveryForm{deliveriesBefore, deliveriesAfter} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			check(t, openDeliveries(t, form))
		})
	}
}

func openDeliveries(t *testing.T, form deliveryForm) deliveryFixture {
	t.Helper()
	f := deliveryFixture{database: storetest.Open(t), table: form.table, relation: form.relation}
	f.url = f.database.Pool.Config().ConnString()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.database.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	add := func(seq int, typ, payload string) (id int64) {
		t.Helper()
		if err := f.database.Pool.QueryRow(t.Context(), `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ('ACME-1', $1, $2, '{"kind":"user","id":"alice"}', $3::jsonb, false, '2026-12-01T12:00:00Z')
			returning id`, seq, typ, payload).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	if form.schema != "" {
		if err := storetest.RunScript(t.Context(), f.database.Pool, form.schema); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice')`)
	exec(`insert into issues (key, project_key, number, title, status, created_by, rank, last_seq)
		values ('ACME-1', 'ACME', 1, 'Deliveries', 'todo', '{"kind":"user","id":"alice"}', 'a', 4)`)
	f.sent = add(1, "comment.created", `{"id":"comment-sent"}`)
	f.retried = add(2, "comment.created", `{"id":"comment-retried"}`)
	f.pending = add(3, "subscription.remove_requested", `{"pending":true}`)
	exec(`update `+form.table+` set published_at = '2026-12-01T12:00:00.2Z', published_destinations = array[$2::text] where id = $1`, f.sent, sentTopic)
	exec(`update `+form.table+` set attempt_count = 3, next_attempt_at = now() + interval '1 hour', publish_error = 'nats: timeout' where id = $1`, f.retried)
	f.waiting = add(4, "comment.created", `{"id":"comment-waiting"}`)
	return f
}

func (f deliveryFixture) owed(t *testing.T) int64 {
	t.Helper()
	i := slices.IndexFunc(backgroundLoops, func(def backgroundLoopDef) bool { return def.name == "outbox publisher" })
	if i < 0 {
		t.Fatal("backgroundLoops counts no outbox publisher")
	}
	n, _, err := countBackgroundParts(t.Context(), f.database.Pool, backgroundLoops[i])
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (f deliveryFixture) unpublished(t *testing.T) int64 {
	t.Helper()
	var n int64
	if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from `+f.relation+` where published_at is null`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (f deliveryFixture) shell(t *testing.T, body string) string {
	t.Helper()
	bin, err := continuationPGBin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(bin, "psql")); err != nil {
		testdb.SkipOutsideCI(t, "the shell's own reads need PostgreSQL 18's psql: %v", err)
	}
	cmd := exec.CommandContext(t.Context(), "bash", "-c", `set -euo pipefail
here=$PWD ROOT=$TEST_WORK
sql() { "$TEST_PGBIN/psql" -X -q -v ON_ERROR_STOP=1 -d "$TEST_DSN" -At -c "$2"; }
`+body)
	cmd.Env = append(continuationPGEnv(bin), "TEST_WORK="+t.TempDir(), "TEST_PGBIN="+bin, "TEST_DSN="+f.url)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func asDeliveryText(v any) string {
	text, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(text)
}

func functionOfScript(t *testing.T, path, name string) string {
	t.Helper()
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	opening := "\n" + name + "() {\n"
	_, rest, opened := strings.Cut(string(source), opening)
	body, _, closed := strings.Cut(rest, "\n}\n")
	if !opened || !closed {
		t.Fatalf("%s holds no function %s", path, name)
	}
	return opening + body + "\n}\n"
}

func TestTheOutboxsOwedEventsAreCountedWhereTheDeliveriesStand(t *testing.T) {
	t.Parallel()
	eachDeliveryForm(t, func(t *testing.T, f deliveryFixture) {
		if n := f.owed(t); n != 2 {
			t.Errorf("the background count reads %d owed events, want the retried one and the waiting one", n)
		}
		clock := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		finisher := seedFinisher{
			timeout: 10 * time.Second, poll: seedFinishPoll,
			now:   func() time.Time { return clock },
			sleep: func(_ context.Context, d time.Duration) bool { clock = clock.Add(d); return true },
			lg:    newLogger("seed-finish", io.Discard),
		}
		if err := finisher.waitPublished(t.Context(), f.database.Pool); err == nil || !strings.Contains(err.Error(), "still holds 2 unpublished events") {
			t.Errorf("seed-finish's outbox wait ended with %v, want it refused at 2 unpublished events, the pending one not among them", err)
		}
		if got := f.shell(t, `source "$here/replay.sh"
owed_work dispatch
printf '%s\n' "$OWED_WHAT"`); got != "2 unpublished events" {
			t.Errorf("replay.sh's owed_work names %q, want 2 unpublished events", got)
		}
	})
}

func TestTheWindowsEventsAreReadWhereTheDeliveriesStand(t *testing.T) {
	t.Parallel()
	eachDeliveryForm(t, func(t *testing.T, f deliveryFixture) {
		from := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
		if got, want := readBusDeliveries(t.Context(), f.url, from, from.Add(time.Minute)), (&deliveryTimes{Count: 3, WithinLimit: 1, Unpublished: 2}); !reflect.DeepEqual(got, want) {
			t.Errorf("the window's bus deliveries are %s, want %s", asDeliveryText(got), asDeliveryText(want))
		}
		in := effectsInput{MissedEvents: []effectsMissedEvent{{EventID: f.sent}, {EventID: f.retried}}}
		in.readMissedEventRows(t.Context(), f.url)
		publishedAt := "2026-12-01T12:00:00.200000000Z"
		want := effectsInput{MissedEvents: []effectsMissedEvent{
			{EventID: f.sent, InEventsTable: new(true), EventsRow: &effectsEventRow{Project: "ACME", OutboxPublishedAt: &publishedAt, OutboxDestinations: []string{sentTopic}}},
			{EventID: f.retried, InEventsTable: new(true), EventsRow: &effectsEventRow{Project: "ACME", OutboxDestinations: []string{}, OutboxPublishError: "nats: timeout"}},
		}}
		if !reflect.DeepEqual(in, want) {
			t.Errorf("the missed events read as %s, want %s", asDeliveryText(in), asDeliveryText(want))
		}
	})
}

func TestTheCopyProbePlantsADeliveryWhereTheDeliveriesStand(t *testing.T) {
	t.Parallel()
	const topic = "notifications.agent.probe-session"
	eachDeliveryForm(t, func(t *testing.T, f deliveryFixture) {
		for range 2 {
			if err := plantCommentDeliveries(t.Context(), f.database.Pool, topic, "comment-waiting", "comment-absent"); err != nil {
				t.Fatalf("plant the delivery: %v", err)
			}
		}
		rows, err := f.database.Pool.Query(t.Context(), `select published_destinations from `+f.relation+` order by id`)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[[]string])
		if want := [][]string{{sentTopic}, {}, {}, {topic}}; err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("the events' destinations read as %q (%v), want %q", got, err, want)
		}
	})
}

func TestTheSeedsExtraEventsStandPublished(t *testing.T) {
	t.Parallel()
	f := openDeliveries(t, deliveriesAfter)
	if added := f.shell(t, functionOfScript(t, "stack.sh", "extend_events")+"extend_events dispatch_seed 9"); added != "5" {
		t.Fatalf("extend_events added %q events to 4, want 5", added)
	}
	if owed, unpublished := f.owed(t), f.unpublished(t); owed != 2 || unpublished != 3 {
		t.Errorf("with 5 more events %d are owed and %d unpublished, want the 2 and 3 of before", owed, unpublished)
	}
}

func TestTheOutboxsAgeIsReadWhereTheDeliveriesStand(t *testing.T) {
	t.Parallel()
	eachDeliveryForm(t, func(t *testing.T, f deliveryFixture) {
		for _, sql := range []string{
			`update events set created_at = now() - interval '1 day'`,
			fmt.Sprintf(`update events set created_at = now() - interval '1 hour' where id = %d`, f.retried),
			fmt.Sprintf(`update events set created_at = now() where id = %d`, f.waiting),
			`update ` + f.table + ` set attempt_count = attempt_count; select pg_stat_force_next_flush()`,
		} {
			if _, err := f.database.Pool.Exec(t.Context(), sql); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
		}
		got := f.shell(t, `eval "$(sed -n '/^OUTBOX_AGE_SQL="/,/"$/p' "$here/cluster/cluster.sh")"
sql dispatch "$OUTBOX_AGE_SQL"`)
		age, updated, both := strings.Cut(got, "|")
		if seconds, err := strconv.Atoi(age); !both || err != nil || seconds < 3600 || seconds > 2*3600 {
			t.Errorf("the outbox's oldest unsent event reads as %q, want the hour of the retried one", got)
		}
		if n, err := strconv.Atoi(updated); err != nil || n < 4 {
			t.Errorf("the outbox's updates read as %q, want those of the 4 deliveries at least", got)
		}
	})
}
