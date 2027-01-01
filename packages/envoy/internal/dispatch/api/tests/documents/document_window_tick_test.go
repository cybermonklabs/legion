//go:build testhooks

package documents_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestADocumentWriteWritesNoWindowUnderTheIssueRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store:    database,
		Identity: apitest.HeaderIdentity(database),
		Settle:   time.Hour,
	})
	issue := apitest.CreateInteractionIssue(t, handler, "DWLK", "Hold the issue row", "A spec")

	document := countedRequest[apitest.UploadedArtifact](t, handler, "upload notes.md to "+issue.Key,
		"/api/v2/issues/"+issue.Key+"/artifacts",
		map[string]string{"name": "notes.md", "content": "# Notes\n\nThe stored paragraph.\n"})
	if windows := documentWindowTexts(t, database, document.Artifact.ID); len(windows) != 0 {
		t.Fatalf("the write of document %s left the windows %v, want none", document.Artifact.ID, windows)
	}
	if owed := documentsOwedWindows(t, database); !slices.Contains(owed, document.Artifact.ID) {
		t.Fatalf("the write left document %s neither windowed nor owed its windows: %v", document.Artifact.ID, owed)
	}
}

func documentWindowTexts(t *testing.T, database *store.Store, artifactID string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select text_snapshot from embeddings
		where kind = $1 and split_part(id, '#', 1) = $2 order by id
	`, refs.DocumentWindowKind, artifactID)
	if err != nil {
		t.Fatalf("read the windows of document %s: %v", artifactID, err)
	}
	windows, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the windows of document %s: %v", artifactID, err)
	}
	return windows
}

func documentsOwedWindows(t *testing.T, database *store.Store) []string {
	t.Helper()
	owed, err := refs.DocumentsOwedWindows(context.Background(), database.Pool, "", 100)
	if err != nil {
		t.Fatalf("list the documents owed their windows: %v", err)
	}
	return owed
}
