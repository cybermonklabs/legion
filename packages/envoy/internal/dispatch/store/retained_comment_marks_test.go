package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRetainedCommentMarksCaptureFreshDeferredDeletion(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	retainedMarkProjects(t, database)
	const quoted = "a1000000-0000-4000-8000-000000000001"
	const deleted = "a1000000-0000-4000-8000-000000000002"
	changeRow(t, database, `insert into comments (id, issue_key, author, body)
		values ($1, 'BETA-1', '{"kind":"user","id":"carol"}', 'quoted source')`, quoted)
	err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `insert into comments (id, issue_key, author, body, reply_to, replies_to_quote, reader_person)
			values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'removed before first mark', $2, 'quoted source', 'carol')`, deleted, quoted); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(t.Context(), `select count(*) from comment_list_marks where comment_id = $1`, deleted).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			t.Fatalf("deferred marking wrote %d early rows", count)
		}
		if _, err := tx.Exec(t.Context(), `delete from comments where id = $1`, deleted); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `delete from issues where key = 'ALPHA-1'; set constraints all immediate`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	retainedMarkWant(t, database, deleted, "ALPHA-1", "ALPHA", []string{"BETA"}, "carol")
	for _, viewer := range []struct {
		projects, person string
		full             bool
		want             int
	}{
		{"ALPHA,BETA", "carol", false, 1},
		{"ALPHA", "carol", false, 0},
		{"BETA", "carol", false, 0},
		{"ALPHA,BETA", "dave", true, 0},
	} {
		retainedMarkRead(t, database, deleted, viewer.projects, viewer.person, viewer.full, viewer.want)
	}
	requireRowSecurityExpectedKeys(t, database, []string{"comment_list_marks", "comment_watermarks"})
}

func TestRetainedCommentMarksKeepBothMoveScopesAndMonotoneSequences(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	retainedMarkProjects(t, database)
	const comment = "a2000000-0000-4000-8000-000000000001"
	changeRow(t, database, `insert into comments (id, issue_key, author, body)
		values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'moving')`, comment)
	var before int64
	if err := database.Pool.QueryRow(t.Context(), `select seq from comment_list_marks where comment_id = $1 and issue_key = 'ALPHA-1'`, comment).Scan(&before); err != nil {
		t.Fatal(err)
	}
	err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `update comments set issue_key = 'BETA-1' where id = $1`, comment); err != nil {
			return err
		}
		var oldSeq int64
		if err := tx.QueryRow(t.Context(), `select seq from comment_list_marks where comment_id = $1 and issue_key = 'ALPHA-1'`, comment).Scan(&oldSeq); err != nil {
			return err
		}
		if oldSeq != before {
			t.Fatalf("move changed deferred sequence early: %d -> %d", before, oldSeq)
		}
		if _, err := tx.Exec(t.Context(), `delete from comments where id = $1`, comment); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `delete from issues where key in ('ALPHA-1', 'BETA-1'); set constraints all immediate`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	retainedMarkWant(t, database, comment, "ALPHA-1", "ALPHA", []string{}, "")
	retainedMarkWant(t, database, comment, "BETA-1", "BETA", []string{}, "")
	var oldSeq int64
	if err := database.Pool.QueryRow(t.Context(), `select seq from comment_list_marks where comment_id = $1 and issue_key = 'ALPHA-1'`, comment).Scan(&oldSeq); err != nil || oldSeq <= before {
		t.Fatalf("old-list deletion mark=%d before=%d (%v)", oldSeq, before, err)
	}
	retainedMarkRead(t, database, comment, "ALPHA", "carol", false, 1)
	retainedMarkRead(t, database, comment, "BETA", "carol", false, 1)
	for _, statement := range []string{
		`update comment_list_marks set seq = seq - 1 where comment_id = $1`,
		`update comment_list_marks set issue_key = 'OTHER-1', seq = seq + 1 where comment_id = $1`,
		`delete from comment_list_marks where comment_id = $1`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement, comment); !ReadSQLState(err).Is(pgerrcode.RaiseException) {
			t.Errorf("monotone guard returned %v for %s", err, statement)
		}
	}
	requireRowSecurityExpectedKeys(t, database, []string{"comment_list_marks", "comment_watermarks"})
}

