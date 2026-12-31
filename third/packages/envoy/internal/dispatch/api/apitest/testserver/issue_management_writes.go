//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

type ManagementProject struct {
	Name    string
	Serving TestServerOptions
}

var (
	ListedProject = ManagementProject{Name: "a project the parent-status rule lists, with issue-create enforcement off",
		Serving: TestServerOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject}, IssueCreateScope: false}}
	UnlistedProject = ManagementProject{Name: "a project the parent-status rule does not list, with issue-create enforcement off",
		Serving: TestServerOptions{IssueCreateScope: false}}
	ManagementProjects = []ManagementProject{ListedProject, UnlistedProject}
)

func UnprovenArchitect(rig *LegionStatusRig) apitest.ManagementWriter {
	return apitest.ManagementWriter{Name: "an unproven session naming the architect on the shared token",
		As: apitest.LegionCredential{Send: rig.Bearer("agent-token", map[string]any{"kind": "session", "id": apitest.ChildStatusArchitect})}}
}
