package store

import (
	"context"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// eventsSessionTitlesQuery is delivery.ResolveSessionTitles' statement as it read session titles
// out of events before session_titles (migration 20261117100008) held them, letter for letter. It
// is held here rather than built from anything the package ships, so the comparison below asks
// the old read its own question however the new one changes.
const eventsSessionTitlesQuery = `
		select s.id, e.session_title
		from unnest($1::text[]) s(id)
		cross join lateral (
			select actor->'origin'->>'session_title' as session_title
			from events
			where actor->>'kind' = 'session' and actor->>'id' = s.id
				and nullif(actor->'origin'->>'session_title', '') is not null
			order by created_at desc
			limit 1
		) e
	`

// titlesIssue is the issue the titles fixture writes its events on.
const titlesIssue = "TITLES-1"

// titlesBulkSessions is the number of generated sessions beside the named cases.
const titlesBulkSessions = 2500

// migratedTitlesStore is a store carrying every migration, with titlesIssue in it.
func migratedTitlesStore(t *testing.T) *Store {
	t.Helper()
	store := openMigratedTestStore(t, latestVersion)
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TITLES', 'Titles', 'alice')`); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'TITLES', 1, 'Titles', '{"kind":"user","id":"alice"}', 'a')
	`, titlesIssue); err != nil {
		t.Fatalf("seed the issue: %v", err)
	}
	return store
}

// titledEvent is one event of the fixture: its actor as stored and its created_at.
type titledEvent struct {
	actor string
	at    time.Time
}

// sessionActor is the actor JSON a write stamps for a session, with title when it is not empty.
func sessionActor(id, title string) string {
	if title == "" {
		return fmt.Sprintf(`{"kind":"session","id":%q}`, id)
	}
	return fmt.Sprintf(`{"kind":"session","id":%q,"origin":{"session_title":%q}}`, id, title)
}

// writeTitlesFixture writes, in the order listed, the events the old read and session_titles are
// compared over, and answers how many sessions among them stamped a title:
//
//   - a session that stamped one title;
//   - one that stamped a title and then wrote with no origin and with an empty title, which keep
//     the name it stamped;
//   - one whose two titled events share one created_at, as one transaction's events do, which the
//     first of them inserted names;
//   - one whose newer titled event was inserted before its older one, which the newer names;
//   - one retitled, which the later title names;
//   - one that never stamped a title, and a person's actor carrying a title under a session's id,
//     neither of which names a session;
//   - titlesBulkSessions generated sessions, each titled and then writing once untitled.
func writeTitlesFixture(t *testing.T, store *Store) int {
	t.Helper()
	ctx := context.Background()
	base := time.Date(2026, 9, 1, 9, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return base.Add(time.Duration(minutes) * time.Minute) }
	named := []titledEvent{
		{sessionActor("ses_once", "Stamped once"), at(1)},
		{sessionActor("ses_untitled_newer", "Kept"), at(2)},
		{sessionActor("ses_untitled_newer", ""), at(3)},
		{`{"kind":"session","id":"ses_untitled_newer","origin":{"session_title":""}}`, at(4)},
		{sessionActor("ses_tie", "First of the instant"), at(5)},
		{sessionActor("ses_tie", "Second of the instant"), at(5)},
		{sessionActor("ses_late_older", "Newer"), at(7)},
		{sessionActor("ses_late_older", "Older"), at(6)},
		{sessionActor("ses_retitled", "Old name"), at(8)},
		{sessionActor("ses_retitled", "New name"), at(9)},
		{sessionActor("ses_never", ""), at(10)},
		{`{"kind":"user","id":"ses_never","origin":{"session_title":"A person"}}`, at(11)},
	}
	for seq, event := range named {
		if _, err := store.Pool.Exec(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ($1, $2, 'comment.created', $3::jsonb, '{}', false, $4)
		`, titlesIssue, seq+1, event.actor, event.at); err != nil {
			t.Fatalf("write event %d: %v", seq+1, err)
		}
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, $2::int + 2 * n + k,
		       'comment.created',
		       case k when 0 then jsonb_build_object('kind', 'session', 'id', 'ses_bulk_' || lpad(n::text, 5, '0'),
		                                             'origin', jsonb_build_object('session_title', 'Bulk ' || n))
		              else jsonb_build_object('kind', 'session', 'id', 'ses_bulk_' || lpad(n::text, 5, '0')) end,
		       '{}', false, $3::timestamptz + make_interval(mins => k)
		from generate_series(1, $4::int) as n, generate_series(0, 1) as k
		order by n, k
	`, titlesIssue, len(named), at(20), titlesBulkSessions); err != nil {
		t.Fatalf("write the generated sessions' events: %v", err)
	}
	return 5 + titlesBulkSessions
}

// eventsReadTitles is what eventsSessionTitlesQuery answers for every session the events table
// holds and one it has never heard of, read under the plan production reads it by: through
// events_session_actor_created_at_idx, which a fixture this small would otherwise skip for a
// sequential scan, and whose order is what decides a tie.
func eventsReadTitles(t *testing.T, store *Store) map[string]string {
	t.Helper()
	ctx := context.Background()
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the old read: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
		t.Fatalf("disable sequential scans: %v", err)
	}
	var sessions []string
	if err := tx.QueryRow(ctx, `
		select array_agg(distinct actor->>'id') || array['ses_unknown']
		from events where actor->>'kind' = 'session'
	`).Scan(&sessions); err != nil {
		t.Fatalf("list the sessions: %v", err)
	}
	return titleRows(t, tx, eventsSessionTitlesQuery, sessions)
}

// storedTitles is every row of session_titles.
func storedTitles(t *testing.T, store *Store) map[string]string {
	t.Helper()
	return titleRows(t, store.Pool, `select session_id, title from session_titles`)
}

// titleRows is statement's (session, title) rows as a map.
func titleRows(t *testing.T, queryer interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, statement string, arguments ...any) map[string]string {
	t.Helper()
	rows, err := queryer.Query(context.Background(), statement, arguments...)
	if err != nil {
		t.Fatalf("read the titles: %v", err)
	}
	titles, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var pair [2]string
		return pair, row.Scan(&pair[0], &pair[1])
	})
	if err != nil {
		t.Fatalf("read the titles: %v", err)
	}
	answered := make(map[string]string, len(titles))
	for _, pair := range titles {
		answered[pair[0]] = pair[1]
	}
	return answered
}

// requireSameTitles fails the test where stored and old differ, naming the sessions they differ on.
func requireSameTitles(t *testing.T, what string, stored, old map[string]string) {
	t.Helper()
	if maps.Equal(stored, old) {
		return
	}
	var differ []string
	for session := range maps.Keys(old) {
		if stored[session] != old[session] {
			differ = append(differ, fmt.Sprintf("%s: stored %q, old read %q", session, stored[session], old[session]))
		}
	}
	for session := range maps.Keys(stored) {
		if _, read := old[session]; !read {
			differ = append(differ, fmt.Sprintf("%s: stored %q, old read none", session, stored[session]))
		}
	}
	t.Fatalf("%s holds %d titles and the old read of events answers %d; they differ on %v", what, len(stored), len(old), differ)
}

// The trigger on events (migration 20261117100015) stores, for every session, the title the read
// of events it replaces answered, as each event is inserted: the newest title a session stamped,
// none for a session that stamped none or for a person's actor, the first event of an instant on a
// tie, and the newer of two events whichever was inserted first.
func TestTheTriggerStoresTheTitleTheEventsReadAnswered(t *testing.T) {
	t.Parallel()
	store := migratedTitlesStore(t)
	titled := writeTitlesFixture(t, store)
	old := eventsReadTitles(t, store)
	if len(old) != titled {
		t.Fatalf("the old read answers %d titled sessions; want the fixture's %d", len(old), titled)
	}
	for session, want := range map[string]string{
		"ses_untitled_newer": "Kept", "ses_tie": "First of the instant", "ses_late_older": "Newer", "ses_retitled": "New name",
	} {
		if old[session] != want {
			t.Fatalf("the old read names %s %q; want %q, which is what this fixture is built to ask it", session, old[session], want)
		}
	}
	requireSameTitles(t, "session_titles, as the trigger wrote it,", storedTitles(t, store), old)
}
