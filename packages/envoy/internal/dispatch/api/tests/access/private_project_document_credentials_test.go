//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type countedRequestKey struct{}

type projectReads struct {
	count atomic.Int64
}

func (reads *projectReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(countedRequestKey{}) != nil && strings.Contains(data.SQL, access.Marker+"VisibleProjectsSQL") {
		reads.count.Add(1)
	}
	return ctx
}

func (*projectReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*projectReads) counted(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), countedRequestKey{}, true)))
	})
}

func (reads *projectReads) Take() int64 {
	return reads.count.Swap(0)
}

// (withinProjectScope), 403 PROJECT_SCOPE, byte for byte as the same write to a document that does
func TestATokenNamingAPrivateProjectWritesOnlyWhatItsPersonReads(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	holding := func(name, token string) apitest.DocumentCaller {
		return apitest.DocumentCaller{Name: name, Present: rig.Presenting(t, token)}
	}
	unlisted := holding("the unlisted person's token naming the private project", rig.NamingTokenOf(apitest.UnlistedPerson))
	listed := holding("the listed person's token naming the private project", rig.NamingTokenOf(apitest.ListedPerson))
	owner := holding("the owner's token naming the private project", apitest.NamingToken)
	const note = `{"body":"A note on the handbook."}`
	comments := func(document string) string { return "/api/v1/artifacts/" + document + "/comments" }
	read := func(document string) string { return "/api/v1/artifacts/" + document }
	for _, row := range []struct {
		name                 string
		caller               apitest.DocumentCaller
		method, target, body string
		status               int
		missing              string
	}{
		{"writes the private project's document as a missing one", unlisted, http.MethodPost, comments(rig.Private.Document), note,
			http.StatusForbidden, comments(apitest.MissingDocument)},
		{"writes the public project's document", unlisted, http.MethodPost, comments(rig.Public.Document), note, http.StatusCreated, ""},
		{"reads the public project's document", unlisted, http.MethodGet, read(rig.Public.Document), "", http.StatusOK, ""},
		{"reads the private project's document as a missing one", unlisted, http.MethodGet, read(rig.Private.Document), "",
			http.StatusNotFound, read(apitest.MissingDocument)},
		{"writes the private project's document", listed, http.MethodPost, comments(rig.Private.Document), note, http.StatusCreated, ""},
		{"writes the private project's document", owner, http.MethodPost, comments(rig.Private.Document), note, http.StatusCreated, ""},
	} {
		name := row.method + " " + row.target + ", " + row.caller.Name + " " + row.name
		answer := rig.Answer(row.caller, row.method, row.target, row.body, "")
		if answer.Code != row.status {
			t.Errorf("%s: answered %d %s, want %d", name, answer.Code, strings.TrimSpace(answer.Body.String()), row.status)
		}
		if row.missing == "" {
			continue
		}
		missing := rig.Answer(row.caller, row.method, row.missing, row.body, "")
		if differences := apitest.AnswerDifferences(answer, missing, strings.NewReplacer(apitest.MissingDocument, rig.Private.Document)); len(differences) > 0 {
			t.Errorf("%s: %s", name, strings.Join(differences, "; "))
		}
	}
}

func TestARequestByAShortDocumentIDReadsItsCallersProjectsOnce(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	for _, c := range []struct {
		who, login string
		place      testserver.DocumentPlace
		status     int
	}{
		{"the owner, of the private project's document", apitest.BrokerTestPerson, rig.Private, http.StatusOK},
		{"the unlisted person, of the public project's document", apitest.UnlistedPerson, rig.Public, http.StatusOK},
		{"the unlisted person, of the private project's document", apitest.UnlistedPerson, rig.Private, http.StatusNotFound},
	} {
		for _, id := range []string{c.place.Document, shortDocumentID(c.place.Document)} {
			answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/artifacts/"+id, nil, c.login)
			if answer.Code != c.status {
				t.Errorf("GET /api/v1/artifacts/%s by %s: answered %d %s, want %d",
					id, c.who, answer.Code, strings.TrimSpace(answer.Body.String()), c.status)
			}
		}
	}
}

