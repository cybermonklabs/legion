package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	beforeIssuesSearchSpec     = 20261103070013
	issuesSearchSpec           = 20261105145242
	issuesSearchLatest         = 20261124034909
	embeddingsEnqueueLatest    = 20261128062654
	issuesSearchSpecTriggerOff = 20261228201200
)

func seedIssueWithSpec(t *testing.T, ctx context.Context, store *Store, number int, title, spec string) string {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name)
		select 'CORE', 'Core' where not exists (select 1 from projects where key = 'CORE')
	`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	key := fmt.Sprintf("CORE-%d", number)
	if _, err := store.Pool.Exec(ctx, `
		with i as (
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'CORE', $2, $3, '{"kind":"user","id":"alice"}', $4) returning key
		),
		a as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select $1, 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}' from i returning id
		)
		insert into artifact_versions (artifact_id, number, markdown, authors) select id, 1, $5, '[]' from a
	`, key, number, title, fmt.Sprintf("%d", number), spec); err != nil {
		t.Fatalf("seed issue %s: %v", key, err)
	}
	return key
}

func matchesIssue(t *testing.T, ctx context.Context, store *Store, key, query string) bool {
	t.Helper()
	var matches bool
	if err := store.Pool.QueryRow(ctx,
		`select search @@ websearch_to_tsquery('english', $2) from issues where key = $1`, key, query,
	).Scan(&matches); err != nil {
		t.Fatalf("match %q against %s: %v", query, key, err)
	}
	return matches
}

func rankIssue(t *testing.T, ctx context.Context, store *Store, key, query string) float32 {
	t.Helper()
	var rank float32
	if err := store.Pool.QueryRow(ctx,
		`select ts_rank_cd(search, websearch_to_tsquery('english', $2)) from issues where key = $1`, key, query,
	).Scan(&rank); err != nil {
		t.Fatalf("rank %q against %s: %v", query, key, err)
	}
	return rank
}

func TestIssuesSearchSpecMigrationReindexesTheIssuesStoredBeforeIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, beforeIssuesSearchSpec)
	const spec = "The rhumb lines of the Tyrrhenian portolan cross at Capo Testa.\n"
	key := seedIssueWithSpec(t, ctx, store, 1, "Tide tables for the equinox", spec)
	bare := seedIssueWithSpec(t, ctx, store, 2, "Sailing directions", "   \n")

	if matchesIssue(t, ctx, store, key, "Tyrrhenian") {
		t.Fatal("the issue already matched a word only its spec holds before the migration")
	}
	var beforeBare string
	if err := store.Pool.QueryRow(ctx, `select search::text from issues where key = $1`, bare).Scan(&beforeBare); err != nil {
		t.Fatalf("read the spec-less issue's vector: %v", err)
	}

	nameADefaultAssigneeOnEveryProject(t, store)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("apply the issue-spec search migrations: %v", err)
	}

	if !matchesIssue(t, ctx, store, key, "Tyrrhenian") {
		t.Error("the re-index did not give the issue the words of its primary document")
	}
	if !matchesIssue(t, ctx, store, key, "equinox") {
		t.Error("the re-index dropped the issue's own title from its vector")
	}
	if spec, title := rankIssue(t, ctx, store, key, "Tyrrhenian"), rankIssue(t, ctx, store, key, "equinox"); spec >= title {
		t.Errorf("a spec word ranks %v and a title word %v on the same issue; the spec must rank below the title", spec, title)
	}
	var afterBare string
	if err := store.Pool.QueryRow(ctx, `select search::text from issues where key = $1`, bare).Scan(&afterBare); err != nil {
		t.Fatalf("read the spec-less issue's vector: %v", err)
	}
	if afterBare != beforeBare {
		t.Errorf("an issue whose document holds no text was re-indexed:\n before %s\n after  %s", beforeBare, afterBare)
	}
}

func writeSpecVersion(t *testing.T, ctx context.Context, db interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}, key string, number int, markdown string, createdAt *time.Time) {
	t.Helper()
	if _, err := db.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
		select a.id, $2, $3, '[]', coalesce($4::timestamptz, now())
		from artifacts a where a.issue_key = $1 and a.is_primary
	`, key, number, markdown, createdAt); err != nil {
		t.Fatalf("write version %d of the spec of %s: %v", number, key, err)
	}
}

