package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRetainedDocumentRevisionMigrationMatchesCanonicalSources(t *testing.T) {
	for _, direction := range []string{"up", "down"} {
		t.Run(direction, func(t *testing.T) {
			var rendered string
			var err error
			if direction == "up" {
				rendered, err = RowSecurityDocumentRevisionsSQL()
			} else {
				rendered, err = RowSecurityDocumentRevisionsDownSQL()
			}
			if err != nil {
				t.Fatal(err)
			}
			path := "migrations/20261226000502_retained_document_revisions." + direction + ".sql"
			var stored []byte
			if *updateContentRowSecurity {
				if err := os.WriteFile(path, []byte(rendered), 0o644); err != nil {
					t.Fatal(err)
				}
				stored, err = os.ReadFile(path)
			} else {
				stored, err = migrationFiles.ReadFile(path)
			}
			if err != nil {
				t.Fatal(err)
			}
			if string(stored) != rendered {
				t.Fatalf("%s differs from the canonical retained-document revision builder", path)
			}
		})
	}
}

func TestRetainedDocumentRevisionsFollowLiveScopeAndActualRemoval(t *testing.T) {
	database := openTestStore(t)
	seedContentProjects(t, database)
	ctx := t.Context()
	const document = "a1000000-0000-4000-8000-000000000001"
	contentExec(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, 'conversation', 'empty-revision-document', 'Empty revision document', 'doc', '{"kind":"user","id":"carol","project":"SEEDA"}')`, document)
	contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, '', '[{"kind":"user","id":"carol","project":"SEEDA"}]')`, document)
	contentExec(t, database, `select question_owner_bump(null, $1::uuid)`, document)
	retainedRevisionKeys(t, database, document, "SEEDA", "")
	retainedRevisionRead(t, database, document, Viewer{Person: "carol", Sees: []string{"SEEDA"}}, true)
	retainedRevisionRead(t, database, document, Viewer{Person: "dave", Sees: []string{"SEEDB"}}, false)
	before := retainedRevisionSums(t, database, document)
	contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 2, '', '[{"kind":"user","id":"dave","project":"SEEDB"}]')`, document)
	moved := retainedRevisionSums(t, database, document)
	if moved != [3]int64{before[0] + 1, before[1] + 1, before[2]} {
		t.Fatalf("a second version changed revision sums from %v to %v", before, moved)
	}
	retainedRevisionKeys(t, database, document, "SEEDB", "")
	retainedRevisionRead(t, database, document, Viewer{Person: "carol", Sees: []string{"SEEDA"}}, false)
	retainedRevisionRead(t, database, document, Viewer{Person: "dave", Sees: []string{"SEEDB"}}, true)
	for range 3 {
		contentExec(t, database, `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1), question_owner_bump(null, $1::uuid)`, document)
	}
	folded := retainedRevisionSums(t, database, document)
	if folded != [3]int64{moved[0] + 3, moved[1] + 3, moved[2] + 3} {
		t.Fatalf("live identity-and-weight folds changed %v to %v", moved, folded)
	}
	retainedRevisionKeys(t, database, document, "SEEDB", "")
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from artifact_versions where artifact_id = $1`, document); err != nil {
			return err
		}
		var premature int
		if err := tx.QueryRow(ctx, `select count(*) from question_document_removals where artifact_id = $1`, document).Scan(&premature); err != nil {
			return err
		}
		if premature != 0 {
			return fmt.Errorf("deleting a version recorded %d document removals", premature)
		}
		for _, table := range retainedDocumentRevisionTables {
			var misplaced int
			if err := tx.QueryRow(ctx, `select count(*) from public.`+table+` where artifact_id = $1 and (project_key is distinct from 'SEEDB' or owner is not null)`, document).Scan(&misplaced); err != nil {
				return err
			}
			if misplaced != 0 {
				return fmt.Errorf("%s lost live-document placement before the artifact delete", table)
			}
		}
		_, err := tx.Exec(ctx, `delete from artifacts where id = $1`, document)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	removed := retainedRevisionSums(t, database, document)
	if removed != [3]int64{folded[0] + 1, folded[1] + 2, folded[2]} {
		t.Fatalf("versions-then-artifact removal changed %v to %v", folded, removed)
	}
	contentWant(t, database, `select count(*)::text from question_document_removals where artifact_id = '`+document+`'`, "1")
	retainedRevisionKeys(t, database, document, "", "deployment")
	retainedRevisionRead(t, database, document, Viewer{Person: "carol", Sees: []string{"SEEDA", "SEEDB"}}, false)
	retainedRevisionRead(t, database, document, Viewer{Person: "carol", Open: true}, true)
	for range 3 {
		contentExec(t, database, `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1), question_owner_bump(null, $1::uuid)`, document)
	}
	if got := retainedRevisionSums(t, database, document); got != [3]int64{removed[0] + 3, removed[1] + 3, removed[2] + 3} {
		t.Fatalf("removed identity-and-weight folds changed %v to %v", removed, got)
	}
	retainedRevisionKeys(t, database, document, "", "deployment")
	retainedRevisionRead(t, database, document, Viewer{Person: "carol", Open: true}, true)
	retainedRevisionRead(t, database, document, Viewer{Person: "carol", Sees: []string{"SEEDA", "SEEDB"}}, false)
}

