package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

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

func seedManifestOf(t *testing.T, sum string, facts map[string]any) (*seedManifest, []byte) {
	t.Helper()
	seed := map[string]any{"dump_sha256": sum, "parts": []any{map[string]any{"file": "seed.part00", "sha256": strings.Repeat("a", 64), "bytes": 1}}}
	maps.Copy(seed, facts)
	raw, err := json.Marshal(map[string]any{"schema": 1, "window": map[string]any{"to": "2026-10-26T23:34:00Z"}, "seed": seed})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "replay-given.json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	m, _, err := readSeedManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	return m, raw
}

func TestAReplaySeedIsKnownAsARepositorysManifestNamesIt(t *testing.T) {
	t.Parallel()
	october, made, unknown := strings.Repeat("1", 64), strings.Repeat("2", 64), strings.Repeat("3", 64)
	prepared := map[string]any{"creator_event_prepared": true, "unindexed_documents": 7}
	_, octobers := seedManifestOf(t, october, nil)
	_, mades := seedManifestOf(t, made, prepared)
	named := fstest.MapFS{"replay-a.json": {Data: octobers}, "replay-b.json": {Data: mades}, "replay-none.json": {Data: []byte(`{"schema": 1, "seed": null}`)}}
	for _, tc := range []struct {
		name, sum string
		facts     map[string]any
		want      string
	}{
		{"the prepared seed", made, prepared, ""},
		{"the seed with no new field", october, nil, ""},
		{"a checksum that no manifest names", unknown, prepared, unknown},
		{"a seed that its manifest does not call prepared", october, map[string]any{"creator_event_prepared": true}, "seed.creator_event_prepared"},
		{"another count of documents", made, map[string]any{"creator_event_prepared": true, "unindexed_documents": 9}, "seed.unindexed_documents"},
		{"no count of documents", made, map[string]any{"creator_event_prepared": true}, "seed.unindexed_documents"},
	} {
		m, _ := seedManifestOf(t, tc.sum, tc.facts)
		err := refuseUnnamedSeed(named, m)
		if tc.want == "" && err != nil {
			t.Errorf("%s was refused: %v", tc.name, err)
		}
		if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s answered %v; want a refusal that says %q", tc.name, err, tc.want)
		}
	}
	m, _ := seedManifestOf(t, replaySeedDumpSHA256, nil)
	if err := refuseUnnamedSeed(replaySeedManifests, m); err != nil {
		t.Errorf("loadgen does not know the seed of the repository's own manifest: %v", err)
	}
}

func TestASeedsSourceRecordHoldsTheManifestsCountOfUnindexedDocuments(t *testing.T) {
	t.Parallel()
	for name, facts := range map[string]map[string]any{"a manifest with no count": nil, "a manifest with a count": {"unindexed_documents": 7}} {
		m, raw := seedManifestOf(t, strings.Repeat("1", 64), facts)
		written, err := json.Marshal(seedSource(m, raw, "replay-given.json", "EXAMPLE-639", time.Now(), time.Now()))
		if err != nil {
			t.Fatal(err)
		}
		if got, want := strings.Contains(string(written), `"unindexed_documents":7`), facts != nil; got != want || strings.Contains(string(written), "unindexed_documents") != want {
			t.Errorf("%s: the copy's source is %s", name, written)
		}
	}
}

func runReplaySeedScripts(ctx context.Context, database *store.Store, names ...string) error {
	for _, name := range names {
		script, err := os.ReadFile(filepath.Join("testdata", "replay-seed", name))
		if err != nil {
			return err
		}
		if err := storetest.RunScript(ctx, database.Pool, string(script)); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

func nameTheProjectsDefaultAssignee(ctx context.Context, database *store.Store) error {
	return runReplaySeedScripts(ctx, database, "0116_project_default_assignee.up.sql", "20261111210103_projects_default_assignee_not_null.up.sql")
}

func openReplaySeedOfItsSession(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.OpenFrom(t, "the replay seed dump's schema, migration 114 (loadtest)", func(databaseURL string) error {
		ctx := context.Background()
		seed, err := store.Open(ctx, databaseURL)
		if err != nil {
			return err
		}
		defer seed.Pool.Close()
		return runReplaySeedScripts(ctx, seed, "tables-at-0114.sql")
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

// The control runs the same migrations without the fixture's preparation, so a pass proves the
// preparation supplies the creator the refusing migration needs rather than suppressing its error.
// The migrations are those of the release that an old database must cross first
// (store.ReleasesWithCoveredFiles): this tree's runner refuses the seed
// (TestThisTreesMigrationsRefuseTheReplaySeedsAge).
func TestThePreparedReplaySeedNamesItsProjectsDefaultAssignee(t *testing.T) {
	t.Parallel()
	t.Run("the old seed is refused", func(t *testing.T) {
		t.Parallel()
		database := openReplaySeedOfItsSession(t)
		err := nameTheProjectsDefaultAssignee(t.Context(), database)
		if err == nil || !strings.Contains(err.Error(), "20261111210103 refuses") || !strings.Contains(err.Error(), "LINUX") {
			t.Fatalf("old seed answered %v, want migration 20261111210103's refusal of LINUX", err)
		}
		t.Logf("old seed control: %v", err)
	})
	t.Run("the prepared seed crosses the migration that refuses the old one", func(t *testing.T) {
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
		if err := nameTheProjectsDefaultAssignee(ctx, database); err != nil {
			t.Fatalf("the migration refused the prepared seed: %v", err)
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

func TestThisTreesMigrationsRefuseTheReplaySeedsAge(t *testing.T) {
	t.Parallel()
	err := openReplaySeedOfItsSession(t).Migrate(t.Context())
	if err == nil || !strings.Contains(err.Error(), "none applied") || !strings.Contains(err.Error(), store.ReleasesWithCoveredFiles) {
		t.Fatalf("the replay seed's database answered this tree's migrations with %v, want a refusal that names %s", err, store.ReleasesWithCoveredFiles)
	}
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
