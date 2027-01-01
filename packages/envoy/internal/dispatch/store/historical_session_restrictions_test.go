package store

import (
	"context"
	"flag"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	seenBeforeColumnVersion  = 20261229080204
	liveSessionRowsVersion   = 20261229080511
	historicalSessionVersion = 20261229080512
)

const seenBeforeColumnGranted = `grant select (seen_before) on public.agent_sessions to dispatch_reader;`

const historicalSessionsLocked = `lock table public.agent_sessions, public.session_reached_projects in exclusive mode nowait;`

const historicalSessionListed = `
      union
      select listed ->> 'session_id' from public.route_roster roster, jsonb_array_elements(roster.sessions) listed`

const (
	historicalSessionFirstUseOff = `alter table public.agent_sessions disable trigger agent_sessions_first_use;`
	historicalSessionFirstUseOn  = `alter table public.agent_sessions enable trigger agent_sessions_first_use;`
)

const historicalSessionCopied = `where held.id = reached.session_id`

const historicalSessionWriterMarked = `create trigger agent_sessions_seen_before_insert before insert on public.agent_sessions
  for each row execute function public.agent_sessions_mark_seen_before();`

const (
	historicalSessionActor  = `exists (select from public.events e where e.actor ->> 'kind' = 'session' and e.actor ->> 'id' = new.id)`
	historicalSessionActing = `exists (select from public.events e where e.actor -> 'act' ->> 'session' = new.id)`
	historicalSessionTied   = `exists (select from public.session_owners o where o.session_id = new.id)`
)

const (
	historicalSessionCompleteChecked = `create trigger session_history_complete_check before insert or update on public.session_history_complete
  for each row execute function public.session_history_complete_check();`
	historicalSessionCompleteActor = `exists (select from public.events e
          where e.actor ->> 'kind' = 'session' and e.actor ->> 'id' = held.id and e.created_at < held.first_at)`
	historicalSessionCompleteActing = `exists (select from public.events e where e.actor -> 'act' ->> 'session' = held.id and e.created_at < held.first_at)`
	historicalSessionCompleteTied   = `exists (select from public.session_owners o where o.session_id = held.id and o.first_at < held.first_at)`
)

var historicalSessionControls = map[string][]string{
	"copy":           {historicalSessionCopied, historicalSessionCopied + ` and false`},
	"existing-copy":  {historicalSessionCopied, historicalSessionCopied + ` and held.first_at = now()`},
	"pair-lock":      {historicalSessionsLocked, `lock table public.agent_sessions in exclusive mode nowait;`},
	"listener-rows":  {historicalSessionListed, ``},
	"actor":          {historicalSessionActor, `false`},
	"acting-session": {historicalSessionActing, `false`},
	"owner":          {historicalSessionTied, `false`},
	"insert-trigger": {historicalSessionWriterMarked, ``},
	"mark-every-row": {`new.seen_before := new.seen_before`, `new.seen_before := true`},
	"owner-run":      {`language plpgsql volatile security definer`, `language plpgsql volatile security invoker`},
	"mark-order":     {`create trigger agent_sessions_seen_before_insert`, `create trigger aa_seen_before_insert`},
	"session-lock":   {historicalSessionsLocked, `lock table public.session_reached_projects in exclusive mode nowait;`},
	"first-use-off":  {historicalSessionFirstUseOn, ``},
	"first-use-each": {historicalSessionFirstUseOff, ``},
	"read-reached":   {},
	"reader-grant":   {},
	"live-lock":      {},
	"complete-check": {historicalSessionCompleteChecked, ``},
	"complete-actor": {historicalSessionCompleteActor, `false`},
	"complete-act":   {historicalSessionCompleteActing, `false`},
	"complete-owner": {historicalSessionCompleteTied, `false`},
	"complete-mark":  {` and not held.seen_before and held.first_at`, ` and held.first_at`},
}

var historicalSessionControl = flag.String("historical-session-control", "",
	"take one mechanism out of the historical session restrictions, so that the test that names it fails")

func shippedMigration(t *testing.T, version int) pgmigrate.Migration {
	t.Helper()
	migrations := shippedMigrations(t)
	index := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool { return m.Version == version })
	if index < 0 {
		t.Fatalf("the set holds no migration %d", version)
	}
	return migrations[index]
}

