package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The storage guard's line is written by the store, for every statement it refuses whichever
// writer sent it, a batch included: through a server whose store is opened at the release before
// this one's schema version, alice's accept of a suggestion on a document whose read floor is this
// release's (comment_actions.go, whose writes go to the database as one batch when the route
// commits) is refused once, and the store writes one line naming the guarded table. The suggestion
// stays open and the document's latest version where it was. Package docs samples its passes in
// its row of this name.
//
// Negative control: a line written by the document service's passes alone, and not by the store,
// misses the comment's accept.
func TestEveryGuardRefusalWritesOneLineWhateverItsWriter(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "GUARD", "Guarded", "Introductory prose.\n")
	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": "Introductory prose."},
		"suggestion": map[string]string{"replace_with": "Revised prose."}, "actor": sessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("suggest a revision: %d %s", created.Code, created.Body.String())
	}
	comment := decodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
	if _, err := database.Pool.Exec(context.Background(), `insert into document_read_floors (artifact_id, read_version) values ($1, $2)`,
		issue.PrimaryArtifactID, pmdoc.SchemaVersion()); err != nil {
		t.Fatalf("give the document its read floor: %v", err)
	}
	before := latestVersion(t, database, issue.PrimaryArtifactID).Number
	guarded, lines := docstest.GuardedStore(t, database, pmdoc.SchemaVersion()-1)
	guardedHandler, _, _ := newTestServer(t, testServerOptions{store: guarded, settle: time.Hour})

	var accepted *httptest.ResponseRecorder
	tables, _ := lines.During(func() error {
		accepted = dispatchRequest(t, guardedHandler, http.MethodPost, "/api/v1/comments/"+comment+"/accept", map[string]any{}, "alice")
		return nil
	})
	if accepted.Code < http.StatusInternalServerError {
		t.Errorf("the accept answered %d %s, want the server's failure", accepted.Code, accepted.Body.String())
	}
	if !slices.Equal(tables, []string{"doc_updates"}) {
		t.Errorf("the accept wrote storage guard lines naming %v, want one naming doc_updates", tables)
	}
	if after := latestVersion(t, database, issue.PrimaryArtifactID).Number; after != before {
		t.Errorf("the refused accept moved the document's latest version from %d to %d", before, after)
	}
	var resolved bool
	if err := database.Pool.QueryRow(context.Background(), `select resolved from comments where id = $1`, comment).Scan(&resolved); err != nil || resolved {
		t.Errorf("the suggestion reads resolved %t (%v) after the refused accept, want open", resolved, err)
	}
}
