//go:build testhooks

package workflow_test

import (
	"maps"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// v-merge: b merges on its own pull request, and its protected delivery is held after b reports a
// revision. A join that names b and another ready input starts before that delivery: Dispatch grants
// it, confirms its first launch and hands it b's reported revision and the other input's. An
// implementer that names b waits for the delivery, and the delivery starts nothing more for the join.
func TestAJoinStartsOnTheReportedRevisionOfWorkThatMergesOnItsOwn(t *testing.T) {
	t.Parallel()
	reported, other, landed := apitest.TaskWorkflowHead, apitest.LifecycleNextHead, strings.Repeat("d", 40)
	f := testserver.NewTaskSettlementFixture(t,
		map[string]any{"id": "a", "role": "implementer", "merges": false},
		map[string]any{"id": "b", "role": "implementer", "merges": true},
		map[string]any{"id": "join", "role": "joiner", "needs": []string{"a", "b"}, "merges": true},
		map[string]any{"id": "c", "role": "implementer", "needs": []string{"b"}},
		apitest.GraphTester("check-a", "a"), apitest.GraphTester("check-b", "b"),
		apitest.GraphTester("check-join", "join"), apitest.GraphTester("check-c", "c"))
	apitest.SeedExec(t, f.Database, "record the protected default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.SettlementRepo, strings.Repeat("b", 40))

	a := f.Take(t, "a", f.Team)
	producer := f.Worker(t, "session-join-input-a")
	f.ReportFor(t, a, f.ConfirmRevision(t, a, producer, other), producer,
		report.Facts{Summary: "Produced a", Commit: other, Body: "{}"})

	apitest.SeedExec(t, f.Database, "attribute b's pull request", `update pull_request_heads
		set attribution_complete = true where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
	b := f.Take(t, "b", f.Team)
	implementer := f.Worker(t, "session-join-input-b")
	binding := f.ConfirmAt(t, b, implementer, reported)
	f.ReportFor(t, b, binding, implementer, report.Facts{
		Summary: "Produced b", Commit: reported, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})

	held := f.Workflow(t)
	if got := apitest.TaskAttemptIn(t, held, b); got.Delivered || got.Report == nil || got.Report.Commit != reported {
		t.Fatalf("UNKNOWN: b is not held undelivered at its reported revision: %+v", got)
	}
	waiting := apitest.TaskSlotIn(t, held, "c")
	if waiting.Ready || waiting.Attempt != "" || waiting.ReadinessRevision <= 0 {
		t.Fatalf("UNKNOWN: c, which names b, is not waiting for b's delivery: %+v", waiting)
	}
	apitest.WantStatus(t, "refuse a take of c before b's delivery",
		f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(waiting.Key)+"/take", f.Daemon,
			apitest.TakeTaskBody(f.Team, uuid.NewString(), waiting.ReadinessRevision)), http.StatusConflict)

	if slot := apitest.TaskSlotIn(t, held, "join"); !slot.Ready {
		t.Fatalf("the join, which names a and b, did not become ready on b's reported revision before b's delivery: %+v", slot)
	}
	join := f.Take(t, "join", f.Team)
	joiner := f.Worker(t, "session-join")
	confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the join's first launch before b's delivery", f.Call(t, http.MethodPut,
		"/runs/"+join+"/launches/1"+apitest.DurableReportBind, f.Daemon, report.Binding{
			TeamRun: f.Team, Session: joiner.Token, AgentKey: joiner.Token, BindingID: uuid.NewString(),
			Repository: apitest.SettlementRepo, Revision: reported, ReadinessRevision: f.LaunchRevision(t, join),
		}), http.StatusOK))
	started := f.Workflow(t)
	handed := map[string]string{}
	for _, input := range apitest.TaskAttemptIn(t, started, join).Inputs {
		if source := apitest.TaskAttemptIn(t, started, input.Attempt); source.Report != nil {
			handed[input.Attempt] = source.Report.Commit
		}
	}
	if want := map[string]string{a: other, b: reported}; !maps.Equal(handed, want) {
		t.Fatalf("the join started on inputs at %v, want b's reported revision and a's: %v", handed, want)
	}
	joined := apitest.TaskAttemptIn(t, started, join)
	if len(joined.Inputs) != len(handed) {
		t.Fatalf("the join has duplicate or unreported inputs: %+v", joined.Inputs)
	}
	placement := confirmation.Placement
	if placement == nil || placement.Repository != apitest.SettlementRepo || placement.Revision != reported {
		t.Fatalf("the join confirmation returned placement %+v, want %s at b's reported revision %s", placement, apitest.SettlementRepo, reported)
	}
	first := joined.LatestLaunch()
	if len(joined.Launches) != 1 || first.Number != 1 || first.Session != joiner.Token ||
		first.Retired || first.EndedAt != nil || first.Placement == nil || *first.Placement != *placement {
		t.Fatalf("the join did not keep one active launch at the confirmed placement: %+v", joined.Launches)
	}
	if got := apitest.TaskAttemptIn(t, started, b); got.Delivered {
		t.Fatalf("UNKNOWN: b was delivered before the join started: %+v", got)
	}

	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, reported, f.Issue.Key, "main", landed)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	delivered := f.Workflow(t)
	if got := apitest.TaskAttemptIn(t, delivered, b); !got.Delivered {
		t.Fatalf("UNKNOWN: b's protected merge was not recorded as its delivery: %+v", got)
	}
	if slot := apitest.TaskSlotIn(t, delivered, "c"); !slot.Ready {
		t.Fatalf("UNKNOWN: c did not become ready on b's protected delivery: %+v", slot)
	}
	if slot := apitest.TaskSlotIn(t, delivered, "join"); slot.Ready || slot.Attempt != join {
		t.Fatalf("b's delivery made the join ready again or replaced its first start %s: %+v", join, slot)
	}
	retained := apitest.TaskAttemptIn(t, delivered, join)
	launch := retained.LatestLaunch()
	if len(retained.Launches) != 1 || launch.Number != first.Number || launch.Session != first.Session ||
		launch.Retired || launch.EndedAt != nil || launch.Placement == nil || *launch.Placement != *first.Placement {
		t.Fatalf("b's delivery changed the join's first launch: %+v", retained.Launches)
	}
	for _, attempt := range delivered.Attempts {
		if attempt.TaskKey == joined.TaskKey && attempt.ID != join && len(attempt.Launches) != 0 {
			t.Fatalf("b's delivery left another launch of the join in attempt %s: %+v", attempt.ID, attempt.Launches)
		}
	}
}