func TestRetainedCommentMarksKeepProjectlessThreadParties(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const artifact = "a3000000-0000-4000-8000-000000000001"
	const root = "a3000000-0000-4000-8000-000000000002"
	const reply = "a3000000-0000-4000-8000-000000000003"
	changeRow(t, database, `insert into artifacts (id, session_id, slug, name, kind, created_by)
		values ($1, 'retained-party-session', 'parties.md', 'parties.md', 'doc', '{"kind":"user","id":"carol"}')`, artifact)
	changeRow(t, database, `insert into comments (id, artifact_id, author, body)
		values ($1, $2, '{"kind":"user","id":"carol"}', 'thread root')`, root, artifact)
	changeRow(t, database, `insert into comments (id, artifact_id, author, body, reply_to)
		values ($1, $2, '{"kind":"user","id":"dave"}', 'thread reply', $3)`, reply, artifact, root)
	changeRow(t, database, `delete from comments where id = $1`, reply)
	changeRow(t, database, `delete from comments where id = $1`, root)
	changeRow(t, database, `delete from artifacts where id = $1`, artifact)
	var owner string
	var parties []string
	if err := database.Pool.QueryRow(t.Context(), `select owner, parties from comment_list_marks where comment_id = $1`, reply).Scan(&owner, &parties); err != nil {
		t.Fatal(err)
	}
	if owner != "person:dave" || !slices.Equal(parties, []string{"person:carol", "person:dave"}) {
		t.Fatalf("reply protection owner=%s parties=%v", owner, parties)
	}
	retainedMarkRead(t, database, reply, "", "carol", false, 1)
	retainedMarkRead(t, database, reply, "", "dave", false, 1)
	retainedMarkRead(t, database, reply, "", "other", false, 0)
	requireRowSecurityExpectedKeys(t, database, []string{"comment_list_marks", "comment_watermarks"})
}

func TestRetainedCommentMarksRejectUnknownSourcesAndRequestForgery(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	retainedMarkProjects(t, database)
	const unknown = "a4000000-0000-4000-8000-000000000001"
	for _, statement := range []string{
		`insert into comment_list_marks (issue_key, comment_id, seq) values ('ALPHA-1', $1, 1)`,
		`select public.comment_list_mark('ALPHA-1', null, $1)`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement, unknown); !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
			t.Errorf("unknown source returned %v for %s", err, statement)
		}
	}
	const actual = "a4000000-0000-4000-8000-000000000002"
	changeRow(t, database, `insert into comments (id, issue_key, author, body)
		values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'actual source')`, actual)
	if _, err := database.Pool.Exec(t.Context(), `select public.comment_list_mark('BETA-1', null, $1)`, actual); !ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) {
		t.Errorf("live comment accepted a forged list scope: %v", err)
	}
	var captured int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from comment_list_mark_sources where comment_id = $1`, actual).Scan(&captured); err != nil || captured != 1 {
		t.Fatalf("owner sees %d source records (%v), want one before the denied read", captured, err)
	}
	err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
			return err
		}
		for _, signature := range []string{
			"public.comment_list_mark_source_save(public.comments)",
			"public.comment_list_mark(text,uuid,uuid)",
		} {
			var allowed bool
			if err := tx.QueryRow(t.Context(), `select has_function_privilege(current_user, $1, 'execute')`, signature).Scan(&allowed); err != nil {
				return err
			}
			if allowed {
				t.Errorf("request role can forge provenance through %s", signature)
			}
		}
		var count int
		if err := tx.QueryRow(t.Context(), `select count(*) from comment_list_mark_sources`).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			t.Errorf("request reads %d private source records", count)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRetainedCommentMarksLeaveLegacyUnknownIncompleteAndCounted(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	retainedMarkProjects(t, database)
	const unknown = "a5000000-0000-4000-8000-000000000001"
	plant(t, database, "comment_list_marks", map[string]any{
		"issue_key": "ALPHA-1", "comment_id": unknown, "seq": 99,
		"project_key": "ALPHA", "target_project_keys": []string{},
		"target_owner_required": false, "target_parties": []string{},
	})
	keyRows(t, database, RowSecurityClasses, "comment_list_marks")
	metadata := rowSecurityMetadataOf(t, "comment_list_marks")
	var total, incomplete, expected int
	if err := database.Pool.QueryRow(t.Context(), `select count(*),
		count(*) filter (where (`+metadata.Complete+`) is not true),
		(select count(*) from comment_list_marks t cross join lateral (`+metadata.ExpectedKeys+`) k)
		from comment_list_marks t`).Scan(&total, &incomplete, &expected); err != nil {
		t.Fatal(err)
	}
	if total != 1 || incomplete != 1 || expected != 0 {
		t.Fatalf("legacy unknown rows=%d incomplete=%d expected=%d, want 1/1/0", total, incomplete, expected)
	}
	var sources int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from comment_list_mark_sources where comment_id = $1`, unknown).Scan(&sources); err != nil || sources != 0 {
		t.Fatalf("fill fabricated %d unknown source records (%v)", sources, err)
	}
}

