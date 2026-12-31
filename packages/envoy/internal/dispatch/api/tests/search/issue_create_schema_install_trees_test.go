//go:build testhooks

package search_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnIssueCreateHoldsItsTreesAgainAfterAnInstallOvertakesIt(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.NearCopyVerdictOptions(t))
	keys := apitest.CreateListedIssues(t, handler, "SCHEMA", 2)
	parent, blocker := keys[0], keys[1]
	requireHeld := func(when string, want bool) {
		for name, root := range map[string]string{"parent": parent, "blocker": blocker} {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Errorf("begin the competing tree lock: %v", err)
				return
			}
			var free bool
			err = tx.QueryRow(t.Context(), `select pg_try_advisory_xact_lock($1, hashtext($2))`,
				advisorystore.DependencyTreeLockNamespace, root).Scan(&free)
			_ = tx.Rollback(t.Context())
			if err != nil || free == want {
				t.Errorf("%s, the tree of the %s is held: %t, want %t (%v)", when, name, !free, want, err)
			}
		}
	}
	passes, steps := 0, map[int]int{}
	served.NearCopyGateRun = func() {
		passes++
		if passes == 2 {
			requireHeld("between the two passes", false)
		}
	}
	service := deps.Docs.(*docs.Service)
	service.OnWriteStepForTest(func(*docs.Ledger) {
		steps[passes]++
		requireHeld([]string{"", "in the first pass", "in the second pass"}[passes], true)
		if passes == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Errorf("install before the seed: %v", err)
			}
		}
	})
	testcleanup.Add(t, func() { service.OnWriteStepForTest(nil) })
	created := testserver.RequireAnsweredCreate(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"project": "SCHEMA", "title": "Astrolabe calibration drifts after a reseat", "spec": apitest.DuplicateSpecAstrolabe,
		"parent": parent, "blocked_by": []string{blocker},
	}))
	if passes != 2 || steps[1] == 0 || steps[2] == 0 {
		t.Errorf("the create made %d passes with the seed steps %v, want two passes that each reach the seed", passes, steps)
	}
	if linked := apitest.CountRows(t, database, `
		select count(*) from issues i join issue_links l on l.issue_key = i.key and l.kind = 'blocked_by'
		where i.key = $1 and i.parent_key = $2 and l.target_key = $3
	`, created.Key, parent, blocker); linked != 1 {
		t.Errorf("%s has its parent %s and its blocker %s %d times, want once", created.Key, parent, blocker, linked)
	}
}
