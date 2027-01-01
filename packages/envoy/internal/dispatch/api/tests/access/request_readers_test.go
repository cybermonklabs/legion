//go:build testhooks

package access_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	readersPlace  = "/srv/foundry"
	readersReason = "no turn of the foundry audit began"
)

func TestTheOriginsLayerAsksByEachKeptReader(t *testing.T) {
	t.Parallel()
	for _, gate := range []struct {
		name  string
		hides bool
	}{{"the gate's reader sees every row", false}, {"the gate's reader does not see every row", true}} {
		t.Run(gate.name, func(t *testing.T) {
			t.Parallel()
			hook := &apitest.AfterTheViewerRead{}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook, Settle: time.Hour})
			apitest.SeedSnapshotReader(t, rig.Database)
			testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
			if gate.hides {
				apitest.RequireTaken(t, "make another project", rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "VAULT", "name": "VAULT"}), http.StatusCreated)
				apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, "VAULT")
			}
			issue := seedTheAgentOfTwoProjects(t, rig)
			testserver.AwaitBackgroundWrites(t, rig.Served)
			hook.Act = func() { apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }

			reasons, tags := 0, 0
			for _, read := range []struct {
				path, said string
				compressed bool
			}{
				{path: "/api/v1/me/replies?state=inbox", said: "The quay is dry."},
				{path: "/api/v2/me/threads?state=inbox", said: "The quay is dry."},
				{path: "/api/v2/me/inbox", said: "The quay is dry."},
				{path: "/api/v1/inbox", said: "Which way?"},
				{path: "/api/v2/asks", said: "Which way?"},
				{path: "/api/v1/asks/open?project=" + apitest.BrokerTestProject, said: "Which way?"},
				{path: "/api/v2/issues/" + issue + "/comment-threads", said: "The quay is dry.", compressed: true},
			} {
				t.Run(read.path, func(t *testing.T) {
					send := func(when, tag string, status int) (body, sent string) {
						t.Helper()
						request := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, read.path, nil, "", ""), apitest.SnapshotReader)
						if tag != "" {
							request.Header.Set("If-None-Match", tag)
						}
						if read.compressed {
							request.Header.Set("Accept-Encoding", "gzip")
						}
						response := rig.Serve(request)
						apitest.RequireTaken(t, read.path+", "+when, response, status)
						body = response.Body.String()
						if read.compressed && status == http.StatusOK {
							if coding := response.Header().Get("Content-Encoding"); coding != "gzip" {
								t.Fatalf("%s, %s: the answer of %d bytes has the content encoding %q, want gzip", read.path, when, len(body), coding)
							}
							body = string(apitest.Gunzip(t, response.Body.Bytes()))
						}
						if status == http.StatusOK && !strings.Contains(body, read.said) {
							t.Fatalf("%s, %s: the answer does not hold what the agent wrote: %.1500s", read.path, when, body)
						}
						return body, response.Header().Get("ETag")
					}
					requireCut := func(when, body string) {
						t.Helper()
						for _, left := range []string{readersPlace, readersReason} {
							if strings.Contains(body, left) {
								t.Errorf("%s, %s: the answer holds %q: %.1500s", read.path, when, left, body)
							}
						}
					}
					whole, wholeTag := send("while the reader sees both projects", "", http.StatusOK)
					if !strings.Contains(whole, readersPlace) {
						t.Fatalf("%s: the answer to a reader who sees both projects does not hold %q: %.1500s", read.path, readersPlace, whole)
					}
					if strings.Contains(whole, readersReason) {
						reasons++
					}
					_, repeated := send("a second time", "", http.StatusOK)

					if read.compressed {
						apitest.RequireTaken(t, "a comment after which the server holds no answer for the list", rig.Serve(apitest.WithPerson(
							apitest.BrokerRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Which colour?"}, "", ""), apitest.SnapshotReader)), http.StatusCreated)
						testserver.AwaitBackgroundWrites(t, rig.Served)
						wholeTag = ""
					}
					hook.Ran.Store(false)
					hook.Armed.Store(true)
					cut, cutTag := send("with two readers", "", http.StatusOK)
					if !hook.Ran.Load() {
						t.Fatalf("%s resolved no reader at the gate", read.path)
					}
					requireCut("with two readers", cut)
					after, _ := send("after the change", "", http.StatusOK)
					requireCut("after the change", after)

					apitest.AccessWrite(t, rig.Database, "open the project again", func(tx pgx.Tx) error {
						_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject, model.ProjectPublic,
							model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
						return err
					})
					if again, _ := send("by the tag of the cut answer, once the project is open again", cutTag, http.StatusOK); !strings.Contains(again, readersPlace) {
						t.Errorf("%s: by the tag of the cut answer, once the project is open again, the reader gets no whole answer: %.1500s", read.path, again)
					}
					if wholeTag != "" && repeated == wholeTag {
						tags++
						send("by the tag of the whole answer, once the project is open again", wholeTag, http.StatusNotModified)
					}
				})
			}
			if reasons == 0 || tags == 0 {
				t.Fatalf("%d of the reads gave the reason of a failed delivery and %d a tag that stays, want at least one of each", reasons, tags)
			}
		})
	}
}

