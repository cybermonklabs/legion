//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	matrixRecords         = "MXREC"
	matrixRecordsPrivate  = "MXRECP"
	matrixRecordsSourced  = "MXRECA"
	matrixRecordsUnlinked = "MXRECU"
)

const (
	matrixResults = iota + 1
	matrixSharedCheck
	matrixHandoffs
	matrixClosedHandoffs
	matrixLenses
	matrixPrivateCheckResults
	matrixCIChecks
	matrixApprovedParent
	matrixApprovedChecks
	matrixNewerApprovedChecks
	matrixCarryResults
)

func matrixRecord(number int) string {
	return fmt.Sprintf("%s-%d", matrixRecords, number)
}

const (
	matrixUnlinkedChecks = iota + 1
	matrixUnlinkedClosedChild
)

func matrixUnlinked(number int) string {
	return fmt.Sprintf("%s-%d", matrixRecordsUnlinked, number)
}

const (
	matrixFreshResult     = `select id::text from check_results where issue_key = 'MXREC-1' and verdict = 'pass'`
	matrixRetractedResult = `select id::text from check_results where issue_key = 'MXREC-1' and verdict = 'fail'`
	matrixRetractedReason = "Recorded at the wrong commit."
	matrixResultRecorder  = "ses_matrix_recorder"
)

const matrixPrivateResult = `select id::text from check_results where issue_key = 'MXRECP-1' and commit_sha = '1111111111111111111111111111111111111111'`

const matrixPrivateCheckResult = `select id::text from check_results where issue_key = 'MXREC-6'`

const matrixPrivateRecordingResult = `select id::text from check_results where issue_key = 'MXRECP-2' and verdict = 'pass'`

const matrixPrivateRecordingRetractedResult = `select id::text from check_results where issue_key = 'MXRECP-2' and verdict = 'fail'`

const (
	matrixAuthorLens  = "7265636f-7264-4000-8000-000000000011"
	matrixGoneLens    = "7265636f-7264-4000-8000-000000000012"
	matrixMissingLens = "7265636f-7264-4000-8000-000000000013"
)

var (
	matrixLensSpec      = "dispatch://" + matrixRecord(matrixLenses) + "/spec"
	matrixDeletedNotes  = "dispatch://" + matrixRecord(matrixLenses) + "/artifact/notes-md"
	matrixUnlinkedCheck = "dispatch://" + matrixUnlinked(matrixUnlinkedChecks) + "/artifact/verification-md#b-k1@v1"
	matrixCarryCheck    = "dispatch://" + matrixRecord(matrixCarryResults) + "/artifact/verification-md#b-k1@v1"
	matrixPrivateCarry  = "dispatch://" + matrixRecordsPrivate + "-1/artifact/verification-md#b-k1@v1"
)

const matrixRecordsAssignee = "matrix-records-assignee@example.com"

const matrixRecordsRestricted = "matrix-records-restricted@example.com"

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "records",
	private: matrixRecordsPrivate,
	public:  matrixRecords,
	options: func(t *testing.T) testserver.TestServerOptions {
		return matrixRecordsServers(t, nil)
	},
	fill:  fillCapabilityMatrixRecords,
	cases: capabilityMatrixRecordsCases,
	tests: []func(*testing.T){TestCapabilityMatrixRecords1, TestCapabilityMatrixRecords2, TestCapabilityMatrixRecords3, TestCapabilityMatrixRecords4, TestCapabilityMatrixRecords5},
	unreadableTests: []func(*testing.T){
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfRecords,
	},
})

func TestCapabilityMatrixRecords1(t *testing.T) {
	fillCapabilityMatrixAlone(t, "records")
	t.Parallel()
	runCapabilityMatrix(t, "records")
}

func TestCapabilityMatrixRecords2(t *testing.T) {
	fillCapabilityMatrixAlone(t, "records")
	t.Parallel()
	runCapabilityMatrix(t, "records")
}

func TestCapabilityMatrixRecords3(t *testing.T) {
	fillCapabilityMatrixAlone(t, "records")
	t.Parallel()
	runCapabilityMatrix(t, "records")
}

func TestCapabilityMatrixRecords4(t *testing.T) {
	fillCapabilityMatrixAlone(t, "records")
	t.Parallel()
	runCapabilityMatrix(t, "records")
}

func TestCapabilityMatrixRecords5(t *testing.T) {
	fillCapabilityMatrixAlone(t, "records")
	t.Parallel()
	runCapabilityMatrix(t, "records")
}

func TestCapabilityMatrixDeployRecorder(t *testing.T) {
	fillCapabilityMatrixAlone(t, "records")
	t.Parallel()
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{"acme/matrix-deploys": true},
		map[string]bool{apitest.HeadCommit: true}, "main", func(string, string) (int, string) { return http.StatusOK, "ahead" })
	options.DeployRecorderRows = testserver.MustDeployRecorderRows(t,
		apitest.DeploysTokenService+"="+apitest.DeploysTokenSession+"=acme/matrix-deploys=worker")
	family := capabilityMatrixFamilies["records"]
	family.options = func(*testing.T) testserver.TestServerOptions { return options }
	rig := newCapabilityMatrixRig(t, family, "browser")
	rig.class = deployCapabilityCaller(t, rig.CapabilityRig)
	for _, each := range capabilityMatrixDeployRecorderCases {
		t.Run(each.state, func(t *testing.T) {
			beforeAdviceRows := apitest.CountRows(t, rig.Check.Database, `select count(*) from deploys`)
			beforeRows := apitest.CountRows(t, rig.Call.Database, `select count(*) from deploys`)
			beforeGitHub := len(github.Requests())
			rig.Run(t, each)
			if rows := apitest.CountRows(t, rig.Check.Database, `select count(*) from deploys`); rows != beforeAdviceRows {
				t.Errorf("capability advice left %d deploy rows, want %d", rows, beforeAdviceRows)
			}
			requests := github.Requests()[beforeGitHub:]
			if each.want(rig.class).Verdict == "denied" {
				if rows := apitest.CountRows(t, rig.Call.Database, `select count(*) from deploys`); rows != beforeRows {
					t.Errorf("the refused recorder left %d deploy rows, want %d", rows, beforeRows)
				}
				if len(requests) != 0 {
					t.Errorf("the refused recorder made GitHub requests: %+v", requests)
				}
				return
			}
			if rows := apitest.CountRows(t, rig.Call.Database, `select count(*) from deploys`); rows != beforeRows+1 {
				t.Errorf("the granted recorder left %d deploy rows, want %d", rows, beforeRows+1)
			}
			commitReads := 0
			for _, request := range requests {
				if request.Method == http.MethodGet && request.Path == "/repos/acme/matrix-deploys/commits/"+apitest.HeadCommit {
					commitReads++
				}
			}
			if commitReads != 1 {
				t.Errorf("the granted recorder made %d commit lookups, want one; requests = %+v", commitReads, requests)
			}
		})
	}
}

func TestTheChecksOfResultsAndDeploysCallNoGitHub(t *testing.T) {
	fillCapabilityMatrixAlone(t, "records")
	t.Parallel()
	var calls atomic.Int64
	family := capabilityMatrixFamilies["records"]
	family.options = func(t *testing.T) testserver.TestServerOptions {
		return matrixRecordsServers(t, &calls)
	}
	rig := newCapabilityMatrixRig(t, family, "browser")
	for _, class := range rig.Classes {
		for _, each := range capabilityMatrixRecordsCases {
			if each.tool != "dispatch_deploy" && (each.tool != "dispatch_result" || each.targets["issue"] == "") {
				continue
			}
			before := calls.Load()
			if answered := rig.Send(t, class, apitest.CapabilityRequest(class, each.tool, each.targets, each.policy), nil); answered.Response.Code != http.StatusOK {
				t.Errorf("%s on %s as %s: the check answered %d %s, want 200", each.tool, each.state, class.Name, answered.Response.Code, answered.Response.Body)
			}
			if made := calls.Load() - before; made != 0 {
				t.Errorf("%s on %s as %s: the check made %d requests of GitHub, want none", each.tool, each.state, class.Name, made)
			}
		}
	}
}

const matrixCIRepo = "acme/matrix-records"

func matrixCIResult(commit string) map[string]any {
	return map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-scoped@v1", "verdict": "fail", "commit": commit}
}

func requireCIResultJudgedAsItsCall(t *testing.T, rig capabilityMatrixRig, input map[string]any, want apitest.MatrixWant, status int, staged bool, beforeCall func()) []apitest.RequestTraceStatement {
	t.Helper()
	issue := matrixRecord(matrixCIChecks)
	targets := map[string]string{"issue": issue}
	response, statements := rig.TracedSend(t, rig.class, apitest.CapabilityRequest(rig.class, "dispatch_result", targets, input))
	apitest.RequireTaken(t, "check the CI result capability", response, http.StatusOK)
	if staged {
		readMode := false
		for _, statement := range statements {
			if strings.Contains(apitest.NormalizedStatement(statement.Sql), "from ci_lane_serving") {
				readMode = true
			}
		}
		if !readMode {
			t.Error("the staged capability read no stored CI serving mode")
		}
	}
	answer := apitest.DecodeBody[apitest.CapabilityAnswerForTest](t, response)
	step := apitest.OneStep(t, "the CI result capability", answer)
	if answer.Command != "dispatch_result" || answer.Decision != want.Verdict || len(answer.Gaps) != 0 ||
		step.Method != http.MethodPost || step.Route != "/api/v2/issues/{key}/results" ||
		step.Path != "/api/v2/issues/"+issue+"/results" || step.Verdict != want.Verdict ||
		step.Reason != want.Reason || step.Code != want.Code || step.Input != "" || !strings.Contains(step.Message, want.Message) {
		t.Errorf("the CI result capability answered %+v, want %s on POST /api/v2/issues/%s/results", answer, want, issue)
	}
	if want.Verdict == "at-call" && step.Message == "" {
		t.Error("the at-call CI result capability named no rule")
	}
	if beforeCall != nil {
		beforeCall()
	}
	call := rig.MakeCall(t, rig.class, "dispatch_result", callArguments(targets, input), nil)
	code := ""
	if status >= http.StatusBadRequest {
		code = want.Code
	}
	if call.Status != status || call.Code != code {
		t.Fatalf("the paired CI result call answered %d %s, want %d %s", call.Status, call.Body, status, code)
	}
	apitest.RequireStepAsCall(t, "the CI result capability", step, call, want)
	return statements
}

func requireCIAbsencesStored(t *testing.T, twin *testserver.BrokerTokenRig, commit string, want int) {
	t.Helper()
	var total, absent int
	err := twin.Database.Pool.QueryRow(t.Context(), `select count(*),
		count(*) filter (where ci_absent and commit_repo = $3)
		from check_results where issue_key = $1 and check_block_id = 'scoped' and commit_sha = $2`,
		matrixRecord(matrixCIChecks), commit, matrixCIRepo).Scan(&total, &absent)
	if err != nil || total != want || absent != want {
		t.Fatalf("stored %d results, %d with verified absence in %s at %s (%v), want %d of each",
			total, absent, matrixCIRepo, commit, err, want)
	}
}

