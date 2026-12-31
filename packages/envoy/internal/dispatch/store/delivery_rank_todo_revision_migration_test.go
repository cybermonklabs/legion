package store

import (
	"context"
	"os"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

const (
	rankTodoVersion = 20261226161300
	rankTodoFile    = "20261226161300_delivery_rank_todo_revision.up.sql"
	// rankTodoBefore is the version of the migration just before rankTodoVersion.
	rankTodoBefore = 20261226121850
	// rankTodoEarlierText is the file's text at the scheduler builds e8dedbad and acbff2a2.
	rankTodoEarlierText = "testdata/20261226161300_delivery_rank_todo_revision.8cf7d6ae.up.sql"
)

func issueRankRevision(t *testing.T, ctx context.Context, db *Store, key string) int64 {
	t.Helper()
	var revision int64
	if err := db.Pool.QueryRow(ctx, `select coalesce((select revision from delivery_rank_issue_revisions where issue_key = $1), 0)`,
		key).Scan(&revision); err != nil {
		t.Fatalf("read %s's rank revision: %v", key, err)
	}
	return revision
}

// rankRevisionTriggers lists the definitions of the triggers on issues that advance an issue's
// rank revision.
func rankRevisionTriggers(t *testing.T, ctx context.Context, db *Store) []string {
	t.Helper()
	rows, err := db.Pool.Query(ctx, `
		select pg_get_triggerdef(t.oid) from pg_trigger t
		where t.tgrelid = 'issues'::regclass and t.tgfoid = 'delivery_rank_issue_revision'::regproc
		order by t.tgname`)
	if err != nil {
		t.Fatalf("read the rank revision triggers: %v", err)
	}
	var definitions []string
	for rows.Next() {
		var definition string
		if err := rows.Scan(&definition); err != nil {
			t.Fatal(err)
		}
		definitions = append(definitions, definition)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return definitions
}

type rankMove struct {
	status   string
	advances int64
}

// checkRankMoves files an issue in backlog, moves it through moves in turn, and checks that each
// move advances its rank revision by exactly the move's count.
func checkRankMoves(t *testing.T, ctx context.Context, db *Store, key string, moves []rankMove) {
	t.Helper()
	execFixture(t, ctx, db, "file "+key, `
		insert into projects (key, name, default_assignee) values ($1, 'Rank', 'alice@example.com') on conflict do nothing`, "RANK")
	execFixture(t, ctx, db, "file "+key, `
		insert into issues (key, project_key, number, title, created_by, rank, status)
		values ($1, 'RANK', (select coalesce(max(number), 0) + 1 from issues where project_key = 'RANK'), $1,
			'{"kind":"user","id":"alice"}', 'R', 'backlog')`, key)
	from := "backlog"
	for _, move := range moves {
		before := issueRankRevision(t, ctx, db, key)
		execFixture(t, ctx, db, "move "+key+" to "+move.status, `update issues set status = $2 where key = $1`, key, move.status)
		if got := issueRankRevision(t, ctx, db, key) - before; got != move.advances {
			t.Errorf("%s from %s to %s advanced its rank revision by %d, want %d", key, from, move.status, got, move.advances)
		}
		from = move.status
	}
}

var rankTodoMoves = []rankMove{
	{status: "todo", advances: 1},
	{status: "in_progress", advances: 1},
	{status: "backlog", advances: 0},
	{status: "done", advances: 1},
}

func TestDeliveryRankTodoRevisionMigrationCompatibility(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	embedded, err := EmbeddedMigrations()
	if err != nil {
		t.Fatalf("the embedded set: %v", err)
	}
	file := embedded[slices.IndexFunc(embedded, func(m pgmigrate.Migration) bool { return m.Version == rankTodoVersion })]
	earlierText, err := os.ReadFile(rankTodoEarlierText)
	if err != nil {
		t.Fatal(err)
	}
	earlier := pgmigrate.Identity{Name: rankTodoFile, Checksum: pgmigrate.Checksum(earlierText)}

	current := openMigratedTestStore(t, rankTodoBefore)
	if err := current.MigrateThrough(ctx, rankTodoVersion); err != nil {
		t.Fatalf("migrate through %d: %v", rankTodoVersion, err)
	}
	want := rankRevisionTriggers(t, ctx, current)

	t.Run("a todo move advances the revision once", func(t *testing.T) {
		if len(want) != 1 {
			t.Fatalf("issues has %d rank revision triggers, want 1: %q", len(want), want)
		}
		checkRankMoves(t, ctx, current, "RANK-1", rankTodoMoves)
	})

	t.Run("a database this text migrated records the text it ran", func(t *testing.T) {
		row := recordedVersion(t, ctx, current, rankTodoVersion)
		if row.Identity != earlier || row.Applied != file.Checksum {
			t.Errorf("schema_migrations records %s applied as %s, want the first identity %s applied as this text %s",
				row.Identity, row.Applied, earlier, file.Checksum)
		}
	})

	t.Run("a database that ran the earlier text boots and has the same one trigger", func(t *testing.T) {
		if !slices.Equal(file.Replaces, []pgmigrate.Identity{earlier}) {
			t.Fatalf("%s replaces %v, want only %s", file.Identity(), file.Replaces, earlier)
		}
		ran := openMigratedTestStore(t, rankTodoBefore)
		if err := ran.migrate(ctx, migrationsWithText(t, rankTodoVersion, rankTodoFile, earlierText)); err != nil {
			t.Fatalf("migrate with the earlier text: %v", err)
		}
		recorded := recordedVersion(t, ctx, ran, rankTodoVersion)
		if err := ran.MigrateThrough(ctx, rankTodoVersion); err != nil {
			t.Fatalf("boot this build on the database the earlier text migrated: %v", err)
		}
		if row := recordedVersion(t, ctx, ran, rankTodoVersion); row != recorded {
			t.Errorf("schema_migrations now records %+v, want the earlier text's row %+v", row, recorded)
		}
		if got := rankRevisionTriggers(t, ctx, ran); !slices.Equal(got, want) {
			t.Fatalf("the earlier text left the triggers\n%q\nwant this text's\n%q", got, want)
		}
		checkRankMoves(t, ctx, ran, "RANK-1", rankTodoMoves)
	})

	t.Run("the down file restores the done-only revision", func(t *testing.T) {
		down, err := migrationFiles.ReadFile("migrations/20261226161300_delivery_rank_todo_revision.down.sql")
		if err != nil {
			t.Fatal(err)
		}
		rolled := openMigratedTestStore(t, rankTodoVersion)
		if _, err := rolled.Pool.Exec(ctx, string(down)); err != nil {
			t.Fatalf("run the down file: %v", err)
		}
		if got := rankRevisionTriggers(t, ctx, rolled); len(got) != 1 {
			t.Fatalf("issues has %d rank revision triggers after the down file, want 1: %q", len(got), got)
		}
		checkRankMoves(t, ctx, rolled, "RANK-1", []rankMove{
			{status: "todo", advances: 0},
			{status: "in_progress", advances: 0},
			{status: "done", advances: 1},
		})
	})
}

func recordedVersion(t *testing.T, ctx context.Context, db *Store, version int) pgmigrate.Recorded {
	t.Helper()
	recorded, err := pgmigrate.ReadRecorded(ctx, db.Pool, "schema_migrations")
	if err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	i := slices.IndexFunc(recorded, func(r pgmigrate.Recorded) bool { return r.Version == version })
	if i < 0 {
		t.Fatalf("schema_migrations records no %d", version)
	}
	return recorded[i]
}
