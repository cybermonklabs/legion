package refs

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// recordedDocument is a transaction that queued a version of one document and holds the layout of
// the render that wrote it: its question blocks are what that layout answers
// (pmdoc.Layout.QuestionBlocks), which is false until the layout's blocks are measured.
type recordedDocument struct {
	queuedDocument
	layout *pmdoc.Layout
}

func (r recordedDocument) PendingQuestionBlocks(artifactID string) ([]pmdoc.QuestionBlock, bool) {
	if artifactID != r.id {
		return nil, false
	}
	return r.layout.QuestionBlocks()
}

// The question map of a queued version reads the question blocks the write's measured layout
// recorded and parses no block of the markdown, and it answers exactly the map the markdown's own
// parse answers, with no ask written inside a fenced code block. Where the layout is not measured
// it answers false, and the reader parses the markdown as before.
func TestAQueuedVersionsQuestionMapFromItsMeasuredLayoutEqualsTheMarkdowns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	pool := database.Pool
	alice := model.Actor{Kind: "user", ID: "alice"}
	mustExec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("exec %q: %v", sql, err)
		}
	}
	mustExec(`insert into projects (key, name, default_assignee) values ('QMAP', 'Question map project', 'alice')`)
	mustExec(`insert into issues (key, project_key, number, title, created_by, rank) values ('QMAP-1', 'QMAP', 1, 'Question map issue', '{"kind":"user","id":"alice"}', 'U')`)
	var doc string
	if err := pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('QMAP-1', 'QMAP', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&doc); err != nil {
		t.Fatalf("insert the document: %v", err)
	}
	for _, id := range []string{"q1", "q2", "q3"} {
		mustExec(`
			insert into asks (issue_key, author, question, block_id, block_artifact_id)
			values ('QMAP-1', '{"kind":"user","id":"alice"}', 'Question?', $1, $2::uuid)
		`, id, doc)
	}
	mustExec(`insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, 1, $2)`, doc, ":::ask{#q1}\nStored?\n:::\n")

	tree, err := pmdoc.Parse(makeLargeSpec(
		":::ask{#q2}\nWhich region goes first?\n:::",
		"```\n:::ask{#q1}\nWritten in code, so no question.\n:::\n```",
		":::ask{#q3}\nWhich owner holds the rollout?\n:::",
	))
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	parsed := pmdoc.QuestionBlocks(markdown)
	if len(parsed) != 2 || parsed[0].ID != "q2" || parsed[1].ID != "q3" {
		t.Fatalf("control: the queued markdown declares %#v, want q2 then q3", parsed)
	}

	read := func(name string, pending Pending, wantParses uint64) QuestionMapMeta {
		t.Helper()
		cache := NewQuestionBlocksCache()
		meta, err := QuestionMap(WithPending(ctx, pending), pool, alice, doc, cache)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if reads, parses := cache.MarkdownReads(), cache.BlockParses(); reads != 0 || parses != wantParses {
			t.Fatalf("%s: read %d stored markdowns and parsed %d, want 0 and %d", name, reads, parses, wantParses)
		}
		return meta
	}
	queued := queuedDocument{id: doc, markdown: markdown}
	fromMarkdown := read("the queued markdown parsed", queued, 1)
	if len(fromMarkdown.Questions) != 2 {
		t.Fatalf("the queued markdown's map is %#v, want q2 and q3", fromMarkdown.Questions)
	}
	unmeasured := read("an unmeasured layout", recordedDocument{queued, layout}, 1)
	if !reflect.DeepEqual(unmeasured, fromMarkdown) {
		t.Errorf("with an unmeasured layout the map is %#v, want the markdown's %#v", unmeasured, fromMarkdown)
	}
	if err := layout.MeasureBlocks(markdown, func(index int) (*pmdoc.Node, error) { return tree.Children[index], nil }); err != nil {
		t.Fatalf("measure the layout: %v", err)
	}
	measured := read("a measured layout", recordedDocument{queued, layout}, 0)
	if !reflect.DeepEqual(measured, fromMarkdown) {
		t.Errorf("from the measured layout the map is %#v, want the markdown's %#v", measured, fromMarkdown)
	}
}
