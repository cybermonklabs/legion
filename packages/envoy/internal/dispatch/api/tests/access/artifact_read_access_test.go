//go:build testhooks

package access_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	firstProject, secondProject, thirdProject = "FIRST", "SECOND", "THIRD"
	accessRead                                = access.Marker + "VisibleProjectsSQL"
)

type artifactAccess struct {
	t              *testing.T
	reader, writer http.Handler
	commits        *storetest.CommitBetweenReads
	makePrivate    func(key string)
	seed           func(what, statement string, args ...any)
}

func newArtifactAccess(t *testing.T, after ...string) *artifactAccess {
	t.Helper()
	database, stored := storetest.Open(t), filestest.NewMemory()
	commits := storetest.NewCommitBetweenReads(after...)
	reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits), Files: stored})
	writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, Files: stored})
	for _, key := range []string{firstProject, secondProject, thirdProject} {
		apitest.CreateTestProject(t, writer, key)
	}
	return &artifactAccess{t: t, reader: reader, writer: writer, commits: commits, makePrivate: func(key string) {
		by := model.Actor{Kind: "user", ID: "alice"}
		apitest.AccessWrite(t, database, "make "+key+" private", func(tx pgx.Tx) error {
			if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, key, by.ID, by); err != nil {
				return err
			}
			_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, key, model.ProjectPrivate, by)
			return err
		})
	}, seed: func(what, statement string, args ...any) { apitest.SeedExec(t, database, what, statement, args...) }}
}

func atPresentCut(query string) string {
	if strings.HasSuffix(query, "as_of=") {
		query += url.QueryEscape(time.Now().UTC().Format(time.RFC3339Nano))
	}
	return query
}

func (c *artifactAccess) during(target, login string, commit func()) *httptest.ResponseRecorder {
	c.t.Helper()
	c.commits.Arm(commit)
	answer := apitest.DispatchRequest(c.t, c.reader, http.MethodGet, target, nil, login)
	if !c.commits.Fired() {
		c.t.Fatalf("GET %s ran none of the statements that the change waits for", target)
	}
	return answer
}

func (c *artifactAccess) missing(asked string) *httptest.ResponseRecorder {
	c.t.Helper()
	answer := apitest.DispatchRequest(c.t, c.reader, http.MethodGet, "/api/v2/artifacts/00000000-0000-4000-8000-000000000000"+asked, nil, "bob")
	apitest.RequireRefused(c.t, answer, http.StatusNotFound, "ARTIFACT_NOT_FOUND")
	return answer
}

func (c *artifactAccess) requireSame(asked string, answer, missing *httptest.ResponseRecorder) {
	c.t.Helper()
	if answer.Code != missing.Code || answer.Body.String() != missing.Body.String() {
		c.t.Errorf("GET %s: %d %s, want the answer for a document that is not there: %d %s", asked, answer.Code, answer.Body, missing.Code, missing.Body)
	}
	if !maps.EqualFunc(answer.Header(), missing.Header(), slices.Equal) {
		c.t.Errorf("GET %s answers the headers %v, want those for a document that is not there: %v", asked, answer.Header(), missing.Header())
	}
}

func TestAnArtifactReadByWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	for name, query := range map[string]string{
		"the list":                 "/versions",
		"the list at a past time":  "/versions?as_of=",
		"one version":              "?version=2",
		"its text and blocks":      "?version=2&include=text,blocks",
		"its blocks with tasks":    "?version=2&include=blocks,task_identities",
		"a version at a past time": "?version=1&as_of=",
		"the row":                  "",
		"its live text":            "?include=text",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newArtifactAccess(t, accessRead)
			owner := "/api/v1/projects/" + firstProject
			document := "/api/v2/artifacts/" + apitest.UploadDocument(t, c.writer, owner, "notes.md", "# Notes\n\nThe first text.\n").Artifact.ID
			asked := atPresentCut(query)
			target, missing := document+asked, c.missing(asked)
			answer := c.during(target, "bob", func() {
				apitest.UploadDocument(t, c.writer, owner, "notes.md", "# Notes\n\nThe private text.\n")
				c.makePrivate(firstProject)
			})
			c.requireSame(asked, answer, missing)
			apitest.RequireTaken(t, "the owner reads "+target, apitest.DispatchRequest(t, c.reader, http.MethodGet, target, nil, "alice"), http.StatusOK)
		})
	}
}

