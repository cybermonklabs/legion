//go:build testhooks

package access_test

import "github.com/sjawhar/envoy/internal/dispatch/api/apitest"

var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{
	"GET /api/v2/issue-templates": "two constant templates of CORE and INFRA, in which the walk plants nothing; TestIssueTemplatesAreListedToEachCallerAsItMaySeeTheirProjects holds what each caller sees of them",
})

var _ = apitest.AppendRows(&sendsNothing, "sendsNothing", apitest.Itself, []string{
	"DELETE /api/v2/settings/new-issue",
	"GET /api/v2/issue-templates",
	"GET /api/v2/issues: cut after the route_status filter",
	"GET /api/v2/issues: the caller's pins",
	"GET /api/v2/settings/new-issue",
	"PUT /api/v2/settings/new-issue",
})