func withoutHistoricalMechanism(t *testing.T, sql, mechanism, instead string) string {
	t.Helper()
	if found := strings.Count(sql, mechanism); found != 1 {
		t.Fatalf("-historical-session-control=%s: the migration holds %d of the text it takes out, want 1:\n%s", *historicalSessionControl, found, mechanism)
	}
	return strings.Replace(sql, mechanism, instead, 1)
}

func historicalSessionMigration(t *testing.T) pgmigrate.Migration {
	t.Helper()
	migration := shippedMigration(t, historicalSessionVersion)
	if *historicalSessionControl == "" {
		return migration
	}
	edits, known := historicalSessionControls[*historicalSessionControl]
	if !known {
		t.Fatalf("-historical-session-control=%s names no mechanism", *historicalSessionControl)
	}
	for edit := range slices.Chunk(edits, 2) {
		migration.SQL = withoutHistoricalMechanism(t, migration.SQL, edit[0], edit[1])
	}
	return migration
}

func openBeforeHistoricalSessions(t *testing.T) *Store {
	t.Helper()
	database := openMigratedTestStore(t, historicalSessionVersion-1)
	changeRow(t, database, `insert into people (email, member_kind) values ('inside', 'full'), ('outside', 'full')`)
	changeRow(t, database, `insert into projects (key, name, default_assignee, owner, visibility) values
		('HISTQ', 'A private project', 'inside', 'inside', 'private'), ('HISTP', 'A public project', 'inside', 'inside', 'public')`)
	return database
}

func applyHistoricalSessions(t *testing.T, database *Store) {
	t.Helper()
	if err := database.applyMigration(testwait.Context(t), shippedMigrations(t), historicalSessionMigration(t)); err != nil {
		t.Fatalf("apply the historical session restrictions: %v", err)
	}
}

func applyHistoricalSessionsThroughTheFill(t *testing.T, database *Store) {
	t.Helper()
	applyHistoricalSessions(t, database)
	migrateAbove(t, database, historicalSessionVersion, latestVersion)
	if err := database.fillKeys(testwait.Context(t), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatalf("fill the keys: %v", err)
	}
}

func plantEarlierEvent(t *testing.T, database *Store, actor map[string]any) {
	t.Helper()
	plant(t, database, "events", map[string]any{"type": "issue.updated", "actor": actor, "created_at": "2020-01-01T00:00:00Z"})
}

func readHistoricalSession(t *testing.T, database *Store, session string) string {
	t.Helper()
	var seen string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((select case when seen_before then ' seen before' else ' new' end from agent_sessions where id = $1), '')`, session).Scan(&seen); err != nil {
		t.Fatalf("read the mark of the session %s: %v", session, err)
	}
	return readSessionRow(t, database, session) + seen
}

func wantHistoricalSession(t *testing.T, database *Store, session, want string) {
	t.Helper()
	if held := readHistoricalSession(t, database, session); held != want {
		t.Errorf("the session %s holds %q, want %q", session, held, want)
	}
}

func wantTranscript(t *testing.T, database *Store, session string, outside bool) {
	t.Helper()
	turnRowSecurityOnForTest(t, database)
	request, err := openRequestPoolAtItsShare(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("open the request pool: %v", err)
	}
	for _, reader := range []struct {
		person string
		sees   []string
		want   bool
	}{
		{"outside", []string{"HISTP"}, outside},
		{"inside", []string{"HISTP", "HISTQ"}, true},
	} {
		var role string
		var listed, row, transcript bool
		if err := request.QueryRow(WithViewer(context.Background(), Viewer{Person: reader.person, Sees: reader.sees, Open: true}), `
			select current_user::text, public.dispatch_session_visible($1),
				exists (select from public.agent_sessions held where held.id = $1), public.dispatch_session_content_visible($1)`,
			session).Scan(&role, &listed, &row, &transcript); err != nil {
			t.Fatalf("read the session %s as %s: %v", session, reader.person, err)
		}
		if role != RequestRole || !listed || !row {
			t.Errorf("%s reads the session %s as %s: in the directory=%t, its row=%t; want %s, true, true", reader.person, session, role, listed, row, RequestRole)
		}
		if transcript != reader.want {
			t.Errorf("%s, who sees %v, reads the transcript of %s: %t, want %t", reader.person, reader.sees, session, transcript, reader.want)
		}
	}
}

func TestAnOlderSessionKeepsTheProjectsItReached(t *testing.T) {
	t.Parallel()
	database := openBeforeHistoricalSessions(t)
	plantEarlierEvent(t, database, map[string]any{"kind": "session", "id": "older"})
	plantEarlierEvent(t, database, map[string]any{"kind": "session", "id": "no pair"})
	changeRow(t, database, `insert into session_reached_projects (session_id, project_key) values ('older', 'HISTQ'), ('older', 'HISTQ')`)
	applyHistoricalSessionsThroughTheFill(t, database)
	wantHistoricalSession(t, database, "older", "- - - {HISTQ} seen before")
	wantTranscript(t, database, "older", false)
	wantTranscript(t, database, "no pair", true)
}

func TestARowThatIsThereAlreadyTakesTheProjectsItsSessionReached(t *testing.T) {
	t.Parallel()
	database := openBeforeHistoricalSessions(t)
	plantEarlierEvent(t, database, map[string]any{"kind": "session", "id": "held"})
	changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys, first_at)
		values ('held', 'HISTP', true, 'inside', '{HISTP}', '2020-01-01T00:00:00Z')`)
	changeRow(t, database, `insert into session_reached_projects (session_id, project_key) values ('held', 'HISTQ')`)
	applyHistoricalSessionsThroughTheFill(t, database)
	wantHistoricalSession(t, database, "held", "HISTP broker inside {HISTP,HISTQ} new")
	wantTranscript(t, database, "held", false)
}

