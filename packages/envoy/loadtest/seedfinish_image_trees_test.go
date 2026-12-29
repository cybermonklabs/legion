package main

import (
	"context"
	"log"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type imageTreeGateDB struct{ pgSession }

func (db imageTreeGateDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.HasPrefix(sql, "select ") && strings.Contains(sql, "to_regclass('public.") {
		return imageFinishRow{value: false}
	}
	return db.pgSession.QueryRow(ctx, sql, args...)
}

func TestImageDisplayTreesUseNativeCutoffKindsModeAndVersion(t *testing.T) {
	for _, schema := range append([]string{"compiled"}, fillCompatibilityServers(t)...) {
		t.Run(schema, func(t *testing.T) {
			t.Parallel()
			var db *store.Store
			if schema == "compiled" {
				db = storetest.Open(t)
			} else {
				db = openFillCompatibilityDatabase(t, schema)
			}
			checkImageDisplayTreeFixture(t, db)
		})
	}
}

func checkImageDisplayTreeFixture(t *testing.T, db *store.Store) {
	t.Helper()
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, append([]any{pgx.QueryExecModeSimpleProtocol}, args...)...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	cutoff := time.Date(2031, 12, 29, 12, 0, 0, 0, time.UTC)
	for _, version := range []int{40, 41} {
		if err := store.EnsureTextTreePartition(ctx, db.Pool, version); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into people (email, member_kind) values ('alice', 'full') on conflict do nothing;
		insert into projects (key, name, default_assignee) values ('TREE', 'Tree gate', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('TREE-1', 'TREE', 1, 'Tree gate', '{"kind":"user","id":"alice"}', 'U');
		truncate text_trees;
		delete from text_tree_builds;
		delete from text_tree_rebuild`)
	exec(`insert into text_tree_builds (build_commit, version, last_started) values ('older', 40, $1::timestamptz - interval '1 day'), ('native', 41, $1);
		insert into text_tree_rebuild (version, through, done) values (40, $1::timestamptz, true), (41, $1, true)`, cutoff)
	for _, row := range []struct {
		body string
		at   time.Time
	}{
		{"the eligible comment", cutoff.Add(-time.Hour)},
		{"the inclusive lower boundary", cutoff.Add(-30 * 24 * time.Hour)},
		{"before the lower boundary", cutoff.Add(-30*24*time.Hour - time.Microsecond)},
		{"the exclusive upper boundary", cutoff},
	} {
		exec(`insert into comments (issue_key, author, body, created_at) values ('TREE-1', '{"kind":"user","id":"alice"}', $1, $2)`, row.body, row.at)
	}
	exec(`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
		values ('11111111-1111-4111-8111-111111111111', 'TREE-1', 'TREE', 'plan', 'Plan', 'doc', '{"kind":"user","id":"alice"}');
		insert into artifact_versions (artifact_id, number, markdown, created_at)
		values ('11111111-1111-4111-8111-111111111111', 1, 'A document version has no fill tree', $1::timestamptz - interval '1 hour')`, cutoff)
	var logged strings.Builder
	fin := seedFinisher{lg: log.New(&logged, "", 0), now: time.Now, timeout: time.Second,
		sleep: func(context.Context, time.Duration) bool {
			t.Fatal("the completed native fill's missing trees caused another wait")
			return false
		}}
	check := func(want string) {
		t.Helper()
		err := fin.waitImageBootWork(ctx, imageTreeGateDB{db.Pool})
		if want == "" {
			if err != nil {
				t.Fatal(err)
			}
		} else if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("tree gate = %v, want %q", err, want)
		}
	}
	check("comment=2")
	exec(`insert into text_trees (sum, mode, version, tree)
		select sha256(convert_to(body, 'UTF8')), 0, 41, convert_to('{}', 'UTF8') from comments where issue_key = 'TREE-1'`)
	check("comment=2")
	exec(`insert into text_trees (sum, mode, version, tree)
		select sha256(convert_to(body, 'UTF8')), 2, 40, convert_to('{}', 'UTF8') from comments where issue_key = 'TREE-1'`)
	check("comment=2")
	exec(`insert into text_trees (sum, mode, version, tree)
		select sha256(convert_to(body, 'UTF8')), 2, 41, convert_to('{}', 'UTF8') from comments
		where body in ('the eligible comment', 'the inclusive lower boundary')`)
	check("")
	for _, row := range []struct {
		kind, sql string
		mode      int
		texts     []string
	}{
		{"message", `insert into messages (issue_key, author, body, created_at) values ('TREE-1', '{"kind":"user","id":"alice"}', 'Message', $1::timestamptz - interval '1 hour')`, 2, []string{"Message"}},
		{"broadcast", `insert into broadcasts (author, body, delivery, created_at) values ('{"kind":"user","id":"alice"}', 'Broadcast', 'all', $1::timestamptz - interval '1 hour')`, 2, []string{"Broadcast"}},
		{"ask", `insert into asks (issue_key, author, question, options, state, answer, created_at)
			values ('TREE-1', '{"kind":"user","id":"alice"}', 'Question', '[{"id":"a","label":"Label","description":"Description"}]',
			'answered', '{"user":"alice","selected":["a"],"text":"Answer","at":"2031-12-29T11:00:00Z"}', $1::timestamptz - interval '1 hour');
			insert into asks (issue_key, author, question, state, resolution, created_at)
			values ('TREE-1', '{"kind":"user","id":"alice"}', 'Resolved question', 'resolved', '{"kind":"withdrawn","reason":"Resolution","actor":{"kind":"user","id":"alice"},"at":"2031-12-29T11:00:00Z"}', $1::timestamptz - interval '1 hour')`, 0, []string{"Question", "Label", "Description", "Answer", "Resolved question", "Resolution"}},
		{"review", `insert into artifact_reviews (artifact_id, version, state, actor, reason, created_at)
			values ('11111111-1111-4111-8111-111111111111', 1, 'changes_requested', '{"kind":"user","id":"alice"}', 'Review', $1::timestamptz - interval '1 hour')`, 0, []string{"Review"}},
		{"result", `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, observed, commit_sha, verdict, actor, created_at)
			values ('TREE-1', 'TREE-1', '11111111-1111-4111-8111-111111111111', 'check', 1, 'sum', 'tester', 'Result', repeat('a',40), 'pass', '{"kind":"user","id":"alice"}', $1::timestamptz - interval '1 hour')`, 0, []string{"Result"}},
		{"component", `insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ('TREE', 'acme/repo', 'main', 1, '{"kind":"user","id":"alice"}');
			insert into architecture_snapshots (project_key, commit, files, imported_at) values ('TREE', 'deadbeef', '{}', $1::timestamptz - interval '1 hour');
			insert into components (project_key, id, title, prose, snapshot_id, source_id)
			select 'TREE', 'front', 'Front', 'Component', snapshot.id, source.id from architecture_snapshots snapshot, architecture_sources source
			where snapshot.project_key = 'TREE' and source.project_key = 'TREE'`, 0, []string{"Component"}},
	} {
		exec(row.sql, cutoff)
		check(row.kind + "=" + strconv.Itoa(len(row.texts)))
		exec(`insert into text_trees (sum, mode, version, tree)
			select sha256(convert_to(text, 'UTF8')), $1::smallint, 41, convert_to('{}', 'UTF8') from unnest($2::text[]) text`, row.mode, row.texts)
		check("")
	}
	for _, row := range []struct {
		kind, attributes string
		texts            []string
	}{
		{"risk", `{"heading":"Heading","early_warning":"Warning","prevention":"Prevention"}`, []string{"Heading", "Warning", "Prevention"}},
		{"constraint", `{"standard":"Standard","reference":"Reference","measurement":"Measurement","value":"Value","taken_where":"Place"}`, []string{"Standard", "Reference", "Measurement", "Value", "Place"}},
		{"lens", `{"verdict":"Verdict"}`, []string{"Verdict"}},
		{"interaction", `{"words":"Interaction"}`, []string{"Interaction"}},
		{"lens_kind", `{"words":"Lens kind"}`, []string{"Lens kind"}},
	} {
		exec(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ($1, 'tree-gate', $1, 'project', 'live', $2::jsonb, $3::timestamptz - interval '1 hour', '{"kind":"user","id":"alice"}', 0)`, row.kind, row.attributes, cutoff)
		check(row.kind + "=" + strconv.Itoa(len(row.texts)))
		exec(`insert into text_trees (sum, mode, version, tree)
			select sha256(convert_to(text, 'UTF8')), 0, 41, convert_to('{}', 'UTF8') from unnest($1::text[]) text`, row.texts)
		check("")
	}
	exec(`insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('block', 'lens/tree-gate#finding', 'block', 'project', 'live', $1::timestamptz - interval '1 hour', '{"kind":"user","id":"alice"}', 0);
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('block', 'lens/tree-gate#finding', 'part_of', 'lens', 'tree-gate', $1::timestamptz - interval '1 hour', '{"kind":"user","id":"alice"}', 0),
		('block', 'lens/tree-gate#finding', 'text', 'value', 'Finding', $1::timestamptz - interval '1 hour', '{"kind":"user","id":"alice"}', 0)`, cutoff)
	check("lens_block=1")
	exec(`insert into text_trees (sum, mode, version, tree) values (sha256(convert_to('Finding', 'UTF8')), 0, 41, convert_to('{}', 'UTF8'))`)
	check("")
	if !strings.Contains(logged.String(), "version=41") || !strings.Contains(logged.String(), cutoff.Format(time.RFC3339)) {
		t.Fatalf("tree gate did not report the native version and cutoff: %s", &logged)
	}
	exec(`delete from text_tree_rebuild where version = 41`)
	check("no fill cursor")
	exec(`insert into text_tree_rebuild (version, through, done) values (41, $1, false)`, cutoff)
	check("unfinished")
}