<<<<<<< 05a4f6ee
func TestRetainedDocumentRevisionsFollowNewConversationVersionAndActualRemoval(t *testing.T) {
	database := openTestStore(t)
	seedContentProjects(t, database)
	ctx := t.Context()
	const document = "a1000000-0000-4000-8000-000000000001"
	contentExec(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, 'conversation', 'empty-revision-document', 'Empty revision document', 'doc', '{"kind":"user","id":"carol","project":"SEEDA"}')`, document)
	contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, '', '[{"kind":"user","id":"carol","project":"SEEDA"}]')`, document)
	contentExec(t, database, `select question_owner_bump(null, $1::uuid)`, document)
	retainedRevisionKeys(t, database, document, "SEEDA", "")
	retainedRevisionRead(t, database, document, Viewer{Person: "carol", Sees: []string{"SEEDA"}}, true)
	retainedRevisionRead(t, database, document, Viewer{Person: "dave", Sees: []string{"SEEDB"}}, false)
	before := retainedRevisionSums(t, database, document)
	contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 2, '', '[{"kind":"user","id":"dave","project":"SEEDB"}]')`, document)
	moved := retainedRevisionSums(t, database, document)
	if moved != [3]int64{before[0] + 1, before[1] + 1, before[2]} {
		t.Fatalf("a second version changed revision sums from %v to %v", before, moved)
	}
	retainedRevisionKeys(t, database, document, "SEEDB", "")
	retainedRevisionRead(t, database, document, Viewer{Person: "carol", Sees: []string{"SEEDA"}}, false)
	retainedRevisionRead(t, database, document, Viewer{Person: "dave", Sees: []string{"SEEDB"}}, true)
	for range 3 {
		contentExec(t, database, `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1), question_owner_bump(null, $1::uuid)`, document)
	}
	folded := retainedRevisionSums(t, database, document)
	if folded != [3]int64{moved[0] + 3, moved[1] + 3, moved[2] + 3} {
		t.Fatalf("live identity-and-weight folds changed %v to %v", moved, folded)
	}
	retainedRevisionKeys(t, database, document, "SEEDB", "")
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from artifact_versions where artifact_id = $1`, document); err != nil {
			return err
		}
		var premature int
		if err := tx.QueryRow(ctx, `select count(*) from question_document_removals where artifact_id = $1`, document).Scan(&premature); err != nil {
			return err
		}
		if premature != 0 {
			return fmt.Errorf("deleting a version recorded %d document removals", premature)
		}
		for _, table := range retainedDocumentRevisionTables {
			var misplaced int
			if err := tx.QueryRow(ctx, `select count(*) from public.`+table+` where artifact_id = $1 and (project_key is distinct from 'SEEDB' or owner is not null)`, document).Scan(&misplaced); err != nil {
				return err
			}
			if misplaced != 0 {
				return fmt.Errorf("%s lost live-document placement before the artifact delete", table)
			}
		}
		_, err := tx.Exec(ctx, `delete from artifacts where id = $1`, document)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	removed := retainedRevisionSums(t, database, document)
	if removed != [3]int64{folded[0] + 1, folded[1] + 2, folded[2]} {
		t.Fatalf("versions-then-artifact removal changed %v to %v", folded, removed)
	}
	contentWant(t, database, `select count(*)::text from question_document_removals where artifact_id = '`+document+`'`, "1")
	retainedRevisionKeys(t, database, document, "", "deployment")
	retainedRevisionRead(t, database, document, Viewer{Person: "carol", Sees: []string{"SEEDA", "SEEDB"}}, false)
	retainedRevisionRead(t, database, document, Viewer{Person: "carol", Open: true}, true)
	for range 3 {
		contentExec(t, database, `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1), question_owner_bump(null, $1::uuid)`, document)
	}
	if got := retainedRevisionSums(t, database, document); got != [3]int64{removed[0] + 3, removed[1] + 3, removed[2] + 3} {
		t.Fatalf("removed identity-and-weight folds changed %v to %v", removed, got)
	}
	retainedRevisionKeys(t, database, document, "", "deployment")
	retainedRevisionRead(t, database, document, Viewer{Person: "carol", Open: true}, true)
	retainedRevisionRead(t, database, document, Viewer{Person: "carol", Sees: []string{"SEEDA", "SEEDB"}}, false)
}

