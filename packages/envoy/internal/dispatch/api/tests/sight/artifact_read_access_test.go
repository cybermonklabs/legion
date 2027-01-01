//go:build testhooks

package sight_test

import (
	"bytes"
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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	firstProject, secondProject, thirdProject = "FIRST", "SECOND", "THIRD"
	accessRead                                = access.Marker + "VisibleProjectsSQL"
	sightNow                                  = "with sight_visibility as"
	documentLookUp                            = "where a.id >= "
	noDocument                                = "00000000-0000-4000-8000-000000000000"
)

type artifactAccess struct {
	t              *testing.T
	reader, writer http.Handler
	commits        *storetest.CommitBetweenReads
	database       *store.Store
	show           func(key, visibility string)
	seed           func(what, statement string, args ...any)
}

func (c *artifactAccess) makePrivate(key string) {
	c.t.Helper()
	c.show(key, model.ProjectPrivate)
}

func newArtifactAccess(t *testing.T, after ...string) *artifactAccess {
	t.Helper()
	database, stored := storetest.Open(t), filestest.NewMemory()
	commits := storetest.NewCommitBetweenReads(after...)
	reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits), Files: stored})
	writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database, Files: stored, TestHooks: true})
	for _, key := range []string{firstProject, secondProject, thirdProject} {
		apitest.CreateTestProject(t, writer, key)
	}
	return &artifactAccess{t: t, reader: reader, writer: writer, commits: commits, database: database, show: func(key, visibility string) {
		by := model.Actor{Kind: "user", ID: "alice"}
		apitest.AccessWrite(t, database, "make "+key+" "+visibility, func(tx pgx.Tx) error {
			if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, key, by.ID, by); err != nil {
				return err
			}
			_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, key, visibility, by)
			return err
		})
	}, seed: func(what, statement string, args ...any) { apitest.SeedExec(t, database, what, statement, args...) }}
}

func atPresentCut(query string) string {
	if atPastTime(query) {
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
	return c.missingAs(noDocument, asked)
}

func (c *artifactAccess) missingAs(id, asked string) *httptest.ResponseRecorder {
	c.t.Helper()
	answer := apitest.DispatchRequest(c.t, c.reader, http.MethodGet, "/api/v2/artifacts/"+id+asked, nil, "bob")
	apitest.RequireRefused(c.t, answer, http.StatusNotFound, "ARTIFACT_NOT_FOUND")
	return answer
}

func atPastTime(query string) bool { return strings.HasSuffix(query, "as_of=") }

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
			after, sent := documentLookUp, func(id string) string { return id[:8] }
			if atPastTime(query) {
				after, sent = accessRead, func(id string) string { return id }
			}
			c := newArtifactAccess(t, after)
			owner := "/api/v1/projects/" + firstProject
			id := sent(apitest.UploadDocument(t, c.writer, owner, "notes.md", "# Notes\n\nThe first text.\n").Artifact.ID)
			asked := atPresentCut(query)
			target, missing := "/api/v2/artifacts/"+id+asked, c.missingAs(sent(noDocument), asked)
			missing.Body = bytes.NewBufferString(strings.ReplaceAll(missing.Body.String(), sent(noDocument), id))
			answer := c.during(target, "bob", func() {
				apitest.UploadDocument(t, c.writer, owner, "notes.md", "# Notes\n\nThe private text.\n")
				c.makePrivate(firstProject)
			})
			c.requireSame(asked, answer, missing)
			apitest.RequireTaken(t, "the owner reads "+target, apitest.DispatchRequest(t, c.reader, http.MethodGet, target, nil, "alice"), http.StatusOK)
		})
	}
}

