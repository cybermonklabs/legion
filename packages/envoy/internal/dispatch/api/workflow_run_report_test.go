package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	latestReportReadRow  = "GET /api/v2/issues/{key}/runs/{run}/report"
	receiptReportReadRow = "GET /api/v2/issues/{key}/runs/{run}/reports/{receipt}"
)

type stepReportRead struct {
	report.Receipt
	worker tourCaller
}

func newReportReadWorker(t *testing.T, rig *brokerTokenRig, project, person string) tourCaller {
	t.Helper()
	caller := newBrokerCaller(t)
	session := "ses-report-read-" + uuid.NewString()
	token := liveNamedToken(caller.jkt)
	token.Session, token.Person, token.Projects = session, person, []string{project}
	rig.broker.Says(session, token)
	return tourCaller{Token: session, Broker: caller}
}

func seedStepReportRead(t *testing.T, rig *brokerTokenRig, issue, person, body string) stepReportRead {
	t.Helper()
	worker := newReportReadWorker(t, rig, legionProjectOf(issue), person)
	return seedStepReportForWorker(t, rig, issue, body, worker.Token, worker)
}

func seedStepReportForWorker(t *testing.T, rig *brokerTokenRig, issue, body, session string, worker tourCaller) stepReportRead {
	t.Helper()
	project := legionProjectOf(issue)
	daemon := newBrokerCaller(t)
	daemonToken := "report-read-daemon-" + daemon.jkt
	rig.broker.Says(daemonToken, liveDaemonTokenOf(daemon.jkt, project))
	run, binding := uuid.NewString(), uuid.NewString()
	issuePath := "/api/v2/issues/" + issue
	runPath := issuePath + "/runs/" + run
	wantStatus(t, "project the report probe's step start",
		rig.serve(daemon.presenting(t, http.MethodPut, issuePath+"/steps/"+run, daemonToken, implementerStart(daemonSessionOf(project)))), http.StatusOK)
	wantStatus(t, "bind the report probe's worker",
		rig.serve(daemon.presenting(t, http.MethodPut, runPath+"/launches/1", daemonToken,
			report.Binding{Session: session, Start: 1, BindingID: binding})), http.StatusOK)
	const commit = "0123456789abcdef0123456789abcdef01234567"
	facts := report.Facts{Summary: "Work for the report read probes", Commit: commit, Body: body}
	submission := report.Submission{Launch: 1, BindingID: binding, Facts: facts}
	receipt := decodeBody[report.Receipt](t, wantStatus(t, "accept the report probe's submission",
		rig.serve(worker.Broker.presenting(t, http.MethodPut, runPath+"/report", worker.Token, submission)), http.StatusOK))
	if !receipt.ForLaunch(issue, run, 1, session) || receipt.Status != report.Accepted ||
		receipt.HandoffID == "" || !receipt.Facts.SameAs(facts) {
		t.Fatalf("seeded report receipt = %+v, want the accepted report and handoff of %s/%s/1 from %s", receipt, issue, run, session)
	}
	return stepReportRead{Receipt: receipt, worker: worker}
}

func (seed stepReportRead) paths() map[string]string {
	run := "/api/v2/issues/" + seed.Issue + "/runs/" + seed.Run
	return map[string]string{
		latestReportReadRow:  run + "/report",
		receiptReportReadRow: run + "/reports/" + seed.ID,
	}
}

func (seed stepReportRead) requireReceipt(t *testing.T, path string, response *httptest.ResponseRecorder) {
	t.Helper()
	got := decodeBody[report.Receipt](t, wantStatus(t, "read the seeded report at "+path, response, http.StatusOK))
	if !reflect.DeepEqual(got, seed.Receipt) {
		t.Fatalf("report at %s = %+v, want %+v", path, got, seed.Receipt)
	}
}

