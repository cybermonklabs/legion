//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const sightMeaning = "plantedmeaningonly"

type sightEmbedder struct{ *apitest.FakeEmbedder }

func (sightEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	vectors := make([][]float32, len(texts))
	for at, text := range texts {
		vectors[at] = apitest.DefaultVector()
		if strings.Contains(text, "planted") || strings.Contains(text, "Hidden") || strings.Contains(text, "HIDDEN") {
			vectors[at] = apitest.QueryVector()
		}
	}
	return vectors, nil
}

func embedSightMeaning(t *testing.T, tour *testserver.RouteTour) {
	t.Helper()
	embedder := sightEmbedder{FakeEmbedder: &apitest.FakeEmbedder{}}
	if !t.Run("the meaning of every planted text", func(t *testing.T) {
		for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemMessage, refs.ItemAsk} {
			owed, err := refs.ItemsOwedWindows(t.Context(), tour.Database.Pool, kind, "", 500)
			if err != nil {
				t.Fatalf("list the %ss without their windows: %v", kind, err)
			}
			for _, id := range owed {
				tx, err := tour.Database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatalf("begin the windows of %s %s: %v", kind, id, err)
				}
				if _, err := refs.WriteItemWindows(t.Context(), tx, kind, id); err != nil {
					_ = tx.Rollback(t.Context())
					t.Fatalf("write the windows of %s %s: %v", kind, id, err)
				}
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatalf("keep the windows of %s %s: %v", kind, id, err)
				}
			}
		}
		apitest.ProcessAllPending(t, tour.Database, embedder)
	}) {
		t.Errorf("seed the meaning of the planted texts: no search by meaning is walked")
		return
	}
	api.ServerDepsForTest(tour.Served).Embedder = embedder
}

func (p sightPlanter) askByMeaning() {
	word := url.Values{"q": {sightMeaning}}
	for _, pattern := range []string{"/search", "/search/results", "/search-results"} {
		p.ask(pattern, word)
	}
	for _, project := range []string{apitest.SightHidden, apitest.SightSeen} {
		p.call("GET /api/v1/projects/{key}/related", "/api/v1/projects/"+project+"/related", url.Values{"title": {sightMeaning}, "text": {"Which way does it go?"}})
	}
}

func (w *sightWriteWalk) meaning(writer sightWriter) {
	w.t.Helper()
	near := map[string]any{"title": sightMeaning, "text": "Which way does it go?"}
	issue := map[string]any{"project": apitest.SightSeen, "title": "A " + sightMeaning + " step by " + writer.who, "spec": "# Spec\n\nWhich way does it go?\n", "force": true}
	question := map[string]any{"question": "Which way does the " + sightMeaning + " go for " + writer.who + "?"}
	seen, visible := "/projects/"+apitest.SightSeen, "/issues/"+w.routed.visible.Key
	for _, write := range []sightWrite{
		{step: "texts near the hidden ones by meaning", pattern: "/api/v1/projects/{key}/related", path: "/api/v1" + seen + "/related", body: near},
		{step: "texts near the hidden ones by meaning, with the other projects", pattern: "/api/v2/projects/{key}/related-searches", path: "/api/v2" + seen + "/related-searches?include=other_projects", body: near},
		{step: "a question near the hidden ones by meaning", pattern: "/api/v1/issues/{key}/asks", path: "/api/v1" + visible + "/asks", body: question},
		{step: "a question near the hidden ones by meaning", pattern: "/api/v2/issues/{key}/asks", path: "/api/v2" + visible + "/asks", body: question},
		{step: "a new issue near the hidden ones by meaning", pattern: "/api/v1/issues", path: "/api/v1/issues", body: issue},
		{step: "a new issue near the hidden ones by meaning", pattern: "/api/v2/issues", path: "/api/v2/issues", body: issue},
	} {
		write.method = http.MethodPost
		w.try(writer, "", write)
	}
}