func TestCapabilityAndResultRefuseCIAbsenceWhileAReceiptIsHeld(t *testing.T) {
	fillCapabilityMatrixAlone(t, "records")
	t.Parallel()
	_, url := testnats.Start(t)
	takeRequests := testnats.WatchJetStreamRequests(t, url)
	client, err := envoybustest.Connect([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	js := client.JS()
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	ack, err := js.Publish(cievidence.ReceiptsSubjectPrefix+"acme.matrix-records.check_run.completed", []byte("receipt not yet seen by Dispatch"))
	if err != nil || ack == nil || ack.Stream != cievidence.ReceiptsStream {
		t.Fatalf("store receipt: ack=%+v, error=%v", ack, err)
	}
	sub, err := js.PullSubscribe(cievidence.ReceiptsSubjects, "", natsgo.Bind(cievidence.ReceiptsStream, cievidence.ReceiptsDurable))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	held, err := sub.Fetch(1, natsgo.MaxWait(5*time.Second))
	if err != nil || len(held) != 1 {
		t.Fatalf("hold receipt: got %d messages, error=%v", len(held), err)
	}
	info, err := js.ConsumerInfo(cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil || info.NumPending != 0 || info.NumAckPending != 1 || info.AckFloor.Stream >= ack.Sequence {
		t.Fatalf("receipt %d must be delivered but unacknowledged: %+v, error=%v", ack.Sequence, info, err)
	}
	wantConsumerInfo := "$JS.API.CONSUMER.INFO." + cievidence.ReceiptsStream + "." + cievidence.ReceiptsDurable
	if seen := takeRequests(); !slices.ContainsFunc(seen, func(r testnats.JetStreamRequest) bool { return r.Subject == wantConsumerInfo }) {
		t.Fatalf("wire control missed %s: %v", wantConsumerInfo, seen)
	}

	var githubCalls atomic.Int64
	family := capabilityMatrixFamilies["records"]
	family.options = func(t *testing.T) testserver.TestServerOptions {
		return matrixRecordsServers(t, &githubCalls)
	}
	rig := newCapabilityMatrixRig(t, family, "browser")
	githubCalls.Store(0)
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		ci := apitest.NewCIRecordRig(t)
		ci.Attach(twin.Database.Pool)
		ci.W().Head(cieventstest.Run{Repo: matrixCIRepo, SHA: apitest.NewHeadCommit, Name: "lint", ID: 32, SuiteID: 302,
			Conclusion: "success", StartedAt: apitest.CiTime(t, apitest.CiRunStartedAt), CompletedAt: apitest.CiTime(t, apitest.CiRunCompletedAt)})
		api.ServerDepsForTest(twin.Served).CIEvidence = cievents.NewServingReader(twin.Database.Pool, nil)
	}
	t.Run("ordinary result skips receipt synchronization", func(t *testing.T) {
		issue := matrixRecord(matrixCIChecks)
		input := map[string]any{
			"check":   "dispatch://" + issue + "/artifact/verification-md#b-k1@v1",
			"verdict": "fail", "commit": apitest.HeadCommit,
		}
		response, statements := rig.TracedSend(t, rig.class, apitest.CapabilityRequest(rig.class, "dispatch_result",
			map[string]string{"issue": issue}, input))
		answer := apitest.DecodeBody[apitest.CapabilityAnswerForTest](t, response)
		step := apitest.OneStep(t, "the ordinary result capability", answer)
		if step.Code != "RESULT_COMMIT_UNKNOWN" {
			t.Fatalf("ordinary result capability = %+v, want RESULT_COMMIT_UNKNOWN", step)
		}
		apitest.RequireCapabilityReadOnlyTransaction(t, "dispatch_result", statements)
		for _, statement := range statements {
			if statement.Sql == cievents.ReceiptReadStartSQL || statement.Sql == cievents.ReceiptFetchOutcomeSQL {
				t.Errorf("ordinary result checked receipt coverage with %q", statement.Sql)
			}
		}
	})
	want := apitest.WantDenied("CHECK_PROVED_BY_CI")
	want.Message = "Dispatch has not processed every CI receipt stored at the broker"
	checkBudget := func(path string) {
		t.Helper()
		requests, calls := takeRequests(), githubCalls.Swap(0)
		t.Logf("%s: hub=%d GitHub=%d", path, len(requests), calls)
		if len(requests) != 0 || calls != 0 {
			t.Errorf("%s made unexpected requests: hub=%v GitHub=%d", path, requests, calls)
		}
	}
	statements := requireCIResultJudgedAsItsCall(t, rig, matrixCIResult(apitest.NewHeadCommit), want, http.StatusConflict, false, func() {
		checkBudget("CI absence capability check")
	})
	first := apitest.CheckBegins(statements)
	afterFirst := statements[first+1:]
	final := apitest.CheckBegins(afterFirst)
	if first < 0 || final < 0 {
		t.Fatalf("the eligible result check did not reopen its read snapshot after receipt synchronization: %+v", statements)
	}
	var clockReads, checkpointReads int
	for _, statement := range afterFirst[:final] {
		switch statement.Sql {
		case cievents.ReceiptReadStartSQL:
			clockReads++
		case cievents.ReceiptFetchOutcomeSQL:
			checkpointReads++
		}
	}
	if clockReads != 1 || checkpointReads != 1 {
		t.Errorf("CI absence capability prelude ran %d clock reads and %d checkpoint reads, want one each", clockReads, checkpointReads)
	}
	t.Logf("CI absence capability synchronization: db=%d", clockReads+checkpointReads)
	checkBudget("CI-absent result write")
	response := rig.Check.Serve(rig.class.Request(t, http.MethodGet, "/api/v1/issues/"+matrixRecord(matrixCIChecks)+"/results", nil))
	apitest.RequireTaken(t, "read results while the CI receipt is held", response, http.StatusOK)
	if !strings.Contains(response.Body.String(), want.Message) {
		t.Errorf("results did not report the incomplete receipt record: %s", response.Body)
	}
	checkBudget("results request")
	requireCIAbsencesStored(t, rig.Check, apitest.NewHeadCommit, 0)
	requireCIAbsencesStored(t, rig.Call, apitest.NewHeadCommit, 0)
}

func TestCapabilityResultCIAbsenceStoredState(t *testing.T) {
	fillCapabilityMatrixAlone(t, "records")
	t.Parallel()
	issue := matrixRecord(matrixCIChecks)
	for _, reader := range []struct {
		name   string
		staged bool
	}{
		{name: "default"},
		{name: "store-value"},
		{name: "store-pointer"},
		{name: "staged-event", staged: true},
	} {
		t.Run(reader.name, func(t *testing.T) {
			t.Parallel()
			family := capabilityMatrixFamilies["records"]
			family.options = func(t *testing.T) testserver.TestServerOptions {
				options := matrixRecordsServers(t, nil)
				options.StagedCI = reader.staged
				return options
			}
			rig := newCapabilityMatrixRig(t, family, "browser")
			twins := []*testserver.BrokerTokenRig{rig.Check, rig.Call}
			var records []*apitest.CiRecordRig
			for _, twin := range twins {
				ci := apitest.NewCIRecordRig(t)
				ci.Attach(twin.Database.Pool)
				records = append(records, ci)
				switch reader.name {
				case "store-value":
					api.ServerDepsForTest(twin.Served).CIEvidence = cievents.StoreReader{Queryer: twin.Database.Pool}
				case "store-pointer":
					api.ServerDepsForTest(twin.Served).CIEvidence = &cievents.StoreReader{Queryer: twin.Database.Pool}
				}
				if reader.staged {
					cieventstest.ServeForTest(t, twin.Database.Pool)
				}
			}
			t.Run("missing-evidence", func(t *testing.T) {
				requireCIResultJudgedAsItsCall(t, rig, matrixCIResult(apitest.NewHeadCommit), apitest.WantDenied("CHECK_PROVED_BY_CI"), http.StatusConflict, reader.staged, nil)
				requireCIAbsencesStored(t, rig.Check, apitest.NewHeadCommit, 0)
				requireCIAbsencesStored(t, rig.Call, apitest.NewHeadCommit, 0)
			})
			for index, twin := range twins {
				apitest.WriteHeadOf(t, twin.Database, matrixCIRepo, 713, issue, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
				records[index].W().Head(cieventstest.Run{Repo: matrixCIRepo, SHA: apitest.HeadCommit, Name: apitest.CiCheckRun, ID: 31, SuiteID: 301,
					Conclusion: "failure", StartedAt: apitest.CiTime(t, apitest.CiRunStartedAt), CompletedAt: apitest.CiTime(t, apitest.CiRunCompletedAt)})
			}
			t.Run("counted-evidence", func(t *testing.T) {
				requireCIResultJudgedAsItsCall(t, rig, matrixCIResult(apitest.HeadCommit), apitest.WantDenied("CHECK_PROVED_BY_CI"), http.StatusConflict, reader.staged, nil)
				requireCIAbsencesStored(t, rig.Check, apitest.HeadCommit, 0)
				requireCIAbsencesStored(t, rig.Call, apitest.HeadCommit, 0)
			})
			for _, ci := range records {
				ci.W().Head(cieventstest.Run{Repo: matrixCIRepo, SHA: apitest.NewHeadCommit, Name: "lint", ID: 32, SuiteID: 302,
					Conclusion: "success", StartedAt: apitest.CiTime(t, apitest.CiRunStartedAt), CompletedAt: apitest.CiTime(t, apitest.CiRunCompletedAt)})
			}
			t.Run("later-negative-control-rule", func(t *testing.T) {
				input := matrixCIResult(apitest.NewHeadCommit)
				input["verdict"] = "pass"
				requireCIResultJudgedAsItsCall(t, rig, input, apitest.WantRuleAtCall("NEGATIVE_CONTROL_REQUIRED"), http.StatusBadRequest, reader.staged, nil)
				requireCIAbsencesStored(t, rig.Check, apitest.NewHeadCommit, 0)
				requireCIAbsencesStored(t, rig.Call, apitest.NewHeadCommit, 0)
			})
			t.Run("settled-absence", func(t *testing.T) {
				requireCIResultJudgedAsItsCall(t, rig, matrixCIResult(apitest.NewHeadCommit), apitest.WantAllowed(), http.StatusCreated, reader.staged, nil)
				requireCIAbsencesStored(t, rig.Check, apitest.NewHeadCommit, 0)
				requireCIAbsencesStored(t, rig.Call, apitest.NewHeadCommit, 1)
			})
			apitest.RequireTaken(t, "record the check twin's prior absent-job result",
				rig.Check.Serve(rig.class.Request(t, http.MethodPost, "/api/v2/issues/"+issue+"/results", matrixCIResult(apitest.NewHeadCommit))), http.StatusCreated)
			for _, twin := range twins {
				requireCIAbsencesStored(t, twin, apitest.NewHeadCommit, 1)
				apitest.SeedExec(t, twin.Database, "the prior fallback's stored CI supersession", `update check_results
					set ci_superseded = 2, ci_superseding_run_id = 99
					where issue_key = $1 and check_block_id = 'scoped' and commit_sha = $2 and ci_absent and commit_repo = $3`,
					issue, apitest.NewHeadCommit, matrixCIRepo)
			}
			t.Run("stored-supersession", func(t *testing.T) {
				requireCIResultJudgedAsItsCall(t, rig, matrixCIResult(apitest.NewHeadCommit), apitest.WantDenied("CHECK_PROVED_BY_CI"), http.StatusConflict, reader.staged, nil)
				for _, twin := range twins {
					requireCIAbsencesStored(t, twin, apitest.NewHeadCommit, 1)
					var superseded int16
					var run int64
					err := twin.Database.Pool.QueryRow(t.Context(), `select ci_superseded, ci_superseding_run_id
						from check_results where issue_key = $1 and check_block_id = 'scoped' and commit_sha = $2`,
						issue, apitest.NewHeadCommit).Scan(&superseded, &run)
					if err != nil || superseded != 2 || run != 99 {
						t.Errorf("the stored supersession is %d by run %d (%v), want 2 by run 99", superseded, run, err)
					}
				}
			})
		})
	}
}

func TestCapabilityResultCIAbsenceOfEachEvent(t *testing.T) {
	fillCapabilityMatrixAlone(t, "records")
	t.Parallel()
	issue := matrixRecord(matrixCIChecks)
	for _, rule := range []struct {
		name, job, conclusion, block, mapRepo string
		renamed, incomplete, superseded       bool
		status                                int
	}{
		{name: "renamed-configured-skipped-job", job: "renamed", conclusion: "skipped", renamed: true, status: http.StatusCreated},
		{name: "renamed-counted-job", job: "renamed", conclusion: "failure", renamed: true, status: http.StatusConflict},
		{name: "another-repositorys-app-map", job: apitest.CiCheckRun, conclusion: "skipped", mapRepo: "acme/matrix-other", status: http.StatusConflict},
		{name: "incomplete-absence-record", job: apitest.CiCheckRun, conclusion: "skipped", incomplete: true, status: http.StatusConflict},
		{name: "whole-suite-counted-and-superseded", job: "ci", conclusion: "failure", block: "whole", superseded: true, status: http.StatusCreated},
	} {
		t.Run("event-selection/"+rule.name, func(t *testing.T) {
			t.Parallel()
			rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["records"], "browser")
			block := rule.block
			if block == "" {
				block = "scoped"
			}
			input := matrixCIResult(apitest.NewHeadCommit)
			input["check"] = "dispatch://" + issue + "/artifact/verification-md#b-" + block + "@v1"
			for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
				mapRepo := rule.mapRepo
				if mapRepo == "" {
					mapRepo = matrixCIRepo
				}
				entries := map[string][]string{}
				if rule.renamed {
					entries[apitest.CiCheckRun] = []string{rule.job}
				}
				apitest.StoreCIChecksMap(t, twin.Database, mapRepo, apitest.CiMapCommit, nil, map[string]int64{rule.job: 4242}, entries)
				ci := apitest.NewCIRecordRig(t)
				ci.Attach(twin.Database.Pool)
				lint := cieventstest.Run{Repo: matrixCIRepo, SHA: apitest.NewHeadCommit, Name: "lint", ID: 41, SuiteID: 401,
					Conclusion: "success", StartedAt: apitest.CiTime(t, apitest.CiRunStartedAt), CompletedAt: apitest.CiTime(t, apitest.CiRunCompletedAt)}
				job := cieventstest.Run{Repo: matrixCIRepo, SHA: apitest.NewHeadCommit, Name: rule.job, ID: 42, SuiteID: 402, AppID: 4242,
					Conclusion: rule.conclusion, StartedAt: apitest.CiTime(t, apitest.CiRunStartedAt), CompletedAt: apitest.CiTime(t, apitest.CiRunCompletedAt)}
				ci.W().Head(lint, job)
				if rule.incomplete {
					ci.W().Runs(cieventstest.Run{Repo: matrixCIRepo, SHA: apitest.NewHeadCommit, Name: "unit", ID: 43, SuiteID: 403,
						Conclusion: "success", StartedAt: apitest.CiTime(t, apitest.CiRunStartedAt), CompletedAt: apitest.CiTime(t, apitest.CiRunCompletedAt)})
				}
				if rule.superseded {
					apitest.RecordResultAsSession(t, twin.Handler, issue, matrixResultRecorder, apitest.ResultBody(block, "fail", apitest.NewHeadCommit, nil))
					apitest.SeedExec(t, twin.Database, "the whole-suite fallback's stored supersession", `update check_results
						set ci_superseded = 2, ci_superseding_run_id = 99
						where issue_key = $1 and check_block_id = $2 and commit_sha = $3`, issue, block, apitest.NewHeadCommit)
				}
			}
			want := apitest.WantDenied("CHECK_PROVED_BY_CI")
			stored := int64(0)
			if rule.status == http.StatusCreated {
				want = apitest.WantAllowed()
				stored = 1
			}
			requireCIResultJudgedAsItsCall(t, rig, input, want, rule.status, false, nil)
			prior := int64(0)
			if rule.superseded {
				prior = 1
			}
			for index, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
				expected := prior
				if index == 1 {
					expected += stored
				}
				if got := apitest.CountRows(t, twin.Database, `select count(*) from check_results
					where issue_key = $1 and check_block_id = $2 and commit_sha = $3 and ci_absent and commit_repo = $4`,
					issue, block, apitest.NewHeadCommit, matrixCIRepo); got != expected {
					t.Errorf("the result twin %d stored %d absent-job results, want %d", index, got, expected)
				}
			}
		})
	}
}