func TestANewSpecVersionDoesNotBuildItsIssuesSearchWords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedCoreWithADefaultAssignee(t, store)
	key := seedIssueWithSpec(t, ctx, store, 1, "Tide tables for the equinox", "Nothing of note.\n")
	words := func() (vector string, queued int) {
		t.Helper()
		if err := store.Pool.QueryRow(ctx, `
			select search::text, (select count(*) from search_term_queue where kind = 'issue' and issue_key = $1)
			from issues where key = $1`, key).Scan(&vector, &queued); err != nil {
			t.Fatalf("read the issue's words: %v", err)
		}
		return vector, queued
	}

	vector, queued := words()
	writeSpecVersion(t, ctx, store.Pool, key, 2, "The rhumb lines of the Tyrrhenian portolan cross at Capo Testa.", nil)
	if after, afterQueued := words(); after != vector || afterQueued != queued {
		t.Errorf("the version changed the issue's words from %s to %s and queued them %d times, want neither", vector, after, afterQueued-queued)
	}

	if _, err := store.Pool.Exec(ctx, `update issues set title = 'Tide tables for the solstice' where key = $1`, key); err != nil {
		t.Fatalf("retitle the issue: %v", err)
	}
	for _, word := range []string{"solstice", "Tyrrhenian"} {
		if !matchesIssue(t, ctx, store, key, word) {
			t.Errorf("a new title did not build the issue's words from the title and its newest version: %q is not there", word)
		}
	}
}

func TestTheSpecTriggersDownFileBuildsTheWordsWrittenWhileItWasOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, issuesSearchSpecTriggerOff-1)
	seedCoreWithADefaultAssignee(t, store)
	unedited := seedIssueWithSpec(t, ctx, store, 1, "Sailing directions", "The lee shore of Gallura.\n")
	edited := seedIssueWithSpec(t, ctx, store, 2, "Tide tables for the equinox", "Nothing of note.\n")
	straddled := seedIssueWithSpec(t, ctx, store, 3, "Pilot book", "The roads of Porto Torres.\n")
	imported := seedIssueWithSpec(t, ctx, store, 4, "List of lights", "The mole at Alghero.\n")
	function := func() (definition string) {
		t.Helper()
		if err := store.Pool.QueryRow(ctx, `select pg_get_functiondef('artifact_versions_issues_search()'::regprocedure)`).Scan(&definition); err != nil {
			t.Fatalf("read the trigger's function: %v", err)
		}
		return definition
	}
	working := function()
	writer, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a write before the migration: %v", err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	migrateThrough(t, store, issuesSearchSpecTriggerOff)
	off := function()

	writeSpecVersion(t, ctx, store.Pool, edited, 2, "The rhumb lines of the Tyrrhenian portolan cross at Capo Testa.", nil)
	if matchesIssue(t, ctx, store, edited, "Tyrrhenian") {
		t.Fatal("the issue has the version's words before the down file ran")
	}
	rowOf := func(key string) (row string) {
		t.Helper()
		if err := store.Pool.QueryRow(ctx, `select ctid::text || ' ' || xmin::text from issues where key = $1`, key).Scan(&row); err != nil {
			t.Fatalf("read the row version of %s: %v", key, err)
		}
		return row
	}
	uneditedRow := rowOf(unedited)

	createdAt := time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)
	writeSpecVersion(t, ctx, store.Pool, imported, 2, "Leading marks for the Asinara channel.", &createdAt)
	if matchesIssue(t, ctx, store, imported, "Asinara") {
		t.Fatal("the issue has the imported version's words before the down file ran")
	}
	writeSpecVersion(t, ctx, writer, straddled, 2, "Anchorage off the Tavolara light.", nil)

	name := fmt.Sprintf("%d_issues_search_spec_trigger_off.down.sql", issuesSearchSpecTriggerOff)
	text := readMigrationText(t, name)
	conn, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect to run %s: %v", name, err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if err := runDownFile(ctx, conn, name, text); !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("%s beside an open write of a version answered %v, want it to give up its wait for the table", name, err)
	}
	if left := function(); left != off {
		t.Errorf("%s gave up and left the trigger's function as\n%s\nwant it unchanged:\n%s", name, left, off)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the write that began before the migration: %v", err)
	}
	if err := runDownFile(ctx, conn, name, text); err != nil {
		t.Fatalf("run %s: %v", name, err)
	}

	if slices.Contains(recordedVersions(t, store), issuesSearchSpecTriggerOff) {
		t.Errorf("%s left the migration recorded, so the next release would not apply it again", name)
	}
	if restored := function(); restored != working {
		t.Errorf("the down file left the trigger's function as\n%s\nwant the one the migration replaced:\n%s", restored, working)
	}
	if !matchesIssue(t, ctx, store, edited, "Tyrrhenian") {
		t.Error("the down file did not build the words of the version written while the trigger was off")
	}
	if !matchesIssue(t, ctx, store, straddled, "Tavolara") {
		t.Error("the down file did not build the words of the version whose transaction began before the migration")
	}
	if !matchesIssue(t, ctx, store, imported, "Asinara") {
		t.Error("the down file did not build the words of the version imported with an older date after the migration")
	}
	if row := rowOf(unedited); row != uneditedRow {
		t.Errorf("the down file wrote an issue whose search words were current: its row was %s and is %s", uneditedRow, row)
	}
	writeSpecVersion(t, ctx, store.Pool, edited, 3, "Soundings off the Dalmatian coast.", nil)
	if !matchesIssue(t, ctx, store, edited, "Dalmatian") || matchesIssue(t, ctx, store, edited, "Tyrrhenian") {
		t.Error("a version written after the down file did not replace the issue's words")
	}
}

