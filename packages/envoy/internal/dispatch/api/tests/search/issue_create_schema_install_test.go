//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func otherTransactionHolds(t *testing.T, database *store.Store, namespace int32, key string) bool {
	t.Helper()
	var free bool
	if err := database.Pool.QueryRow(t.Context(), `select pg_try_advisory_xact_lock($1, hashtext($2::text))`, namespace, key).Scan(&free); err != nil {
		t.Errorf("try the lock %d of %s: %v", namespace, key, err)
	}
	return !free
}

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnIssueCreatesDuplicateGateAndSeedRepeatTogetherAfterOneInstall(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	for _, row := range []struct {
		name     string
		install  int
		gateRuns int
	}{
		{"no install", 0, 1},
		{"unchanged install", pmdoc.BuiltSchemaVersion() + 1, 1},
		{"one move", 1, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.NearCopyVerdictOptions(t))
			apitest.CreateDuplicateTestProject(t, handler, "SCHEMA")
			gateRuns := 0
			served.Hooks.NearCopyGateRun = func() {
				gateRuns++
				if gateRuns == 2 && otherTransactionHolds(t, database, store.OwnerLockNamespace, store.ProjectOwner("SCHEMA").LockKey()) {
					t.Error("the duplicate gate's second run began while the create held its project lock")
				}
			}
			service := deps.Docs.(*docs.Service)
			service.OnWriteStepForTest(func(*docs.Ledger) {
				if gateRuns == 1 && row.install != 0 {
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, row.install)); err != nil {
						t.Errorf("install between the duplicate gate and the seed: %v", err)
					}
				}
			})
			testcleanup.Add(t, func() { service.OnWriteStepForTest(nil) })
			input := map[string]any{
				"project": "SCHEMA", "title": "Astrolabe calibration drifts after a reseat",
				"spec": apitest.DuplicateSpecAstrolabe + "\n\n:::callout{#c1}\nRecord each offset.\n:::\n",
			}
			issue := testserver.RequireAnsweredCreate(t, apitest.CreateIssueRequest(t, handler, input))
			if gateRuns != row.gateRuns {
				t.Errorf("the create ran its duplicate gate %d times, want %d", gateRuns, row.gateRuns)
			}
			if got := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); strings.Contains(got, `kind="note"`) != (row.install == 1) {
				t.Errorf("the seed stored %q, want the winning schema's callout spelling", got)
			}
			if versions := apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID); len(versions) != 1 {
				t.Errorf("the create stored %d versions, want one", len(versions))
			}
			service.OnWriteStepForTest(nil)
			before := apitest.IssueCreateRowCounts(t, database)
			gateRuns = 0
			apitest.RequireDuplicateRefusal(t, apitest.CreateIssueRequest(t, handler, input))
			after := apitest.IssueCreateRowCounts(t, database)
			before["near_copy_checks"]++
			if gateRuns != 1 || !reflect.DeepEqual(after, before) {
				t.Errorf("the first-run duplicate refusal ran %d gates and changed rows to %v, want one gate and %v", gateRuns, after, before)
			}
		})
	}
}

