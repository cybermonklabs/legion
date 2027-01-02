package store

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var demotionSkippingTriggers = []string{
	"artifact_versions_authors_shape",
	"artifact_versions_changed_words",
	"artifact_versions_document_search",
	"artifact_versions_question_revisions_changed",
	"artifact_versions_search",
	"search_coverage_artifact_versions_rows",
	"search_upkeep_artifact_versions_update",
	"zz_row_security_propagate",
	"zz_row_security_stamp",
	"zz_row_security_stamp_unfilled",
}

// Every trigger of artifact_versions that fires on an update is one of
// demotionSkippingTriggers, so a demotion fires nothing that has not been made to answer it.
func TestEveryUpdateTriggerOfArtifactVersionsAnswersADemotion(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, latestVersion)
	rows, err := store.Pool.Query(context.Background(), `
		select t.tgname::text from pg_trigger t
		 where t.tgrelid = 'public.artifact_versions'::regclass and not t.tgisinternal and (t.tgtype & 16) <> 0
		 order by 1`)
	if err != nil {
		t.Fatalf("read the update triggers of artifact_versions: %v", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the update triggers of artifact_versions: %v", err)
	}
	for _, name := range names {
		if !slices.Contains(demotionSkippingTriggers, name) {
			t.Errorf("trigger %s fires on an update of artifact_versions and is none of %v, which answer a demotion", name, demotionSkippingTriggers)
		}
	}
	if len(names) == 0 {
		t.Error("artifact_versions has no update trigger, so the read found nothing to judge")
	}
}