func requireNoSuchVersion(t *testing.T, answer *httptest.ResponseRecorder) {
	t.Helper()
	apitest.RequireRefused(t, answer, http.StatusNotFound, "VERSION_NOT_FOUND")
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
		"?version=2":                           requireNoSuchVersion,
		"/versions/2":                          requireNoSuchVersion,
		"/versions/2?download=true":            requireNoSuchVersion,
		"/changes?version_from=1&version_to=2": requireNoSuchVersion,
		"/spec-form?version=2":                 requireNoSuchVersion,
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
				if !atPastTime(query) {
					missing = c.missing(asked)
				}
				c.requireSame(asked, answer, missing)
				apitest.RequireTaken(t, "the owner reads "+asked, apitest.DispatchRequest(t, c.reader, http.MethodGet, document+asked, nil, "alice"), http.StatusOK)
			})
		}
	}
	for _, read := range []struct{ kind, query, change string }{
		{"document", "", "a version"},
		{"document", "", "an approval"},
		{"document", "?as_of=", "a version"},
		{"document", "?as_of=", "an approval"},
		{"picture", "", "a version"},
		{"picture", "?include=text,blocks", "a version"},
	} {
		t.Run(read.kind+read.query+"/"+read.change, func(t *testing.T) {
			t.Parallel()
			c := newArtifactAccess(t, docs.ArtifactColumns)
			upload := func(text string) string {
				return apitest.UploadDocument(t, c.writer, "/api/v1/projects/"+firstProject, "notes.md", "# Notes\n\n"+text+"\n").Artifact.ID
			}
			if read.kind == "picture" {
				issue := apitest.CreatedIssue(t, "file an issue", apitest.DispatchRequest(t, c.writer, http.MethodPost, "/api/v1/issues",
					map[string]any{"project": firstProject, "title": "Draw the map"}, "alice")).Key
				upload = func(text string) string { return apitest.UploadImage(t, c.writer, issue, "map.png", text).Artifact.ID }
			}
			document := "/api/v2/artifacts/" + upload("The first text.")
			asked := atPresentCut(read.query)
			before := apitest.DispatchRequest(t, c.reader, http.MethodGet, document+asked, nil, "bob")
			apitest.RequireTaken(t, "GET "+asked, before, http.StatusOK)
			shown, change := `"latest_version":2,`, func() { upload("The second text.") }
			if read.change == "an approval" {
				shown, change = "It names every harbour.", func() {
					apitest.RequireTaken(t, "approve the notes", apitest.DispatchRequest(t, c.writer, http.MethodPost, strings.Replace(document, "v2", "v1", 1)+"/reviews",
						map[string]any{"state": "approved", "reason": "It names every harbour."}, "alice"), http.StatusCreated)
				}
			}
			answer := c.during(document+asked, "bob", func() {
				change()
				c.makePrivate(firstProject)
			})
			if answer.Code != before.Code || answer.Body.String() != before.Body.String() {
				t.Errorf("GET %s: %d %s, want the answer of the moment at which its row was read: %d %s", asked, answer.Code, answer.Body, before.Code, before.Body)
			}
			c.requireSame(asked, apitest.DispatchRequest(t, c.reader, http.MethodGet, document+asked, nil, "bob"), c.missing(asked))
			latest := apitest.DispatchRequest(t, c.reader, http.MethodGet, document, nil, "alice")
			apitest.RequireTaken(t, "the owner reads the row", latest, http.StatusOK)
			if !strings.Contains(latest.Body.String(), shown) {
				t.Errorf("the owner's row does not hold %s: %s", shown, latest.Body)
			}
		})
	}
}