func TestAMultiVersionInsertReVectorsItsIssueOnce(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, setup, versions string
		want, wantAfter       int
	}{
		{"eight versions with markdown", "", `
			select a.id, n, case when n = 9 then 'The rhumb lines of the Tyrrhenian portolan.' else 'Draft ' || n || '.' end, null, '[]'
			from artifacts a cross join generate_series(2, 9) n where a.issue_key = $1 and a.is_primary`, 8, 1},
		{"seven versions with markdown under an image", "", `
			select a.id, n, case when n < 9 then 'Draft ' || n || ' of the Tyrrhenian portolan.' end, case when n = 9 then 'image/png' end, '[]'
			from artifacts a cross join generate_series(2, 9) n where a.issue_key = $1 and a.is_primary`, 7, 1},
		{"a version below the latest the document holds", `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 3, 'Version three of the Tyrrhenian portolan.', '[]' from artifacts a where a.issue_key = $1 and a.is_primary`, `
			select a.id, 2, 'Version two.', null, '[]' from artifacts a where a.issue_key = $1 and a.is_primary`, 1, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			insert := func(t *testing.T, version int) (vector string, reVectors int) {
				t.Helper()
				store := openMigratedTestStore(t, version)
				seedCoreWithADefaultAssignee(t, store)
				key := seedIssueWithSpec(t, ctx, store, 1, "Tide tables for the equinox", "Nothing of note.\n")
				if test.setup != "" {
					if _, err := store.Pool.Exec(ctx, test.setup, key); err != nil {
						t.Fatalf("write the version the insert lands below: %v", err)
					}
				}
				var queued int
				count := `select count(*) from search_term_queue where kind = 'issue' and issue_key = $1`
				if err := store.Pool.QueryRow(ctx, count, key).Scan(&queued); err != nil {
					t.Fatalf("count the issue's queued re-vectors: %v", err)
				}
				if _, err := store.Pool.Exec(ctx,
					`insert into artifact_versions (artifact_id, number, markdown, mime, authors)`+test.versions, key); err != nil {
					t.Fatalf("insert the versions in one statement: %v", err)
				}
				var after int
				if err := store.Pool.QueryRow(ctx, count, key).Scan(&after); err != nil {
					t.Fatalf("count the issue's queued re-vectors: %v", err)
				}
				var current bool
				if err := store.Pool.QueryRow(ctx, `
					select search::text, search = issue_search_vector(key, title, issue_embedding_spec(key))
					from issues where key = $1`, key).Scan(&vector, &current); err != nil {
					t.Fatalf("read the issue's vector: %v", err)
				}
				if !current {
					t.Errorf("the issue's vector %s is not the one its latest version gives", vector)
				}
				return vector, after - queued
			}
			before, beforeCount := insert(t, issuesSearchLatest-1)
			after, afterCount := insert(t, issuesSearchSpecTriggerOff-1)
			if beforeCount != test.want {
				t.Errorf("before 20261124034909 the insert re-vectored the issue %d times, want %d, one for each version with markdown: the count this test reads does not count what it means to", beforeCount, test.want)
			}
			if afterCount != test.wantAfter {
				t.Errorf("the insert re-vectored the issue %d times, want %d", afterCount, test.wantAfter)
			}
			if after != before {
				t.Errorf("the issue's vector after the insert is\n%s\nwant the one the schema before 20261124034909 wrote,\n%s", after, before)
			}
		})
	}
}

