//go:build testhooks

package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAProvenWorkerReportsTheCurrentLaunchWithoutTheDaemon(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRigOn(t, testServerOptions{testHooks: true})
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
	writeReport := func(path string, body map[string]any, key string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.serve(signedRunReport(t, worker, "reporting-worker", path, body, key))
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
		path := launchPath(run, launch) + durableReportBind
		bound := daemon.send(t, http.MethodPut, path, map[string]any{"session": session, "start": start, "binding_id": binding})
		if bound.Code != http.StatusOK {
			t.Errorf("bind %s with start %d: status=%d body=%s, want 200", path, start, bound.Code, bound.Body.String())
		}
	}
	bind(older, 1, 1, olderBinding)
	oldPath, path := runPath(older)+"/reports", runPath(current)+"/reports"
	latestPath := runPath(current) + "/report"
	report := map[string]any{"launch": 2, "binding_id": latestBinding, "summary": "Ready for review", "commit": commit, "body": reportBody}
	oldReport := withFields(report, map[string]any{"launch": 1, "binding_id": olderBinding})
	retired := wantStatus(t, "cancel a launch before it reports",
		daemon.send(t, http.MethodDelete, launchPath(older, 1)+"?cancel=true", nil), http.StatusOK)
	if fields := decodeBody[map[string]json.RawMessage](t, retired); fields["receipt"] != nil {
		t.Fatalf("a launch that had not reported returned a receipt: %s", retired.Body.String())
	}
	wantStatus(t, "refuse a report after retirement but before its step projection ends",
		writeReport(oldPath, oldReport, uuid.NewString()), http.StatusConflict)
	wantStatus(t, "project retirement of the old run",
		daemon.send(t, http.MethodPut, stepPath(older), implementerEnd(daemonSessionOf(brokerTestProject), "stopped", stepEnd)), http.StatusOK)
	start(current, withFields(started, map[string]any{"started_at": stepEnd}))
	provisional := withFields(report, map[string]any{"launch": 1, "binding_id": firstBinding})
	requireRefused(t, writeReport(path, provisional, uuid.NewString()), http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
	binding := map[string]any{"session": session, "start": 2, "binding_id": firstBinding}
	unmarked := launchPath(current, 1)
	wantStatus(t, "record the earlier binding without durable report authority",
		daemon.send(t, http.MethodPut, unmarked, binding), http.StatusOK)
	t.Run("the current daemon cannot promote an earlier binding", func(t *testing.T) {
		wantStatus(t, "exactly replay the earlier binding",
			daemon.send(t, http.MethodPut, unmarked, binding), http.StatusOK)
		marked := unmarked + durableReportBind
		forwarder := newBrokerCaller(t)
		rig.broker.Says("report-bind-daemon", liveDaemonTokenOf(forwarder.jkt, brokerTestProject))
		for range 2 {
			promote := forwarder.presenting(t, http.MethodPut, marked, "report-bind-daemon", binding)
			promote.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
			requireRefused(t, rig.serve(promote), http.StatusConflict, "RUN_REPORT_CONFLICT")
		}
		requireRefused(t, writeReport(path, provisional, uuid.NewString()), http.StatusConflict, "RUN_REPORT_CONFLICT")
	})
	bind(current, 2, 2, latestBinding)
	t.Run("legacy write and missing or invalid key leave no acceptance", func(t *testing.T) {
		wantStatus(t, "the singular report write is no longer mounted",
			writeReport(latestPath, report, uuid.NewString()), http.StatusMethodNotAllowed)
		for _, key := range []string{"", "invalid key"} {
			requireRefused(t, writeReport(path, report, key), http.StatusBadRequest, contracts.IdempotencyKeyInvalid)
		}
		if reports := countRows(t, rig.database, `select count(*) from workflow_run_reports where issue_key = $1`, issue); reports != 0 {
			t.Fatalf("refused submissions stored %d receipts, want 0", reports)
		}
		if handoffs := countRows(t, rig.database, `select count(*) from handoffs where issue_key = $1`, issue); handoffs != 1 {
			t.Fatalf("refused submissions left %d handoffs, want the pre-existing ordinary handoff alone", handoffs)
		}
		if handoffEvents := countRows(t, rig.database, `select count(*) from events where issue_key = $1 and type = 'handoff.recorded'`, issue); handoffEvents != 1 {
			t.Fatalf("refused submissions left %d handoff events, want the pre-existing ordinary handoff event alone", handoffEvents)
		}
		if events := reportEvents(); events != 0 {
			t.Fatalf("refused submissions appended %d acceptance events, want 0", events)
		}
		if keys := countRows(t, rig.database, `select count(*) from request_keys where path in ($1, $2)`, path, latestPath); keys != 0 {
			t.Fatalf("refused submissions claimed %d keys on the report routes, want 0", keys)
		}
	})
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
		got := writeReport(refused.path, refused.body, uuid.NewString())
		if got.Code != refused.status {
			t.Errorf("%s: status=%d body=%s, want %d", refused.name, got.Code, got.Body.String(), refused.status)
		}
	}
	blockedReport := withFields(report, map[string]any{
		"body": `{"summary":":::ask{urgency=\"med\"}\nWhich input should we use?\n:::"}`,
	})
	blockedKey := uuid.NewString()
	blockedAnswer := wantStatus(t, "refuse an ask block in the report's handoff summary",
		writeReport(path, blockedReport, blockedKey), http.StatusBadRequest)
	if got := decodeBody[refusalAnswer](t, blockedAnswer).Code; got != "DECISION_BLOCK_IN_BODY" {
		t.Fatalf("report refusal = %q, want DECISION_BLOCK_IN_BODY: %s", got, blockedAnswer.Body.String())
	}
	proofBlock := withFields(report, map[string]any{
		"body": `{"proof":[{"title":"Build log"},":::ask{urgency=\"med\"}\nWhich input should we use?\n:::"]}`,
	})
	requireRefused(t, writeReport(path, proofBlock, uuid.NewString()), http.StatusBadRequest, "DECISION_BLOCK_IN_BODY")
	if got := reportEvents(); got != 0 {
		t.Fatalf("refused reports appended %d acceptance events, want 0", got)
	}
	if got := rig.serve(signedRunReport(t, other, "other-worker", path, report, uuid.NewString())); got.Code != http.StatusForbidden {
		t.Errorf("another proven worker's report: status=%d body=%s, want 403", got.Code, got.Body.String())
	}
	forged := withFields(report, map[string]any{"actor": map[string]any{"kind": "session", "id": session}})
	unproven := brokerRequest(t, http.MethodPut, path, forged, "Bearer agent-token", "")
	unproven.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	if got := rig.serve(unproven); got.Code < 400 || got.Code >= 500 {
		t.Errorf("an unproven caller naming the bound session in actor: status=%d body=%s, want a refusal", got.Code, got.Body.String())
	}
	wantStatus(t, "no receipt before the current worker reports", readReport(latestPath), http.StatusNotFound)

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
	heldKeys := countRows(t, rig.database, `select count(*) from request_keys where path = $1`, path)
	wantStatus(t, "refuse the same owner's other session replaying the first HTTP key",
		rig.serve(signedRunReport(t, other, "other-worker", path, report, key)), http.StatusForbidden)
	for _, repeat := range []string{key, uuid.NewString()} {
		owner := newDispatchRequest(t, http.MethodPut, path, report, brokerTestPerson)
		owner.Header.Set(contracts.IdempotencyKeyHeader, repeat)
		refused := wantStatus(t, "refuse the worker's owner at a browser under the key "+repeat, rig.serve(owner), http.StatusForbidden)
		if code := decodeBody[refusalAnswer](t, refused).Code; code != "RUN_REPORT_FORBIDDEN" || replayed(refused) || refused.Header().Get(contracts.IdempotencyKeyHeader) != "" {
			t.Fatalf("the owner's repeat of a worker's report = %q, replayed = %t, want RUN_REPORT_FORBIDDEN naming no key", code, replayed(refused))
		}
	}
	if got := countRows(t, rig.database, `select count(*) from request_keys where path = $1`, path); got != heldKeys {
		t.Fatalf("the refused repeats changed the number of request keys from %d to %d", heldKeys, got)
	}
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
	if got := decodeBody[receipt](t, repeated); !replayed(repeated) || got != accepted {
		t.Fatalf("retried receipt = %+v, replayed = %t, want the first receipt from durable storage: %+v", got, replayed(repeated), accepted)
	}
	for name, response := range map[string]*httptest.ResponseRecorder{
		"worker": readReport(latestPath),
		"daemon": daemon.send(t, http.MethodGet, latestPath, nil),
	} {
		if got := decodeBody[receipt](t, wantStatus(t, "read the receipt as the "+name, response, http.StatusOK)); got != accepted {
			t.Fatalf("receipt for the %s = %+v, want %+v", name, got, accepted)
		}
	}
	fields := decodeBody[map[string]json.RawMessage](t, first)
	if fields["binding_id"] != nil {
		t.Fatalf("the receipt echoed the worker's private binding: %s", first.Body.String())
	}
	if fields["write_recipients"] != nil || first.Header().Get("Preference-Applied") != "" {
		t.Fatalf("the durable receipt was decorated under Prefer: %s", first.Body.String())
	}
	wantStatus(t, "refuse another worker's read",
		rig.serve(other.presenting(t, http.MethodGet, latestPath, "other-worker", nil)), http.StatusForbidden)
	wantStatus(t, "refuse a changed report while the first receipt stands",
		writeReport(path, withFields(report, map[string]any{"summary": "Different report"}), uuid.NewString()), http.StatusConflict)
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

	correction := withFields(report, map[string]any{"after_receipt": accepted.ID})
	refusedKey := uuid.NewString()

	returnPath := runPath(current) + "/report-returns/" + accepted.ID
	const reason = "The implementation branch has no open pull request"
	returnBody := map[string]any{"reason": reason}
	wantStatus(t, "refuse a worker returning its own report",
		rig.serve(worker.presenting(t, http.MethodPut, returnPath, "reporting-worker", returnBody)), http.StatusForbidden)
	var returnAnswer *httptest.ResponseRecorder
	firstRefusal := loseReportAnswer(t, rig.handler, signedRunReport(t, worker, "reporting-worker", path, correction, refusedKey), func() {
		returnAnswer = daemon.send(t, http.MethodPut, returnPath, returnBody)
	})
	wantStatus(t, "Dispatch refused the correction before its predecessor was returned", firstRefusal, http.StatusConflict)
	if got := decodeBody[refusalAnswer](t, firstRefusal).Code; got != "RUN_REPORT_CONFLICT" {
		t.Fatalf("the lost refusal was %q, want RUN_REPORT_CONFLICT", got)
	}
	wantStatus(t, "the issue daemon returned the report while the refused correction's connection was open",
		returnAnswer, http.StatusOK)
	returned := accepted
	returned.Status, returned.Reason = "returned", reason
	assertRefusal := func(stage string) {
		t.Helper()
		kept := wantStatus(t, "the identical correction recovers the lost refusal "+stage,
			writeReport(path, correction, refusedKey), http.StatusConflict)
		if !replayed(kept) || kept.Body.String() != firstRefusal.Body.String() || reportEvents() != 1 {
			t.Fatalf("retry of the lost refusal %s got %d %s with %d acceptances, want the original 409 and one acceptance",
				stage, kept.Code, kept.Body.String(), reportEvents())
		}
	}
	assertRefusal("after the competing return")
	for _, body := range []map[string]any{correction, withFields(correction, map[string]any{"summary": "Different report"})} {
		refused := wantStatus(t, "the other proved session cannot query the worker's report key",
			rig.serve(signedRunReport(t, other, "other-worker", path, body, refusedKey)), http.StatusForbidden)
		if code := decodeBody[refusalAnswer](t, refused).Code; code != "RUN_REPORT_FORBIDDEN" || replayed(refused) || refused.Header().Get(contracts.IdempotencyKeyHeader) != "" {
			t.Fatalf("the other session saw %q, replayed = %t, want RUN_REPORT_FORBIDDEN naming no key", code, replayed(refused))
		}
	}
	expireReportKey(refusedKey)
	assertRefusal("past ordinary key expiry")
	ordinaryKey := uuid.NewString()
	wantStatus(t, "give the ordinary sweep a successful report key to expire", writeReport(path, report, ordinaryKey), http.StatusOK)
	expireReportKey(ordinaryKey)
	expireReportKey(blockedKey)
	if err := sweepRequestKeys(t.Context(), rig.database.Pool); err != nil {
		t.Fatalf("sweep expired request keys: %v", err)
	}
	for _, swept := range []string{key, ordinaryKey, refusedKey, blockedKey} {
		if got := countRows(t, rig.database, `select count(*) from request_keys where idempotency_key = $1`, swept); got != 0 {
			t.Fatalf("the ordinary key sweep left %d rows for expired report key %s", got, swept)
		}
	}
	assertRefusal("after the ordinary key sweep")
	keptBlock := wantStatus(t, "keep the handoff validation refusal after another report was accepted and the HTTP key was swept",
		writeReport(path, blockedReport, blockedKey), http.StatusBadRequest)
	if !replayed(keptBlock) || keptBlock.Body.String() != blockedAnswer.Body.String() {
		t.Fatalf("handoff refusal after sweep = %s, replayed = %t, want %s", keptBlock.Body.String(), replayed(keptBlock), blockedAnswer.Body.String())
	}
	_, err = rig.database.Pool.Exec(t.Context(), `
		insert into request_keys (login, idempotency_key, request_digest, method, path)
		select key_owner, request_key, request_digest, 'PUT', $2
		from workflow_run_report_refusals where request_key = $1
	`, refusedKey, path)
	if !isReportRefusalKey(err) {
		t.Fatalf("the report-only trigger did not refuse a new ordinary claim for the kept key on %s: %v", path, err)
	}
	_, err = rig.database.Pool.Exec(t.Context(), `
		insert into request_keys (login, idempotency_key, request_digest, method, path)
		select key_owner, request_key, request_digest, 'PUT', $2
		from workflow_run_report_acceptances where request_key = $1
	`, ordinaryKey, path)
	if !isReportAcceptanceKey(err) {
		t.Fatalf("the report-only trigger allowed a new ordinary claim for the accepted key on %s: %v", path, err)
	}
	commentPath := "/api/v1/issues/" + issue + "/comments"
	commentBody := map[string]any{"body": "An unrelated write under an expired report key"}
	t.Run("a live comment key cannot hide the exact report refusal", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		rig.served.hooks.slowWrites.Store(http.MethodPost+" "+commentPath,
			&slowWriteArm{delay: contracts.IdempotencyRunLimit, released: release})
		commentRequest := func() *http.Request {
			r := worker.presenting(t, http.MethodPost, commentPath, "reporting-worker", commentBody)
			r.Header.Set(contracts.IdempotencyKeyHeader, refusedKey)
			return r
		}
		comment := commentRequest()
		commentAnswer := make(chan *httptest.ResponseRecorder, 1)
		go func() { commentAnswer <- rig.serve(comment) }()
		t.Cleanup(func() {
			wantStatus(t, "the unrelated comment used the ordinary expired key",
				testwait.Receive(t, "the unrelated comment's response", commentAnswer), http.StatusCreated)
		})
		testwait.Eventually(t, "the comment to claim the expired key", func() bool {
			return countRows(t, rig.database, `
				select count(*) from request_keys
				where idempotency_key = $1 and method = 'POST' and path = $2 and status is null
			`, refusedKey, commentPath) == 1
		})
		repeat := commentRequest()
		repeat.Header.Set("Expect", "100-continue")
		inFlight := rig.serve(repeat)
		if code := decodeBody[refusalAnswer](t, inFlight).Code; code != "KEY_IN_FLIGHT" {
			t.Fatalf("the held comment's repeat gave %q, want KEY_IN_FLIGHT", code)
		}
		request := signedRunReport(t, worker, "reporting-worker", path, correction, refusedKey)
		request.Header.Set("Expect", "100-continue")
		got := rig.serve(request)
		if got.Code != firstRefusal.Code || !replayed(got) || got.Body.String() != firstRefusal.Body.String() {
			t.Fatalf("report retry collided with a comment: status %d, replayed %t, body %s; want the original 409",
				got.Code, replayed(got), got.Body.String())
		}
		if got := reportEvents(); got != 1 {
			t.Fatalf("the report retry left %d acceptance events, want one", got)
		}
	})

	t.Run("a new comment can reuse an expired key without hiding the exact report acceptance", func(t *testing.T) {
		commentRequest := func() *http.Request {
			request := worker.presenting(t, http.MethodPost, commentPath, "reporting-worker", commentBody)
			request.Header.Set(contracts.IdempotencyKeyHeader, ordinaryKey)
			return request
		}
		assertAcceptance := func(t *testing.T, request *http.Request) {
			t.Helper()
			repeated := wantStatus(t, "recover the original report answer", rig.serve(request), http.StatusOK)
			if !replayed(repeated) || repeated.Body.String() != first.Body.String() || reportEvents() != 1 {
				t.Fatalf("report retry returned %s, replayed %t, with %d acceptance events, want the original answer %s and one event",
					repeated.Body.String(), replayed(repeated), reportEvents(), first.Body.String())
			}
		}
		commentAnswer := make(chan *httptest.ResponseRecorder, 1)
		release := make(chan struct{})
		releaseComment := sync.OnceFunc(func() { close(release) })
		defer releaseComment()
		rig.served.hooks.slowWrites.Store(http.MethodPost+" "+commentPath,
			&slowWriteArm{delay: contracts.IdempotencyRunLimit, released: release})
		comment := commentRequest()
		go func() { commentAnswer <- rig.serve(comment) }()
		t.Run("while the comment holds the key", func(t *testing.T) {
			testwait.Eventually(t, "the comment to claim the swept report key", func() bool {
				return countRows(t, rig.database, `
					select count(*) from request_keys
					where login = $1 and idempotency_key = $2 and method = 'POST' and path = $3 and status is null
				`, brokerTestPerson, ordinaryKey, commentPath) == 1
			})
			repeat := commentRequest()
			repeat.Header.Set("Expect", "100-continue")
			requireRefused(t, rig.serve(repeat), http.StatusConflict, "KEY_IN_FLIGHT")
			request := signedRunReport(t, worker, "reporting-worker", path, report, ordinaryKey)
			request.Header.Set("Expect", "100-continue")
			assertAcceptance(t, request)
		})
		releaseComment()
		written := wantStatus(t, "the comment used the swept report key",
			testwait.Receive(t, "the unrelated comment's response", commentAnswer), http.StatusCreated)
		assertAcceptance(t, signedRunReport(t, worker, "reporting-worker", path, report, ordinaryKey))

		changed := signedRunReport(t, worker, "reporting-worker", path, report, ordinaryKey)
		raw, err := io.ReadAll(changed.Body)
		if err != nil {
			t.Fatal(err)
		}
		_ = changed.Body.Close()
		raw = append(raw, '\n')
		changed.Body = io.NopCloser(bytes.NewReader(raw))
		changed.ContentLength = int64(len(raw))
		refused := rig.serve(changed)
		requireRefused(t, refused, http.StatusUnprocessableEntity, "KEY_REUSED")
		if replayed(refused) || strings.Contains(refused.Body.String(), accepted.ID) || reportEvents() != 1 {
			t.Fatalf("changed report disclosed or repeated the original acceptance: %s", refused.Body.String())
		}

		commentReplay := wantStatus(t, "replay the ordinary comment's own answer", rig.serve(commentRequest()), http.StatusCreated)
		type commentReceipt struct {
			ID     string `json:"id"`
			Body   string `json:"body"`
			Author struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"author"`
		}
		savedComment := decodeBody[commentReceipt](t, written)
		gotComment := decodeBody[commentReceipt](t, commentReplay)
		if !replayed(commentReplay) || savedComment.ID == "" || gotComment != savedComment {
			t.Fatalf("ordinary comment replay = %+v, replayed %t, want the saved comment %+v", gotComment, replayed(commentReplay), savedComment)
		}
		expireReportKey(ordinaryKey)
		if err := sweepRequestKeys(t.Context(), rig.database.Pool); err != nil {
			t.Fatalf("sweep the comment's expired key: %v", err)
		}
		if got := countRows(t, rig.database, `select count(*) from request_keys where idempotency_key = $1`, ordinaryKey); got != 0 {
			t.Fatalf("ordinary sweep left %d comment request keys, want 0", got)
		}
		assertAcceptance(t, signedRunReport(t, worker, "reporting-worker", path, report, ordinaryKey))
	})
	changed := wantStatus(t, "the proved worker must use a fresh key for changed facts",
		writeReport(path, withFields(correction, map[string]any{"summary": "Changed correction"}), refusedKey), http.StatusUnprocessableEntity)
	if code := decodeBody[refusalAnswer](t, changed).Code; code != "KEY_REUSED" || replayed(changed) || reportEvents() != 1 {
		t.Fatalf("the worker's changed request under the kept key gave %q, replayed = %t, acceptances = %d", code, replayed(changed), reportEvents())
	}

	replay := wantStatus(t, "recover the original acceptance after the daemon returned its receipt", writeReport(path, report, key), http.StatusOK)
	if !replayed(replay) || replay.Body.String() != first.Body.String() {
		t.Fatalf("original PUT after return = %s, replayed = %t, want the first acceptance %s", replay.Body.String(), replayed(replay), first.Body.String())
	}
	exact := runPath(current) + "/reports/" + accepted.ID
	if got := decodeBody[receipt](t, wantStatus(t, "read the returned receipt by its exact ID", readReport(exact), http.StatusOK)); got != returned {
		t.Fatalf("exact GET after return = %+v, want %+v", got, returned)
	}
	afterSweep := wantStatus(t, "reconstruct the original acceptance after its key was swept", writeReport(path, report, key), http.StatusOK)
	if !replayed(afterSweep) || afterSweep.Body.String() != first.Body.String() || reportEvents() != 1 {
		t.Fatalf("PUT after sweep = %s, replayed = %t, acceptances = %d, want the first acceptance %s and one event",
			afterSweep.Body.String(), replayed(afterSweep), reportEvents(), first.Body.String())
	}
	change := withFields(report, map[string]any{"summary": "changed retry without a returned receipt ID"})
	wantStatus(t, "refuse different facts for a recorded submission", writeReport(path, change, uuid.NewString()), http.StatusConflict)
	badPredecessor := withFields(report, map[string]any{"after_receipt": uuid.NewString()})
	wantStatus(t, "refuse a correction without a matching returned receipt", writeReport(path, badPredecessor, uuid.NewString()), http.StatusConflict)
	retryKey := uuid.NewString()
	direct := signedRunReport(t, worker, "reporting-worker", path, correction, retryKey)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.serve(direct) }()
	forwarder := newBrokerCaller(t)
	rig.broker.Says("report-forwarder", liveDaemonTokenOf(forwarder.jkt, brokerTestProject))
	forwarded := wantStatus(t, "the proven daemon forwards the initial submission while the worker corrects it",
		rig.serve(signedRunReport(t, forwarder, "report-forwarder", path, withFields(report, map[string]any{"session": session}), uuid.NewString())), http.StatusOK)
	retried := wantStatus(t, "the worker intentionally corrects the returned receipt with the same facts", <-answered, http.StatusOK)
	next := decodeBody[receipt](t, retried)
	if replayed(retried) || next.ID == "" || next.ID == accepted.ID || next.Issue != issue || next.Run != current ||
		next.Launch != 2 || next.Session != session || next.Summary != accepted.Summary || next.Commit != commit ||
		next.Body != reportBody || next.HandoffID == "" || next.HandoffID == accepted.HandoffID ||
		next.HandoffVersion != 3 || next.Status != "accepted" || next.Reason != "" {
		t.Fatalf("resubmission receipt = %+v, replayed = %t, want a new accepted receipt with the same facts and handoff version 3", next, replayed(retried))
	}
	if got := decodeBody[receipt](t, forwarded); got != accepted {
		t.Fatalf("the forwarded retry got %+v, want the original acceptance %+v while the worker corrects it", got, accepted)
	}
	replay = wantStatus(t, "replay the original HTTP key while its replacement stands", writeReport(path, report, key), http.StatusOK)
	if !replayed(replay) || replay.Body.String() != first.Body.String() {
		t.Fatalf("original PUT while its replacement stands = %s, replayed = %t, want %s", replay.Body.String(), replayed(replay), first.Body.String())
	}
	if got := decodeBody[receipt](t, wantStatus(t, "repeat the original with a fresh HTTP key after a correction stands",
		writeReport(path, report, uuid.NewString()), http.StatusOK)); got != accepted {
		t.Fatalf("original repeated after resubmission = %+v, want %+v", got, accepted)
	}
	if got := decodeBody[receipt](t, wantStatus(t, "repeat the correction with a fresh HTTP key",
		writeReport(path, correction, uuid.NewString()), http.StatusOK)); got != next {
		t.Fatalf("correction repeated with a fresh key = %+v, want %+v", got, next)
	}
	if got := decodeBody[receipt](t, wantStatus(t, "read the new accepted receipt", daemon.send(t, http.MethodGet, latestPath, nil), http.StatusOK)); got != next {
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
		daemon.send(t, http.MethodPut, launchPath(current, 2)+durableReportBind, map[string]any{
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
	if !replayed(repeated) || repeated.Body.String() != retried.Body.String() {
		t.Fatalf("PUT for the applied receipt after key expiry = %s, replayed = %t, want the correction's acceptance %s",
			repeated.Body.String(), replayed(repeated), retried.Body.String())
	}
	wantStatus(t, "refuse new facts from the replaced launch",
		writeReport(path, withFields(report, map[string]any{"summary": "Different report"}), uuid.NewString()), http.StatusConflict)
	replacementPath := runPath(replacement) + "/reports"
	replacementReport := withFields(report, map[string]any{"launch": 1, "binding_id": replacementBinding})
	cancelledReceipt := decodeBody[receipt](t, wantStatus(t, "accept the replacement run's report",
		writeReport(replacementPath, replacementReport, uuid.NewString()), http.StatusOK))
	cancelled := wantStatus(t, "cancel even after a receipt was accepted",
		daemon.send(t, http.MethodDelete, launchPath(replacement, 1)+"?cancel=true", nil), http.StatusOK)
	if fields := decodeBody[map[string]json.RawMessage](t, cancelled); fields["receipt"] != nil {
		t.Fatalf("cancellation left a receipt to apply: %s", cancelled.Body.String())
	}
	wantStatus(t, "refuse applying the cancelled launch's receipt",
		daemon.send(t, http.MethodPut, runPath(replacement)+"/report-applications/"+cancelledReceipt.ID, nil), http.StatusConflict)
	if got := decodeBody[receipt](t, wantStatus(t, "read the accepted receipt after cancellation",
		readReport(runPath(replacement)+"/report"), http.StatusOK)); got != cancelledReceipt {
		t.Fatalf("cancellation changed the receipt from %+v to %+v", cancelledReceipt, got)
	}
	if got := decodeBody[receipt](t, wantStatus(t, "retry the accepted report after cancellation",
		writeReport(replacementPath, replacementReport, uuid.NewString()), http.StatusOK)); got != cancelledReceipt {
		t.Fatalf("retry after cancellation = %+v, want %+v", got, cancelledReceipt)
	}
}
