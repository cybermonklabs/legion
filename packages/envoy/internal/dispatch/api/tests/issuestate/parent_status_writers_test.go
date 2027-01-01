//go:build testhooks

package issuestate_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestEveryWriteOfAStatusOrAParentKeepsTheRule(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject}, DocumentClock: clocktest.Held()})
	agent := testserver.NewBrokerCaller(t)
	const brokerToken = "a-token-that-writes-statuses"
	rig.Broker.Says(brokerToken, apitest.LiveNamedToken(agent.Jkt))
	if created := rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{
		"key": apitest.BrokerTestProject, "name": "Broker",
	}); created.Code != http.StatusCreated {
		t.Fatalf("create the project as a person: status=%d body=%s", created.Code, created.Body.String())
	}
	minted := rig.AsPerson(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{"name": "laptop"})
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint a personal token: status=%d body=%s", minted.Code, minted.Body.String())
	}
	personal := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token

	issues := testserver.RuleRig{Handler: rig.Handler}
	seed := func(t *testing.T, title, status, parent string) string {
		t.Helper()
		return issues.FileIn(t, apitest.BrokerTestProject, title, status, parent)
	}

	type breakingWrite struct {
		method, path string
		body         map[string]any
		holds        string
	}
	type writerCase struct {
		name  string
		write func(t *testing.T, label string) breakingWrite
	}
	closePair := func(t *testing.T, label string) (string, string) {
		t.Helper()
		parent := seed(t, label+" parent", "in_progress", "")
		return parent, seed(t, label+" child", "backlog", parent)
	}
	writers := []writerCase{
		{"v1-status-change", func(t *testing.T, label string) breakingWrite {
			parent, child := closePair(t, label)
			return breakingWrite{http.MethodPost, "/api/v1/issues/" + parent + "/status-change", map[string]any{"status": "done"}, child}
		}},
		{"v1-status-change-open-todo", func(t *testing.T, label string) breakingWrite {
			parent := seed(t, label+" parent", "in_progress", "")
			child := seed(t, label+" child", "todo", parent)
			return breakingWrite{http.MethodPost, "/api/v1/issues/" + parent + "/status-change", map[string]any{"status": "done"}, child}
		}},
		{"v1-patch-status-open-todo", func(t *testing.T, label string) breakingWrite {
			parent := seed(t, label+" parent", "in_progress", "")
			child := seed(t, label+" child", "todo", parent)
			return breakingWrite{http.MethodPatch, "/api/v1/issues/" + parent, map[string]any{"status": "done"}, child}
		}},
		{"v2-marked-status-write", func(t *testing.T, label string) breakingWrite {
			parent, child := closePair(t, label)
			return breakingWrite{http.MethodPost, apitest.MarkedStatusWritePath(parent), map[string]any{
				"status": "done", "write_id": uuid.NewString(), "expected_sequence": apitest.IssueLastSeq(t, rig.Database, parent),
			}, child}
		}},
	}
	for _, version := range []string{"v1", "v2"} {
		issues := "/api/" + version + "/issues"
		writers = append(writers,
			writerCase{version + "-patch-status", func(t *testing.T, label string) breakingWrite {
				parent, child := closePair(t, label)
				return breakingWrite{http.MethodPatch, issues + "/" + parent, map[string]any{"status": "done"}, child}
			}},
			writerCase{version + "-patch-parent", func(t *testing.T, label string) breakingWrite {
				parent := seed(t, label+" done parent", "done", "")
				child := seed(t, label+" child", "todo", "")
				return breakingWrite{http.MethodPatch, issues + "/" + child, map[string]any{"parent": parent}, parent}
			}},
			writerCase{version + "-patch-status-and-parent", func(t *testing.T, label string) breakingWrite {
				parent := seed(t, label+" done parent", "done", "")
				child := seed(t, label+" child", "todo", "")
				return breakingWrite{http.MethodPatch, issues + "/" + child, map[string]any{"parent": parent, "status": "backlog"}, parent}
			}},
		)
		for _, importing := range []bool{false, true} {
			name := version + "-create"
			if importing {
				name = version + "-import"
			}
			writers = append(writers, writerCase{name, func(t *testing.T, label string) breakingWrite {
				parent := seed(t, label+" done parent", "done", "")
				body := map[string]any{
					"project": apitest.BrokerTestProject, "parent": parent, "force": true,
				}
				if importing {
					number, err := strconv.Atoi(strings.TrimPrefix(parent, apitest.BrokerTestProject+"-"))
					if err != nil {
						t.Fatal(err)
					}
					body["external"] = fmt.Sprintf("example/repo#%d", number)
				} else {
					body["title"] = label + " new child"
				}
				return breakingWrite{http.MethodPost, issues, body, parent}
			}})
		}
	}
	callers := []struct {
		name string
		send func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder
	}{
		{"a person signed in", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return rig.AsPerson(t, method, path, body)
		}},
		{"a personal token", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			body["actor"] = map[string]any{"kind": "session", "id": "ses_personal_token"}
			return rig.Serve(apitest.BrokerRequest(t, method, path, body, "Bearer "+personal, ""))
		}},
		{"a broker token", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
			return rig.Serve(agent.Presenting(t, method, path, brokerToken, body))
		}},
	}
	for w, writer := range writers {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			for c, caller := range callers {
				t.Run(caller.name, func(t *testing.T) {
					t.Parallel()
					write := writer.write(t, fmt.Sprintf("Rule case %d.%d", w+1, c+1))
					apitest.RequireParentStatusConflict(t, write.method+" "+write.path, caller.send(t, write.method, write.path, write.body), write.holds)
				})
			}
		})
	}
	t.Run("keyed-status-change", func(t *testing.T) {
		parent, child := closePair(t, "Keyed close")
		path := "/api/v1/issues/" + parent + "/status-change"
		body := map[string]any{"status": "done", "expected_sequence": apitest.IssueLastSeq(t, rig.Database, parent)}
		for attempt := range 2 {
			response := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, path, body, apitest.BrokerTestPerson, "blocked-close")
			apitest.RequireParentStatusConflict(t, path, response, child)
			if apitest.Replayed(response) != (attempt == 1) {
				t.Errorf("attempt %d has Idempotency-Replayed = %t", attempt+1, apitest.Replayed(response))
			}
		}
	})
	t.Run("combined-patch-closes-and-moves-a-leaf", func(t *testing.T) {
		for _, version := range []string{"v1", "v2"} {
			parent := seed(t, version+" closed destination", "done", "")
			child := seed(t, version+" open leaf", "todo", "")
			path := "/api/" + version + "/issues/" + child
			written := rig.AsPerson(t, http.MethodPatch, path, map[string]any{"status": "done", "parent": parent})
			apitest.RequireTaken(t, "close and move a leaf", written, http.StatusOK)
			read := rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+child, nil)
			apitest.RequireTaken(t, "read the moved leaf", read, http.StatusOK)
			issue := apitest.DecodeBody[model.Issue](t, read)
			if issue.Status != "done" || issue.Parent == nil || *issue.Parent != parent {
				t.Errorf("%s left %s in %s with parent %v, want done under %s", version, child, issue.Status, issue.Parent, parent)
			}
		}
	})
	t.Run("cascade", func(t *testing.T) {
		scoped := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}})
		scoped.MakePrivate(t)
		for _, request := range []struct{ name, method, prefix, suffix string }{
			{"v1-include-children", http.MethodPost, "/api/v1/issues/", "/status-change"},
			{"v2-include-children", http.MethodPatch, "/api/v2/issues/", ""},
		} {
			t.Run(request.name, func(t *testing.T) {
				parent := scoped.Issue(t, apitest.BrokerTestProject, request.name+" parent", nil)
				child := scoped.Issue(t, apitest.PrivateTestProject, request.name+" child", map[string]any{"parent": parent})
				testserver.AwaitBackgroundWrites(t, scoped.Served)
				before := scoped.Written(t, parent, child)
				path := request.prefix + parent + request.suffix
				reply := scoped.Send(t, apitest.ScopedToken, request.method, path, map[string]any{"status": "done", "include_children": true})
				apitest.RequireParentStatusConflict(t, path, reply, "")
				if after := scoped.Written(t, parent, child); after != before {
					t.Errorf("refused cascade changed %s to %s", before, after)
				}
				accepted := scoped.Send(t, apitest.NamingToken, request.method, path, map[string]any{"status": "done", "include_children": true})
				apitest.RequireTaken(t, "close with the child in scope", accepted, http.StatusOK)
				if status := scoped.CascadeStatus(t, child); status != "done" {
					t.Errorf("cascade left child %s in %s, want done", child, status)
				}
			})
		}
	})
	t.Run("outage-end of a protected child", func(t *testing.T) {
		rig.Broker.Says("outage-daemon", testserver.LiveDaemonToken(agent.Jkt))
		path := "/api/v2/projects/" + apitest.BrokerTestProject + "/legion-outages"
		opened := rig.Serve(agent.Presenting(t, http.MethodPost, path, "outage-daemon", apitest.OutageJoin(3, 1, "dispatch", "start failed")))
		outage := apitest.DecodeBody[core.LegionOutageRecordForTest](t, apitest.WantStatus(t, "open the outage", opened, http.StatusOK)).Issue
		root := apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create the Legion root", rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": apitest.BrokerTestProject, "title": "A Legion root", "labels": []string{"legion"},
		}), http.StatusCreated)).Key
		apitest.WantStatus(t, "move the outage's issue under the root, in triage", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+outage,
			map[string]any{"parent": root, "status": "triage"}), http.StatusOK)
		end := func(effect int) *httptest.ResponseRecorder {
			return rig.Serve(agent.Presenting(t, http.MethodPost, path, "outage-daemon", map[string]any{"action": "end", "item": 3, "effect": effect}))
		}
		if refused := end(2); refused.Code != http.StatusForbidden || apitest.RefusalCode(refused.Body.Bytes()) != "STATUS_WRITE_NOT_PERMITTED" {
			t.Fatalf("the daemon's end of a triage child: %d %s, want 403 STATUS_WRITE_NOT_PERMITTED", refused.Code, refused.Body)
		}
		if _, ended, found, err := core.ReadOutageItemForTest(t.Context(), rig.Database.Pool, apitest.BrokerTestProject, 3); err != nil || !found || ended {
			t.Fatalf("read refused outage end: ended=%t found=%t err=%v", ended, found, err)
		}
		apitest.WantStatus(t, "move the outage's issue to todo", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+outage, map[string]any{"status": "todo"}), http.StatusOK)
		apitest.WantStatus(t, "the daemon's end of a todo child", end(3), http.StatusOK)
	})
	t.Run("outage-end", func(t *testing.T) {
		rig.Broker.Says("outage-daemon", testserver.LiveDaemonToken(agent.Jkt))
		path := "/api/v2/projects/" + apitest.BrokerTestProject + "/legion-outages"
		opened := rig.Serve(agent.Presenting(t, http.MethodPost, path, "outage-daemon", apitest.OutageJoin(1, 1, "dispatch", "start failed")))
		if opened.Code != http.StatusOK {
			t.Fatalf("open outage: %d %s", opened.Code, opened.Body.String())
		}
		parent := apitest.DecodeBody[core.LegionOutageRecordForTest](t, opened).Issue
		child := seed(t, "Outage child", "backlog", parent)
		ended := rig.Serve(agent.Presenting(t, http.MethodPost, path, "outage-daemon", map[string]any{"action": "end", "item": 1, "effect": 2}))
		apitest.RequireParentStatusConflict(t, path, ended, child)
		if _, ended, found, err := core.ReadOutageItemForTest(t.Context(), rig.Database.Pool, apitest.BrokerTestProject, 1); err != nil || !found || ended {
			t.Fatalf("read refused outage end: ended=%t found=%t err=%v", ended, found, err)
		}
	})
}
