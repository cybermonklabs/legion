//go:build testhooks

package issuestate_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// newCheckDefectCloseRig is newTurningCloseRig with d1 as an after_merge check, a pass of d1 after its
// failure at closeTurnLanded, and its task delivered by the merged pull request. So d1 passes, and that
// failure, whose id it returns, is a defect of the issue only while closeTurnLanded stands on main.
func newCheckDefectCloseRig(t *testing.T, project string) (turningCloseRig, string) {
	t.Helper()
	rig := newTurningCloseRigOf(t, project, ":::check{#d1 when=\"after_merge\"}\nThe merge holds the document.\n:::\n")
	apitest.WantStatus(t, "register a task plan", rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{apitest.CloseTask("work", nil)}}), http.StatusOK)
	rig.SeedAttempt(t, "work", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, apitest.CloseRepo))
	rig.Record(t, "d1", "pass", apitest.MergeCommit)
	rig.forgetsReads(t)
	var failed string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select id::text from check_results
		where check_issue_key = $1 and check_block_id = 'd1' and verdict = 'fail'`, rig.Issue).Scan(&failed); err != nil {
		t.Fatalf("read the failure of d1: %v", err)
	}
	return rig, failed
}

func TestAVerifiedCloseReadsAgainWhereALandingMakesAnOldFailureADefect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		lands         bool
	}{
		{name: "the failed commit lands after the read", project: "VCDA", lands: true},
		{name: "control: the failed commit stays off main", project: "VCDB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, failed := newCheckDefectCloseRig(t, tc.project)
			confirmations := countVerifiedCloseConfirmations(rig.CloseRig, func() {
				if tc.lands {
					apitest.WriteBranchAnswer(t, rig.Database, apitest.CloseRepo, "main", closeTurnLanded, true)
				}
			})
			answer := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
			if confirmations.Load() == 0 {
				t.Fatal("premise: the close confirmed no read, so nothing landed after one")
			}
			if !tc.lands {
				testserver.WantClosed(t, answer, core.CloseOutcomeClosedForTest)
				return
			}
			testserver.WantCloseRefused(t, answer, apicode.CloseDefectOpen, failed)
			if rig.Status(t) == "done" {
				t.Errorf("the refused close closed %s", rig.Issue)
			}
		})
	}
}

func TestAVerifiedCloseReadsAgainWhereStorageAlonePlacesAFailureAtTheMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		placed        bool
	}{
		{name: "storage learns that main holds the merge", project: "VCDF", placed: true},
		{name: "control: storage learns nothing", project: "VCDG"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, _ := newCheckDefectCloseRig(t, tc.project)
			rig.Record(t, "d1", "fail", apitest.MergeCommit)
			rig.Record(t, "d1", "pass", closeTurnLater)
			rig.forgetsReads(t)
			rig.lacksMerge.Store(true)
			var failed string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select id::text from check_results
				where check_issue_key = $1 and verdict = 'fail' and commit_sha = $2`, rig.Issue, apitest.MergeCommit).Scan(&failed); err != nil {
				t.Fatalf("read the failure at the merge: %v", err)
			}
			confirmations := countVerifiedCloseConfirmations(rig.CloseRig, func() {
				if tc.placed {
					apitest.WriteBranchAnswer(t, rig.Database, apitest.CloseRepo, "main", apitest.MergeCommit, true)
				}
			})
			answer := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
			if confirmations.Load() == 0 {
				t.Fatal("premise: the close confirmed no read, so storage learnt nothing after one")
			}
			if !tc.placed {
				testserver.WantClosed(t, answer, core.CloseOutcomeClosedForTest)
				return
			}
			testserver.WantCloseRefused(t, answer, apicode.CloseDefectOpen, failed)
			if rig.Status(t) == "done" {
				t.Errorf("the refused close closed %s", rig.Issue)
			}
		})
	}
}

