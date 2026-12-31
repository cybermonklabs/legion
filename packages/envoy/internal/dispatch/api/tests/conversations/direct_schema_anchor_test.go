//go:build testhooks

package conversations_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnAnchoredCommentRetriesWithoutClosingTheRoomOrLosingItsBrowserFlush(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	var service *docs.Service
	handler, database, _, _ := testserver.NewInteractionServer(t, func(database *store.Store) docs.API {
		service = docs.New(docs.Deps{Store: database, Settle: time.Hour, MarkWait: time.Second, Identity: apitest.HeaderIdentity(database), TestHooks: true})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
		return service
	})
	issue := apitest.CreateInteractionIssue(t, handler, "SCHEMA", "An anchored retry", "The quick brown fox.")
	peer := apitest.ConnectBrowserPeer(t, service, issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.Close)
	if err := service.HoldRoomPersistenceUntilFlush(issue.PrimaryArtifactID, time.Hour); err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() {
		if err := service.ReleaseRoomPersistenceForTest(issue.PrimaryArtifactID); err != nil {
			t.Errorf("release the room's persistence hold: %v", err)
		}
	})
	peer.AppendToFirstParagraph(t, " A browser keystroke.")
	apitest.WaitForLiveText(t, service, issue.PrimaryArtifactID, "The quick brown fox. A browser keystroke.\n")
	stored, err := docs.StoredTreeForTest(context.Background(), database, issue.PrimaryArtifactID)
	if err != nil {
		t.Fatal(err)
	}
	before, err := pmdoc.Render(stored)
	if err != nil || strings.Contains(before, "A browser keystroke.") {
		t.Fatalf("the held browser edit is already durable: markdown=%q error=%v", before, err)
	}
	checks := apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body":   "An anchored comment stored once.",
		"anchor": map[string]any{"artifact": "spec", "quote": "quick"},
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("comment=%d %s", response.Code, response.Body.String())
	}
	if *checks != 2 {
		t.Fatalf("the anchored comment reached %d commit checks, want both attempts", *checks)
	}
	var comments int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from comments where issue_key = $1`, issue.Key).Scan(&comments); err != nil {
		t.Fatal(err)
	}
	if comments != 1 {
		t.Fatalf("stored %d anchored comments, want one", comments)
	}
	var markdown string
	if err := database.Pool.QueryRow(context.Background(), `select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1`, issue.PrimaryArtifactID).Scan(&markdown); err != nil {
		t.Fatal(err)
	}
	if strings.Count(markdown, "A browser keystroke.") != 1 {
		t.Fatalf("the stored anchored version holds the browser text %q, want it once", markdown)
	}
	if err := service.ReleaseRoomPersistenceForTest(issue.PrimaryArtifactID); err != nil {
		t.Fatal(err)
	}
	peer.Barrier(t)
	counters, err := service.RoomCounters(issue.PrimaryArtifactID)
	if err != nil || counters.RoomFailures != 0 || counters.RoomCloses != 0 {
		t.Fatalf("room counters=%+v error=%v, want no failure or close", counters, err)
	}
}
