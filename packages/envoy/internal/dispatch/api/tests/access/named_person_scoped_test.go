//go:build testhooks

package access_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestARestrictedMemberNamesNoPeopleOfAnUnreadProject(t *testing.T) {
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
			ctx := core.WithHeldViewerForTest(t.Context(), model.Viewer{Person: apitest.AccessRestricted, Restricted: true, Sees: row.sees})
			target := func() (string, error) { return apitest.NamedPersonProject, nil }
			got, err := core.AllowedProjectLoginForTest(ctx, f.Deps.Store.Pool, apitest.AccessOwner, target)
			if row.want && (err != nil || got != apitest.AccessOwner) {
				t.Errorf("visible project owner: %q, %v; want accepted", got, err)
			}
			if !row.want && err == nil {
				t.Errorf("a member who sees no such project confirmed its owner: %q", got)
			}
		})
	}
}