func TestAProvenWorkerReportsTheCurrentLaunchWithoutTheDaemon(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	issue := rig.issue(t, nil, "", "")
	daemon := rig.credential(t, legionDaemonToken)
	const session = "ses-reporting-worker"
	const commit = "0123456789abcdef0123456789abcdef01234567"
	const ordinaryBody = "{\n  \"summary\": \"An ordinary handoff, not a completion\"\n}"
	const reportBody = `{
  "summary": "Ready for review",
  "waits_for": ["readiness review"],
  "proof": [{"example":":::ask{urgency=\"med\"}\nWhich input should we use?\n:::"}]
}`
	worker := newBrokerCaller(t)
	workerToken := liveNamedToken(worker.jkt)
	workerToken.Session = session
	rig.broker.Says("reporting-worker", workerToken)
	other := newBrokerCaller(t)
	otherToken := liveNamedToken(other.jkt)
	otherToken.Session = "ses-other-worker"
	rig.broker.Says("other-worker", otherToken)
	reportRequest := func(caller *brokerCaller, token, path string, body map[string]any, key string) *http.Request {
		t.Helper()
		request := caller.presenting(t, http.MethodPut, path, token, body)
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		return request
	}
	writeReport := func(path string, body map[string]any, key string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.serve(reportRequest(worker, "reporting-worker", path, body, key))
	}
	readReport := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.serve(worker.presenting(t, http.MethodGet, path, "reporting-worker", nil))
	}

	prefix := "/api/v2/issues/" + issue
	older := uuid.NewString()
	const current = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	stepPath := func(run string) string { return prefix + "/steps/" + run }
	runPath := func(run string) string { return prefix + "/runs/" + run }
	launchPath := func(run string, launch int) string { return fmt.Sprintf("%s/launches/%d", runPath(run), launch) }
	start := func(run string, body map[string]any) {
		t.Helper()
		wantStatus(t, "project the start of "+run, daemon.send(t, http.MethodPut, stepPath(run), body), http.StatusOK)
	}
	started := implementerStart(daemonSessionOf(brokerTestProject))
	start(older, started)

	legacy := wantStatus(t, "write an ordinary handoff on the old route",
		rig.serve(worker.presenting(t, http.MethodPost, "/api/v1/issues/"+issue+"/handoffs/implement", "reporting-worker",
			map[string]any{"body": ordinaryBody})), http.StatusCreated)
	ordinary := decodeBody[model.HandoffSummary](t, legacy)
	readHandoff := func(id string) model.Handoff {
		t.Helper()
		return decodeBody[model.Handoff](t, wantStatus(t, "read handoff "+id,
			rig.asPerson(t, http.MethodGet, "/api/v1/handoffs/"+id, nil), http.StatusOK))
	}
	if ordinary.ID == "" || ordinary.Version != 1 || readHandoff(ordinary.ID).Body != ordinaryBody {
		t.Fatalf("the old route did not store ordinary handoff text: %s", legacy.Body.String())
	}
	if fields := decodeBody[map[string]json.RawMessage](t, legacy); fields["run"] != nil || fields["launch"] != nil || fields["receipt"] != nil {
		t.Fatalf("the old route answered a report receipt: %s", legacy.Body.String())
	}
	reportEvents := func() int64 {
		t.Helper()
		return countRows(t, rig.database, `select count(*) from events where issue_key = $1 and type = 'workflow.report.accepted'`, issue)
	}
	if got := reportEvents(); got != 0 {
		t.Fatalf("the ordinary handoff accepted %d workflow reports, want 0", got)
	}

	olderBinding, firstBinding, latestBinding := uuid.NewString(), uuid.NewString(), uuid.NewString()
	bind := func(run string, launch, start int, binding string) {
		t.Helper()
		path := launchPath(run, launch)
		bound := daemon.send(t, http.MethodPut, path, map[string]any{"session": session, "start": start, "binding_id": binding})
		if bound.Code != http.StatusOK {
			t.Errorf("bind %s with start %d: status=%d body=%s, want 200", path, start, bound.Code, bound.Body.String())
		}
	}
	bind(older, 1, 1, olderBinding)
	oldPath, path := runPath(older)+"/report", runPath(current)+"/report"
	report := map[string]any{"launch": 2, "binding_id": latestBinding, "summary": "Ready for review", "commit": commit, "body": reportBody}
	oldReport := withFields(report, map[string]any{"launch": 1, "binding_id": olderBinding})
	retired := wantStatus(t, "cancel a launch before it reports",
		daemon.send(t, http.MethodDelete, launchPath(older, 1)+"?cancel=true", nil), http.StatusOK)
	if fields := decodeBody[map[string]json.RawMessage](t, retired); fields["receipt"] != nil {
		t.Fatalf("a launch that had not reported returned a receipt: %s", retired.Body.String())
	}
	wantStatus(t, "refuse a report after retirement but before its step projection ends",
		writeReport(oldPath, oldReport, ""), http.StatusConflict)
	wantStatus(t, "project retirement of the old run",
		daemon.send(t, http.MethodPut, stepPath(older), implementerEnd(daemonSessionOf(brokerTestProject), "stopped", stepEnd)), http.StatusOK)
	start(current, withFields(started, map[string]any{"started_at": stepEnd}))
	bind(current, 1, 2, firstBinding)
	bind(current, 2, 2, latestBinding)
	withoutBody := withFields(report, nil)
	delete(withoutBody, "body")

	for _, refused := range []struct {
		name, path string
		body       map[string]any
		status     int
	}{
		{"retired run", oldPath, oldReport, http.StatusConflict},
		{"superseded launch in the same session", path, withFields(report, map[string]any{"launch": 1, "binding_id": firstBinding}), http.StatusConflict},
		{"superseded binding on the newest launch number", path, withFields(report, map[string]any{"binding_id": firstBinding}), http.StatusConflict},
		{"unreported implementer commit", path, withFields(report, map[string]any{"commit": ""}), http.StatusBadRequest},
		{"missing implementer handoff body", path, withoutBody, http.StatusBadRequest},
		{"body that is not a JSON object", path, withFields(report, map[string]any{"body": "[]"}), http.StatusBadRequest},
	} {
		got := writeReport(refused.path, refused.body, "")
		if got.Code != refused.status {
			t.Errorf("%s: status=%d body=%s, want %d", refused.name, got.Code, got.Body.String(), refused.status)
		}
	}
	for _, blockedBody := range []string{
		`{"summary":":::ask{urgency=\"med\"}\nWhich input should we use?\n:::"}`,
		`{"proof":[{"title":"Build log"},":::ask{urgency=\"med\"}\nWhich input should we use?\n:::"]}`,
	} {
		reply := wantStatus(t, "refuse an ask block in rendered handoff text",
			writeReport(path, withFields(report, map[string]any{"body": blockedBody}), ""), http.StatusBadRequest)
		if got := decodeBody[refusalAnswer](t, reply).Code; got != "DECISION_BLOCK_IN_BODY" {
			t.Fatalf("report refusal = %q, want DECISION_BLOCK_IN_BODY: %s", got, reply.Body.String())
		}
	}
	if got := reportEvents(); got != 0 {
		t.Fatalf("refused reports appended %d acceptance events, want 0", got)
	}
	if got := rig.serve(reportRequest(other, "other-worker", path, report, "")); got.Code != http.StatusForbidden {
		t.Errorf("another proven worker's report: status=%d body=%s, want 403", got.Code, got.Body.String())
	}
	forged := withFields(report, map[string]any{"actor": map[string]any{"kind": "session", "id": session}})
	if got := rig.serve(brokerRequest(t, http.MethodPut, path, forged, "Bearer agent-token", "")); got.Code < 400 || got.Code >= 500 {
		t.Errorf("an unproven caller naming the bound session in actor: status=%d body=%s, want a refusal", got.Code, got.Body.String())
	}
	wantStatus(t, "no receipt before the current worker reports", readReport(path), http.StatusNotFound)

	type receipt struct {
		ID             string `json:"id"`
		Issue          string `json:"issue"`
		Run            string `json:"run"`
		Launch         int    `json:"launch"`
		Session        string `json:"session"`
		Summary        string `json:"summary"`
		Commit         string `json:"commit"`
		Body           string `json:"body"`
		HandoffID      string `json:"handoff_id"`
		HandoffVersion int    `json:"handoff_version"`
		Status         string `json:"status"`
		Reason         string `json:"reason"`
	}
	key := uuid.NewString()
	first := wantStatus(t, "accept the current worker's report without the daemon", writeReport(path, report, key), http.StatusOK)
	accepted := decodeBody[receipt](t, first)
	if accepted.ID == "" || accepted.Issue != issue || accepted.Run != current || accepted.Launch != 2 ||
		accepted.Session != session || accepted.Summary != "Ready for review" || accepted.Commit != commit ||
		accepted.Body != reportBody || accepted.HandoffID == "" || accepted.HandoffVersion != 2 ||
		accepted.Status != "accepted" || accepted.Reason != "" {
		t.Fatalf("accepted receipt = %+v, want the current launch, exact report, and handoff version 2", accepted)
	}
	wantStatus(t, "refuse the same owner's other session replaying the first HTTP key",
		rig.serve(reportRequest(other, "other-worker", path, report, key)), http.StatusForbidden)
	lost, err := rig.database.Pool.Exec(t.Context(), `
		update request_keys set status = null, headers = null, response = null, leased_at = now() - interval '1 hour'
		where idempotency_key = $1 and committed_at is not null
	`, key)
	if err != nil || lost.RowsAffected() != 1 {
		t.Fatalf("discard the committed HTTP answer: %v (%d rows)", err, lost.RowsAffected())
	}
	recovered := wantStatus(t, "recover the receipt from a lost HTTP answer", writeReport(path, report, key), http.StatusOK)
	if got := decodeBody[receipt](t, recovered); !replayed(recovered) || got != accepted {
		t.Fatalf("recovered receipt = %+v, replayed = %t, want %+v", got, replayed(recovered), accepted)
	}
	expireReportKey := func(key string) {
		t.Helper()
		tag, err := rig.database.Pool.Exec(t.Context(),
			`update request_keys set created_at = now() - interval '25 hours' where idempotency_key = $1`, key)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("expire the report's request key: %v (%d rows)", err, tag.RowsAffected())
		}
	}
	expireReportKey(key)
	repeated := wantStatus(t, "retry the lost answer after the HTTP key expires", writeReport(path, report, key), http.StatusOK)
	if got := decodeBody[receipt](t, repeated); replayed(repeated) || got != accepted {
		t.Fatalf("retried receipt = %+v, replayed = %t, want the first receipt from durable storage: %+v", got, replayed(repeated), accepted)
	}
	for name, response := range map[string]*httptest.ResponseRecorder{
		"worker": readReport(path),
		"daemon": daemon.send(t, http.MethodGet, path, nil),
	} {
		if got := decodeBody[receipt](t, wantStatus(t, "read the receipt as the "+name, response, http.StatusOK)); got != accepted {
			t.Fatalf("receipt for the %s = %+v, want %+v", name, got, accepted)
		}
	}
	if fields := decodeBody[map[string]json.RawMessage](t, first); fields["binding_id"] != nil {
		t.Fatalf("the receipt echoed the worker's private binding: %s", first.Body.String())
	}
	wantStatus(t, "refuse another worker's read",
		rig.serve(other.presenting(t, http.MethodGet, path, "other-worker", nil)), http.StatusForbidden)
	wantStatus(t, "refuse a changed report while the first receipt stands",
		writeReport(path, withFields(report, map[string]any{"summary": "Different report"}), ""), http.StatusConflict)
	if got := countRows(t, rig.database, `select count(*) from workflow_run_reports where issue_key = $1`, issue); got != 1 {
		t.Fatalf("stored reports = %d, want one", got)
	}
	if got := countRows(t, rig.database, `select count(*) from handoffs where issue_key = $1`, issue); got != 2 {
		t.Fatalf("stored handoffs = %d, want the ordinary handoff and one report handoff", got)
	}
	if got := readHandoff(accepted.HandoffID); got.Version != accepted.HandoffVersion || got.Body != reportBody || got.Author.ID != session {
		t.Fatalf("stored report handoff = %+v, want the receipt's version and exact body", got)
	}
	var handoffEvents int
	var handoffEventMatches bool
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*), coalesce(bool_and(
			payload = jsonb_build_object('handoff_id', $2::text, 'phase', 'implement',
				'version', $3::integer, 'waits_for', jsonb_build_array('readiness review'::text))
			and actor->>'kind' = 'session' and actor->>'id' = $4), false)
		from events where issue_key = $1 and type = 'handoff.recorded' and payload->>'handoff_id' = $2
	`, issue, accepted.HandoffID, accepted.HandoffVersion, session).Scan(&handoffEvents, &handoffEventMatches); err != nil {
		t.Fatalf("read the report handoff's events: %v", err)
	}
	if handoffEvents != 1 || !handoffEventMatches {
		t.Fatalf("the report handoff has %d events, matching the worker and handoff payload: %t; want one matching event", handoffEvents, handoffEventMatches)
	}
	if got := reportEvents(); got != 1 {
		t.Fatalf("report acceptance events = %d, want one", got)
	}
	var named bool
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select payload = jsonb_build_object('run', $2::text, 'receipt', $3::text)
		from events where issue_key = $1 and type = 'workflow.report.accepted'
	`, issue, current, accepted.ID).Scan(&named); err != nil || !named {
		t.Fatalf("the acceptance event does not carry exactly the run and receipt IDs: %v", err)
	}
	if projected := stepOf(t, rig.handler, issue, current); projected.EndedAt != nil || projected.Result != "" {
		t.Fatalf("accepting a report ended the daemon's run: %+v", projected)
	}

	returnPath := runPath(current) + "/report-returns/" + accepted.ID
	const reason = "The implementation branch has no open pull request"
	returnBody := map[string]any{"reason": reason}
	wantStatus(t, "refuse a worker returning its own report",
		rig.serve(worker.presenting(t, http.MethodPut, returnPath, "reporting-worker", returnBody)), http.StatusForbidden)
	wantStatus(t, "the issue daemon returns the report after checking its evidence",
		daemon.send(t, http.MethodPut, returnPath, returnBody), http.StatusOK)
	returned := accepted
	returned.Status, returned.Reason = "returned", reason
	replay := wantStatus(t, "retry the returned report under its original HTTP key", writeReport(path, report, key), http.StatusOK)
	if got := decodeBody[receipt](t, replay); !replayed(replay) || got != returned {
		t.Fatalf("receipt under the original key = %+v, replayed = %t, want %+v", got, replayed(replay), returned)
	}
	if got := decodeBody[receipt](t, wantStatus(t, "read the returned receipt", readReport(path), http.StatusOK)); got != returned {
		t.Fatalf("current receipt after the return = %+v, want %+v", got, returned)
	}
	unkeyed := wantStatus(t, "retry an ambiguous original submission after the daemon returns it", writeReport(path, report, ""), http.StatusOK)
	if got := decodeBody[receipt](t, unkeyed); got != returned || reportEvents() != 1 {
		t.Fatalf("unkeyed retry got receipt %+v with %d acceptance events, want the original return %+v and one event", got, reportEvents(), returned)
	}
	change := withFields(report, map[string]any{"summary": "changed retry without a returned receipt ID"})
	wantStatus(t, "refuse different facts for a recorded submission", writeReport(path, change, uuid.NewString()), http.StatusConflict)
	badPredecessor := withFields(report, map[string]any{"after_receipt": uuid.NewString()})
	wantStatus(t, "refuse a correction without a matching returned receipt", writeReport(path, badPredecessor, ""), http.StatusConflict)
	correction := withFields(report, map[string]any{"after_receipt": returned.ID})
	retryKey := uuid.NewString()
	direct := reportRequest(worker, "reporting-worker", path, correction, retryKey)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.serve(direct) }()
	forwarded := wantStatus(t, "the legacy forward retries the initial submission while the worker corrects it",
		daemon.send(t, http.MethodPut, path, withFields(report, map[string]any{"session": session})), http.StatusOK)
	retried := wantStatus(t, "the worker intentionally corrects the returned receipt with the same facts", <-answered, http.StatusOK)
	next := decodeBody[receipt](t, retried)
	if replayed(retried) || next.ID == "" || next.ID == accepted.ID || next.Issue != issue || next.Run != current ||
		next.Launch != 2 || next.Session != session || next.Summary != accepted.Summary || next.Commit != commit ||
		next.Body != reportBody || next.HandoffID == "" || next.HandoffID == accepted.HandoffID ||
		next.HandoffVersion != 3 || next.Status != "accepted" || next.Reason != "" {
		t.Fatalf("resubmission receipt = %+v, replayed = %t, want a new accepted receipt with the same facts and handoff version 3", next, replayed(retried))
	}
	if got := decodeBody[receipt](t, forwarded); got != returned {
		t.Fatalf("the legacy forward got %+v, want the original return %+v while the worker corrects it", got, returned)
	}
	replay = wantStatus(t, "replay the original HTTP key while its replacement stands", writeReport(path, report, key), http.StatusOK)
	if got := decodeBody[receipt](t, replay); !replayed(replay) || got != returned {
		t.Fatalf("original receipt after resubmission = %+v, replayed = %t, want %+v", got, replayed(replay), returned)
	}
	if got := decodeBody[receipt](t, wantStatus(t, "retry the original without an HTTP key after a correction stands",
		writeReport(path, report, ""), http.StatusOK)); got != returned {
		t.Fatalf("unkeyed original after resubmission = %+v, want %+v", got, returned)
	}
	if got := decodeBody[receipt](t, wantStatus(t, "retry the correction without an HTTP key",
		writeReport(path, correction, ""), http.StatusOK)); got != next {
		t.Fatalf("unkeyed correction retry = %+v, want %+v", got, next)
	}
	if got := decodeBody[receipt](t, wantStatus(t, "read the new accepted receipt", daemon.send(t, http.MethodGet, path, nil), http.StatusOK)); got != next {
		t.Fatalf("current receipt after resubmission = %+v, want %+v", got, next)
	}
	var reports, currentAcceptances int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where state = 'accepted')
		from workflow_run_reports where issue_key = $1 and run_id = $2
	`, issue, current).Scan(&reports, &currentAcceptances); err != nil {
		t.Fatalf("count the run's reports: %v", err)
	}
	if reports != 2 || currentAcceptances != 1 {
		t.Fatalf("stored receipts = %d with %d accepted, want two with one accepted", reports, currentAcceptances)
	}
	if got := reportEvents(); got != 2 {
		t.Fatalf("crossed resubmissions left %d acceptance events, want two total", got)
	}
	if got := readHandoff(next.HandoffID); got.Author.ID != session {
		t.Fatalf("the new handoff was credited to %q, want the worker %q", got.Author.ID, session)
	}
	blocked := decodeBody[struct {
		Receipt receipt `json:"receipt"`
	}](t, wantStatus(t, "an accepted report wins over retiring its launch",
		daemon.send(t, http.MethodDelete, launchPath(current, 2), nil), http.StatusOK))
	if blocked.Receipt != next {
		t.Fatalf("retirement answered %+v, want the receipt that already stood: %+v", blocked.Receipt, next)
	}
	type downgradeRetirement struct {
		Receipt receipt `json:"receipt"`
		Retired bool    `json:"retired"`
	}
	downgrade := launchPath(current, 2) + "?downgrade=true"
	if got := decodeBody[downgradeRetirement](t, wantStatus(t, "downgrade retirement hands back accepted custody",
		daemon.send(t, http.MethodDelete, downgrade, nil), http.StatusOK)); got.Receipt != next || got.Retired {
		t.Fatalf("downgrade retirement answered %+v, want the exact accepted receipt", got)
	}
	if got := decodeBody[downgradeRetirement](t, wantStatus(t, "an old returned receipt cannot retire a newer accepted one",
		daemon.send(t, http.MethodDelete, downgrade+"&obsolete_receipt="+returned.ID, nil), http.StatusOK)); got.Receipt != next || got.Retired {
		t.Fatalf("the older receipt changed the standing accepted receipt: %+v", got)
	}
	wantStatus(t, "downgrade retirement refuses forced cancellation",
		daemon.send(t, http.MethodDelete, downgrade+"&cancel=true", nil), http.StatusBadRequest)
	applied := next
	applied.Status = "applied"
	if got := decodeBody[receipt](t, wantStatus(t, "mark the accepted receipt applied",
		daemon.send(t, http.MethodPut, runPath(current)+"/report-applications/"+next.ID, nil), http.StatusOK)); got != applied {
		t.Fatalf("application answered %+v, want %+v", got, applied)
	}
	for range 2 {
		if got := decodeBody[downgradeRetirement](t, wantStatus(t, "downgrade retirement confirms an applied launch is retired",
			daemon.send(t, http.MethodDelete, downgrade, nil), http.StatusOK)); !got.Retired || got.Receipt.ID != "" {
			t.Fatalf("downgrade retirement of the applied launch answered %+v", got)
		}
	}
	wantStatus(t, "replay the identical bound launch after confirmed retirement",
		daemon.send(t, http.MethodPut, launchPath(current, 2), map[string]any{
			"session": session, "start": 2, "binding_id": latestBinding,
		}), http.StatusOK)
	wantStatus(t, "project completion of the run",
		daemon.send(t, http.MethodPut, stepPath(current), implementerEnd(daemonSessionOf(brokerTestProject), "passed", stepEnd)), http.StatusOK)
	const replacement = "11111111-1111-4111-8111-111111111111"
	start(replacement, withFields(started, map[string]any{"started_at": stepEnd}))
	replacementBinding := uuid.NewString()
	bind(replacement, 1, 3, replacementBinding)
	if got := decodeBody[receipt](t, wantStatus(t, "read the earlier returned receipt after replacement",
		readReport(runPath(current)+"/reports/"+accepted.ID), http.StatusOK)); got != returned {
		t.Fatalf("earlier receipt after replacement = %+v, want %+v", got, returned)
	}
	expireReportKey(retryKey)
	repeated = wantStatus(t, "retry the applied receipt after its launch ended and its HTTP key expired",
		writeReport(path, correction, retryKey), http.StatusOK)
	if got := decodeBody[receipt](t, repeated); replayed(repeated) || got != applied {
		t.Fatalf("applied receipt after replacement and key expiration = %+v, replayed = %t, want %+v", got, replayed(repeated), applied)
	}
	wantStatus(t, "refuse new facts from the replaced launch",
		writeReport(path, withFields(report, map[string]any{"summary": "Different report"}), uuid.NewString()), http.StatusConflict)
	replacementPath := runPath(replacement) + "/report"
	replacementReport := withFields(report, map[string]any{"launch": 1, "binding_id": replacementBinding})
	cancelledReceipt := decodeBody[receipt](t, wantStatus(t, "accept the replacement run's report",
		writeReport(replacementPath, replacementReport, ""), http.StatusOK))
	cancelled := wantStatus(t, "cancel even after a receipt was accepted",
		daemon.send(t, http.MethodDelete, launchPath(replacement, 1)+"?cancel=true", nil), http.StatusOK)
	if fields := decodeBody[map[string]json.RawMessage](t, cancelled); fields["receipt"] != nil {
		t.Fatalf("cancellation left a receipt to apply: %s", cancelled.Body.String())
	}
	wantStatus(t, "refuse applying the cancelled launch's receipt",
		daemon.send(t, http.MethodPut, runPath(replacement)+"/report-applications/"+cancelledReceipt.ID, nil), http.StatusConflict)
	if got := decodeBody[receipt](t, wantStatus(t, "read the accepted receipt after cancellation",
		readReport(replacementPath), http.StatusOK)); got != cancelledReceipt {
		t.Fatalf("cancellation changed the receipt from %+v to %+v", cancelledReceipt, got)
	}
	if got := decodeBody[receipt](t, wantStatus(t, "retry the accepted report after cancellation",
		writeReport(replacementPath, replacementReport, ""), http.StatusOK)); got != cancelledReceipt {
		t.Fatalf("retry after cancellation = %+v, want %+v", got, cancelledReceipt)
	}
}

func TestAProjectedReplacementRefusesTheOlderLaunchBeforeBinding(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name        string
		first       time.Time
		replacement time.Time
		ordinal     int
		bind        bool
	}{
		{"ordinary start times", stepStart, stepEnd, 0, false},
		{"starts within one microsecond", stepStart.Add(100 * time.Nanosecond), stepStart.Add(200 * time.Nanosecond), 0, false},
		{"year zero starts", time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(0, 1, 2, 0, 0, 0, 0, time.UTC), 0, false},
		{"equal times refuse the lower ordinal report", stepStart, stepStart, 2, false},
		{"equal times bind the later ordinal", stepStart, stepStart, 2, true},
		{"a duplicate projected ordinal is unresolved", stepStart, stepStart, 1, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			rig := newLegionStatusRig(t)
			issue := rig.issue(t, nil, "", "")
			daemon := rig.credential(t, legionDaemonToken)
			worker := newBrokerCaller(t)
			token := liveNamedToken(worker.jkt)
			token.Session = "ses-replaced-before-binding"
			rig.broker.Says("reporting-worker", token)
			prefix := "/api/v2/issues/" + issue
			binding := uuid.NewString()
			oldRun := "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
			newRun := "11111111-1111-4111-8111-111111111111"
			started := implementerStart(daemonSessionOf(brokerTestProject))
			first := withFields(started, map[string]any{"started_at": test.first})
			replacement := withFields(started, map[string]any{"started_at": test.replacement})
			if test.ordinal > 0 {
				first["start_ordinal"], replacement["start_ordinal"] = 1, test.ordinal
			}

			wantStatus(t, "project the first run",
				daemon.send(t, http.MethodPut, prefix+"/steps/"+oldRun, first), http.StatusOK)
			wantStatus(t, "bind only the first launch", daemon.send(t, http.MethodPut, prefix+"/runs/"+oldRun+"/launches/1",
				map[string]any{"session": token.Session, "start": 1, "binding_id": binding}), http.StatusOK)
			wantStatus(t, "project the replacement's start before the old run's end",
				daemon.send(t, http.MethodPut, prefix+"/steps/"+newRun, replacement), http.StatusOK)

			if got := countRows(t, rig.database, `select count(*) from workflow_nodes
				where kind = 'step' and id in ($1, $2) and attributes ? 'started_at' and not attributes ? 'ended_at'`, oldRun, newRun); got != 2 {
				t.Fatalf("projected open runs = %d, want 2", got)
			}
			if got := countRows(t, rig.database, `select count(*) from workflow_run_launches where issue_key = $1`, issue); got != 1 {
				t.Fatalf("launch bindings = %d, want the original binding only", got)
			}
			if test.bind {
				wantStatus(t, "refuse binding the replacement with a different start ordinal", daemon.send(t, http.MethodPut,
					prefix+"/runs/"+newRun+"/launches/1", map[string]any{
						"session": token.Session, "start": 3, "binding_id": uuid.NewString(),
					}), http.StatusConflict)
				wantStatus(t, "bind the replacement at the higher start ordinal", daemon.send(t, http.MethodPut,
					prefix+"/runs/"+newRun+"/launches/1", map[string]any{
						"session": token.Session, "start": 2, "binding_id": uuid.NewString(),
					}), http.StatusOK)
				return
			}
			wantStatus(t, "refuse the old launch's first report",
				rig.serve(worker.presenting(t, http.MethodPut, prefix+"/runs/"+oldRun+"/report", "reporting-worker", map[string]any{
					"launch": 1, "binding_id": binding, "summary": "Finished work",
					"commit": "0123456789abcdef0123456789abcdef01234567", "body": `{"summary":"Finished work"}`,
				})), http.StatusConflict)
			if got := countRows(t, rig.database, `select count(*) from workflow_run_reports where issue_key = $1`, issue); got != 0 {
				t.Fatalf("stored %d reports after refusing the superseded launch", got)
			}
			if got := countRows(t, rig.database, `select count(*) from events where issue_key = $1 and type = 'workflow.report.accepted'`, issue); got != 0 {
				t.Fatalf("published %d acceptance events after refusing the superseded launch", got)
			}
		})
	}
}

func TestMixedVersionReportAdmissionRequiresProvenStartOrdinals(t *testing.T) {
	t.Parallel()
	const low = "11111111-1111-4111-8111-111111111111"
	const high = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	for _, ids := range []struct{ name, old, new string }{
		{"older UUID sorts first", low, high}, {"older UUID sorts last", high, low},
	} {
		for _, upgrade := range []bool{true, false} {
			name := "legacy writer replaces a numbered launch"
			if upgrade {
				name = "numbered writer replaces an ended legacy run"
			}
			t.Run(name+"/"+ids.name, func(t *testing.T) {
				rig := newLegionStatusRig(t)
				issue := rig.issue(t, nil, "", "")
				daemon := rig.credential(t, legionDaemonToken)
				worker := newBrokerCaller(t)
				token := liveNamedToken(worker.jkt)
				token.Session = "ses-mixed-version-report"
				rig.broker.Says("mixed-report-worker", token)
				prefix := "/api/v2/issues/" + issue
				actor := daemonSessionOf(brokerTestProject)
				legacy := implementerStart(actor)
				oldBinding, newBinding := uuid.NewString(), uuid.NewString()
				project := func(id string, fields map[string]any) {
					t.Helper()
					wantStatus(t, "record a projected start", daemon.send(t, http.MethodPut, prefix+"/steps/"+id, withFields(legacy, fields)), http.StatusOK)
				}
				bind := func(id, bindingID string, ordinal int) *httptest.ResponseRecorder {
					return daemon.send(t, http.MethodPut, prefix+"/runs/"+id+"/launches/1", map[string]any{
						"session": token.Session, "start": ordinal, "binding_id": bindingID,
					})
				}
				if upgrade {
					project(ids.old, nil)
					wantStatus(t, "end the older unbound run", daemon.send(t, http.MethodPut,
						prefix+"/steps/"+ids.old, implementerEnd(actor, "failed", stepEnd)), http.StatusOK)
					project(ids.new, map[string]any{"start_ordinal": 2})
					wantStatus(t, "refuse a new bind until the ended predecessor is backfilled", bind(ids.new, newBinding, 2), http.StatusConflict)
					project(ids.old, map[string]any{"start_ordinal": 1})
					project(ids.old, nil)
				} else {
					project(ids.old, map[string]any{"start_ordinal": 1})
					wantStatus(t, "bind the original numbered launch", bind(ids.old, oldBinding, 1), http.StatusOK)
					project(ids.new, nil)
					firstReport := map[string]any{"launch": 1, "binding_id": oldBinding, "summary": "Stopped work",
						"commit": "0123456789abcdef0123456789abcdef01234567", "body": `{"summary":"Stopped work"}`}
					wantStatus(t, "refuse the old report once an unresolved run is projected", rig.serve(worker.presenting(t,
						http.MethodPut, prefix+"/runs/"+ids.old+"/report", "mixed-report-worker", firstReport)), http.StatusConflict)
					wantStatus(t, "replay the identical earlier binding despite unresolved currentness", bind(ids.old, oldBinding, 1), http.StatusOK)
					project(ids.new, map[string]any{"start_ordinal": 2})
				}
				if got := countRows(t, rig.database, `select count(*) from workflow_run_reports where issue_key = $1`, issue); got != 0 {
					t.Fatalf("a refused write stored %d reports", got)
				}
				if got := countRows(t, rig.database, `select count(*) from events where issue_key = $1 and type in ('workflow.report.accepted','handoff.recorded')`, issue); got != 0 {
					t.Fatalf("a refused write stored %d report or handoff events", got)
				}
				wantStatus(t, "bind the new run after every ordinal is proven", bind(ids.new, newBinding, 2), http.StatusOK)
			})
		}
	}
}

func TestReportDowngradeSealsOnlyTheExactAbsentLaunch(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	issue := rig.issue(t, nil, "", "")
	daemon := rig.credential(t, legionDaemonToken)
	worker := newBrokerCaller(t)
	token := liveNamedToken(worker.jkt)
	token.Session = "ses-report-downgrade"
	rig.broker.Says("downgrade-worker", token)
	rig.broker.Says("downgrade-other-daemon", liveDaemonTokenOf(worker.jkt, "OTHER"))
	wantStatus(t, "authenticate the other project's daemon",
		rig.serve(worker.presenting(t, http.MethodGet, "/api/v1/whoami", "downgrade-other-daemon", nil)), http.StatusOK)
	prefix := "/api/v2/issues/" + issue
	run, neighborRun := uuid.NewString(), uuid.NewString()
	runPath := prefix + "/runs/" + run
	launch := func(n int) string { return fmt.Sprintf("%s/launches/%d", runPath, n) }
	start := implementerStart(daemonSessionOf(brokerTestProject))
	start["start_ordinal"] = 1
	wantStatus(t, "project the launch's step", daemon.send(t, http.MethodPut, prefix+"/steps/"+run, start), http.StatusOK)

	wantStatus(t, "ordinary retirement of an absent launch", daemon.send(t, http.MethodDelete, launch(2), nil), http.StatusNotFound)
	foreign := rig.serve(worker.presenting(t, http.MethodDelete, launch(1)+"?downgrade=true", "downgrade-other-daemon", nil))
	if foreign.Code != http.StatusForbidden {
		t.Errorf("another project's retirement request = %d %s, want refusal", foreign.Code, foreign.Body.String())
	}
	binding := func() map[string]any {
		return map[string]any{"session": token.Session, "start": 1, "binding_id": uuid.NewString()}
	}
	for range 2 {
		response := daemon.send(t, http.MethodDelete, launch(2)+"?downgrade=true", nil)
		var answer struct {
			Retired bool            `json:"retired"`
			Receipt json.RawMessage `json:"receipt"`
		}
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &answer) != nil || !answer.Retired || answer.Receipt != nil {
			t.Errorf("retire the exact absent launch = %d %s, want confirmed retirement", response.Code, response.Body.String())
		}
	}
	if got := countRows(t, rig.database, `select count(*) from workflow_run_launch_seals where issue_key=$1`, issue); got != 1 {
		t.Fatalf("two successful retirements stored %d seals, want one", got)
	}
	if got := countRows(t, rig.database, `select count(*) from workflow_run_launches where issue_key=$1`, issue); got != 0 {
		t.Fatalf("sealing an absent launch created %d launch bindings", got)
	}
	first := binding()
	wantStatus(t, "bind the lower neighboring launch the other daemon could not seal",
		daemon.send(t, http.MethodPut, launch(1), first), http.StatusOK)
	wantStatus(t, "ordinary retirement still sees no launch", daemon.send(t, http.MethodDelete, launch(2), nil), http.StatusNotFound)
	delayed := binding()
	if response := daemon.send(t, http.MethodPut, launch(2), delayed); response.Code != http.StatusConflict {
		t.Errorf("delayed authenticated bind = %d %s, want a refusal after downgrade retirement", response.Code, response.Body.String())
	}
	submission := map[string]any{"launch": 2, "binding_id": delayed["binding_id"], "summary": "Delayed report",
		"commit": "0123456789abcdef0123456789abcdef01234567", "body": `{"summary":"Delayed report"}`}
	requireRefused(t, rig.serve(worker.presenting(t, http.MethodPut, runPath+"/report", "downgrade-worker", submission)),
		http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
	wantStatus(t, "replay the identical earlier neighboring binding",
		daemon.send(t, http.MethodPut, launch(1), first), http.StatusOK)
	wantStatus(t, "bind a later launch for the same run",
		daemon.send(t, http.MethodPut, launch(3), binding()), http.StatusOK)
	wantStatus(t, "project a run in another step slot",
		daemon.send(t, http.MethodPut, prefix+"/steps/"+neighborRun, withFields(start, map[string]any{"step": 3})), http.StatusOK)
	wantStatus(t, "bind the same launch number for another step",
		daemon.send(t, http.MethodPut, prefix+"/runs/"+neighborRun+"/launches/2", binding()), http.StatusOK)
	for _, tc := range []struct {
		number int
		code   string
		start  int
	}{
		{4, "RUN_REPORT_CONFLICT", 2},
		{5, "ISSUE_CLOSED", 1},
	} {
		if tc.code == "ISSUE_CLOSED" {
			if _, err := rig.database.Pool.Exec(t.Context(), `update issues set closed_at = now() where key = $1`, issue); err != nil {
				t.Fatal(err)
			}
		}
		write := binding()
		write["start"] = tc.start
		requireRefused(t, daemon.send(t, http.MethodPut, launch(tc.number), write), http.StatusConflict, tc.code)
		if got := decodeBody[report.Retirement](t, wantStatus(t, "seal the exact bind Dispatch refused",
			daemon.send(t, http.MethodDelete, launch(tc.number)+"?downgrade=true", nil), http.StatusOK)); !got.Retired || got.Receipt != nil {
			t.Fatalf("sealing the exact refused bind %s replied %+v", tc.code, got)
		}
		if got := countRows(t, rig.database, `select count(*) from workflow_run_launch_seals where issue_key=$1 and run_id=$2 and launch=$3`,
			issue, run, tc.number); got != 1 {
			t.Fatalf("refused bind %s has %d exact seals, want one", tc.code, got)
		}
	}
}

func TestReportDowngradeReturnsStrandedAcceptedReceipts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		retired bool
		reason  string
	}{
		{"previously cancelled launch", true, "retired"},
		{"daemon found the original launch obsolete", false, "no longer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newLegionStatusRig(t)
			issue := rig.issue(t, nil, "", "")
			daemon := rig.credential(t, legionDaemonToken)
			worker := newBrokerCaller(t)
			token := liveNamedToken(worker.jkt)
			token.Session = "ses-obsolete-report"
			rig.broker.Says("obsolete-report-worker", token)
			prefix := "/api/v2/issues/" + issue
			run, bindingID := uuid.NewString(), uuid.NewString()
			runPath := prefix + "/runs/" + run
			launchPath := runPath + "/launches/1"
			stepPath := prefix + "/steps/" + run
			actor := daemonSessionOf(brokerTestProject)
			binding := map[string]any{"session": token.Session, "start": 1, "binding_id": bindingID}
			submission := map[string]any{"launch": 1, "binding_id": bindingID, "summary": "Work held by the original session",
				"commit": "0123456789abcdef0123456789abcdef01234567", "body": `{"summary":"Work held by the original session"}`}
			wantStatus(t, "start the original run", daemon.send(t, http.MethodPut, stepPath, implementerStart(actor)), http.StatusOK)
			wantStatus(t, "bind the original launch", daemon.send(t, http.MethodPut, launchPath, binding), http.StatusOK)
			writeReport := func() *httptest.ResponseRecorder {
				return rig.serve(worker.presenting(t, http.MethodPut, runPath+"/report", "obsolete-report-worker", submission))
			}
			accepted := decodeBody[report.Receipt](t, wantStatus(t, "accept the original report", writeReport(), http.StatusOK))
			if !accepted.ForLaunch(issue, run, 1, token.Session) || accepted.Status != report.Accepted {
				t.Fatalf("the fixture did not accept the exact report: %+v", accepted)
			}
			downgrade := launchPath + "?downgrade=true"
			if tc.retired {
				wantStatus(t, "cancel through the existing route", daemon.send(t, http.MethodDelete, launchPath+"?cancel=true", nil), http.StatusOK)
			} else {
				wantStatus(t, "project the original run as stopped", daemon.send(t, http.MethodPut, stepPath, implementerEnd(actor, "stopped", stepEnd)), http.StatusOK)
				held := decodeBody[report.Retirement](t, wantStatus(t, "ordinary downgrade still yields accepted custody",
					daemon.send(t, http.MethodDelete, downgrade, nil), http.StatusOK))
				if held.Retired || held.Receipt == nil || held.Receipt.ID != accepted.ID || held.Receipt.Status != report.Accepted {
					t.Fatalf("a standing report was changed without the original receipt ID: %+v", held)
				}
				unrelated := daemon.send(t, http.MethodDelete, downgrade+"&obsolete_receipt="+uuid.NewString(), nil)
				if unrelated.Code != http.StatusConflict {
					t.Errorf("retirement with an unrelated obsolete receipt = %d %s, want 409", unrelated.Code, unrelated.Body.String())
				}
				downgrade += "&obsolete_receipt=" + accepted.ID
			}
			readExact := func() report.Receipt {
				t.Helper()
				return decodeBody[report.Receipt](t, wantStatus(t, "read the original receipt by ID",
					daemon.send(t, http.MethodGet, runPath+"/reports/"+accepted.ID, nil), http.StatusOK))
			}
			if got := readExact(); got.Status != report.Accepted {
				t.Fatalf("the control changed the accepted receipt before exact downgrade: %+v", got)
			}
			for range 2 {
				response := daemon.send(t, http.MethodDelete, downgrade, nil)
				if response.Code != http.StatusOK {
					t.Errorf("retire the stranded accepted receipt's launch = %d %s, want 200", response.Code, response.Body.String())
					continue
				}
				if answer := decodeBody[report.Retirement](t, response); !answer.Retired || answer.Receipt != nil {
					t.Errorf("downgrade retirement = %+v, want confirmed retirement", answer)
				}
			}
			terminal := readExact()
			if terminal.ID != accepted.ID || terminal.Status != report.Returned || !strings.Contains(terminal.Reason, tc.reason) ||
				terminal.HandoffID != accepted.HandoffID || terminal.Body != accepted.Body || terminal.Session != accepted.Session {
				t.Errorf("expected the original report, returned with its reason, got %+v", terminal)
			}
			if replay := decodeBody[report.Receipt](t, wantStatus(t, "replay the original submission", writeReport(), http.StatusOK)); replay.ID != terminal.ID ||
				replay.Status != terminal.Status || replay.Reason != terminal.Reason || replay.Body != terminal.Body {
				t.Errorf("replaying the original submission changed the receipt: %+v", replay)
			}
			wantStatus(t, "replay the original exact binding", daemon.send(t, http.MethodPut, launchPath, binding), http.StatusOK)
		})
	}
}

func TestReportRetirementAccountsForTheExactReturnInEitherCommitOrder(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"ordinary", "downgrade", "retire before return"} {
		t.Run(mode, func(t *testing.T) {
			rig := newLegionStatusRig(t)
			issue := rig.issue(t, nil, "", "")
			daemon := rig.credential(t, legionDaemonToken)
			accepted := seedStepReportRead(t, rig.brokerTokenRig, issue, "alice@theorem.dev",
				`{"summary":"Keep this exact report after its reply is lost"}`).Receipt
			prefix := "/api/v2/issues/" + issue + "/runs/" + accepted.Run
			launch := prefix + "/launches/1"
			path := prefix + "/report-returns/" + accepted.ID
			reason := map[string]any{"reason": "The branch does not have its required pull request."}
			read := func() report.Receipt {
				return decodeBody[report.Receipt](t, wantStatus(t, "read the exact receipt",
					daemon.send(t, http.MethodGet, prefix+"/reports/"+accepted.ID, nil), http.StatusOK))
			}
			if mode == "retire before return" {
				wantStatus(t, "retire the stopped launch before the late return",
					daemon.send(t, http.MethodDelete, launch+"?cancel=true", nil), http.StatusOK)
				requireRefused(t, daemon.send(t, http.MethodPut, path, reason), http.StatusConflict, "RUN_REPORT_CONFLICT")
				if got := read(); got.ID != accepted.ID || got.Status != report.Accepted || got.Reason != "" {
					t.Fatalf("the late return changed the accepted receipt: %+v", got)
				}
				return
			}
			if mode == "downgrade" {
				launch += "?downgrade=true"
			}
			// Check the refusal to retire while the original receipt stands. Then
			// commit the return and leave the daemon without its response body.
			first := decodeBody[report.Retirement](t, wantStatus(t, "hold retirement for the current receipt",
				daemon.send(t, http.MethodDelete, launch, nil), http.StatusOK))
			if first.Receipt == nil || first.Receipt.ID != accepted.ID || first.Receipt.Status != report.Accepted || first.Retired {
				t.Fatalf("retirement displaced the receipt that stood before the return: %+v", first)
			}
			reply := wantStatus(t, "commit a return whose response is lost",
				daemon.send(t, http.MethodPut, path, reason), http.StatusOK)
			for range 2 {
				response := wantStatus(t, "retire and replay retirement after the return",
					daemon.send(t, http.MethodDelete, launch, nil), http.StatusOK)
				// The shipped client decodes only these fields and expects no standing receipt.
				legacy := decodeBody[struct {
					Receipt *report.Receipt `json:"receipt"`
					Retired bool            `json:"retired"`
				}](t, response)
				if legacy.Receipt != nil || legacy.Retired != (mode == "downgrade") {
					t.Fatalf("legacy retirement interpretation changed: %+v", legacy)
				}
				custody := decodeBody[struct {
					ReturnChecked   bool            `json:"return_checked"`
					ReturnedReceipt *report.Receipt `json:"returned_receipt"`
				}](t, response)
				if !custody.ReturnChecked || custody.ReturnedReceipt == nil ||
					custody.ReturnedReceipt.ID != accepted.ID || !custody.ReturnedReceipt.ForLaunch(issue, accepted.Run, accepted.Launch, accepted.Session) ||
					custody.ReturnedReceipt.Status != report.Returned || custody.ReturnedReceipt.Reason != reason["reason"] {
					t.Fatalf("retirement did not account for the exact return that committed first: %s", response.Body.String())
				}
			}
			late := decodeBody[report.Receipt](t, reply)
			replay := decodeBody[report.Receipt](t, wantStatus(t, "replay the late disposition on the retired launch",
				daemon.send(t, http.MethodPut, path, reason), http.StatusOK))
			if current := read(); late.ID != accepted.ID || replay.ID != late.ID || current.ID != late.ID ||
				replay.Reason != late.Reason || current.Reason != late.Reason {
				t.Fatalf("late reply or replay changed the return: late %+v, replay %+v, current %+v", late, replay, current)
			}
		})
	}
}

func TestSignedRetroReportRating(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	daemon := rig.credential(t, legionDaemonToken)
	const session = "ses-retro-rating-worker"
	worker := newBrokerCaller(t)
	token := liveNamedToken(worker.jkt)
	token.Session = session
	rig.broker.Says("retro-rating-worker", token)

	setup := func(t *testing.T, kind, role string) (issue, path, binding string) {
		t.Helper()
		issue = rig.issue(t, nil, "", "")
		run := uuid.NewString()
		prefix := "/api/v2/issues/" + issue
		path = prefix + "/runs/" + run
		projection := withFields(implementerStart(daemonSessionOf(brokerTestProject)), map[string]any{
			"kind": kind, "role": role, "step": 0, "type": "", "agent": "legion-leg-leg-1-" + role,
		})
		wantStatus(t, "project the "+kind+" run", daemon.send(t, http.MethodPut, prefix+"/steps/"+run, projection), http.StatusOK)
		binding = uuid.NewString()
		wantStatus(t, "bind the report launch", daemon.send(t, http.MethodPut, path+"/launches/1", map[string]any{
			"session": session, "start": 1, "binding_id": binding,
		}), http.StatusOK)
		return issue, path, binding
	}
	send := func(t *testing.T, method, path string, body map[string]any, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := worker.presenting(t, method, path, "retro-rating-worker", body)
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		return rig.serve(request)
	}

	t.Run("stores and replays the authored pair", func(t *testing.T) {
		issue, path, binding := setup(t, "retro", "architect")
		const reason = "  The plan put the tests first.\r\nThe review confirmed it.  "
		body := map[string]any{"launch": 1, "binding_id": binding, "summary": "Retro complete", "rating": 4, "rating_reason": reason}
		key := uuid.NewString()
		type ratedReceipt struct {
			ID     string          `json:"id"`
			Rating json.RawMessage `json:"rating"`
			Reason string          `json:"rating_reason"`
		}
		first := wantStatus(t, "accept a signed retro rating", send(t, http.MethodPut, path+"/report", body, key), http.StatusOK)
		id := decodeBody[ratedReceipt](t, first).ID
		if id == "" {
			t.Fatal("report returned no receipt ID")
		}
		check := func(name string, response *httptest.ResponseRecorder) {
			t.Helper()
			got := decodeBody[ratedReceipt](t, wantStatus(t, name, response, http.StatusOK))
			if got.ID != id || string(got.Rating) != "4" || got.Reason != reason {
				t.Errorf("%s returned %+v, want receipt %s with integer rating 4 and the exact authored reason", name, got, id)
			}
		}
		check("submission", first)
		check("standing read", send(t, http.MethodGet, path+"/report", nil, ""))
		check("exact read", send(t, http.MethodGet, path+"/reports/"+id, nil, ""))
		for _, changed := range []map[string]any{
			{"rating": 5},
			{"rating_reason": "I revised the rating reason."},
			{"rating": nil, "rating_reason": nil},
		} {
			got := send(t, http.MethodPut, path+"/report", withFields(body, changed), "")
			if got.Code != http.StatusConflict {
				t.Errorf("replay with %v returned %d %s, want 409", changed, got.Code, got.Body.String())
			}
		}
		lost, err := rig.database.Pool.Exec(t.Context(), `
			update request_keys set status = null, headers = null, response = null, leased_at = now() - interval '1 hour'
			where idempotency_key = $1 and committed_at is not null
		`, key)
		if err != nil || lost.RowsAffected() != 1 {
			t.Fatalf("discard the committed HTTP answer: %v (%d rows)", err, lost.RowsAffected())
		}
		recovered := send(t, http.MethodPut, path+"/report", body, key)
		check("recovery from a lost response", recovered)
		if !replayed(recovered) {
			t.Error("the recovered response is not marked as replayed")
		}
		check("durable replay without the HTTP key", send(t, http.MethodPut, path+"/report", body, ""))
		check("exact reread after changed replays", send(t, http.MethodGet, path+"/reports/"+id, nil, ""))
		var storedRating int
		var storedReason string
		if err := rig.database.Pool.QueryRow(t.Context(),
			`select rating, rating_reason from workflow_run_reports where issue_key = $1 and id = $2`, issue, id,
		).Scan(&storedRating, &storedReason); err != nil || storedRating != 4 || storedReason != reason {
			t.Errorf("stored rating = %d, reason = %q, error = %v", storedRating, storedReason, err)
		}
	})

	t.Run("implementer reports a retro without an implementation handoff", func(t *testing.T) {
		_, path, binding := setup(t, "retro", "implementer")
		reason := strings.Repeat("é", 2000)
		body := map[string]any{"launch": 1, "binding_id": binding, "summary": "Retro complete",
			"commit": "0123456789abcdef0123456789abcdef01234567", "rating": 1, "rating_reason": reason}
		response := wantStatus(t, "accept the implementation worker's retro", send(t, http.MethodPut, path+"/report", body, ""), http.StatusOK)
		got := decodeBody[map[string]json.RawMessage](t, response)
		if string(got["rating"]) != "1" || string(got["rating_reason"]) != fmt.Sprintf("%q", reason) || got["handoff_id"] != nil {
			t.Error("the retro receipt must contain the authored rating and reason and no handoff ID")
		}
	})

	for _, tc := range []struct {
		name, kind string
		facts      map[string]any
	}{
		{"missing rating", "retro", map[string]any{"rating_reason": "It fit the work."}},
		{"missing reason", "retro", map[string]any{"rating": 4}},
		{"below scale", "retro", map[string]any{"rating": 0, "rating_reason": "It fit the work."}},
		{"above scale", "retro", map[string]any{"rating": 6, "rating_reason": "It fit the work."}},
		{"blank Unicode reason", "retro", map[string]any{"rating": 4, "rating_reason": " \t\u0085"}},
		{"too many code points", "retro", map[string]any{"rating": 4, "rating_reason": strings.Repeat("é", 2001)}},
		{"fractional rating", "retro", map[string]any{"rating": 4.5, "rating_reason": "It fit the work."}},
		{"string rating", "retro", map[string]any{"rating": "4", "rating_reason": "It fit the work."}},
		{"non-retro", "merge", map[string]any{"rating": 4, "rating_reason": "It fit the work."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			role := "architect"
			if tc.kind == "merge" {
				role = "merger"
			}
			issue, path, binding := setup(t, tc.kind, role)
			body := withFields(map[string]any{"launch": 1, "binding_id": binding, "summary": "Complete", "commit": "0123456789abcdef0123456789abcdef01234567"}, tc.facts)
			response := send(t, http.MethodPut, path+"/report", body, "")
			if response.Code != http.StatusBadRequest {
				t.Errorf("report returned %d, want 400", response.Code)
			}
			if count := countRows(t, rig.database, `select count(*) from workflow_run_reports where issue_key = $1`, issue); count != 0 {
				t.Errorf("the refused input wrote %d report receipts", count)
			}
		})
	}

	t.Run("keeps the original unrated receipt shape", func(t *testing.T) {
		_, path, binding := setup(t, "retro", "architect")
		body := map[string]any{"launch": 1, "binding_id": binding, "summary": "Unrated retro"}
		first := wantStatus(t, "accept an old submission", send(t, http.MethodPut, path+"/report", body, ""), http.StatusOK)
		fields := decodeBody[map[string]json.RawMessage](t, first)
		id := decodeBody[report.Receipt](t, first).ID
		if id == "" || fields["rating"] != nil || fields["rating_reason"] != nil {
			t.Fatalf("unexpected fields in the unrated receipt: %s", first.Body.String())
		}
		delete(fields, "write_recipients")
		for _, got := range []*httptest.ResponseRecorder{
			send(t, http.MethodGet, path+"/reports/"+id, nil, ""),
			send(t, http.MethodPut, path+"/report", withFields(body, map[string]any{"rating": nil, "rating_reason": nil}), ""),
		} {
			wantStatus(t, "read or replay the original receipt", got, http.StatusOK)
			read := decodeBody[map[string]json.RawMessage](t, got)
			delete(read, "write_recipients")
			if !reflect.DeepEqual(read, fields) {
				t.Errorf("receipt shape changed from %s to %s", first.Body.String(), got.Body.String())
			}
		}
	})
}
