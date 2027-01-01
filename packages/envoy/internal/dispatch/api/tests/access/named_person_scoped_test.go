//go:build testhooks

package access_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAWriteScopedTokenCannotNamePeopleOfAnUnreadProject(t *testing.T) {
	t.Parallel()
	f := testserver.NewNamedPersonFixture(t)
	for _, row := range []struct {
		name string
		sees []string
		want bool
	}{
		{name: "still a member", sees: []string{apitest.NamedPersonProject}, want: true},
		{name: "no longer a member"},
	} {
		t.Run(row.name, func(t *testing.T) {
			viewer := model.Viewer{Person: apitest.AccessRestricted, Restricted: true, Sees: row.sees}
			ctx := core.WithHeldViewerForTest(t.Context(), viewer)
			access.HoldListedProjectForTest(ctx, nil, viewer, apitest.NamedPersonProject)
			if held, _ := core.ViewerFromForTest(ctx); !held.Reads(apitest.NamedPersonProject) {
				t.Fatal("test did not exercise a project-scoped write allowed to reach the handler")
			}
			target := func() (string, error) { return apitest.NamedPersonProject, nil }
			got, err := issuekit.AllowedProjectLoginForTest(ctx, f.Deps.Store.Pool, apitest.AccessOwner, target)
			if row.want && (err != nil || got != apitest.AccessOwner) {
				t.Errorf("visible project owner: %q, %v; want accepted", got, err)
			}
			if !row.want && err == nil {
				t.Errorf("project scope alone confirmed the owner: %q", got)
			}
		})
	}
}
