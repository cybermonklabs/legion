//go:build testhooks

package documents_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const typedText = "Opening line.\n\nThe red fox walks over the old bridge.\n\nClosing line.\n"

type typedBlock struct {
	t          *testing.T
	handler    http.Handler
	documents  *docs.Service
	artifactID string
	page       *apitest.SyncedPeer
	requests   *clocktest.Fake
	logged     *apitest.LogBuffer
	runs       int
}

func newTypedBlock(t *testing.T, documentClock clock.Clock) *typedBlock {
	t.Helper()
	requests := clocktest.New(time.Now())
	logged, logger := apitest.ServerLog()
	handler, _, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Clock: requests, DocumentClock: documentClock, Logger: logger, DocsTestOptions: apitest.DocsTestOptions{NoCompactionQueue: true, BrowserPeers: true},
	})
	api.SetServerWriteAttemptWaitForTest(served, func() time.Duration { return 0 })
	block := &typedBlock{t: t, handler: handler, documents: deps.Docs.(*docs.Service), requests: requests, logged: logged}
	block.artifactID = apitest.CreateInteractionIssue(t, handler, "TYPED", "Typed block", typedText).PrimaryArtifactID
	block.page = apitest.ConnectBrowserPeer(t, block.documents, block.artifactID)
	testcleanup.Add(t, block.page.Close)
	return block
}

func (b *typedBlock) types(before, letter string) {
	b.t.Helper()
	b.page.Edit(b.t, func(tree *pmdoc.Node) error {
		if !apitest.ReplaceInTextRun(tree, before, letter+before) {
			return fmt.Errorf("the page shows no %q", before)
		}
		return nil
	})
	shown := apitest.RenderDocument(b.t, b.page.Doc)
	testwait.Until(b.t, "the open document to hold the letter", func() (string, bool) {
		text, err := b.documents.Text(context.Background(), b.artifactID)
		if err != nil {
			b.t.Fatalf("read the open document: %v", err)
		}
		return text, text == shown
	})
}

func (b *typedBlock) betweenTheReadAndTheVersion(change func(run int)) {
	steps := make(map[*docs.Ledger]int)
	b.documents.OnWriteStepForTest(func(ledger *docs.Ledger) {
		if steps[ledger]++; steps[ledger] == 2 {
			b.runs++
			change(b.runs)
		}
	})
}

func (b *typedBlock) edit(key string, words ...string) *httptest.ResponseRecorder {
	b.t.Helper()
	var ops []map[string]any
	for at := 0; at < len(words); at += 2 {
		ops = append(ops, map[string]any{"op": "replace", "find": words[at], "with": words[at+1]})
	}
	request := newEditRequest(b.t.Context(), b.t, b.artifactID, map[string]any{"ops": ops})
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	response := httptest.NewRecorder()
	b.handler.ServeHTTP(response, request)
	return response
}

func (b *typedBlock) requireText(want string) {
	b.t.Helper()
	if got := testserver.DocumentMarkdown(b.t, b.handler, b.artifactID); got != want {
		b.t.Errorf("the document reads\n%s\nwant\n%s", got, want)
	}
	b.page.Barrier(b.t)
	if shown := apitest.RenderDocument(b.t, b.page.Doc); shown != want {
		b.t.Errorf("the page shows\n%s\nwant\n%s", shown, want)
	}
}

func TestAnEditLandsInThePauseAfterALetterOfSomebodyWhoTypesInItsBlock(t *testing.T) {
	t.Parallel()
	block := newTypedBlock(t, nil)
	waits, copies, waited := 0, 0, false
	block.betweenTheReadAndTheVersion(func(run int) {
		if waited = false; run < 3 {
			block.types("walks", "x")
		}
	})
	block.documents.OnAwaitingBlockChangeForTest(func(string) {
		waits++
		block.types("walks", "y")
		waited = true
	})
	block.documents.OnOpenCopyFollowsForTest(func(string) {
		if copies++; waited {
			t.Error("the edit copied the document after the letter that it waited for")
		}
	})
	before := len(apitest.AccessLines(t, block.logged))
	first := block.edit("typed", "red", "blue", "bridge", "tunnel")
	if first.Code != http.StatusOK {
		t.Fatalf("the edit = %d: %s", first.Code, first.Body.String())
	}
	if runs := accesslogtest.EditFields(apitest.OneAccessLogLine(t, block.logged, before))["edit_runs"]; runs != "3" || waits != 2 || copies != 3 {
		t.Errorf("the edit ran %s times, waited %d times and copied the document %d times, want 3, 2 and 3", runs, waits, copies)
	}
	const landed = "Opening line.\n\nThe blue fox xyxywalks over the old tunnel.\n\nClosing line.\n"
	block.requireText(landed)
	again := block.edit("typed", "red", "blue", "bridge", "tunnel")
	if again.Code != first.Code || !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
		t.Errorf("the edit sent again under its key = %d %s (replayed %t), want the answer of its last run", again.Code, again.Body.String(), apitest.Replayed(again))
	}
	block.requireText(landed)
}

func TestAnEditEndsBesideSomebodyWhoTypesInItsBlockWithoutAPause(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  time.Duration
		runs int
	}{
		{"three runs that take longer than the limit", 4 * time.Second, 3},
		{"runs until the limit", 700 * time.Millisecond, 5},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			block := newTypedBlock(t, nil)
			typed := ""
			block.betweenTheReadAndTheVersion(func(int) {
				block.requests.Advance(row.run)
				block.types("walks", "x")
				typed += "x"
			})
			block.documents.OnAwaitingBlockChangeForTest(func(string) {
				block.types("walks", "y")
				typed += "y"
			})
			response := block.edit("", "red", "blue")
			if response.Code != http.StatusServiceUnavailable || block.runs != row.runs {
				t.Errorf("the edit = %d after %d runs, want %d after %d: %s", response.Code, block.runs, http.StatusServiceUnavailable, row.runs, response.Body.String())
			}
			if said := response.Body.String(); !strings.Contains(said, `somebody is changing the block that begins \"The red fox `) || !strings.Contains(said, "DOC_SERVICE_UNAVAILABLE") {
				t.Errorf("the refusal %s does not name the block", said)
			}
			block.requireText(strings.Replace(typedText, "walks", typed+"walks", 1))
		})
	}
}

func TestAnEditThatWaitsForALetterHoldsNoOtherEdit(t *testing.T) {
	t.Parallel()
	block := newTypedBlock(t, clocktest.New(time.Now()))
	block.betweenTheReadAndTheVersion(func(run int) {
		if run == 1 {
			block.types("walks", "x")
		}
	})
	waits := 0
	block.documents.OnAwaitingBlockChangeForTest(func(string) {
		if waits++; waits > 1 {
			block.types("walks", "y")
			return
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- block.edit("", "Closing", "Final") }()
		if other := testwait.Receive(t, "the edit of another block to land while the first one waits", answered); other.Code != http.StatusOK {
			t.Errorf("the edit of another block = %d: %s", other.Code, other.Body.String())
		}
	})
	if response := block.edit("", "red", "blue"); response.Code != http.StatusOK || waits != 2 {
		t.Errorf("the edit = %d after %d waits, want %d after 2, since the change of another block ends no wait: %s", response.Code, waits, http.StatusOK, response.Body.String())
	}
	block.requireText("Opening line.\n\nThe blue fox xywalks over the old bridge.\n\nFinal line.\n")
}
