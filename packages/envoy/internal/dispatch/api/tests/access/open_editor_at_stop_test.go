//go:build testhooks

package access_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAStopKeepsAnOpenEditorUntilItsCredentialEnds(t *testing.T) {
	t.Parallel()
	const check = time.Second
	pair := testserver.NewCheckPair(t, check)
	artifactID := pair.CreateSpec(t)
	opened := pair.B.Clock.Now()
	editor := pair.B.OpenDocument(t, artifactID, pair.Cookie)
	api.ServerBackgroundForTest(pair.B.Served).Stop()
	pair.A.SignOut(t)

	entryEnds := opened.Add(identity.IdentityCacheTTL)
	testserver.SocketChecksResolve(t, pair.B.Served, pair.B.Clock, pair.B.Reads, opened.Add(check), entryEnds, check,
		apitest.DocumentSocketOpen(editor), "the editor open at the stop")
	editor.AppendToFirstParagraph(t, " Typed during the stop.")
	editor.Barrier(t)
	apitest.SocketClosesAtNext(t, pair.B.Reads, entryEnds, "the editor open at the stop", apitest.DocumentSocketOpen(editor))
	testwait.Receive(t, "the editor's close at the first check after its sign-in's entry ended", editor.Connection().Ended)

	if err := pair.B.Documents.Shutdown(context.Background()); err != nil {
		t.Fatalf("settle the documents: %v", err)
	}
	var stored string
	if err := pair.Database.Pool.QueryRow(context.Background(),
		`select coalesce(markdown, '') from artifact_versions where artifact_id = $1 order by number desc limit 1`, artifactID).Scan(&stored); err != nil {
		t.Fatalf("read the document's latest version: %v", err)
	}
	if !strings.Contains(stored, "Typed during the stop.") {
		t.Fatalf("the settled document holds %q, want the edit typed during the stop", stored)
	}
}