func seedPrimaryDocument(t *testing.T, store *Store, key string, texts ...string) string {
	t.Helper()
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('DEM', 'Demotions', 'alice@d.example')
		on conflict (key) do nothing`); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	var number int
	if _, err := fmt.Sscanf(key, "DEM-%d", &number); err != nil {
		t.Fatalf("read the issue number of %s: %v", key, err)
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'DEM', $2, 'A spec', '{"kind":"user","id":"alice"}', 'U')`, key, number); err != nil {
		t.Fatalf("seed the issue: %v", err)
	}
	var artifactID string
	if err := store.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'DEM', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text`, key).Scan(&artifactID); err != nil {
		t.Fatalf("seed the document: %v", err)
	}
	for i, text := range texts {
		insertDocumentVersion(t, store, artifactID, i+1, text)
	}
	return artifactID
}

func insertDocumentVersion(t *testing.T, store *Store, artifactID string, number int, text string) {
	t.Helper()
	statement, args, err := versions.Insert(versions.InsertParams{
		Columns: "artifact_id, number, authors", Values: "$1::uuid, $2, '[]'",
		Args: []any{artifactID, number}, Markdown: text, SchemaVersion: 1,
	})
	if err != nil {
		t.Fatalf("versions.Insert: %v", err)
	}
	if _, err := store.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("insert version %d: %v", number, err)
	}
}

func transactionWrites(t *testing.T, store *Store, write func(tx pgx.Tx)) map[string][3]int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	before := xactWrites(t, tx)
	write(tx)
	writes := map[string][3]int64{}
	for table, counts := range xactWrites(t, tx) {
		was := before[table]
		if counts != was {
			writes[table] = [3]int64{counts[0] - was[0], counts[1] - was[1], counts[2] - was[2]}
		}
	}
	return writes
}

func xactWrites(t *testing.T, tx pgx.Tx) map[string][3]int64 {
	t.Helper()
	rows, err := tx.Query(context.Background(), `
		select relname::text, n_tup_ins, n_tup_upd, n_tup_del from pg_stat_xact_user_tables
		 where n_tup_ins + n_tup_upd + n_tup_del > 0`)
	if err != nil {
		t.Fatalf("read the transaction's writes: %v", err)
	}
	writes := map[string][3]int64{}
	for rows.Next() {
		var table string
		var counts [3]int64
		if err := rows.Scan(&table, &counts[0], &counts[1], &counts[2]); err != nil {
			t.Fatalf("read the transaction's writes: %v", err)
		}
		writes[table] = counts
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the transaction's writes: %v", err)
	}
	return writes
}

func demote(t *testing.T, tx pgx.Tx, artifactID string, number, base int, text string) int64 {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := tx.QueryRow(ctx, `select id::text from artifact_versions where artifact_id = $1::uuid and number = $2`, artifactID, number).Scan(&id); err != nil {
		t.Fatalf("read version %d's id: %v", number, err)
	}
	sum := sha256.Sum256([]byte(text))
	tag, err := tx.Exec(ctx, versions.DemoteStatement, id, base, string(versions.Encode(text, text)), sum[:], len(text))
	if err != nil {
		t.Fatalf("demote version %d: %v", number, err)
	}
	return tag.RowsAffected()
}

func rowsOf(t *testing.T, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, table string) string {
	t.Helper()
	var rows string
	if err := q.QueryRow(context.Background(), `select coalesce(jsonb_agg(to_jsonb(r) order by to_jsonb(r)::text), '[]')::text from `+pgx.Identifier{table}.Sanitize()+` r`).Scan(&rows); err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	return rows
}

var demotionUntouchedTables = []string{
	"question_document_revisions", "question_owner_revisions", "question_project_revisions", "question_version_revisions",
	"search_coverage_issues", "search_upkeep_marks", "document_search", "document_words", "document_block_versions",
}

// A demotion in a transaction of its own writes one updated artifact_versions row, one
// artifact_version_forms row, its issue's search upkeep slot and the text of the one upkeep mark
// that waits on the version, and nothing else: no question revision, coverage row, upkeep mark,
// document_search row, document_words row or block index row moves. A second demotion of the row writes nothing, and a
// repoint writes form rows alone. Its control, an update that sets markdown to another text, still
// bumps the question revision and refreshes the coverage row.
func TestADemotionWritesOnlyItsRowsItsSlotAndAWaitingMarksText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	text := "# A spec\n\nIt says one thing.\n"
	artifactID := seedPrimaryDocument(t, store, "DEM-1", text, text)
	storeDocumentWords(t, store, artifactID, 2)
	insertDocumentVersion(t, store, artifactID, 3, text)

	untouched := map[string]string{}
	for _, table := range demotionUntouchedTables {
		untouched[table] = rowsOf(t, store.Pool, table)
	}
	var demoted int64
	writes := transactionWrites(t, store, func(tx pgx.Tx) {
		demoted = demote(t, tx, artifactID, 2, 3, text)
		for _, table := range demotionUntouchedTables {
			if rows := rowsOf(t, tx, table); rows != untouched[table] {
				t.Errorf("the demotion moved %s:\n got %s\nwant %s", table, rows, untouched[table])
			}
		}
	})
	if demoted != 1 {
		t.Errorf("the demotion wrote %d form rows, want 1", demoted)
	}
	want := map[string][3]int64{
		"artifact_versions": {0, 1, 0}, "artifact_version_forms": {0, 1, 0},
		"search_upkeep_window_slots": {0, 1, 0}, "search_upkeep_mark_texts": {1, 0, 0},
	}
	if !maps.Equal(writes, want) {
		t.Errorf("a demotion wrote %v (inserted, updated, deleted), want %v", writes, want)
	}

	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	demote(t, tx, artifactID, 2, 3, text)
	demote(t, tx, artifactID, 1, 2, text)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the demotions: %v", err)
	}
	writes = transactionWrites(t, store, func(tx pgx.Tx) {
		if again := demote(t, tx, artifactID, 2, 3, text); again != 0 {
			t.Errorf("a second demotion of version 2 wrote %d form rows", again)
		}
	})
	if len(writes) != 0 {
		t.Errorf("a second demotion of version 2 wrote %v, want nothing", writes)
	}
	writes = transactionWrites(t, store, func(tx pgx.Tx) {
		tag, err := tx.Exec(ctx, versions.RepointStatement, artifactID, 1, 3)
		if err != nil {
			t.Fatalf("repoint: %v", err)
		}
		if tag.RowsAffected() != 1 {
			t.Errorf("the repoint moved %d members, want 1", tag.RowsAffected())
		}
	})
	if want := map[string][3]int64{"artifact_version_forms": {0, 1, 0}}; !maps.Equal(writes, want) {
		t.Errorf("a repoint wrote %v, want %v", writes, want)
	}

	writes = transactionWrites(t, store, func(tx pgx.Tx) {
		if _, err := tx.Exec(ctx, `update artifact_versions set markdown = $2 where artifact_id = $1::uuid and number = 3`,
			artifactID, "# Another text\n"); err != nil {
			t.Fatalf("rewrite version 3's markdown: %v", err)
		}
	})
	if writes["question_version_revisions"][0] == 0 {
		t.Errorf("the control's rewrite of markdown wrote %v, with no question revision", writes)
	}
	if counts := writes["search_coverage_issues"]; counts[0]+counts[1] == 0 {
		t.Errorf("the control's rewrite of markdown wrote %v, with no coverage row", writes)
	}
}

func ownedMark(t *testing.T, store *Store, artifactID string) *struct {
	owedAt  time.Time
	claimed bool
} {
	t.Helper()
	var mark struct {
		owedAt  time.Time
		claimed bool
	}
	err := store.Pool.QueryRow(context.Background(), `
		select owed_at, claimed_until is not null from artifact_version_pass_owed where artifact_id = $1::uuid`, artifactID).Scan(&mark.owedAt, &mark.claimed)
	if err == pgx.ErrNoRows {
		return nil
	}
	if err != nil {
		t.Fatalf("read the mark: %v", err)
	}
	return &mark
}

// Each insert of a document version stamps its document's owed mark of the version pass, once a
// document: a second insert moves the stamp forward and clears a claim. A file version's insert
// marks nothing, and versions.DeleteVersionsOf deletes the mark with the versions.
func TestAVersionInsertMarksItsDocumentOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	artifactID := seedPrimaryDocument(t, store, "DEM-2", "# One\n")
	first := ownedMark(t, store, artifactID)
	if first == nil || first.claimed {
		t.Fatalf("after one insert the mark is %+v, want one unclaimed mark", first)
	}
	if _, err := store.Pool.Exec(ctx, `update artifact_version_pass_owed set claimed_until = now() + interval '5 minutes' where artifact_id = $1::uuid`, artifactID); err != nil {
		t.Fatalf("claim the mark: %v", err)
	}
	insertDocumentVersion(t, store, artifactID, 2, "# Two\n")
	second := ownedMark(t, store, artifactID)
	if second == nil || second.claimed || !second.owedAt.After(first.owedAt) {
		t.Fatalf("after a second insert the mark is %+v, before it %+v; want a later stamp and no claim", second, first)
	}
	var marks int
	if err := store.Pool.QueryRow(ctx, `select count(*) from artifact_version_pass_owed where artifact_id = $1::uuid`, artifactID).Scan(&marks); err != nil || marks != 1 {
		t.Fatalf("the document has %d marks, %v; want 1", marks, err)
	}

	var fileID string
	if err := store.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('DEM-2', 'DEM', 'picture', 'picture.png', 'file', '{"kind":"user","id":"alice"}')
		returning id::text`).Scan(&fileID); err != nil {
		t.Fatalf("seed a file: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256)
		values ($1::uuid, 1, '\x0102'::bytea, 'image/png', 2, 'abcd')`, fileID); err != nil {
		t.Fatalf("insert a file version: %v", err)
	}
	if mark := ownedMark(t, store, fileID); mark != nil {
		t.Errorf("a file version's insert marked its artifact owed: %+v", mark)
	}

	if _, err := store.Pool.Exec(ctx, versions.DeleteVersionsOf, artifactID); err != nil {
		t.Fatalf("delete the versions: %v", err)
	}
	if mark := ownedMark(t, store, artifactID); mark != nil {
		t.Errorf("the mark %+v outlives the document's versions", mark)
	}
}

// An earlier build left a version and its form without keys. Their demotion gives both their keys and writes the same rows as
// that of a version with keys.
func TestADemotionOfAVersionWithoutKeysWritesOnlyItsRowsItsSlotAndAWaitingMarksText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	text := "# A spec\n\nIt says one thing.\n"
	artifactID := seedPrimaryDocument(t, store, "DEM-1", text, text, text)
	const keys = `select coalesce(v.project_key, '-') || ' ' || coalesce(f.project_key, '-') from artifact_versions v
		join artifact_version_forms f on f.version_id = v.id where v.artifact_id = $1::uuid and v.number = 2`
	keysOf := func(tx pgx.Tx) (held string) {
		t.Helper()
		if err := tx.QueryRow(ctx, keys, artifactID).Scan(&held); err != nil {
			t.Fatalf("read the keys of version 2 and its form: %v", err)
		}
		return held
	}
	if err := pgx.BeginFunc(ctx, store.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`set local session_replication_role = replica`,
			`update artifact_version_forms set project_key = null, owner = null where version_id in (select id from artifact_versions where number = 2)`,
			`update artifact_versions set project_key = null, owner = null where number = 2`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		if held := keysOf(tx); held != "- -" {
			t.Fatalf("version 2 and its form still hold the keys %q", held)
		}
		return nil
	}); err != nil {
		t.Fatalf("take the keys of version 2 and its form away: %v", err)
	}

	writes := transactionWrites(t, store, func(tx pgx.Tx) {
		demote(t, tx, artifactID, 2, 3, text)
		if held := keysOf(tx); held != "DEM DEM" {
			t.Errorf("after the demotion version 2 and its form hold the keys %q, want DEM on both", held)
		}
	})
	want := map[string][3]int64{
		"artifact_versions": {0, 1, 0}, "artifact_version_forms": {0, 1, 0},
		"search_upkeep_window_slots": {0, 1, 0}, "search_upkeep_mark_texts": {1, 0, 0},
	}
	if !maps.Equal(writes, want) {
		t.Errorf("the demotion of a version without keys wrote %v (inserted, updated, deleted), want %v", writes, want)
	}
}