func TestCombinedContentRemovalOnlyBumpsASurvivingIssue(t *testing.T) {
	var legacyMessages string
	for _, scenario := range []struct {
		name           string
		removeIssue    bool
		bumpFirst      bool
		legacyMessages bool
	}{
		{name: "live-issue"},
		{name: "combined-delete", removeIssue: true},
		{name: "same-transaction-bump-and-combined-delete", removeIssue: true, bumpFirst: true},
		{name: "legacy-message-live-issue", legacyMessages: true},
		{name: "legacy-message-combined-delete", removeIssue: true, legacyMessages: true},
	} {
		if scenario.legacyMessages && legacyMessages == "" {
			legacyMessages = legacyMessagesDatabase(t)
		}
		t.Run(scenario.name, func(t *testing.T) {
			ctx := t.Context()
			var database *Store
			if scenario.legacyMessages {
				database = openTemplateCopy(t, adminDatabaseURL(t), legacyMessages)
				if _, err := database.Pool.Exec(ctx, testdb.WithRoleStatementTimeout(database.Pool.Config().ConnConfig.Database, RoleStatementTimeout)); err != nil {
					t.Fatal(err)
				}
			} else {
				database = openTestStore(t)
			}
			seedContentProjects(t, database)
			const document = "a1000000-0000-4000-8000-000000000007"
			contentExec(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ($1, 'KEYCASE-1', 'SEEDA', 'primary-removal', 'Primary removal', 'doc', true, '{"kind":"user","id":"carol"}')`, document)
			contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, '')`, document)
			contentExec(t, database, `select question_owner_bump(null, $1::uuid)`, document)
			contentExec(t, database, `insert into asks (issue_key, author, question)
				values ('KEYCASE-1', '{"kind":"user","id":"carol"}', 'Removed ask?')`)
			contentExec(t, database, `insert into asks (artifact_id, author, question)
				values ($1, '{"kind":"user","id":"carol"}', 'Removed document ask?')`, document)
			contentExec(t, database, `insert into comments (issue_key, author, body)
				values ('KEYCASE-1', '{"kind":"user","id":"carol"}', 'Removed comment')`)
			contentExec(t, database, `insert into comments (artifact_id, author, body)
				values ($1, '{"kind":"user","id":"carol"}', 'Removed document comment')`, document)
			contentExec(t, database, `insert into messages (issue_key, author, body)
				values ('KEYCASE-1', '{"kind":"user","id":"carol"}', 'Removed message')`)
			before := retainedRevisionSums(t, database, document)
			var ownerBefore int64
			if err := database.Pool.QueryRow(ctx, `select coalesce(sum(weight), 0)::bigint from question_owner_revisions where issue_key = 'KEYCASE-1'`).Scan(&ownerBefore); err != nil {
				t.Fatal(err)
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			if scenario.bumpFirst {
				if _, err := tx.Exec(ctx, `select question_owner_bump('KEYCASE-1', null)`); err != nil {
					t.Fatal(err)
				}
			}
			statement := `with removed_versions as (delete from artifact_versions where artifact_id = $1),
				removed_artifacts as (delete from artifacts where id = $1),
				removed_asks as (delete from asks where issue_key = 'KEYCASE-1' or artifact_id = $1),
				removed_comments as (delete from comments where issue_key = 'KEYCASE-1' or artifact_id = $1)`
			if scenario.removeIssue {
				statement += `, removed_issues as (delete from issues where key = 'KEYCASE-1')`
			}
			statement += `, removed_messages as (delete from messages where issue_key = 'KEYCASE-1') select 1`
			if _, err := tx.Exec(ctx, statement, document); err != nil {
				t.Fatal(err)
			}
			var proof int
			if err := tx.QueryRow(ctx, `select count(*) from question_document_removals where artifact_id = $1 and removed_xid = pg_current_xact_id()`, document).Scan(&proof); err != nil || proof != 1 {
				t.Fatalf("actual removal proof in the deleting transaction = %d (%v), want one", proof, err)
			}
			if _, err := tx.Exec(ctx, `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1)`, document); err != nil {
				t.Fatal(err)
			}
			if scenario.removeIssue {
				child, err := tx.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				_, bumpErr := child.Exec(ctx, `select question_owner_bump('KEYCASE-1', null)`)
				if err := child.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				var postgres *pgconn.PgError
				if !errors.As(bumpErr, &postgres) || postgres.Code != pgerrcode.ForeignKeyViolation {
					t.Fatalf("direct bump of the removed issue returned %v, want missing-parent refusal", bumpErr)
				}
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if got := retainedRevisionSums(t, database, document); got != [3]int64{before[0] + 1, before[1] + 1, before[2] + 1} {
				t.Fatalf("combined removal changed document/version/artifact-owner sums from %v to %v", before, got)
			}
			retainedRevisionKeys(t, database, document, "", "deployment")
			contentWant(t, database, `select count(*)::text from artifacts where id = '`+document+`'`, "0")
			contentWant(t, database, `select count(*)::text from artifact_versions where artifact_id = '`+document+`'`, "0")
			contentWant(t, database, `select count(*)::text from asks where artifact_id = '`+document+`'`, "0")
			contentWant(t, database, `select count(*)::text from comments where artifact_id = '`+document+`'`, "0")
			for _, table := range []string{"asks", "comments", "messages"} {
				contentWant(t, database, `select count(*)::text from public.`+table+` where issue_key = 'KEYCASE-1'`, "0")
			}
			wantOwner := ownerBefore
			if !scenario.removeIssue || scenario.bumpFirst {
				wantOwner++
			}
			var ownerAfter int64
			if err := database.Pool.QueryRow(ctx, `select coalesce(sum(weight), 0)::bigint from question_owner_revisions where issue_key = 'KEYCASE-1'`).Scan(&ownerAfter); err != nil || ownerAfter != wantOwner {
				t.Fatalf("issue-owner sum = %d (%v), want %d from %d", ownerAfter, err, wantOwner, ownerBefore)
			}
			metadata, err := RowSecurityMetadataFor(RowSecurityClasses, "question_owner_revisions")
			if err != nil {
				t.Fatal(err)
			}
			var rows, incomplete, deployment int
			if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where (`+metadata.Complete+`) is not true),
				count(*) filter (where t.owner = 'deployment' or expected.key_owner = 'deployment')
				from question_owner_revisions t left join lateral (`+metadata.ExpectedKeys+`) expected on true
				where t.issue_key = 'KEYCASE-1'`).Scan(&rows, &incomplete, &deployment); err != nil {
				t.Fatal(err)
			}
			wantIncomplete := 0
			if scenario.removeIssue {
				wantIncomplete = rows
			}
			if rows == 0 || incomplete != wantIncomplete || deployment != 0 {
				t.Fatalf("retained issue revisions rows/incomplete/deployment = %d/%d/%d, want nonempty/%d/0", rows, incomplete, deployment, wantIncomplete)
			}
			if scenario.removeIssue {
				contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by)
					values ('KEYCASE-1', 'SEEDB', 1, 'Reused issue identity', '00000000000000000001', '{"kind":"user","id":"dave"}')`)
				contentExec(t, database, `select question_owner_bump('KEYCASE-1', null)`)
				contentWant(t, database, `select sum(weight)::text from question_owner_revisions where issue_key = 'KEYCASE-1'`, fmt.Sprint(wantOwner+1))
				contentWant(t, database, `select count(*)::text from question_owner_revisions where issue_key = 'KEYCASE-1' and (project_key is distinct from 'SEEDB' or owner is not null or parties is not null)`, "0")
			}
		})
	}
}