// An issue create that two installs overtake runs its duplicate gate and its seed a third time,
// and stores what the same create made after both installs stores on another server.
//
//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnIssueCreateTwoInstallsOvertakeStoresWhatACreateMadeAfterThemStores(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	type stored struct {
		rows     map[string]int64
		spec     string
		version  string
		versions int
		key      string
	}
	create := func(route string, installs ...pmdoc.BlockSchema) (stored, int) {
		t.Helper()
		handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.NearCopyVerdictOptions(t))
		apitest.CreateDuplicateTestProject(t, handler, "SCHEMA")
		before := apitest.IssueCreateRowCounts(t, database)
		gateRuns, checks := 0, 0
		served.Hooks.NearCopyGateRun = func() { gateRuns++ }
		service := deps.Docs.(*docs.Service)
		service.OnWriteSchemaCheckForTest(func() {
			if checks++; checks <= len(installs) {
				if err := pmdoc.Install(installs[checks-1]); err != nil {
					t.Errorf("install during seed check %d: %v", checks, err)
				}
			}
		})
		testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
		issue := testserver.RequireAnsweredCreate(t, apitest.DispatchRequest(t, handler, http.MethodPost, route, map[string]any{
			"project": "SCHEMA", "title": "Astrolabe calibration drifts after a reseat",
			"spec": apitest.DuplicateSpecAstrolabe + "\n\n:::callout{#c1}\nRecord each offset.\n:::\n",
		}, "alice"))
		rows := apitest.IssueCreateRowCounts(t, database)
		for table := range rows {
			rows[table] -= before[table]
		}
		return stored{
			rows: rows, spec: testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID),
			version:  apitest.LatestVersionText(t, database, issue.PrimaryArtifactID),
			versions: len(apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID)), key: issue.Key,
		}, gateRuns
	}
	for _, route := range []string{"/api/v1/issues", "/api/v2/issues"} {
		if err := pmdoc.Install(pmdoctest.CalloutKindDefault(t, pmdoc.BuiltSchemaVersion()+1, "note")); err != nil {
			t.Fatalf("install the schema that the create starts under: %v", err)
		}
		got, gates := create(route, pmdoctest.CalloutKindDefault(t, 1, "note"), pmdoctest.CalloutKindDefault(t, 1, "warning"))
		if gates != 3 {
			t.Errorf("POST %s that two installs overtook ran its duplicate gate %d times, want 3", route, gates)
		}
		want, undisturbed := create(route)
		if undisturbed != 1 || want.rows["issues"] != 1 || want.rows["near_copy_checks"] != 1 || want.versions != 1 || want.version != want.spec || !strings.Contains(want.version, `kind="warning"`) {
			t.Fatalf("POST %s after the installs ran %d gates and stored %+v, want one gate, issue, near-copy check and version", route, undisturbed, want)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("POST %s that two installs overtook stored\n  %+v\nwant what the create after them stores\n  %+v", route, got, want)
		}
	}
}

type countedPreparations struct {
	docs.API
	prepare func()
}

func (counted countedPreparations) PrepareSeed(ctx context.Context, markdown string) (docs.PreparedSeed, error) {
	counted.prepare()
	return counted.API.PrepareSeed(ctx, markdown)
}

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnImportThatAnInstallOvertakesPreparesItsTextAgainWithNoLock(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateTestProject(t, handler, "SCHEMA")
	service := deps.Docs.(*docs.Service)
	checks, prepared := 0, 0
	service.OnWriteSchemaCheckForTest(func() {
		if checks++; checks == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Errorf("install during the import's check: %v", err)
			}
		}
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
	serving := api.ServerDepsForTest(served)
	serving.Docs = countedPreparations{API: serving.Docs, prepare: func() {
		prepared++
		if otherTransactionHolds(t, database, store.OwnerLockNamespace, store.ProjectOwner("SCHEMA").LockKey()) {
			t.Errorf("preparation %d of the import's text began while the create held its project lock", prepared)
		}
	}}
	issue := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
		"external": "owner/repo#41", "project": "SCHEMA", "title": "An import", "spec": ":::callout{#c1}\nRecord each offset.\n:::\n",
	}))
	if prepared != 2 {
		t.Errorf("the import prepared its text %d times, want once under each schema", prepared)
	}
	if got := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID); !strings.Contains(got, `kind="note"`) {
		t.Errorf("the import stored %q, want the spelling of the installed schema", got)
	}
	if versions := apitest.DocumentVersions(t, handler, issue.PrimaryArtifactID); len(versions) != 1 {
		t.Errorf("the import stored %d versions, want one", len(versions))
	}
}

