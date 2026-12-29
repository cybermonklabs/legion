package api

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestASearchForAPlanTasksHiddenKeyAfterAnAskMentionFindsNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	createTestProject(t, handler, "OPEN")
	createTestProject(t, handler, "HUSHKEY")
	open := createAtCutIssue(t, handler, "OPEN", "The open survey", nil)
	createAtCutIssue(t, handler, "HUSHKEY", "The first sealed survey", nil)
	sealed := createAtCutIssue(t, handler, "HUSHKEY", "The sealed survey", nil)
	plan := createIssueDocument(t, handler, open, "plan.md", "Write `:::ask{#q}` to ask a question.\n\n"+
		":::plan_task{#build issue=\"dispatch://"+sealed+"\"}\nSearch the cinnabar compass.\n:::\n")
	seedMember(t, database, deps, "bob", "full", "")
	accessWrite(t, database, "make HUSHKEY private to alice", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(ctx, tx, deps.Events, "HUSHKEY", "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, deps.Events, "HUSHKEY", model.ProjectPrivate, by)
		return err
	})
	awaitBackgroundWrites(t, served)

	for _, suffix := range []string{"", "&keywords_only=true"} {
		search := func(query string) ([]string, int) {
			t.Helper()
			target := "/api/v1/search/results?q=" + url.QueryEscape(query) + suffix
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, "bob")
			if response.Code != http.StatusOK {
				t.Fatalf("%s as bob: status=%d body=%s", target, response.Code, response.Body.String())
			}
			found := decodeBody[displaymodel.SearchResponse](t, response)
			var hits []string
			for _, result := range found.Results {
				hits = append(hits, result.Kind+" "+result.ID)
			}
			return hits, found.Total
		}
		if hits, _ := search("cinnabar"); !slices.Contains(hits, "document "+plan.ID) {
			t.Errorf("bob's search for an ordinary word of %s%s found %v, want its plan document %s", open, suffix, hits, plan.ID)
		}
		if hits, total := search(sealed); len(hits) != 0 || total != 0 {
			t.Errorf("bob's search for the private key %s%s found %v, total %d, want no hit and a total of 0", sealed, suffix, hits, total)
		}
	}
}