func TestAReadingIsKeptInTheStepThatMadeIt(t *testing.T) {
	t.Parallel()
	for _, named := range []struct {
		name string
		sent func(id string) string
	}{{"a whole id", func(id string) string { return id }}, {"a short id", func(id string) string { return id[:8] }}} {
		for _, less := range []string{"first", "second"} {
			t.Run(named.name+", the "+less+" reading sees less", func(t *testing.T) {
				t.Parallel()
				rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Settle: time.Hour})
				apitest.SeedSnapshotReader(t, rig.Database)
				testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
				issue := seedTheAgentOfTwoProjects(t, rig)
				testserver.AwaitBackgroundWrites(t, rig.Served)
				get := func(path string) *httptest.ResponseRecorder {
					answer := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
					apitest.RequireTaken(t, path, answer, http.StatusOK)
					return answer
				}
				listed := apitest.DecodeBody[struct {
					Items []model.Ask `json:"items"`
				}](t, get("/api/v2/issues/"+issue+"/asks"))
				if len(listed.Items) != 1 {
					t.Fatalf("the issue lists %d asks, want 1", len(listed.Items))
				}
				path := "/api/v2/asks/" + named.sent(listed.Items[0].ID)
				whole := get(path).Body.String()
				if !strings.Contains(whole, readersPlace) {
					t.Fatalf("control: the answer to a reader who sees both projects does not hold %q: %.1500s", readersPlace, whole)
				}
				take := func() { apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }
				give := func() {
					apitest.AccessWrite(t, rig.Database, "open the project again", func(tx pgx.Tx) error {
						_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject, model.ProjectPublic,
							model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
						return err
					})
				}
				before, between := func() {}, take
				if less == "first" {
					before, between = take, give
				}
				read := func(r *http.Request, sees bool) {
					batch := &pgx.Batch{}
					err := apiaccess.QueueSeen(r.Context(), batch, core.ProjectPathAskForAPI, r, errors.New("no ask there"), func(viewer model.Viewer) {
						if viewer.Reads(apitest.PrivateTestProject) != sees {
							t.Errorf("a reading sees %s: %t, want %t", apitest.PrivateTestProject, !sees, sees)
						}
					})
					if err == nil {
						err = rig.Database.Pool.SendBatch(r.Context(), batch).Close()
					}
					if err != nil {
						t.Errorf("read the ask's access: %v", err)
					}
				}
				var route core.ApiRouteForTest
				for _, mounted := range api.ServerRoutesForTest(rig.Served) {
					if mounted.Method == http.MethodGet && mounted.Pattern == "/api/v2/asks/{id}" {
						route = mounted
					}
				}
				route.Handler = func(w http.ResponseWriter, r *http.Request) {
					before()
					read(r, less != "first")
					between()
					read(r, less != "second")
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(whole))
				}
				alone := http.NewServeMux()
				alone.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(rig.Served, route))
				caller := *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{
					Actor: model.Actor{Kind: "user", ID: apitest.SnapshotReader, Credential: core.PersonCredentialForTest, Proven: true}, Human: true})
				request := httptest.NewRequestWithContext(context.WithValue(t.Context(), core.ResolvedCallerKeyForTest{}, caller), http.MethodGet, path, nil)
				request.Header.Set("X-Dispatch-User", apitest.SnapshotReader)
				answer := httptest.NewRecorder()
				alone.ServeHTTP(answer, request)
				if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), "Which way?") || strings.Contains(answer.Body.String(), readersPlace) {
					t.Errorf("the answer after two readings: %d %.1500s, want the ask without %q", answer.Code, answer.Body, readersPlace)
				}
			})
		}
	}
}