// Once its client has gone, an issue create that an install overtakes ends with its request's
// context error, runs no further duplicate gate and stores nothing.
//
//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnOvertakenIssueCreateEndsWithItsClient(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.NearCopyVerdictOptions(t))
	apitest.CreateDuplicateTestProject(t, handler, "SCHEMA")
	before := apitest.IssueCreateRowCounts(t, database)
	gateRuns, checks := 0, 0
	served.Hooks.NearCopyGateRun = func() { gateRuns++ }
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	service := deps.Docs.(*docs.Service)
	service.OnWriteSchemaCheckForTest(func() {
		if checks++; checks == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Errorf("install during the seed's check: %v", err)
			}
			leave()
		}
	})
	testcleanup.Add(t, func() { service.OnWriteSchemaCheckForTest(nil) })
	logged := apitest.CaptureDebugLog(t)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "SCHEMA", "title": "Astrolabe calibration drifts after a reseat",
		"spec": apitest.DuplicateSpecAstrolabe + "\n\n:::callout{#c1}\nRecord each offset.\n:::\n",
	}, "alice").WithContext(ctx))
	if lines := apitest.RouteLines(t, logged, http.MethodPost, "/api/v1/issues"); !apitest.OneLineReads(lines, accesslog.StatusClientClosed) {
		t.Errorf("request lines %q, want one with status %d, which the request's own context error alone gives", lines, accesslog.StatusClientClosed)
	}
	if response.Code < http.StatusBadRequest || gateRuns != 1 || checks != 1 {
		t.Errorf("the create whose client left answered %d after %d gates and %d seed checks, want a refusal after one of each", response.Code, gateRuns, checks)
	}
	if after := apitest.IssueCreateRowCounts(t, database); !reflect.DeepEqual(after, before) {
		t.Errorf("the create whose client left changed issues, events or related rows from %v to %v", before, after)
	}
}

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnIssueCreateGoesInUncheckedWhenItsRepeatedDuplicateGateRunsPastItsBound(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	fake, trace, bound := clocktest.New(apitest.FakeClockEpoch), &apitest.StatementTrace{}, apitest.NearCopyVerdictBound(t)
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Clock: fake, DuplicateBound: bound, Tracer: trace})
	apitest.CreateDuplicateTestProject(t, handler, "SCHEMA")
	apitest.DrainSearchItems(t, context.Background(), database)
	gateRuns := 0
	var held pgx.Tx
	served.Hooks.NearCopyGateRun = func() {
		gateRuns++
		if gateRuns != 2 {
			return
		}
		tx, err := database.Pool.Begin(context.Background())
		if err != nil {
			t.Errorf("begin the lock transaction: %v", err)
			return
		}
		held = tx
		if _, err := tx.Exec(context.Background(), "lock table search_items in access exclusive mode"); err != nil {
			t.Errorf("lock search_items: %v", err)
		}
	}
	service := deps.Docs.(*docs.Service)
	service.OnWriteStepForTest(func(*docs.Ledger) {
		if gateRuns == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Errorf("install between the duplicate gate and the seed: %v", err)
			}
		}
	})
	testcleanup.Add(t, func() {
		service.OnWriteStepForTest(nil)
		if held != nil {
			_ = held.Rollback(context.Background())
		}
	})
	mark := len(trace.Recorded())
	answered := apitest.CreateIssueOnTheSide(t, handler, map[string]any{
		"project": "SCHEMA", "title": "Astrolabe calibration drifts after a reseat",
		"spec": apitest.DuplicateSpecAstrolabe + "\n\n:::callout{#c1}\nRecord each offset.\n:::\n",
	})
	ctx := testwait.Context(t)
	reader := testwait.Until(t, "the repeated gate's term count to wait for search_items", func() (int, bool) {
		pid := gateTermReadWaiting(t, ctx, database)
		return pid, pid != 0
	})
	fake.Set(fake.Now().Add(bound))
	testwait.Until(t, "the repeated gate's term count to end at its bound", func() (string, bool) {
		ended := slices.ContainsFunc(trace.Recorded()[mark:], func(event apitest.StatementTraceEvent) bool {
			return event.Ended && event.Err != nil && int(event.Pid) == reader && event.Sql == searchkit.RelatedTermSetSQLForTest
		})
		return fmt.Sprintf("the term count on backend %d has ended with an error: %t", reader, ended), ended
	})
	if err := held.Rollback(context.Background()); err != nil {
		t.Fatalf("release search_items: %v", err)
	}
	response := testwait.Receive(t, "the create's answer after its repeated gate's bound", answered)
	created := apitest.RequireCreatedIssue(t, response)
	if gateRuns != 2 {
		t.Errorf("the create ran its duplicate gate %d times, want 2", gateRuns)
	}
	if check, want := testserver.CreatedSuggestions(t, response).NearCopyCheck, graphkit.NearCopyCheckNotMadeForTest(bound); check != want {
		t.Errorf("near_copy_check = %q, want %q", check, want)
	}
	page := nearCopyChecksOf(t, handler, "SCHEMA", nil)
	if len(page.Items) != 1 {
		t.Fatalf("rows = %+v, want the one create's", page.Items)
	}
	if row := page.Items[0]; row.Outcome != graphkit.NearCopyNotMade || core.Deref(row.Reason) != graphkit.NearCopyNotMadeBound ||
		core.Deref(row.Issue) != created.Key || core.Deref(row.ReadStage) != graphkit.NearCopyStageTerms {
		t.Errorf("row = %+v (reason %q, read_stage %q), want %s not made, bound, at %q",
			row, core.Deref(row.Reason), core.Deref(row.ReadStage), created.Key, graphkit.NearCopyStageTerms)
	}
	if versions := apitest.DocumentVersions(t, handler, created.PrimaryArtifactID); len(versions) != 1 {
		t.Errorf("the create stored %d versions, want one", len(versions))
	}
}

