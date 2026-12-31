//go:build testhooks

package issues_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/tests/issues/reopentrees"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAPersonCanReopenAClosedChildAndItsParent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRuleRig(t, true)
	parent := rig.File(t, "Parent reopened by a person", "in_progress", "")
	child := rig.File(t, "Child reopened by a person", "done", parent)
	apitest.SetIssueStatus(t, rig.Handler, parent, "done")

	reopened := rig.Send(t, apitest.RuleWrite{Method: http.MethodPatch, Path: "/api/v2/issues/" + child, Body: map[string]any{"status": "todo"}})
	apitest.RequireTaken(t, "reopen child as a person", reopened, http.StatusOK)
	requireReopenedRuleParent(t, rig, parent)
}

func TestAProjectControllerCanReopenAClosedChildAndItsParent(t *testing.T) {
	t.Parallel()
	rig, agent := newRuleControllerRig(t)
	issues := testserver.RuleRig{Handler: rig.Handler, Database: rig.Database}
	parent := issues.FileIn(t, apitest.BrokerTestProject, "Parent reopened by the controller", "in_progress", "")
	child := issues.FileIn(t, apitest.BrokerTestProject, "Child reopened by the controller", "done", parent)
	apitest.SetIssueStatus(t, rig.Handler, parent, "done")

	reopened := rig.Serve(agent.Presenting(t, http.MethodPatch, "/api/v2/issues/"+child, ruleControllerToken, map[string]any{"status": "todo"}))
	apitest.RequireTaken(t, "reopen child as controller", reopened, http.StatusOK)
	requireReopenedRuleParent(t, issues, parent)
}

func TestAReplacedProjectControllerCannotReopenAClosedChild(t *testing.T) {
	t.Parallel()
	rig, agent := newRuleControllerRig(t)
	issues := testserver.RuleRig{Handler: rig.Handler, Database: rig.Database}
	parent := issues.FileIn(t, apitest.BrokerTestProject, "Open parent", "in_progress", "")
	child := issues.FileIn(t, apitest.BrokerTestProject, "Closed child of a replaced controller", "done", parent)
	hold, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = hold.Rollback(context.Background()) })
	if _, err := hold.Exec(t.Context(), `update project_controllers set status_session = $1 where project_key = $2`,
		"replacement-controller", apitest.BrokerTestProject); err != nil {
		t.Fatal(err)
	}
	handler, pid := testserver.OneConnectionHandler(t, rig.Deps)
	request := agent.Presenting(t, http.MethodPatch, "/api/v2/issues/"+child, ruleControllerToken, map[string]any{"status": "todo"})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	if response, early := storetest.WaitForQueuedBehind(t, hold, pid, answered); early {
		t.Fatalf("reopen answered %d before checking the unsettled controller binding: %s", response.Code, response.Body.String())
	}
	if err := hold.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	refused := testwait.Receive(t, "the replaced controller's reopen to finish", answered)
	requireChildStatusRefusal(t, refused, "STATUS_WRITE_NOT_PERMITTED", "closed child")
	issues.RequireIssue(t, child, "done", parent)
}

const ruleControllerToken = "the-project-controller"

func newRuleControllerRig(t *testing.T) (*testserver.BrokerTokenRig, *testserver.BrokerCaller) {
	t.Helper()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject}, DocumentClock: clocktest.Held()})
	apitest.CreateTestProject(t, rig.Handler, apitest.BrokerTestProject)
	agent := testserver.NewBrokerCaller(t)
	controller := apitest.LiveNamedToken(agent.Jkt)
	rig.Broker.Says(ruleControllerToken, controller)
	rig.Broker.Says("publish-controller", testserver.LiveDaemonToken(agent.Jkt))
	published := rig.Serve(agent.Presenting(t, http.MethodPut, apitest.ControllerAPIPath(apitest.BrokerTestProject), "publish-controller", map[string]any{
		"session": controller.Session, "revision": 1,
	}))
	apitest.RequireTaken(t, "publish controller", published, http.StatusOK)
	return rig, agent
}