func TestAnAgentCredentialReadsAPrivateProjectsDocumentWhereItsListCoversIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	ownerToken := apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, "owner", nil).Token
	listedToken := apitest.MintPersonalToken(t, rig.Handler, apitest.ListedPerson, "listed", nil).Token
	type credential struct {
		name         string
		send         func(path string) *httptest.ResponseRecorder
		readsPrivate bool
	}
	credentials := []credential{
		{"a broker token listing the private project", func(path string) *httptest.ResponseRecorder {
			return rig.Send(t, apitest.NamingToken, http.MethodGet, path, nil)
		}, true},
		{"a broker token listing another project", func(path string) *httptest.ResponseRecorder {
			return rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
		}, false},
		{"the owner's personal token", func(path string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, ownerToken)
		}, false},
		{"the listed person's personal token", func(path string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, listedToken)
		}, false},
	}
	for _, pattern := range []string{"/api/v1/artifacts/{id}", "/api/v1/artifacts/{id}/text", "/api/v2/artifacts/{id}?include=text",
		"/api/v1/projects/{key}/artifacts/{slug}/text", "/api/v2/projects/{key}/artifacts"} {
		for _, credential := range credentials {
			if public := credential.send(rig.Public.Path(pattern)); public.Code != http.StatusOK {
				t.Errorf("%s: %s reads the public project's document %d %s, want 200", pattern, credential.name, public.Code, public.Body.String())
			}
			private := credential.send(rig.Private.Path(pattern))
			switch {
			case credential.readsPrivate && private.Code != http.StatusOK:
				t.Errorf("%s: %s reads the private project's document %d %s, want 200", pattern, credential.name, private.Code, private.Body.String())
			case !credential.readsPrivate:
				missing := credential.send(testserver.MissingPlace.Path(pattern))
				want := strings.NewReplacer(apitest.MissingDocument, rig.Private.Document, apitest.MissingProject, rig.Private.Project).Replace(missing.Body.String())
				if private.Code != http.StatusNotFound || private.Code != missing.Code || private.Body.String() != want {
					t.Errorf("%s: %s reads the private project's document %d %s, and a missing one %d %s, want one 404",
						pattern, credential.name, private.Code, private.Body.String(), missing.Code, missing.Body.String())
				}
			}
		}
	}
}

func throughChain(t *testing.T, served *api.ServerForTest, reads *projectReads, name string, request *http.Request) (answer *httptest.ResponseRecorder, ran int, read int64) {
	t.Helper()
	route := testserver.TableRoute(t, name)
	route.Handler = func(w http.ResponseWriter, _ *http.Request) {
		ran++
		w.WriteHeader(http.StatusNoContent)
	}
	mux := http.NewServeMux()
	mux.Handle(name, api.ServerRouteHandlerForTest(served, route))
	reads.Take()
	answer = httptest.NewRecorder()
	reads.counted(mux).ServeHTTP(answer, request)
	return answer, ran, reads.Take()
}

