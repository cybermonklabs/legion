//go:build testhooks

package artifacts_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const newerAskAttribute = "test_newer_attr"

func useNewerAskManifest(t *testing.T) {
	t.Helper()
	testcleanup.Add(t, installNewerAskManifest(t))
}

func installNewerAskManifest(t *testing.T) func() {
	t.Helper()
	var manifest map[string]any
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &manifest); err != nil {
		t.Fatalf("decode the manifest: %v", err)
	}
	for _, typ := range manifest["types"].([]any) {
		block := typ.(map[string]any)
		if block["name"] == "ask" {
			block["attributes"].(map[string]any)[newerAskAttribute] = map[string]any{"kind": "string"}
		}
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("encode the manifest: %v", err)
	}
	restore, err := pmdoc.UseManifestForTest(encoded)
	if err != nil {
		t.Fatalf("install the manifest: %v", err)
	}
	return restore
}

func newerRendering(t *testing.T, markdown, blockID, value string) string {
	t.Helper()
	restore := installNewerAskManifest(t)
	defer restore()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	held := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "ask" && node.ID() == blockID {
			node.Attrs.Block[newerAskAttribute] = value
			held = true
		}
		return true
	})
	if !held {
		t.Fatalf("%q holds no ask block %q", markdown, blockID)
	}
	rendered, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render %q with the newer attribute: %v", markdown, err)
	}
	return rendered
}

func newerBuildDocuments(t *testing.T, database *store.Store, settle time.Duration) (http.Handler, *docs.Service) {
	t.Helper()
	service := docs.New(docs.Deps{Store: database, Identity: apitest.HeaderIdentity(database), Settle: settle})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
	deps, err := api.NewDeps(api.DepsInput{
		Store:       database,
		Identity:    apitest.HeaderIdentity(database),
		AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		Docs:        service,
		ServerURL:   "https://dispatch.example",
	})
	if err != nil {
		t.Fatalf("new API dependencies of the newer build: %v", err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, api.Register(mux, t.Context(), deps).Wait)
	return mux, service
}

//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault) and pmdoc's schema manifest (useNewerAskManifest, pmdoc.UseManifestForTest).
func TestAVersionWhoseApprovedVersionHoldsNewerContentIsWrittenByABuildThatReadsIt(t *testing.T) {
	logged := apitest.CaptureLog(t)
	handler, database, documents := testserver.SettlingCarryDocuments(t, 20*time.Millisecond)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Approved newer content", "Context\n\n"+regionAsk+"\n:::decision{#day}\nWe ship on Friday.\n:::\n")
	apitest.IndexedDecisionBlocks(t, handler, issue.Key, issue.PrimaryArtifactID, map[string]string{"region": "Which region goes first?"})
	testserver.AwaitSettled(t, database, issue.PrimaryArtifactID)
	approved := apitest.LatestVersion(t, database, issue.PrimaryArtifactID).Number
	apitest.ApproveVersion(t, handler, issue.PrimaryArtifactID, "alice", approved)

	written, err := database.Pool.Exec(ctx, `
		update artifact_versions set markdown = $3 where artifact_id = $1 and number = $2
	`, issue.PrimaryArtifactID, approved, newerRendering(t, testserver.VersionMarkdown(t, handler, issue.PrimaryArtifactID, approved), "region", "first"))
	if err != nil || written.RowsAffected() != 1 {
		t.Fatalf("store the newer build's rendering of version %d: %v, %d rows; want one", approved, err, written.RowsAffected())
	}

	read, err := pmdoc.Parse("::::decision{#day}\nWe ship on Friday.\n\n:::reading{#r1}\nThe agent reads it as Friday morning.\n:::\n::::\n")
	if err != nil {
		t.Fatalf("parse the decision with its reading: %v", err)
	}
	peer := apitest.ConnectBrowserPeer(t, documents, issue.PrimaryArtifactID)
	peer.Edit(t, func(tree *pmdoc.Node) error {
		for _, block := range tree.Children {
			if block.ID() == "day" {
				block.Children = append(block.Children, read.Children[0].Children[1])
				return nil
			}
		}
		return errors.New("the document holds no decision day")
	})
	peer.Barrier(t)
	refusal := testwait.UntilPolling(t, 10*time.Millisecond, "a settlement to meet the approved version's attribute", func() (string, bool) {
		log := logged.String()
		for line := range strings.Lines(log) {
			if strings.Contains(line, newerAskAttribute) {
				return line, true
			}
		}
		return log, false
	})
	if !strings.Contains(refusal, "no version written") || !strings.Contains(refusal, "a build that reads the element writes it") || !strings.Contains(refusal, fmt.Sprintf("version %d", approved)) {
		t.Fatalf("settlement log = %q, want it to say it wrote no version, that a build that reads the element writes it, and which version holds the element", refusal)
	}
	var latest int
	if err := database.Pool.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1`, issue.PrimaryArtifactID).Scan(&latest); err != nil {
		t.Fatalf("read the latest version: %v", err)
	}
	if latest != approved {
		t.Fatalf("this build wrote version %d over an approved version it cannot read, want no version past %d", latest, approved)
	}
	apitest.RequireNoCarry(t, handler, issue.PrimaryArtifactID, 1, "approved")

	if !apitest.DocumentOwesSettlement(t, database, issue.PrimaryArtifactID) {
		t.Fatal("the document owes no settlement; want the row this build left")
	}
	peer.CloseAndWait(t)
	if err := documents.Evict(ctx, issue.PrimaryArtifactID); err != nil {
		t.Fatalf("give up this build's room: %v", err)
	}
	useNewerAskManifest(t)
	newer, service := newerBuildDocuments(t, database, apitest.PastTheRun)
	apitest.SetLiveBlockAttributes(t, service, issue.PrimaryArtifactID, "region", map[string]any{newerAskAttribute: "first"})
	apitest.SettledVersion(t, newer, service, issue.PrimaryArtifactID, approved+1)
	apitest.RequireReviewCarriedWith(t, newer, issue.PrimaryArtifactID, approved+1, approved, apitest.ReadingCarrySentence(approved), nil)
}