func TestAnArtifactAtAPastTimeIsReadByWhoMaySeeItNow(t *testing.T) {
	t.Parallel()
	for _, query := range []string{"?as_of=", "?version=1&as_of=", "?include=text,blocks&as_of=", "/versions?as_of="} {
		t.Run(query, func(t *testing.T) {
			t.Parallel()
			c := newArtifactAccess(t, sightNow)
			owner := "/api/v1/projects/" + firstProject
			document := "/api/v2/artifacts/" + apitest.UploadDocument(t, c.writer, owner, "notes.md", "# Notes\n\nThe first text.\n").Artifact.ID
			c.makePrivate(firstProject)
			asked := atPresentCut(query)
			c.requireSame(asked, apitest.DispatchRequest(t, c.reader, http.MethodGet, document+asked, nil, "bob"), c.missing(asked))
			c.show(firstProject, model.ProjectPublic)
			apitest.UploadDocument(t, c.writer, owner, "notes.md", "# Notes\n\nThe second text.\n")
			then := c.during(document+asked, "bob", func() {})
			apitest.RequireTaken(t, "GET "+asked, then, http.StatusOK)
			if count := `"latest_version":1,`; !strings.HasPrefix(query, "/versions") && !strings.Contains(then.Body.String(), count) {
				t.Errorf("GET %s does not hold %s: %s", asked, count, then.Body)
			}
			if total := `"total":1`; strings.HasPrefix(query, "/versions") && !strings.Contains(then.Body.String(), total) {
				t.Errorf("GET %s does not hold %s: %s", asked, total, then.Body)
			}
		})
	}
}

func TestAnArtifactMadeAfterAPastTimeAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	c := newArtifactAccess(t)
	c.makePrivate(thirdProject)
	for _, query := range []string{"?as_of=", "?version=1&as_of=", "/versions?as_of="} {
		asked := atPresentCut(query)
		document := "/api/v2/artifacts/" + apitest.UploadDocument(t, c.writer, "/api/v1/projects/"+firstProject, fmt.Sprintf("notes-%d.md", len(query)), "# Notes\n").Artifact.ID
		c.requireSame(asked, apitest.DispatchRequest(t, c.reader, http.MethodGet, document+asked, nil, "bob"), c.missing(asked))
		apitest.RequireTaken(t, "GET the document now", apitest.DispatchRequest(t, c.reader, http.MethodGet, document, nil, "bob"), http.StatusOK)
	}
}

func TestADocumentOutsideTheSchemaNamesTheDeletesOfItsRow(t *testing.T) {
	t.Parallel()
	for _, asked := range []string{"?include=text", "?include=blocks"} {
		t.Run(asked, func(t *testing.T) {
			t.Parallel()
			c := newArtifactAccess(t, docs.ArtifactColumns)
			id := apitest.UploadDocument(t, c.writer, "/api/v1/projects/"+firstProject, "notes.md", "# Notes\n").Artifact.ID
			seeded := apitest.ReadPageWriteState(t, c.database, id)
			apitest.RequireTaken(t, "put the document outside the schema",
				apitest.DispatchRequest(t, c.writer, http.MethodPost, "/api/v1/artifacts/"+id+"/_test/outside-schema", nil, "alice"), http.StatusNoContent)
			apitest.WaitUntil(t, "the write that put the document outside the schema stored", func() bool {
				return apitest.ReadPageWriteState(t, c.database, id).Updates > seeded.Updates
			})
			target := "/api/v2/artifacts/" + id + asked
			before := apitest.DispatchRequest(t, c.reader, http.MethodGet, target, nil, "bob")
			apitest.RequireRefused(t, before, http.StatusConflict, "DOC_SCHEMA")
			answer := c.during(target, "bob", func() {
				apitest.MarkDeleted(t, c.database, id, 1)
				apitest.UnmarkDeleted(t, c.database, id)
			})
			if answer.Code != before.Code || answer.Body.String() != before.Body.String() {
				t.Errorf("GET %s: %d %s, want the count of the moment at which its row was read: %d %s", asked, answer.Code, answer.Body, before.Code, before.Body)
			}
			if latest := apitest.DispatchRequest(t, c.reader, http.MethodGet, target, nil, "bob"); !strings.Contains(latest.Body.String(), `"delete_count":1`) {
				t.Errorf("GET %s does not hold the count after the delete: %d %s", asked, latest.Code, latest.Body)
			}
			hidden := c.during(target, "bob", func() { c.makePrivate(firstProject) })
			c.requireSame(asked, hidden, c.missing(asked))
		})
	}
}