func TestATokenNamingAPrivateProjectWritesByItsListWhereNoDocumentIDIsNamed(t *testing.T) {
	t.Parallel()
	reads := &projectReads{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: reads})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	hidden := apitest.ProjectFixture{Key: apitest.PrivateTestProject, Issue: rig.Issue(t, apitest.PrivateTestProject, "Written by no token of the unlisted person",
		map[string]any{"spec": "# Spec\n\nA passage."})}
	hidden.Ask = testserver.SeededID(t, rig.BrokerTokenRig, "ask", "/api/v1/issues/"+hidden.Issue+"/asks", map[string]any{"question": "Which way?"})
	hidden.Comment = testserver.SeededID(t, rig.BrokerTokenRig, "comment", "/api/v1/issues/"+hidden.Issue+"/comments", map[string]any{"body": "A remark."})
	hidden = testserver.SeedCheckResult(t, rig.BrokerTokenRig, hidden)
	unlisted := rig.NamingTokenOf(apitest.UnlistedPerson)
	posted := rig.Send(t, unlisted, http.MethodPost, "/api/v1/issues/"+hidden.Issue+"/messages", map[string]any{"body": "Posted while the project is public."})
	apitest.RequireTaken(t, "the token's message on the issue while its project is public", posted, http.StatusCreated)
	hidden.Message = apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, posted).ID
	rig.MakePrivate(t)
	project := "/projects/" + apitest.PrivateTestProject
	for _, write := range []struct {
		route, path string
		body        any
		status      int
		held        bool
	}{
		{"PATCH /api/v1/issues/{key}", "/api/v1/issues/" + hidden.Issue, map[string]any{"title": "Retitled by a token whose person does not read it"}, http.StatusOK, false},
		{"POST /api/v1/issues/{key}/messages", "/api/v1/issues/" + hidden.Issue + "/messages", map[string]any{"body": "Posted by a token whose person does not read it."},
			http.StatusCreated, false},
		{"PATCH /api/v1/messages/{id}", "/api/v1/messages/" + hidden.Message, map[string]any{"body": "Edited by a token whose person does not read it."},
			http.StatusForbidden, true},
		{"POST /api/v1/asks/{id}/resolve", "/api/v1/asks/" + hidden.Ask + "/resolve", map[string]any{"kind": "resolved", "reason": "Answered elsewhere."},
			http.StatusForbidden, true},
		{"POST /api/v1/comments/{id}/resolve", "/api/v1/comments/" + hidden.Comment + "/resolve", map[string]any{}, http.StatusForbidden, true},
		{"POST /api/v1/results/{id}/retract", "/api/v1/results/" + hidden.Result + "/retract", map[string]any{"reason": "The run was against the wrong commit."},
			http.StatusForbidden, true},
		{"POST /api/v2/projects/{key}/delivery-rank", "/api/v2" + project + "/delivery-rank", map[string]any{"returned": []string{}, "starting": []string{hidden.Issue}},
			http.StatusOK, false},
		{"POST /api/v2/projects/{key}/related-searches", "/api/v2" + project + "/related-searches", map[string]any{"title": "A passage"},
			http.StatusNotFound, false},
		{"PUT /api/v1/projects/{key}/gated-steps", "/api/v1" + project + "/gated-steps", map[string]any{"steps": []string{"spec"}}, http.StatusOK, false},
	} {
		method, _, _ := strings.Cut(write.route, " ")
		if write.held {
			chained, ran, _ := throughChain(t, rig.Served, reads, write.route, rig.Caller.Presenting(t, method, write.path, unlisted, write.body))
			if code, _ := testserver.RefusalOf(t, chained); chained.Code != http.StatusForbidden || code != apicode.ProjectScope.V1Name() || ran != 0 {
				t.Errorf("%s %s by the unlisted person's token naming the private project: its chain answered %d %s and ran the handler %d times, want 403 %s and no handler",
					method, write.path, chained.Code, strings.TrimSpace(chained.Body.String()), ran, apicode.ProjectScope.V1Name())
			}
		}
		if taken := rig.Send(t, unlisted, method, write.path, write.body); taken.Code != write.status {
			t.Errorf("%s %s by the unlisted person's token naming the private project: %d %s, want %d",
				method, write.path, taken.Code, strings.TrimSpace(taken.Body.String()), write.status)
		}
	}
}

func TestAResultsTokenOfAPrivateProjectWritesItsResultsByItsList(t *testing.T) {
	t.Parallel()
	rig := testserver.NewSpecResultsRigOn(t, testserver.TestServerOptions{})
	if set := rig.AsPerson(t, http.MethodPut, "/api/v1/projects/OTHER/default-repository", map[string]any{"repo": apitest.SpecResultsRepository}); set.Code != http.StatusOK {
		t.Fatalf("set the other project's default repository: %d %s", set.Code, set.Body.String())
	}
	for _, project := range []string{apitest.SpecResultsProject, "OTHER"} {
		apitest.AccessWrite(t, rig.Database, "make "+project+" private", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(context.Background(), tx, rig.Deps.Events, project, model.ProjectPrivate,
				model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
			return err
		})
	}
	token := rig.Token(nil)
	rig.RefusedWith(t, rig.Post(t, "OTHER", token, apitest.PassOf(apitest.ProbeCheck)), http.StatusForbidden, apicode.ProjectScope.Name())
	wrongRepository := rig.Token(func(answer *ciphertoken.Introspection) {
		answer.CI.Repository = "example-org/another-repo"
		answer.CI.WorkflowRef = "example-org/another-repo/.github/workflows/ci-results.yaml@refs/heads/topic"
	})
	rig.RefusedWith(t, rig.Post(t, apitest.SpecResultsProject, wrongRepository, apitest.PassOf(apitest.ProbeCheck)), http.StatusForbidden, apicode.RepositoryNotTheProjects.V1Name())
	apitest.Stored201(t, rig.Post(t, apitest.SpecResultsProject, token, apitest.PassOf(apitest.ProbeCheck)))
}

