//go:build testhooks

package sight_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	eventRowsRead      = "select e.id, e.issue_key, e.artifact_id::text"
	wordsAtThePastTime = "The words of that time."
)

func pastEventRead(t *testing.T, c *artifactAccess, of string) (target, comment string) {
	t.Helper()
	owner := "/issues/"
	if of == "a document" {
		owner = "/artifacts/" + apitest.UploadDocument(t, c.writer, "/api/v1/projects/"+firstProject, "notes.md", "# Notes\n\nThe first text.\n").Artifact.ID
	} else {
		owner += apitest.AsOfIssue(t, c.writer, map[string]any{"project": firstProject, "title": "An issue read at a past time"}).Key
	}
	target = "/api/v2" + owner + "/events"
	if of == "every owner" {
		target = fmt.Sprintf("/api/v2/events?after=%d", apitest.EventHead(t, c.database))
	}
	comment = apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, c.writer, http.MethodPost, "/api/v1"+owner+"/comments",
		map[string]any{"body": wordsAtThePastTime}, "alice")).ID
	cut := apitest.DatabaseCut(t, c.database)
	apitest.AwaitDatabasePast(t, c.database, cut.Time())
	return testserver.WithAsOf(t, target, cut), comment
}

func TestAnEventReadAtAPastTimeIsOneAnswer(t *testing.T) {
	t.Parallel()
	for _, of := range []string{"an issue", "a document", "every owner"} {
		for name, row := range map[string]struct {
			while string
			later bool
		}{
			"a change beside the events":           {while: eventRowsRead},
			"a change beside the read's own start": {while: accessRead, later: true},
		} {
			t.Run(of+"/"+name, func(t *testing.T) {
				t.Parallel()
				c := newArtifactAccess(t, row.while)
				target, comment := pastEventRead(t, c, of)
				read := func(login string) *httptest.ResponseRecorder {
					return apitest.DispatchRequest(t, c.reader, http.MethodGet, target, nil, login)
				}
				before := read("bob")
				apitest.RequireTaken(t, "GET "+target+" before the change", before, http.StatusOK)
				if !strings.Contains(before.Body.String(), wordsAtThePastTime) {
					t.Fatalf("GET %s before the change lacks the comment: %s", target, before.Body)
				}
				answer := c.during(target, "bob", func() {
					apitest.AsOfWrite(t, c.writer, http.MethodDelete, "/api/v1/comments/"+comment, nil, "alice")
					c.makePrivate(firstProject)
				})
				after := read("bob")
				if strings.Contains(after.Body.String(), comment) {
					t.Errorf("GET %s after the change still names the comment: %d %s", target, after.Code, after.Body)
				}
				want := before
				if row.later {
					want = after
				}
				if answer.Code != want.Code || answer.Body.String() != want.Body.String() {
					t.Errorf("GET %s during the change: %d %s, want %d %s", target, answer.Code, answer.Body, want.Code, want.Body)
				}
				apitest.RequireTaken(t, "the owner reads "+target, read("alice"), http.StatusOK)
			})
		}
	}
}
