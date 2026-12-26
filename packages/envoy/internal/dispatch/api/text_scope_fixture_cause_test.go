package api

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestScopedVisibilityFixturePreservesEachOriginalNodeCause(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := qmCreateIssue(t, handler, database, "CAUSE", "Fixture cause preservation", "# Spec\n\nThe original document.\n")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The original comment."}, "alice")
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Does the original cause survive reservation?",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the original ask: status=%d body=%s", response.Code, response.Body.String())
	}
	ask := decodeBody[model.Ask](t, response)
	awaitBackgroundWrites(t, served)
	var documentKey string
	if err := database.Pool.QueryRow(t.Context(), `select ref_key from artifacts where id = $1::uuid`, issue.PrimaryArtifactID).Scan(&documentKey); err != nil {
		t.Fatalf("read the created document's graph address: %v", err)
	}
	for _, target := range []struct{ kind, id string }{
		{graphstore.KindArtifact, documentKey},
		{graphstore.KindAsk, ask.ID},
		{graphstore.KindComment, comment.ID},
	} {
		t.Run(target.kind, func(t *testing.T) {
			read := func() graphstore.Node {
				t.Helper()
				node, found, err := graphstore.ReadNode[graphstore.NoAttributes](t.Context(), database.Pool, target.kind, target.id)
				if err != nil || !found {
					t.Fatalf("read the original %s node: found=%t error=%v", target.kind, found, err)
				}
				return node
			}
			original := read()
			if original.SourceEvent <= graphstore.NoEvent || original.Visibility != graphstore.VisibilityProject {
				t.Fatalf("the created %s has cause %d and visibility %q, want a caused project-visible node", target.kind, original.SourceEvent, original.Visibility)
			}
			before, err := graphstore.History(t.Context(), database.Pool, target.kind, target.id, graphstore.AttributeVisibility)
			if err != nil {
				t.Fatalf("read the original visibility history: %v", err)
			}
			setScopedNodeVisibility(t, database, target.kind, target.id, privateNodeAuthor(), graphstore.VisibilityAuthor)
			reserved := original
			reserved.Visibility = graphstore.VisibilityAuthor
			if got := read(); !reflect.DeepEqual(got, reserved) {
				t.Fatalf("reservation changed more than %s visibility: got %+v, want %+v", target.kind, got, reserved)
			}
			setScopedNodeVisibility(t, database, target.kind, target.id, privateNodeAuthor(), graphstore.VisibilityProject)
			if got := read(); !reflect.DeepEqual(got, original) {
				t.Fatalf("restoration changed the original %s node: got %+v, want %+v", target.kind, got, original)
			}
			after, err := graphstore.History(t.Context(), database.Pool, target.kind, target.id, graphstore.AttributeVisibility)
			if err != nil {
				t.Fatalf("read the restored visibility history: %v", err)
			}
			if len(after) != len(before)+2 {
				t.Fatalf("%s roundtrip has %d visibility tuples, want its original %d plus reservation and restoration", target.kind, len(after), len(before))
			}
			if !reflect.DeepEqual(after[:len(before)], before) {
				t.Fatal("the fixture changed the original visibility history")
			}
			for index, visibility := range []string{graphstore.VisibilityAuthor, graphstore.VisibilityProject} {
				tuple := after[len(before)+index]
				if tuple.ToID != visibility || tuple.SourceEvent != graphstore.NoEvent {
					t.Errorf("%s fixture transition %d: value %q, cause %d; want %q with no event", target.kind, index, tuple.ToID, tuple.SourceEvent, visibility)
				}
			}
		})
	}
}