func TestAJobsTokenNamingAPrivateProjectWritesItsDocumentByIDAndItsIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	const jobToken = "a-job-token-naming-the-private-project"
	answer := apitest.LiveJobNamedToken(rig.Caller.Jkt)
	answer.Projects = []string{apitest.PrivateTestProject}
	rig.Broker.Says(jobToken, answer)
	for _, write := range []struct {
		method, path string
		body         any
		status       int
	}{
		{http.MethodPost, "/api/v1/artifacts/" + rig.Private.Document + "/comments", map[string]any{"body": "A note by a job."}, http.StatusCreated},
		{http.MethodPatch, "/api/v1/issues/" + rig.Private.Issue, map[string]any{"title": "Retitled by a job"}, http.StatusOK},
	} {
		if taken := rig.Send(t, jobToken, write.method, write.path, write.body); taken.Code != write.status {
			t.Errorf("%s %s by a job's token naming the private project: %d %s, want %d",
				write.method, write.path, taken.Code, strings.TrimSpace(taken.Body.String()), write.status)
		}
	}
}

func TestARequestCarriesTheProjectsOfOneCaller(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	alice := model.BrowserActor(apitest.BrokerTestPerson)
	carried := core.WithRequestViewerForTest(context.Background(), alice)
	if viewer, err := api.ServerRequestViewerForTest(served, carried); err != nil || viewer.Person != apitest.BrokerTestPerson {
		t.Fatalf("the projects the context carries read %+v, %v, want %s's", viewer, err, apitest.BrokerTestPerson)
	}
	other := core.WithRequestViewerForTest(carried, model.BrowserActor(apitest.UnlistedPerson))
	viewer, err := api.ServerRequestViewerForTest(served, other)
	if err == nil {
		t.Fatalf("a context that carries %s's projects answered %s's call with %+v, want a refusal", apitest.BrokerTestPerson, apitest.UnlistedPerson, viewer)
	}
	response := httptest.NewRecorder()
	api.ServerWriteHandlerErrorForTest(served, response, httptest.NewRequest(http.MethodGet, "/", nil), err)
	if response.Code != http.StatusInternalServerError {
		t.Errorf("the refused read answers %d %s, want 500", response.Code, strings.TrimSpace(response.Body.String()))
	}
}

func TestReadableIssueDocumentVersionsConcealForeignPrivateAttribution(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		t.Run("private="+strconv.FormatBool(private), func(t *testing.T) {
			t.Parallel()
			checkReadableDocumentAttribution(t, "issue", private)
		})
	}
}

func TestReadableProjectDocumentVersionsConcealForeignPrivateAttribution(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		t.Run("private="+strconv.FormatBool(private), func(t *testing.T) {
			t.Parallel()
			checkReadableDocumentAttribution(t, "project", private)
		})
	}
}

