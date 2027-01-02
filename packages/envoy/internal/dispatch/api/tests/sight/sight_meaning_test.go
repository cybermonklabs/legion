//go:build testhooks

package sight_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func writeSightWindows(t *testing.T, database *store.Store, kind refs.ItemKind) {
	t.Helper()
	owed, err := refs.ItemsOwedWindows(t.Context(), database.Pool, kind, "", 500)
	if err != nil {
		t.Fatalf("list the %ss without their windows: %v", kind, err)
	}
	for _, id := range owed {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			_, err := refs.WriteItemWindows(t.Context(), tx, kind, id)
			return err
		}); err != nil {
			t.Fatalf("write the windows of %s %s: %v", kind, id, err)
		}
	}
}

func windowSightTexts(t *testing.T, tour *testserver.RouteTour) {
	t.Helper()
	run, wait := apitest.SideBySide(t)
	for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemMessage, refs.ItemAsk} {
		run(fmt.Sprintf("the windows of every %s", kind), func(t *testing.T) { writeSightWindows(t, tour.Database, kind) })
	}
	run("the text of every file", func(t *testing.T) {
		deps := api.ServerDepsForTest(tour.Served)
		if _, err := tour.Database.ExtractFileTexts(t.Context(), documents.FileObjectOpenerForTest(deps.Files), store.FileTextLane{}); err != nil {
			t.Fatalf("read the text of the planted files: %v", err)
		}
		for wrote := true; wrote; {
			var err error
			if wrote, err = tour.Database.WriteFreshFilePieces(t.Context()); err != nil {
				t.Fatalf("write the pieces of the planted long file: %v", err)
			}
		}
	})
	wait()
}

func (p sightPlanter) plantMeaningSoFar() {
	p.t.Helper()
	p.turn.apart(func() {
		windowSightTexts(p.t, p.tour)
		queue, release := apitest.HeldSearchQueue(p.t, p.tour.Database, sightEmbedder{FakeEmbedder: &apitest.FakeEmbedder{}})
		defer release()
		for embedded := 1; embedded > 0; {
			var err error
			if embedded, _, _, _, err = embedqueue.ProcessBatch(p.t.Context(), queue); err != nil {
				p.t.Fatalf("embed the texts planted so far: %v", err)
			}
		}
	})
}

func embedSightMeaning(t *testing.T, tour *testserver.RouteTour) {
	t.Helper()
	embedder := sightEmbedder{FakeEmbedder: &apitest.FakeEmbedder{}}
	if !t.Run("the meaning of every planted text", func(t *testing.T) {
		windowSightTexts(t, tour)
		apitest.ProcessAllPending(t, tour.Database, embedder)
		if state := storedFileText(t, tour, "planted38filetext"); state != "text" {
			t.Errorf("the planted file's text is %q in file_text, so no search reads it", state)
		}
	}) {
		t.Errorf("seed the meaning of the planted texts: no search by meaning is walked")
		return
	}
	api.ServerDepsForTest(tour.Served).Embedder = embedder
}

func storedFileText(t *testing.T, tour *testserver.RouteTour, word string) string {
	t.Helper()
	var state string
	if err := tour.Database.Pool.QueryRow(t.Context(), `select state from file_text where text like '%' || $1 || '%'`, word).Scan(&state); err != nil {
		return err.Error()
	}
	return state
}

func (p sightPlanter) askByMeaning() {
	for _, word := range []string{sightMeaning, "planted20title", "planted21spec", "planted22document", "planted24question", "planted26commentcorrected", "planted28messagecorrected", "planted38filetext", "planted05sessiontitle"} {
		for _, pattern := range []string{"/search", "/search/results", "/search-results"} {
			p.ask(pattern, url.Values{"q": {word}})
		}
	}
	p.ask("/long-file-search-results", url.Values{"q": {"planted93laterfiletext"}})
}

func (w *sightWalk) meaning(writer sightCaller) {
	w.t.Helper()
	near := map[string]any{"title": sightMeaning, "text": "Which way does it go?"}
	issue := map[string]any{"project": apitest.SightSeen, "title": "A " + sightMeaning + " step by " + writer.who, "spec": "# Spec\n\nWhich way does it go?\n", "force": true}
	question := map[string]any{"question": "Which way does the " + sightMeaning + " go for " + writer.who + "?"}
	seen, hidden, visible := "/projects/"+apitest.SightSeen, "/projects/"+apitest.SightHidden, "/issues/"+w.routed.visible.Key
	for _, write := range []sightWrite{
		{step: "texts near the hidden ones by meaning", pattern: "/api/v1/projects/{key}/related", path: "/api/v1" + seen + "/related", body: near},
		{step: "texts near the hidden ones by meaning, with the other projects", pattern: "/api/v2/projects/{key}/related-searches", path: "/api/v2" + seen + "/related-searches?include=other_projects", body: near},
		{step: "texts near the hidden ones by meaning, in the hidden project", pattern: "/api/v1/projects/{key}/related", path: "/api/v1" + hidden + "/related", body: near, sent: []string{apitest.SightHidden}, pair: true},
		{step: "texts near the hidden ones by meaning, in the hidden project", pattern: "/api/v2/projects/{key}/related-searches", path: "/api/v2" + hidden + "/related-searches", body: near, sent: []string{apitest.SightHidden}, pair: true},
		{step: "a question near the hidden ones by meaning", pattern: "/api/v1/issues/{key}/asks", path: "/api/v1" + visible + "/asks", body: question},
		{step: "a question near the hidden ones by meaning", pattern: "/api/v2/issues/{key}/asks", path: "/api/v2" + visible + "/asks", body: question},
		{step: "a new issue near the hidden ones by meaning", pattern: "/api/v1/issues", path: "/api/v1/issues", body: issue},
		{step: "a new issue near the hidden ones by meaning", pattern: "/api/v2/issues", path: "/api/v2/issues", body: issue},
	} {
		write.method = http.MethodPost
		w.try(writer, "", write)
	}
}
