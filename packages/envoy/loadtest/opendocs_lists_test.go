package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestOpenDocsListsGiveTheNearestLiveDocumentsAndThoseThatFeedTheLoops runs loadgen open-docs-lists
// on a copy: docs.txt holds, for each row of the reading, the live documents whose newest version is
// nearest its size, 4 × M × the rows within its band of them, and none that is deleted, retired, far
// from every row or near only by an older version; fallback.txt holds the live documents with a
// mention or an ask block, M × the rows of them in order of their id.
func TestOpenDocsListsGiveTheNearestLiveDocumentsAndThoseThatFeedTheLoops(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	dir := t.TempDir()
	pgFile := filepath.Join(dir, "pg-url")
	if err := os.WriteFile(pgFile, []byte(isolatedTestDatabaseURL(t, ctx, database)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into people (email, member_kind) values ('alice', 'full')`)
	exec(`insert into projects (key, name, next_number, default_assignee) values ('LST', 'Lists', 2, 'alice')`)
	exec(`insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('LST-1', 'LST', 1, 'documents', 'triage', '{"kind":"user","id":"alice"}'::jsonb, 'm')`)
	document := func(bytes ...int) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('LST-1', 'LST', 'doc-' || gen_random_uuid(), 'doc.md', 'doc', '{"kind":"user","id":"alice"}'::jsonb) returning id::text`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		for i, n := range bytes {
			exec(`insert into artifact_versions (artifact_id, number, markdown, mime, size, named)
				values ($1::uuid, $2, repeat('x', $3), 'text/markdown', $3, true)`, id, i+1, n)
		}
		return id
	}

	var near []string
	for _, d := range []int{0, 3, -6, 9, -12, 15, -18, 21} {
		near = append(near, document(1000+d))
	}
	document(1000 - 24)
	document(1000 + 27)
	big := document(20000)
	document(5000)
	document(1000, 7000)
	deleted := document(1000)
	exec(`insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, now(), '{"kind":"user","id":"alice"}'::jsonb, 1)`, deleted)
	retired := document(1000)
	exec(`insert into artifact_retirements (artifact_id) values ($1)`, retired)

	var feeding []string
	for i := range 4 {
		id := document(5000)
		if i%2 == 0 {
			exec(`insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', 'LST-1')`, id)
		} else {
			exec(`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
				values ($1, 'b-ask', 'node-ask', 'ask', 'sha', 'Which?', 1, now())`, id)
		}
		feeding = append(feeding, id)
	}
	exec(`insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', 'LST-1')`, deleted)
	exec(`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1, 'b-ask', 'node-ask', 'ask', 'sha', 'Which?', 1, now())`, retired)

	mix := filepath.Join(dir, "mix.json")
	if err := os.WriteFile(mix, []byte(`{"peak": {"documents": 3, "sockets": 3},
		"rows": [{"bytes": 1000, "sockets": 1}, {"bytes": 1000, "sockets": 1}, {"bytes": 20000, "sockets": 1}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if err := openDocsListsRun([]string{"-pg-file", pgFile, "-multiple", "1", "-mix", mix, "-out", out}); err != nil {
		t.Fatal(err)
	}
	list := func(name string) []string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Fields(string(b))
	}
	want := slices.Sorted(slices.Values(append(near, big)))
	if got := list(openDocsListsDocs); !slices.Equal(got, want) {
		t.Errorf("docs.txt holds %d ids %v, want the %d live documents whose newest version is nearest the rows %v", len(got), got, len(want), want)
	}
	slices.Sort(feeding)
	if got := list(openDocsListsFallback); !slices.Equal(got, feeding[:3]) {
		t.Errorf("fallback.txt holds %v, want the first 3 by id of the live documents with a mention or an ask block %v", got, feeding)
	}

	for _, bad := range []struct{ args []string }{
		{[]string{"-pg-file", pgFile, "-multiple", "0", "-out", out}},
		{[]string{"-multiple", "1", "-out", out}},
		{[]string{"-pg-file", pgFile, "-multiple", "1"}},
	} {
		if err := openDocsListsRun(bad.args); err == nil {
			t.Errorf("open-docs-lists %v ran, want a refusal", bad.args)
		}
	}
}
