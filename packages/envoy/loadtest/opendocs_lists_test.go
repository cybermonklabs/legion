package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestOpenDocsListsGiveTheNearestLiveDocumentsAndThoseThatFeedTheLoops runs loadgen open-docs-lists
// on a copy: docs.txt holds, for each row of the reading, the live documents whose newest version is
// nearest its size, 4 × M × the rows within its band of them, and none that is deleted, retired, far
// from every row or near only by an older version; fallback.txt holds the live documents with a
// mention or an ask block, M × the rows of them in order of their id.
func TestOpenDocsListsGiveTheNearestLiveDocumentsAndThoseThatFeedTheLoops(t *testing.T) {
	t.Parallel()
	c := newOpenDocsListsCopy(t)

	var near []string
	for _, d := range []int{0, 3, -6, 9, -12, 15, -18, 21} {
		near = append(near, c.document("LST-1", 1000+d))
	}
	c.document("LST-1", 1000-24)
	c.document("LST-1", 1000+27)
	big := c.document("LST-1", 20000)
	c.document("LST-1", 5000)
	c.document("LST-1", 1000, 7000)
	deleted := c.document("LST-1", 1000)
	c.exec(`insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, now(), '{"kind":"user","id":"alice"}'::jsonb, 1)`, deleted)
	retired := c.document("LST-1", 1000)
	c.exec(`insert into artifact_retirements (artifact_id) values ($1)`, retired)

	var feeding []string
	for i := range 4 {
		id := c.document("LST-1", 5000)
		if i%2 == 0 {
			c.mention(id)
		} else {
			c.askBlock(id)
		}
		feeding = append(feeding, id)
	}
	c.mention(deleted)
	c.askBlock(retired)

	docs, fallback := c.lists(`{"peak": {"documents": 3, "sockets": 3},
		"rows": [{"bytes": 1000, "sockets": 1}, {"bytes": 1000, "sockets": 1}, {"bytes": 20000, "sockets": 1}]}`)
	want := slices.Sorted(slices.Values(append(near, big)))
	if !slices.Equal(docs, want) {
		t.Errorf("docs.txt holds %d ids %v, want the %d live documents whose newest version is nearest the rows %v", len(docs), docs, len(want), want)
	}
	slices.Sort(feeding)
	if !slices.Equal(fallback, feeding[:3]) {
		t.Errorf("fallback.txt holds %v, want the first 3 by id of the live documents with a mention or an ask block %v", fallback, feeding)
	}

	out := filepath.Join(c.dir, "out")
	for _, bad := range []struct{ args []string }{
		{[]string{"-pg-file", c.pgFile, "-multiple", "0", "-out", out}},
		{[]string{"-multiple", "1", "-out", out}},
		{[]string{"-pg-file", c.pgFile, "-multiple", "1"}},
	} {
		if err := openDocsListsRun(bad.args); err == nil {
			t.Errorf("open-docs-lists %v ran, want a refusal", bad.args)
		}
	}
}

// TestOpenDocsListsKeepARestoredDocument runs loadgen open-docs-lists on a copy with two documents of
// the reading's size, each with a mention and each deleted once: the one restored since keeps its
// artifact_deletions row with a null mark, which Dispatch reads as live, so it is in both lists, and
// the one still deleted is in neither.
func TestOpenDocsListsKeepARestoredDocument(t *testing.T) {
	t.Parallel()
	c := newOpenDocsListsCopy(t)
	restored := c.document("LST-1", 1000)
	c.exec(`insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, null, null, 1)`, restored)
	deleted := c.document("LST-1", 1000)
	c.exec(`insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, now(), '{"kind":"user","id":"alice"}'::jsonb, 1)`, deleted)
	c.mention(restored)
	c.mention(deleted)

	docs, fallback := c.lists(`{"peak": {"documents": 2, "sockets": 2}, "rows": [{"bytes": 1000, "sockets": 1}, {"bytes": 1000, "sockets": 1}]}`)
	for name, got := range map[string][]string{openDocsListsDocs: docs, openDocsListsFallback: fallback} {
		if !slices.Equal(got, []string{restored}) {
			t.Errorf("%s holds %v, want the restored document %s alone, without the deleted %s", name, got, restored, deleted)
		}
	}
}