func checkReadableDocumentAttribution(t *testing.T, placement string, private bool) {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Readable document attribution", nil)
	hiddenIssue := rig.Issue(t, apitest.PrivateTestProject, "Private writer control", nil)
	referenceIssue := rig.Issue(t, apitest.BrokerTestProject, "References to the readable document", nil)
	if private {
		rig.MakePrivate(t)
	}
	const foreignToken = "private-document-writer"
	const localToken = "source-document-writer"
	for _, writer := range []struct{ token, project, session string }{
		{foreignToken, apitest.PrivateTestProject, "session-private-document-writer"},
		{localToken, apitest.BrokerTestProject, "session-source-document-writer"},
	} {
		answer := apitest.LiveNamedToken(rig.Caller.Jkt)
		answer.Projects, answer.Session = []string{writer.project}, writer.session
		rig.Broker.Says(writer.token, answer)
	}
	for _, place := range []struct{ name, upload, events string }{
		{"issue", "/api/v1/issues/" + issue + "/artifacts", "/api/v2/issues/" + issue + "/events"},
		{"project", "/api/v1/projects/" + apitest.BrokerTestProject + "/artifacts", ""},
	} {
		if place.name != placement {
			continue
		}
		t.Run(place.name, func(t *testing.T) {
			created := rig.Send(t, foreignToken, http.MethodPost, place.upload, map[string]string{
				"name": "readable-" + place.name + ".md", "content": "A readable document.",
			})
			apitest.RequireTaken(t, "create a readable document as the private writer", created, http.StatusCreated)
			document := apitest.DecodeBody[struct {
				Artifact model.Artifact `json:"artifact"`
			}](t, created).Artifact
			edit := func(token, text string) model.Version {
				t.Helper()
				response := rig.Send(t, token, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/edits", map[string]any{
					"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": text}}, "summary": text,
				})
				apitest.RequireTaken(t, "write a named readable version", response, http.StatusOK)
				written := apitest.DecodeBody[core.EditArtifactResponseForTest](t, response)
				if !written.Changed || written.Version == nil || !written.Version.Named {
					t.Fatalf("edit produced no named version: %s", response.Body)
				}
				return *written.Version
			}
			first := edit(foreignToken, "First private-writer revision.")
			second := edit(foreignToken, "Second private-writer revision.")
			local := edit(localToken, "Source-project revision.")
			apitest.RequireTaken(t, "rename the readable document", rig.AsPerson(t, http.MethodPatch, "/api/v2/artifacts/"+document.ID,
				map[string]string{"name": "renamed-" + place.name + ".md"}), http.StatusOK)
			address := "dispatch://" + apitest.BrokerTestProject + "/artifact/" + document.Slug
			if place.name == "issue" {
				address = "dispatch://" + issue + "/artifact/" + document.Slug
			}
			linker := testserver.UploadIssueDocument(t, rig.Handler, referenceIssue, "link-"+place.name+".md", "Readable reference: "+address)
			apitest.RequireTaken(t, "reference the readable document from its issue", rig.AsPerson(t, http.MethodPost,
				"/api/v1/issues/"+referenceIssue+"/comments", map[string]string{"body": address}), http.StatusCreated)
			snapshot := func() string {
				t.Helper()
				var stored string
				if err := rig.Database.Pool.QueryRow(t.Context(), `
					select jsonb_build_object(
						'versions', (select jsonb_agg(to_jsonb(v) order by number) from artifact_versions v where artifact_id = $1::text::uuid),
						'events', (select jsonb_agg(jsonb_build_object('id', e.id, 'seq', e.seq, 'actor', e.actor, 'payload', e.payload) order by e.id)
							from events e where payload->>'artifact_id' = $1 or payload->'artifact'->>'id' = $1))::text
				`, document.ID).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				return stored
			}
			before := snapshot()
			type artifactEvent struct {
				model.Event
				Payload struct {
					ArtifactID string         `json:"artifact_id"`
					Artifact   model.Artifact `json:"artifact"`
					Version    model.Version  `json:"version"`
				} `json:"payload"`
			}
			var stored []artifactEvent
			rows, err := rig.Database.Pool.Query(t.Context(), `
				select jsonb_build_object('id', id, 'seq', seq, 'project', project_key,
					'issue_key', issue_key, 'artifact_id', artifact_id, 'type', type, 'actor', actor, 'payload', payload)
				from events where payload->>'artifact_id' = $1 or payload->'artifact'->>'id' = $1 order by id
			`, document.ID)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var raw []byte
				if err := rows.Scan(&raw); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				var event artifactEvent
				if err := json.Unmarshal(raw, &event); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				stored = append(stored, event)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(stored, func(event artifactEvent) bool {
				return event.Type == "artifact.version" && event.Payload.Version.Number == first.Number &&
					event.Actor.ID == "session-private-document-writer" && event.Actor.Project != nil && *event.Actor.Project == apitest.PrivateTestProject &&
					slices.ContainsFunc(event.Payload.Version.Authors, func(author model.Actor) bool { return reflect.DeepEqual(author, event.Actor) })
			}) {
				t.Fatalf("real version write did not record private attribution: %+v", stored)
			}
			for _, member := range []bool{false, true, false} {
				authorized := member || !private
				get := func(path string) *httptest.ResponseRecorder {
					if member {
						return rig.AsPerson(t, http.MethodGet, path, nil)
					}
					return rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
				}
				control := http.StatusNotFound
				if authorized {
					control = http.StatusOK
				}
				apitest.RequireTaken(t, "read the private writer's issue", get("/api/v1/issues/"+hiddenIssue), control)
				path := "/api/v2/artifacts/" + document.ID + "/versions"
				response := get(path)
				apitest.RequireTaken(t, "list the readable document's versions", response, http.StatusOK)
				list := apitest.DecodeBody[core.PageForTest[model.Version]](t, response)
				if list.Total != local.Number || len(list.Items) != local.Number {
					t.Fatalf("version membership changed: %s", response.Body)
				}
				for _, expected := range []model.Version{first, second, local} {
					index := slices.IndexFunc(list.Items, func(version model.Version) bool { return version.Number == expected.Number })
					if index < 0 {
						t.Fatalf("readable version %d missing: %s", expected.Number, response.Body)
					}
					want := slices.Clone(expected.Authors)
					if !authorized {
						want = slices.DeleteFunc(want, func(actor model.Actor) bool {
							return actor.Project != nil && *actor.Project == apitest.PrivateTestProject
						})
					}
					if !slices.EqualFunc(list.Items[index].Authors, want, func(a, b model.Actor) bool { return reflect.DeepEqual(a, b) }) {
						t.Errorf("version %d authors=%+v want=%+v", expected.Number, list.Items[index].Authors, want)
					}
				}
				assertArtifact := func(row model.Artifact) {
					t.Helper()
					if row.ID != document.ID || row.Project != apitest.BrokerTestProject || row.Name != "renamed-"+place.name+".md" {
						t.Fatalf("readable artifact identity changed: %+v", row)
					}
					want := document.CreatedBy
					if !authorized {
						want = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
					}
					if !reflect.DeepEqual(row.CreatedBy, want) {
						t.Errorf("artifact creator=%+v want=%+v", row.CreatedBy, want)
					}
					for _, version := range row.Versions {
						if !authorized && slices.ContainsFunc(version.Authors, func(actor model.Actor) bool {
							return actor.Project != nil && *actor.Project == apitest.PrivateTestProject
						}) {
							t.Errorf("artifact version disclosed private authors: %+v", version)
						}
					}
				}
				listV1 := place.upload
				listV2 := strings.Replace(place.upload, "/api/v1/", "/api/v2/", 1)
				for _, trees := range []bool{false, true} {
					read := func(target string) *httptest.ResponseRecorder {
						t.Helper()
						request := rig.Caller.Presenting(t, http.MethodGet, target, apitest.ScopedToken, nil)
						if member {
							request = apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, target, nil, "", ""), apitest.BrokerTestPerson)
						}
						if trees {
							request.Header.Set(texttrees.Header, "1")
						}
						response := rig.Serve(request)
						apitest.RequireTaken(t, "read artifact attribution", response, http.StatusOK)
						return response
					}
					for _, prefix := range []string{"/api/v1", "/api/v2"} {
						assertArtifact(apitest.DecodeBody[model.Artifact](t, read(prefix+"/artifacts/"+document.ID)))
						for _, expected := range []model.Version{first, second, local} {
							row := apitest.DecodeBody[core.ArtifactVersionTextForTest](t, read(prefix+"/artifacts/"+document.ID+"/versions/"+strconv.Itoa(expected.Number)))
							want := expected.Authors
							if !authorized {
								want = slices.DeleteFunc(slices.Clone(want), func(actor model.Actor) bool {
									return actor.Project != nil && *actor.Project == apitest.PrivateTestProject
								})
							}
							if row.Number != expected.Number || row.Markdown == "" ||
								!slices.EqualFunc(row.Authors, want, func(a, b model.Actor) bool { return reflect.DeepEqual(a, b) }) {
								t.Errorf("direct version metadata changed: %+v want authors=%+v", row, want)
							}
						}
					}
					v1 := apitest.DecodeBody[[]model.Artifact](t, read(listV1))
					v2 := apitest.DecodeBody[core.PageForTest[model.Artifact]](t, read(listV2))
					for _, rows := range [][]model.Artifact{v1, v2.Items} {
						index := slices.IndexFunc(rows, func(row model.Artifact) bool { return row.ID == document.ID })
						if index < 0 {
							t.Fatalf("readable artifact missing from list: %+v", rows)
						}
						assertArtifact(rows[index])
					}
					for _, prefix := range []string{"/api/v1", "/api/v2"} {
						target := prefix + "/artifacts/" + linker.ID + "/references"
						var outgoing []struct {
							Artifact *model.Artifact `json:"artifact"`
						}
						if prefix == "/api/v1" {
							outgoing = apitest.DecodeBody[struct {
								Outgoing []struct {
									Artifact *model.Artifact `json:"artifact"`
								} `json:"outgoing"`
							}](t, read(target)).Outgoing
						} else {
							outgoing = apitest.DecodeBody[core.PageForTest[struct {
								Artifact *model.Artifact `json:"artifact"`
							}]](t, read(target+"?direction=out")).Items
						}
						found := false
						for _, edge := range outgoing {
							if edge.Artifact != nil && edge.Artifact.ID == document.ID {
								assertArtifact(*edge.Artifact)
								found = true
							}
						}
						if !found {
							t.Fatalf("%s lost the readable cited document", target)
						}
					}
					for _, prefix := range []string{"/api/v1", "/api/v2"} {
						var members []model.Artifact
						response := read(prefix + "/issues/" + referenceIssue + "/references")
						if prefix == "/api/v1" {
							for _, member := range apitest.DecodeBody[model.IssueReferences](t, response).Members {
								members = append(members, member.Artifact)
							}
						} else {
							for _, member := range apitest.DecodeBody[core.PageForTest[struct {
								Artifact *model.Artifact `json:"artifact"`
							}]](t, response).Items {
								if member.Artifact != nil {
									members = append(members, *member.Artifact)
								}
							}
						}
						index := slices.IndexFunc(members, func(row model.Artifact) bool { return row.ID == document.ID })
						if index < 0 {
							t.Fatalf("%s issue references lost the readable document", prefix)
						}
						assertArtifact(members[index])
					}
					if place.name == "issue" {
						for _, prefix := range []string{"/api/v1", "/api/v2"} {
							owner := apitest.DecodeBody[struct {
								Artifacts []model.Artifact `json:"artifacts"`
							}](t, read(prefix+"/issues/"+issue))
							index := slices.IndexFunc(owner.Artifacts, func(row model.Artifact) bool { return row.ID == document.ID })
							if index < 0 {
								t.Fatal("issue detail lost the readable artifact")
							}
							assertArtifact(owner.Artifacts[index])
						}
					}
				}
				eventPath := place.events
				if eventPath == "" {
					eventPath = "/api/v2/artifacts/" + document.ID + "/events"
				}
				response = get(eventPath)
				apitest.RequireTaken(t, "read admitted artifact events", response, http.StatusOK)
				published := apitest.DecodeBody[core.PageForTest[artifactEvent]](t, response)
				for _, original := range stored {
					index := slices.IndexFunc(published.Items, func(event artifactEvent) bool { return event.ID == original.ID })
					if index < 0 {
						t.Fatalf("readable event %d missing: %s", original.ID, response.Body)
					}
					event := published.Items[index]
					if event.Seq != original.Seq || event.Type != original.Type || event.Project != apitest.BrokerTestProject {
						t.Fatalf("event identity changed: %+v", event.Event)
					}
					want := original.Actor
					if !authorized && want.Project != nil && *want.Project == apitest.PrivateTestProject {
						want = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
					}
					if !reflect.DeepEqual(event.Actor, want) {
						t.Errorf("event %d actor=%+v want=%+v", event.ID, event.Actor, want)
					}
					versions := event.Payload.Artifact.Versions
					if event.Type == "artifact.version" {
						versions = []model.Version{event.Payload.Version}
					} else if !authorized && event.Payload.Artifact.CreatedBy.Project != nil && *event.Payload.Artifact.CreatedBy.Project == apitest.PrivateTestProject {
						t.Errorf("artifact snapshot exposes creator: %+v", event.Payload.Artifact.CreatedBy)
					}
					for _, version := range versions {
						if !authorized && slices.ContainsFunc(version.Authors, func(author model.Actor) bool {
							return author.Project != nil && *author.Project == apitest.PrivateTestProject
						}) {
							t.Errorf("event %d exposes version authors: %+v", event.ID, version.Authors)
						}
					}
				}
				apitest.RequireTaken(t, "refuse an invalid versions page", get(path+"?limit=0"), http.StatusBadRequest)
			}
			if after := snapshot(); after != before {
				t.Fatalf("response projection changed stored versions or events:\nbefore=%s\nafter=%s", before, after)
			}
		})
	}
}

