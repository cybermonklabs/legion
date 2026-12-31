//go:build testhooks

package github_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// If this test fails because it is brittle, delete it.
func TestTheCollaboratorsViewFromRoleHoldersEqualsTheRegistryView(t *testing.T) {
	t.Parallel()
	var golden collaboratorsParityGolden
	readGolden(t, collaboratorsParityGoldenPath, &golden)
	t.Logf("comparing with %s, recorded at %s with %s", collaboratorsParityGoldenPath, golden.BaseCommit, golden.RecordedBy)

	tabled := map[string]bool{}
	for _, c := range collaboratorsParityCases {
		tabled[c.name] = true
		want, recorded := golden.Cases[c.name]
		if !recorded {
			t.Errorf("%s holds no bodies of case %q: record the golden again at commit %s (goldenRecordCommand)", collaboratorsParityGoldenPath, c.name, goldenRecorderCommit)
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			options := testserver.TestServerOptions{}
			if c.listener != nil {
				options = c.listener.Serve(t)
			}
			handler, key := seedCollaboratorsParityCase(t, c, options)
			got := readCollaboratorsParityBodies(t, handler, key)
			for _, route := range []string{collaboratorsParityV1Route, collaboratorsParityV2Route} {
				body, recorded := want[route]
				if !recorded {
					t.Errorf("%s holds no body of %s for case %q", collaboratorsParityGoldenPath, route, c.name)
					continue
				}
				if got[route] != body {
					t.Errorf("case %q, %s: the view from role holders answered other bytes than the registry's view at %s: %s",
						c.name, route, golden.BaseCommit, apitest.BodyDifference(got[route], body))
				}
			}
		})
	}
	for name := range golden.Cases {
		if !tabled[name] {
			t.Errorf("%s holds case %q, which collaboratorsParityCases does not: a row was dropped or renamed", collaboratorsParityGoldenPath, name)
		}
	}
}
