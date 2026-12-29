package api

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
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type rule7Snapshot struct {
	Status   string          `json:"status"`
	Labeled  *bool           `json:"labeled"`
	Parent   json.RawMessage `json:"parent"`
	Children json.RawMessage `json:"children"`
	Tasks    []struct {
		Key        string          `json:"key"`
		Role       string          `json:"role"`
		Serves     json.RawMessage `json:"serves"`
		Occurrence json.RawMessage `json:"merge_occurrence"`
		Child      json.RawMessage `json:"child"`
		Cancelled  bool            `json:"cancelled"`
	} `json:"tasks"`
	Admission *struct {
		Eligible  bool     `json:"eligible"`
		Rank      *string  `json:"rank"`
		BlockedBy []string `json:"blocked_by"`
	} `json:"admission"`
	CIFailures []struct {
		Head  string          `json:"head"`
		Check string          `json:"check"`
		Log   json.RawMessage `json:"log_url"`
		Job   json.RawMessage `json:"job_name"`
	} `json:"ci_failures"`
}

func readRule7(t *testing.T, rig taskWorkflowRig, issue string) rule7Snapshot {
	t.Helper()
	return readRule7As(t, rig, issue, "alice")
}

func readRule7As(t *testing.T, rig taskWorkflowRig, issue, caller string) rule7Snapshot {
	t.Helper()
	path := "/api/v2/issues/" + issue + "/workflow"
	return decodeBody[rule7Snapshot](t, wantStatus(t, "read "+path, dispatchRequest(t, rig.handler,
		http.MethodGet, path, nil, caller), http.StatusOK))
}

func writeRule7Issue(t *testing.T, rig taskWorkflowRig, issue string, body map[string]any) {
	t.Helper()
	wantStatus(t, "update "+issue, dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+issue, body, "alice"), http.StatusOK)
}

func newRule7Issue(t *testing.T, rig taskWorkflowRig, title string) string {
	t.Helper()
	return decodeBody[model.Issue](t, wantStatus(t, "create "+title, dispatchRequest(t, rig.handler, http.MethodPost,
		"/api/v1/issues", map[string]any{"project": legionProjectOf(rig.issue.Key), "title": title, "force": true}, "alice"), http.StatusCreated)).Key
}

func TestWorkflowSnapshotReadsIssueStatusLabelsRankAndActiveBlockers(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	key := rig.issue.Key
	blocker := newRule7Issue(t, rig, "Actual blocker")
	writeRule7Issue(t, rig, blocker, map[string]any{"status": "todo"})
	writeRule7Issue(t, rig, key, map[string]any{"status": "todo", "labels": []string{"legion", "triage"}, "rank": map[string]string{"before": blocker}})
	first := readRule7(t, rig, key)
	if first.Status != "todo" || first.Labeled == nil || !*first.Labeled || first.Admission == nil || !first.Admission.Eligible || first.Admission.Rank == nil || *first.Admission.Rank == "" || first.Admission.BlockedBy == nil {
		t.Fatalf("the admitted issue's snapshot lacks the live status, label, rank or eligibility: %+v / %+v", first, first.Admission)
	}

	writeRule7Issue(t, rig, key, map[string]any{"rank": map[string]string{"after": blocker}, "blocked_by": []string{blocker}})
	blocked := readRule7(t, rig, key)
	var rank string
	if err := rig.database.Pool.QueryRow(t.Context(), `select rank from issues where key = $1`, key).Scan(&rank); err != nil {
		t.Fatal(err)
	}
	if rank == *first.Admission.Rank || blocked.Admission == nil || blocked.Admission.Eligible || blocked.Admission.Rank == nil || *blocked.Admission.Rank != rank || !slices.Equal(blocked.Admission.BlockedBy, []string{blocker}) {
		t.Fatalf("the committed rank %q and open blocker %s did not reach the snapshot: %+v", rank, blocker, blocked.Admission)
	}

	writeRule7Issue(t, rig, blocker, map[string]any{"status": "done"})
	unblocked := readRule7(t, rig, key)
	if unblocked.Admission == nil || !unblocked.Admission.Eligible || unblocked.Admission.BlockedBy == nil || len(unblocked.Admission.BlockedBy) != 0 {
		t.Fatalf("the satisfied blocker still prevents admission: %+v", unblocked.Admission)
	}
	writeRule7Issue(t, rig, key, map[string]any{"labels": []string{"triage"}})
	unlabeled := readRule7(t, rig, key)
	if unlabeled.Labeled == nil || *unlabeled.Labeled || unlabeled.Admission == nil || unlabeled.Admission.Eligible {
		t.Fatalf("removing the Legion label did not suspend eligibility: %+v / %+v", unlabeled, unlabeled.Admission)
	}
	writeRule7Issue(t, rig, key, map[string]any{"status": "backlog", "labels": []string{"Legion"}})
	backlog := readRule7(t, rig, key)
	if backlog.Status != "backlog" || backlog.Labeled == nil || !*backlog.Labeled || backlog.Admission == nil || backlog.Admission.Eligible {
		t.Fatalf("the backlog snapshot does not show the committed status and label: %+v / %+v", backlog, backlog.Admission)
	}
}