func requireReopenedRuleParent(t *testing.T, rig testserver.RuleRig, parent string) {
	t.Helper()
	read := rig.Send(t, apitest.RuleWrite{Method: http.MethodGet, Path: "/api/v1/issues/" + parent, Body: nil})
	apitest.RequireTaken(t, "read reopened parent", read, http.StatusOK)
	if issue := apitest.DecodeBody[model.Issue](t, read); issue.Status != "in_progress" {
		t.Fatalf("reopened parent %s: %s, want in_progress", parent, issue.Status)
	}
}

// TestAnAgentsReopenOfAClosedChildIsRefused sends each writer's reopen of a closed child through
// each route, for each kind of tree. Each cell reopens the child of its own tree and reads it back
// through the live API. Under Bazel, the fixture action files all 80 trees through the API. The
// test verifies the restored database and compares one tree of each kind with a tree filed live.
// A direct Go run files each tree through the API in its own cell before sending the reopen.
func TestAnAgentsReopenOfAClosedChildIsRefused(t *testing.T) {
	t.Parallel()
	serving := reopentrees.Serving(nil)
	var restored reopentrees.Restored
	if os.Getenv("GO_TEST_RUN_FROM_BAZEL") == "1" {
		serving.Store = reopentrees.Restore(t)
		reopentrees.RequireRowsAsWritten(t, serving.Store)
		restored = reopentrees.ReadRestored(t, serving.Store)
	}
	rig := testserver.NewBrokerTokenRigOn(t, serving)
	agent := testserver.NewBrokerCaller(t)
	for _, project := range reopentrees.Projects {
		if restored == nil {
			apitest.CreateTestProject(t, rig.Handler, project)
		}
		token := apitest.LiveNamedToken(agent.Jkt)
		token.Projects = []string{project}
		rig.Broker.Says(project, token)
	}
	const podToken, personToken = "person-pod-token", "person-scoped-token"
	pod := apitest.PersonScopedTokenAnswer(agent.Jkt)
	pod.PersonPod = true
	rig.Broker.Says(podToken, pod)
	rig.Broker.Says(personToken, apitest.PersonScopedTokenAnswer(agent.Jkt))
	personal := testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson)
	presenting := func(token func(project string) string) func(t *testing.T, method, path, project string, body map[string]any) *httptest.ResponseRecorder {
		return func(t *testing.T, method, path, project string, body map[string]any) *httptest.ResponseRecorder {
			return rig.Serve(agent.Presenting(t, method, path, token(project), body))
		}
	}
	serves := map[string]func(t *testing.T, method, path, project string, body map[string]any) *httptest.ResponseRecorder{
		"agent":               presenting(func(project string) string { return project }),
		"person's pod":        presenting(func(string) string { return podToken }),
		"person-scoped token": presenting(func(string) string { return personToken }),
		"personal token": func(t *testing.T, method, path, _ string, body map[string]any) *httptest.ResponseRecorder {
			body["actor"] = map[string]any{"kind": "session", "id": "ses_reopen_personal"}
			return rig.Serve(apitest.BrokerRequest(t, method, path, body, "Bearer "+personal, ""))
		},
	}
	for _, writer := range reopentrees.Writers {
		if serves[writer.Name] == nil {
			t.Fatalf("the case sends no request for the %s", writer.Name)
		}
	}
	issues := testserver.RuleRig{Handler: rig.Handler, Database: rig.Database}
	if restored != nil {
		reopentrees.RequireLiveTreesAsRestored(t, issues, restored)
	}
	for _, tree := range reopentrees.Trees {
		t.Run(tree.Name, func(t *testing.T) {
			for _, door := range reopentrees.Doors {
				for _, writer := range reopentrees.Writers {
					if writer.PlainPatchOnly && !door.PlainPatch() {
						continue
					}
					t.Run(door.Name+"/"+writer.Name, func(t *testing.T) {
						row := reopentrees.Row{Tree: tree, Door: door, Writer: writer}
						var child string
						if restored == nil {
							child = reopentrees.Build(t, issues, row.Label(), tree).Child
						} else {
							child = restored[row.Label()].Child
						}
						body := map[string]any{"status": "todo"}
						if door.Suffix == "/status-writes" {
							body["write_id"] = uuid.NewString()
							body["expected_sequence"] = apitest.IssueLastSeq(t, rig.Database, child)
						}
						if door.IncludeChildren {
							body["include_children"] = true
						}
						path := "/api/" + door.Version + "/issues/" + child + door.Suffix
						got := serves[writer.Name](t, door.Method, path, tree.ChildProject, body)
						want := "todo"
						if tree.Refused && !writer.Person {
							want = "done"
							requireChildStatusRefusal(t, got, "STATUS_WRITE_NOT_PERMITTED", "closed child")
						} else {
							apitest.RequireTaken(t, "reopen by the "+writer.Name, got, http.StatusOK)
						}
						read := rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+child, nil)
						apitest.RequireTaken(t, "read child status", read, http.StatusOK)
						if status := apitest.DecodeBody[model.Issue](t, read).Status; status != want {
							t.Errorf("child after %s by the %s: %s, want %s", door.Name, writer.Name, status, want)
						}
					})
				}
			}
		})
	}
}

