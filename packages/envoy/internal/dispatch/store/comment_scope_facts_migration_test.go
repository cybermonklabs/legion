package store_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const commentScopeFactsVersion = 20261226055917

func TestCommentScopeFactsInstallationPrefixesLegacyWritesAndReadiness(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	migrations, err := store.EmbeddedVersions()
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}
	beforeFacts := 0
	for _, m := range migrations {
		if m.Version < commentScopeFactsVersion && m.Version > beforeFacts {
			beforeFacts = m.Version
		}
	}
	if beforeFacts == 0 {
		t.Fatalf("no embedded migration precedes %d", commentScopeFactsVersion)
	}

	db := store.OpenMigratedTestStoreForTest(t, beforeFacts)
	specID, notesID := uuid.NewString(), uuid.NewString()
	rootID, legacyReplyID := uuid.NewString(), uuid.NewString()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('PREF', 'Prefix', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('PREF-1', 'PREF', 1, 'Migration prefix', '{"kind":"user","id":"alice"}', 'a')`,
	} {
		if _, err := db.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed legacy owner: %v", err)
		}
	}
	if _, err := db.Pool.Exec(ctx, `insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by) values
		($1::uuid, 'PREF-1', 'PREF', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}'),
		($2::uuid, 'PREF-1', 'PREF', 'notes', 'notes.md', 'doc', false, '{"kind":"user","id":"alice"}')`, specID, notesID); err != nil {
		t.Fatalf("seed legacy documents: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into comments (id, issue_key, author, body, anchor)
		values ($1::uuid, 'PREF-1', '{"kind":"user","id":"alice"}', 'Legacy root.', jsonb_build_object('artifact_id', $2::text))`, rootID, notesID); err != nil {
		t.Fatalf("seed legacy root: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into comments (id, issue_key, author, body, reply_to)
		values ($1::uuid, 'PREF-1', '{"kind":"user","id":"bob"}', 'Legacy reply.', $2::uuid)`, legacyReplyID, rootID); err != nil {
		t.Fatalf("seed legacy reply: %v", err)
	}
	var beforeLegacyWM, beforeLegacyMark int64
	if err := db.Pool.QueryRow(ctx, `select (select seq from comment_watermarks where issue_key='PREF-1'),
		(select seq from comment_list_marks where issue_key='PREF-1' and comment_id=$1::uuid)`, legacyReplyID).Scan(&beforeLegacyWM, &beforeLegacyMark); err != nil {
		t.Fatalf("read marks before the explicit legacy SQL mark: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `select comment_list_mark('PREF-1', null, $1::uuid)`, legacyReplyID); err != nil {
		t.Fatalf("mark through legacy pre-migration entrypoint: %v", err)
	}
	var legacyWM, legacyMark int64
	if err := db.Pool.QueryRow(ctx, `select (select seq from comment_watermarks where issue_key='PREF-1'),
		(select seq from comment_list_marks where issue_key='PREF-1' and comment_id=$1::uuid)`, legacyReplyID).Scan(&legacyWM, &legacyMark); err != nil || legacyWM <= beforeLegacyWM || legacyMark <= beforeLegacyMark {
		t.Fatalf("explicit legacy mark failed to advance watermark/mark (%d,%d)->(%d,%d), err=%v", beforeLegacyWM, beforeLegacyMark, legacyWM, legacyMark, err)
	}

	build := readiness.Build{ReleaseBuild: "prefix-build"}
	requireMissingItems := func(stage string, wantPresent, wantAbsent []string) {
		t.Helper()
		report, err := readiness.Check(ctx, db.Pool, build)
		if err != nil {
			t.Fatalf("%s: readiness.Check: %v", stage, err)
		}
		for _, item := range wantPresent {
			if !slices.Contains(report.Missing, item) {
				t.Errorf("%s: readiness missing %q omits %q", stage, report.Missing, item)
			}
		}
		for _, item := range wantAbsent {
			if slices.Contains(report.Missing, item) {
				t.Errorf("%s: readiness missing %q unexpectedly includes %q", stage, report.Missing, item)
			}
		}
	}

	const (
		migFacts = "migration 20261226055917_comment_scope_facts"
		migFill  = "migration 20261226061451_comment_scope_facts_fill"
		passFill = "pass " + readiness.PassCommentScopeFactsFill
	)
	requireMissingItems("before facts migration", []string{migFacts, migFill, passFill}, nil)

	if err := db.MigrateThrough(ctx, commentScopeFactsVersion); err != nil {
		t.Fatalf("migrate through %d: %v", commentScopeFactsVersion, err)
	}
	requireMissingItems("after facts migration before fill migration", []string{migFill, passFill}, []string{migFacts})

	var wmBefore, markBefore int64
	if err := db.Pool.QueryRow(ctx, `select coalesce((select seq from comment_watermarks where issue_key='PREF-1'),0),
		coalesce((select seq from comment_list_marks where issue_key='PREF-1' and comment_id=$1::uuid),0)`, legacyReplyID).Scan(&wmBefore, &markBefore); err != nil {
		t.Fatal(err)
	}
	postReplyID := uuid.NewString()
	if _, err := db.Pool.Exec(ctx, `insert into comments (id, issue_key, author, body, reply_to)
		values ($1::uuid, 'PREF-1', '{"kind":"user","id":"alice"}', 'Post-trigger reply.', $2::uuid)`, postReplyID, rootID); err != nil {
		t.Fatalf("legacy SQL insert between facts and fill migrations: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `select comment_list_mark('PREF-1', null, $1::uuid)`, legacyReplyID); err != nil {
		t.Fatalf("legacy SQL mark between facts and fill migrations: %v", err)
	}
	var postDoc string
	var postDeps int
	if err := db.Pool.QueryRow(ctx, `select document_id::text, (select count(*) from comment_scope_dependencies where comment_id=$1::uuid)
		from comment_scope_facts where comment_id=$1::uuid`, postReplyID).Scan(&postDoc, &postDeps); err != nil || postDoc != notesID || postDeps < 2 {
		t.Fatalf("post-trigger comment fact = (%q, %d deps, %v), want (%s, >=2)", postDoc, postDeps, err, notesID)
	}
	var wmAfter, markAfter int64
	if err := db.Pool.QueryRow(ctx, `select seq, (select seq from comment_list_marks where issue_key='PREF-1' and comment_id=$1::uuid)
		from comment_watermarks where issue_key='PREF-1'`, legacyReplyID).Scan(&wmAfter, &markAfter); err != nil || wmAfter <= wmBefore || markAfter <= markBefore {
		t.Fatalf("interrupted prefix legacy mark did not advance (%d,%d)->(%d,%d), err=%v", wmBefore, markBefore, wmAfter, markAfter, err)
	}

	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate to head: %v", err)
	}
	requireMissingItems("after fill migration before pass receipt", []string{passFill}, []string{migFacts, migFill})

	passed, err := db.FillCommentScopeFacts(ctx)
	if err != nil || passed != 3 {
		t.Fatalf("FillCommentScopeFacts = (%d, %v), want (3, nil)", passed, err)
	}
	if err := readiness.RecordPassReceipt(ctx, db.Pool, readiness.PassCommentScopeFactsFill, build.ReleaseBuild); err != nil {
		t.Fatal(err)
	}
	requireMissingItems("after fill and receipt", nil, []string{migFacts, migFill, passFill})

	for _, id := range []string{rootID, legacyReplyID, postReplyID} {
		var doc string
		if err := db.Pool.QueryRow(ctx, `select document_id::text from comment_scope_facts where comment_id=$1::uuid`, id).Scan(&doc); err != nil || doc != notesID {
			t.Fatalf("filled fact for %s = %q (%v), want %s", id, doc, err, notesID)
		}
	}

	if _, err := db.Pool.Exec(ctx, `update comments set anchor = null where id = $1::uuid`, rootID); err != nil {
		t.Fatalf("post-fill legacy re-anchor: %v", err)
	}
	for _, id := range []string{rootID, legacyReplyID, postReplyID} {
		var doc string
		if err := db.Pool.QueryRow(ctx, `select document_id::text from comment_scope_facts where comment_id=$1::uuid`, id).Scan(&doc); err != nil || doc != specID {
			t.Fatalf("post-fill updated fact for %s = %q (%v), want spec %s", id, doc, err, specID)
		}
	}
}