func TestAnArtifactReadNamesTheAuthorsThatItsReaderMaySee(t *testing.T) {
	t.Parallel()
	const author, title = "session-of-the-first-project", "Draws the harbour"
	kinds, agents := []string{"document", "picture"}, map[string]struct{ actor, told string }{
		"of the first project": {fmt.Sprintf(`{"kind":"session","id":%q,"project":%q}`, author, firstProject), author},
		"of both projects":     {fmt.Sprintf(`{"kind":"session","id":%q,"project":%q,"origin":{"session_title":%q}}`, author, secondProject, title), title},
	}
	for _, read := range []struct {
		name, query, after string
		kinds, agents      []string
	}{
		{"the list", "/versions", accessRead, kinds, slices.Collect(maps.Keys(agents))},
		{"the list at a past time", "/versions?as_of=", accessRead, kinds, slices.Collect(maps.Keys(agents))},
		{"one version", "?version=1", accessRead, kinds, slices.Collect(maps.Keys(agents))},
		{"its text and blocks", "?version=1&include=text,blocks", accessRead, kinds, slices.Collect(maps.Keys(agents))},
		{"a version at a past time", "?version=1&as_of=", accessRead, kinds, slices.Collect(maps.Keys(agents))},
		{"the row", "", accessRead, kinds, slices.Collect(maps.Keys(agents))},
		{"the live text after the row", "?include=text", docs.ArtifactColumns, kinds[:1], []string{"of both projects"}},
		{"the live blocks after the row", "?include=blocks", docs.ArtifactColumns, kinds[:1], []string{"of both projects"}},
	} {
		for _, kind := range read.kinds {
			for _, agent := range read.agents {
				t.Run(kind+"/"+read.name+"/"+agent, func(t *testing.T) {
					t.Parallel()
					c := newArtifactAccess(t, read.after)
					var id string
					if kind == "document" {
						id = apitest.UploadDocument(t, c.writer, "/api/v1/projects/"+secondProject, "notes.md", "# Notes\n").Artifact.ID
					} else {
						issue := apitest.CreatedIssue(t, "file an issue", apitest.DispatchRequest(t, c.writer, http.MethodPost, "/api/v1/issues",
							map[string]any{"project": secondProject, "title": "Draw the map"}, "alice")).Key
						id = apitest.UploadImage(t, c.writer, issue, "map.png", "pixels").Artifact.ID
					}
					actor, told := agents[agent].actor, agents[agent].told
					c.seed("the agent that wrote it", `
					with version as (update artifact_versions set authors = jsonb_build_array($2::jsonb) where artifact_id = $1::uuid)
					update artifacts set created_by = $2::jsonb where id = $1::uuid`, id, actor)
					if agent == "of both projects" {
						c.seed("the agents' projects marked filled", `insert into session_projects_filled default values on conflict do nothing`)
						c.seed("the projects that it worked in", `insert into session_projects (session_id, project_key) select $1, unnest($2::text[]) on conflict do nothing`,
							author, []string{firstProject, secondProject})
					}
					if read.after == accessRead && !atPastTime(read.query) {
						id = id[:8]
					}
					target := "/api/v2/artifacts/" + id + atPresentCut(read.query)
					if open := apitest.DispatchRequest(t, c.reader, http.MethodGet, target, nil, "bob"); !strings.Contains(open.Body.String(), told) {
						t.Fatalf("GET %s does not hold %s: %d %s", target, told, open.Code, open.Body)
					}
					answer := c.during(target, "bob", func() { c.makePrivate(firstProject) })
					apitest.RequireTaken(t, "GET "+target, answer, http.StatusOK)
					if strings.Contains(answer.Body.String(), told) {
						t.Errorf("GET %s holds %s, of an agent of a project that is private: %s", target, told, answer.Body)
					}
				})
			}
		}
	}
}
