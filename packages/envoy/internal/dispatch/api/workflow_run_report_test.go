package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	reportWriteRow       = "PUT /api/v2" + runReportSubmissionPattern
	latestReportReadRow  = "GET /api/v2/issues/{key}/runs/{run}/report"
	receiptReportReadRow = "GET /api/v2/issues/{key}/runs/{run}/reports/{receipt}"
)

const durableReportBind = "?report_write_route=reports"

type stepReportRead struct {
	report.Receipt
	worker tourCaller
}

func signedRunReport(t *testing.T, caller *brokerCaller, token, path string, body any, key string) *http.Request {
	t.Helper()
	request := caller.presenting(t, http.MethodPut, path, token, body)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	request.Header.Set("Prefer", RecipientPreference)
	return request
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
		rig.serve(daemon.presenting(t, http.MethodPut, runPath+"/launches/1"+durableReportBind, daemonToken,
			report.Binding{Session: session, Start: 1, BindingID: binding})), http.StatusOK)
	const commit = "0123456789abcdef0123456789abcdef01234567"
	facts := report.Facts{Summary: "Work for the report read probes", Commit: commit, Body: body}
	submission := report.Submission{Launch: 1, BindingID: binding, Facts: facts}
	receipt := decodeBody[report.Receipt](t, wantStatus(t, "accept the report probe's submission",
		rig.serve(signedRunReport(t, worker.Broker, worker.Token, runPath+"/reports", submission, uuid.NewString())), http.StatusOK))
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

func loseReportAnswer(t *testing.T, handler http.Handler, signed *http.Request, whileHeld func()) *httptest.ResponseRecorder {
	t.Helper()
	answers := make(chan *httptest.ResponseRecorder, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		request.Host, request.RemoteAddr = signed.Host, signed.RemoteAddr
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		whileHeld()
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("disconnect without forwarding the report response: %v", err)
			return
		}
		answers <- answer
		_ = conn.Close()
	}))
	defer proxy.Close()
	request, err := http.NewRequestWithContext(t.Context(), signed.Method, proxy.URL+signed.URL.RequestURI(), signed.Body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header = signed.Header.Clone()
	response, err := proxy.Client().Do(request)
	if response != nil {
		_ = response.Body.Close()
	}
	if !errors.Is(err, io.EOF) {
		t.Fatalf("the worker must lose the first response on its connection: %v", err)
	}
	select {
	case answer := <-answers:
		return answer
	default:
		t.Fatal("the connection ended before Dispatch recorded the report decision")
		return nil
	}
}

