package store

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const bothKindsFunctions, bothKindsRepair = 20270101105524, 20270101113000

const endsByKind = `a comment, comment 10: open
a comment, issue 20: open
a message, message 10: 20
a message, message 20: open
an event with a row of each kind, comment 10: 20
an event with a row of each kind, comment 20: open
an event with a row of each kind, message 20: open
became a comment, message 10: 20
became a comment, message 20: open
became a comment, comment 30: 40
became a comment, comment 40: open
starts out of order, message 10: open
starts out of order, comment 20: 30
starts out of order, comment 30: open`

var endsOfOneItem = strings.NewReplacer(
	"became a comment, message 20: open", "became a comment, message 20: 30",
	"starts out of order, message 10: open", "starts out of order, message 10: 30",
).Replace(endsByKind)

func storeWithVersionsOfBothKinds(t *testing.T) *Store {
	t.Helper()
	store := openMigratedTestStore(t, bothKindsFunctions-1)
	execFixture(t, t.Context(), store, "store versions by the functions of the release before", `
		insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
		select kind, id, 'CORE', seq, seq, '2026-11-01T10:00:00Z'::timestamptz + minute * interval '1 minute', 'Text ' || seq, 'event', to_tsvector('english', 'Text ' || seq)
		  from (values (1, 'message', 'became a comment', 10, 10), (2, 'message', 'became a comment', 20, 20),
		               (3, 'comment', 'became a comment', 30, 30), (4, 'comment', 'became a comment', 40, 40),
		               (5, 'comment', 'an event with a row of each kind', 10, 10), (6, 'comment', 'an event with a row of each kind', 20, 20),
		               (7, 'message', 'an event with a row of each kind', 20, 20),
		               (8, 'message', 'a message', 10, 10), (9, 'message', 'a message', 20, 20),
		               (10, 'comment', 'a comment', 10, 10), (11, 'issue', 'a comment', 20, 20),
		               (12, 'message', 'starts out of order', 10, 50), (13, 'comment', 'starts out of order', 20, 40), (14, 'comment', 'starts out of order', 30, 30)) v(place, kind, id, seq, minute)
		 order by place`)
	requireStoredEnds(t, store, "before the migrations", endsByKind)
	return store
}

func storedEnds(t *testing.T, store *Store) (ends, rows string) {
	t.Helper()
	if err := store.Pool.QueryRow(t.Context(), `
		select string_agg(id || ', ' || kind || ' ' || event_seq || ': ' || coalesce(to_char(nullif(ended_at, 'infinity') at time zone 'UTC', 'MI'), 'open'), E'\n' order by id, event_seq, kind),
		       string_agg(ctid::text || ' ' || xmin::text, ' ' order by id, event_seq, kind)
		  from search_text_versions`).Scan(&ends, &rows); err != nil {
		t.Fatal(err)
	}
	return ends, rows
}

func requireStoredEnds(t *testing.T, store *Store, when, want string) {
	t.Helper()
	if ends, _ := storedEnds(t, store); ends != want {
		t.Errorf("%s the stored versions end at the minutes\n%s\nwant\n%s", when, ends, want)
	}
}

func TestTheMigrationEndsTheStoredVersionsOfAMessageAndOfItsCommentAsOneItems(t *testing.T) {
	t.Parallel()
	store := storeWithVersionsOfBothKinds(t)
	if err := store.migrate(t.Context(), migrationsThrough(t, bothKindsRepair)); err != nil {
		t.Fatalf("migrate to %d: %v", bothKindsRepair, err)
	}
	requireStoredEnds(t, store, "after them", endsOfOneItem)

	_, before := storedEnds(t, store)
	sql, err := migrationFiles.ReadFile("migrations/20270101113000_search_text_versions_both_kinds_ends.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	operator, err := pgx.ConnectConfig(t.Context(), store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { operator.Close(context.Background()) })
	if _, err := operator.Exec(t.Context(), string(sql)); err != nil {
		t.Fatalf("run the repair again: %v", err)
	}
	if _, after := storedEnds(t, store); after != before {
		t.Errorf("the repair wrote rows whose ends were right: their places and xmins were %q, and are %q", before, after)
	}
}

// TestTheRepairOfTheEndsGivesWayToASaveThatHoldsItsRow: a save holds a row that the repair must write. The repair
// ends its wait by its own lock_timeout, since the runner here would wait a minute, and the save goes on. The next
// try writes every end. The control is the file without its lock_timeout, which still waits for the save when
// deadlock_timeout has passed.
func TestTheRepairOfTheEndsGivesWayToASaveThatHoldsItsRow(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		givesWay bool
	}{{"the repair", true}, {"control: the repair without its lock_timeout", false}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			store := storeWithVersionsOfBothKinds(t)
			if err := store.migrate(t.Context(), migrationsThrough(t, bothKindsFunctions)); err != nil {
				t.Fatalf("migrate to %d: %v", bothKindsFunctions, err)
			}
			files := migrationsThrough(t, bothKindsRepair)
			if !c.givesWay {
				withoutItsLockTimeout(t, files)
			}
			save, err := store.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { save.Rollback(context.Background()) })
			write := func(seq int) {
				t.Helper()
				if tag, err := save.Exec(t.Context(), `update search_text_versions set body = body || ', saved' where kind = 'message' and id = 'became a comment' and event_seq = $1`, seq); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("the save writes version %d: %v, %v", seq, tag, err)
				}
			}
			write(20)

			fake := underLocking(store, time.Minute)
			migrated := make(chan error, 1)
			go func() { migrated <- store.migrate(context.WithoutCancel(t.Context()), files) }()
			if c.givesWay {
				awaitThePause(t, fake, 1)
			} else {
				testwait.Until(t, "the repair to wait for the save for longer than deadlock_timeout", func() (struct{}, bool) {
					if len(migrated) > 0 {
						t.Fatalf("the repair without its lock_timeout ended while the save held its row: %v", <-migrated)
					}
					var longer bool
					if err := store.Pool.QueryRow(t.Context(), `select coalesce(bool_or(clock_timestamp() - l.waitstart > current_setting('deadlock_timeout')::interval), false)
						from pg_locks l where l.locktype = 'transactionid' and not l.granted and l.pid in (`+runnerBackend+`)`, migrationLockKey).Scan(&longer); err != nil {
						t.Fatal(err)
					}
					return struct{}{}, longer
				})
			}
			write(10)
			if err := save.Commit(t.Context()); err != nil {
				t.Fatalf("commit the save: %v", err)
			}
			if c.givesWay {
				fake.Advance(retryPause(1))
			}
			if err := testwait.Receive(t, "the repair to end once the save committed", migrated); err != nil {
				t.Fatalf("migrate to %d: %v", bothKindsRepair, err)
			}
			requireStoredEnds(t, store, "after the repair", endsOfOneItem)
		})
	}
}

func withoutItsLockTimeout(t *testing.T, files fstest.MapFS) {
	t.Helper()
	for name, file := range files {
		if strings.Contains(name, strconv.Itoa(bothKindsRepair)) {
			before, rest, found := strings.Cut(string(file.Data), "  perform set_config('lock_timeout',")
			_, after, ended := strings.Cut(rest, ";\n")
			if !found || !ended {
				t.Fatalf("%s sets no lock_timeout", name)
			}
			files[name] = &fstest.MapFile{Data: []byte(before + after)}
			return
		}
	}
	t.Fatalf("no file of migration %d", bothKindsRepair)
}