func TestADaemonCanOnlyUndoItsOwnFencedAcceptanceClose(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject}, DocumentClock: clocktest.Held()})
	agent := testserver.NewBrokerCaller(t)
	daemon := testserver.LiveDaemonToken(agent.Jkt)
	claimed := apitest.LiveNamedToken(agent.Jkt)
	claimed.Session = daemon.Session
	const ownDaemon, unscopedSession, otherDaemon, personAgent, personPod = "proven-daemon", "session-without-daemon-scope", "other-project-daemon", "person-scoped-token", "person-pod-token"
	rig.Broker.Says(ownDaemon, daemon)
	rig.Broker.Says(unscopedSession, claimed)
	rig.Broker.Says(otherDaemon, testserver.LiveDaemonTokenOf(agent.Jkt, ruleUnlistedProject))
	rig.Broker.Says(personAgent, apitest.PersonScopedTokenAnswer(agent.Jkt))
	pod := apitest.PersonScopedTokenAnswer(agent.Jkt)
	pod.PersonPod = true
	rig.Broker.Says(personPod, pod)
	apitest.CreateTestProject(t, rig.Handler, apitest.BrokerTestProject, ruleUnlistedProject)
	issues := testserver.RuleRig{Handler: rig.Handler, Database: rig.Database}
	parent := issues.FileIn(t, apitest.BrokerTestProject, "Tree containing closed issues", "in_progress", "")
	apitest.RequireTaken(t, "make the children Legion-managed", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+parent,
		map[string]any{"labels_add": []string{"legion"}}), http.StatusOK)
	fenced := func(t *testing.T, key, status string) map[string]any {
		t.Helper()
		return map[string]any{"status": status, "expected_sequence": apitest.IssueLastSeq(t, rig.Database, key)}
	}
	write := func(t *testing.T, key, token string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Serve(agent.Presenting(t, http.MethodPatch, "/api/v1/issues/"+key, token, body))
	}
	refuse := func(t *testing.T, key, token string, body map[string]any, code string) {
		t.Helper()
		response := write(t, key, token, body)
		if code == "STATUS_WRITE_NOT_PERMITTED" {
			requireChildStatusRefusal(t, response, code, "closed child")
		} else {
			apitest.RequireRefused(t, response, http.StatusConflict, code)
		}
		issues.RequireIssue(t, key, "done", parent)
	}
	accept := func(t *testing.T, title string) (string, int) {
		t.Helper()
		key := issues.FileIn(t, apitest.BrokerTestProject, title, "in_progress", parent)
		beforeClose := apitest.IssueLastSeq(t, rig.Database, key)
		body := map[string]any{"status": "done", "expected_sequence": beforeClose, "refuse_open_foreign_children": true}
		apitest.RequireTaken(t, "write the daemon's acceptance", write(t, key, ownDaemon, body), http.StatusOK)
		return key, beforeClose
	}
	undo := func(t *testing.T, key string) {
		t.Helper()
		apitest.RequireTaken(t, "restore the daemon's accepted status", write(t, key, ownDaemon, fenced(t, key, "in_progress")), http.StatusOK)
		issues.RequireIssue(t, key, "in_progress", parent)
	}

	t.Run("person-closed", func(t *testing.T) {
		key := issues.FileIn(t, apitest.BrokerTestProject, "Filed and closed by a person", "done", parent)
		refuse(t, key, ownDaemon, fenced(t, key, "in_progress"), "STATUS_WRITE_NOT_PERMITTED")
	})
	t.Run("ordinary-completion", func(t *testing.T) {
		key := issues.FileIn(t, apitest.BrokerTestProject, "Workflow completion close", "in_progress", parent)
		apitest.RequireTaken(t, "write an ordinary completion", write(t, key, ownDaemon, fenced(t, key, "done")), http.StatusOK)
		refuse(t, key, ownDaemon, fenced(t, key, "in_progress"), "STATUS_WRITE_NOT_PERMITTED")
	})
	t.Run("without-daemon-scope", func(t *testing.T) {
		key, _ := accept(t, "Acceptance without daemon scope")
		refuse(t, key, unscopedSession, fenced(t, key, "in_progress"), "STATUS_WRITE_NOT_PERMITTED")
	})
	t.Run("another-projects-daemon", func(t *testing.T) {
		key, _ := accept(t, "Acceptance of another project's daemon")
		refuse(t, key, otherDaemon, fenced(t, key, "in_progress"), "STATUS_WRITE_NOT_PERMITTED")
	})
	t.Run("stale-fence", func(t *testing.T) {
		key, beforeClose := accept(t, "Acceptance with a stale undo fence")
		refuse(t, key, ownDaemon, map[string]any{"status": "in_progress", "expected_sequence": beforeClose}, "ISSUE_CHANGED")
	})
	t.Run("missing-fence", func(t *testing.T) {
		key, _ := accept(t, "Acceptance without an undo fence")
		refuse(t, key, ownDaemon, map[string]any{"status": "in_progress"}, "STATUS_WRITE_NOT_PERMITTED")
	})
	t.Run("different-status", func(t *testing.T) {
		key, _ := accept(t, "Acceptance with a different undo status")
		refuse(t, key, ownDaemon, fenced(t, key, "todo"), "STATUS_WRITE_NOT_PERMITTED")
	})
	t.Run("mixed-with-external-links", func(t *testing.T) {
		key, _ := accept(t, "Acceptance with links in the undo")
		body := fenced(t, key, "in_progress")
		body["external_links"] = []any{}
		refuse(t, key, ownDaemon, body, "STATUS_WRITE_NOT_PERMITTED")
	})
	t.Run("mixed-with-title", func(t *testing.T) {
		const title = "Acceptance with a title in the undo"
		key, _ := accept(t, title)
		body := fenced(t, key, "in_progress")
		body["title"] = "A renamed acceptance"
		refuse(t, key, ownDaemon, body, "ISSUE_CLOSED")
		read := rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+key, nil)
		apitest.RequireTaken(t, "read the acceptance", read, http.StatusOK)
		if issue := apitest.DecodeBody[model.Issue](t, read); issue.Title != title {
			t.Errorf("refused reopen changed the title to %q, want %q", issue.Title, title)
		}
	})
	t.Run("own-fenced-acceptance", func(t *testing.T) {
		key, _ := accept(t, "Acceptance to be undone")
		undo(t, key)
	})
	t.Run("person-closed-after-undo", func(t *testing.T) {
		key, _ := accept(t, "Acceptance before a person's close")
		undo(t, key)
		apitest.SetIssueStatus(t, rig.Handler, key, "done")
		refuse(t, key, ownDaemon, fenced(t, key, "in_progress"), "STATUS_WRITE_NOT_PERMITTED")
	})
	t.Run("an-ancestor-closed-by-a-persons-pod", func(t *testing.T) {
		ancestor := issues.FileIn(t, apitest.BrokerTestProject, "Ancestor a person's pod closes", "in_progress", "")
		key := issues.FileIn(t, apitest.BrokerTestProject, "Acceptance below the pod's close", "in_progress", ancestor)
		body := map[string]any{"status": "done", "expected_sequence": apitest.IssueLastSeq(t, rig.Database, key), "refuse_open_foreign_children": true}
		apitest.RequireTaken(t, "write the daemon's acceptance", write(t, key, ownDaemon, body), http.StatusOK)
		apitest.RequireTaken(t, "the pod's close of the ancestor", write(t, ancestor, personPod, map[string]any{"status": "done"}), http.StatusOK)
		apitest.RequireTaken(t, "the daemon's undo", write(t, key, ownDaemon, fenced(t, key, "in_progress")), http.StatusOK)
		issues.RequireIssue(t, key, "in_progress", ancestor)
		issues.RequireIssue(t, ancestor, "in_progress", "")
	})
	t.Run("superseded-by-a-persons-later-close", func(t *testing.T) {
		personal := testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson)
		closers := []struct {
			name  string
			close func(t *testing.T, key string) *httptest.ResponseRecorder
		}{
			{"cookie", func(t *testing.T, key string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": "done"}, "alice")
			}},
			{"person-scoped broker token", func(t *testing.T, key string) *httptest.ResponseRecorder {
				return write(t, key, personAgent, map[string]any{"status": "done"})
			}},
			{"personal token holding person", func(t *testing.T, key string) *httptest.ResponseRecorder {
				body := map[string]any{"status": "done", "actor": map[string]any{"kind": "session", "id": "ses_undo_personal"}}
				return rig.Serve(apitest.BrokerRequest(t, http.MethodPatch, "/api/v1/issues/"+key, body, "Bearer "+personal, ""))
			}},
		}
		for _, version := range []string{"v1", "v2"} {
			for _, closer := range closers {
				t.Run(version+"/"+closer.name, func(t *testing.T) {
					ancestor := issues.FileIn(t, apitest.BrokerTestProject, "Ancestor a person closes, "+version+", "+closer.name, "in_progress", "")
					key := issues.FileIn(t, apitest.BrokerTestProject, "Acceptance below it, "+version+", "+closer.name, "in_progress", ancestor)
					body := map[string]any{"status": "done", "expected_sequence": apitest.IssueLastSeq(t, rig.Database, key), "refuse_open_foreign_children": true}
					apitest.RequireTaken(t, "write the daemon's acceptance", write(t, key, ownDaemon, body), http.StatusOK)
					apitest.RequireTaken(t, "the person's close of the ancestor", closer.close(t, ancestor), http.StatusOK)
					before := issueLastSeqs(t, rig.Database, key, ancestor)

					undone := rig.Serve(agent.Presenting(t, http.MethodPatch, "/api/"+version+"/issues/"+key, ownDaemon, fenced(t, key, "in_progress")))
					apitest.RequireTaken(t, "the superseded undo", undone, http.StatusOK)
					if answered := apitest.DecodeBody[model.Issue](t, undone); answered.Status != "done" || answered.LastSeq != before[key] {
						t.Errorf("the superseded undo answered %s at sequence %d, want the child as it stands: done at %d", answered.Status, answered.LastSeq, before[key])
					}
					if after := issueLastSeqs(t, rig.Database, key, ancestor); !maps.Equal(after, before) {
						t.Errorf("the superseded undo moved the sequences %v to %v, want no event on the child or the ancestor", before, after)
					}
					issues.RequireIssue(t, key, "done", ancestor)
					issues.RequireIssue(t, ancestor, "done", "")

					reopened := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/"+version+"/issues/"+key, map[string]string{"status": "todo"}, "alice")
					apitest.RequireTaken(t, "a person's fresh reopen of the child", reopened, http.StatusOK)
					issues.RequireIssue(t, key, "todo", ancestor)
					issues.RequireIssue(t, ancestor, "in_progress", "")
				})
			}
		}
	})
}