func TestCapabilityResultCIAbsenceByAnotherReader(t *testing.T) {
	fillCapabilityMatrixAlone(t, "records")
	t.Parallel()
	issue := matrixRecord(matrixCIChecks)
	t.Run("custom-reader", func(t *testing.T) {
		t.Parallel()
		rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["records"], "browser")
		var readers []*apitest.CountingCIReader
		for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
			ci := apitest.NewCIRecordRig(t)
			ci.Attach(twin.Database.Pool)
			ci.W().Head(cieventstest.Run{Repo: matrixCIRepo, SHA: apitest.NewHeadCommit, Name: "lint", ID: 32, SuiteID: 302,
				Conclusion: "success", StartedAt: apitest.CiTime(t, apitest.CiRunStartedAt), CompletedAt: apitest.CiTime(t, apitest.CiRunCompletedAt)})
			reads := &apitest.CountingCIReader{Reader: cievents.StoreReader{Queryer: twin.Database.Pool}}
			readers = append(readers, reads)
			api.ServerDepsForTest(twin.Served).CIEvidence = reads
		}
		requireCIResultJudgedAsItsCall(t, rig, matrixCIResult(apitest.NewHeadCommit), apitest.WantRuleAtCall("CHECK_PROVED_BY_CI"), http.StatusCreated, false, func() {
			for _, reads := range readers {
				if got := reads.Reads.Load(); got != 0 {
					t.Fatalf("the capability invoked the custom CI reader %d times, want none", got)
				}
			}
		})
		if readers[0].Reads.Load() != 0 || readers[1].Reads.Load() == 0 {
			t.Fatalf("custom CI reads: check=%d call=%d, want none for the capability and a configured read for the write",
				readers[0].Reads.Load(), readers[1].Reads.Load())
		}
		requireCIAbsencesStored(t, rig.Check, apitest.NewHeadCommit, 0)
		requireCIAbsencesStored(t, rig.Call, apitest.NewHeadCommit, 1)
	})
	t.Run("listener-record", func(t *testing.T) {
		t.Parallel()
		var reads atomic.Int64
		listener := &apitest.ListenerBridgeFixture{Repository: matrixCIRepo, Commit: apitest.HeadCommit, BeforeRead: func(context.Context) {
			reads.Add(1)
		}}
		state := cirecord.State{Owner: "acme", Repo: "matrix-records", Number: "70", SHA: apitest.HeadCommit, RunsWhole: true}
		state.SettledHash = state.Hash()
		listener.Set(state, true, nil)
		family := capabilityMatrixFamilies["records"]
		family.options = func(t *testing.T) testserver.TestServerOptions {
			options := matrixRecordsServers(t, nil)
			options.StagedCI, options.CiRecords = true, listener
			return options
		}
		rig := newCapabilityMatrixRig(t, family, "browser")
		for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
			apitest.WriteHeadOf(t, twin.Database, matrixCIRepo, 70, issue, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
			ci := apitest.NewCIRecordRig(t)
			ci.Attach(twin.Database.Pool)
			ci.W().Head(cieventstest.Run{Repo: matrixCIRepo, SHA: apitest.HeadCommit, Name: apitest.CiCheckRun, ID: 31, SuiteID: 301,
				Conclusion: "failure", StartedAt: apitest.CiTime(t, apitest.CiRunStartedAt), CompletedAt: apitest.CiTime(t, apitest.CiRunCompletedAt)})
			if err := cievents.SetServing(t.Context(), twin.Database.Pool, 1, false); err != nil {
				t.Fatalf("select listener CI serving: %v", err)
			}
		}
		requireCIResultJudgedAsItsCall(t, rig, matrixCIResult(apitest.HeadCommit), apitest.WantRuleAtCall("CHECK_PROVED_BY_CI"), http.StatusCreated, true, func() {
			if got := reads.Load(); got != 0 {
				t.Fatalf("the capability invoked the listener %d times, want none", got)
			}
		})
		if reads.Load() == 0 {
			t.Fatal("the real write invoked no configured listener")
		}
		requireCIAbsencesStored(t, rig.Check, apitest.HeadCommit, 0)
		requireCIAbsencesStored(t, rig.Call, apitest.HeadCommit, 1)
		t.Run("unsettled-record", func(t *testing.T) {
			unsettled := state
			unsettled.SettledHash = ""
			listener.Set(unsettled, true, nil)
			before := reads.Load()
			requireCIResultJudgedAsItsCall(t, rig, matrixCIResult(apitest.HeadCommit), apitest.WantRuleAtCall("CHECK_PROVED_BY_CI"), http.StatusConflict, true, func() {
				if got := reads.Load(); got != before {
					t.Fatalf("the capability invoked the listener %d times, want none", got-before)
				}
			})
		})
	})
	t.Run("without-listener-bucket", func(t *testing.T) {
		t.Parallel()
		family := capabilityMatrixFamilies["records"]
		family.options = func(t *testing.T) testserver.TestServerOptions {
			options := matrixRecordsServers(t, nil)
			options.StagedCI = true
			return options
		}
		rig := newCapabilityMatrixRig(t, family, "browser")
		for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
			api.ServerDepsForTest(twin.Served).CIRecords = nil
			ci := apitest.NewCIRecordRig(t)
			ci.Attach(twin.Database.Pool)
			if err := cievents.SetServing(t.Context(), twin.Database.Pool, 1, false); err != nil {
				t.Fatalf("select listener CI serving without a bucket: %v", err)
			}
		}
		row := capabilityMatrixCase{
			tool: "dispatch_result", state: "a-pinned-ci-check-with-no-listener-bucket", route: "POST /api/v2/issues/{key}/results", traced: true,
			targets: map[string]string{"issue": issue}, policy: matrixCIResult(apitest.NewHeadCommit),
			want: matrixRecordsWant(apitest.MatrixWant{Verdict: "denied", Code: "CHECK_PROVED_BY_CI",
				Message: "Dispatch runs with no CI bucket, so it holds no verified listener record"}),
		}
		requireCIResultJudgedAsItsCall(t, rig, row.policy, matrixWantOf(row, rig.class), http.StatusConflict, true, nil)
		requireCIAbsencesStored(t, rig.Check, apitest.NewHeadCommit, 0)
		requireCIAbsencesStored(t, rig.Call, apitest.NewHeadCommit, 0)
	})
}

