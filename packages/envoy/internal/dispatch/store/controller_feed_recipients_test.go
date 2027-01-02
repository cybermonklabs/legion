package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestTheMigrationNamesAnEventThatWaitsWithNoRecordedRecipientsAndGoesOn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, 20270102054500))
	var event int64
	if err := database.Pool.QueryRow(ctx, appendDeliveryEvent, 1).Scan(&event); err != nil {
		t.Fatalf("append an event as a server that records no recipients does: %v", err)
	}
	var mu sync.Mutex
	var warnings []string
	recording := storeWithPool(t, database.Pool.Config().ConnString(), func(config *pgxpool.Config) {
		config.ConnConfig.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
			if notice.SeverityUnlocalized == "WARNING" {
				mu.Lock()
				defer mu.Unlock()
				warnings = append(warnings, notice.Message)
			}
		}
	})

	if err := recording.Migrate(ctx); err != nil {
		t.Fatalf("migrate while the event waits: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.ContainsFunc(warnings, func(warning string) bool { return strings.Contains(warning, fmt.Sprintf("{%d}", event)) }) {
		t.Errorf("the migration warned of %q, want one warning that names event %d", warnings, event)
	}
}

func TestAControllerFeedRecordsItsControllersRoleAlsoWhereItsCauseHasNoMark(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	execFixture(t, ctx, database, "seed a project with a published controller, and give the request role no write of the recorded recipients", `
		insert into projects (key, name, default_assignee) values ('A1B', 'Published controller', 'alice'), ('SRC', 'No published controller', 'alice');
		insert into project_controllers (project_key, written_at, publication_revision) values ('A1B', now(), 1);
		insert into issues (key, project_key, number, title, parent_key, created_by, rank) values
			('SRC-1', 'SRC', 1, 'Parent in another project', null, '{"kind":"user","id":"alice"}', 'a'),
			('A1B-1', 'A1B', 1, 'Issue', 'SRC-1', '{"kind":"user","id":"alice"}', 'b');
		revoke insert, update, delete on event_recipients, event_recipients_written from dispatch_app;
		alter table event_recipients enable row level security;
		alter table event_recipients_written enable row level security`)
	role := contracts.ControllerRoleToken(strings.ToLower("A1B"))

	for _, cause := range []struct{ name, issue, kind, changed string }{
		{"a create", "A1B-1", "issue.created", `[]`},
		{"a change in another project", "SRC-1", "issue.updated", `["priority","resolved_priority"]`},
	} {
		t.Run(cause.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			run := func(statement string, args ...any) {
				t.Helper()
				if _, err := tx.Exec(ctx, statement, args...); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			run(`select set_config('dispatch.viewer_sees', 'A1B,SRC', true), set_config('dispatch.viewer_open', 'true', true)`)
			run(`set local role ` + RequestRole)
			run(`
				insert into events (issue_key, seq, type, actor, payload, notify)
				select key, 1, $2::text, created_by,
					jsonb_build_object('project', project_key, 'title', title, 'changed', $3::jsonb, 'priority', 2, 'resolved_priority', 2), false
				from issues where key = $1`, cause.issue, cause.kind, cause.changed)
			run(`reset role`)
			run(`set constraints events_controller_feed immediate`)
			var feeds, marks int
			var rows []string
			if err := tx.QueryRow(ctx, `
				select count(distinct feed.id), count(distinct w.event_id),
					coalesce(array_agg(concat_ws(' ', r.addressee_kind, r.addressee, r.reason, r.place, r.person_words, r.at_commit, r.follows_thread, r.event_at = feed.created_at, r.first_try_unknown))
						filter (where r.event_id is not null), '{}')
				from events feed
				left join event_recipients_written w on w.event_id = feed.id
				left join event_recipients r on r.event_id = feed.id
				where feed.type = 'controller.feed' and feed.project_key = 'A1B'`).Scan(&feeds, &marks, &rows); err != nil {
				t.Fatal(err)
			}
			if want := []string{"role " + role + " controller 1 f t f t f"}; feeds != 1 || marks != 1 || !slices.Equal(rows, want) {
				t.Errorf("the write left %d feeds with %d marks and the rows %q, want one feed with one mark and %q", feeds, marks, rows, want)
			}
		})
	}
}

func TestOnlyTheControllerFeedsFunctionInsertsAnEventInTheDatabase(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var inserting []string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(p.proname::text order by p.proname), '{}')
		from pg_catalog.pg_proc p
		where p.pronamespace = 'public'::regnamespace
			and p.prosrc ~* '\m(insert|merge)\s+into\s+(only\s+)?("?public"?\s*\.\s*)?"?events"?(?![\w.])'`).Scan(&inserting); err != nil {
		t.Fatal(err)
	}
	if want := []string{"append_controller_feed"}; !slices.Equal(inserting, want) {
		t.Errorf("the functions that insert an event are %v, want %v: a function that inserts one also writes its mark (event_recipients_written) and its rows (event_recipients), since the outbox finds an event's recipients in its rows alone", inserting, want)
	}
}
