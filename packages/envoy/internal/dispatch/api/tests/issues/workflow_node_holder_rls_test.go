//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestAWriteOfAnotherIssuesNodeNamesNoHiddenIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Private issue that holds the nodes", nil)
	visible := rig.Issue(t, apitest.BrokerTestProject, "Visible issue that takes the write", nil)
	seen := rig.Issue(t, apitest.BrokerTestProject, "Visible issue that holds the nodes", nil)
	daemon := func(project string) string {
		token := "node-daemon-" + project
		rig.Broker.Says(token, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, project))
		return token
	}
	records := []struct {
		name, part, code string
		body             func(project string) map[string]any
	}{
		{"plan", "plans", contracts.PlanOtherIssueCode, func(project string) map[string]any {
			return map[string]any{"actor": apitest.DaemonSessionOf(project), "generation": 1, "source": "default",
				"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer"}}}}
		}},
		{"step", "steps", contracts.StepOtherIssueCode, func(project string) map[string]any {
			return apitest.ImplementerStart(apitest.DaemonSessionOf(project))
		}},
	}
	held := map[string]string{}
	for _, record := range records {
		for project, issue := range map[string]string{apitest.PrivateTestProject: hidden, apitest.BrokerTestProject: seen} {
			id := uuid.NewString()
			held[record.name+" "+issue] = id
			apitest.RequireTaken(t, "record the "+record.name+" of "+issue, rig.Send(t, daemon(project), http.MethodPut,
				"/api/v1/issues/"+issue+"/"+record.part+"/"+id, record.body(project)), http.StatusOK)
		}
	}
	rig.MakePrivate(t)
	for _, record := range records {
		for _, version := range []string{"v1", "v2"} {
			for issue, holder := range map[string]string{hidden: core.HiddenIssueHolder, seen: seen} {
				t.Run(fmt.Sprintf("%s %s of %s", version, record.name, issue), func(t *testing.T) {
					before := rig.Written(t, hidden, visible, seen)
					id := held[record.name+" "+issue]
					response := rig.Send(t, daemon(apitest.BrokerTestProject), http.MethodPut,
						"/api/"+version+"/issues/"+visible+"/"+record.part+"/"+id, record.body(apitest.BrokerTestProject))
					code, text := testserver.RefusalOf(t, response)
					if response.Code != http.StatusConflict || version == "v1" && code != record.code || !strings.Contains(text, "is part of "+holder+",") {
						t.Errorf("the write answers %d %s, want 409 %s that says the node is part of %s", response.Code, response.Body, record.code, holder)
					}
					if strings.Contains(response.Body.String(), hidden) {
						t.Errorf("the refusal names the hidden issue %s: %s", hidden, response.Body)
					}
					if after := rig.Written(t, hidden, visible, seen); after != before {
						t.Errorf("the refused write changed %s to %s", before, after)
					}
				})
			}
		}
	}
}