func TestRetainedCommentMarksExpectedKeysIgnoreMutableOutput(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	retainedMarkProjects(t, database)
	const comment = "a6000000-0000-4000-8000-000000000001"
	changeRow(t, database, `insert into comments (id, issue_key, author, body)
		values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'independent source')`, comment)
	changeRow(t, database, `delete from comments where id = $1`, comment)
	err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `update comment_list_marks set project_key = 'BETA', copied_project_keys = '{BETA}',
			target_project_keys = '{BETA}' where comment_id = $1`, comment)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	metadata := rowSecurityMetadataOf(t, "comment_list_marks")
	var expected string
	if err := database.Pool.QueryRow(t.Context(), `select k.key_project_key from comment_list_marks t
		cross join lateral (`+metadata.ExpectedKeys+`) k where t.comment_id = $1`, comment).Scan(&expected); err != nil || expected != "ALPHA" {
		t.Fatalf("mutable output changed expected home to %q (%v)", expected, err)
	}
	changeRow(t, database, `update comment_list_marks set seq = seq + 1 where comment_id = $1`, comment)
	retainedMarkWant(t, database, comment, "ALPHA-1", "ALPHA", []string{}, "")
}

func TestRetainedCommentMarksFollowCredentialAskEditWithoutSemanticRewind(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedRowSecurityFile(t, database)
	const comment = "a7000000-0000-4000-8000-000000000001"
	changeRow(t, database, `insert into asks (id, artifact_id, author, question)
		values ($1, $2, '{"kind":"user","id":"dave","project":"BETA"}', 'From the project?')`, rowSecurityAsk, rowSecurityFile)
	changeRow(t, database, `insert into comments (id, artifact_id, author, body, ask_id)
		values ($1, $2, '{"kind":"user","id":"carol"}', 'old writer', $3)`, comment, rowSecurityFile, rowSecurityAsk)
	want := func(parties string) {
		t.Helper()
		for _, table := range []string{"comments where id", "comment_list_marks where comment_id"} {
			contentWant(t, database, `select owner || ' ' || parties::text from `+table+` = '`+comment+`'`, "person:carol "+parties)
		}
	}
	want("{person:carol}")
	var before int64
	if err := database.Pool.QueryRow(t.Context(), `select seq from comment_list_marks where comment_id = $1`, comment).Scan(&before); err != nil {
		t.Fatal(err)
	}
	contentCredentialWrite(t, database, "dave", "", `update asks set question = 'From me alone?', edited_at = now() where id = $1`, rowSecurityAsk)
	want("{person:carol,person:dave}")
	var after int64
	if err := database.Pool.QueryRow(t.Context(), `select seq from comment_list_marks where comment_id = $1`, comment).Scan(&after); err != nil || after != before {
		t.Fatalf("protection maintenance changed semantic sequence %d -> %d (%v)", before, after, err)
	}
	changeRow(t, database, `update comments set body = 'old writer changed the body' where id = $1`, comment)
	changeRow(t, database, `insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
		values ($1, 'session:recipient', 'btw', 'recipient')`, comment)
	if err := database.Pool.QueryRow(t.Context(), `select seq from comment_list_marks where comment_id = $1`, comment).Scan(&after); err != nil || after <= before {
		t.Fatalf("old comment/side writer failed to raise %d -> %d (%v)", before, after, err)
	}
}

func TestRetainedCommentMarksFillCapturesOnlyMatchingLiveSources(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, migrationBefore(t, 20261226000501))
	retainedMarkProjects(t, database)
	const comment = "a8000000-0000-4000-8000-000000000001"
	changeRow(t, database, `insert into comments (id, issue_key, author, body)
		values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'before retained capture')`, comment)
	if err := database.migrate(t.Context(), migrationsThrough(t, 20261226000501)); err != nil {
		t.Fatal(err)
	}
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, []keyFill{{
		table: "comment_list_mark_sources", over: "comments", run: fillRetainedCommentSources,
	}}); err != nil {
		t.Fatal(err)
	}
	retainedMarkWant(t, database, comment, "ALPHA-1", "ALPHA", []string{}, "")
	changeRow(t, database, `delete from comments where id = $1`, comment)
	retainedMarkWant(t, database, comment, "ALPHA-1", "ALPHA", []string{}, "")
	requireRowSecurityExpectedKeys(t, database, []string{"comment_list_marks", "comment_watermarks"})
}