func TestAVerifiedCloseReadsAgainWhereADefectIsNoneAnyMore(t *testing.T) {
	t.Parallel()
	rig, failed := newCheckDefectCloseRig(t, "VCDC")
	rig.landed.Store(true)
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseDefectOpen, failed)
	gate := storetest.NewStatementGate()
	(*api.ServerDepsForTest(rig.Served)).Store = storetest.TracedStore(t, rig.Database, gate)
	var left atomic.Bool
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "fix.fixes_defect = result.id")
	}, func(context.Context, *pgx.Conn) {
		rig.landed.Store(false)
		apitest.WriteBranchAnswer(t, rig.Database, apitest.CloseRepo, "main", closeTurnLanded, false)
		left.Store(true)
	})
	answer := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
	if !left.Load() {
		t.Fatal("premise: the close read no defects, so the failed commit left main after no read")
	}
	testserver.WantClosed(t, answer, core.CloseOutcomeClosedForTest)
}

const closeArchitect = "session-architect"

func (rig turningCloseRig) publishesArchitect(t *testing.T) {
	t.Helper()
	holders := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPut, Pattern: "/api/v2/issues/" + rig.Issue + "/role-holder-session-set"}})
	apitest.WantStatus(t, "publish the issue's architect", rig.Serve(rig.Request(t, holders, testserver.TourRequest{As: rig.Daemon,
		Body: map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: closeArchitect}}}}, "")), http.StatusOK)
}

func (rig turningCloseRig) toldOf(t *testing.T, failed string) []string {
	t.Helper()
	var targets []string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(target order by created_at), '{}') from messages
		where issue_key = $1 and strpos(body, $2) > 0`, rig.Issue, failed).Scan(&targets); err != nil {
		t.Fatalf("read the messages naming the failure %s: %v", failed, err)
	}
	return targets
}

func TestARepeatOfACheckRefusalTellsOfADefectThatItsReadFinds(t *testing.T) {
	t.Parallel()
	rig, failed := newCheckDefectCloseRig(t, "VCDH")
	rig.publishesArchitect(t)
	rig.lacksMerge.Store(true)
	request, revision := uuid.NewString(), rig.Revision(t)
	refused := rig.Close(t, rig.Daemon, request, revision)
	testserver.WantCloseRefused(t, refused, apicode.CloseCheckPending, "d1")
	if before := rig.toldOf(t, failed); len(before) != 0 {
		t.Fatalf("premise: before the repeat the failure was already sent to %v", before)
	}
	rig.lacksMerge.Store(false)
	rig.landed.Store(true)
	rig.forgetsReads(t)
	if again := rig.Close(t, rig.Daemon, request, revision); !sameCloseRecord(again, refused) {
		t.Errorf("the repeat that found a defect answered %d %s, want the first refusal %s", again.Code, again.Body, refused.Body)
	}
	if got := rig.toldOf(t, failed); !slices.Equal(got, []string{"session:" + closeArchitect}) {
		t.Errorf("after the repeat the failure %s was sent to %v, want its architect once", failed, got)
	}
	if records := rig.CloseRecords(t); records != 1 || rig.Status(t) == "done" {
		t.Errorf("the repeat left %d close records and %s %s, want the first refusal and the issue open", records, rig.Issue, rig.Status(t))
	}
}

func TestAVerifiedCloseThatTellsOfADefectAnswersThatItsRevisionMoved(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		behind        int
	}{
		{name: "at the issue's revision", project: "VCDD"},
		{name: "at an older revision", project: "VCDE", behind: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, failed := newCheckDefectCloseRig(t, tc.project)
			rig.landed.Store(true)
			rig.publishesArchitect(t)
			if before := rig.toldOf(t, failed); len(before) != 0 {
				t.Fatalf("premise: before the close the failure was already sent to %v", before)
			}
			testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)-tc.behind), apicode.CloseRevisionStale)
			for _, when := range []string{"after the close that told of it", "after a later close"} {
				if got := rig.toldOf(t, failed); !slices.Equal(got, []string{"session:" + closeArchitect}) {
					t.Fatalf("%s the failure %s was sent to %v, want its architect once", when, failed, got)
				}
				testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseDefectOpen, failed)
			}
		})
	}
}
