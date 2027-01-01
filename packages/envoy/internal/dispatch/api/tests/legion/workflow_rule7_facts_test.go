//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestWorkflowSnapshotReadsIssueStatusLabelsRankAndActiveBlockers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	key := rig.Issue.Key
	rig.WritePlan(t, rig.Issue, uuid.NewString(), apitest.TourDefaultPlan())
	blocker := testserver.NewRule7Issue(t, rig, "Actual blocker")
	testserver.WriteRule7Issue(t, rig, blocker, map[string]any{"status": "todo"})
	testserver.WriteRule7Issue(t, rig, key, map[string]any{"status": "todo", "labels": []string{"legion", "triage"}, "rank": map[string]string{"before": blocker}})
	first := testserver.ReadRule7(t, rig, key)
	if first.Status != "todo" || first.Labeled == nil || !*first.Labeled || first.Admission == nil || !first.Admission.Eligible || first.Admission.Rank == nil || *first.Admission.Rank == "" || first.Admission.BlockedBy == nil {
		t.Fatalf("the admitted issue's snapshot lacks the live status, label, rank or eligibility: %+v / %+v", first, first.Admission)
	}

	testserver.WriteRule7Issue(t, rig, key, map[string]any{"rank": map[string]string{"after": blocker}, "blocked_by": []string{blocker}})
	blocked := testserver.ReadRule7(t, rig, key)
	var rank string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select rank from issues where key = $1`, key).Scan(&rank); err != nil {
		t.Fatal(err)
	}
	if rank == *first.Admission.Rank || blocked.Admission == nil || blocked.Admission.Eligible || blocked.Admission.Rank == nil || *blocked.Admission.Rank != rank || !slices.Equal(blocked.Admission.BlockedBy, []string{blocker}) {
		t.Fatalf("the committed rank %q and open blocker %s did not reach the snapshot: %+v", rank, blocker, blocked.Admission)
	}

	testserver.WriteRule7Issue(t, rig, blocker, map[string]any{"status": "done"})
	unblocked := testserver.ReadRule7(t, rig, key)
	if unblocked.Admission == nil || !unblocked.Admission.Eligible || unblocked.Admission.BlockedBy == nil || len(unblocked.Admission.BlockedBy) != 0 {
		t.Fatalf("the satisfied blocker still prevents admission: %+v", unblocked.Admission)
	}
	testserver.WriteRule7Issue(t, rig, key, map[string]any{"labels": []string{"triage"}})
	unlabeled := testserver.ReadRule7(t, rig, key)
	if unlabeled.Labeled == nil || *unlabeled.Labeled || unlabeled.Admission == nil || unlabeled.Admission.Eligible {
		t.Fatalf("removing the Legion label did not suspend eligibility: %+v / %+v", unlabeled, unlabeled.Admission)
	}
	testserver.WriteRule7Issue(t, rig, key, map[string]any{"status": "backlog", "labels": []string{"Legion"}})
	backlog := testserver.ReadRule7(t, rig, key)
	if backlog.Status != "backlog" || backlog.Labeled == nil || !*backlog.Labeled || backlog.Admission == nil || backlog.Admission.Eligible {
		t.Fatalf("the backlog snapshot does not show the committed status and label: %+v / %+v", backlog, backlog.Admission)
	}
}

func TestTaskAdmissionRequiresVerifiedCloseWhenNothingWasDelivered(t *testing.T) {
	dependency := testserver.NewCloseRig(t, "WAC")
	blocker := dependency.Issue
	rig := testserver.TaskWorkflowRig{RouteTour: dependency.RouteTour, Issue: apitest.TourIssue{Key: blocker}, Daemon: dependency.Daemon}
	key := testserver.NewRule7Issue(t, rig, "Waiter for a verified close")
	waiter := rig
	waiter.Issue.Key = key
	waiter.SetPlan(t, map[string]any{"id": "plan", "role": "planner"})
	testserver.WriteRule7Issue(t, rig, key, map[string]any{"status": "todo", "labels": []string{"legion"}, "blocked_by": []string{blocker}})
	testserver.WriteRule7Issue(t, rig, blocker, map[string]any{"status": "done"})
	checkAdmission := func() *httptest.ResponseRecorder {
		t.Helper()
		revision := apitest.ReadMarkedIssueState(t, rig.Database, key).LastSeq
		return waiter.Call(t, http.MethodPatch, "", rig.Daemon, map[string]any{
			"status": "in_progress", "expected_sequence": revision, "check_admission": true,
		})
	}
	refused := checkAdmission()
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), "ISSUE_CHANGED") {
		t.Errorf("checked admission after plain done = %d %s, want 409 ISSUE_CHANGED", refused.Code, refused.Body)
	}
	if got := testserver.ReadRule7(t, rig, key); got.Status != "todo" || got.Admission == nil ||
		got.Admission.Eligible || !slices.Equal(got.Admission.BlockedBy, []string{blocker}) ||
		!slices.Equal(got.Admission.ClosedWithoutDelivery, []string{blocker}) {
		t.Fatalf("workflow after plain done = %s / %+v, want todo and waiting on %s", got.Status, got.Admission, blocker)
	}
	assertPlanner := func(want bool) {
		t.Helper()
		for _, slot := range waiter.Snapshot(t).Tasks {
			if slot.ID == "plan" {
				if slot.Ready != want {
					t.Fatalf("planner ready = %t, want %t: %+v", slot.Ready, want, slot)
				}
				return
			}
		}
		t.Fatal("workflow has no planner task")
	}
	assertPlanner(false)

	testserver.WriteRule7Issue(t, rig, blocker, map[string]any{"status": "in_progress"})
	apitest.PublishGatedSteps(t, rig.Handler, dependency.Project, []string{model.GatedStepCriteria})
	dependency.ApproveVerification(t, apitest.CloseDocumentCheck)
	dependency.Record(t, "d1", "pass", apitest.MergeCommit)
	dependency.PassStands(t, "d1", model.PassStandsYes)
	testserver.WantClosed(t, dependency.Close(t, rig.Daemon, uuid.NewString(), dependency.Revision(t)), core.CloseOutcomeClosedForTest)
	if got := testserver.ReadRule7(t, rig, key); got.Admission == nil || !got.Admission.Eligible || len(got.Admission.BlockedBy) != 0 {
		t.Fatalf("workflow after verified close = %+v, want eligible and no blockers", got.Admission)
	}
	apitest.WantStatus(t, "admit after verified close", checkAdmission(), http.StatusOK)
	assertPlanner(true)
}

func TestAdmissionCheckReadsBothBlockersFromOneSnapshot(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	key := rig.Issue.Key
	blockers := []string{testserver.NewRule7Issue(t, rig, "Initially closed"), testserver.NewRule7Issue(t, rig, "Initially open")}
	slices.Sort(blockers)
	first, second := blockers[0], blockers[1]
	testserver.WriteRule7Issue(t, rig, first, map[string]any{"status": "done"})
	apitest.SeedVerifiedCloseMark(t, rig.Database, first)
	testserver.WriteRule7Issue(t, rig, second, map[string]any{"status": "done"})
	apitest.SeedVerifiedCloseMark(t, rig.Database, second)
	testserver.WriteRule7Issue(t, rig, key, map[string]any{"status": "todo", "labels": []string{"legion"}, "blocked_by": blockers})
	before := testserver.ReadRule7(t, rig, key)
	if before.Admission == nil || !before.Admission.Eligible {
		t.Fatalf("fixture must begin eligible with both dependencies closed: %+v", before.Admission)
	}
	// Each blocker write moves the candidate's eligibility, so Dispatch appends an
	// issue.eligibility_changed notice to the candidate, which takes its next revision (R68,
	// events.IssueEligibilityNotices). Each checked write names the revision after the newest one,
	// so the admission check, not the revision, answers it.
	readSequence := func() int64 {
		t.Helper()
		var sequence int64
		if err := rig.Database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, key).Scan(&sequence); err != nil {
			t.Fatal(err)
		}
		return sequence
	}
	testserver.WriteRule7Issue(t, rig, second, map[string]any{"status": "in_progress"})
	if got := testserver.ReadRule7(t, rig, key); !slices.Equal(got.Admission.BlockedBy, []string{second}) {
		t.Fatalf("first blocker must remain closed and second must be open: %+v", got.Admission)
	}
	sequence := readSequence()
	var switched bool
	var switchErr error
	hook := func(query pgx.TraceQueryStartData) {
		if switched || !strings.Contains(query.SQL, "select issue_unmet_blockers(") ||
			len(query.Args) != 1 || query.Args[0] != key {
			return
		}
		switched = true
		_, switchErr = rig.Database.Pool.Exec(t.Context(), `
			update issues set status = case when key = $1 then 'in_progress' else 'done' end,
				closed_at = case when key = $1 then null else now() end
			where key in ($1, $2)`, first, second)
	}
	req := rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPatch, Pattern: "/api/v1/issues/" + key}}),
		testserver.TourRequest{As: rig.Daemon, Body: map[string]any{"expected_sequence": sequence, "check_admission": true}}, "")
	response := rig.Serve(req.WithContext(context.WithValue(req.Context(), apitest.StatementCounterHookKey{}, hook)))
	if !switched || switchErr != nil {
		t.Fatalf("the blocker exchange did not commit before the eligibility statement: %v (%v)", switched, switchErr)
	}
	if got := testserver.ReadRule7(t, rig, key); !slices.Equal(got.Admission.BlockedBy, []string{first}) {
		t.Fatalf("first blocker must now be open and second closed: %+v", got.Admission)
	}
	apitest.WantStatus(t, "refuse admission from a mixture of blocker states", response, http.StatusConflict)
	testserver.WriteRule7Issue(t, rig, first, map[string]any{"status": "done"})
	apitest.SeedVerifiedCloseMark(t, rig.Database, first)
	sequence = readSequence()
	apitest.WantStatus(t, "confirm admission after both blockers close",
		rig.Serve(rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPatch, Pattern: "/api/v1/issues/" + key}}),
			testserver.TourRequest{As: rig.Daemon, Body: map[string]any{"expected_sequence": sequence, "check_admission": true}}, "")),
		http.StatusOK)
}

func TestACheckedAdmissionIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	key, blocker := rig.Issue.Key, testserver.NewRule7Issue(t, rig, "Open, then closed")
	daemon := rig.Class("the project's daemon", rig.Daemon)
	testserver.WriteRule7Issue(t, rig, key, map[string]any{"status": "todo", "labels": []string{"legion"}, "blocked_by": []string{blocker}})
	contract, route := testserver.NewTourContract(t), rig.RequireMounted(t, http.MethodPatch, "/issues/{key}")
	judged := func(state string, want apitest.MatrixWant) {
		t.Helper()
		var sequence int64
		if err := rig.Database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, key).Scan(&sequence); err != nil {
			t.Fatal(err)
		}
		body := map[string]any{"expected_sequence": sequence, "check_admission": true}
		step, call := rig.JudgedStep(t, daemon, "PATCH /api/v2/issues/{key}", key, body)
		if step.Verdict != want.Verdict || step.Code != want.Code {
			t.Errorf("%s: the step is %+v, want %s; its call answered %d %s", state, step, want, call.Status, call.Body)
		}
		apitest.RequireStepAsCall(t, state, step, call, want)
		answer := apitest.WantStatus(t, state+", sent again", rig.Serve(daemon.Request(t, http.MethodPatch, "/api/v2/issues/"+key, body)), call.Status)
		contract.HoldStatusOrDefault(t, route, answer)
		if want.Verdict != "denied" {
			return
		}
		if refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, answer); refusal.Code != want.Code || refusal.Error != step.Message {
			t.Errorf("%s: the call was refused %+v, want %s with the step's words %q", state, refusal, want.Code, step.Message)
		}
	}
	judged("an issue whose blocker is open", apitest.WantDenied("ISSUE_CHANGED"))
	testserver.WriteRule7Issue(t, rig, blocker, map[string]any{"status": "done"})
	apitest.SeedVerifiedCloseMark(t, rig.Database, blocker)
	judged("an issue whose blocker is closed", apitest.WantAllowed())
}

func TestCheckedAdmissionStatusWriteRefusesAReopenedBlockerAndReplaysItsReceipt(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			checkAdmissionStatusReplay(t, version)
		})
	}
}

// checkAdmissionStatusReplay is no test helper, so that a failure names the line of its own step.
func checkAdmissionStatusReplay(t *testing.T, version string) {
	dependency := testserver.NewCloseRig(t, "KADR")
	blocker := dependency.Issue
	rig := testserver.TaskWorkflowRig{RouteTour: dependency.RouteTour, Issue: apitest.TourIssue{Key: blocker}, Daemon: dependency.Daemon}
	key := testserver.NewRule7Issue(t, rig, "Waiter for the verified dependency")
	apitest.PublishGatedSteps(t, rig.Handler, dependency.Project, []string{model.GatedStepCriteria})
	dependency.ApproveVerification(t, apitest.CloseDocumentCheck)
	dependency.Record(t, "d1", "pass", apitest.MergeCommit)
	dependency.PassStands(t, "d1", model.PassStandsYes)
	closeBlocker := func() {
		t.Helper()
		testserver.WantClosed(t, dependency.Close(t, rig.Daemon, uuid.NewString(), dependency.Revision(t)), core.CloseOutcomeClosedForTest)
	}
	closeBlocker()
	testserver.WriteRule7Issue(t, rig, key, map[string]any{"status": "todo", "labels": []string{"legion"}, "blocked_by": []string{blocker}})
	readRevision := func() int64 {
		t.Helper()
		var sequence int64
		if err := rig.Database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, key).Scan(&sequence); err != nil {
			t.Fatal(err)
		}
		return sequence
	}
	sequence := readRevision()
	sendAt := func(caller testserver.TourCaller, at int64, status, requestKey string) *httptest.ResponseRecorder {
		t.Helper()
		input := map[string]any{"expected_sequence": at, "check_admission": true}
		if status != "" {
			input["status"] = status
		}
		req := rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPatch, Pattern: "/api/" + version + "/issues/" + key}}),
			testserver.TourRequest{As: caller, Body: input}, "")
		if requestKey != "" {
			req.Header.Set(contracts.IdempotencyKeyHeader, requestKey)
		}
		return rig.Serve(req)
	}
	sendAs := func(caller testserver.TourCaller, status, requestKey string) *httptest.ResponseRecorder {
		t.Helper()
		return sendAt(caller, sequence, status, requestKey)
	}
	send := func(status, requestKey string) *httptest.ResponseRecorder {
		return sendAs(rig.Daemon, status, requestKey)
	}
	apitest.WantStatus(t, "check the original eligible revision", send("", ""), http.StatusOK)
	// A dependency change changes the candidate's eligibility without a status change, and Dispatch
	// tells the candidate's daemon by one eligibility notice on the candidate (R68). The notice is
	// the candidate's new revision, which the daemon reads again and checks admission at
	// (dispatch.HTTPClient.CheckIssueAdmission). Each write below goes at the current revision, so
	// its refusal is the admission check's, not the revision fence's.
	reopened := apitest.EventHead(t, rig.Database)
	testserver.WriteRule7Issue(t, rig, blocker, map[string]any{"status": "in_progress"})
	sequence = requireAdmissionNotice(t, rig, key, reopened, blocker)
	refused := apitest.WantStatus(t, "write admission status with an open dependency", send("in_progress", uuid.NewString()), http.StatusConflict)
	if got := testserver.ReadRule7(t, rig, key); got.Status != "todo" || got.Admission == nil || got.Admission.Eligible || !strings.Contains(refused.Body.String(), "ISSUE_CHANGED") {
		t.Fatalf("the refused status or eligibility changed: %+v, %s", got, refused.Body.String())
	}
	if !strings.Contains(refused.Body.String(), "no longer qualifies for admission") || readRevision() != sequence {
		t.Fatalf("the write at the current revision %d was refused with %s, want the admission check's refusal and no new revision",
			sequence, refused.Body.String())
	}
	closed := apitest.EventHead(t, rig.Database)
	closeBlocker()
	sequence = requireAdmissionNotice(t, rig, key, closed)
	requestKey := uuid.NewString()
	accepted := apitest.WantStatus(t, "write admission status with a satisfied dependency", send("in_progress", requestKey), http.StatusOK)
	receipt := accepted.Body.String()
	answer := apitest.DecodeBody[struct {
		AdmissionChecked bool   `json:"admission_checked"`
		Status           string `json:"status"`
		LastSeq          int64  `json:"last_seq"`
	}](t, accepted)
	if !answer.AdmissionChecked || answer.Status != "in_progress" || answer.LastSeq <= sequence {
		t.Fatalf("checked admission wrote %+v, want in_progress beyond revision %d", answer, sequence)
	}
	apitest.WantStatus(t, "a same-login person cannot replay a daemon admission receipt",
		sendAs(testserver.TourPerson("alice"), "in_progress", requestKey), http.StatusForbidden)
	// The dependency reopens after the grant committed. Its eligibility notice on the admitted issue
	// (R68) moves the issue past the receipt's revision, and the grant stays committed. A retry of
	// the granting request after a lost reply is no fresh decision: it gets the stored receipt byte
	// for byte, whatever the issue's revision now is, and writes nothing (R52, requestKeyExpired).
	reopenedAfterGrant := apitest.EventHead(t, rig.Database)
	testserver.WriteRule7Issue(t, rig, blocker, map[string]any{"status": "in_progress"})
	current := requireAdmissionNotice(t, rig, key, reopenedAfterGrant, blocker)
	if current <= answer.LastSeq {
		t.Fatalf("the reopened dependency left %s at revision %d, want past the receipt's revision %d", key, current, answer.LastSeq)
	}
	requireReceipt := func(what string, response *httptest.ResponseRecorder) {
		t.Helper()
		got := apitest.DecodeBody[struct {
			Key              string `json:"key"`
			AdmissionChecked bool   `json:"admission_checked"`
			Status           string `json:"status"`
			LastSeq          int64  `json:"last_seq"`
		}](t, response)
		echoed := response.Header().Get(contracts.IdempotencyKeyHeader)
		if !apitest.Replayed(response) || response.Body.String() != receipt || echoed != requestKey ||
			got.Key != key || !got.AdmissionChecked || got.Status != "in_progress" || got.LastSeq != answer.LastSeq {
			t.Fatalf("%s gave %s (replayed=%t, key %q), want the original grant of %s under %s at revision %d byte for byte: %s",
				what, response.Body.String(), apitest.Replayed(response), echoed, key, requestKey, answer.LastSeq, receipt)
		}
		if got := readRevision(); got != current {
			t.Fatalf("%s moved %s to revision %d, want it still at %d", what, key, got, current)
		}
	}
	retry := apitest.WantStatus(t, "replay the committed admission status after its dependency reopened", send("in_progress", requestKey), http.StatusOK)
	requireReceipt("status replay after the dependency reopened", retry)
	// A changed request gets no credit from the stored grant. Under the granted key it is refused as
	// reused, and under a new key it is a fresh decision on current facts, which the reopened
	// dependency refuses. Neither writes, and the issue keeps its committed grant.
	changed := apitest.WantStatus(t, "refuse a changed request under the granted key", sendAt(rig.Daemon, current, "in_progress", requestKey), http.StatusUnprocessableEntity)
	fresh := apitest.WantStatus(t, "refuse a fresh admission while the dependency is open", sendAt(rig.Daemon, current, "in_progress", uuid.NewString()), http.StatusConflict)
	if apitest.Replayed(changed) || !strings.Contains(changed.Body.String(), contracts.IdempotencyKeyReused) ||
		apitest.Replayed(fresh) || !strings.Contains(fresh.Body.String(), "no longer qualifies for admission") {
		t.Fatalf("a changed request answered %s and a fresh one %s, want the key refused as reused and admission refused on current facts",
			changed.Body.String(), fresh.Body.String())
	}
	if got := testserver.ReadRule7(t, rig, key); got.Status != "in_progress" || readRevision() != current {
		t.Fatalf("the refused requests left %s %+v at revision %d, want in_progress at %d", key, got, readRevision(), current)
	}
	if tag, err := rig.Database.Pool.Exec(t.Context(), `update request_keys set status = null,
		headers = null, response = null, leased_at = null
		where idempotency_key = $1 and committed_at is not null`, requestKey); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("model the commit without its outer answer: %v (%v)", tag, err)
	}
	recovered := apitest.WantStatus(t, "recover the checked reply after Dispatch committed without storing its answer", send("in_progress", requestKey), http.StatusOK)
	requireReceipt("commit recovery", recovered)
	apitest.WantStatus(t, "a same-login person cannot recover a daemon admission receipt",
		sendAs(testserver.TourPerson("alice"), "in_progress", requestKey), http.StatusForbidden)
	if _, err := rig.Database.Pool.Exec(t.Context(), `update request_keys set created_at = now() - interval '48 hours'
		where idempotency_key = $1`, requestKey); err != nil {
		t.Fatal(err)
	}
	if err := platform.SweepRequestKeysForTest(t.Context(), rig.Database.Pool); err != nil {
		t.Fatal(err)
	}
	late := apitest.WantStatus(t, "recover the current checked reply after the ordinary key lifetime", send("in_progress", requestKey), http.StatusOK)
	requireReceipt("long restart recovery", late)
	testserver.WriteRule7Issue(t, rig, key, map[string]any{"status": "backlog"})
	if err := platform.SweepRequestKeysForTest(t.Context(), rig.Database.Pool); err != nil {
		t.Fatal(err)
	}
	var kept bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (
		select 1 from request_keys where idempotency_key = $1)`, requestKey).Scan(&kept); err != nil || kept {
		t.Fatalf("superseded checked admission receipt still survives expiry: %v, %v", kept, err)
	}
}

