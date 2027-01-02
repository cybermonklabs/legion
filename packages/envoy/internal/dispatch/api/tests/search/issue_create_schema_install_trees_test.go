//go:build testhooks

package search_test

import (
	"fmt"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnIssueCreateHoldsItsTreesAgainAfterAnInstallOvertakesIt(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.NearCopyVerdictOptions(t))
	keys := apitest.CreateListedIssues(t, handler, "SCHEMA", 2)
	parent, blocker := keys[0], keys[1]
	requireHeld := func(when string, want bool) {
		for name, root := range map[string]string{"parent": parent, "blocker": blocker} {
			if held := otherTransactionHolds(t, database, advisorystore.DependencyTreeLockNamespace, root); held != want {
				t.Errorf("%s, the tree of the %s is held: %t, want %t", when, name, held, want)
			}
		}
	}
	passes, steps := 0, map[int]int{}
	served.Hooks.NearCopyGateRun = func() {
		passes++
		if passes == 2 {
			requireHeld("between the two passes", false)
		}
	}
	service := deps.Docs.(*docs.Service)
	service.OnWriteStepForTest(func(*docs.Ledger) {
		steps[passes]++
		requireHeld(fmt.Sprintf("in pass %d", passes), true)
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

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnIssueCreateAnInstallOvertakesWhileItWaitsForItsTreeStoresWhatAnUndisturbedOneStores(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindDefault(t, pmdoc.BuiltSchemaVersion()+1, "note"))
	type stored struct {
		rows map[string]int64
		spec string
	}
	create := func(whileItWaits func()) (stored, int) {
		t.Helper()
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.NearCopyVerdictOptions(t))
		parent := apitest.CreateListedIssues(t, handler, "SCHEMA", 1)[0]
		before, passes := apitest.IssueCreateRowCounts(t, database), 0
		served.Hooks.NearCopyGateRun = func() { passes++ }
		held, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = held.Rollback(t.Context()) }()
		if _, err := held.Exec(t.Context(), `select pg_advisory_xact_lock($1, hashtext($2))`, advisorystore.DependencyTreeLockNamespace, parent); err != nil {
			t.Fatal(err)
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- apitest.CreateIssueRequest(t, handler, map[string]any{
				"project": "SCHEMA", "title": "Astrolabe calibration drifts after a reseat", "parent": parent,
				"spec": apitest.DuplicateSpecAstrolabe + "\n\n:::callout{#c1}\nRecord each offset.\n:::\n",
			})
		}()
		testwait.Eventually(t, "the create to wait for the tree of its parent", func() bool {
			return apitest.CountRows(t, database, `select count(*) from pg_locks where not granted and locktype = 'advisory' and classid = $1::int::oid
				and database = (select oid from pg_database where datname = current_database())`, advisorystore.DependencyTreeLockNamespace) == 1
		})
		whileItWaits()
		if err := held.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		issue := testserver.RequireAnsweredCreate(t, testwait.Receive(t, "the create to answer", answered))
		rows := apitest.IssueCreateRowCounts(t, database)
		for table := range rows {
			rows[table] -= before[table]
		}
		return stored{rows, testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)}, passes
	}
	got, passes := create(func() {
		if err := pmdoc.Install(pmdoctest.CalloutKindDefault(t, 1, "warning")); err != nil {
			t.Errorf("install while the create waits: %v", err)
		}
	})
	want, undisturbed := create(func() {})
	if passes != 2 || undisturbed != 1 {
		t.Errorf("the create that an install overtook ran %d times and the other one %d times, want twice and once", passes, undisturbed)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the create that an install overtook stored\n  %+v\nwant what an undisturbed one stores\n  %+v", got, want)
	}
}
