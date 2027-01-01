//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/cirecord"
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

var _ = registerWriteMatrixFamily(writeMatrixFamily{
	name:    "records",
	private: matrixRecordsPrivate,
	public:  matrixRecords,
	options: func(t *testing.T) testserver.TestServerOptions {
		return matrixRecordsServers(t, nil)
	},
	fill:  fillWriteMatrixRecords,
	cases: writeMatrixRecordsCases,
	tests: []func(*testing.T){TestWriteMatrixRecords1, TestWriteMatrixRecords2, TestWriteMatrixRecords3, TestWriteMatrixRecords4, TestWriteMatrixRecords5},
	unreadableTests: []func(*testing.T){
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfRecords,
	},
})

func TestWriteMatrixRecords1(t *testing.T) {
	fillWriteMatrixAlone(t, "records")
	t.Parallel()
	runWriteMatrix(t, "records")
}

func TestWriteMatrixRecords2(t *testing.T) {
	fillWriteMatrixAlone(t, "records")
	t.Parallel()
	runWriteMatrix(t, "records")
}

func TestWriteMatrixRecords3(t *testing.T) {
	fillWriteMatrixAlone(t, "records")
	t.Parallel()
	runWriteMatrix(t, "records")
}

func TestWriteMatrixRecords4(t *testing.T) {
	fillWriteMatrixAlone(t, "records")
	t.Parallel()
	runWriteMatrix(t, "records")
}

func TestWriteMatrixRecords5(t *testing.T) {
	fillWriteMatrixAlone(t, "records")
	t.Parallel()
	runWriteMatrix(t, "records")
}

func TestWriteMatrixDeployRecorder(t *testing.T) {
	fillWriteMatrixAlone(t, "records")
	t.Parallel()
	options, github := testserver.ResultsGitHubCountedOptions(t, map[string]bool{"acme/matrix-deploys": true},
		map[string]bool{apitest.HeadCommit: true}, "main", func(string, string) (int, string) { return http.StatusOK, "ahead" })
	options.DeployRecorderRows = testserver.MustDeployRecorderRows(t,
		apitest.DeploysTokenService+"="+apitest.DeploysTokenSession+"=acme/matrix-deploys=worker")
	family := writeMatrixFamilies["records"]
	family.options = func(*testing.T) testserver.TestServerOptions { return options }
	rig := newWriteMatrixRig(t, family, "browser")
	rig.class = deployRecorderCaller(t, rig.WriteRig)
	for _, each := range writeMatrixDeployRecorderCases {
		t.Run(each.state, func(t *testing.T) {
			beforeRows := apitest.CountRows(t, rig.Database, `select count(*) from deploys`)
			beforeGitHub := len(github.Requests())
			rig.Run(t, each)
			requests := github.Requests()[beforeGitHub:]
			if want := each.want(rig.class); want.Code != "" && !want.Taken {
				if rows := apitest.CountRows(t, rig.Database, `select count(*) from deploys`); rows != beforeRows {
					t.Errorf("the refused recorder left %d deploy rows, want %d", rows, beforeRows)
				}
				if len(requests) != 0 {
					t.Errorf("the refused recorder made GitHub requests: %+v", requests)
				}
				return
			}
			if rows := apitest.CountRows(t, rig.Database, `select count(*) from deploys`); rows != beforeRows+1 {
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

const matrixCIRepo = "acme/matrix-records"

func matrixCIResult(commit string) map[string]any {
	return map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-scoped@v1", "verdict": "fail", "commit": commit}
}

func requireCIResultCall(t *testing.T, rig writeMatrixRig, input map[string]any, want apitest.CallWant) {
	t.Helper()
	call := rig.MakeCall(t, rig.class, "dispatch_result", callArguments(map[string]string{"issue": matrixRecord(matrixCIChecks)}, input), nil)
	apitest.RequireCall(t, "the CI result", call, want)
}

func requireCIAbsencesStored(t *testing.T, rig writeMatrixRig, commit string, want int) {
	t.Helper()
	var total, absent int
	err := rig.Database.Pool.QueryRow(t.Context(), `select count(*),
		count(*) filter (where ci_absent and commit_repo = $3)
		from check_results where issue_key = $1 and check_block_id = 'scoped' and commit_sha = $2`,
		matrixRecord(matrixCIChecks), commit, matrixCIRepo).Scan(&total, &absent)
	if err != nil || total != want || absent != want {
		t.Fatalf("stored %d results, %d with verified absence in %s at %s (%v), want %d of each",
			total, absent, matrixCIRepo, commit, err, want)
	}
}

func TestAResultReadsItsStoredCIAbsence(t *testing.T) {
	fillWriteMatrixAlone(t, "records")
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
			family := writeMatrixFamilies["records"]
			family.options = func(t *testing.T) testserver.TestServerOptions {
				options := matrixRecordsServers(t, nil)
				options.StagedCI = reader.staged
				return options
			}
			rig := newWriteMatrixRig(t, family, "browser")
			ci := apitest.NewCIRecordRig(t)
			ci.Attach(rig.Database.Pool)
			switch reader.name {
			case "store-value":
				api.ServerDepsForTest(rig.Served).CIEvidence = cievents.StoreReader{Queryer: rig.Database.Pool}
			case "store-pointer":
				api.ServerDepsForTest(rig.Served).CIEvidence = &cievents.StoreReader{Queryer: rig.Database.Pool}
			}
			if reader.staged {
				cieventstest.ServeForTest(t, rig.Database.Pool)
			}
			t.Run("missing-evidence", func(t *testing.T) {
				requireCIResultCall(t, rig, matrixCIResult(apitest.NewHeadCommit), apitest.CallAnswers(http.StatusConflict, "CHECK_PROVED_BY_CI"))
				requireCIAbsencesStored(t, rig, apitest.NewHeadCommit, 0)
			})
			apitest.WriteHeadOf(t, rig.Database, matrixCIRepo, 713, issue, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
			ci.W().Head(cieventstest.Run{Repo: matrixCIRepo, SHA: apitest.HeadCommit, Name: apitest.CiCheckRun, ID: 31, SuiteID: 301,
				Conclusion: "failure", StartedAt: apitest.CiTime(t, apitest.CiRunStartedAt), CompletedAt: apitest.CiTime(t, apitest.CiRunCompletedAt)})
			t.Run("counted-evidence", func(t *testing.T) {
				requireCIResultCall(t, rig, matrixCIResult(apitest.HeadCommit), apitest.CallAnswers(http.StatusConflict, "CHECK_PROVED_BY_CI"))
				requireCIAbsencesStored(t, rig, apitest.HeadCommit, 0)
			})
			ci.W().Head(cieventstest.Run{Repo: matrixCIRepo, SHA: apitest.NewHeadCommit, Name: "lint", ID: 32, SuiteID: 302,
				Conclusion: "success", StartedAt: apitest.CiTime(t, apitest.CiRunStartedAt), CompletedAt: apitest.CiTime(t, apitest.CiRunCompletedAt)})
			t.Run("later-negative-control-rule", func(t *testing.T) {
				input := matrixCIResult(apitest.NewHeadCommit)
				input["verdict"] = "pass"
				requireCIResultCall(t, rig, input, apitest.CallAnswers(http.StatusBadRequest, "NEGATIVE_CONTROL_REQUIRED"))
				requireCIAbsencesStored(t, rig, apitest.NewHeadCommit, 0)
			})
			t.Run("settled-absence", func(t *testing.T) {
				requireCIResultCall(t, rig, matrixCIResult(apitest.NewHeadCommit), apitest.CallAnswers(http.StatusCreated, ""))
				requireCIAbsencesStored(t, rig, apitest.NewHeadCommit, 1)
			})
			apitest.SeedExec(t, rig.Database, "the prior fallback's stored CI supersession", `update check_results
				set ci_superseded = 2, ci_superseding_run_id = 99
				where issue_key = $1 and check_block_id = 'scoped' and commit_sha = $2 and ci_absent and commit_repo = $3`,
				issue, apitest.NewHeadCommit, matrixCIRepo)
			t.Run("stored-supersession", func(t *testing.T) {
				requireCIResultCall(t, rig, matrixCIResult(apitest.NewHeadCommit), apitest.CallAnswers(http.StatusConflict, "CHECK_PROVED_BY_CI"))
				requireCIAbsencesStored(t, rig, apitest.NewHeadCommit, 1)
				var superseded int16
				var run int64
				err := rig.Database.Pool.QueryRow(t.Context(), `select ci_superseded, ci_superseding_run_id
					from check_results where issue_key = $1 and check_block_id = 'scoped' and commit_sha = $2`,
					issue, apitest.NewHeadCommit).Scan(&superseded, &run)
				if err != nil || superseded != 2 || run != 99 {
					t.Errorf("the stored supersession is %d by run %d (%v), want 2 by run 99", superseded, run, err)
				}
			})
		})
	}
}

func TestAResultsCIAbsenceOfEachEvent(t *testing.T) {
	fillWriteMatrixAlone(t, "records")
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
			rig := newWriteMatrixRig(t, writeMatrixFamilies["records"], "browser")
			block := rule.block
			if block == "" {
				block = "scoped"
			}
			input := matrixCIResult(apitest.NewHeadCommit)
			input["check"] = "dispatch://" + issue + "/artifact/verification-md#b-" + block + "@v1"
			mapRepo := rule.mapRepo
			if mapRepo == "" {
				mapRepo = matrixCIRepo
			}
			entries := map[string][]string{}
			if rule.renamed {
				entries[apitest.CiCheckRun] = []string{rule.job}
			}
			apitest.StoreCIChecksMap(t, rig.Database, mapRepo, apitest.CiMapCommit, nil, map[string]int64{rule.job: 4242}, entries)
			ci := apitest.NewCIRecordRig(t)
			ci.Attach(rig.Database.Pool)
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
				apitest.RecordResultAsSession(t, rig.Handler, issue, matrixResultRecorder, apitest.ResultBody(block, "fail", apitest.NewHeadCommit, nil))
				apitest.SeedExec(t, rig.Database, "the whole-suite fallback's stored supersession", `update check_results
					set ci_superseded = 2, ci_superseding_run_id = 99
					where issue_key = $1 and check_block_id = $2 and commit_sha = $3`, issue, block, apitest.NewHeadCommit)
			}
			want, stored := apitest.CallAnswers(rule.status, "CHECK_PROVED_BY_CI"), int64(0)
			if rule.status == http.StatusCreated {
				want.Code = ""
				stored++
			}
			if rule.superseded {
				stored++
			}
			requireCIResultCall(t, rig, input, want)
			if got := apitest.CountRows(t, rig.Database, `select count(*) from check_results
				where issue_key = $1 and check_block_id = $2 and commit_sha = $3 and ci_absent and commit_repo = $4`,
				issue, block, apitest.NewHeadCommit, matrixCIRepo); got != stored {
				t.Errorf("the call left %d absent-job results, want %d", got, stored)
			}
		})
	}
}