func TestAnArtifactAndItsVersionsAgree(t *testing.T) {
	t.Parallel()
	for query, check := range map[string]func(*testing.T, *httptest.ResponseRecorder){
		"/versions": func(t *testing.T, answer *httptest.ResponseRecorder) {
			apitest.RequireTaken(t, "the list", answer, http.StatusOK)
			page := apitest.DecodeBody[struct {
				Items []model.Version `json:"items"`
				Total int             `json:"total"`
			}](t, answer)
			if page.Total != 1 || len(page.Items) != 1 {
				t.Errorf("the list holds %d versions and a total of %d, want one: %s", len(page.Items), page.Total, answer.Body)
			}
		},
		"?version=2": func(t *testing.T, answer *httptest.ResponseRecorder) {
			apitest.RequireRefused(t, answer, http.StatusNotFound, "VERSION_NOT_FOUND")
		},
	} {
		t.Run(query, func(t *testing.T) {
			t.Parallel()
			c := newArtifactAccess(t, docs.ArtifactColumns)
			owner := "/api/v1/projects/" + firstProject
			document := "/api/v2/artifacts/" + apitest.UploadDocument(t, c.writer, owner, "notes.md", "# Notes\n\nThe first text.\n").Artifact.ID
			check(t, c.during(document+query, "bob", func() {
				apitest.UploadDocument(t, c.writer, owner, "notes.md", "# Notes\n\nThe private text.\n")
				c.makePrivate(firstProject)
			}))
		})
	}
}

func TestAnArtifactsContentsByWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	for _, query := range []string{
		"?include=text", "?include=blocks", "?include=text,blocks", "?include=text,blocks&as_of=",
	} {
		for _, state := range []string{"no project is private", "another project is private"} {
			t.Run(query+"/"+state, func(t *testing.T) {
				t.Parallel()
				c := newArtifactAccess(t, docs.ArtifactColumns)
				owner := "/api/v1/projects/" + firstProject
				document := "/api/v2/artifacts/" + apitest.UploadDocument(t, c.writer, owner, "notes.md", "# Notes\n\nThe first text.\n").Artifact.ID
				if state == "another project is private" {
					c.makePrivate(thirdProject)
				}
				asked := atPresentCut(query)
				missing := c.missing(asked)
				answer := c.during(document+asked, "bob", func() {
					apitest.UploadDocument(t, c.writer, owner, "notes.md", "# Notes\n\nThe private text.\n")
					c.makePrivate(firstProject)
				})
				c.requireSame(asked, answer, missing)
				apitest.RequireTaken(t, "the owner reads "+asked, apitest.DispatchRequest(t, c.reader, http.MethodGet, document+asked, nil, "alice"), http.StatusOK)
			})
		}
	}
}

func TestAnArtifactReadNamesTheAuthorsThatItsReaderMaySee(t *testing.T) {
	t.Parallel()
	for name, query := range map[string]string{
		"the list":                 "/versions",
		"the list at a past time":  "/versions?as_of=",
		"one version":              "?version=1",
		"its text and blocks":      "?version=1&include=text,blocks",
		"a version at a past time": "?version=1&as_of=",
		"the row":                  "",
	} {
		for _, kind := range []string{"document", "picture"} {
			t.Run(kind+"/"+name, func(t *testing.T) {
				t.Parallel()
				c := newArtifactAccess(t, accessRead)
				var id string
				if kind == "document" {
					id = apitest.UploadDocument(t, c.writer, "/api/v1/projects/"+secondProject, "notes.md", "# Notes\n").Artifact.ID
				} else {
					issue := apitest.CreatedIssue(t, "file an issue", apitest.DispatchRequest(t, c.writer, http.MethodPost, "/api/v1/issues",
						map[string]any{"project": secondProject, "title": "Draw the map"}, "alice")).Key
					id = apitest.UploadImage(t, c.writer, issue, "map.png", "pixels").Artifact.ID
				}
				const author = "session-of-the-first-project"
				c.seed("the agent that wrote it", `
					with version as (update artifact_versions set authors = jsonb_build_array($2::jsonb) where artifact_id = $1::uuid)
					update artifacts set created_by = $2::jsonb where id = $1::uuid`, id,
					fmt.Sprintf(`{"kind":"session","id":%q,"project":%q}`, author, firstProject))
				target := "/api/v2/artifacts/" + id + atPresentCut(query)
				if open := apitest.DispatchRequest(t, c.reader, http.MethodGet, target, nil, "bob"); !strings.Contains(open.Body.String(), author) {
					t.Fatalf("GET %s names no %s: %d %s", target, author, open.Code, open.Body)
				}
				answer := c.during(target, "bob", func() { c.makePrivate(firstProject) })
				apitest.RequireTaken(t, "GET "+target, answer, http.StatusOK)
				if strings.Contains(answer.Body.String(), author) {
					t.Errorf("GET %s names %s, whose project is private: %s", target, author, answer.Body)
				}
			})
		}
	}
}