func legacyMessagesDatabase(t *testing.T) string {
	t.Helper()
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, questionMapRevisionsVersion))
	first, err := os.ReadFile(questionMapRevisionsFirstTextFile)
	if err != nil {
		t.Fatal(err)
	}
	set := migrationsThrough(t, questionMapRevisionsVersion)
	set["migrations/"+questionMapUpFile(t, questionMapRevisionsVersion)] = &fstest.MapFile{Data: first}
	if err := database.MigrateSet(ctx, set); err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	name := database.Pool.Config().ConnConfig.Database
	database.Pool.Close()
	return name
}

func TestEachContentRemovalBumpsItsSurvivingIssue(t *testing.T) {
	for _, table := range []string{"asks", "comments", "messages"} {
		t.Run(table, func(t *testing.T) {
			database := openTestStore(t)
			seedContentProjects(t, database)
			contentExec(t, database, `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ('KEYCASE-1', 'SEEDA', 'surviving-primary', 'Surviving primary', 'doc', true, '{"kind":"user","id":"carol"}')`)
			contentExec(t, database, `select question_owner_bump('KEYCASE-1', null)`)
			column := "body"
			if table == "asks" {
				column = "question"
			}
			contentExec(t, database, `insert into public.`+table+` (issue_key, author, `+column+`)
				values ('KEYCASE-1', '{"kind":"user","id":"carol"}', 'Removed content')`)
			var before int64
			if err := database.Pool.QueryRow(t.Context(), `select sum(weight)::bigint from question_owner_revisions where issue_key = 'KEYCASE-1'`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
					return err
				}
				if err := SetViewer(t.Context(), tx, Viewer{Person: "carol", Open: true, Sees: []string{"SEEDA"}}); err != nil {
					return err
				}
				tag, err := tx.Exec(t.Context(), `delete from public.`+table+` where issue_key = 'KEYCASE-1'`)
				if err == nil && tag.RowsAffected() != 1 {
					return fmt.Errorf("authorized request removed %d %s rows, want one", tag.RowsAffected(), table)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			contentWant(t, database, `select sum(weight)::text from question_owner_revisions where issue_key = 'KEYCASE-1'`, fmt.Sprint(before+1))
			contentWant(t, database, `select count(*)::text from question_owner_revisions where issue_key = 'KEYCASE-1' and (project_key is distinct from 'SEEDA' or owner is not null or parties is not null)`, "0")
		})
	}
}

||||||| d853902591c6066fe414bd7f2036c97f2a665487
func TestCombinedContentRemovalOnlyBumpsASurvivingIssue(t *testing.T) {
	for _, scenario := range []struct {
		name           string
		removeIssue    bool
		bumpFirst      bool
		legacyMessages bool
	}{
		{name: "live-issue"},
		{name: "combined-delete", removeIssue: true},
		{name: "same-transaction-bump-and-combined-delete", removeIssue: true, bumpFirst: true},
		{name: "legacy-message-live-issue", legacyMessages: true},
		{name: "legacy-message-combined-delete", removeIssue: true, legacyMessages: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx := t.Context()
			var database *Store
			if scenario.legacyMessages {
				database = openMigratedTestStore(t, migrationBefore(t, questionMapRevisionsVersion))
				first, err := os.ReadFile(questionMapRevisionsFirstTextFile)
				if err != nil {
					t.Fatal(err)
				}
				set := migrationsThrough(t, questionMapRevisionsVersion)
				set["migrations/"+questionMapUpFile(t, questionMapRevisionsVersion)] = &fstest.MapFile{Data: first}
				if err := database.MigrateSet(ctx, set); err != nil {
					t.Fatal(err)
				}
				if err := database.Migrate(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				database = openTestStore(t)
			}
			seedContentProjects(t, database)
			const document = "a1000000-0000-4000-8000-000000000007"
			contentExec(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ($1, 'KEYCASE-1', 'SEEDA', 'primary-removal', 'Primary removal', 'doc', true, '{"kind":"user","id":"carol"}')`, document)
			contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, '')`, document)
			contentExec(t, database, `select question_owner_bump(null, $1::uuid)`, document)
			contentExec(t, database, `insert into asks (issue_key, author, question)
				values ('KEYCASE-1', '{"kind":"user","id":"carol"}', 'Removed ask?')`)
			contentExec(t, database, `insert into asks (artifact_id, author, question)
				values ($1, '{"kind":"user","id":"carol"}', 'Removed document ask?')`, document)
			contentExec(t, database, `insert into comments (issue_key, author, body)
				values ('KEYCASE-1', '{"kind":"user","id":"carol"}', 'Removed comment')`)
			contentExec(t, database, `insert into comments (artifact_id, author, body)
				values ($1, '{"kind":"user","id":"carol"}', 'Removed document comment')`, document)
			contentExec(t, database, `insert into messages (issue_key, author, body)
				values ('KEYCASE-1', '{"kind":"user","id":"carol"}', 'Removed message')`)
			before := retainedRevisionSums(t, database, document)
			var ownerBefore int64
			if err := database.Pool.QueryRow(ctx, `select coalesce(sum(weight), 0)::bigint from question_owner_revisions where issue_key = 'KEYCASE-1'`).Scan(&ownerBefore); err != nil {
				t.Fatal(err)
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			if scenario.bumpFirst {
				if _, err := tx.Exec(ctx, `select question_owner_bump('KEYCASE-1', null)`); err != nil {
					t.Fatal(err)
				}
			}
			statement := `with removed_versions as (delete from artifact_versions where artifact_id = $1),
				removed_artifacts as (delete from artifacts where id = $1),
				removed_asks as (delete from asks where issue_key = 'KEYCASE-1' or artifact_id = $1),
				removed_comments as (delete from comments where issue_key = 'KEYCASE-1' or artifact_id = $1)`
			if scenario.removeIssue {
				statement += `, removed_issues as (delete from issues where key = 'KEYCASE-1')`
			}
			statement += `, removed_messages as (delete from messages where issue_key = 'KEYCASE-1') select 1`
			if _, err := tx.Exec(ctx, statement, document); err != nil {
				t.Fatal(err)
			}
			var proof int
			if err := tx.QueryRow(ctx, `select count(*) from question_document_removals where artifact_id = $1 and removed_xid = pg_current_xact_id()`, document).Scan(&proof); err != nil || proof != 1 {
				t.Fatalf("actual removal proof in the deleting transaction = %d (%v), want one", proof, err)
			}
			if _, err := tx.Exec(ctx, `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1)`, document); err != nil {
				t.Fatal(err)
			}
			if scenario.removeIssue {
				child, err := tx.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				_, bumpErr := child.Exec(ctx, `select question_owner_bump('KEYCASE-1', null)`)
				if err := child.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				var postgres *pgconn.PgError
				if !errors.As(bumpErr, &postgres) || postgres.Code != pgerrcode.ForeignKeyViolation {
					t.Fatalf("direct bump of the removed issue returned %v, want missing-parent refusal", bumpErr)
				}
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if got := retainedRevisionSums(t, database, document); got != [3]int64{before[0] + 1, before[1] + 1, before[2] + 1} {
				t.Fatalf("combined removal changed document/version/artifact-owner sums from %v to %v", before, got)
			}
			retainedRevisionKeys(t, database, document, "", "deployment")
			contentWant(t, database, `select count(*)::text from artifacts where id = '`+document+`'`, "0")
			contentWant(t, database, `select count(*)::text from artifact_versions where artifact_id = '`+document+`'`, "0")
			contentWant(t, database, `select count(*)::text from asks where artifact_id = '`+document+`'`, "0")
			contentWant(t, database, `select count(*)::text from comments where artifact_id = '`+document+`'`, "0")
			for _, table := range []string{"asks", "comments", "messages"} {
				contentWant(t, database, `select count(*)::text from public.`+table+` where issue_key = 'KEYCASE-1'`, "0")
			}
			wantOwner := ownerBefore
			if !scenario.removeIssue || scenario.bumpFirst {
				wantOwner++
			}
			var ownerAfter int64
			if err := database.Pool.QueryRow(ctx, `select coalesce(sum(weight), 0)::bigint from question_owner_revisions where issue_key = 'KEYCASE-1'`).Scan(&ownerAfter); err != nil || ownerAfter != wantOwner {
				t.Fatalf("issue-owner sum = %d (%v), want %d from %d", ownerAfter, err, wantOwner, ownerBefore)
			}
			metadata, err := RowSecurityMetadataFor(RowSecurityClasses, "question_owner_revisions")
			if err != nil {
				t.Fatal(err)
			}
			var rows, incomplete, deployment int
			if err := database.Pool.QueryRow(ctx, `select count(*), count(*) filter (where (`+metadata.Complete+`) is not true),
				count(*) filter (where t.owner = 'deployment' or expected.key_owner = 'deployment')
				from question_owner_revisions t left join lateral (`+metadata.ExpectedKeys+`) expected on true
				where t.issue_key = 'KEYCASE-1'`).Scan(&rows, &incomplete, &deployment); err != nil {
				t.Fatal(err)
			}
			wantIncomplete := 0
			if scenario.removeIssue {
				wantIncomplete = rows
			}
			if rows == 0 || incomplete != wantIncomplete || deployment != 0 {
				t.Fatalf("retained issue revisions rows/incomplete/deployment = %d/%d/%d, want nonempty/%d/0", rows, incomplete, deployment, wantIncomplete)
			}
			if scenario.removeIssue {
				contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by)
					values ('KEYCASE-1', 'SEEDB', 1, 'Reused issue identity', '00000000000000000001', '{"kind":"user","id":"dave"}')`)
				contentExec(t, database, `select question_owner_bump('KEYCASE-1', null)`)
				contentWant(t, database, `select sum(weight)::text from question_owner_revisions where issue_key = 'KEYCASE-1'`, fmt.Sprint(wantOwner+1))
				contentWant(t, database, `select count(*)::text from question_owner_revisions where issue_key = 'KEYCASE-1' and (project_key is distinct from 'SEEDB' or owner is not null or parties is not null)`, "0")
			}
		})
	}
}

func TestEachContentRemovalBumpsItsSurvivingIssue(t *testing.T) {
	for _, table := range []string{"asks", "comments", "messages"} {
		t.Run(table, func(t *testing.T) {
			database := openTestStore(t)
			seedContentProjects(t, database)
			contentExec(t, database, `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ('KEYCASE-1', 'SEEDA', 'surviving-primary', 'Surviving primary', 'doc', true, '{"kind":"user","id":"carol"}')`)
			contentExec(t, database, `select question_owner_bump('KEYCASE-1', null)`)
			column := "body"
			if table == "asks" {
				column = "question"
			}
			contentExec(t, database, `insert into public.`+table+` (issue_key, author, `+column+`)
				values ('KEYCASE-1', '{"kind":"user","id":"carol"}', 'Removed content')`)
			var before int64
			if err := database.Pool.QueryRow(t.Context(), `select sum(weight)::bigint from question_owner_revisions where issue_key = 'KEYCASE-1'`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
					return err
				}
				if err := SetViewer(t.Context(), tx, Viewer{Person: "carol", Open: true, Sees: []string{"SEEDA"}}); err != nil {
					return err
				}
				tag, err := tx.Exec(t.Context(), `delete from public.`+table+` where issue_key = 'KEYCASE-1'`)
				if err == nil && tag.RowsAffected() != 1 {
					return fmt.Errorf("authorized request removed %d %s rows, want one", tag.RowsAffected(), table)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			contentWant(t, database, `select sum(weight)::text from question_owner_revisions where issue_key = 'KEYCASE-1'`, fmt.Sprint(before+1))
			contentWant(t, database, `select count(*)::text from question_owner_revisions where issue_key = 'KEYCASE-1' and (project_key is distinct from 'SEEDA' or owner is not null or parties is not null)`, "0")
		})
	}
}

=======
>>>>>>> origin/legion/i19-e812
func TestDocumentRemovalProofRequiresAnActualDelete(t *testing.T) {
	database := openTestStore(t)
	seedContentProjects(t, database)
	const document = "a1000000-0000-4000-8000-000000000008"
	contentExec(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'KEYCASE-1', 'SEEDA', 'canceled-removal', 'Canceled removal', 'doc', '{"kind":"user","id":"carol"}')`, document)
	contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, '')`, document)
	contentExec(t, database, `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1), question_owner_bump(null, $1::uuid)`, document)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `create function cancel_document_removal() returns trigger language plpgsql as $$
		begin return null; end $$;
		create trigger zzzz_cancel_document_removal before delete on artifacts
		for each row execute function cancel_document_removal()`); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, `set constraints all immediate`); err != nil {
		t.Fatal(err)
	}
	tag, err := tx.Exec(ctx, `delete from artifacts where id = $1`, document)
	if err != nil || tag.RowsAffected() != 0 {
		t.Fatalf("canceled removal affected %d rows (%v), want zero", tag.RowsAffected(), err)
	}
	var proof int
	if err := tx.QueryRow(ctx, `select count(*) from question_document_removals where artifact_id = $1`, document).Scan(&proof); err != nil || proof != 0 {
		t.Fatalf("canceled removal recorded %d proofs (%v), want zero", proof, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	retainedRevisionKeys(t, database, document, "SEEDA", "")
	if _, err := database.Pool.Exec(ctx, `drop trigger zzzz_cancel_document_removal on artifacts; drop function cancel_document_removal()`); err != nil {
		t.Fatal(err)
	}
	contentExec(t, database, `insert into comments (artifact_id, author, body)
		values ($1, '{"kind":"user","id":"carol"}', 'Blocking document comment')`, document)
	_, err = database.Pool.Exec(ctx, `delete from artifacts where id = $1`, document)
	var postgres *pgconn.PgError
	if !errors.As(err, &postgres) || postgres.Code != pgerrcode.ForeignKeyViolation {
		t.Fatalf("referenced-document removal returned %v, want foreign-key refusal", err)
	}
	contentWant(t, database, `select count(*)::text from question_document_removals where artifact_id = '`+document+`'`, "0")
	retainedRevisionKeys(t, database, document, "SEEDA", "")
}

func TestUnknownDocumentRevisionCannotClaimRemoval(t *testing.T) {
	database := openTestStore(t)
	const unknown = "a1000000-0000-4000-8000-000000000002"
	for _, statement := range []string{
		`select question_document_bump($1::uuid)`,
		`select question_version_bump($1::uuid, 1)`,
		`select question_owner_bump(null, $1::uuid)`,
		`insert into question_document_revisions (artifact_id, weight, owner, parties) values ($1, 1, 'deployment', '{}')`,
	} {
		_, err := database.Pool.Exec(t.Context(), statement, unknown)
		var postgres *pgconn.PgError
		if !errors.As(err, &postgres) || postgres.Code != pgerrcode.ForeignKeyViolation {
			t.Fatalf("unknown-document write %s returned %v, want missing-parent refusal", statement, err)
		}
	}
	for _, statement := range []string{
		`select question_owner_bump('UNKNOWN-1', null)`,
		`insert into question_owner_revisions (issue_key, weight, owner, parties) values ('UNKNOWN-1', 1, 'deployment', '{}')`,
	} {
		_, err := database.Pool.Exec(t.Context(), statement)
		var postgres *pgconn.PgError
		if !errors.As(err, &postgres) || postgres.Code != pgerrcode.ForeignKeyViolation {
			t.Fatalf("unknown-issue write %s returned %v, want missing-parent refusal", statement, err)
		}
	}
	contentWant(t, database, `select count(*)::text from question_document_removals`, "0")
	for _, table := range retainedDocumentRevisionTables {
		contentWant(t, database, `select count(*)::text from public.`+table, "0")
	}
}

func TestLegacyUnknownDocumentRevisionsRemainIncompleteAndCounted(t *testing.T) {
	database := openTestStore(t)
	ctx := t.Context()
	const unknown = "a1000000-0000-4000-8000-000000000003"
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		for _, table := range retainedDocumentRevisionTables {
			columns, values := "artifact_id, weight, owner, parties", "$1, 7, 'deployment', '{}'"
			if table == "question_version_revisions" {
				columns += ", number"
				values += ", 1"
			}
			if _, err := tx.Exec(ctx, `insert into public.`+table+` (`+columns+`) values (`+values+`)`, unknown); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	requireCounted := func(table string, weight int) {
		t.Helper()
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, table)
		if err != nil {
			t.Fatal(err)
		}
		var total, incomplete, unplaced int
		statement := `select count(*), count(*) filter (where (` + metadata.Complete + `) is not true),
			count(*) filter (where expected.key_project_key is null and expected.key_owner is null)
			from public.` + table + ` t left join lateral (` + metadata.ExpectedKeys + `) expected on true where t.weight = $1`
		if err := database.Pool.QueryRow(ctx, statement, weight).Scan(&total, &incomplete, &unplaced); err != nil {
			t.Fatal(err)
		}
		if total != 1 || incomplete != 1 || unplaced != 1 {
			t.Fatalf("%s unknown legacy rows total/incomplete/independently-unplaced = %d/%d/%d, want 1/1/1", table, total, incomplete, unplaced)
		}
	}
	for _, table := range retainedDocumentRevisionTables {
		requireCounted(table, 7)
		contentExec(t, database, `update public.`+table+` set weight = weight + 1 where artifact_id = '`+unknown+`'`)
		requireCounted(table, 8)
	}
	contentWant(t, database, `select count(*)::text from question_document_removals`, "0")
}

// A deletion before the release has left its event alone, and the payload of an event can hold any word.
func TestTheRevisionsOfADocumentRemovedBeforeTheReleaseGetAHome(t *testing.T) {
	t.Parallel()
	const release = 20261225192310
	const document = "a1000000-0000-4000-8000-000000000006"
	database := openMigratedTestStore(t, release)
	seedContentProjects(t, database)
	contentExec(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'KEYCASE-1', 'SEEDA', 'removed-document', 'Removed document', 'doc', '{"kind":"user","id":"carol"}')`, document)
	contentExec(t, database, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, '')`, document)
	contentExec(t, database, `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1), question_owner_bump(null, $1::uuid)`, document)
	contentExec(t, database, `delete from artifact_versions where artifact_id = $1`, document)
	contentExec(t, database, `delete from artifacts where id = $1`, document)
	contentExec(t, database, `insert into events (issue_key, seq, type, actor, payload, notify)
		select 'KEYCASE-1', 100 + place, 'artifact.removed', '{"kind":"user","id":"carol"}', payload, false
		from unnest(array[jsonb_build_object('artifact', jsonb_build_object('id', $1::text)), '{"artifact":{"id":"no document"}}', '{}'])
			with ordinality removed(payload, place)`, document)

	migrateAbove(t, database, release, latestVersion)
	contentWant(t, database, `select string_agg(artifact_id::text, ' ') from question_document_removals`, document)
	if err := database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatal(err)
	}
	retainedRevisionKeys(t, database, document, "", "deployment")
}

func TestDocumentRemovalProofIsNotRequestReadableOrWritable(t *testing.T) {
	database := openTestStore(t)
	seedContentProjects(t, database)
	const document = "a1000000-0000-4000-8000-000000000004"
	contentExec(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'KEYCASE-1', 'SEEDA', 'proof-document', 'Proof document', 'doc', '{"kind":"user","id":"carol"}')`, document)
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
			return err
		}
		if err := SetViewer(ctx, tx, Viewer{Person: "carol", Open: true, Sees: []string{"SEEDA"}}); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `delete from artifacts where id = $1`, document)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("authorized request deleted %d artifacts, want one", tag.RowsAffected())
		}
		var visible int
		if err := tx.QueryRow(ctx, `select count(*) from question_document_removals`).Scan(&visible); err != nil {
			return err
		}
		if visible != 0 {
			return fmt.Errorf("full-member request can read %d authoritative removal records", visible)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, `select count(*)::text from question_document_removals where artifact_id = '`+document+`'`, "1")
	for _, statement := range []string{
		`insert into question_document_removals (artifact_id) values ('a1000000-0000-4000-8000-000000000005')`,
		`update question_document_removals set artifact_id = 'a1000000-0000-4000-8000-000000000005'`,
		`delete from question_document_removals`,
		`truncate question_document_removals`,
	} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		if err := SetViewer(ctx, tx, Viewer{Person: "carol", Open: true, Sees: []string{"SEEDA"}}); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		_, err = tx.Exec(ctx, statement)
		_ = tx.Rollback(ctx)
		var postgres *pgconn.PgError
		if !errors.As(err, &postgres) || postgres.Code != pgerrcode.InsufficientPrivilege {
			t.Fatalf("request proof mutation %s returned %v, want insufficient privilege", statement, err)
		}
	}
}

