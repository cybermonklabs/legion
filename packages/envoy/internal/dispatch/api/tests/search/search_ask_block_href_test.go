//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func TestSearchLinksAnAskBlockOnlyWhileTheBlockIsANode(t *testing.T) {
	t.Parallel()
	const server = "https://dispatch.example"
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{"wibbleflorp": apitest.QueryVector()}}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Ask block links", "Context paragraph.\n")
	long := apitest.RandomBlockID(t, 3200)
	askBlock := func(id, question string) string {
		return ":::ask{#" + id + " urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n"
	}
	asks := []struct {
		word, block, question string
		node                  bool
		id                    string
	}{
		{word: "astrolabe", block: "kept", question: "Ship the astrolabe?", node: true},
		{word: "sextant", block: long, question: "Ship the sextant?"},
		{word: "quadrant", block: "gone", question: "Ship the quadrant?"},
	}
	for _, ask := range asks {
		written := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"actor": apitest.SessionActor(),
			"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": askBlock(ask.block, ask.question)}},
		})
		if written.Code != http.StatusOK {
			t.Fatalf("write the ask block for %q: status=%d body=%.400s", ask.question, written.Code, written.Body.String())
		}
		apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, ask.block, ask.question)
	}
	for index := range asks {
		asks[index].id = apitest.BlockAskID(t, handler, issue.Key, asks[index].block)
	}
	if resolved := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+asks[2].id+"/resolve", map[string]any{
		"kind": "retracted", "reason": "asked elsewhere", "actor": apitest.SessionActor(),
	}); resolved.Code != http.StatusOK {
		t.Fatalf("retract the ask of the block gone: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	if deleted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":          []map[string]string{{"op": "delete", "block": "gone"}},
		"precondition": map[string]string{"document": apitest.ReadDocumentPrecondition(t, handler, issue.PrimaryArtifactID).Token},
	}, "alice"); deleted.Code != http.StatusOK {
		t.Fatalf("delete the ask block gone: status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-delete")
	apitest.RequireIndexedAt(t, database, issue.PrimaryArtifactID, apitest.LatestVersion(t, database, issue.PrimaryArtifactID).Number)
	blocks, _ := apitest.ReadIndexedBlocks(t, database, issue.PrimaryArtifactID)
	if _, kept := blocks["kept"]; !kept {
		t.Fatalf("graph nodes = %v, want the block kept among them", blocks)
	}
	if _, gone := blocks["gone"]; gone {
		t.Fatalf("graph nodes = %v, want no node for the deleted block gone", blocks)
	}
	if _, stored := blocks[long]; stored {
		t.Fatalf("the block id of %d bytes is a graph node, want none past the bound", len(long))
	}

	testserver.WindowOwedOwners(t, deps)

	for index, ask := range asks {
		tag, err := database.Pool.Exec(context.Background(),
			`update embeddings set embedding = $2::vector, model = $3, embedded_hash = content_hash where kind = 'ask_part' and split_part(id, '#', 1) = 'ask/' || $1`,
			ask.id, embed.Literal(apitest.AngledVector(0.9-0.05*float64(index), 2+index)), embedder.Identity())
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("embed the window of the ask %q: %v (%d rows)", ask.question, err, tag.RowsAffected())
		}
	}

	requireHref := func(t *testing.T, results []displaymodel.SearchResult, askID, wantHref, wantRef string) {
		t.Helper()
		for _, result := range results {
			if result.Kind != "ask" || result.ID != askID {
				continue
			}
			if result.Href != wantHref {
				t.Fatalf("ask %s href = %.120q, want %.120q", askID, result.Href, wantHref)
			}
			fromHref, hrefOK := text.ParseRef(server+result.Href, text.NewOrigins(server))
			fromRef, refOK := text.ParseRef(wantRef, text.NewOrigins(server))
			if !hrefOK || !refOK || fromHref != fromRef {
				t.Fatalf("href %.120q reads as %#v (%v), want %s's %#v (%v)", result.Href, fromHref, hrefOK, wantRef, fromRef, refOK)
			}
			if read := apitest.GraphRequest(t, handler, url.Values{"to": {wantRef}}); read.Code != http.StatusOK {
				t.Fatalf("read %s: status=%d body=%.400s, want its node", wantRef, read.Code, read.Body.String())
			}
			return
		}
		t.Fatalf("results = %#v, want the ask %s among them", results, askID)
	}
	want := func(index int) (string, string) {
		ask := asks[index]
		if ask.node {
			return "/issues/" + issue.Key + "/spec#b-" + text.EncodeBlockID(ask.block), "dispatch://" + issue.Key + "/spec#b-" + text.EncodeBlockID(ask.block)
		}
		return "/issues/" + issue.Key + "/spec?ask=" + ask.id, "dispatch://" + issue.Key + "/ask/" + ask.id
	}

	t.Run("keyword", func(t *testing.T) {
		for index, ask := range asks {
			response := apitest.SearchResponse(t, handler, "q="+ask.word)
			if response.Degraded != "" {
				t.Fatalf("search %q degraded: %q", ask.word, response.Degraded)
			}
			href, ref := want(index)
			requireHref(t, response.Results, ask.id, href, ref)
		}
	})
	t.Run("meaning", func(t *testing.T) {
		response := apitest.SearchResponse(t, handler, "q=wibbleflorp")
		if response.Degraded != "" || len(response.Results) != len(asks) {
			t.Fatalf("meaning search = %#v, want the %d asks and no degradation", response, len(asks))
		}
		for index, ask := range asks {
			href, ref := want(index)
			requireHref(t, response.Results, ask.id, href, ref)
		}
	})
	t.Run("keyword only", func(t *testing.T) {
		embedder.Err = errors.New("embedder unavailable")
		for index, ask := range asks {
			response := apitest.SearchResponse(t, handler, "q="+ask.word)
			if response.Degraded == "" {
				t.Fatalf("search %q with the embedder failing is not degraded", ask.word)
			}
			href, ref := want(index)
			requireHref(t, response.Results, ask.id, href, ref)
		}
	})
}