func TestTheCopyOfReachedProjectsKeepsEveryElementOfTheList(t *testing.T) {
	t.Parallel()
	database := openBeforeHistoricalSessions(t)
	changeRow(t, database, `insert into agent_sessions (id, target_project_keys) values ('unknown', array['KEPT', null])`)
	changeRow(t, database, `insert into session_reached_projects (session_id, project_key) values ('unknown', 'GONE')`)
	applyHistoricalSessions(t, database)
	wantHistoricalSession(t, database, "unknown", "- - - {GONE,KEPT,NULL} new")
}

func TestASessionThatNoRowCanHoldStopsNoMigration(t *testing.T) {
	t.Parallel()
	database := openBeforeHistoricalSessions(t)
	long := strings.Repeat("s", MaxSessionIDBytes+1)
	changeRow(t, database, `insert into session_reached_projects (session_id, project_key) values ($1, 'HISTQ')`, long)
	changeRow(t, database, `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, '[{"title":"no id"}, {"session_id":"","title":"an empty id"}]', now(), now())`)
	applyHistoricalSessions(t, database)
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from agent_sessions`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("agent_sessions holds %d rows (%v), want none for an id of %d bytes, an empty id and no id", rows, err, len(long))
	}
}

func TestTheHistoricalMigrationWaitsForAnOpenWrite(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, session, write, want string
	}{
		{
			name:    "of a pair",
			session: "open",
			write:   `insert into session_reached_projects (session_id, project_key) values ('open', 'HISTQ')`,
			want:    "- - - {HISTQ} seen before",
		},
		{
			name:    "that names an older session",
			session: "open",
			write: `insert into events (seq, type, actor, payload, notify)
				values (0, 'user_agent_state.updated', '{"kind":"user","id":"inside"}', '{"login":"inside","session_id":"open"}', false)`,
			want: "- - - {} seen before",
		},
		{
			name:    "of a session's row",
			session: "unlisted",
			write:   `insert into agent_sessions (id) values ('unlisted')`,
			want:    "- - - {} new",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := openBeforeHistoricalSessions(t)
			changeRow(t, database, `insert into route_roster (answered, sessions, sent_at, expires_at)
				values (true, '[{"session_id":"open","title":"An older session"}]', now(), now())`)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			writer, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(context.Background())
			if _, err := writer.Exec(ctx, row.write); err != nil {
				t.Fatalf("%s: %v", row.write, err)
			}
			migrations, migration := shippedMigrations(t), historicalSessionMigration(t)
			// The runner's lock watch arms a timer on this clock too, after a 25th of the lock timeout. That is another moment
			// than the pause after a refusal, so the wait below ends with the refusal.
			fake := underLocking(database, 30*time.Second)
			pause := fake.Now().Add(pgmigrate.LockRefusedRetryPause)
			applied := make(chan error, 1)
			go func() { applied <- database.applyMigration(ctx, migrations, migration) }()
			testwait.UntilBeforeAnswer(t, "the migration to be refused beside the open write", "the migration", applied, func() (bool, bool) {
				armed := slices.ContainsFunc(fake.Armed(), pause.Equal)
				return armed, armed
			})
			if err := writer.Commit(ctx); err != nil {
				t.Fatalf("commit the open write: %v", err)
			}
			fake.Advance(pgmigrate.LockRefusedRetryPause)
			if err := testwait.Receive(t, "the migration after the write's commit", applied); err != nil {
				t.Fatalf("apply the historical session restrictions: %v", err)
			}
			wantHistoricalSession(t, database, row.session, row.want)
		})
	}
}

func plantRoster(t *testing.T, database *Store, sessions int) {
	t.Helper()
	changeRow(t, database, `insert into route_roster (answered, sessions, sent_at, expires_at)
		select true, jsonb_agg(jsonb_build_object('session_id', 'older ' || n, 'title', 'An older session')), now(), now() from generate_series(1, $1::integer) n
		on conflict (id) do update set sessions = excluded.sessions`, sessions)
}

// TestTheHistoricalMigrationsRowIsTheTriggersRow holds the rows that the migration makes with agent_sessions_first_use
// off to the rows that a later insert makes with it on, and holds that insert to the session's own lock.
func TestTheHistoricalMigrationsRowIsTheTriggersRow(t *testing.T) {
	t.Parallel()
	database := openBeforeHistoricalSessions(t)
	plantRoster(t, database, 1)
	applyHistoricalSessions(t, database)
	ctx := testwait.Context(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `insert into agent_sessions (id, seen_before) values ('later', true)`); err != nil {
		t.Fatalf("make a row through the triggers: %v", err)
	}
	var locks int
	var made, later string
	if err := tx.QueryRow(ctx, `select
		(select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and classid = $1),
		(select replace((to_jsonb(held) - 'first_at')::text, 'older 1', '<id>') from agent_sessions held where id = 'older 1'),
		(select replace((to_jsonb(held) - 'first_at')::text, 'later', '<id>') from agent_sessions held where id = 'later')`,
		uint32(SessionLockNamespace)).Scan(&locks, &made, &later); err != nil {
		t.Fatalf("read both rows: %v", err)
	}
	if made != later {
		t.Errorf("the migration made the row\n%s\nand the triggers make\n%s", made, later)
	}
	if locks != 1 {
		t.Errorf("an insert after the migration holds %d first-use locks, want 1", locks)
	}
}

// TestTheHistoricalMigrationsLocksDoNotGrowWithTheSessions counts the locks other than those of whole relations that the
// migration's transaction holds at its end, for a few and for many older sessions. A relation is locked once whatever its
// rows, but which indexes a plan locks changes once the plan is reused.
func TestTheHistoricalMigrationsLocksDoNotGrowWithTheSessions(t *testing.T) {
	t.Parallel()
	database := openBeforeHistoricalSessions(t)
	migration := historicalSessionMigration(t)
	held := func(sessions int) int {
		t.Helper()
		plantRoster(t, database, sessions)
		ctx := testwait.Context(t)
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		var locks, rows int
		if _, err := pgxConnOf(tx).Exec(ctx, migration.SQL); err != nil {
			t.Fatalf("apply the historical session restrictions: %v", err)
		}
		if err := tx.QueryRow(ctx, `select (select count(*) from pg_locks where pid = pg_backend_pid() and locktype <> 'relation'), (select count(*) from agent_sessions)`).Scan(&locks, &rows); err != nil {
			t.Fatalf("count the locks: %v", err)
		}
		if rows != sessions {
			t.Fatalf("the migration made %d rows, want %d", rows, sessions)
		}
		return locks
	}
	few, many := held(5), held(400)
	if many > few {
		t.Errorf("the migration holds %d locks for 5 older sessions and %d for 400", few, many)
	}
}

// TestTheHistoricalMigrationFindsItsIndexes holds the migration behind the indexes that each new row's propagation reads.
func TestTheHistoricalMigrationFindsItsIndexes(t *testing.T) {
	t.Parallel()
	database := openBeforeHistoricalSessions(t)
	for _, index := range []string{"events_user_agent_session", "write_suggestions_suggested", "session_owners_pair"} {
		var valid bool
		if err := database.Pool.QueryRow(testwait.Context(t), `select coalesce((select indisvalid from pg_index where indexrelid = to_regclass($1)), false)`, "public."+index).Scan(&valid); err != nil {
			t.Fatalf("read the index %s: %v", index, err)
		}
		if !valid {
			t.Errorf("the migration runs before the index %s is there", index)
		}
	}
}

func TestAccessLostAfterTheSwitchHidesNoTranscript(t *testing.T) {
	t.Parallel()
	database := openBeforeHistoricalSessions(t)
	applyHistoricalSessions(t, database)
	migrateAbove(t, database, historicalSessionVersion, latestVersion)
	if *historicalSessionControl == "read-reached" {
		changeRow(t, database, `create or replace function public.dispatch_session_content_visible(session_id text) returns boolean
			language sql stable security definer set search_path = pg_catalog, public, pg_temp
			begin atomic
				select not exists (select from public.session_reached_projects reached
					where reached.session_id = $1 and reached.project_key <> all (public.dispatch_viewer_projects()));
			end`)
	}
	if _, err := RecordSessionUse(context.Background(), database.Pool, SessionUse{Session: "later", Person: "outside"}); err != nil {
		t.Fatalf("record the session's first use: %v", err)
	}
	changeRow(t, database, `insert into session_owners (session_id, login) values ('later', 'outside')`)
	changeRow(t, database, `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('HISTQ', 'person', 'outside', '{"kind":"user","id":"inside"}')`)
	changeRow(t, database, `delete from project_access where project_key = 'HISTQ' and principal = 'outside'`)
	// The pair that the listener's list and a project made private still record.
	changeRow(t, database, `insert into session_reached_projects (session_id, project_key) values ('later', 'HISTQ')`)
	wantHistoricalSession(t, database, "later", "- - outside {} new")
	wantTranscript(t, database, "later", true)
}

func TestAnOlderSessionThatResumesIsMarked(t *testing.T) {
	t.Parallel()
	database := openBeforeHistoricalSessions(t)
	applyHistoricalSessions(t, database)
	migrateAbove(t, database, historicalSessionVersion, latestVersion)
	plantEarlierEvent(t, database, map[string]any{"kind": "session", "id": "actor"})
	plantEarlierEvent(t, database, map[string]any{"kind": "user", "id": "inside", "act": map[string]any{"session": "acting"}})
	changeRow(t, database, `insert into session_owners (session_id, login) values ('tied', 'inside')`)
	for _, session := range []string{"actor", "acting", "tied"} {
		if _, err := RecordSessionUse(context.Background(), database.Pool, SessionUse{Session: session, Person: "outside"}); err != nil {
			t.Fatalf("%s: record the use that makes the row: %v", session, err)
		}
		wantHistoricalSession(t, database, session, "- - - {} seen before")
	}
}

func TestARowIsMarkedByAnOwnerThatCommitsWhileItWaits(t *testing.T) {
	t.Parallel()
	database := openBeforeHistoricalSessions(t)
	applyHistoricalSessions(t, database)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	owner, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Rollback(context.Background())
	if _, err := owner.Exec(ctx, `insert into session_owners (session_id, login) values ('raced', 'inside')`); err != nil {
		t.Fatalf("tie the session to its person: %v", err)
	}
	one, pid := singleConnection(t, database)
	made := make(chan error, 1)
	go func() {
		_, err := one.Pool.Exec(ctx, `insert into agent_sessions (id) values ('raced')`)
		made <- err
	}()
	testwait.UntilBeforeAnswer(t, "the row to wait for the open tie", "the insert of the row", made, func() (bool, bool) {
		queued := pidQueuedBehind(t, owner, int32(pid))
		return queued, queued
	})
	if err := owner.Commit(ctx); err != nil {
		t.Fatalf("commit the tie: %v", err)
	}
	if err := testwait.Receive(t, "the row after the tie's commit", made); err != nil {
		t.Fatalf("make the session's row: %v", err)
	}
	wantHistoricalSession(t, database, "raced", "- - - {} seen before")
}

func TestTheHistoricalMigrationMarksTheRowsItMakes(t *testing.T) {
	t.Parallel()
	database := openBeforeHistoricalSessions(t)
	changeRow(t, database, `insert into agent_sessions (id, person) values ('held', 'inside')`)
	wantHistoricalSession(t, database, "held", "- - inside {} new")
	changeRow(t, database, `insert into route_roster (answered, sessions, sent_at, expires_at) values (true, '[
		{"session_id":"listed","title":"Listed","dir":"/work","machine_id":"m1","host":"h1","roles":[],"capabilities":["btw"],"last_seen":1700000000000,"state":"live"}
	]', now(), now())`)
	applyHistoricalSessions(t, database)
	migrateAbove(t, database, historicalSessionVersion, latestVersion)
	wantHistoricalSession(t, database, "held", "- - inside {} new")
	if _, err := RecordSessionUse(context.Background(), database.Pool, SessionUse{Session: "listed", Person: "outside"}); err != nil {
		t.Fatalf("record a use of the listed session: %v", err)
	}
	wantHistoricalSession(t, database, "listed", "- - outside {} seen before")
}