// requireAdmissionNotice checks that the dependency change after event id after told the
// candidate key of it by one quiet eligibility notice naming unmet, the blockers its admission then
// waits on, and that the notice is the candidate's newest event. It answers the candidate's
// revision, the one the notice made.
func requireAdmissionNotice(t *testing.T, rig testserver.TaskWorkflowRig, key string, after int64, unmet ...string) int64 {
	t.Helper()
	id := testserver.DependencyEventAfter(t, rig.RouteTour, key, model.IssueEligibilityChangedEventType, after)
	var seq, revision int64
	var notify, listed bool
	var eligible string
	var blockers []string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select e.seq, e.notify, coalesce(e.payload->>'eligible', ''), e.payload->'unmet_blockers' is not null,
		       array(select jsonb_array_elements_text(e.payload->'unmet_blockers')), i.last_seq
		from events e join issues i on i.key = e.issue_key
		where e.id = $1`, id).Scan(&seq, &notify, &eligible, &listed, &blockers, &revision); err != nil {
		t.Fatal(err)
	}
	want := "false"
	if len(unmet) == 0 {
		want = "true"
	}
	if notify || eligible != want || !listed || !slices.Equal(blockers, unmet) || seq != revision {
		t.Fatalf("eligibility notice %d of %s at seq %d has notify=%t eligible=%q unmet %v (listed=%t), with %s at revision %d; "+
			"want a quiet notice, eligible=%s with unmet %v, as its newest event",
			id, key, seq, notify, eligible, blockers, listed, key, revision, want, unmet)
	}
	return revision
}

func TestWorkflowSnapshotWillNotInferATaskFromTheIssueParent(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	root := rig.Issue.Key
	child := testserver.NewRule7Issue(t, rig, "Looks like work")
	testserver.WriteRule7Issue(t, rig, child, map[string]any{"parent": root})
	rig.SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	p, c := testserver.ReadRule7(t, rig, root), testserver.ReadRule7(t, rig, child)
	if string(c.Parent) != "null" || string(p.Children) != "[]" {
		t.Fatalf("an issue parent alone supplied a task binding: parent=%s children=%s", c.Parent, p.Children)
	}
	if len(p.Tasks) != 1 || p.Tasks[0].Key != "default/work" || p.Tasks[0].Role != "implementer" ||
		string(p.Tasks[0].Child) != "null" || string(p.Tasks[0].Serves) != "null" || string(p.Tasks[0].Occurrence) != "null" {
		t.Fatalf("the ordinary task has the wrong selected role or duty/child bindings: %+v", p.Tasks)
	}
}

func TestWorkflowSnapshotRetainsRoleOfNeverLaunchedCancelledTask(t *testing.T) {
	rig := testserver.NewTaskWorkflowRig(t)
	work := map[string]any{"id": "work", "role": "implementer"}
	rig.SetPlan(t, work, map[string]any{"id": "removed-review", "role": "reviewer"})
	response := apitest.WantStatus(t, "select a plan without the unstarted reviewer",
		rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": []map[string]any{work},
		}), http.StatusOK)
	selected := apitest.DecodeBody[model.PlanRecord](t, response)
	if len(selected.Tasks) != 1 || selected.Tasks[0].ID != "work" {
		t.Fatalf("replacement plan still names the old task: %+v", selected.Tasks)
	}
	got := testserver.ReadRule7(t, rig, rig.Issue.Key)
	for _, slot := range got.Tasks {
		if slot.Key == "default/removed-review" {
			if !slot.Cancelled || slot.Role != "reviewer" {
				t.Fatalf("removed slot %+v lost its cancelled flag or recorded role", slot)
			}
			return
		}
	}
	t.Fatalf("snapshot dropped the cancelled slot: %+v", got.Tasks)
}

func TestWorkflowSnapshotKeepsTheSelectedCIFailureLogLink(t *testing.T) {
	t.Parallel()
	const firstURL = "https://github.com/acme/widgets/actions/runs/101/job/200"
	const otherURL = "https://github.com/acme/widgets/actions/runs/102/job/201"
	const firstJob = "Linux / verify (Go 1.27)"
	const otherJob = "Linux / rerun"
	for _, item := range []struct{ name, logURL, job string }{
		{"selected job and URL", firstURL, firstJob},
		{"selected job without a URL", "", firstJob},
		{"unavailable job and URL", "", ""},
	} {
		t.Run(item.name, func(t *testing.T) {
			t.Parallel()
			jsonStringOrNull := func(value string) string {
				t.Helper()
				if value == "" {
					return "null"
				}
				encoded, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				return string(encoded)
			}
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask())
			join := f.Take(t, "join", f.Team)
			f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
			publish := func(head, resultID, logURL, job string) {
				t.Helper()
				result := apitest.PlacedResult("build", "ci", "fail", head)
				result.ID = resultID
				state := delivery.StateAtSubjectForTest(apitest.StateCheckBlock("build", apitest.CheckStatesJob), *checkkit.NewCheckStateSubjectForTest(checkkit.CheckStateSubjectFieldsForTest{
					Repo: apitest.SettlementRepo, Head: head, PullRequests: []checkkit.CheckStatePullRequestForTest{*checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: apitest.SettlementPull})},
				}), *checkkit.NewCheckStateCIForTest(core.CheckStateCIFieldsForTest{Ci: &model.CheckCI{Run: job, Result: result.ID, State: "fail", Case: "failure", URL: logURL}, Result: &result}),
					true, []displaymodel.CheckResult{result})
				if (*delivery.CheckStateAtStateForTest(&state)) != "no" || (*delivery.CheckStateAtReasonForTest(&state)) != "fail" || delivery.CheckStateAtCiCaseForTest(&state) != "failure" {
					t.Fatalf("the CI fixture did not derive a failed selected check: %+v", state)
				}
				f.PublishAt(t, head, nil, state)
			}
			publish(apitest.LifecycleNextHead, "provider-run-201", otherURL, otherJob)
			if failures := testserver.ReadRule7(t, f.TaskWorkflowRig, f.Issue.Key).CIFailures; len(failures) != 0 {
				t.Fatalf("the same check on a different head recorded a failure here: %+v", failures)
			}
			publish(apitest.TaskWorkflowHead, "provider-run-200", item.logURL, item.job)
			wantLog, wantJob := jsonStringOrNull(item.logURL), jsonStringOrNull(item.job)
			read := func() {
				t.Helper()
				failures := testserver.ReadRule7(t, f.TaskWorkflowRig, f.Issue.Key).CIFailures
				if len(failures) != 1 || failures[0].Head != apitest.TaskWorkflowHead || failures[0].Check != "build" ||
					string(failures[0].Log) != wantLog || string(failures[0].Job) != wantJob {
					t.Fatalf("snapshot failures %+v, want the exact failed subject with log_url %s and job_name %s", failures, wantLog, wantJob)
				}
			}
			read()
			publish(apitest.TaskWorkflowHead, "provider-run-202", otherURL, otherJob)
			read()
		})
	}
}

func TestWorkflowTaskWakeCanBeExcludedWithoutLosingCheckState(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	attempt := f.Take(t, "test", f.Team)
	worker := f.Worker(t, "session-tester")
	binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	pass := *delivery.NewCheckStateAtForTest(delivery.CheckStateAtFieldsForTest{Check: "proof", State: "yes", Version: 1})
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, pass)
	var basis string
	if err := f.Database.Pool.QueryRow(t.Context(), `update check_state_serials set basis_owed = pg_current_xact_id()
		where issue_key = $1 returning basis_owed::text`, f.Issue.Key).Scan(&basis); err != nil {
		t.Fatal(err)
	}
	f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Test found the evidence", Commit: apitest.TaskWorkflowHead, Body: "{}"})
	settled := f.PublishAt(t, apitest.TaskWorkflowHead, &basis, pass)
	if len(settled) != 1 || settled[0].Type != report.TaskChangedEvent {
		t.Fatalf("basis-only readiness did not write a task wake: %+v", settled)
	}
	feed := "/api/v1/issues/" + f.Issue.Key + "/events"
	all := apitest.ReadFeed(t, f.Handler, feed)
	if !slices.ContainsFunc(all, func(e apitest.PagedEvent) bool { return e.Type == report.TaskChangedEvent && e.ID == settled[0].ID }) ||
		!slices.ContainsFunc(all, func(e apitest.PagedEvent) bool { return e.Type == model.CheckStateChangedEventType }) {
		t.Fatalf("the actual feed did not contain both the settled wake and standing check publication: %+v", all)
	}
	filtered := apitest.ReadFeed(t, f.Handler, feed+"?exclude_types="+report.TaskChangedEvent)
	if expected := apitest.WithoutTypes(all, report.TaskChangedEvent); !slices.Equal(filtered, expected) {
		t.Fatalf("filtered feed %+v, want the actual feed without task wakes %+v", filtered, expected)
	}
}