func retainedRevisionSums(t *testing.T, database *Store, document string) [3]int64 {
	t.Helper()
	var sums [3]int64
	for index, table := range retainedDocumentRevisionTables {
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(sum(weight), 0)::bigint from public.`+table+` where artifact_id = $1`, document).Scan(&sums[index]); err != nil {
			t.Fatal(err)
		}
	}
	return sums
}

func retainedRevisionKeys(t *testing.T, database *Store, document, project, owner string) {
	t.Helper()
	for _, table := range retainedDocumentRevisionTables {
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, table)
		if err != nil {
			t.Fatal(err)
		}
		var rows, misplaced int
		statement := `select count(*), count(*) filter (where
			t.project_key is distinct from nullif($2, '') or t.owner is distinct from nullif($3, '')
			or (case when $3 = '' then t.parties is not null else t.parties is distinct from '{}'::text[] end)
			or (` + metadata.Complete + `) is not true
			or row(t.project_key, t.owner, t.parties) is distinct from
				(select row(expected.key_project_key, expected.key_owner, expected.key_parties) from (` + metadata.ExpectedKeys + `) expected))
			from public.` + table + ` t where t.artifact_id = $1`
		if err := database.Pool.QueryRow(t.Context(), statement, document, project, owner).Scan(&rows, &misplaced); err != nil {
			t.Fatal(err)
		}
		if rows == 0 || misplaced != 0 {
			t.Fatalf("%s has %d rows and %d misplaced rows, want nonempty independently complete placement project=%q owner=%q", table, rows, misplaced, project, owner)
		}
	}
}

func retainedRevisionRead(t *testing.T, database *Store, document string, viewer Viewer, visible bool) {
	t.Helper()
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
			return err
		}
		if err := SetViewer(ctx, tx, viewer); err != nil {
			return err
		}
		for _, table := range retainedDocumentRevisionTables {
			var rows int
			if err := tx.QueryRow(ctx, `select count(*) from public.`+table+` where artifact_id = $1`, document).Scan(&rows); err != nil {
				return err
			}
			if (rows > 0) != visible {
				return fmt.Errorf("%s viewer %+v reads %d revision rows, want visible=%t", table, viewer, rows, visible)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRetainedDocumentRevisionExpectedKeysIgnoreForgedOutputs(t *testing.T) {
	database := openTestStore(t)
	seedContentProjects(t, database)
	const document = "a1000000-0000-4000-8000-000000000006"
	contentExec(t, database, `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ($1, 'KEYCASE-1', 'SEEDA', 'independent-document', 'Independent document', 'doc', '{"kind":"user","id":"carol"}')`, document)
	contentExec(t, database, `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1), question_owner_bump(null, $1::uuid)`, document)
	contentExec(t, database, `delete from artifacts where id = $1`, document)
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		for _, table := range retainedDocumentRevisionTables {
			if _, err := tx.Exec(ctx, `update public.`+table+` set project_key = 'SEEDA', owner = null, parties = null where artifact_id = $1`, document); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, table := range retainedDocumentRevisionTables {
		metadata, err := RowSecurityMetadataFor(RowSecurityClasses, table)
		if err != nil {
			t.Fatal(err)
		}
		var mismatches int
		statement := `select count(*) from public.` + table + ` t cross join lateral (` + metadata.ExpectedKeys + `) expected
			where t.artifact_id = $1 and expected.key_project_key is null and expected.key_owner = 'deployment'
			and row(t.project_key, t.owner, t.parties) is distinct from row(expected.key_project_key, expected.key_owner, expected.key_parties)`
		if err := database.Pool.QueryRow(ctx, statement, document).Scan(&mismatches); err != nil || mismatches == 0 {
			t.Fatalf("%s independent source detects %d forged output rows (%v), want at least one", table, mismatches, err)
		}
	}
}

func TestDocumentRemovalAndInFlightRevisionFoldsBothFinish(t *testing.T) {
	for _, scenario := range []struct {
		first   string
		primary bool
	}{
		{first: "fold"},
		{first: "delete"},
		{first: "fold", primary: true},
		{first: "delete", primary: true},
	} {
		t.Run(fmt.Sprintf("%s-first/primary=%t", scenario.first, scenario.primary), func(t *testing.T) {
			database := openTestStore(t)
			seedContentProjects(t, database)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			var document string
			if err := database.Pool.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ('KEYCASE-1', 'SEEDA', 'concurrent-document', 'Concurrent revision document', 'doc', $1, '{"kind":"user","id":"carol"}') returning id::text`, scenario.primary).Scan(&document); err != nil {
				t.Fatal(err)
			}
			contentExec(t, database, `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1), question_owner_bump(null, $1::uuid)`, document)
			before := retainedRevisionSums(t, database, document)
			var ownerBefore int64
			if err := database.Pool.QueryRow(ctx, `select coalesce(sum(weight), 0)::bigint from question_owner_revisions where issue_key = 'KEYCASE-1'`).Scan(&ownerBefore); err != nil {
				t.Fatal(err)
			}
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			follower, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer follower.Rollback(context.Background())
			var followerPID int32
			if err := follower.QueryRow(ctx, `select pg_backend_pid()`).Scan(&followerPID); err != nil {
				t.Fatal(err)
			}
			for _, tx := range []pgx.Tx{holder, follower} {
				if _, err := tx.Exec(ctx, `set local statement_timeout = '10s'`); err != nil {
					t.Fatal(err)
				}
			}
			const (
				fold   = `select question_document_bump($1::uuid), question_version_bump($1::uuid, 1), question_owner_bump(null, $1::uuid)`
				remove = `delete from artifacts where id = $1`
			)
			holderSQL, followerSQL := fold, remove
			if scenario.first == "delete" {
				holderSQL, followerSQL = remove, fold
			}
			if _, err := holder.Exec(ctx, holderSQL, document); err != nil {
				t.Fatal(err)
			}
			started := make(chan struct{})
			result := make(chan error, 1)
			var running sync.WaitGroup
			running.Go(func() {
				close(started)
				_, err := follower.Exec(ctx, followerSQL, document)
				if err == nil {
					err = follower.Commit(ctx)
				}
				result <- err
			})
			defer func() {
				cancel()
				running.Wait()
			}()
			testwait.Receive(t, "the follower revision operation to start", started)
			testwait.UntilBeforeAnswer(t, "the follower to wait for the actual document parent lock", "the follower revision operation", result, func() (bool, bool) {
				var waiting bool
				if err := database.Pool.QueryRow(ctx, `select exists (
					select from pg_locks waiting join pg_stat_activity activity on activity.pid = waiting.pid
					where waiting.pid = $1 and not waiting.granted and activity.datname = current_database())`, followerPID).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return waiting, waiting
			})
			if scenario.first == "fold" {
				if _, err := holder.Exec(ctx, fold, document); err != nil {
					t.Fatal(err)
				}
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the follower operation after its parent lock is released", result); err != nil {
				t.Fatal(err)
			}
			if got := retainedRevisionSums(t, database, document); got != [3]int64{before[0] + 2, before[1] + 1, before[2] + 1} {
				t.Fatalf("concurrent fold and removal changed %v to %v; want one fold per family and one removal document bump", before, got)
			}
			retainedRevisionKeys(t, database, document, "", "deployment")
			wantOwner := ownerBefore
			if scenario.primary {
				wantOwner++
			}
			contentWant(t, database, `select coalesce(sum(weight), 0)::text from question_owner_revisions where issue_key = 'KEYCASE-1'`, fmt.Sprint(wantOwner))
			contentWant(t, database, `select count(*)::text from question_owner_revisions where issue_key = 'KEYCASE-1' and owner = 'deployment'`, "0")
			contentWant(t, database, `select count(*)::text from question_document_removals where artifact_id = '`+document+`'`, "1")
		})
	}
}
