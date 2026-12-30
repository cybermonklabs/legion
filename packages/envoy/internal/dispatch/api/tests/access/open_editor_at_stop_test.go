//go:build testhooks

package access_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStopKeepsAnOpenEditorUntilItsCredentialEnds(t *testing.T) {
	t.Parallel()
	const check = time.Second
	pair := newCheckPair(t, check)
	artifactID := pair.CreateSpec(t)
	opened := pair.b.Clock.Now()
	editor := pair.b.OpenDocument(t, artifactID, pair.cookie)
	api.ServerBackgroundForTest(pair.b.Served).Stop()
	pair.a.SignOut(t)

	entryEnds := opened.Add(identity.IdentityCacheTTL)
	testserver.SocketChecksResolve(t, pair.b.Served, pair.b.Clock, pair.b.Reads, opened.Add(check), entryEnds, check,
		func() bool { return !apitest.Ended(editor.Connection().Ended) }, "the editor open at the stop")
	editor.AppendToFirstParagraph(t, " Typed during the stop.")
	editor.Barrier(t)
	apitest.SocketClosesAtNext(t, pair.b.Reads, entryEnds, "the editor open at the stop", apitest.DocumentSocketOpen(editor))
	testwait.Receive(t, "the editor's close at the first check after its sign-in's entry ended", editor.Connection().Ended)

	if err := pair.b.Documents.Shutdown(context.Background()); err != nil {
		t.Fatalf("settle the documents: %v", err)
	}
	var stored string
	if err := pair.database.Pool.QueryRow(context.Background(),
		`select coalesce(markdown, '') from artifact_versions where artifact_id = $1 order by number desc limit 1`, artifactID).Scan(&stored); err != nil {
		t.Fatalf("read the document's latest version: %v", err)
	}
	if !strings.Contains(stored, "Typed during the stop.") {
		t.Fatalf("the settled document holds %q, want the edit typed during the stop", stored)
	}
}