func TestCapabilityResultCIReadFailureKeepsItsMappedRefusal(t *testing.T) {
	fillCapabilityMatrixAlone(t, "records")
	t.Parallel()
	rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["records"], "browser")
	issue := matrixRecord(matrixCIChecks)
	targets := map[string]string{"issue": issue}
	policy := map[string]any{
		"check": "dispatch://" + issue + "/artifact/verification-md#b-scoped@v1", "verdict": "fail", "commit": apitest.NewHeadCommit,
	}
	api.ServerDepsForTest(rig.Check.Served).Store = storetest.Reopened(t, rig.Check.Database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["lock_timeout"] = "200ms"
		config.ConnConfig.Tracer = apitest.RequestTracer{}
	})
	holder, err := rig.Check.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the CI record's lock holder: %v", err)
	}
	defer func() { _ = holder.Rollback(t.Context()) }()
	if _, err := holder.Exec(t.Context(), `lock table ci_check_runs in access exclusive mode`); err != nil {
		t.Fatalf("hold the CI record against reads: %v", err)
	}

	trace := &apitest.RequestTrace{}
	request := rig.class.Request(t, http.MethodPost, apitest.CapabilityChecksPath, apitest.CapabilityRequest(rig.class, "dispatch_result", targets, policy))
	response := rig.Check.Serve(request.WithContext(context.WithValue(request.Context(), apitest.RequestTraceKey{}, trace)))
	apitest.RequireTaken(t, "check a result whose CI record read fails", response, http.StatusOK)
	answer := apitest.DecodeBody[apitest.CapabilityAnswerForTest](t, response)
	step := apitest.OneStep(t, "the failed CI record read", answer)
	if answer.Decision != "denied" || len(answer.Gaps) != 0 || step.Verdict != "denied" ||
		step.Method != http.MethodPost || step.Route != "/api/v2/issues/{key}/results" ||
		step.Path != "/api/v2/issues/"+issue+"/results" || step.Code != "CHECK_PROVED_BY_CI" ||
		step.Reason != "" || step.Input != "" || strings.Contains(step.Message, "lock timeout") {
		t.Errorf("the failed CI record read answered %+v, want denied CHECK_PROVED_BY_CI without the lock timeout", answer)
	}
	statements := trace.Read()
	begun := apitest.CheckBegins(statements)
	if begun < 0 {
		t.Fatalf("the failed CI record check began no transaction: %+v", statements)
	}
	if begin := statements[begun]; apitest.NormalizedStatement(begin.Sql) != "begin isolation level repeatable read read only" ||
		begin.Before != 'I' || begin.After != 'T' {
		t.Errorf("the failed CI record check began %+v, want a healthy read-only repeatable-read transaction", begin)
	}
	failed := -1
	for i, statement := range statements {
		if strings.Contains(apitest.NormalizedStatement(statement.Sql), "from ci_check_runs") {
			if statement.Before != 'T' || statement.After != 'E' {
				t.Errorf("the blocked CI record read ran %+v, want transaction status T -> E", statement)
			}
			failed = i
			break
		}
	}
	if failed < 0 {
		t.Fatalf("the capability made no CI record read: %+v", statements)
	}
	if after := statements[failed+1:]; len(after) != 1 || apitest.NormalizedStatement(after[0].Sql) != "rollback" ||
		after[0].Before != 'E' || after[0].After != 'I' {
		t.Errorf("after its failed CI record read the capability ran %+v, want only rollback from E -> I", after)
	}

	call := rig.Check.Serve(rig.class.Request(t, http.MethodPost, "/api/v2/issues/"+issue+"/results", policy))
	apitest.RequireTaken(t, "record a result whose CI record read fails", call, http.StatusConflict)
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, call)
	if refusal.Code != "CHECK_PROVED_BY_CI" || strings.Contains(refusal.Error, "lock timeout") || step.Message != refusal.Error {
		t.Errorf("the real result call answered %s, want the capability's CHECK_PROVED_BY_CI refusal %q", call.Body, step.Message)
	}
	if stored := apitest.CountRows(t, rig.Check.Database, `select count(*) from check_results
		where issue_key = $1 and check_block_id = 'scoped' and commit_sha = $2`, issue, apitest.NewHeadCommit); stored != 0 {
		t.Errorf("the failed CI record read stored %d results, want none", stored)
	}
}

func TestResultCheckMappedRefusalsRespectTheOriginalViewer(t *testing.T) {
	fillCapabilityMatrixAlone(t, "records")
	t.Parallel()
	matrix := newCapabilityMatrixRig(t, capabilityMatrixFamilies["records"], "project-scoped-unseen")
	rig, caller := matrix.CapabilityRig, matrix.class
	browser := rig.Class(t, "browser")
	parent, child := matrixRecordsPrivate+"-1", matrixUnlinked(matrixUnlinkedChecks)
	var order []string
	if err := rig.Check.Database.Pool.QueryRow(t.Context(), `select array_agg(key order by key) from issues where key = any($1)`,
		[]string{parent, child}).Scan(&order); err != nil || len(order) != 2 || order[0] != parent {
		t.Fatalf("the check candidates sort as %v (%v), want the private parent %s first", order, err, parent)
	}
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		apitest.SeedExec(t, twin.Database, "the public child's private parent", `update issues set parent_key = $2 where key = $1`, child, parent)
		apitest.SeedExec(t, twin.Database, "the Verification approval gates", `update projects set gated_steps = $2 where key = any($1)`,
			[]string{matrixRecordsPrivate, matrixRecordsUnlinked}, []string{model.GatedStepCriteria})
		for _, key := range []string{parent, child} {
			var artifact string
			if err := twin.Database.Pool.QueryRow(t.Context(), `select a.id::text from artifacts a
				join document_blocks b on b.artifact_id = a.id and b.block_id = 'k1' and b.type = 'check'
				where a.issue_key = $1 and a.slug = 'verification-md'`, key).Scan(&artifact); err != nil {
				t.Fatalf("read %s's indexed check document: %v", key, err)
			}
			apitest.RequireTaken(t, "approve "+key+"'s Verification", twin.Serve(browser.Request(t, http.MethodPost,
				"/api/v1/artifacts/"+artifact+"/reviews", map[string]any{"state": "approved"})), http.StatusCreated)
		}
	}
	for _, schemas := range []struct {
		name          string
		parent, child int
		hidden        bool
	}{
		{name: "different newer schemas", parent: pmdoc.SchemaVersion() + 2, child: pmdoc.SchemaVersion() + 1, hidden: true},
		{name: "identical newer schemas", parent: pmdoc.SchemaVersion() + 1, child: pmdoc.SchemaVersion() + 1},
	} {
		t.Run(schemas.name, func(t *testing.T) {
			for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
				for _, declaration := range []struct {
					issue   string
					version int
				}{{parent, schemas.parent}, {child, schemas.child}} {
					apitest.SeedExec(t, twin.Database, "the approved schema declaration of "+declaration.issue, `
						insert into artifact_version_forms (version_id, schema_version)
						select v.id, $2::integer from artifact_versions v join artifacts a on a.id = v.artifact_id
						where a.issue_key = $1 and a.slug = 'verification-md'
						  and v.number = (select max(number) from artifact_versions where artifact_id = a.id)
						on conflict (version_id) do update set schema_version = excluded.schema_version`, declaration.issue, declaration.version)
				}
			}
			for _, route := range []struct {
				name, pattern string
				policy        map[string]any
			}{
				{name: "ordinary", pattern: "/api/v2/issues/{key}/results",
					policy: map[string]any{"check": "k1", "verdict": "fail", "commit": apitest.NewHeadCommit}},
				{name: "carry", pattern: "/api/v2/issues/{key}/result-carries",
					policy: map[string]any{"check": "k1", "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason}},
			} {
				t.Run(route.name, func(t *testing.T) {
					targets := map[string]string{"issue": child}
					answer := rig.TracedAsk(t, caller, "dispatch_result", targets, route.policy)
					step := apitest.OneStep(t, route.name, answer)
					call := rig.MakeCall(t, caller, "dispatch_result", callArguments(targets, route.policy), nil)
					var refusal apitest.RefusalAnswer
					if err := json.Unmarshal([]byte(call.Body), &refusal); err != nil {
						t.Fatalf("read the paired call's refusal: %v", err)
					}
					if call.Status != http.StatusConflict || call.Code != "DOC_NEWER_CONTENT" ||
						!strings.Contains(refusal.Error, fmt.Sprintf("the version declares schema version %d,", schemas.parent)) ||
						!strings.Contains(refusal.Error, fmt.Sprintf("this build reads schema version %d and below", pmdoc.SchemaVersion())) {
						t.Fatalf("the paired call answered %d %s, want 409 DOC_NEWER_CONTENT for the private parent's schema %d",
							call.Status, call.Body, schemas.parent)
					}
					if schemas.hidden {
						apitest.RequireUnreadableStep(t, route.name, answer, http.MethodPost, route.pattern)
					} else if answer.Decision != "denied" || len(answer.Gaps) != 0 ||
						step.Method != http.MethodPost || step.Route != route.pattern ||
						step.Path != strings.ReplaceAll(route.pattern, "{key}", child) ||
						step.Verdict != "denied" || step.Code != refusal.Code || step.Message != refusal.Error {
						t.Errorf("the check answered %+v, want the paired call's identical refusal %d %s", answer, call.Status, call.Body)
					}
				})
			}
		})
	}
}

func matrixRecordsServers(t *testing.T, calls *atomic.Int64) testserver.TestServerOptions {
	t.Helper()
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		http.NotFound(w, r)
	}})
	return testserver.TestServerOptions{App: &auth.AppConfig{ClientID: "Iv1.matrix-records", PEM: apitest.FixtureAppPEM(t)}, GithubAPIBase: github}
}

