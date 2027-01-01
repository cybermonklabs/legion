//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestArtifactBlocksReferenceCanonicalMarkdownByteRanges(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "blocks.md", "content": "# Heading\n\nSecond paragraph\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create document: status=%d body=%s", created.Code, created.Body.String())
	}
	artifact := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	text := apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
		Token    string `json:"token"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifact.ID+"?include=text", nil, "alice"))
	blocksResponse := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/blocks", nil, "alice")
	if blocksResponse.Code != http.StatusOK {
		t.Fatalf("get blocks: status=%d body=%s", blocksResponse.Code, blocksResponse.Body.String())
	}
	blocks := apitest.DecodeBody[[]model.ArtifactBlock](t, blocksResponse)
	if len(blocks) != 2 {
		t.Fatalf("blocks = %#v, want heading and paragraph", blocks)
	}
	seen := map[string]bool{}
	for _, block := range blocks {
		if block.ID == "" || block.Token == "" || seen[block.ID] || block.From < 0 || block.To < block.From || block.To > len(text.Markdown) {
			t.Fatalf("invalid block %#v for markdown %q", block, text.Markdown)
		}
		seen[block.ID] = true
	}
	if text.Token == "" {
		t.Fatal("document text omitted its optimistic-concurrency token")
	}
	if got := text.Markdown[blocks[0].From:blocks[0].To]; got != "# Heading" || blocks[0].Type != "heading" {
		t.Fatalf("heading block = %q (%s), want # Heading", got, blocks[0].Type)
	}
	if got := text.Markdown[blocks[1].From:blocks[1].To]; got != "Second paragraph" || blocks[1].Type != "paragraph" {
		t.Fatalf("paragraph block = %q (%s), want Second paragraph", got, blocks[1].Type)
	}
	bySlug := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/artifacts/blocks-md/blocks", nil, "alice")
	if bySlug.Code != http.StatusOK {
		t.Fatalf("get blocks by issue slug: status=%d body=%s", bySlug.Code, bySlug.Body.String())
	}
}

func TestTheBlocksRoutesSayWhereMeaningSearchStands(t *testing.T) {
	t.Parallel()
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{}}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	issue := apitest.CreateInteractionIssue(t, handler, "EMBD", "Block embedding", "# Heading\n\nSecond paragraph\n")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Alpha.\n\nBeta."}, "alice")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "One.\n\nTwo."}, "alice")
	testserver.WindowOwedOwners(t, deps)
	documentBlocks := func(step string) []model.ArtifactBlock {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: get the document's blocks: status=%d body=%s", step, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[[]model.ArtifactBlock](t, response)
	}
	itemBlocks := func(step, path string) []displaymodel.ItemBlock {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: GET %s: status=%d body=%s", step, path, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[displaymodel.ItemBlocks](t, response).Blocks
	}
	requireEvery := func(step, what string, states []string, want string) {
		t.Helper()
		if len(states) < 2 {
			t.Fatalf("%s: the %s lists %d blocks, want at least two", step, what, len(states))
		}
		for index, state := range states {
			if state != want {
				t.Fatalf("%s: the %s's block %d reads embedding %q, want %q", step, what, index, state, want)
			}
		}
	}
	requireAll := func(step, want string) {
		t.Helper()
		document := make([]string, 0, 2)
		for _, block := range documentBlocks(step) {
			document = append(document, block.Embedding)
		}
		requireEvery(step, "document", document, want)
		for what, path := range map[string]string{
			"comment": "/api/v1/comments/" + comment.ID + "/blocks",
			"message": "/api/v1/messages/" + message.ID + "/blocks",
		} {
			states := make([]string, 0, 2)
			for _, block := range itemBlocks(step, path) {
				states = append(states, block.Embedding)
			}
			requireEvery(step, what, states, want)
		}
		thread := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+comment.ID+"?include=blocks", nil, "alice")
		if thread.Code != http.StatusOK {
			t.Fatalf("%s: read the comment's thread with its blocks: status=%d body=%s", step, thread.Code, thread.Body.String())
		}
		read := apitest.DecodeBody[struct {
			Blocks *displaymodel.ItemBlocks `json:"blocks"`
		}](t, thread)
		if read.Blocks == nil {
			t.Fatalf("%s: the comment's thread read with include=blocks carries no blocks", step)
		}
		states := make([]string, 0, 2)
		for _, block := range read.Blocks.Blocks {
			states = append(states, block.Embedding)
		}
		requireEvery(step, "comment's thread read", states, want)
	}

	requireAll("before the queue runs", model.BlockEmbeddingPending)
	apitest.ProcessAllPending(t, database, embedder)
	requireAll("once the queue drained", model.BlockEmbedded)

	apitest.RequireEdit(t, "reword", apitest.EditCommentAs(t, handler, comment.ID, "Alpha reworded.\n\nBeta.", nil, nil))
	testserver.WindowOwedOwners(t, deps)
	for index, block := range itemBlocks("after an edit", "/api/v1/comments/"+comment.ID+"/blocks") {
		if block.Embedding != model.BlockEmbeddingPending {
			t.Fatalf("after an edit: the comment's block %d reads embedding %q, want %q", index, block.Embedding, model.BlockEmbeddingPending)
		}
	}

	if _, err := database.Pool.Exec(context.Background(),
		`delete from embeddings where kind = 'message_block' and split_part(id, '#', 1) = 'message/' || $1`, message.ID); err != nil {
		t.Fatalf("drop the message's windows: %v", err)
	}
	for index, block := range itemBlocks("with no window", "/api/v1/messages/"+message.ID+"/blocks") {
		if block.Embedding != model.BlockNotEmbedded {
			t.Fatalf("with no window: the message's block %d reads embedding %q, want %q", index, block.Embedding, model.BlockNotEmbedded)
		}
	}
}

func TestTheTextRoutesCarryTheBlocksTheirMarkdownHolds(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateArtifactIssue(t, handler)
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "listing.md", "content": "# Heading\n\nSecond paragraph\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create document: status=%d body=%s", created.Code, created.Body.String())
	}
	artifact := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	onBlocks := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/blocks", nil, "alice")
	if onBlocks.Code != http.StatusOK {
		t.Fatalf("get blocks: status=%d body=%s", onBlocks.Code, onBlocks.Body.String())
	}
	listed := apitest.DecodeBody[[]model.ArtifactBlock](t, onBlocks)
	if len(listed) != 2 {
		t.Fatalf("the blocks route lists %#v, want a heading and a paragraph", listed)
	}
	if body := strings.TrimSpace(onBlocks.Body.String()); !strings.HasPrefix(body, "[") {
		t.Fatalf("the blocks route answers %s, want the bare array every older client reads", body)
	}
	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body":   "Which heading?",
		"anchor": map[string]string{"artifact": "listing-md", "quote": "# Heading"},
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("comment on the heading: status=%d body=%s", comment.Code, comment.Body.String())
	}
	withComment := apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v1/artifacts/"+artifact.ID+"/blocks", nil, "alice"))

	for _, route := range []struct{ name, path, addBlocks string }{
		{"by id", "/api/v2/artifacts/" + artifact.ID + "?include=text", ",blocks"},
		{"by issue slug", "/api/v1/issues/" + issue.Key + "/artifacts/listing-md/text", "?blocks=true"},
		{"by project slug", "/api/v1/projects/TEST/artifacts/" + testserver.CreateProjectDocument(t, handler, "TEST", "listing.md", "# Heading\n\nSecond paragraph\n").Slug + "/text", "?blocks=true"},
	} {
		t.Run(route.name, func(t *testing.T) {
			plain := apitest.DispatchRequest(t, handler, http.MethodGet, route.path, nil, "alice")
			if plain.Code != http.StatusOK {
				t.Fatalf("read the text: status=%d body=%s", plain.Code, plain.Body.String())
			}
			if strings.Contains(plain.Body.String(), `"blocks"`) {
				t.Fatalf("a request that asked for no blocks got %s", plain.Body.String())
			}
			response := apitest.DispatchRequest(t, handler, http.MethodGet, route.path+route.addBlocks, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("read the text with its blocks: status=%d body=%s", response.Code, response.Body.String())
			}
			answer := apitest.DecodeBody[struct {
				Markdown string                `json:"markdown"`
				Token    string                `json:"token"`
				Version  *int                  `json:"version"`
				Blocks   []model.ArtifactBlock `json:"blocks"`
			}](t, response)
			if answer.Token == "" || answer.Version == nil || *answer.Version != 1 {
				t.Fatalf("answer token=%q version=%v, want a token and version 1", answer.Token, answer.Version)
			}
			if len(answer.Blocks) != 2 {
				t.Fatalf("the text route lists %#v, want a heading and a paragraph", answer.Blocks)
			}
			for _, want := range []struct {
				index int
				text  string
				kind  string
			}{{0, "# Heading", "heading"}, {1, "Second paragraph", "paragraph"}} {
				block := answer.Blocks[want.index]
				if block.From < 0 || block.To > len(answer.Markdown) || block.To < block.From {
					t.Fatalf("block %#v does not index the markdown it came with (%q)", block, answer.Markdown)
				}
				if got := answer.Markdown[block.From:block.To]; got != want.text || block.Type != want.kind {
					t.Fatalf("block %d = %q (%s), want %q (%s)", want.index, got, block.Type, want.text, want.kind)
				}
			}
		})
	}

	withText := apitest.DecodeBody[struct {
		Blocks []model.ArtifactBlock `json:"blocks"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifact.ID+"?include=text,blocks", nil, "alice")).Blocks
	if !reflect.DeepEqual(withText, withComment) {
		t.Fatalf("the text route's blocks are\n%#v\nand the blocks route's are\n%#v", withText, withComment)
	}
	if withComment[0].References.Comments != 1 {
		t.Fatalf("the heading block carries %#v, want one comment", withComment[0].References)
	}

	for _, query := range []string{"?blocks=false", "?blocks=1", "?blocks="} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/text"+query, nil, "alice")
		if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"blocks"`) {
			t.Fatalf("GET /text%s: status=%d body=%s, want the text alone", query, response.Code, response.Body.String())
		}
	}
}