func TestAListAtAPastTimeKeepsItsReading(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{"issues", "artifacts"} {
		t.Run(owner, func(t *testing.T) {
			t.Parallel()
			hook := &apitest.AfterTheViewerRead{}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook, Settle: time.Hour})
			apitest.SeedSnapshotReader(t, rig.Database)
			testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
			path := "/api/v1/issues/" + seedTheAgentOfTwoProjects(t, rig) + "/asks"
			if owner == "artifacts" {
				written := rig.AsPerson(t, http.MethodPost, "/api/v1/projects/"+apitest.BrokerTestProject+"/artifacts", map[string]any{"name": "quay.md", "content": "# Quay\n"})
				apitest.RequireTaken(t, "write a document", written, http.StatusCreated)
				path = "/api/v1/artifacts/" + apitest.DecodeBody[struct {
					Artifact model.Artifact `json:"artifact"`
				}](t, written).Artifact.ID + "/asks"
				testserver.CreatedID(t, rig.Send(t, agentOfBoth, http.MethodPost, path, map[string]any{"question": "Which way?", "asked_of": apitest.SnapshotReader,
					"actor": map[string]any{"kind": "session", "id": agentOfBoth, "origin": map[string]any{"session_title": originTitles[agentOfBoth], "cwd": readersPlace, "machine": "foundry-machine"}}}))
			}
			testserver.AwaitBackgroundWrites(t, rig.Served)
			path = testserver.WithAsOf(t, path, apitest.DatabaseCut(t, rig.Database))
			hook.Act = func() { apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }
			list := func(when string) string {
				answer := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
				apitest.RequireTaken(t, path+", "+when, answer, http.StatusOK)
				if !strings.Contains(answer.Body.String(), "Which way?") {
					t.Fatalf("%s, %s: the list does not hold the ask: %.1500s", path, when, answer.Body)
				}
				return answer.Body.String()
			}
			if whole := list("while the reader sees both projects"); !strings.Contains(whole, readersPlace) {
				t.Fatalf("control: the list for a reader who sees both projects does not hold %q: %.1500s", readersPlace, whole)
			}
			hook.Armed.Store(true)
			between := list("with a change after the first reading")
			if !hook.Ran.Load() {
				t.Fatalf("%s read nothing of what its caller sees, so nothing changed", path)
			}
			for when, body := range map[string]string{"with a change after the first reading": between, "after the change": list("after the change")} {
				if strings.Contains(body, readersPlace) {
					t.Errorf("%s, %s: the list holds %q: %.1500s", path, when, readersPlace, body)
				}
			}
		})
	}
}

func seedTheAgentOfTwoProjects(t *testing.T, rig *testserver.PrivateProjectRig) (key string) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "the agents' projects marked filled", `insert into session_projects_filled default values on conflict do nothing`)
	apitest.SeedExec(t, rig.Database, "the projects the agent worked in", `insert into session_projects (session_id, project_key) select $1, unnest($2::text[])`,
		agentOfBoth, []string{apitest.BrokerTestProject, apitest.PrivateTestProject})
	token := apitest.LiveNamedToken(rig.Caller.Jkt)
	token.Session, token.Person, token.ProjectScope, token.Projects = agentOfBoth, apitest.ListedPerson, cipheroauth.ProjectScopeNamed, []string{apitest.BrokerTestProject}
	rig.Broker.Says(agentOfBoth, token)
	agent := map[string]any{"kind": "session", "id": agentOfBoth,
		"origin": map[string]any{"session_title": originTitles[agentOfBoth], "cwd": readersPlace, "machine": "foundry-machine"}}

	key = rig.Issue(t, apitest.BrokerTestProject, "Rebuild the quay", nil)
	issue := "/api/v1/issues/" + key
	root := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, issue+"/comments", map[string]any{"body": "Is it dry?"}, "", ""), apitest.SnapshotReader))
	apitest.RequireTaken(t, "the reader starts a thread", root, http.StatusCreated)
	thread := apitest.DecodeBody[model.Comment](t, root).ID
	testserver.CreatedID(t, rig.Send(t, agentOfBoth, http.MethodPost, issue+"/comments", map[string]any{"body": "The quay is dry.", "reply_to": thread, "actor": agent}))
	ask := testserver.CreatedID(t, rig.Send(t, agentOfBoth, http.MethodPost, issue+"/asks", map[string]any{"question": "Which way?", "asked_of": apitest.SnapshotReader, "actor": agent}))
	reply := testserver.CreatedID(t, rig.Send(t, agentOfBoth, http.MethodPost, issue+"/comments", map[string]any{"body": "The left one is shorter.", "ask_id": ask, "actor": agent}))
	apitest.SeedExec(t, rig.Database, "a delivery of the reply fails", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error)
		values ($1::uuid, 'session:' || $2, 1, 'btw', $2, 'failed', $3)`, reply, agentOfBoth, readersReason)
	return key
}