func fillCapabilityMatrixRecords(t *testing.T, fill capabilityMatrixFill) error {
	for _, project := range []string{matrixRecords, matrixRecordsPrivate, matrixRecordsSourced, matrixRecordsUnlinked} {
		apitest.RequireTaken(t, "create project "+project, fill.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	parent := apitest.CreatedIssue(t, "file the private parent", fill.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixRecordsPrivate, "title": "A private parent whose check k1 a child shares", "force": true,
	}))
	for number, issue := range []map[string]any{
		matrixResults:             {"title": "An issue whose results the matrix retracts"},
		matrixSharedCheck:         {"title": "A child whose check k1 its private parent shares", "parent": parent.Key},
		matrixHandoffs:            {"title": "An issue the matrix writes handoffs on"},
		matrixClosedHandoffs:      {"title": "A closed issue the matrix writes a handoff on"},
		matrixLenses:              {"title": "An issue the matrix invokes lenses on", "spec": "An opening paragraph.\n"},
		matrixPrivateCheckResults: {"title": "A child of the private parent that holds no check of its own", "parent": parent.Key},
		matrixCIChecks:            {"title": "An issue whose check c1 CI proves"},
		matrixApprovedParent:      {"title": "A parent whose child's Verification a person approved"},
		matrixApprovedChecks:      {"title": "A child whose approved Verification holds the check c1 CI proves", "parent": matrixRecord(matrixApprovedParent)},
		matrixNewerApprovedChecks: {"title": "A child whose approved Verification version a newer build wrote", "parent": matrixRecord(matrixApprovedParent)},
		matrixCarryResults:        {"title": "An issue whose standing pass the matrix carries"},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixRecords, true
		if created := apitest.CreatedIssue(t, "file "+matrixRecord(number), fill.AsPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixRecord(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixRecord(number))
		}
	}
	for _, key := range []string{matrixRecord(matrixResults), matrixRecord(matrixSharedCheck), matrixRecord(matrixCarryResults), parent.Key} {
		checks := apitest.TwoChecks
		if key == matrixRecord(matrixCarryResults) {
			checks += "\n:::check{#blank-control}\nThe guard refuses a missing proof.\n:::\n"
		}
		apitest.UploadDocument(t, fill.handler, "/api/v1/issues/"+key, "verification.md", checks)
	}
	apitest.UploadDocument(t, fill.handler, "/api/v1/issues/"+matrixRecord(matrixCIChecks), "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept)+"\n"+
		apitest.CiCheckBlock("scoped", apitest.CiCheckKept+` ci_repo="acme/matrix-records"`)+"\n"+
		apitest.CiCheckBlock("whole", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="ci" ci_repo="acme/matrix-records"`)+"\n"+apitest.TwoChecks+
		"\n:::check{#production when=\"after_merge\" subject=\"production\"}\nProduction answers.\n:::\n"+
		"\n:::check{#graph when=\"after_merge\" subject=\"graph\"}\nThe graph answers.\n:::\n")
	approved := apitest.UploadDocument(t, fill.handler, "/api/v1/issues/"+matrixRecord(matrixApprovedChecks), "verification.md", apitest.CiCheckBlock("c1", apitest.CiCheckKept)+"\n"+apitest.TwoChecks)
	apitest.ReviewDocument(t, fill.handler, approved.Artifact.ID, "alice", "approved", "")
	newer := apitest.UploadDocument(t, fill.handler, "/api/v1/issues/"+matrixRecord(matrixNewerApprovedChecks), "verification.md", apitest.TwoChecks)
	apitest.ReviewDocument(t, fill.handler, newer.Artifact.ID, "alice", "approved", "")
	for number, issue := range []map[string]any{
		matrixUnlinkedChecks:      {"title": "An issue of a project that names no repository, whose checks the matrix records on"},
		matrixUnlinkedClosedChild: {"title": "A closed child that records results on its parent's checks", "parent": matrixUnlinked(matrixUnlinkedChecks)},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixRecordsUnlinked, true
		if created := apitest.CreatedIssue(t, "file "+matrixUnlinked(number), fill.AsPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixUnlinked(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixUnlinked(number))
		}
	}
	apitest.UploadDocument(t, fill.handler, "/api/v1/issues/"+matrixUnlinked(matrixUnlinkedChecks), "verification.md", apitest.TwoChecks+
		"\n:::check{#after when=\"after_merge\"}\nThe merged service answers.\n:::\n"+
		"\n:::check{#blank-control}\nThe guard refuses a missing proof.\n:::\n")
	apitest.RequireTaken(t, "close "+matrixUnlinked(matrixUnlinkedClosedChild), fill.AsPerson(t, http.MethodPatch,
		"/api/v1/issues/"+matrixUnlinked(matrixUnlinkedClosedChild), map[string]any{"status": "done"}), http.StatusOK)
	privateChild := apitest.CreatedIssue(t, "file a private child of a public check", fill.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixRecordsPrivate, "title": "A private issue whose check belongs to a public project", "parent": matrixRecord(matrixResults), "force": true,
	}))
	apitest.RecordResultAsSession(t, fill.handler, privateChild.Key, matrixResultRecorder, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
	privateRetracted := apitest.RecordResultAsSession(t, fill.handler, privateChild.Key, matrixResultRecorder, apitest.ResultBody("k1", "fail", apitest.HeadCommit, nil))
	apitest.RequireTaken(t, "retract a private result of a public check", fill.AsPerson(t, http.MethodPut, "/api/v2/results/"+privateRetracted.ID+"/state", map[string]any{
		"state": "retracted", "reason": matrixRetractedReason,
	}), http.StatusOK)
	apitest.RecordResultAsSession(t, fill.handler, matrixRecord(matrixResults), matrixResultRecorder, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
	retracted := apitest.RecordResultAsSession(t, fill.handler, matrixRecord(matrixResults), matrixResultRecorder, apitest.ResultBody("k1", "fail", apitest.HeadCommit, nil))
	apitest.RequireTaken(t, "retract a result", fill.AsPerson(t, http.MethodPut, "/api/v2/results/"+retracted.ID+"/state", map[string]any{
		"state": "retracted", "reason": matrixRetractedReason,
	}), http.StatusOK)
	apitest.RecordResultAsSession(t, fill.handler, parent.Key, matrixResultRecorder, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
	apitest.RecordResultAsSession(t, fill.handler, matrixRecord(matrixPrivateCheckResults), matrixResultRecorder, apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil))
	for _, key := range []string{matrixRecord(matrixCarryResults), parent.Key, matrixRecord(matrixApprovedChecks)} {
		apitest.RecordResultAsSession(t, fill.handler, key, matrixResultRecorder, apitest.ResultBody("k1", "pass", apitest.FormerA, nil))
	}
	for _, key := range []string{matrixRecord(matrixCarryResults), matrixUnlinked(matrixUnlinkedChecks)} {
		source := apitest.RecordResultAsSession(t, fill.handler, key, matrixResultRecorder, apitest.ResultBody("blank-control", "pass", apitest.FormerA, nil))
		if err := fill.Exec("the historical source pass's control on "+key,
			`update check_results set negative_control = '' where id = $1`, source.ID); err != nil {
			return err
		}
	}
	for number, key := range []string{matrixRecord(matrixCarryResults), parent.Key, matrixRecord(matrixApprovedChecks), matrixUnlinked(matrixUnlinkedChecks)} {
		apitest.WriteHeadOf(t, fill.database, "acme/matrix-records", 700+number, key, apitest.PrEventOf("opened", apitest.FormerC, 0))
		apitest.WriteHeadOf(t, fill.database, "acme/matrix-records", 700+number, key, apitest.PushOf(apitest.FormerC, apitest.FormerA, 10))
		apitest.WriteHeadOf(t, fill.database, "acme/matrix-records", 700+number, key, apitest.PushOf(apitest.FormerA, apitest.NewHeadCommit, 20))
	}
	apitest.WriteHeadOf(t, fill.database, "acme/matrix-records", 710, matrixRecord(matrixCarryResults), apitest.PrEventOf("opened", apitest.StrayCommit, 0))
	apitest.WriteHeadOf(t, fill.database, "acme/matrix-records", 711, matrixRecord(matrixCIChecks), apitest.PrEventOf("opened", apitest.NewHeadCommit, 0))
	apitest.WriteHeadOf(t, fill.database, "acme/matrix-other", 712, matrixRecord(matrixCIChecks), apitest.PrEventOf("opened", apitest.NewHeadCommit, 0))
	apitest.RequireTaken(t, "close "+matrixRecord(matrixClosedHandoffs), fill.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+matrixRecord(matrixClosedHandoffs), map[string]any{"status": "done"}), http.StatusOK)
	notes := apitest.UploadDocument(t, fill.handler, "/api/v1/issues/"+matrixRecord(matrixLenses), "notes.md", "# Notes\n\nA document an earlier build deleted.\n")
	for _, statement := range []struct {
		what, sql string
		args      []any
	}{
		{"the default repository of " + matrixRecords, `update projects set default_repo = 'acme/matrix-records' where key = $1`, []any{matrixRecords}},
		{"a delivery-rank setting no project holds", `insert into project_rank_orders (project_key) values ('MXRECS')`, nil},
		{"the signed-in assignee", `insert into people (email) values ($1) on conflict do nothing`, []any{matrixRecordsAssignee}},
		{"the restricted assignee", `insert into people (email, member_kind) values ($1, 'restricted') on conflict do nothing`, []any{matrixRecordsRestricted}},
		{"an architecture source", `insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values ($1, 'acme/matrix-architecture', 'main', 1, $2::jsonb)`,
			[]any{matrixRecordsSourced, `{"kind": "user", "id": "` + apitest.BrokerTestPerson + `"}`}},
		{"the deleted mark of a document", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1::uuid, now(), $2::jsonb)`,
			[]any{notes.Artifact.ID, `{"kind": "user", "id": "` + apitest.BrokerTestPerson + `"}`}},
		{"the schema version a newer build declared on an approved Verification version", `insert into artifact_version_forms (version_id, schema_version)
			select id, $2::integer from artifact_versions
			where artifact_id = $1::uuid and number = (select max(number) from artifact_versions where artifact_id = $1::uuid)
			on conflict (version_id) do update set schema_version = excluded.schema_version`, []any{newer.Artifact.ID, pmdoc.SchemaVersion() + 1}},
	} {
		if err := fill.Exec(statement.what, statement.sql, statement.args...); err != nil {
			return err
		}
	}
	if err := writeMatrixLenses(t, fill); err != nil {
		return err
	}
	apitest.RequireTaken(t, "take a lens gone", fill.AsPerson(t, http.MethodPost, apitest.StatePath(matrixRecord(matrixLenses), core.LensAddressForTest(matrixGoneLens), "state"), map[string]any{"state": "gone"}), http.StatusOK)
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixRecordsPrivate, apitest.BrokerTestPerson, by); err != nil {
		return err
	}
	if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixRecordsPrivate, model.ProjectPrivate, by); err != nil {
		return err
	}
	if err := tx.Commit(fill.ctx); err != nil {
		return err
	}
	for _, each := range capabilityMatrixRecordsCases {
		for name, statement := range each.lookup {
			var id string
			if err := fill.database.Pool.QueryRow(fill.ctx, statement).Scan(&id); err != nil {
				return fmt.Errorf("look up the %s of %s/%s: %w", name, each.tool, each.state, err)
			}
		}
	}
	return nil
}

func writeMatrixLenses(t *testing.T, fill capabilityMatrixFill) error {
	t.Helper()
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	person, key := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}, matrixRecord(matrixLenses)
	reader := apitest.RecordedReader(t, tx, person)
	_, on, err := issues.FindEndUnderIssueForTest(fill.ctx, tx, reader, key, matrixLensSpec)
	if err != nil {
		return err
	}
	kind, err := core.LensKindNamedForTest(fill.ctx, tx, reader, "trade-off")
	if err != nil {
		return err
	}
	at, err := core.TransactionNowForTest(fill.ctx, tx)
	if err != nil {
		return err
	}
	for id, visibility := range map[string]string{matrixAuthorLens: graphstore.VisibilityAuthor, matrixGoneLens: graphstore.VisibilityProject} {
		if _, err := core.WriteReasoningNodesForTest(fill.ctx, tx, *core.NewReasoningWriteForTest(core.ReasoningWriteFieldsForTest{
			ReasoningCaller: *core.NewReasoningCallerForTest(core.ReasoningCallerFieldsForTest{Proving: person, Recorded: person}), Issue: key, At: at,
			Nodes: []core.ReasoningNodeForTest{core.NewLensForTest(id, kind.ID, on, visibility, nil)},
		})); err != nil {
			return fmt.Errorf("write the lens %s: %w", id, err)
		}
	}
	return tx.Commit(fill.ctx)
}

