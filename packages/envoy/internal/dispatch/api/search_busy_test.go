package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

type heldSearchEmbedder struct {
	fakeEmbedder
	entered chan struct{}
	release chan struct{}
}

func (e *heldSearchEmbedder) Embed(ctx context.Context, texts []string, kind embed.InputType) ([][]float32, error) {
	if kind == embed.InputQuery {
		select {
		case e.entered <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		select {
		case <-e.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return e.fakeEmbedder.Embed(ctx, texts, kind)
}

func TestSearchBusyAnswersAtOnce(t *testing.T) {
	// Not parallel: captureLog swaps the default logger.
	e := &heldSearchEmbedder{
		fakeEmbedder: fakeEmbedder{vectors: map[string][]float32{"sextant": queryVector()}},
		entered:      make(chan struct{}, 8),
		release:      make(chan struct{}),
	}
	handler, _, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: e})
	answers := make(chan *httptest.ResponseRecorder, 5)
	defer func() {
		if e.release != nil {
			close(e.release)
		}
	}()
	for range 4 {
		go func() { answers <- searchRequest(t, handler, "q=sextant") }()
	}
	for range 4 {
		select {
		case <-e.entered:
		case <-time.After(2 * time.Second):
			t.Fatal("four searches did not reach the embedder")
		}
	}
	go func() { answers <- searchRequest(t, handler, "q=sextant") }()
	select {
	case <-e.entered:
		t.Fatal("fifth search started a meaning request instead of returning SEARCH_BUSY")
	case response := <-answers:
		var result struct {
			Code string `json:"code"`
		}
		result = decodeBody[struct {
			Code string `json:"code"`
		}](t, response)
		if response.Code != http.StatusServiceUnavailable || result.Code != "SEARCH_BUSY" || response.Header().Get("Retry-After") != "1" {
			t.Fatalf("unexpected busy response: %d %s %s", response.Code, response.Header().Get("Retry-After"), response.Body)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("fifth search waited instead of returning SEARCH_BUSY")
	}
	logged := captureLog(t)
	v2 := searchRequestOn(t, handler, "/api/v2/search-results", "q=sextant")
	if v2.Code != http.StatusServiceUnavailable || v2.Header().Get("Retry-After") != "1" {
		t.Errorf("unexpected v2 busy response: %d %s", v2.Code, v2.Body)
	}
	lines := accessLines(t, logged)
	if len(lines) != 1 || !strings.Contains(lines[0], "search_shape=busy") {
		t.Errorf("v2 busy search wrote request lines %v, want one with search_shape=busy", lines)
	}
	local := srv.relatedMeaningStage(t.Context(), nil, "", "sextant", nil, nil, false)
	if local.reason != relatedReasonMeaningFailed {
		t.Errorf("related stage returned %q with all four slots held, want %q", local.reason, relatedReasonMeaningFailed)
	}
	_, crossErr := srv.relatedOtherProjects(t.Context(), queryVector(), "ACME", e.Identity(), nil)
	var crossRefusal *apiError
	if !errors.As(crossErr, &crossRefusal) || crossRefusal.code != apicode.SearchBusy {
		t.Errorf("cross-project related search returned %v with all four slots held, want SEARCH_BUSY", crossErr)
	}
	if response := searchRequest(t, handler, "q=sextant&keywords_only=true"); response.Code != http.StatusOK {
		t.Fatalf("keyword-only search refused: %d %s", response.Code, response.Body)
	}
	close(e.release)
	for range 4 {
		response := <-answers
		if response.Code != http.StatusOK {
			t.Fatalf("admitted search failed: %d %s", response.Code, response.Body)
		}
	}
	if response := searchRequest(t, handler, "q=sextant"); response.Code != http.StatusOK {
		t.Fatalf("search slots were not released: %d %s", response.Code, response.Body)
	}
	e.release = nil
}
