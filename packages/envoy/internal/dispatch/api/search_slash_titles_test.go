package api

import (
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The owner's example (INFRA-8556): `write the spec for legion` finds the issue titled
// `Write "The Spec" for Dispatch/Legion/Envoy`, whose title holds legion only between slashes,
// which PostgreSQL's parser reads as one token with the words around it. It is the one issue
// whose name holds every word of the query, so the title list holds it and the answer leads with
// it, above issues whose texts hold some of the words more often than its own does.
func TestASearchFindsATitleWordWrittenBetweenSlashes(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	spec := createInteractionIssue(t, handler, "RSLASH", `Write "The Spec" for Dispatch/Legion/Envoy`,
		"One document that says what the three programs promise.")
	for _, issue := range []struct{ title, spec string }{
		{"Write a spec for the CLI", "Write the spec first. The spec says how to write each command: write it before the code, and spec every flag."},
		{"Legion spec cleanup", "The Legion spec lists each Legion role. Clean the spec of the Legion roles no daemon runs."},
		{"Write down the Legion daemon restarts", "Write down each restart of the Legion daemon: Legion, Legion, Legion."},
		{"Spec review checklist", "Each spec review reads the spec whole."},
	} {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "RSLASH", "title": issue.title, "spec": issue.spec, "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create the issue %q: status=%d body=%s", issue.title, response.Code, response.Body.String())
		}
	}
	const q = "write the spec for legion"
	ctx := t.Context()
	drainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	read, err := readBM25ForTest(ctx, tx, searchParameters{text: q, limit: searchDefaultLimit, who: model.Actor{Kind: "user", ID: "alice"}, viewer: everyProjectViewer}, time.Minute)
	_ = tx.Rollback(ctx)
	if err != nil {
		t.Fatalf("read %q: %v", q, err)
	}
	var titled []string
	for i := range read.ids {
		if read.lists[i] == searchListTitle {
			titled = append(titled, read.kinds[i]+"/"+read.ids[i])
		}
	}
	if !slices.Equal(titled, []string{"issue/" + spec.Key}) {
		t.Errorf("q=%q: the title list holds %v; want only the issue %s, whose name holds every word", q, titled, spec.Key)
	}
	for _, mode := range []string{"true", "false"} {
		body := searchResponse(t, handler, url.Values{"q": {q}, "kind": {"issue"}, "project": {"RSLASH"}, "keywords_only": {mode}}.Encode())
		var found []string
		for _, result := range body.Results {
			found = append(found, result.ID)
		}
		if len(found) == 0 || found[0] != spec.Key {
			t.Errorf("keywords_only=%s: q=%q answers %v; want %s first, the one issue whose title holds every word", mode, q, found, spec.Key)
		}
	}
}