func TestRetiredDocumentHistoryProjectsItsPrivateReviewer(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		t.Run("private="+strconv.FormatBool(private), func(t *testing.T) {
			t.Parallel()
			checkRetirementReviewer(t, private)
		})
	}
}

func checkRetirementReviewer(t *testing.T, private bool) {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Readable retirement", nil)
	hiddenIssue := rig.Issue(t, apitest.PrivateTestProject, "Private retirement reviewer", nil)
	const outsider = "retirement-reader@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	if private {
		rig.MakePrivate(t)
	}
	const writer = "private-retirement-reviewer"
	answer := apitest.LiveNamedToken(rig.Caller.Jkt)
	answer.Session, answer.Projects = "private-retirement-session", []string{apitest.PrivateTestProject}
	rig.Broker.Says(writer, answer)
	plan := testserver.UploadIssueDocument(t, rig.Handler, issue, "plan.md", "# Plan\n\nReadable retirement source.")
	reviewed := rig.Send(t, writer, http.MethodPost, "/api/v1/artifacts/"+plan.ID+"/plan-reviews", map[string]any{"version": 1})
	apitest.RequireTaken(t, "record the retirement's private reviewer", reviewed, http.StatusCreated)
	review := apitest.DecodeBody[model.ArtifactReview](t, reviewed)
	retirement := apitest.RetireTestDocument(t, rig.Database, plan.ID)
	var before []byte
	if err := rig.Database.Pool.QueryRow(t.Context(), `select payload from events where id = $1`, retirement.Event.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	for _, member := range []bool{false, true, false} {
		login, status, want := outsider, http.StatusNotFound, model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
		if member {
			login = apitest.BrokerTestPerson
		}
		if member || !private {
			status, want = http.StatusOK, review.Actor
		}
		apitest.RequireTaken(t, "check retirement reviewer project access", apitest.DispatchRequest(t, rig.Handler, http.MethodGet,
			"/api/v1/issues/"+hiddenIssue, nil, login), status)
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/issues/"+issue+"/events", nil, login)
		apitest.RequireTaken(t, "read the readable retirement history", response, http.StatusOK)
		listed := apitest.DecodeBody[core.PageForTest[struct {
			model.Event
			Payload model.DocumentRetiredEventPayload `json:"payload"`
		}]](t, response)
		found := false
		for _, event := range listed.Items {
			if event.ID != retirement.Event.ID {
				continue
			}
			found = true
			if event.Seq != retirement.Event.Seq || event.Type != model.DocumentRetiredEventType || event.Payload.ArtifactID != plan.ID ||
				event.Payload.SupersededApproval == nil || event.Payload.SupersededApproval.ReviewID != review.ID ||
				!reflect.DeepEqual(event.Payload.SupersededApproval.ApprovedBy, want) {
				t.Fatalf("retirement identity or reviewer changed: %s", response.Body)
			}
		}
		if !found {
			t.Fatal("readable retirement missing")
		}
	}
	var after []byte
	if err := rig.Database.Pool.QueryRow(t.Context(), `select payload from events where id = $1`, retirement.Event.ID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("retirement projection changed stored payload: before=%s after=%s", before, after)
	}
}
