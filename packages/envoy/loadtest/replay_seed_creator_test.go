package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestReplaySeedPreparationRefusesOtherSources(t *testing.T) {
	t.Parallel()
	for _, checksum := range []string{"", strings.Repeat("0", 64), strings.ToUpper(replaySeedDumpSHA256)} {
		if statement, err := replaySeedCreatorSQL(checksum); err == nil || statement != "" {
			t.Errorf("checksum %q produced a statement instead of a source refusal: %v", checksum, err)
		}
	}
}

// openReplaySeedOfItsSession answers a store on a database of t's own at replaySeedSchema holding
// what the replay seed dump holds of its project: LINUX, created by replay-seed's own session as
// Dispatch at that schema recorded the create (its project.created event, whose actor is the
// session acting for nobody), an issue that nobody holds, and a person who has signed in, as each
// user the seed wrote as through the identity header was, who holds no issue of the project.
func openReplaySeedOfItsSession(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.OpenFrom(t, "the replay seed dump's schema, migration 114 (loadtest)", func(databaseURL string) error {
		ctx := context.Background()
		seed, err := store.Open(ctx, databaseURL)
		if err != nil {
			return err
		}
		defer seed.Pool.Close()
		return seed.MigrateThrough(ctx, replaySeedSchema)
	})
	session, err := json.Marshal(map[string]string{"kind": "session", "id": replaySeedActorID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name) values ('LINUX', 'LINUX');
		insert into events (project_key, seq, type, actor, payload, notify, published_at)
			values ('LINUX', 1, 'project.created', `+sqlLiteral(string(session))+`::jsonb, '{"key":"LINUX","name":"LINUX"}', true, now());
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('LINUX-1', 'LINUX', 1, 'Seeded', `+sqlLiteral(string(session))+`::jsonb, 'U');
		insert into people (email) values ('reviewer@example.invalid');
	`); err != nil {
		t.Fatalf("write the replay seed's project as its session created it: %v", err)
	}
	return database
}

// The control uses the same migration runner without fixture preparation, so a pass proves the
// preparation supplies the creator the refusing migration needs rather than suppressing its error.
func TestTheReplaySeedReachesTheMigrateStepWithNothingToRefuse(t *testing.T) {
	t.Parallel()
	t.Run("the old seed is refused", func(t *testing.T) {
		t.Parallel()
		database := openReplaySeedOfItsSession(t)
		err := database.Migrate(context.Background())
		if err == nil || !strings.Contains(err.Error(), "20261111210103 refuses") || !strings.Contains(err.Error(), "LINUX") {
			t.Fatalf("old seed answered %v, want migration 20261111210103's refusal of LINUX", err)
		}
		t.Logf("old seed control: %v", err)
	})
	t.Run("the prepared seed crosses every migration", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := openReplaySeedOfItsSession(t)
		statement, err := replaySeedCreatorSQL(replaySeedDumpSHA256)
		if err != nil {
			t.Fatal(err)
		}
		report, err := prepareReplaySeed(t, database, statement)
		if err != nil {
			t.Fatalf("prepare the verified fixture: %v", err)
		}
		var record struct {
			Ran           bool   `json:"ran"`
			DumpSHA256    string `json:"seed_dump_sha256"`
			Project       string `json:"project"`
			Person        string `json:"person"`
			EventsChanged int    `json:"events_changed"`
		}
		if err := json.Unmarshal(report, &record); err != nil {
			t.Fatalf("decode fixture preparation report: %v", err)
		}
		if !record.Ran || record.DumpSHA256 != replaySeedDumpSHA256 || record.Project != "LINUX" ||
			record.Person != seedPerson || record.EventsChanged != 1 {
			t.Fatalf("wrong fixture preparation record: %s", report)
		}
		t.Logf("fixture preparation: %s", report)
		if err := database.Migrate(ctx); err != nil {
			t.Fatalf("the migrate step refused the prepared seed: %v", err)
		}
		var assignee string
		var signedIn bool
		if err := database.Pool.QueryRow(ctx, `
			select p.default_assignee, exists (select 1 from people person where person.email = p.default_assignee)
			from projects p where p.key = 'LINUX'`).Scan(&assignee, &signedIn); err != nil {
			t.Fatalf("read LINUX's default assignee: %v", err)
		}
		if assignee != seedPerson || !signedIn {
			t.Fatalf("LINUX names %q (signed in: %t), want %q, signed in", assignee, signedIn, seedPerson)
		}
	})
}

func TestReplaySeedPreparationRefusesUnexpectedFixtures(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]string{
		"missing create":          `delete from events where type = 'project.created'`,
		"other actor":             `update events set actor = '{"kind":"session","id":"another-session"}'`,
		"actor with extra fields": `update events set actor = actor || '{"owner":"another-person"}'::jsonb`,
		"another project":         `insert into projects (key, name) values ('OTHER', 'Other')`,
		"no issues":               `delete from issues`,
		"another schema":          `delete from schema_migrations where version = 114`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := openReplaySeedOfItsSession(t)
			if _, err := database.Pool.Exec(t.Context(), change); err != nil {
				t.Fatal(err)
			}
			statement, err := replaySeedCreatorSQL(replaySeedDumpSHA256)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := prepareReplaySeed(t, database, statement); err == nil ||
				!strings.Contains(err.Error(), "replay fixture preparation refuses") {
				t.Fatalf("unexpected fixture was not refused: %v", err)
			}
			var inserted bool
			if err := database.Pool.QueryRow(t.Context(), `select exists (select 1 from people where email = $1)`, seedPerson).Scan(&inserted); err != nil {
				t.Fatal(err)
			}
			if inserted {
				t.Fatal("refused fixture preparation inserted the seed person")
			}
		})
	}
}

func prepareReplaySeed(t *testing.T, database *store.Store, statement string) ([]byte, error) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, isolatedTestDatabaseURL(t, ctx, database))
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	results, err := conn.PgConn().Exec(ctx, statement).ReadAll()
	if err != nil {
		return nil, err
	}
	for _, result := range results {
		if len(result.Rows) == 1 && len(result.Rows[0]) == 1 {
			return result.Rows[0][0], nil
		}
	}
	t.Fatal("fixture preparation returned no report row")
	return nil, nil
}