func countEmbeddingsEnqueues(t *testing.T, ctx context.Context, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `
		create table embedding_enqueues (kind text not null, id text not null);
		alter function embeddings_enqueue(text, text, text) rename to embeddings_enqueue_uncounted;
		create function embeddings_enqueue(p_kind text, p_id text, p_text text) returns void
		language plpgsql as $$
		begin
		  insert into embedding_enqueues (kind, id) values (p_kind, p_id);
		  perform embeddings_enqueue_uncounted(p_kind, p_id, p_text);
		end $$`); err != nil {
		t.Fatalf("count the calls of embeddings_enqueue: %v", err)
	}
}

func TestTheEnqueueOnceMigrationEnqueuesAMultiVersionInsertOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	before := openMigratedTestStore(t, embeddingsEnqueueLatest-1)
	after := openMigratedTestStore(t, latestVersion)
	for _, store := range []*Store{before, after} {
		seedCoreWithADefaultAssignee(t, store)
		countEmbeddingsEnqueues(t, ctx, store)
	}

	type embedding struct{ text, hash string }
	for i, test := range []struct {
		name, setup, versions string
		want, wantAfter       int
	}{
		{"eight versions with markdown", "", `
			select a.id, n, case when n = 9 then 'The rhumb lines of the Tyrrhenian portolan.' else 'Draft ' || n || '.' end, null, '[]'
			from artifacts a cross join generate_series(2, 9) n where a.issue_key = $1 and a.is_primary`, 8, 1},
		{"seven versions with markdown under an image", "", `
			select a.id, n, case when n < 9 then 'Draft ' || n || ' of the Tyrrhenian portolan.' end, case when n = 9 then 'image/png' end, '[]'
			from artifacts a cross join generate_series(2, 9) n where a.issue_key = $1 and a.is_primary`, 8, 1},
		{"a version below the latest the document holds", `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 3, 'Version three of the Tyrrhenian portolan.', '[]' from artifacts a where a.issue_key = $1 and a.is_primary`, `
			select a.id, 2, 'Version two.', null, '[]' from artifacts a where a.issue_key = $1 and a.is_primary`, 1, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			insert := func(t *testing.T, store *Store) (row embedding, enqueues int) {
				t.Helper()
				key := seedIssueWithSpec(t, ctx, store, i+1, "Tide tables for the equinox", "Nothing of note.\n")
				if test.setup != "" {
					if _, err := store.Pool.Exec(ctx, test.setup, key); err != nil {
						t.Fatalf("write the version the insert lands below: %v", err)
					}
				}
				count := `select count(*) from embedding_enqueues where kind = 'issue' and id = $1`
				var queued int
				if err := store.Pool.QueryRow(ctx, count, key).Scan(&queued); err != nil {
					t.Fatalf("count the issue's enqueues: %v", err)
				}
				if _, err := store.Pool.Exec(ctx,
					`insert into artifact_versions (artifact_id, number, markdown, mime, authors)`+test.versions, key); err != nil {
					t.Fatalf("insert the versions in one statement: %v", err)
				}
				if err := store.Pool.QueryRow(ctx, count, key).Scan(&enqueues); err != nil {
					t.Fatalf("count the issue's enqueues: %v", err)
				}
				var current bool
				if err := store.Pool.QueryRow(ctx, `
					select e.text_snapshot, e.content_hash, e.text_snapshot = issue_embedding_text(i.title, issue_embedding_spec(i.key))
					from embeddings e join issues i on i.key = e.id
					where e.kind = 'issue' and e.id = $1`, key).Scan(&row.text, &row.hash, &current); err != nil {
					t.Fatalf("read the issue's embeddings row: %v", err)
				}
				if !current {
					t.Errorf("the issue's embedding text %q is not the one its latest version gives", row.text)
				}
				return row, enqueues - queued
			}
			beforeRow, beforeCount := insert(t, before)
			afterRow, afterCount := insert(t, after)
			if beforeCount != test.want {
				t.Errorf("before 20261128062654 the insert enqueued the issue %d times, want %d, one for each version: the count this test reads does not count what it means to", beforeCount, test.want)
			}
			if afterCount != test.wantAfter {
				t.Errorf("the insert enqueued the issue %d times, want %d", afterCount, test.wantAfter)
			}
			if afterRow != beforeRow {
				t.Errorf("the issue's embeddings row after the insert is\n%+v\nwant the one the schema before 20261128062654 left,\n%+v", afterRow, beforeRow)
			}
		})
	}
}