const liveSessionsEachLocked = `set local lock_timeout = '3s';`

// TestTheRowsOfLiveSessionsHoldUpNoOtherSession applies the migration beside an open write of another session's row.
func TestTheRowsOfLiveSessionsHoldUpNoOtherSession(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, liveSessionRowsVersion-1)
	changeRow(t, database, `insert into agent_sessions (id, person) values ('held', 'inside')`)
	changeRow(t, database, `insert into route_roster (answered, sessions, sent_at, expires_at) values (true, jsonb_build_array(
		'{"session_id":"held"}'::jsonb, '{"session_id":"live"}'::jsonb, '{"session_id":"live"}'::jsonb, '{"session_id":""}'::jsonb, '{"title":"no id"}'::jsonb,
		jsonb_build_object('session_id', repeat('s', $1::integer))), now(), now())`, MaxSessionIDBytes+1)
	ctx := testwait.Context(t)
	other, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(context.Background())
	if _, err := other.Exec(ctx, `insert into agent_sessions (id) values ('other')`); err != nil {
		t.Fatalf("make another session's row: %v", err)
	}
	migration := shippedMigration(t, liveSessionRowsVersion)
	if *historicalSessionControl == "live-lock" {
		migration.SQL = withoutHistoricalMechanism(t, migration.SQL, liveSessionsEachLocked, liveSessionsEachLocked+` lock table public.agent_sessions in exclusive mode nowait;`)
	}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, migration.SQL)
		return err
	}); err != nil {
		t.Fatalf("make the rows of the live sessions beside an open write of another: %v", err)
	}
	if err := other.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wantHistoricalSession(t, database, "held", "- - inside {} new")
	wantHistoricalSession(t, database, "live", "- - - {} seen before")
	wantStoredText(t, database, `select string_agg(id, ' ' order by id) from agent_sessions where id <> $1`, "", "held live other")
}