// TestOpenDocsListsHoldOnlyTheDocumentsTheDrivesBearerReads runs loadgen open-docs-lists on a copy
// with a public and a private project, each with a document of the reading's size that holds a
// mention. The drive reads each candidate's size with the deployment's shared agent token, which
// sees no private project and is answered 404 for its documents, so only the public project's
// document is in either list.
func TestOpenDocsListsHoldOnlyTheDocumentsTheDrivesBearerReads(t *testing.T) {
	t.Parallel()
	c := newOpenDocsListsCopy(t)
	c.exec(`insert into projects (key, name, next_number, default_assignee, visibility) values ('PRV', 'Private', 2, 'alice', 'private')`)
	c.exec(`insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('PRV-1', 'PRV', 1, 'private documents', 'triage', '{"kind":"user","id":"alice"}'::jsonb, 'm')`)
	public := c.document("LST-1", 1000)
	private := c.document("PRV-1", 1000)
	c.mention(public)
	c.mention(private)

	docs, fallback := c.lists(`{"peak": {"documents": 2, "sockets": 2}, "rows": [{"bytes": 1000, "sockets": 1}, {"bytes": 1000, "sockets": 1}]}`)
	for name, got := range map[string][]string{openDocsListsDocs: docs, openDocsListsFallback: fallback} {
		if !slices.Equal(got, []string{public}) {
			t.Errorf("%s holds %v, want the public project's document %s alone, without the private project's %s", name, got, public, private)
		}
	}
}

type openDocsListsCopy struct {
	t        *testing.T
	ctx      context.Context
	database *store.Store
	dir      string
	pgFile   string
}

func newOpenDocsListsCopy(t *testing.T) *openDocsListsCopy {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	dir := t.TempDir()
	pgFile := filepath.Join(dir, "pg-url")
	if err := os.WriteFile(pgFile, []byte(isolatedTestDatabaseURL(t, ctx, database)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &openDocsListsCopy{t: t, ctx: ctx, database: database, dir: dir, pgFile: pgFile}
	c.exec(`insert into people (email, member_kind) values ('alice', 'full')`)
	c.exec(`insert into projects (key, name, next_number, default_assignee) values ('LST', 'Lists', 2, 'alice')`)
	c.exec(`insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('LST-1', 'LST', 1, 'documents', 'triage', '{"kind":"user","id":"alice"}'::jsonb, 'm')`)
	return c
}

func (c *openDocsListsCopy) exec(sql string, args ...any) {
	c.t.Helper()
	if _, err := c.database.Pool.Exec(c.ctx, sql, args...); err != nil {
		c.t.Fatal(err)
	}
}

func (c *openDocsListsCopy) document(issue string, bytes ...int) string {
	c.t.Helper()
	var id string
	if err := c.database.Pool.QueryRow(c.ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		select key, project_key, 'doc-' || gen_random_uuid(), 'doc.md', 'doc', '{"kind":"user","id":"alice"}'::jsonb from issues where key = $1
		returning id::text`, issue).Scan(&id); err != nil {
		c.t.Fatal(err)
	}
	for i, n := range bytes {
		c.exec(`insert into artifact_versions (artifact_id, number, markdown, mime, size, named)
			values ($1::uuid, $2, repeat('x', $3), 'text/markdown', $3, true)`, id, i+1, n)
	}
	return id
}

func (c *openDocsListsCopy) mention(id string) {
	c.t.Helper()
	c.exec(`insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', 'LST-1')`, id)
}

func (c *openDocsListsCopy) askBlock(id string) {
	c.t.Helper()
	c.exec(`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1, 'b-ask', 'node-ask', 'ask', 'sha', 'Which?', 1, now())`, id)
}

func (c *openDocsListsCopy) lists(mix string) (docs, fallback []string) {
	c.t.Helper()
	mixFile := filepath.Join(c.dir, "mix.json")
	if err := os.WriteFile(mixFile, []byte(mix), 0o644); err != nil {
		c.t.Fatal(err)
	}
	out := filepath.Join(c.dir, "out")
	if err := openDocsListsRun([]string{"-pg-file", c.pgFile, "-multiple", "1", "-mix", mixFile, "-out", out}); err != nil {
		c.t.Fatal(err)
	}
	read := func(name string) []string {
		c.t.Helper()
		b, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			c.t.Fatal(err)
		}
		return strings.Fields(string(b))
	}
	return read(openDocsListsDocs), read(openDocsListsFallback)
}