func TestAdmissionCheckReadsBothBlockersFromOneSnapshot(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	key := rig.issue.Key
	blockers := []string{newRule7Issue(t, rig, "Initially closed"), newRule7Issue(t, rig, "Initially open")}
	slices.Sort(blockers)
	first, second := blockers[0], blockers[1]
	writeRule7Issue(t, rig, first, map[string]any{"status": "done"})
	writeRule7Issue(t, rig, second, map[string]any{"status": "done"})
	writeRule7Issue(t, rig, key, map[string]any{"status": "todo", "labels": []string{"legion"}, "blocked_by": blockers})
	before := readRule7(t, rig, key)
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
		if err := rig.database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, key).Scan(&sequence); err != nil {
			t.Fatal(err)
		}
		return sequence
	}
	writeRule7Issue(t, rig, second, map[string]any{"status": "in_progress"})
	if got := readRule7(t, rig, key); !slices.Equal(got.Admission.BlockedBy, []string{second}) {
		t.Fatalf("first blocker must remain closed and second must be open: %+v", got.Admission)
	}
	sequence := readSequence()
	var switched bool
	var switchErr error
	hook := func(query pgx.TraceQueryStartData) {
		if switched || !strings.Contains(query.SQL, "select "+store.RequestUnmetBlockersOf("$1", asof.CutArgument)) ||
			len(query.Args) != 1 || query.Args[0] != key {
			return
		}
		switched = true
		_, switchErr = rig.database.Pool.Exec(t.Context(), `
			update issues set status = case when key = $1 then 'in_progress' else 'done' end,
				closed_at = case when key = $1 then null else now() end
			where key in ($1, $2)`, first, second)
	}
	req := rig.request(t, apiRoute{routeRow: routeRow{Method: http.MethodPatch, Pattern: "/api/v1/issues/" + key}},
		tourRequest{As: rig.daemon, Body: map[string]any{"expected_sequence": sequence, "check_admission": true}}, "")
	response := rig.serve(req.WithContext(context.WithValue(req.Context(), statementCounterHookKey{}, hook)))
	if !switched || switchErr != nil {
		t.Fatalf("the blocker exchange did not commit before the eligibility statement: %v (%v)", switched, switchErr)
	}
	if got := readRule7(t, rig, key); !slices.Equal(got.Admission.BlockedBy, []string{first}) {
		t.Fatalf("first blocker must now be open and second closed: %+v", got.Admission)
	}
	wantStatus(t, "refuse admission from a mixture of blocker states", response, http.StatusConflict)
	writeRule7Issue(t, rig, first, map[string]any{"status": "done"})
	sequence = readSequence()
	wantStatus(t, "confirm admission after both blockers close",
		rig.serve(rig.request(t, apiRoute{routeRow: routeRow{Method: http.MethodPatch, Pattern: "/api/v1/issues/" + key}},
			tourRequest{As: rig.daemon, Body: map[string]any{"expected_sequence": sequence, "check_admission": true}}, "")),
		http.StatusOK)
}