func TestAResultsCIAbsenceByAnotherReader(t *testing.T) {
	fillWriteMatrixAlone(t, "records")
	t.Parallel()
	issue := matrixRecord(matrixCIChecks)
	t.Run("custom-reader", func(t *testing.T) {
		t.Parallel()
		rig := newWriteMatrixRig(t, writeMatrixFamilies["records"], "browser")
		ci := apitest.NewCIRecordRig(t)
		ci.Attach(rig.Database.Pool)
		ci.W().Head(cieventstest.Run{Repo: matrixCIRepo, SHA: apitest.NewHeadCommit, Name: "lint", ID: 32, SuiteID: 302,
			Conclusion: "success", StartedAt: apitest.CiTime(t, apitest.CiRunStartedAt), CompletedAt: apitest.CiTime(t, apitest.CiRunCompletedAt)})
		reads := &apitest.CountingCIReader{Reader: cievents.StoreReader{Queryer: rig.Database.Pool}}
		api.ServerDepsForTest(rig.Served).CIEvidence = reads
		requireCIResultCall(t, rig, matrixCIResult(apitest.NewHeadCommit), apitest.CallAnswers(http.StatusCreated, ""))
		if reads.Reads.Load() == 0 {
			t.Fatal("the write read nothing from its configured CI reader")
		}
		requireCIAbsencesStored(t, rig, apitest.NewHeadCommit, 1)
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
		family := writeMatrixFamilies["records"]
		family.options = func(t *testing.T) testserver.TestServerOptions {
			options := matrixRecordsServers(t, nil)
			options.StagedCI, options.CiRecords = true, listener
			return options
		}
		rig := newWriteMatrixRig(t, family, "browser")
		apitest.WriteHeadOf(t, rig.Database, matrixCIRepo, 70, issue, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
		ci := apitest.NewCIRecordRig(t)
		ci.Attach(rig.Database.Pool)
		ci.W().Head(cieventstest.Run{Repo: matrixCIRepo, SHA: apitest.HeadCommit, Name: apitest.CiCheckRun, ID: 31, SuiteID: 301,
			Conclusion: "failure", StartedAt: apitest.CiTime(t, apitest.CiRunStartedAt), CompletedAt: apitest.CiTime(t, apitest.CiRunCompletedAt)})
		if err := cievents.SetServing(t.Context(), rig.Database.Pool, 1, false); err != nil {
			t.Fatalf("select listener CI serving: %v", err)
		}
		requireCIResultCall(t, rig, matrixCIResult(apitest.HeadCommit), apitest.CallAnswers(http.StatusCreated, ""))
		if reads.Load() == 0 {
			t.Fatal("the real write invoked no configured listener")
		}
		requireCIAbsencesStored(t, rig, apitest.HeadCommit, 1)
		t.Run("unsettled-record", func(t *testing.T) {
			unsettled := state
			unsettled.SettledHash = ""
			listener.Set(unsettled, true, nil)
			requireCIResultCall(t, rig, matrixCIResult(apitest.HeadCommit), apitest.CallAnswers(http.StatusConflict, "CHECK_PROVED_BY_CI"))
		})
	})
	t.Run("without-listener-bucket", func(t *testing.T) {
		t.Parallel()
		family := writeMatrixFamilies["records"]
		family.options = func(t *testing.T) testserver.TestServerOptions {
			options := matrixRecordsServers(t, nil)
			options.StagedCI = true
			return options
		}
		rig := newWriteMatrixRig(t, family, "browser")
		api.ServerDepsForTest(rig.Served).CIRecords = nil
		ci := apitest.NewCIRecordRig(t)
		ci.Attach(rig.Database.Pool)
		if err := cievents.SetServing(t.Context(), rig.Database.Pool, 1, false); err != nil {
			t.Fatalf("select listener CI serving without a bucket: %v", err)
		}
		requireCIResultCall(t, rig, matrixCIResult(apitest.NewHeadCommit), apitest.CallWant{Status: http.StatusConflict, Code: "CHECK_PROVED_BY_CI",
			Message: "Dispatch runs with no CI bucket, so it holds no verified listener record"})
		requireCIAbsencesStored(t, rig, apitest.NewHeadCommit, 0)
	})
}

func TestAResultWhoseCIReadFailsIsRefused(t *testing.T) {
	fillWriteMatrixAlone(t, "records")
	t.Parallel()
	rig := newWriteMatrixRig(t, writeMatrixFamilies["records"], "browser")
	issue := matrixRecord(matrixCIChecks)
	api.ServerDepsForTest(rig.Served).Store = storetest.Reopened(t, rig.Database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["lock_timeout"] = "200ms"
	})
	holder, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the CI record's lock holder: %v", err)
	}
	defer func() { _ = holder.Rollback(t.Context()) }()
	if _, err := holder.Exec(t.Context(), `lock table ci_check_runs in access exclusive mode`); err != nil {
		t.Fatalf("hold the CI record against reads: %v", err)
	}

	call := rig.Serve(rig.class.Request(t, http.MethodPost, "/api/v2/issues/"+issue+"/results", matrixCIResult(apitest.NewHeadCommit)))
	apitest.RequireTaken(t, "record a result whose CI record read fails", call, http.StatusConflict)
	if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, call); refusal.Code != "CHECK_PROVED_BY_CI" || strings.Contains(refusal.Error, "lock timeout") {
		t.Errorf("the result answered %s, want CHECK_PROVED_BY_CI without the lock timeout", call.Body)
	}
	if stored := apitest.CountRows(t, rig.Database, `select count(*) from check_results
		where issue_key = $1 and check_block_id = 'scoped' and commit_sha = $2`, issue, apitest.NewHeadCommit); stored != 0 {
		t.Errorf("the failed CI record read stored %d results, want none", stored)
	}
}