// TestSessionHistoryIsCompleteOnlyFromAfterALostUse plants rows of before the migration, which nothing has marked: each
// names one person, though something else of the session is older than the row.
func TestSessionHistoryIsCompleteOnlyFromAfterALostUse(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, session, earlier string
	}{
		{"an event of the session", "actor", `insert into events (seq, type, actor, payload, notify, created_at)
			values (0, 'user_state.updated', '{"kind":"session","id":"actor"}', '{}', false, '2020-01-01T00:00:00Z')`},
		{"an event of a person through the session", "acting", `insert into events (seq, type, actor, payload, notify, created_at)
			values (0, 'user_state.updated', '{"kind":"user","id":"outside","act":{"session":"acting"}}', '{}', false, '2020-01-01T00:00:00Z')`},
		{"a tie of the session to a person", "tied", `insert into session_owners (session_id, login, first_at) values ('tied', 'outside', '2020-01-01T00:00:00Z')`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := openBeforeHistoricalSessions(t)
			changeRow(t, database, `insert into agent_sessions (id, person, first_at) values ($1, 'inside', '2020-03-01T00:00:00Z'), ('unused', 'inside', '2020-03-01T00:00:00Z')`, row.session)
			changeRow(t, database, row.earlier)
			applyHistoricalSessions(t, database)
			complete := func(from string) error {
				_, err := database.Pool.Exec(t.Context(), `insert into session_history_complete (complete_from) values ($1::timestamptz)
					on conflict (singleton) do update set complete_from = excluded.complete_from`, from)
				return err
			}
			if err := complete("2020-04-01T00:00:00Z"); err != nil {
				t.Errorf("a record that is complete from after the row on is refused: %v", err)
			}
			for _, from := range []string{"-infinity", "2020-03-01T00:00:00Z"} {
				if err := complete(from); !ReadSQLState(err).Is(pgerrcode.CheckViolation) || !strings.Contains(err.Error(), "the session '"+row.session+"' names one person") {
					t.Errorf("a record that is complete from %s on is answered %v, want a refusal that names %s", from, err, row.session)
				}
			}
			changeRow(t, database, `update agent_sessions set seen_before = true where id = $1`, row.session)
			if err := complete("-infinity"); err != nil {
				t.Errorf("a record over a session that is marked is refused: %v", err)
			}
		})
	}
}