var matrixRecordsGate = map[string]apitest.MatrixWant{
	"read-only-broker":   apitest.WantDenied("READ_ONLY_TOKEN"),
	"cut":                apitest.WantDenied("READ_ONLY_TOKEN"),
	"read-only-personal": apitest.WantDenied("READ_ONLY_TOKEN"),
	"results-only":       apitest.WantDenied("RESULTS_ONLY_TOKEN"),
	"approve-only":       apitest.WantDenied("APPROVE_ONLY_TOKEN"),
	"service-broker":     apitest.WantDenied("SIGN_IN_REQUIRED"),
}

var matrixDeploymentGate = map[string]apitest.MatrixWant{"project-scoped": apitest.WantDenied("PROJECT_SCOPE_DEPLOYMENT")}

func matrixRecordsWant(writer apitest.MatrixWant, byClass ...map[string]apitest.MatrixWant) func(apitest.CredentialClass) apitest.MatrixWant {
	return func(class apitest.CredentialClass) apitest.MatrixWant {
		if gate, gated := matrixRecordsGate[class.Name]; gated {
			return gate
		}
		for _, wants := range byClass {
			if want, named := wants[class.Name]; named {
				return want
			}
		}
		return writer
	}
}

var matrixOtherPersons = map[string]apitest.MatrixWant{
	"person-broker": apitest.WantDenied("RESULT_RETRACTED"), "box-sign-in": apitest.WantDenied("RESULT_RETRACTED"),
	"writing-personal": apitest.WantDenied("RESULT_RETRACTED"),
}

var matrixAtBrowser = map[string]apitest.MatrixWant{"browser": apitest.WantDenied("HANDOFF_FORBIDDEN")}

var matrixLensAuthor = map[string]apitest.MatrixWant{
	"browser": apitest.WantRuleAtCall("VISIBILITY_WIDER_THAN_PARENT"), "person-broker": apitest.WantRuleAtCall("VISIBILITY_WIDER_THAN_PARENT"),
	"project-scoped": apitest.WantRuleAtCall("VISIBILITY_WIDER_THAN_PARENT"), "box-sign-in": apitest.WantRuleAtCall("VISIBILITY_WIDER_THAN_PARENT"),
	"writing-personal": apitest.WantRuleAtCall("VISIBILITY_WIDER_THAN_PARENT"),
}

var capabilityMatrixDeployRecorderCases = []capabilityMatrixCase{
	{tool: "dispatch_deploy", state: "ungranted-recorder-program", route: "POST /api/v2/deploys", traced: true,
		policy: map[string]any{"repo": "acme/matrix-deploys", "program": "scheduler", "commit": apitest.HeadCommit},
		want: func(apitest.CredentialClass) apitest.MatrixWant {
			return apitest.MatrixWant{Verdict: "denied", Code: "DEPLOYS_ONLY_TOKEN",
				Message: "the deploy token cannot record this repository and program"}
		}},
	{tool: "dispatch_deploy", state: "granted-recorder-program", route: "POST /api/v2/deploys", traced: true,
		policy: map[string]any{"repo": "acme/matrix-deploys", "program": "worker", "commit": apitest.HeadCommit},
		want: func(apitest.CredentialClass) apitest.MatrixWant {
			return apitest.WantRuleAtCallAnswering("DEPLOY_COMMIT_UNKNOWN", http.StatusCreated)
		}},
}