//nolint:paralleltest // It installs block schemas for the whole process (pmdoctest.UseBlockSchema).
func TestAnIssueCreatesRepeatedDuplicateGateRefusesOrRecordsItsExistingFallback(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	for _, unrecorded := range []bool{false, true} {
		t.Run(map[bool]string{false: "refused", true: "unrecorded refusal"}[unrecorded], func(t *testing.T) {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.NearCopyVerdictOptions(t))
			apitest.CreateDuplicateTestProject(t, handler, "TEST")
			const title = "Astrolabe calibration drifts after a reseat"
			input := map[string]any{"project": "TEST", "title": title, "spec": apitest.DuplicateSpecAstrolabe}
			original := testserver.RequireAnsweredCreate(t, apitest.CreateIssueRequest(t, handler, input))
			if _, err := database.Pool.Exec(t.Context(), `update issues set status = 'done' where key = $1`, original.Key); err != nil {
				t.Fatal(err)
			}
			const rowID = "6f1e2d3c-4b5a-4978-8a1b-2c3d4e5f6a7b"
			if unrecorded {
				putUnseenRefusal(t, database, rowID, title)
				(*api.ServerNearCopyRowIDForTest(served)) = func() string { return rowID }
			}
			before := apitest.IssueCreateRowCounts(t, database)
			gateRuns, installed := 0, false
			served.Hooks.NearCopyGateRun = func() { gateRuns++ }
			service := deps.Docs.(*docs.Service)
			service.OnWriteStepForTest(func(*docs.Ledger) {
				if installed {
					return
				}
				installed = true
				if _, err := database.Pool.Exec(t.Context(), `update issues set status = 'triage' where key = $1`, original.Key); err != nil {
					t.Errorf("reopen the duplicate before the repeated gate: %v", err)
				}
				if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
					t.Errorf("install before the seed: %v", err)
				}
			})
			testcleanup.Add(t, func() { service.OnWriteStepForTest(nil) })
			response := apitest.CreateIssueRequest(t, handler, input)
			if !installed || gateRuns != 2 {
				t.Fatalf("the repeated duplicate judgment installed %t and ran %d gates, want an install and two gates", installed, gateRuns)
			}
			if unrecorded {
				created := apitest.RequireCreatedIssue(t, response)
				if check := testserver.CreatedSuggestions(t, response).NearCopyCheck; check != graphkit.NearCopyCheckUnrecorded(model.DuplicateCandidate{Key: original.Key, Title: title}) {
					t.Errorf("the repeated gate's unrecorded refusal answered %q, want the existing unrecorded-refusal advice", check)
				}
				if count := apitest.CountRows(t, database, `select count(*) from issues where project_key = 'TEST'`); count != 2 {
					t.Errorf("the unrecorded refusal left %d issues, want the original and %s", count, created.Key)
				}
				var outcome string
				var reason, issue, spec, stage *string
				var timed bool
				if err := database.Pool.QueryRow(t.Context(), `
					select outcome, reason, issue_key, spec, read_ms is not null, read_stage from near_copy_checks where id = $1::uuid
				`, rowID).Scan(&outcome, &reason, &issue, &spec, &timed, &stage); err != nil {
					t.Fatalf("read the repeated gate's replacement record: %v", err)
				}
				if outcome != graphkit.NearCopyNotMade || core.Deref(reason) != graphkit.NearCopyNotMadeUnrecorded || core.Deref(issue) != created.Key || spec != nil {
					t.Errorf("the repeated gate's replacement record = %s, %q, %q, spec %v; want not_made/unrecorded for %s and no spec",
						outcome, core.Deref(reason), core.Deref(issue), spec, created.Key)
				}
				if !timed || core.Deref(stage) != graphkit.NearCopyStageScore {
					t.Errorf("the replacement record holds a read time: %t, and read_stage %q; want those of the repeated gate", timed, core.Deref(stage))
				}
				if versions := apitest.DocumentVersions(t, handler, created.PrimaryArtifactID); len(versions) != 1 {
					t.Errorf("the fallback create stored %d versions, want one", len(versions))
				}
				return
			}
			refused := apitest.RequireDuplicateRefusal(t, response)
			if len(refused.Candidates) != 1 || refused.Candidates[0].Key != original.Key {
				t.Errorf("the repeated gate refused %+v, want %s", refused.Candidates, original.Key)
			}
			before["near_copy_checks"]++
			if after := apitest.IssueCreateRowCounts(t, database); !reflect.DeepEqual(after, before) {
				t.Errorf("the repeated duplicate refusal changed creation rows to %v, want %v", after, before)
			}
		})
	}
}
