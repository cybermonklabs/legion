package docs

import (
	"context"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestAnUploadAfterACompactedHistoryOfRewritesKeepsTheIDAndTheCommentOfAnUnchangedBlock(t *testing.T) {
	t.Parallel()
	thread := uploadThread{id: "5d3c1b0a-1111-4222-8333-444455556666", quote: "quick brown fox", paragraph: "Kept: the quick brown fox."}
	text := func(rewrite int) string {
		opening := ""
		for at := range rewrite % 3 {
			opening += fmt.Sprintf("Opening %d of rewrite %d.\n\n", at, rewrite)
		}
		return opening + thread.paragraph + fmt.Sprintf("\n\n"+
			"Rewrite %[1]d says **word%[1]d** and `code%[1]d` beside [link%[1]d](https://example.test/%[1]d).\n\n"+
			"- first point of rewrite %[1]d\n- second point of rewrite %[1]d\n", rewrite)
	}
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	upload := func(service *Service, rewrite int) {
		t.Helper()
		if _, err := joinedReplaceText(service, artifactID, text(rewrite), model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatalf("upload rewrite %d: %v", rewrite, err)
		}
	}
	keptID := func(service *Service) (id string) {
		t.Helper()
		pmdoc.Walk(liveTree(t, service, artifactID), func(node *pmdoc.Node) bool {
			if node.Type == "paragraph" && pmdoc.TextContent(node) == thread.paragraph {
				id = node.ID()
			}
			return true
		})
		if id == "" {
			t.Fatalf("the document holds no paragraph %q with an id", thread.paragraph)
		}
		return id
	}

	writer := newTestServiceOn(t, database)
	upload(writer, 0)
	anchorUploadThread(t, writer, artifactID, thread)
	want := keptID(writer)
	for rewrite := 1; rewrite <= 5; rewrite++ {
		upload(writer, rewrite)
	}

	var updates [][]byte
	for _, row := range storedRows(t, database, artifactID) {
		updates = append(updates, row.update)
	}
	unmerged, _, misread, err := fold(context.Background(), memoryUpdates(updates), maxUpdateItems)
	if err != nil || misread != nil {
		t.Fatalf("fold the stored rows: %v, misread %v", err, misread)
	}
	compactAged(t, NewPgVersioned(database), database, artifactID)
	rows := storedRows(t, database, artifactID)
	if len(updates) < 6 || len(rows) != 1 || len(rows[0].update) >= len(unmerged) {
		t.Fatalf("the compaction turned %d rows into %d, the first of %d bytes; want at least 6 into 1, smaller than the %d bytes that hold every deleted item",
			len(updates), len(rows), len(rows[0].update), len(unmerged))
	}
	t.Logf("%d rows, %d bytes unmerged, compacted to %d bytes", len(updates), len(unmerged), len(rows[0].update))

	reader := newTestServiceOn(t, database)
	if got := keptID(reader); got != want {
		t.Errorf("after the compaction the unchanged paragraph has the id %q, want %q", got, want)
	}
	for _, rewrite := range []int{6, 7, 8} {
		upload(reader, rewrite)
		tree := liveTree(t, reader, artifactID)
		if got := keptID(reader); got != want {
			t.Errorf("after the upload of rewrite %d the unchanged paragraph has the id %q, want %q", rewrite, got, want)
		}
		requireThreadOnItsParagraph(t, reader, tree, thread)
	}
}