func TestCheckedAdmissionStatusWriteRefusesAReopenedBlockerAndReplaysItsReceipt(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			checkAdmissionStatusReplay(t, version)
		})
	}
}

// checkAdmissionStatusReplay is no test helper, so that a failure names the line of its own step.
func checkAdmissionStatusReplay(t *testing.T, version string) {
	dependency := newCloseRig(t, "KADR")
	blocker := dependency.issue
	rig := taskWorkflowRig{routeTour: dependency.routeTour, issue: tourIssue{Key: blocker}, daemon: dependency.daemon}
	key := newRule7Issue(t, rig, "Waiter for the verified dependency")
	publishGatedSteps(t, rig.handler, dependency.project, []string{model.GatedStepCriteria})
	dependency.approveVerification(t, closeDocumentCheck)
	dependency.record(t, "d1", "pass", mergeCommit)
	dependency.passStands(t, "d1", model.PassStandsYes)
	closeBlocker := func() {
		t.Helper()
		wantClosed(t, dependency.close(t, rig.daemon, uuid.NewString(), dependency.revision(t)), closeOutcomeClosed)
	}
	closeBlocker()
	writeRule7Issue(t, rig, key, map[string]any{"status": "todo", "labels": []string{"legion"}, "blocked_by": []string{blocker}})
	readRevision := func() int64 {
		t.Helper()
		var sequence int64
		if err := rig.database.Pool.QueryRow(t.Context(), `select last_seq from issues where key = $1`, key).Scan(&sequence); err != nil {
			t.Fatal(err)
		}
		return sequence
	}
	sequence := readRevision()
	sendAt := func(caller tourCaller, at int64, status, requestKey string) *httptest.ResponseRecorder {
		t.Helper()
		input := map[string]any{"expected_sequence": at, "check_admission": true}
		if status != "" {
			input["status"] = status
		}
		req := rig.request(t, apiRoute{routeRow: routeRow{Method: http.MethodPatch, Pattern: "/api/" + version + "/issues/" + key}},
			tourRequest{As: caller, Body: input}, "")
		if requestKey != "" {
			req.Header.Set(contracts.IdempotencyKeyHeader, requestKey)
		}
		return rig.serve(req)
	}
	sendAs := func(caller tourCaller, status, requestKey string) *httptest.ResponseRecorder {
		t.Helper()
		return sendAt(caller, sequence, status, requestKey)
	}
	send := func(status, requestKey string) *httptest.ResponseRecorder {
		return sendAs(rig.daemon, status, requestKey)
	}
	wantStatus(t, "check the original eligible revision", send("", ""), http.StatusOK)
	// A dependency change changes the candidate's eligibility without a status change, and Dispatch
	// tells the candidate's daemon by one eligibility notice on the candidate (R68). The notice is
	// the candidate's new revision, which the daemon reads again and checks admission at
	// (dispatch.HTTPClient.CheckIssueAdmission). Each write below goes at the current revision, so
	// its refusal is the admission check's, not the revision fence's.
	reopened := eventHead(t, rig.database)
	writeRule7Issue(t, rig, blocker, map[string]any{"status": "in_progress"})
	sequence = requireAdmissionNotice(t, rig, key, reopened, blocker)
	refused := wantStatus(t, "write admission status with an open dependency", send("in_progress", uuid.NewString()), http.StatusConflict)
	if got := readRule7(t, rig, key); got.Status != "todo" || got.Admission == nil || got.Admission.Eligible || !strings.Contains(refused.Body.String(), "ISSUE_CHANGED") {
		t.Fatalf("the refused status or eligibility changed: %+v, %s", got, refused.Body.String())
	}
	if !strings.Contains(refused.Body.String(), "no longer qualifies for admission") || readRevision() != sequence {
		t.Fatalf("the write at the current revision %d was refused with %s, want the admission check's refusal and no new revision",
			sequence, refused.Body.String())
	}
	closed := eventHead(t, rig.database)
	closeBlocker()
	sequence = requireAdmissionNotice(t, rig, key, closed)
	requestKey := uuid.NewString()
	accepted := wantStatus(t, "write admission status with a satisfied dependency", send("in_progress", requestKey), http.StatusOK)
	receipt := accepted.Body.String()
	answer := decodeBody[struct {
		AdmissionChecked bool   `json:"admission_checked"`
		Status           string `json:"status"`
		LastSeq          int64  `json:"last_seq"`
	}](t, accepted)
	if !answer.AdmissionChecked || answer.Status != "in_progress" || answer.LastSeq <= sequence {
		t.Fatalf("checked admission wrote %+v, want in_progress beyond revision %d", answer, sequence)
	}
	wantStatus(t, "a same-login person cannot replay a daemon admission receipt",
		sendAs(tourPerson("alice"), "in_progress", requestKey), http.StatusForbidden)
	// The dependency reopens after the grant committed. Its eligibility notice on the admitted issue
	// (R68) moves the issue past the receipt's revision, and the grant stays committed. A retry of
	// the granting request after a lost reply is no fresh decision: it gets the stored receipt byte
	// for byte, whatever the issue's revision now is, and writes nothing (R52, requestKeyExpired).
	reopenedAfterGrant := eventHead(t, rig.database)
	writeRule7Issue(t, rig, blocker, map[string]any{"status": "in_progress"})
	current := requireAdmissionNotice(t, rig, key, reopenedAfterGrant, blocker)
	if current <= answer.LastSeq {
		t.Fatalf("the reopened dependency left %s at revision %d, want past the receipt's revision %d", key, current, answer.LastSeq)
	}
	requireReceipt := func(what string, response *httptest.ResponseRecorder) {
		t.Helper()
		got := decodeBody[struct {
			Key              string `json:"key"`
			AdmissionChecked bool   `json:"admission_checked"`
			Status           string `json:"status"`
			LastSeq          int64  `json:"last_seq"`
		}](t, response)
		echoed := response.Header().Get(contracts.IdempotencyKeyHeader)
		if !replayed(response) || response.Body.String() != receipt || echoed != requestKey ||
			got.Key != key || !got.AdmissionChecked || got.Status != "in_progress" || got.LastSeq != answer.LastSeq {
			t.Fatalf("%s gave %s (replayed=%t, key %q), want the original grant of %s under %s at revision %d byte for byte: %s",
				what, response.Body.String(), replayed(response), echoed, key, requestKey, answer.LastSeq, receipt)
		}
		if got := readRevision(); got != current {
			t.Fatalf("%s moved %s to revision %d, want it still at %d", what, key, got, current)
		}
	}
	retry := wantStatus(t, "replay the committed admission status after its dependency reopened", send("in_progress", requestKey), http.StatusOK)
	requireReceipt("status replay after the dependency reopened", retry)
	// A changed request gets no credit from the stored grant. Under the granted key it is refused as
	// reused, and under a new key it is a fresh decision on current facts, which the reopened
	// dependency refuses. Neither writes, and the issue keeps its committed grant.
	changed := wantStatus(t, "refuse a changed request under the granted key", sendAt(rig.daemon, current, "in_progress", requestKey), http.StatusUnprocessableEntity)
	fresh := wantStatus(t, "refuse a fresh admission while the dependency is open", sendAt(rig.daemon, current, "in_progress", uuid.NewString()), http.StatusConflict)
	if replayed(changed) || !strings.Contains(changed.Body.String(), contracts.IdempotencyKeyReused) ||
		replayed(fresh) || !strings.Contains(fresh.Body.String(), "no longer qualifies for admission") {
		t.Fatalf("a changed request answered %s and a fresh one %s, want the key refused as reused and admission refused on current facts",
			changed.Body.String(), fresh.Body.String())
	}
	if got := readRule7(t, rig, key); got.Status != "in_progress" || readRevision() != current {
		t.Fatalf("the refused requests left %s %+v at revision %d, want in_progress at %d", key, got, readRevision(), current)
	}
	if tag, err := rig.database.Pool.Exec(t.Context(), `update request_keys set status = null,
		headers = null, response = null, leased_at = null
		where idempotency_key = $1 and committed_at is not null`, requestKey); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("model the commit without its outer answer: %v (%v)", tag, err)
	}
	recovered := wantStatus(t, "recover the checked reply after Dispatch committed without storing its answer", send("in_progress", requestKey), http.StatusOK)
	requireReceipt("commit recovery", recovered)
	wantStatus(t, "a same-login person cannot recover a daemon admission receipt",
		sendAs(tourPerson("alice"), "in_progress", requestKey), http.StatusForbidden)
	if _, err := rig.database.Pool.Exec(t.Context(), `update request_keys set created_at = now() - interval '48 hours'
		where idempotency_key = $1`, requestKey); err != nil {
		t.Fatal(err)
	}
	if err := sweepRequestKeys(t.Context(), rig.database.Pool); err != nil {
		t.Fatal(err)
	}
	late := wantStatus(t, "recover the current checked reply after the ordinary key lifetime", send("in_progress", requestKey), http.StatusOK)
	requireReceipt("long restart recovery", late)
	writeRule7Issue(t, rig, key, map[string]any{"status": "backlog"})
	if err := sweepRequestKeys(t.Context(), rig.database.Pool); err != nil {
		t.Fatal(err)
	}
	var kept bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select exists (
		select 1 from request_keys where idempotency_key = $1)`, requestKey).Scan(&kept); err != nil || kept {
		t.Fatalf("superseded checked admission receipt still survives expiry: %v, %v", kept, err)
	}
}

// requireAdmissionNotice checks that the dependency change after event id after told the
// candidate key of it by one quiet eligibility notice naming unmet, the blockers its admission then
// waits on, and that the notice is the candidate's newest event. It answers the candidate's
// revision, the one the notice made.
func requireAdmissionNotice(t *testing.T, rig taskWorkflowRig, key string, after int64, unmet ...string) int64 {
	t.Helper()
	id := dependencyEventAfter(t, rig.routeTour, key, model.IssueEligibilityChangedEventType, after)
	var seq, revision int64
	var notify, listed bool
	var eligible string
	var blockers []string
	if err := rig.database.Pool.QueryRow(t.Context(), `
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
	rig := newTaskWorkflowRig(t)
	root := rig.issue.Key
	child := newRule7Issue(t, rig, "Looks like work")
	writeRule7Issue(t, rig, child, map[string]any{"parent": root})
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
	p, c := readRule7(t, rig, root), readRule7(t, rig, child)
	if string(c.Parent) != "null" || string(p.Children) != "[]" {
		t.Fatalf("an issue parent alone supplied a task binding: parent=%s children=%s", c.Parent, p.Children)
	}
	if len(p.Tasks) != 1 || p.Tasks[0].Key != "default/work" || p.Tasks[0].Role != "implementer" ||
		string(p.Tasks[0].Child) != "null" || string(p.Tasks[0].Serves) != "null" || string(p.Tasks[0].Occurrence) != "null" {
		t.Fatalf("the ordinary task has the wrong selected role or duty/child bindings: %+v", p.Tasks)
	}
}