func TestTheKeyFillMarksTheRowItMakes(t *testing.T) {
	t.Parallel()
	database := openBeforeHistoricalSessions(t)
	plantEarlierEvent(t, database, map[string]any{"kind": "session", "id": "wrote", "project": "HISTP"})
	applyHistoricalSessions(t, database)
	wantHistoricalSession(t, database, "wrote", "no row")
	if err := database.fillKeys(testwait.Context(t), discardLog, RowSecurityClasses, rowSecurityKeyFills()[:1]); err != nil {
		t.Fatalf("fill the sessions of the stored events: %v", err)
	}
	wantHistoricalSession(t, database, "wrote", "- - - {HISTP} seen before")
}

func TestANewSessionIsNotMarkedOnceItHasWritten(t *testing.T) {
	t.Parallel()
	database := openBeforeHistoricalSessions(t)
	applyHistoricalSessions(t, database)
	migrateAbove(t, database, historicalSessionVersion, latestVersion)
	use := func(person string) {
		t.Helper()
		if _, err := RecordSessionUse(context.Background(), database.Pool, SessionUse{Session: "fresh", Person: person}); err != nil {
			t.Fatalf("record a use by %s: %v", person, err)
		}
	}
	use("inside")
	wantHistoricalSession(t, database, "fresh", "- - inside {} new")
	changeRow(t, database, `insert into events (seq, type, actor, payload, notify) values (0, 'user_state.updated', '{"kind":"session","id":"fresh"}', '{}', false)`)
	changeRow(t, database, `insert into session_owners (session_id, login) values ('fresh', 'inside')`)
	use("outside")
	wantHistoricalSession(t, database, "fresh", "- - - {} new")
}