func TestRetainedCommentWatermarksRequireActualRemovalProvenance(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	retainedMarkProjects(t, database)
	changeRow(t, database, `insert into comment_watermarks (issue_key, seq) values ('ALPHA-1', 7)`)
	changeRow(t, database, `delete from issues where key = 'ALPHA-1'`)
	plant(t, database, "comment_watermarks", map[string]any{
		"issue_key": "UNKNOWN-1", "seq": 9, "project_key": "ALPHA",
	})
	metadata := rowSecurityMetadataOf(t, "comment_watermarks")
	var total, incomplete, expected int
	if err := database.Pool.QueryRow(t.Context(), `select count(*),
		count(*) filter (where (`+metadata.Complete+`) is not true),
		(select count(*) from comment_watermarks t cross join lateral (`+metadata.ExpectedKeys+`) k)
		from comment_watermarks t`).Scan(&total, &incomplete, &expected); err != nil {
		t.Fatal(err)
	}
	if total != 2 || incomplete != 1 || expected != 1 {
		t.Fatalf("watermarks rows=%d incomplete=%d expected=%d, want 2/1/1", total, incomplete, expected)
	}
	var project string
	if err := database.Pool.QueryRow(t.Context(), `select k.key_project_key from comment_watermarks t
		cross join lateral (`+metadata.ExpectedKeys+`) k where t.issue_key = 'ALPHA-1'`).Scan(&project); err != nil || project != "ALPHA" {
		t.Fatalf("actual removed scope project=%q (%v), want ALPHA", project, err)
	}
}

func retainedMarkProjects(t *testing.T, database *Store) {
	t.Helper()
	for index, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
		plant(t, database, "issues", map[string]any{"key": project + "-1", "project_key": project, "number": index + 1})
	}
}

func retainedMarkWant(t *testing.T, database *Store, comment, issue, project string, targets []string, reader string) {
	t.Helper()
	var home string
	var gotTargets []string
	var gotReader *string
	if err := database.Pool.QueryRow(t.Context(), `select project_key, target_project_keys, reader_person
		from comment_list_marks where comment_id = $1 and issue_key = $2`, comment, issue).Scan(&home, &gotTargets, &gotReader); err != nil {
		t.Fatal(err)
	}
	actualReader := ""
	if gotReader != nil {
		actualReader = *gotReader
	}
	if home != project || !slices.Equal(gotTargets, targets) || actualReader != reader {
		t.Errorf("%s/%s protection=%s %v %q, want %s %v %q", issue, comment, home, gotTargets, actualReader, project, targets, reader)
	}
}

func retainedMarkRead(t *testing.T, database *Store, comment, projects, person string, full bool, want int) {
	t.Helper()
	ctx := context.Background()
	err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_sees', $1, true),
			set_config('dispatch.viewer_person', $2, true), set_config('dispatch.viewer_open', $3, true)`, projects, person, fmt.Sprint(full)); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(ctx, `select count(*) from comment_list_marks where comment_id = $1`, comment).Scan(&count); err != nil {
			return err
		}
		if count != want {
			t.Errorf("reader projects=%s person=%s full=%t sees %d marks, want %d", projects, person, full, count, want)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRetainedCommentFillTakesOwnerBeforeComment(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, migrationBefore(t, 20261226000501))
	retainedMarkProjects(t, database)
	const comment = "a9000000-0000-4000-8000-000000000001"
	changeRow(t, database, `insert into comments (id, issue_key, author, body)
		values ($1, 'ALPHA-1', '{"kind":"user","id":"carol"}', 'before retained capture')`, comment)
	if err := database.migrate(t.Context(), migrationsThrough(t, 20261226000501)); err != nil {
		t.Fatal(err)
	}
	var fill keyFill
	for _, candidate := range rowSecurityKeyFills() {
		if candidate.progress == "comment_list_mark_sources" {
			fill = candidate
		}
	}
	if fill.table == "" {
		t.Fatal("the retained source fill is absent")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if err := LockOwner(ctx, holder, IssueOwner("ALPHA-1")); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- database.fillTable(ctx, discardLog, RowSecurityClasses, fill)
	}()
	defer func() {
		cancel()
		_ = holder.Rollback(context.Background())
		if done != nil {
			testwait.ReceiveInCleanup(t, "the retained source fill to stop", done)
		}
	}()
	testwait.UntilBeforeAnswer(t, "the retained source fill to wait on its owner", "the retained source fill", done, func() (bool, bool) {
		var waiting bool
		if err := holder.QueryRow(ctx, `select exists (select from pg_locks
			where locktype = 'advisory' and not granted and pg_backend_pid() = any(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	if _, err := holder.Exec(ctx, `select id from comments where id = $1 for no key update nowait`, comment); err != nil {
		t.Fatalf("retained source fill locked the comment before its owner: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the retained source fill to finish", done); err != nil {
		t.Fatal(err)
	}
	done = nil
	retainedMarkWant(t, database, comment, "ALPHA-1", "ALPHA", []string{}, "")
	if record := readKeyFill(t, database, fill.progress); !record.done || record.filled != 1 {
		t.Fatalf("retained fill progress %+v, want one committed capture and done", record)
	}
}
