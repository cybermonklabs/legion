//go:build testhooks

package documents_test

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestEveryRowReadsAListLongerThanAPageInItsOrder(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const session, held = "s-more-than-a-page", 201
	apitest.SeedExec(t, database, "a conversation of more files than a page holds", `
		insert into artifacts (session_id, slug, name, kind, created_by, created_at)
		select $1, 'file-' || n, 'file-' || n || '.png', 'image', '{"kind":"user","id":"alice"}',
			now() - make_interval(secs => $2::int - n)
		from generate_series(1, $2::int) as n
	`, session, held)

	files := apitest.EveryRow[model.Artifact](t, handler, "/api/v2/agents/"+session+"/artifacts", "alice")
	if len(files) != held {
		t.Fatalf("a conversation of %d files answers %d rows", held, len(files))
	}
	for index, file := range files {
		if want := fmt.Sprintf("file-%d", index+1); file.Slug != want {
			t.Fatalf("row %d is %s, want %s: the list is oldest first", index, file.Slug, want)
		}
	}
	if none := apitest.EveryRow[model.Artifact](t, handler, "/api/v2/agents/s-of-no-file/artifacts", "alice"); none == nil || len(none) != 0 {
		t.Fatalf("a conversation of no file answers %#v, want an empty list", none)
	}
}

func TestDocumentBlocksReadsTheLiveDocumentsBlocksInOrder(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Blocks in order", "# Plan\n\nFirst.\n\nSecond.\n")
	var types []string
	blocks := apitest.DocumentBlocks(t, handler, issue.PrimaryArtifactID, "alice")
	for _, block := range blocks {
		types = append(types, block.Type)
	}
	if want := []string{"heading", "paragraph", "paragraph"}; !reflect.DeepEqual(types, want) || blocks[1].From >= blocks[2].From {
		t.Fatalf("the document's blocks are %+v, want %v in the order of the text", blocks, want)
	}
	empty := apitest.EmptyDocument(t, handler, issue.Key, "Draft notes")
	if none := apitest.DocumentBlocks(t, handler, empty.ID, "alice"); len(none) != 0 {
		t.Fatalf("an empty document's blocks are %+v, want none", none)
	}
}