func TestAResultsMappedRefusalsRespectTheOriginalViewer(t *testing.T) {
	fillWriteMatrixAlone(t, "records")
	t.Parallel()
	matrix := newWriteMatrixRig(t, writeMatrixFamilies["records"], "project-scoped-unseen")
	rig, caller := matrix.WriteRig, matrix.class
	browser := rig.Class(t, "browser")
	parent, child := matrixRecordsPrivate+"-1", matrixUnlinked(matrixUnlinkedChecks)
	var order []string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select array_agg(key order by key) from issues where key = any($1)`,
		[]string{parent, child}).Scan(&order); err != nil || len(order) != 2 || order[0] != parent {
		t.Fatalf("the check candidates sort as %v (%v), want the private parent %s first", order, err, parent)
	}
	apitest.SeedExec(t, rig.Database, "the public child's private parent", `update issues set parent_key = $2 where key = $1`, child, parent)
	apitest.SeedExec(t, rig.Database, "the Verification approval gates", `update projects set gated_steps = $2 where key = any($1)`,
		[]string{matrixRecordsPrivate, matrixRecordsUnlinked}, []string{model.GatedStepCriteria})
	for _, key := range []string{parent, child} {
		var artifact string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select a.id::text from artifacts a
			join document_blocks b on b.artifact_id = a.id and b.block_id = 'k1' and b.type = 'check'
			where a.issue_key = $1 and a.slug = 'verification-md'`, key).Scan(&artifact); err != nil {
			t.Fatalf("read %s's indexed check document: %v", key, err)
		}
		apitest.RequireTaken(t, "approve "+key+"'s Verification", rig.Serve(browser.Request(t, http.MethodPost,
			"/api/v1/artifacts/"+artifact+"/reviews", map[string]any{"state": "approved"})), http.StatusCreated)
	}
	for _, schemas := range []struct {
		name          string
		parent, child int
	}{
		{name: "different newer schemas", parent: pmdoc.SchemaVersion() + 2, child: pmdoc.SchemaVersion() + 1},
		{name: "identical newer schemas", parent: pmdoc.SchemaVersion() + 1, child: pmdoc.SchemaVersion() + 1},
	} {
		t.Run(schemas.name, func(t *testing.T) {
			for _, declaration := range []struct {
				issue   string
				version int
			}{{parent, schemas.parent}, {child, schemas.child}} {
				apitest.SeedExec(t, rig.Database, "the approved schema declaration of "+declaration.issue, `
					insert into artifact_version_forms (version_id, schema_version)
					select v.id, $2::integer from artifact_versions v join artifacts a on a.id = v.artifact_id
					where a.issue_key = $1 and a.slug = 'verification-md'
					  and v.number = (select max(number) from artifact_versions where artifact_id = a.id)
					on conflict (version_id) do update set schema_version = excluded.schema_version`, declaration.issue, declaration.version)
			}
			for _, route := range []struct {
				name      string
				arguments map[string]any
			}{
				{name: "ordinary",
					arguments: map[string]any{"check": "k1", "verdict": "fail", "commit": apitest.NewHeadCommit}},
				{name: "carry",
					arguments: map[string]any{"check": "k1", "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason}},
			} {
				t.Run(route.name, func(t *testing.T) {
					targets := map[string]string{"issue": child}
					call := rig.MakeCall(t, caller, "dispatch_result", callArguments(targets, route.arguments), nil)
					var refusal apitest.RefusalAnswer
					if err := json.Unmarshal([]byte(call.Body), &refusal); err != nil {
						t.Fatalf("read its refusal: %v", err)
					}
					if call.Status != http.StatusConflict || call.Code != "DOC_NEWER_CONTENT" ||
						!strings.Contains(refusal.Error, fmt.Sprintf("the version declares schema version %d,", schemas.child)) ||
						!strings.Contains(refusal.Error, fmt.Sprintf("this build reads schema version %d and below", pmdoc.SchemaVersion())) {
						t.Fatalf("the call answered %d %s, want 409 DOC_NEWER_CONTENT for the child's own schema %d",
							call.Status, call.Body, schemas.child)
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

func fillWriteMatrixRecords(t *testing.T, fill writeMatrixFill) error {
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
	for _, each := range writeMatrixRecordsCases {
		for name, statement := range each.lookup {
			var id string
			if err := fill.database.Pool.QueryRow(fill.ctx, statement).Scan(&id); err != nil {
				return fmt.Errorf("look up the %s of %s/%s: %w", name, each.tool, each.state, err)
			}
		}
	}
	return nil
}

func writeMatrixLenses(t *testing.T, fill writeMatrixFill) error {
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

var matrixRecordsGate = map[string]apitest.CallWant{
	"read-only-broker":   apitest.CallRefused("READ_ONLY_TOKEN"),
	"cut":                apitest.CallRefused("READ_ONLY_TOKEN"),
	"read-only-personal": apitest.CallRefused("READ_ONLY_TOKEN"),
	"results-only":       apitest.CallRefused("RESULTS_ONLY_TOKEN"),
	"approve-only":       apitest.CallRefused("APPROVE_ONLY_TOKEN"),
	"service-broker":     apitest.CallRefused("SIGN_IN_REQUIRED"),
}

var matrixDeploymentGate = map[string]apitest.CallWant{"project-scoped": apitest.CallRefused("PROJECT_SCOPE_DEPLOYMENT")}

func matrixRecordsWant(writer apitest.CallWant, byClass ...map[string]apitest.CallWant) func(apitest.CredentialClass) apitest.CallWant {
	return func(class apitest.CredentialClass) apitest.CallWant {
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

var matrixOtherPersons = map[string]apitest.CallWant{
	"person-broker": apitest.CallRefused("RESULT_RETRACTED"), "box-sign-in": apitest.CallRefused("RESULT_RETRACTED"),
	"writing-personal": apitest.CallRefused("RESULT_RETRACTED"),
}

var matrixAtBrowser = map[string]apitest.CallWant{"browser": apitest.CallRefused("HANDOFF_FORBIDDEN")}

var matrixLensAuthor = map[string]apitest.CallWant{
	"browser": apitest.CallTakenOr("VISIBILITY_WIDER_THAN_PARENT"), "person-broker": apitest.CallTakenOr("VISIBILITY_WIDER_THAN_PARENT"),
	"project-scoped": apitest.CallTakenOr("VISIBILITY_WIDER_THAN_PARENT"), "box-sign-in": apitest.CallTakenOr("VISIBILITY_WIDER_THAN_PARENT"),
	"writing-personal": apitest.CallTakenOr("VISIBILITY_WIDER_THAN_PARENT"),
}

var writeMatrixDeployRecorderCases = []writeMatrixCase{
	{tool: "dispatch_deploy", state: "ungranted-recorder-program",
		arguments: map[string]any{"repo": "acme/matrix-deploys", "program": "scheduler", "commit": apitest.HeadCommit},
		want: func(apitest.CredentialClass) apitest.CallWant {
			return apitest.CallWant{Code: "DEPLOYS_ONLY_TOKEN",
				Message: "the deploy token cannot record this repository and program"}
		}},
	{tool: "dispatch_deploy", state: "granted-recorder-program",
		arguments: map[string]any{"repo": "acme/matrix-deploys", "program": "worker", "commit": apitest.HeadCommit},
		want: func(apitest.CredentialClass) apitest.CallWant {
			return apitest.CallAnswers(http.StatusCreated, "")
		}},
}

var writeMatrixRecordsCases = []writeMatrixCase{
	{tool: "dispatch_result", state: "retract-a-recorded-result",
		lookup: map[string]string{"retract": matrixFreshResult}, arguments: map[string]any{"reason": "The run was stale."},
		want: matrixRecordsWant(apitest.CallRefused("RETRACTION_FORBIDDEN"), matrixPersonScoped)},
	{tool: "dispatch_result", state: "setters-repeat",
		lookup: map[string]string{"retract": matrixRetractedResult}, arguments: map[string]any{"reason": matrixRetractedReason},
		want: matrixRecordsWant(apitest.CallRefused("RETRACTION_FORBIDDEN"), map[string]apitest.CallWant{"browser": apitest.CallTaken()}, matrixOtherPersons)},
	{tool: "dispatch_result", state: "setters-repeat-without-the-reason",
		lookup:    map[string]string{"retract": matrixRetractedResult},
		arguments: map[string]any{"reason": "Another reason altogether."},
		want:      matrixRecordsWant(apitest.CallRefused("RETRACTION_FORBIDDEN"), map[string]apitest.CallWant{"browser": apitest.CallTakenOr("RESULT_RETRACTED")}, matrixOtherPersons)},
	{tool: "dispatch_result", state: "retract-a-missing-result",
		targets: map[string]string{"retract": writeMissingID}, arguments: map[string]any{"reason": "No run recorded it."},
		want:   matrixRecordsWant(targetHidden, map[string]apitest.CallWant{"project-scoped": apitest.CallRefused("PROJECT_SCOPE")}),
		unseen: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "retract-a-private-result",
		lookup: map[string]string{"retract": matrixPrivateResult}, arguments: map[string]any{"reason": "The run was stale."},
		want: matrixRecordsWant(targetHidden, map[string]apitest.CallWant{"browser": apitest.CallTaken(), "project-scoped": apitest.CallRefused("PROJECT_SCOPE")})},
	{tool: "dispatch_result", state: "retract-a-result-of-a-private-check",
		lookup: map[string]string{"retract": matrixPrivateCheckResult}, arguments: map[string]any{"reason": "The run was stale."},
		want: matrixRecordsWant(targetHidden, map[string]apitest.CallWant{"browser": apitest.CallTaken(), "project-scoped": apitest.CallRefused("PROJECT_SCOPE")})},
	{tool: "dispatch_result", state: "retract-a-private-recording-of-a-public-check",
		lookup: map[string]string{"retract": matrixPrivateRecordingResult}, arguments: map[string]any{"reason": "The run was stale."},
		want:   matrixRecordsWant(targetHidden, map[string]apitest.CallWant{"browser": apitest.CallTaken(), "project-scoped": apitest.CallRefused("PROJECT_SCOPE")}),
		unseen: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "retract-a-private-recording-of-a-public-check-already-retracted",
		lookup: map[string]string{"retract": matrixPrivateRecordingRetractedResult}, arguments: map[string]any{"reason": matrixRetractedReason},
		want:   matrixRecordsWant(targetHidden, map[string]apitest.CallWant{"browser": apitest.CallTaken(), "project-scoped": apitest.CallRefused("PROJECT_SCOPE")}),
		unseen: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "unknown-check",
		targets: map[string]string{"issue": matrixRecord(matrixResults)}, arguments: map[string]any{"check": "k9", "verdict": "fail", "commit": apitest.HeadCommit},
		want: matrixRecordsWant(apitest.CallRefused("UNKNOWN_CHECK"))},
	{tool: "dispatch_result", state: "a-pin-past-the-newest-version",
		targets: map[string]string{"issue": matrixRecord(matrixResults)},
		arguments: map[string]any{"check": "dispatch://" + matrixRecord(matrixResults) + "/artifact/verification-md#b-k1@v9",
			"verdict": "fail", "commit": apitest.HeadCommit},
		want: matrixRecordsWant(apitest.CallRefused("UNKNOWN_CHECK"))},
	{tool: "dispatch_result", state: "a-pinned-check-ci-proves",
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		arguments: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-c1@v1",
			"verdict": "fail", "commit": apitest.HeadCommit},
		want: matrixRecordsWant(apitest.CallRefused("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "a-pinned-ci-check-with-an-ambiguous-commit",
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		arguments: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-c1@v1",
			"verdict": "fail", "commit": apitest.NewHeadCommit},
		want: matrixRecordsWant(apitest.CallRefused("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "a-pinned-ci-check-scoped-to-one-commit-repository",
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		arguments: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-scoped@v1",
			"verdict": "fail", "commit": apitest.NewHeadCommit},
		want: matrixRecordsWant(apitest.CallRefused("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "a-pinned-check-ci-does-not-prove",
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		arguments: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-k1@v1",
			"verdict": "fail", "commit": apitest.HeadCommit},
		want: matrixRecordsWant(apitest.CallTakenOr("RESULT_COMMIT_UNKNOWN"))},
	{tool: "dispatch_result", state: "an-unpinned-check-ci-proves-in-an-approved-verification",
		targets:   map[string]string{"issue": matrixRecord(matrixApprovedChecks)},
		arguments: map[string]any{"check": "c1", "verdict": "fail", "commit": apitest.HeadCommit},
		want:      matrixRecordsWant(apitest.CallRefused("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "an-unpinned-check-in-an-approved-verification-a-newer-build-wrote",
		targets:   map[string]string{"issue": matrixRecord(matrixNewerApprovedChecks)},
		arguments: map[string]any{"check": "k1", "verdict": "fail", "commit": apitest.HeadCommit},
		want:      matrixRecordsWant(apitest.CallRefused("DOC_NEWER_CONTENT"))},
	{tool: "dispatch_result", state: "a-pinned-result-on-a-closed-issue",
		targets:    map[string]string{"issue": matrixUnlinked(matrixUnlinkedClosedChild)},
		arguments:  map[string]any{"check": matrixUnlinkedCheck, "verdict": "pass", "commit": apitest.HeadCommit},
		want:       matrixRecordsWant(apitest.CallRefused("ISSUE_CLOSED")),
		restricted: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "a-pinned-pass-with-no-negative-control",
		targets:    map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
		arguments:  map[string]any{"check": matrixUnlinkedCheck, "verdict": "pass", "commit": apitest.HeadCommit},
		want:       matrixRecordsWant(apitest.CallTakenOr("NEGATIVE_CONTROL_REQUIRED")),
		restricted: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "an-after-merge-pass-with-no-negative-control",
		targets: map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
		arguments: map[string]any{"check": "dispatch://" + matrixUnlinked(matrixUnlinkedChecks) + "/artifact/verification-md#b-after@v1",
			"verdict": "pass", "commit": apitest.HeadCommit, "negative_control": " \t\n"},
		want:       matrixRecordsWant(apitest.CallRefused("NEGATIVE_CONTROL_REQUIRED")),
		restricted: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "a-pass-with-a-negative-control",
		targets: map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
		arguments: map[string]any{"check": matrixUnlinkedCheck, "verdict": "pass", "commit": apitest.HeadCommit,
			"negative_control": "Removed the guard and the test failed."},
		want:       matrixRecordsWant(apitest.CallTaken()),
		restricted: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "a-pinned-result-with-a-screenshot-of-no-image",
		targets: map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
		arguments: map[string]any{"check": matrixUnlinkedCheck, "verdict": "fail", "commit": apitest.HeadCommit,
			"screenshots": []any{"dispatch://" + matrixUnlinked(matrixUnlinkedChecks) + "/artifact/verification-md"}},
		want:       matrixRecordsWant(apitest.CallRefused("RESULT_INPUT")),
		restricted: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "a-pinned-result-the-call-records",
		targets:    map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
		arguments:  map[string]any{"check": matrixUnlinkedCheck, "verdict": "fail", "commit": apitest.HeadCommit},
		want:       matrixRecordsWant(apitest.CallTaken()),
		restricted: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "a-check-its-private-parent-shares",
		targets: map[string]string{"issue": matrixRecord(matrixSharedCheck)}, arguments: map[string]any{"check": "k1", "verdict": "fail", "commit": apitest.HeadCommit},
		want: matrixRecordsWant(apitest.CallTakenOr("CHECK_PROVED_BY_CI"), map[string]apitest.CallWant{"browser": apitest.CallRefused("CHECK_AMBIGUOUS")})},
	{tool: "dispatch_result", state: "a-private-parents-pinned-check",
		targets:   map[string]string{"issue": matrixRecord(matrixPrivateCheckResults)},
		arguments: map[string]any{"check": matrixPrivateCarry, "verdict": "fail", "commit": apitest.NewHeadCommit},
		want:      matrixRecordsWant(apitest.CallRefused("UNKNOWN_CHECK"), map[string]apitest.CallWant{"browser": apitest.CallTaken()})},
	{tool: "dispatch_result", state: "an-unknown-check-beside-a-private-parent",
		targets:   map[string]string{"issue": matrixRecord(matrixSharedCheck)},
		arguments: map[string]any{"check": "k9", "verdict": "fail", "commit": apitest.HeadCommit},
		want:      matrixRecordsWant(apitest.CallRefused("UNKNOWN_CHECK")),
		unseen:    new(apitest.CallRefused("UNKNOWN_CHECK"))},
	{tool: "dispatch_result", state: "a-private-parents-check-with-an-invalid-verdict",
		targets: map[string]string{"issue": matrixRecord(matrixPrivateCheckResults)},
		arguments: map[string]any{"check": matrixPrivateCarry, "verdict": "pass", "commit": apitest.NewHeadCommit, "failed": 1,
			"negative_control": "Removed the guard and the test failed."},
		want:       matrixRecordsWant(apitest.CallRefused("RESULT_CONTRADICTS")),
		unseen:     new(apitest.CallRefused("RESULT_CONTRADICTS")),
		restricted: matrixBodyBeforeTheTarget("RESULT_CONTRADICTS")},
	{tool: "dispatch_result", state: "record",
		targets:   map[string]string{"issue": matrixRecord(matrixResults)},
		arguments: map[string]any{"check": "k1", "verdict": "pass", "commit": apitest.HeadCommit, "negative_control": "Removed the guard and the test failed."},
		want:      matrixRecordsWant(apitest.CallTakenOr("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "actor-of-another-session",
		targets:   map[string]string{"issue": matrixRecord(matrixResults)},
		arguments: map[string]any{"check": "k2", "verdict": "fail", "commit": apitest.HeadCommit},
		added:     map[string]any{"actor": matrixOtherSession},
		want:      matrixRecordsWant(apitest.CallTakenOr("CHECK_PROVED_BY_CI"), matrixProvingSession)},
	{tool: "dispatch_result", state: "carry-a-pinned-standing-pass",
		targets:   map[string]string{"issue": matrixRecord(matrixCarryResults)},
		arguments: map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:      matrixRecordsWant(apitest.CallTaken())},
	{tool: "dispatch_result", state: "carry-a-pass-with-no-negative-control",
		targets: map[string]string{"issue": matrixRecord(matrixCarryResults)},
		arguments: map[string]any{"check": "dispatch://" + matrixRecord(matrixCarryResults) + "/artifact/verification-md#b-blank-control@v1",
			"commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason,
			"screenshots": []any{"dispatch://" + matrixRecord(matrixCarryResults) + "/artifact/verification-md"}},
		want: matrixRecordsWant(apitest.CallRefused("NEGATIVE_CONTROL_REQUIRED"))},
	{tool: "dispatch_result", state: "carry-an-approved-unpinned-standing-pass",
		targets:   map[string]string{"issue": matrixRecord(matrixApprovedChecks)},
		arguments: map[string]any{"check": "k1", "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:      matrixRecordsWant(apitest.CallTaken())},
	{tool: "dispatch_result", state: "carry-an-unapproved-unpinned-check",
		targets:   map[string]string{"issue": matrixRecord(matrixCarryResults)},
		arguments: map[string]any{"check": "k1", "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:      matrixRecordsWant(apitest.CallWant{Verdict: "at-call", Reason: "RULE_AT_CALL", Code: "CHECK_PROVED_BY_CI", Status: http.StatusCreated})},
	{tool: "dispatch_result", state: "carry-a-pinned-ci-check",
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		arguments: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-c1@v1",
			"commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want: matrixRecordsWant(apitest.CallRefused("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "carry-an-approved-unpinned-ci-check",
		targets:   map[string]string{"issue": matrixRecord(matrixApprovedChecks)},
		arguments: map[string]any{"check": "c1", "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:      matrixRecordsWant(apitest.CallRefused("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "carry-an-approved-check-a-newer-build-wrote",
		targets:   map[string]string{"issue": matrixRecord(matrixNewerApprovedChecks)},
		arguments: map[string]any{"check": "k1", "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:      matrixRecordsWant(apitest.CallRefused("DOC_NEWER_CONTENT"))},
	{tool: "dispatch_result", state: "carry-a-pinned-production-check",
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		arguments: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-production@v1",
			"commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want: matrixRecordsWant(apitest.CallRefused("CHECK_CANNOT_BE_CARRIED"))},
	{tool: "dispatch_result", state: "carry-a-pinned-graph-check",
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		arguments: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-graph@v1",
			"commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want: matrixRecordsWant(apitest.CallRefused("CHECK_CANNOT_BE_CARRIED"))},
	{tool: "dispatch_result", state: "carry-with-no-standing-source-pass",
		targets:   map[string]string{"issue": matrixRecord(matrixCarryResults)},
		arguments: map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerC, "reason": apitest.CarryReason},
		want:      matrixRecordsWant(apitest.CallRefused("CARRY_SOURCE_HAS_NO_PASS"))},
	{tool: "dispatch_result", state: "carry-from-a-different-pull-request",
		targets:   map[string]string{"issue": matrixRecord(matrixCarryResults)},
		arguments: map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.StrayCommit, "reason": apitest.CarryReason},
		want:      matrixRecordsWant(apitest.CallRefused("CARRY_SOURCE_NOT_IN_PULL_REQUEST"))},
	{tool: "dispatch_result", state: "carry-a-private-parents-check",
		targets:   map[string]string{"issue": matrixRecord(matrixPrivateCheckResults)},
		arguments: map[string]any{"check": matrixPrivateCarry, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:      matrixRecordsWant(apitest.CallRefused("UNKNOWN_CHECK"), map[string]apitest.CallWant{"browser": apitest.CallTaken()})},
	{tool: "dispatch_result", state: "carry-a-private-parents-unpinned-check",
		targets:   map[string]string{"issue": matrixRecord(matrixPrivateCheckResults)},
		arguments: map[string]any{"check": "k1", "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:      matrixRecordsWant(apitest.CallRefused("UNKNOWN_CHECK"), map[string]apitest.CallWant{"browser": apitest.CallAnswers(http.StatusCreated, "")})},
	{tool: "dispatch_result", state: "carry-a-check-its-private-parent-shares",
		targets:   map[string]string{"issue": matrixRecord(matrixSharedCheck)},
		arguments: map[string]any{"check": "k1", "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:      matrixRecordsWant(apitest.CallTakenOr("CHECK_PROVED_BY_CI"), map[string]apitest.CallWant{"browser": apitest.CallRefused("CHECK_AMBIGUOUS")})},
	{tool: "dispatch_result", state: "carry-an-unknown-check",
		targets:   map[string]string{"issue": matrixRecord(matrixSharedCheck)},
		arguments: map[string]any{"check": "k9", "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:      matrixRecordsWant(apitest.CallRefused("UNKNOWN_CHECK")),
		unseen:    new(apitest.CallRefused("UNKNOWN_CHECK"))},
	{tool: "dispatch_result", state: "carry-a-private-parents-check-with-no-reason",
		targets:    map[string]string{"issue": matrixRecord(matrixPrivateCheckResults)},
		arguments:  map[string]any{"check": matrixPrivateCarry, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": " "},
		want:       matrixRecordsWant(apitest.CallRefused("RESULT_INPUT")),
		unseen:     new(apitest.CallRefused("RESULT_INPUT")),
		restricted: matrixBodyBeforeTheTarget("RESULT_INPUT")},
	{tool: "dispatch_result", state: "carry-a-private-parents-check-as-another-session",
		targets:   map[string]string{"issue": matrixRecord(matrixPrivateCheckResults)},
		arguments: map[string]any{"check": matrixPrivateCarry, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		added:     map[string]any{"actor": matrixOtherSession},
		want:      matrixRecordsWant(apitest.CallRefused("UNKNOWN_CHECK"), map[string]apitest.CallWant{"browser": apitest.CallTaken()}, matrixProvingSession),
		unseen:    new(apitest.CallRefused("ACTOR_SESSION_MISMATCH"))},
	{tool: "dispatch_result", state: "carry-on-a-closed-issue",
		targets: map[string]string{"issue": matrixUnlinked(matrixUnlinkedClosedChild)},
		arguments: map[string]any{"check": "dispatch://" + matrixUnlinked(matrixUnlinkedChecks) + "/artifact/verification-md#b-blank-control@v1",
			"commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		want:       matrixRecordsWant(apitest.CallRefused("ISSUE_CLOSED")),
		restricted: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "carry-with-a-screenshot-of-no-image",
		targets: map[string]string{"issue": matrixRecord(matrixCarryResults)},
		arguments: map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason,
			"screenshots": []any{"dispatch://" + matrixRecord(matrixCarryResults) + "/artifact/verification-md"}},
		want: matrixRecordsWant(apitest.CallRefused("RESULT_INPUT"))},
	{tool: "dispatch_result", state: "carry-with-no-reason",
		targets:    map[string]string{"issue": matrixRecord(matrixCarryResults)},
		arguments:  map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": " "},
		want:       matrixRecordsWant(apitest.CallRefused("RESULT_INPUT")),
		restricted: matrixBodyBeforeTheTarget("RESULT_INPUT")},
	{tool: "dispatch_result", state: "carry-with-a-multiline-reason",
		targets:    map[string]string{"issue": matrixRecord(matrixCarryResults)},
		arguments:  map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": "First line.\nSecond line."},
		want:       matrixRecordsWant(apitest.CallRefused("RESULT_INPUT")),
		restricted: matrixBodyBeforeTheTarget("RESULT_INPUT")},
	{tool: "dispatch_result", state: "carry-from-the-same-commit",
		targets:    map[string]string{"issue": matrixRecord(matrixCarryResults)},
		arguments:  map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.NewHeadCommit, "reason": apitest.CarryReason},
		want:       matrixRecordsWant(apitest.CallRefused("RESULT_INPUT")),
		restricted: matrixBodyBeforeTheTarget("RESULT_INPUT")},
	{tool: "dispatch_result", state: "carry-from-an-invalid-commit",
		targets:    map[string]string{"issue": matrixRecord(matrixCarryResults)},
		arguments:  map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": "not-a-commit", "reason": apitest.CarryReason},
		want:       matrixRecordsWant(apitest.CallRefused("RESULT_INPUT")),
		restricted: matrixBodyBeforeTheTarget("RESULT_INPUT")},
	{tool: "dispatch_result", state: "carry-as-another-session",
		targets:   map[string]string{"issue": matrixRecord(matrixCarryResults)},
		arguments: map[string]any{"check": matrixCarryCheck, "commit": apitest.NewHeadCommit, "carried_from": apitest.FormerA, "reason": apitest.CarryReason},
		added:     map[string]any{"actor": matrixOtherSession},
		want:      matrixRecordsWant(apitest.CallTaken(), matrixProvingSession)},

	{tool: "dispatch_deploy", state: "deploy",
		arguments:  map[string]any{"repo": "acme/matrix-deploys", "program": "worker", "commit": apitest.HeadCommit},
		want:       matrixRecordsWant(apitest.CallTakenOr("DEPLOY_COMMIT_UNKNOWN"), matrixDeploymentGate),
		restricted: new(apitest.CallRefused("RESTRICTED_MEMBER"))},

	{tool: "dispatch_project", state: "new-key",
		arguments:  map[string]any{"key": "MXRECN", "name": "A project the matrix creates", "default_assignee": matrixRecordsAssignee},
		want:       matrixRecordsWant(apitest.CallTaken(), matrixDeploymentGate),
		restricted: new(apitest.CallRefused("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "held-key",
		arguments:  map[string]any{"key": matrixRecords, "name": "A project whose key is held", "default_assignee": matrixRecordsAssignee},
		want:       matrixRecordsWant(apitest.CallRefused("PROJECT_EXISTS"), matrixDeploymentGate),
		restricted: new(apitest.CallRefused("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "held-key-before-restricted-assignee",
		arguments:  map[string]any{"key": matrixRecords, "name": "A held key with a restricted assignee", "default_assignee": matrixRecordsRestricted},
		want:       matrixRecordsWant(apitest.CallRefused("PROJECT_EXISTS"), matrixDeploymentGate),
		restricted: new(apitest.CallRefused("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "held-key-before-unknown-assignee",
		arguments:  map[string]any{"key": matrixRecords, "name": "A held key with an unknown assignee", "default_assignee": "matrix-nobody-allowed"},
		want:       matrixRecordsWant(apitest.CallRefused("PROJECT_EXISTS"), matrixDeploymentGate),
		restricted: new(apitest.CallRefused("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "key-of-a-delivery-rank-setting",
		arguments:  map[string]any{"key": "MXRECS", "name": "A project whose key a setting holds", "default_assignee": matrixRecordsAssignee},
		want:       matrixRecordsWant(apitest.CallRefused("PROJECT_EXISTS"), matrixDeploymentGate),
		restricted: new(apitest.CallRefused("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "assignee-not-allowed",
		arguments:  map[string]any{"key": "MXRECX", "name": "A project for a login nobody allowed", "default_assignee": "matrix-nobody-allowed"},
		want:       matrixRecordsWant(apitest.CallRefused("ASSIGNEE_NOT_ALLOWED"), matrixDeploymentGate),
		restricted: new(apitest.CallRefused("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "restricted-assignee",
		arguments:  map[string]any{"key": "MXRECR", "name": "A project a restricted member cannot own", "default_assignee": matrixRecordsRestricted},
		want:       matrixRecordsWant(apitest.CallRefused("ASSIGNEE_NOT_ALLOWED"), matrixDeploymentGate),
		restricted: new(apitest.CallRefused("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "no-default-assignee",
		arguments: map[string]any{"key": "MXRECD", "name": "A project that names no default assignee"},
		want: matrixRecordsWant(apitest.CallTaken(), matrixDeploymentGate, map[string]apitest.CallWant{
			"shared-agent": apitest.CallTakenOr("INVALID_PROJECT"), "service-token": apitest.CallTakenOr("INVALID_PROJECT"),
		}),
		restricted: new(apitest.CallRefused("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "actor-of-another-session",
		arguments:  map[string]any{"key": "MXRECO", "name": "A project naming another session", "default_assignee": matrixRecordsAssignee},
		added:      map[string]any{"actor": matrixOtherSession},
		want:       matrixRecordsWant(apitest.CallTaken(), matrixDeploymentGate, matrixProvingSession),
		restricted: new(apitest.CallRefused("RESTRICTED_MEMBER"))},

	{tool: "dispatch_architecture_sync", state: "no-source",
		targets: map[string]string{"project": matrixRecords},
		want:    matrixRecordsWant(apitest.CallRefused("SOURCE_NOT_FOUND"))},
	{tool: "dispatch_architecture_sync", state: "a-source",
		targets:    map[string]string{"project": matrixRecordsSourced},
		want:       matrixRecordsWant(apitest.CallTaken()),
		restricted: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_architecture_sync", state: "a-named-source",
		targets: map[string]string{"project": matrixRecordsSourced}, arguments: map[string]any{"repo": "acme/matrix-architecture"},
		want:       matrixRecordsWant(apitest.CallTaken()),
		restricted: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_architecture_sync", state: "a-source-the-project-lacks",
		targets: map[string]string{"project": matrixRecordsSourced}, arguments: map[string]any{"repo": "acme/matrix-elsewhere"},
		want:       matrixRecordsWant(apitest.CallRefused("SOURCE_NOT_FOUND")),
		restricted: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_architecture_sync", state: "a-repo-of-no-owner",
		targets: map[string]string{"project": matrixRecordsSourced}, arguments: map[string]any{"repo": "matrix-no-owner"},
		want:       matrixRecordsWant(apitest.CallRefused("SOURCE_INPUT")),
		restricted: new(apitest.CallRefused("PROJECT_SCOPE"))},
	{tool: "dispatch_architecture_sync", state: "missing-project",
		targets: map[string]string{"project": "MXNONE"},
		want:    matrixRecordsWant(wantTargetNotReadable(), map[string]apitest.CallWant{"project-scoped": apitest.CallRefused("PROJECT_SCOPE")})},

	{tool: "dispatch_handoff_write", state: "handoff",
		targets: map[string]string{"issue": matrixRecord(matrixHandoffs)}, arguments: map[string]any{"phase": "implement", "body": `{"note": "The matrix's handoff."}`},
		want: matrixRecordsWant(apitest.CallTaken(), matrixAtBrowser)},
	{tool: "dispatch_handoff_write", state: "closed-issue",
		targets: map[string]string{"issue": matrixRecord(matrixClosedHandoffs)}, arguments: map[string]any{"phase": "implement", "body": `{"note": "A handoff on a closed issue."}`},
		want: matrixRecordsWant(apitest.CallRefused("ISSUE_CLOSED"), matrixAtBrowser)},
	{tool: "dispatch_handoff_write", state: "body-of-no-object",
		targets: map[string]string{"issue": matrixRecord(matrixHandoffs)}, arguments: map[string]any{"phase": "implement", "body": "[1]"},
		want: matrixRecordsWant(apitest.CallRefused("HANDOFF_INPUT"), matrixAtBrowser)},
	{tool: "dispatch_handoff_write", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixRecord(matrixHandoffs)}, arguments: map[string]any{"phase": "review", "body": `{"note": "A handoff naming another session."}`},
		added:      map[string]any{"actor": matrixOtherSession},
		want:       matrixRecordsWant(apitest.CallTaken(), matrixAtBrowser, matrixProvingSession),
		restricted: new(apitest.CallWant{})},
	{tool: "dispatch_lens", state: "on-the-spec",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, arguments: map[string]any{"on": matrixLensSpec, "kind": "trade-off"},
		want: matrixRecordsWant(apitest.CallTaken())},
	{tool: "dispatch_lens", state: "on-a-private-issue",
		targets:   map[string]string{"issue": matrixRecordsPrivate + "-1"},
		arguments: map[string]any{"on": "dispatch://" + matrixRecordsPrivate + "-1/artifact/verification-md", "kind": "trade-off"},
		want:      matrixRecordsWant(wantTargetNotReadable(), map[string]apitest.CallWant{"browser": apitest.CallTaken(), "project-scoped": apitest.CallRefused("PROJECT_SCOPE")})},
	{tool: "dispatch_lens", state: "unknown-kind",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, arguments: map[string]any{"on": matrixLensSpec, "kind": "matrix-no-such-kind"},
		want: matrixRecordsWant(apitest.CallRefused("INVALID_POINTER"))},
	{tool: "dispatch_lens", state: "missing-on",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, arguments: map[string]any{"on": core.LensAddressForTest(matrixMissingLens), "kind": "trade-off"},
		want: matrixRecordsWant(wantTargetNotReadable())},
	{tool: "dispatch_lens", state: "missing-trigger",
		targets:   map[string]string{"issue": matrixRecord(matrixLenses)},
		arguments: map[string]any{"on": matrixLensSpec, "kind": "trade-off", "triggered_by": core.LensAddressForTest(matrixMissingLens)},
		want:      matrixRecordsWant(wantTargetNotReadable())},
	{tool: "dispatch_lens", state: "trigger-of-no-lens",
		targets:   map[string]string{"issue": matrixRecord(matrixLenses)},
		arguments: map[string]any{"on": matrixLensSpec, "kind": "trade-off", "triggered_by": matrixLensSpec},
		want:      matrixRecordsWant(apitest.CallRefused("INVALID_POINTER"))},
	{tool: "dispatch_lens", state: "gone-on",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, arguments: map[string]any{"on": core.LensAddressForTest(matrixGoneLens), "kind": "trade-off"},
		want: matrixRecordsWant(apitest.CallRefused("NODE_GONE"))},
	{tool: "dispatch_lens", state: "on-a-deleted-document",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, arguments: map[string]any{"on": matrixDeletedNotes, "kind": "trade-off"},
		want: matrixRecordsWant(apitest.CallRefused("ARTIFACT_DELETED"))},
	{tool: "dispatch_lens", state: "project-lens-on-an-author-only-lens",
		targets:   map[string]string{"issue": matrixRecord(matrixLenses)},
		arguments: map[string]any{"on": core.LensAddressForTest(matrixAuthorLens), "kind": "inversion", "visibility": graphstore.VisibilityProject},
		want:      matrixRecordsWant(wantTargetNotReadable(), matrixLensAuthor),
		unseen:    &matrixUnseenTarget},
	{tool: "dispatch_lens", state: "author-only",
		targets:   map[string]string{"issue": matrixRecord(matrixLenses)},
		arguments: map[string]any{"on": matrixLensSpec, "kind": "botec", "visibility": graphstore.VisibilityAuthor},
		want:      matrixRecordsWant(apitest.CallTaken(), map[string]apitest.CallWant{"shared-agent": apitest.CallRefused("AUTHOR_NAMES_NOBODY")})},
	{tool: "dispatch_lens", state: "blank-finding",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, arguments: map[string]any{"on": matrixLensSpec, "kind": "trade-off", "findings": []any{"   "}},
		want:       matrixRecordsWant(apitest.CallRefused("LENS_INPUT")),
		restricted: matrixBodyBeforeTheTarget("LENS_INPUT")},
	{tool: "dispatch_lens", state: "actor-of-another-session",
		targets:   map[string]string{"issue": matrixRecord(matrixLenses)},
		arguments: map[string]any{"on": matrixLensSpec, "kind": "trade-off"},
		added:     map[string]any{"actor": matrixOtherSession},
		want:      matrixRecordsWant(apitest.CallTaken(), matrixProvingSession)},
}