func TestDurableReportKeysKeepEachOwnerAnswerAndRequireLiveAuthority(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	tokens := newBrokerTokenRig(t, func(options *ciphertoken.Options) { options.Now = clock.Now })
	rig := &legionStatusRig{brokerTokenRig: tokens}
	wantStatus(t, "create the project for the two report owners",
		rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": brokerTestProject, "name": "Broker"}), http.StatusCreated)
	daemon := newBrokerCaller(t)
	const daemonToken = "durable-report-owners-daemon"
	rig.broker.Says(daemonToken, liveDaemonTokenOf(daemon.jkt, brokerTestProject))
	key := uuid.NewString()
	type submission struct {
		worker tourCaller
		path   string
		body   report.Submission
		answer *httptest.ResponseRecorder
		saved  report.Receipt
	}
	submit := func(person string, lose bool) submission {
		t.Helper()
		issue, run, binding := rig.issue(t, nil, "", ""), uuid.NewString(), uuid.NewString()
		worker := newReportReadWorker(t, rig.brokerTokenRig, brokerTestProject, person)
		issuePath := "/api/v2/issues/" + issue
		runPath := issuePath + "/runs/" + run
		wantStatus(t, "project the owner's step",
			rig.serve(daemon.presenting(t, http.MethodPut, issuePath+"/steps/"+run, daemonToken,
				implementerStart(daemonSessionOf(brokerTestProject)))), http.StatusOK)
		wantStatus(t, "bind the owner's report launch",
			rig.serve(daemon.presenting(t, http.MethodPut, runPath+"/launches/1"+durableReportBind, daemonToken,
				report.Binding{Session: worker.Token, Start: 1, BindingID: binding})), http.StatusOK)
		body := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
			Summary: "Report from " + person,
			Commit:  "0123456789abcdef0123456789abcdef01234567",
			Body:    `{"summary":"Proof of the work"}`,
		}}
		path := runPath + "/reports"
		request := signedRunReport(t, worker.Broker, worker.Token, path, body, key)
		var answer *httptest.ResponseRecorder
		if lose {
			answer = loseReportAnswer(t, rig.handler, request, func() {})
		} else {
			answer = rig.serve(request)
		}
		saved := decodeBody[report.Receipt](t, wantStatus(t, "accept the owner's first report", answer, http.StatusOK))
		if saved.ID == "" || !saved.ForLaunch(issue, run, 1, worker.Token) || saved.Status != report.Accepted || !saved.Facts.SameAs(body.Facts) {
			t.Fatalf("acceptance for %s gave %+v", person, saved)
		}
		return submission{worker: worker, path: path, body: body, answer: answer, saved: saved}
	}
	first := submit(brokerTestPerson, true)
	second := submit("bob", false)
	if first.saved.ID == second.saved.ID {
		t.Fatalf("two owners received the same receipt %s", first.saved.ID)
	}
	tag, err := rig.database.Pool.Exec(t.Context(),
		`update request_keys set created_at = now() - interval '25 hours' where idempotency_key = $1`, key)
	if err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("expire both owners' ordinary keys: %v (%d rows)", err, tag.RowsAffected())
	}
	if err := sweepRequestKeys(t.Context(), rig.database.Pool); err != nil {
		t.Fatalf("sweep both owners' ordinary keys: %v", err)
	}
	if got := countRows(t, rig.database, `select count(*) from request_keys where idempotency_key = $1`, key); got != 0 {
		t.Fatalf("ordinary sweep left %d request keys for the two owners, want 0", got)
	}
	retry := func(sent submission) *httptest.ResponseRecorder {
		return rig.serve(signedRunReport(t, sent.worker.Broker, sent.worker.Token, sent.path, sent.body, key))
	}
	for _, sent := range []submission{first, second} {
		replayedAnswer := wantStatus(t, "replay this owner's report after the sweep", retry(sent), http.StatusOK)
		if !replayed(replayedAnswer) || replayedAnswer.Body.String() != sent.answer.Body.String() {
			t.Fatalf("replay for %s returned %s, replayed %t, want %s",
				sent.saved.Session, replayedAnswer.Body.String(), replayed(replayedAnswer), sent.answer.Body.String())
		}
		if got := countRows(t, rig.database, `select count(*) from events where issue_key = $1 and type = 'workflow.report.accepted'`, sent.saved.Issue); got != 1 {
			t.Fatalf("replay for %s left %d acceptance events, want 1", sent.saved.Session, got)
		}
	}

	rig.broker.Says(first.worker.Token, ciphertoken.Introspection{Active: false})
	clock.Set(clock.Now().Add(10 * time.Minute))
	refused := retry(first)
	requireRefused(t, refused, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE")
	if replayed(refused) || refused.Header().Get(contracts.IdempotencyKeyHeader) != "" ||
		strings.Contains(refused.Body.String(), first.saved.ID) || strings.Contains(refused.Body.String(), first.saved.Summary) {
		t.Fatalf("a revoked worker saw the original acceptance: %s", refused.Body.String())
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
			wantStatus(t, "bind only the first launch", daemon.send(t, http.MethodPut, prefix+"/runs/"+oldRun+"/launches/1"+durableReportBind,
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
				rig.serve(signedRunReport(t, worker, "reporting-worker", prefix+"/runs/"+oldRun+"/reports", map[string]any{
					"launch": 1, "binding_id": binding, "summary": "Finished work",
					"commit": "0123456789abcdef0123456789abcdef01234567", "body": `{"summary":"Finished work"}`,
				}, uuid.NewString())), http.StatusConflict)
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
					return daemon.send(t, http.MethodPut, prefix+"/runs/"+id+"/launches/1"+durableReportBind, map[string]any{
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
					wantStatus(t, "refuse the old report once an unresolved run is projected",
						rig.serve(signedRunReport(t, worker, "mixed-report-worker", prefix+"/runs/"+ids.old+"/reports", firstReport, uuid.NewString())), http.StatusConflict)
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
	requireRefused(t, rig.serve(signedRunReport(t, worker, "downgrade-worker", runPath+"/reports", submission, uuid.NewString())),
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
			wantStatus(t, "bind the original launch", daemon.send(t, http.MethodPut, launchPath+durableReportBind, binding), http.StatusOK)
			writeReport := func(key string) *httptest.ResponseRecorder {
				return rig.serve(signedRunReport(t, worker, "obsolete-report-worker", runPath+"/reports", submission, key))
			}
			originalKey := uuid.NewString()
			original := wantStatus(t, "accept the original report", writeReport(originalKey), http.StatusOK)
			accepted := decodeBody[report.Receipt](t, original)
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
			freshKey := wantStatus(t, "submit the same facts under a fresh key", writeReport(uuid.NewString()), http.StatusOK)
			if freshKey.Body.String() != original.Body.String() {
				t.Errorf("a fresh key changed the accepted answer: %s", freshKey.Body)
			}
			sameKey := wantStatus(t, "retry with the original acceptance key", writeReport(originalKey), http.StatusOK)
			if !replayed(sameKey) || sameKey.Body.String() != original.Body.String() {
				t.Errorf("the original key failed to replay its accepted answer: %s", sameKey.Body)
			}
			if current := readExact(); current.ID != terminal.ID || current.Status != terminal.Status ||
				current.Reason != terminal.Reason || !current.Facts.SameAs(terminal.Facts) {
				t.Errorf("the retries changed the current returned receipt: %+v", current)
			}
			requireRefused(t, daemon.send(t, http.MethodPut, launchPath, binding), http.StatusConflict, "RUN_REPORT_CONFLICT")
			wantStatus(t, "replay the original exact durable binding",
				daemon.send(t, http.MethodPut, launchPath+durableReportBind, binding), http.StatusOK)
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
		wantStatus(t, "bind the report launch", daemon.send(t, http.MethodPut, path+"/launches/1"+durableReportBind, map[string]any{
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
		first := wantStatus(t, "accept a signed retro rating", send(t, http.MethodPut, path+"/reports", body, key), http.StatusOK)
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
			got := send(t, http.MethodPut, path+"/reports", withFields(body, changed), uuid.NewString())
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
		recovered := send(t, http.MethodPut, path+"/reports", body, key)
		check("recovery from a lost response", recovered)
		if !replayed(recovered) {
			t.Error("the recovered response is not marked as replayed")
		}
		check("durable replay under a fresh HTTP key", send(t, http.MethodPut, path+"/reports", body, uuid.NewString()))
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
		response := wantStatus(t, "accept the implementation worker's retro", send(t, http.MethodPut, path+"/reports", body, uuid.NewString()), http.StatusOK)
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
			response := send(t, http.MethodPut, path+"/reports", body, uuid.NewString())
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
		first := wantStatus(t, "accept an unrated submission", send(t, http.MethodPut, path+"/reports", body, uuid.NewString()), http.StatusOK)
		fields := decodeBody[map[string]json.RawMessage](t, first)
		id := decodeBody[report.Receipt](t, first).ID
		if id == "" || fields["rating"] != nil || fields["rating_reason"] != nil {
			t.Fatalf("unexpected fields in the unrated receipt: %s", first.Body.String())
		}
		delete(fields, "write_recipients")
		for _, got := range []*httptest.ResponseRecorder{
			send(t, http.MethodGet, path+"/reports/"+id, nil, ""),
			send(t, http.MethodPut, path+"/reports", withFields(body, map[string]any{"rating": nil, "rating_reason": nil}), uuid.NewString()),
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

func TestRunReportRejectsNewDecisionBlocksAndReplaysStoredSummary(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	issue := rig.issue(t, nil, "", "")
	daemon := rig.credential(t, legionDaemonToken)
	run, binding := uuid.NewString(), uuid.NewString()
	const session = "ses-report-summary-worker"
	worker := newBrokerCaller(t)
	token := liveNamedToken(worker.jkt)
	token.Session = session
	rig.broker.Says("report-summary-worker", token)

	prefix := "/api/v2/issues/" + issue
	runPath := prefix + "/runs/" + run
	wantStatus(t, "record the implementation run", daemon.send(t, http.MethodPut, prefix+"/steps/"+run,
		implementerStart(daemonSessionOf(brokerTestProject))), http.StatusOK)
	wantStatus(t, "bind the worker's launch", daemon.send(t, http.MethodPut, runPath+"/launches/1"+durableReportBind,
		map[string]any{"session": session, "start": 1, "binding_id": binding}), http.StatusOK)
	submit := func(summary string) *httptest.ResponseRecorder {
		return rig.serve(signedRunReport(t, worker, "report-summary-worker", runPath+"/reports", map[string]any{
			"launch": 1, "binding_id": binding, "summary": summary,
			"commit": "0123456789abcdef0123456789abcdef01234567", "body": `{"summary":"The handoff is ready."}`,
		}, uuid.NewString()))
	}
	requireWrites := func(want int64) {
		t.Helper()
		for _, query := range []string{
			`select count(*) from workflow_run_reports where issue_key = $1`,
			`select count(*) from handoffs where issue_key = $1`,
			`select count(*) from events where issue_key = $1 and type = 'workflow.report.accepted'`,
		} {
			if got := countRows(t, rig.database, query, issue); got != want {
				t.Errorf("%s returned %d, want %d", query, got, want)
			}
		}
	}
	requireRefused(t, submit(theDecisionBlock), http.StatusBadRequest, "DECISION_BLOCK_IN_BODY")
	requireWrites(0)

	accepted := decodeBody[report.Receipt](t, wantStatus(t, "accept an ordinary summary", submit("Ready for review"), http.StatusOK))
	// Model a receipt committed by a build that accepted an ask block in its summary. That build kept
	// no acceptance, so a retry is answered from the receipt itself.
	seedExec(t, rig.database, "forget the acceptance", `delete from workflow_run_report_acceptances where receipt_id = $1`, accepted.ID)
	tag, err := rig.database.Pool.Exec(t.Context(), `update workflow_run_reports set summary = $2 where id = $1`,
		accepted.ID, theDecisionBlock)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed the prior build's summary: changed %d rows: %v", tag.RowsAffected(), err)
	}
	response := wantStatus(t, "retry the stored summary under a new request key", submit(theDecisionBlock), http.StatusOK)
	replayed := decodeBody[report.Receipt](t, response)
	if replayed.ID != accepted.ID || replayed.Summary != theDecisionBlock || replayed.Status != report.Accepted {
		t.Fatalf("replayed receipt = %+v, want accepted receipt %s with its stored summary", replayed, accepted.ID)
	}
	requireWrites(1)
}
