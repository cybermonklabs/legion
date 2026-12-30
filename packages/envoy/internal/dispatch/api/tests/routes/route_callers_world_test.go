//go:build testhooks

package routes_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"slices"
)

var callerServers = []callerfixture.CallerServer{{}, {Hooks: true}, {IssueCreateScope: true}, {Public: true}}

func callerServerIssueCreateScopeSetting(s callerfixture.CallerServer) string {
	if s.IssueCreateScope {
		return "on"
	}
	return ""
}

func callerServerProjectsSetting(s callerfixture.CallerServer) string {
	if s.Public {
		return "public"
	}
	return ""
}

func callerServerSends(s callerfixture.CallerServer, mount callerfixture.CallerMount) bool {
	return mount.Hook == s.Hooks && (!s.IssueCreateScope || slices.Contains(callerfixture.CallerIssueCreateMounts, mount.Name()) ||
		mount.Name() == "POST /api/v2/projects/{key}/legion-outages")
}

var _ identity.PrincipalIdentity = (*callerfixture.CallerIdentity)(nil)