func TestARequestThatCannotSeeTheEarlierEventStillMarksTheRow(t *testing.T) {
	t.Parallel()
	database := openBeforeHistoricalSessions(t)
	applyHistoricalSessions(t, database)
	changeRow(t, database, `insert into events (project_key, seq, type, actor, payload, notify) values ('HISTQ', 1, 'project.access_changed',
		'{"kind":"session","id":"hidden"}', '{"project":"HISTQ","change":"person_removed","visibility":"private"}', false)`)
	ctx := testwait.Context(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err := SetViewer(ctx, tx, Viewer{Person: "outside", Sees: []string{"HISTP"}, Open: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	var visible, seen bool
	if err := tx.QueryRow(ctx, `select exists (select from public.events where actor ->> 'id' = 'hidden')`).Scan(&visible); err != nil || visible {
		t.Fatalf("the request sees the private project's event: %t (%v), want false", visible, err)
	}
	if err := tx.QueryRow(ctx, `insert into public.agent_sessions (id, person) values ('hidden', 'outside') returning seen_before`).Scan(&seen); err != nil || !seen {
		t.Errorf("the row that the request made is marked: %t (%v), want true", seen, err)
	}
}

func TestTheReadLoginReadsTheMark(t *testing.T) {
	t.Parallel()
	early := shippedMigration(t, seenBeforeColumnVersion).SQL
	if *historicalSessionControl == "reader-grant" {
		early = withoutHistoricalMechanism(t, early, seenBeforeColumnGranted, `null;`)
	}
	database := openMigratedTestStore(t, seenBeforeColumnVersion-1)
	tx, err := database.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	contentReaderGrantSQL(t, tx, `do $$ begin
		if to_regrole('dispatch_reader') is null then create role dispatch_reader nologin; end if; end $$`)
	contentReaderGrantSQL(t, tx, early)
	var column, table bool
	if err := tx.QueryRow(t.Context(), `select has_column_privilege('dispatch_reader', 'public.agent_sessions', 'seen_before', 'select'),
		has_table_privilege('dispatch_reader', 'public.agent_sessions', 'select')`).Scan(&column, &table); err != nil || !column || table {
		t.Errorf("dispatch_reader reads seen_before=%t and the whole table=%t (%v), want true, false", column, table, err)
	}
}