func TestWorkflowSnapshotRetainsRoleOfNeverLaunchedCancelledTask(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	work := map[string]any{"id": "work", "role": "implementer"}
	rig.setPlan(t, work, map[string]any{"id": "removed-review", "role": "reviewer"})
	response := wantStatus(t, "select a plan without the unstarted reviewer",
		rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
			"source": "default", "generation": 2, "tasks": []map[string]any{work},
		}), http.StatusOK)
	selected := decodeBody[model.PlanRecord](t, response)
	if len(selected.Tasks) != 1 || selected.Tasks[0].ID != "work" {
		t.Fatalf("replacement plan still names the old task: %+v", selected.Tasks)
	}
	got := readRule7(t, rig, rig.issue.Key)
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
	const firstURL = "https://github.com/acme/widgets/actions/runs/101/job/200"
	const otherURL = "https://github.com/acme/widgets/actions/runs/102/job/201"
	const firstJob = "Linux / verify (Go 1.27)"
	const otherJob = "Linux / rerun"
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
	for _, item := range []struct{ name, logURL, job string }{
		{"selected job and URL", firstURL, firstJob},
		{"selected job without a URL", "", firstJob},
		{"unavailable job and URL", "", ""},
	} {
		t.Run(item.name, func(t *testing.T) {
			f := newTaskSettlementFixture(t, joinedTask())
			join := f.take(t, "join", f.team)
			f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
			publish := func(head, resultID, logURL, job string) {
				t.Helper()
				result := placedResult("build", "ci", "fail", head)
				result.ID = resultID
				state := stateAtSubject(stateCheckBlock("build", checkStatesJob), checkStateSubject{
					repo: settlementRepo, head: head, pullRequests: []checkStatePullRequest{{number: settlementPull}},
				}, checkStateCI{ci: &model.CheckCI{Run: job, Result: result.ID, State: "fail", Case: "failure", URL: logURL}, result: &result},
					true, []displaymodel.CheckResult{result})
				if state.state != "no" || state.reason != "fail" || state.ciCase != "failure" {
					t.Fatalf("the CI fixture did not derive a failed selected check: %+v", state)
				}
				f.publishAt(t, head, nil, state)
			}
			publish(lifecycleNextHead, "provider-run-201", otherURL, otherJob)
			if failures := readRule7(t, f.taskWorkflowRig, f.issue.Key).CIFailures; len(failures) != 0 {
				t.Fatalf("the same check on a different head recorded a failure here: %+v", failures)
			}
			publish(taskWorkflowHead, "provider-run-200", item.logURL, item.job)
			wantLog, wantJob := jsonStringOrNull(item.logURL), jsonStringOrNull(item.job)
			read := func() {
				t.Helper()
				failures := readRule7(t, f.taskWorkflowRig, f.issue.Key).CIFailures
				if len(failures) != 1 || failures[0].Head != taskWorkflowHead || failures[0].Check != "build" ||
					string(failures[0].Log) != wantLog || string(failures[0].Job) != wantJob {
					t.Fatalf("snapshot failures %+v, want the exact failed subject with log_url %s and job_name %s", failures, wantLog, wantJob)
				}
			}
			read()
			publish(taskWorkflowHead, "provider-run-202", otherURL, otherJob)
			read()
		})
	}
}

