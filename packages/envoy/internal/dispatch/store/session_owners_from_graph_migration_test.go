package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const sessionOwnersFromGraphVersion = 20261227200614

// TestTheSessionOwnersBackfillTiesEachSessionTheGraphProvedToItsPerson: before Dispatch tied a
// session to its person at each verification of a broker-issued token, the graph recorded each
// proved write as a session's alias_of tuple to the person. The migration writes a session_owners
// row for each missing pair whose newest tuple stands, and restores a return to a previous owner
// that the old writer missed. A retracted alias creates no row and a newer live tie stays newest.
func TestTheSessionOwnersBackfillTiesEachSessionTheGraphProvedToItsPerson(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openMigratedTestStore(t, sessionOwnersFromGraphVersion-1)
	early := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	later := early.Add(48 * time.Hour)
	tiedAt := early.Add(24 * time.Hour)
	for _, tuple := range []struct {
		session, person string
		at              time.Time
		asserted        bool
	}{
		{"ses-proved-twice", "alice", early, true},
		{"ses-proved-twice", "alice", later, true},
		{"ses-retracted", "bob", early, true},
		{"ses-retracted", "bob", later, false},
		{"ses-already-tied", "carol", later, true},
		{"ses-given-on", "alice", early, true},
		{"ses-given-on", "dave", later, true},
		{"ses-returned", "alice", later, true},
		{"ses-returned", "bob", tiedAt, true},
		{"ses-live-proof", "dave", early, true},
		{"ses-live-proof", "alice", tiedAt, true},
	} {
		if _, err := st.Pool.Exec(ctx, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('session', $1, 'alias_of', 'person', $2, $3, '{"kind":"session"}'::jsonb, 0, $4)
		`, tuple.session, tuple.person, tuple.at, tuple.asserted); err != nil {
			t.Fatalf("seed the graph's alias of %s to %s: %v", tuple.session, tuple.person, err)
		}
	}
	if _, err := st.Pool.Exec(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('comment', 'a-comment', 'authored_by', 'person', 'erin', $1, '{"kind":"user"}'::jsonb, 0)
	`, later); err != nil {
		t.Fatalf("seed a tuple into a person that is no session's alias: %v", err)
	}
	if _, err := st.Pool.Exec(ctx, `insert into session_owners (session_id, login, first_at) values
		('ses-already-tied', 'carol', $2),
		('ses-returned', 'alice', $1), ('ses-returned', 'bob', $2),
		('ses-live-proof', 'dave', $3)`, early, tiedAt, later); err != nil {
		t.Fatalf("seed the tie a broker token wrote: %v", err)
	}

	// The step applies the backfill alone, from the migration set the template was built from
	// (migratedTemplates), which this binary has loaded already. Loading the shipped set again
	// (shippedMigrations, pgmigrate.Load) took about 10 s with -race, as long as the template, and
	// walking it from version 0 rechecked each of the ~850 recorded migrations in a transaction of
	// its own: together they put this test past the 60 s case limit on a loaded runner.
	var applied []string
	if err := applyAboveWith(context.Background(), st, migratedTemplates.migrations(t), sessionOwnersFromGraphVersion-1, sessionOwnersFromGraphVersion,
		func(s *Store, ctx context.Context, all []pgmigrate.Migration, migration pgmigrate.Migration) error {
			applied = append(applied, migration.Name)
			return s.applyMigration(ctx, all, migration)
		}); err != nil {
		t.Fatal(err)
	}
	if len(applied) != 1 {
		t.Fatalf("the backfill step applied %d migrations, want the backfill alone: %q", len(applied), applied)
	}

	rows, err := st.Pool.Query(ctx, `select session_id, login, first_at from session_owners order by session_id, login, first_at`)
	if err != nil {
		t.Fatalf("read session_owners: %v", err)
	}
	var got []string
	for rows.Next() {
		var session, login string
		var at time.Time
		if err := rows.Scan(&session, &login, &at); err != nil {
			t.Fatalf("scan a session_owners row: %v", err)
		}
		got = append(got, session+" "+login+" "+at.UTC().Format(time.RFC3339))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read session_owners: %v", err)
	}
	want := []string{
		"ses-already-tied carol " + tiedAt.Format(time.RFC3339),
		"ses-given-on alice " + early.Format(time.RFC3339),
		"ses-given-on dave " + later.Format(time.RFC3339),
		"ses-live-proof alice " + tiedAt.Format(time.RFC3339),
		"ses-live-proof dave " + later.Format(time.RFC3339),
		"ses-proved-twice alice " + later.Format(time.RFC3339),
		"ses-returned alice " + early.Format(time.RFC3339),
		"ses-returned alice " + later.Format(time.RFC3339),
		"ses-returned bob " + tiedAt.Format(time.RFC3339),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("session_owners after the backfill = %q, want %q", got, want)
	}
}
