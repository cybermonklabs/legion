//go:build testhooks

package sight_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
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
	for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemAsk} {
		run(fmt.Sprintf("the windows of every %s", kind), func(t *testing.T) { writeSightWindows(t, tour.Database, kind) })
	}
	run("the text of every file", func(t *testing.T) {
		deps := api.ServerDepsForTest(tour.Served)
		if _, err := tour.Database.ExtractFileTexts(t.Context(), documents.FileObjectOpenerForTest(deps.Files), store.FileTextLane{}); err != nil {
			t.Fatalf("read the text of the planted files: %v", err)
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
}

func (w *sightWalk) meaning(writer sightCaller) {
	w.t.Helper()
	near := map[string]any{"title": sightMeaning, "text": "Which way does it go?"}
	seen, hidden := "/projects/"+apitest.SightSeen, "/projects/"+apitest.SightHidden
	for _, write := range []sightWrite{
		{step: "texts near the hidden ones by meaning", pattern: "/api/v1/projects/{key}/related", path: "/api/v1" + seen + "/related", body: near},
		{step: "texts near the hidden ones by meaning, with the other projects", pattern: "/api/v2/projects/{key}/related-searches", path: "/api/v2" + seen + "/related-searches?include=other_projects", body: near},
		{step: "texts near the hidden ones by meaning, in the hidden project", pattern: "/api/v1/projects/{key}/related", path: "/api/v1" + hidden + "/related", body: near, sent: []string{apitest.SightHidden}, pair: true},
		{step: "texts near the hidden ones by meaning, in the hidden project", pattern: "/api/v2/projects/{key}/related-searches", path: "/api/v2" + hidden + "/related-searches", body: near, sent: []string{apitest.SightHidden}, pair: true},
	} {
		write.method = http.MethodPost
		w.try(writer, "", write)
	}
	w.conversationsNear(writer)
}

type sightNear struct{ open, behind string }

// near files two issues of SEEN for each word, which have it in one comment each: an ordinary one, which every reader of
// SEEN gets, and a status comment whose line about an issue of HIDDEN alone holds the word, so only a reader of HIDDEN
// finds it.
func (w *sightWalk) near(words ...string) map[string]sightNear {
	w.t.Helper()
	comment := func(title, author, body string) string {
		key := apitest.CreatedIssue(w.t, "file "+title, w.send(w.member, sightWrite{method: http.MethodPost, path: "/api/v1/issues",
			body: map[string]any{"project": apitest.SightSeen, "title": title, "force": true}})).Key
		apitest.SeedExec(w.t, w.tour.Database, "the comment of "+title, `insert into comments (issue_key, author, body) values ($1, $2::jsonb, $3)`, key, author, body)
		return key
	}
	planted := map[string]sightNear{}
	for _, word := range words {
		planted[word] = sightNear{
			open: comment("An open step", `{"kind":"user","id":"`+apitest.SightControl+`"}`, "The "+word+" stands in the open."),
			behind: comment("A step above others", `{"kind":"system","id":"`+contracts.DispatchStatusCommentActor+`"}`,
				"Dispatch changed the issues below.\n\n- "+w.f.Hidden.Issue+" moved from `"+word+"` to `done` (`include_children`)"),
		}
	}
	apitest.DrainSearchItems(w.t, w.t.Context(), w.tour.Database)
	return planted
}

// writeNear sends a write whose text holds word and no other word to search by, since an answer offers three items at most.
// It holds the related items in the answer to what near filed for the word: the open issue for every writer, and the other
// one for a reader of HIDDEN alone.
func (w *sightWalk) writeNear(writer sightCaller, word string, near sightNear, write sightWrite, related func(*httptest.ResponseRecorder) []string) {
	w.t.Helper()
	write.step, write.method = write.step+" near a visible item and a hidden one by its words", http.MethodPost
	response := w.try(writer, "", write)
	if !taken(response) {
		closed := (writer.limited || writer.who == w.restricted.who) && response.Code == http.StatusForbidden && strings.Contains(response.Body.String(), `"RESTRICTED_MEMBER"`)
		if !closed {
			w.t.Errorf("%s as %s: %d %.300s, want the write taken", write.path, writer.who, response.Code, response.Body.String())
		}
		return
	}
	if offered := related(response); !slices.Contains(offered, near.open) || slices.Contains(offered, near.behind) != writer.seesHidden() {
		w.t.Errorf("%s %q as %s offers %v, want %s, which every reader finds by %q, and %s for a reader of HIDDEN alone",
			write.path, write.step, writer.who, offered, near.open, word, near.behind)
	}
}

func sightNearWord(kind string, writer sightCaller) string {
	return "quill" + kind + strings.ReplaceAll(writer.who, "-", "")
}

func (w *sightWalk) relatedOfWrite(response *httptest.ResponseRecorder) []string {
	w.t.Helper()
	return apitest.RelatedOwnerKeys(apitest.CrossAdvice(w.t, "the write near planted items", response).Related)
}

func (w *sightWalk) relatedOfBlock(response *httptest.ResponseRecorder) []string {
	w.t.Helper()
	checks, _ := apitest.DecisionBlockChecksOf(w.t, response)
	if len(checks) != 1 || checks[0].Suggestions == nil {
		w.t.Errorf("the edit that adds a question answers the checks %+v, want the one of its question", checks)
		return nil
	}
	return apitest.RelatedOwnerKeys(checks[0].Suggestions.Related)
}

func (w *sightWalk) conversationsNear(writer sightCaller) {
	w.t.Helper()
	word := func(kind, v string) string { return sightNearWord(kind+v, writer) }
	near := w.near(word("ask", "v1"), word("issue", "v1"), word("ask", "v2"), word("issue", "v2"))
	for _, v := range []string{"v1", "v2"} {
		base, ask, issue := "/api/"+v, word("ask", v), word("issue", v)
		w.writeNear(writer, ask, near[ask], sightWrite{step: "a question", pattern: base + "/issues/{key}/asks", path: base + "/issues/" + w.routed.visible.Key + "/asks",
			body: map[string]any{"question": "Is it the " + ask + "?"}}, w.relatedOfWrite)
		w.writeNear(writer, issue, near[issue], sightWrite{step: "a new issue", pattern: base + "/issues", path: base + "/issues",
			body: map[string]any{"project": apitest.SightSeen, "title": "The " + issue, "force": true}}, w.relatedOfWrite)
	}
}

func (w *sightWalk) documentsNear(writer sightCaller, v, document string) {
	w.t.Helper()
	ask, block := sightNearWord("ask"+v, writer), sightNearWord("block"+v, writer)
	near, base := w.near(ask, block), "/api/"+v
	at := base + "/artifacts/" + document
	w.writeNear(writer, ask, near[ask], sightWrite{step: "a question on a document", pattern: base + "/artifacts/{id}/asks", path: at + "/asks",
		body: map[string]any{"question": "Is it the " + ask + "?"}}, w.relatedOfWrite)
	w.writeNear(writer, block, near[block], sightWrite{step: "an edit that adds a question", pattern: base + "/artifacts/{id}/edits", path: at + "/edits",
		body: apitest.InsertAtEnd(":::ask{#near}\nIs it the " + block + "?\n:::")}, w.relatedOfBlock)
}