func TestWorkflowTaskWakeCanBeExcludedWithoutLosingCheckState(t *testing.T) {
	f := newTaskSettlementFixture(t, map[string]any{"id": "test", "role": "tester"})
	attempt := f.take(t, "test", f.team)
	worker := f.worker(t, "session-tester")
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	pass := checkStateAt{check: "proof", state: "yes", version: 1}
	f.publishAt(t, taskWorkflowHead, nil, pass)
	var basis string
	if err := f.database.Pool.QueryRow(t.Context(), `update check_state_serials set basis_owed = pg_current_xact_id()
		where issue_key = $1 returning basis_owed::text`, f.issue.Key).Scan(&basis); err != nil {
		t.Fatal(err)
	}
	f.reportFor(t, attempt, binding, worker, report.Facts{Summary: "Test found the evidence", Commit: taskWorkflowHead, Body: "{}"})
	settled := f.publishAt(t, taskWorkflowHead, &basis, pass)
	if len(settled) != 1 || settled[0].Type != report.TaskChangedEvent {
		t.Fatalf("basis-only readiness did not write a task wake: %+v", settled)
	}
	feed := "/api/v1/issues/" + f.issue.Key + "/events"
	all := readFeed(t, f.handler, feed)
	if !slices.ContainsFunc(all, func(e pagedEvent) bool { return e.Type == report.TaskChangedEvent && e.ID == settled[0].ID }) ||
		!slices.ContainsFunc(all, func(e pagedEvent) bool { return e.Type == model.CheckStateChangedEventType }) {
		t.Fatalf("the actual feed did not contain both the settled wake and standing check publication: %+v", all)
	}
	filtered := readFeed(t, f.handler, feed+"?exclude_types="+report.TaskChangedEvent)
	if expected := withoutTypes(all, report.TaskChangedEvent); !slices.Equal(filtered, expected) {
		t.Fatalf("filtered feed %+v, want the actual feed without task wakes %+v", filtered, expected)
	}
}