var capabilityMatrixRecordsCases = []capabilityMatrixCase{
	{tool: "dispatch_result", state: "retract-a-recorded-result",
		lookup: map[string]string{"retract": matrixFreshResult}, policy: map[string]any{"reason": "The run was stale."},
		want: matrixRecordsWant(apitest.WantDenied("RETRACTION_FORBIDDEN"), matrixPersonScoped)},
	{tool: "dispatch_result", state: "setters-repeat",
		lookup: map[string]string{"retract": matrixRetractedResult}, policy: map[string]any{"reason": matrixRetractedReason},
		want: matrixRecordsWant(apitest.WantDenied("RETRACTION_FORBIDDEN"), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed()}, matrixOtherPersons)},
	{tool: "dispatch_result", state: "setters-repeat-without-the-reason",
		lookup:   map[string]string{"retract": matrixRetractedResult},
		withheld: map[string]any{"reason": "Another reason altogether."},
		want:     matrixRecordsWant(apitest.WantDenied("RETRACTION_FORBIDDEN"), map[string]apitest.MatrixWant{"browser": apitest.WantRuleAtCall("RESULT_RETRACTED")}, matrixOtherPersons)},
	{tool: "dispatch_result", state: "retract-a-missing-result",
		targets: map[string]string{"retract": capabilityMissingID}, policy: map[string]any{"reason": "No run recorded it."},
		want:   matrixRecordsWant(wantTargetHidden(), map[string]apitest.MatrixWant{"project-scoped": apitest.WantDenied("PROJECT_SCOPE")}),
		unseen: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "retract-a-private-result",
		lookup: map[string]string{"retract": matrixPrivateResult}, policy: map[string]any{"reason": "The run was stale."},
		want: matrixRecordsWant(wantTargetHidden(), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed(), "project-scoped": apitest.WantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_result", state: "retract-a-result-of-a-private-check",
		lookup: map[string]string{"retract": matrixPrivateCheckResult}, policy: map[string]any{"reason": "The run was stale."},
		want: matrixRecordsWant(wantTargetHidden(), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed(), "project-scoped": apitest.WantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_result", state: "retract-a-private-recording-of-a-public-check",
		lookup: map[string]string{"retract": matrixPrivateRecordingResult}, policy: map[string]any{"reason": "The run was stale."},
		want:   matrixRecordsWant(wantTargetHidden(), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed(), "project-scoped": apitest.WantDenied("PROJECT_SCOPE")}),
		unseen: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "retract-a-private-recording-of-a-public-check-already-retracted",
		lookup: map[string]string{"retract": matrixPrivateRecordingRetractedResult}, policy: map[string]any{"reason": matrixRetractedReason},
		want:   matrixRecordsWant(wantTargetHidden(), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed(), "project-scoped": apitest.WantDenied("PROJECT_SCOPE")}),
		unseen: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "unknown-check", route: "POST /api/v2/issues/{key}/results",
		targets: map[string]string{"issue": matrixRecord(matrixResults)}, policy: map[string]any{"check": "k9", "verdict": "fail", "commit": apitest.HeadCommit},
		want: matrixRecordsWant(apitest.WantDenied("UNKNOWN_CHECK"))},
	{tool: "dispatch_result", state: "a-pin-past-the-newest-version",
		targets: map[string]string{"issue": matrixRecord(matrixResults)},
		policy: map[string]any{"check": "dispatch://" + matrixRecord(matrixResults) + "/artifact/verification-md#b-k1@v9",
			"verdict": "fail", "commit": apitest.HeadCommit},
		want: matrixRecordsWant(apitest.WantDenied("UNKNOWN_CHECK"))},
	{tool: "dispatch_result", state: "a-pinned-check-ci-proves",
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-c1@v1",
			"verdict": "fail", "commit": apitest.HeadCommit},
		want: matrixRecordsWant(apitest.WantDenied("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "a-pinned-ci-check-with-an-ambiguous-commit", route: "POST /api/v2/issues/{key}/results", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-c1@v1",
			"verdict": "fail", "commit": apitest.NewHeadCommit},
		want: matrixRecordsWant(apitest.WantDenied("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "a-pinned-ci-check-scoped-to-one-commit-repository", route: "POST /api/v2/issues/{key}/results", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-scoped@v1",
			"verdict": "fail", "commit": apitest.NewHeadCommit},
		want: matrixRecordsWant(apitest.WantDenied("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "a-pinned-check-ci-does-not-prove",
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-k1@v1",
			"verdict": "fail", "commit": apitest.HeadCommit},
		want: matrixRecordsWant(apitest.WantRuleAtCall("RESULT_COMMIT_UNKNOWN"))},
	{tool: "dispatch_result", state: "an-unpinned-check-ci-proves-in-an-approved-verification",
		targets: map[string]string{"issue": matrixRecord(matrixApprovedChecks)},
		policy:  map[string]any{"check": "c1", "verdict": "fail", "commit": apitest.HeadCommit},
		want:    matrixRecordsWant(apitest.WantDenied("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "an-unpinned-check-in-an-approved-verification-a-newer-build-wrote",
		targets: map[string]string{"issue": matrixRecord(matrixNewerApprovedChecks)},
		policy:  map[string]any{"check": "k1", "verdict": "fail", "commit": apitest.HeadCommit},
		want:    matrixRecordsWant(apitest.WantDenied("DOC_NEWER_CONTENT"))},
	{tool: "dispatch_result", state: "a-pinned-result-on-a-closed-issue",
		targets:    map[string]string{"issue": matrixUnlinked(matrixUnlinkedClosedChild)},
		policy:     map[string]any{"check": matrixUnlinkedCheck, "verdict": "pass", "commit": apitest.HeadCommit},
		want:       matrixRecordsWant(apitest.WantDenied("ISSUE_CLOSED")),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "a-pinned-pass-with-no-negative-control",
		targets:    map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
		policy:     map[string]any{"check": matrixUnlinkedCheck, "verdict": "pass", "commit": apitest.HeadCommit},
		want:       matrixRecordsWant(apitest.WantRuleAtCall("NEGATIVE_CONTROL_REQUIRED")),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "an-after-merge-pass-with-no-negative-control",
		targets: map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixUnlinked(matrixUnlinkedChecks) + "/artifact/verification-md#b-after@v1",
			"verdict": "pass", "commit": apitest.HeadCommit, "negative_control": " \t\n"},
		want:       matrixRecordsWant(apitest.WantDenied("NEGATIVE_CONTROL_REQUIRED")),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "a-pass-with-a-negative-control",
		targets: map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
		policy: map[string]any{"check": matrixUnlinkedCheck, "verdict": "pass", "commit": apitest.HeadCommit,
			"negative_control": "Removed the guard and the test failed."},
		want:       matrixRecordsWant(apitest.WantAllowed()),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "a-pinned-result-with-a-screenshot-of-no-image",
		targets: map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
		policy: map[string]any{"check": matrixUnlinkedCheck, "verdict": "fail", "commit": apitest.HeadCommit,
			"screenshots": []any{"dispatch://" + matrixUnlinked(matrixUnlinkedChecks) + "/artifact/verification-md"}},
		want:       matrixRecordsWant(apitest.WantDenied("RESULT_INPUT")),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "a-pinned-result-the-call-records",
		targets:    map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
		policy:     map[string]any{"check": matrixUnlinkedCheck, "verdict": "fail", "commit": apitest.HeadCommit},
		want:       matrixRecordsWant(apitest.WantAllowed()),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "a-check-its-private-parent-shares", route: "POST /api/v2/issues/{key}/results", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixSharedCheck)}, policy: map[string]any{"check": "k1", "verdict": "fail", "commit": apitest.HeadCommit},
		want:   matrixRecordsWant(apitest.WantRuleAtCall("CHECK_PROVED_BY_CI"), map[string]apitest.MatrixWant{"browser": apitest.WantDenied("CHECK_AMBIGUOUS")}),
		unseen: &apitest.MatrixWant{Verdict: "at-call", Reason: "TARGET_NOT_READABLE", Status: http.StatusConflict, CallCode: "CHECK_AMBIGUOUS", Writable: true}},
	{tool: "dispatch_result", state: "a-private-parents-pinned-check", route: "POST /api/v2/issues/{key}/results", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixPrivateCheckResults)},
		policy:  map[string]any{"check": matrixPrivateCarry, "verdict": "fail", "commit": apitest.NewHeadCommit},
		want:    matrixRecordsWant(apitest.WantDenied("UNKNOWN_CHECK"), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed()}),
		unseen:  &apitest.MatrixWant{Verdict: "at-call", Reason: "TARGET_NOT_READABLE", Status: http.StatusCreated}},
	{tool: "dispatch_result", state: "an-unknown-check-beside-a-private-parent", route: "POST /api/v2/issues/{key}/results", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixSharedCheck)},
		policy:  map[string]any{"check": "k9", "verdict": "fail", "commit": apitest.HeadCommit},
		want:    matrixRecordsWant(apitest.WantDenied("UNKNOWN_CHECK")),
		unseen:  new(apitest.WantDenied("UNKNOWN_CHECK"))},
	{tool: "dispatch_result", state: "a-private-parents-check-with-an-invalid-verdict", route: "POST /api/v2/issues/{key}/results", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixPrivateCheckResults)},
		policy: map[string]any{"check": matrixPrivateCarry, "verdict": "pass", "commit": apitest.NewHeadCommit, "failed": 1,
			"negative_control": "Removed the guard and the test failed."},
		want:       matrixRecordsWant(apitest.WantDenied("RESULT_CONTRADICTS")),
		unseen:     new(apitest.WantDenied("RESULT_CONTRADICTS")),
		restricted: matrixBodyBeforeTheTarget("RESULT_CONTRADICTS")},
	{tool: "dispatch_result", state: "record",
		targets: map[string]string{"issue": matrixRecord(matrixResults)},
		policy:  map[string]any{"check": "k1", "verdict": "pass", "commit": apitest.HeadCommit, "negative_control": "Removed the guard and the test failed."},
		want:    matrixRecordsWant(apitest.WantRuleAtCall("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixRecord(matrixResults)},
		policy:  map[string]any{"check": "k2", "verdict": "fail", "commit": apitest.HeadCommit, "actor": matrixOtherSession},
		added:   map[string]any{"actor": matrixOtherSession},
		want:    matrixRecordsWant(apitest.WantRuleAtCall("CHECK_PROVED_BY_CI"), matrixProvingSession)},
	{tool: "dispatch_result", state: "carry-a-pinned-standing-pass", route: "POST /api/v2/issues/{key}/result-carries", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy:  map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:    matrixRecordsWant(apitest.WantAllowed())},
	{tool: "dispatch_result", state: "carry-a-pass-with-no-negative-control", route: "POST /api/v2/issues/{key}/result-carries", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy: map[string]any{"check": "dispatch://" + matrixRecord(matrixCarryResults) + "/artifact/verification-md#b-blank-control@v1",
			"commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason,
			"screenshots": []any{"dispatch://" + matrixRecord(matrixCarryResults) + "/artifact/verification-md"}},
		want: matrixRecordsWant(apitest.WantDenied("NEGATIVE_CONTROL_REQUIRED"))},
	{tool: "dispatch_result", state: "carry-an-approved-unpinned-standing-pass", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixApprovedChecks)},
		policy:  map[string]any{"check": "k1", "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:    matrixRecordsWant(apitest.WantAllowed())},
	{tool: "dispatch_result", state: "carry-an-unapproved-unpinned-check", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy:  map[string]any{"check": "k1", "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:    matrixRecordsWant(apitest.MatrixWant{Verdict: "at-call", Reason: "RULE_AT_CALL", Code: "CHECK_PROVED_BY_CI", Status: http.StatusCreated})},
	{tool: "dispatch_result", state: "carry-a-pinned-ci-check", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-c1@v1",
			"commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want: matrixRecordsWant(apitest.WantDenied("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "carry-an-approved-unpinned-ci-check", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixApprovedChecks)},
		policy:  map[string]any{"check": "c1", "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:    matrixRecordsWant(apitest.WantDenied("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "carry-an-approved-check-a-newer-build-wrote", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixNewerApprovedChecks)},
		policy:  map[string]any{"check": "k1", "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:    matrixRecordsWant(apitest.WantDenied("DOC_NEWER_CONTENT"))},
	{tool: "dispatch_result", state: "carry-a-pinned-production-check", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-production@v1",
			"commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want: matrixRecordsWant(apitest.WantDenied("CHECK_CANNOT_BE_CARRIED"))},
	{tool: "dispatch_result", state: "carry-a-pinned-graph-check", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-graph@v1",
			"commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want: matrixRecordsWant(apitest.WantDenied("CHECK_CANNOT_BE_CARRIED"))},
	{tool: "dispatch_result", state: "carry-with-no-standing-source-pass", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy:  map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerC, "reason": apitest.CarryReason},
		want:    matrixRecordsWant(apitest.WantDenied("CARRY_SOURCE_HAS_NO_PASS"))},
	{tool: "dispatch_result", state: "carry-from-a-different-pull-request", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy:  map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.StrayCommit, "reason": apitest.CarryReason},
		want:    matrixRecordsWant(apitest.WantDenied("CARRY_SOURCE_NOT_IN_PULL_REQUEST"))},
	{tool: "dispatch_result", state: "carry-a-private-parents-check", route: "POST /api/v2/issues/{key}/result-carries", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixPrivateCheckResults)},
		policy:  map[string]any{"check": matrixPrivateCarry, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:    matrixRecordsWant(apitest.WantDenied("UNKNOWN_CHECK"), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed()}),
		unseen:  &apitest.MatrixWant{Verdict: "at-call", Reason: "TARGET_NOT_READABLE", Status: http.StatusCreated}},
	{tool: "dispatch_result", state: "carry-a-private-parents-unpinned-check", route: "POST /api/v2/issues/{key}/result-carries", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixPrivateCheckResults)},
		policy:  map[string]any{"check": "k1", "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:    matrixRecordsWant(apitest.WantDenied("UNKNOWN_CHECK"), map[string]apitest.MatrixWant{"browser": apitest.WantRuleAtCallAnswering("CHECK_PROVED_BY_CI", http.StatusCreated)}),
		unseen:  &apitest.MatrixWant{Verdict: "at-call", Reason: "TARGET_NOT_READABLE", Status: http.StatusCreated}},
	{tool: "dispatch_result", state: "carry-a-check-its-private-parent-shares", route: "POST /api/v2/issues/{key}/result-carries", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixSharedCheck)},
		policy:  map[string]any{"check": "k1", "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:    matrixRecordsWant(apitest.WantRuleAtCall("CHECK_PROVED_BY_CI"), map[string]apitest.MatrixWant{"browser": apitest.WantDenied("CHECK_AMBIGUOUS")}),
		unseen:  &apitest.MatrixWant{Verdict: "at-call", Reason: "TARGET_NOT_READABLE", Status: http.StatusConflict, CallCode: "CHECK_AMBIGUOUS", Writable: true}},
	{tool: "dispatch_result", state: "carry-an-unknown-check", route: "POST /api/v2/issues/{key}/result-carries", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixSharedCheck)},
		policy:  map[string]any{"check": "k9", "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:    matrixRecordsWant(apitest.WantDenied("UNKNOWN_CHECK")),
		unseen:  new(apitest.WantDenied("UNKNOWN_CHECK"))},
	{tool: "dispatch_result", state: "carry-a-private-parents-check-with-no-reason", route: "POST /api/v2/issues/{key}/result-carries", traced: true,
		targets:    map[string]string{"issue": matrixRecord(matrixPrivateCheckResults)},
		policy:     map[string]any{"check": matrixPrivateCarry, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": " "},
		want:       matrixRecordsWant(apitest.WantDenied("RESULT_INPUT")),
		unseen:     new(apitest.WantDenied("RESULT_INPUT")),
		restricted: matrixBodyBeforeTheTarget("RESULT_INPUT")},
	{tool: "dispatch_result", state: "carry-a-private-parents-check-as-another-session", route: "POST /api/v2/issues/{key}/result-carries", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixPrivateCheckResults)},
		policy:  map[string]any{"check": matrixPrivateCarry, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason, "actor": matrixOtherSession},
		added:   map[string]any{"actor": matrixOtherSession},
		want:    matrixRecordsWant(apitest.WantDenied("UNKNOWN_CHECK"), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed()}, matrixProvingSession),
		unseen:  new(apitest.WantDenied("ACTOR_SESSION_MISMATCH"))},
	{tool: "dispatch_result", state: "carry-on-a-closed-issue", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixUnlinked(matrixUnlinkedClosedChild)},
		policy: map[string]any{"check": "dispatch://" + matrixUnlinked(matrixUnlinkedChecks) + "/artifact/verification-md#b-blank-control@v1",
			"commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:       matrixRecordsWant(apitest.WantDenied("ISSUE_CLOSED")),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "carry-with-a-screenshot-of-no-image", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy: map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason,
			"screenshots": []any{"dispatch://" + matrixRecord(matrixCarryResults) + "/artifact/verification-md"}},
		want: matrixRecordsWant(apitest.WantDenied("RESULT_INPUT"))},
	{tool: "dispatch_result", state: "carry-with-no-reason", route: "POST /api/v2/issues/{key}/result-carries",
		targets:    map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy:     map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": " "},
		want:       matrixRecordsWant(apitest.WantDenied("RESULT_INPUT")),
		restricted: matrixBodyBeforeTheTarget("RESULT_INPUT")},
	{tool: "dispatch_result", state: "carry-with-a-multiline-reason", route: "POST /api/v2/issues/{key}/result-carries",
		targets:    map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy:     map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": "First line.\nSecond line."},
		want:       matrixRecordsWant(apitest.WantDenied("RESULT_INPUT")),
		restricted: matrixBodyBeforeTheTarget("RESULT_INPUT")},
	{tool: "dispatch_result", state: "carry-from-the-same-commit", route: "POST /api/v2/issues/{key}/result-carries",
		targets:    map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy:     map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.NewHeadCommit, "reason": apitest.CarryReason},
		want:       matrixRecordsWant(apitest.WantDenied("RESULT_INPUT")),
		restricted: matrixBodyBeforeTheTarget("RESULT_INPUT")},
	{tool: "dispatch_result", state: "carry-from-an-invalid-commit", route: "POST /api/v2/issues/{key}/result-carries",
		targets:    map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy:     map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": "not-a-commit", "reason": apitest.CarryReason},
		want:       matrixRecordsWant(apitest.WantDenied("RESULT_INPUT")),
		restricted: matrixBodyBeforeTheTarget("RESULT_INPUT")},
	{tool: "dispatch_result", state: "carry-as-another-session", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy:  map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason, "actor": matrixOtherSession},
		added:   map[string]any{"actor": matrixOtherSession},
		want:    matrixRecordsWant(apitest.WantAllowed(), matrixProvingSession)},

	{tool: "dispatch_deploy", state: "deploy",
		policy:     map[string]any{"repo": "acme/matrix-deploys", "program": "worker", "commit": apitest.HeadCommit},
		want:       matrixRecordsWant(apitest.WantRuleAtCall("DEPLOY_COMMIT_UNKNOWN"), matrixDeploymentGate),
		restricted: new(apitest.WantDenied("RESTRICTED_MEMBER"))},

	{tool: "dispatch_project", state: "new-key",
		policy:     map[string]any{"key": "MXRECN", "name": "A project the matrix creates", "default_assignee": matrixRecordsAssignee},
		want:       matrixRecordsWant(apitest.WantAllowed(), matrixDeploymentGate),
		restricted: new(apitest.WantDenied("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "held-key",
		policy:     map[string]any{"key": matrixRecords, "name": "A project whose key is held", "default_assignee": matrixRecordsAssignee},
		want:       matrixRecordsWant(apitest.WantDenied("PROJECT_EXISTS"), matrixDeploymentGate),
		restricted: new(apitest.WantDenied("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "held-key-before-restricted-assignee",
		policy:     map[string]any{"key": matrixRecords, "name": "A held key with a restricted assignee", "default_assignee": matrixRecordsRestricted},
		want:       matrixRecordsWant(apitest.WantDenied("PROJECT_EXISTS"), matrixDeploymentGate),
		restricted: new(apitest.WantDenied("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "held-key-before-unknown-assignee",
		policy:     map[string]any{"key": matrixRecords, "name": "A held key with an unknown assignee", "default_assignee": "matrix-nobody-allowed"},
		want:       matrixRecordsWant(apitest.WantDenied("PROJECT_EXISTS"), matrixDeploymentGate),
		restricted: new(apitest.WantDenied("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "key-of-a-delivery-rank-setting",
		policy:     map[string]any{"key": "MXRECS", "name": "A project whose key a setting holds", "default_assignee": matrixRecordsAssignee},
		want:       matrixRecordsWant(apitest.WantDenied("PROJECT_EXISTS"), matrixDeploymentGate),
		restricted: new(apitest.WantDenied("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "assignee-not-allowed",
		policy:     map[string]any{"key": "MXRECX", "name": "A project for a login nobody allowed", "default_assignee": "matrix-nobody-allowed"},
		want:       matrixRecordsWant(apitest.WantDenied("ASSIGNEE_NOT_ALLOWED"), matrixDeploymentGate),
		restricted: new(apitest.WantDenied("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "restricted-assignee",
		policy:     map[string]any{"key": "MXRECR", "name": "A project a restricted member cannot own", "default_assignee": matrixRecordsRestricted},
		want:       matrixRecordsWant(apitest.WantDenied("ASSIGNEE_NOT_ALLOWED"), matrixDeploymentGate),
		restricted: new(apitest.WantDenied("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "no-default-assignee",
		policy: map[string]any{"key": "MXRECD", "name": "A project that names no default assignee"},
		want: matrixRecordsWant(apitest.WantAllowed(), matrixDeploymentGate, map[string]apitest.MatrixWant{
			"shared-agent": apitest.WantRuleAtCall("INVALID_PROJECT"), "service-token": apitest.WantRuleAtCall("INVALID_PROJECT"),
		}),
		restricted: new(apitest.WantDenied("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "actor-of-another-session",
		policy:     map[string]any{"key": "MXRECO", "name": "A project naming another session", "default_assignee": matrixRecordsAssignee, "actor": matrixOtherSession},
		added:      map[string]any{"actor": matrixOtherSession},
		want:       matrixRecordsWant(apitest.WantAllowed(), matrixDeploymentGate, matrixProvingSession),
		restricted: new(apitest.WantDenied("RESTRICTED_MEMBER"))},

	{tool: "dispatch_architecture_sync", state: "no-source",
		targets: map[string]string{"project": matrixRecords},
		want:    matrixRecordsWant(apitest.WantDenied("SOURCE_NOT_FOUND"))},
	{tool: "dispatch_architecture_sync", state: "a-source",
		targets:    map[string]string{"project": matrixRecordsSourced},
		want:       matrixRecordsWant(apitest.WantAllowed()),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_architecture_sync", state: "a-named-source",
		targets: map[string]string{"project": matrixRecordsSourced}, policy: map[string]any{"repo": "acme/matrix-architecture"},
		want:       matrixRecordsWant(apitest.WantAllowed()),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_architecture_sync", state: "a-source-the-project-lacks",
		targets: map[string]string{"project": matrixRecordsSourced}, policy: map[string]any{"repo": "acme/matrix-elsewhere"},
		want:       matrixRecordsWant(apitest.WantDenied("SOURCE_NOT_FOUND")),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_architecture_sync", state: "a-repo-of-no-owner",
		targets: map[string]string{"project": matrixRecordsSourced}, policy: map[string]any{"repo": "matrix-no-owner"},
		want:       matrixRecordsWant(apitest.WantDenied("SOURCE_INPUT")),
		restricted: new(apitest.WantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_architecture_sync", state: "missing-project",
		targets: map[string]string{"project": "MXNONE"},
		want:    matrixRecordsWant(wantTargetNotReadable(), map[string]apitest.MatrixWant{"project-scoped": apitest.WantDenied("PROJECT_SCOPE")})},

	{tool: "dispatch_handoff_write", state: "handoff",
		targets: map[string]string{"issue": matrixRecord(matrixHandoffs)}, policy: map[string]any{"phase": "implement"},
		withheld: map[string]any{"body": `{"note": "The matrix's handoff."}`},
		want:     matrixRecordsWant(apitest.WantAllowed(), matrixAtBrowser)},
	{tool: "dispatch_handoff_write", state: "closed-issue",
		targets: map[string]string{"issue": matrixRecord(matrixClosedHandoffs)}, policy: map[string]any{"phase": "implement"},
		withheld: map[string]any{"body": `{"note": "A handoff on a closed issue."}`},
		want:     matrixRecordsWant(apitest.WantDenied("ISSUE_CLOSED"), matrixAtBrowser)},
	{tool: "dispatch_handoff_write", state: "body-of-no-object",
		targets: map[string]string{"issue": matrixRecord(matrixHandoffs)}, policy: map[string]any{"phase": "implement", "body": "[1]"},
		want: matrixRecordsWant(apitest.WantDenied("HANDOFF_INPUT"), matrixAtBrowser)},
	{tool: "dispatch_handoff_write", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixRecord(matrixHandoffs)}, policy: map[string]any{"phase": "review", "actor": matrixOtherSession},
		withheld:   map[string]any{"body": `{"note": "A handoff naming another session."}`},
		added:      map[string]any{"actor": matrixOtherSession},
		want:       matrixRecordsWant(apitest.WantAllowed(), matrixAtBrowser, matrixProvingSession),
		restricted: new(wantTargetWritable())},
	{tool: "dispatch_lens", state: "on-the-spec",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, policy: map[string]any{"on": matrixLensSpec, "kind": "trade-off"},
		want: matrixRecordsWant(apitest.WantAllowed())},
	{tool: "dispatch_lens", state: "on-a-private-issue",
		targets: map[string]string{"issue": matrixRecordsPrivate + "-1"},
		policy:  map[string]any{"on": "dispatch://" + matrixRecordsPrivate + "-1/artifact/verification-md", "kind": "trade-off"},
		want:    matrixRecordsWant(wantTargetNotReadable(), map[string]apitest.MatrixWant{"browser": apitest.WantAllowed(), "project-scoped": apitest.WantDenied("PROJECT_SCOPE")}),
		unseen:  &apitest.MatrixWant{Verdict: "at-call", Reason: "TARGET_NOT_READABLE", Status: http.StatusCreated}},
	{tool: "dispatch_lens", state: "unknown-kind",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, policy: map[string]any{"on": matrixLensSpec, "kind": "matrix-no-such-kind"},
		want: matrixRecordsWant(apitest.WantDenied("INVALID_POINTER"))},
	{tool: "dispatch_lens", state: "missing-on",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, policy: map[string]any{"on": core.LensAddressForTest(matrixMissingLens), "kind": "trade-off"},
		want: matrixRecordsWant(wantTargetNotReadable())},
	{tool: "dispatch_lens", state: "missing-trigger",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)},
		policy:  map[string]any{"on": matrixLensSpec, "kind": "trade-off", "triggered_by": core.LensAddressForTest(matrixMissingLens)},
		want:    matrixRecordsWant(wantTargetNotReadable())},
	{tool: "dispatch_lens", state: "trigger-of-no-lens",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)},
		policy:  map[string]any{"on": matrixLensSpec, "kind": "trade-off", "triggered_by": matrixLensSpec},
		want:    matrixRecordsWant(apitest.WantDenied("INVALID_POINTER"))},
	{tool: "dispatch_lens", state: "gone-on",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, policy: map[string]any{"on": core.LensAddressForTest(matrixGoneLens), "kind": "trade-off"},
		want: matrixRecordsWant(apitest.WantDenied("NODE_GONE"))},
	{tool: "dispatch_lens", state: "on-a-deleted-document",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, policy: map[string]any{"on": matrixDeletedNotes, "kind": "trade-off"},
		want: matrixRecordsWant(apitest.WantDenied("ARTIFACT_DELETED"))},
	{tool: "dispatch_lens", state: "project-lens-on-an-author-only-lens",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)},
		policy:  map[string]any{"on": core.LensAddressForTest(matrixAuthorLens), "kind": "inversion", "visibility": graphstore.VisibilityProject},
		want:    matrixRecordsWant(wantTargetNotReadable(), matrixLensAuthor),
		unseen:  &matrixUnseenTarget},
	{tool: "dispatch_lens", state: "author-only",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)},
		policy:  map[string]any{"on": matrixLensSpec, "kind": "botec", "visibility": graphstore.VisibilityAuthor},
		want:    matrixRecordsWant(apitest.WantAllowed(), map[string]apitest.MatrixWant{"shared-agent": apitest.WantDenied("AUTHOR_NAMES_NOBODY")})},
	{tool: "dispatch_lens", state: "blank-finding",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, policy: map[string]any{"on": matrixLensSpec, "kind": "trade-off", "findings": []any{"   "}},
		want:       matrixRecordsWant(apitest.WantDenied("LENS_INPUT")),
		restricted: matrixBodyBeforeTheTarget("LENS_INPUT")},
	{tool: "dispatch_lens", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)},
		policy:  map[string]any{"on": matrixLensSpec, "kind": "trade-off", "actor": matrixOtherSession},
		added:   map[string]any{"actor": matrixOtherSession},
		want:    matrixRecordsWant(apitest.WantAllowed(), matrixProvingSession)},
}
