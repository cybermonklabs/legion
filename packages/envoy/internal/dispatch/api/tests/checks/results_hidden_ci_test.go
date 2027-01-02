//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type hiddenCICheck struct {
	rig             *testserver.PrivateProjectRig
	listener        *apitest.ListenerBridgeFixture
	owner, recorder string
	check           displaymodel.CheckBlock
}

func newHiddenCICheck(t *testing.T, conclusion string) hiddenCICheck {
	t.Helper()
	c := hiddenCICheck{listener: &apitest.ListenerBridgeFixture{}}
	c.listener.Set(settledBridgeFixture(conclusion), true, nil)
	c.rig = testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{CiRecords: c.listener, StagedCI: true})
	testserver.SeedMember(t, c.rig.Database, c.rig.Deps, apitest.UnlistedPerson, "full", "")
	testserver.SetDefaultRepository(t, c.rig.Handler, apitest.BrokerTestProject, apitest.MarksOwnRepo)
	c.owner = c.rig.Issue(t, apitest.BrokerTestProject, "Owns the check", nil)
	c.recorder = c.rig.Issue(t, apitest.PrivateTestProject, "Records a result of it", nil)
	apitest.WriteHead(t, c.rig.Database, apitest.MarksOwnRepo, 70, apitest.HeadCommit, "open", c.owner)
	apitest.UploadDocument(t, c.rig.Handler, "/api/v1/issues/"+c.owner, "verification.md",
		apitest.CiCheckBlock("k1", `negative_control="Make the fixture fail." ci_check="runme"`))
	testserver.AwaitSettledDocuments(t, c.rig.Database)
	c.check = apitest.CheckOf(t, apitest.ReadResults(t, c.rig.Handler, c.owner), "k1")
	c.rig.MakePrivate(t)
	return c
}

func (c hiddenCICheck) seedHiddenPass(t *testing.T, ciAbsent bool, superseded int16) {
	t.Helper()
	apitest.SeedExec(t, c.rig.Database, "the result of the hidden issue", `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
			role, commit_sha, commit_repo, verdict, negative_control, actor, ci_absent, ci_superseded)
		values ($1, $2, $3, 'k1', $4, $5, 'tester', $6, $7, 'pass', 'The broken build failed.', '{"kind":"user","id":"alice"}', $8, $9)
	`, c.recorder, c.owner, c.check.ArtifactID, c.check.Version, c.check.SHA256, apitest.HeadCommit, apitest.MarksOwnRepo, ciAbsent, superseded)
}

func (c hiddenCICheck) stored(t *testing.T) (fallbacks, ordinary int64) {
	t.Helper()
	count := func(ciAbsent bool) int64 {
		return apitest.CountRows(t, c.rig.Database, `select count(*) from check_results where issue_key = $1 and ci_absent = $2`, c.owner, ciAbsent)
	}
	return count(true), count(false)
}

var resultWriteRoutes = []string{
	"POST /api/v1/issues/{key}/results/dry-run", "POST /api/v2/issues/{key}/results/dry-run",
	"POST /api/v1/issues/{key}/results", "POST /api/v2/issues/{key}/results",
}

func TestAHiddenResultDecidesAWriteOnARequestPoolForEverybody(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, conclusion    string
		ciAbsent            bool
		superseded          int16
		refusal             string
		fallbacks, ordinary int64
	}{
		{"CI's own run replaced the hidden result", "", true, int16(checkkit.CiSupersededFailureForTest), "CHECK_PROVED_BY_CI", 0, 0},
		{"no CI run replaced the hidden result", "", true, int16(checkkit.CiNeverSupersededForTest), "", 4, 0},
		{"the hidden result did not wait for the job, which passed", "success", false, int16(checkkit.CiNeverSupersededForTest), "", 0, 4},
		{"the hidden result did not wait for the job, which has no run", "", false, int16(checkkit.CiNeverSupersededForTest), "", 0, 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newHiddenCICheck(t, row.conclusion)
			c.seedHiddenPass(t, row.ciAbsent, row.superseded)
			handler := testserver.RoutesOnRequests(t, c.rig.Database, c.rig.Served, resultWriteRoutes...)
			for _, route := range resultWriteRoutes {
				path, want := strings.Replace(strings.TrimPrefix(route, "POST "), "{key}", c.owner, 1), http.StatusCreated
				switch {
				case row.refusal != "":
					want = http.StatusConflict
				case strings.HasSuffix(path, "/dry-run"):
					want = http.StatusOK
				}
				for _, login := range []string{apitest.BrokerTestPerson, apitest.UnlistedPerson} {
					answer := apitest.DispatchRequest(t, handler, http.MethodPost, path,
						apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil), login)
					if answer.Code != want || apitest.ResponseCode(t, answer) != row.refusal || strings.Contains(answer.Body.String(), c.recorder) {
						t.Errorf("%s as %s = %d %s, want %d %s without %s", route, login, answer.Code, answer.Body, want, row.refusal, c.recorder)
					}
				}
			}
			if fallbacks, ordinary := c.stored(t); fallbacks != row.fallbacks || ordinary != row.ordinary {
				t.Errorf("the writes stored %d fallbacks and %d ordinary results, want %d and %d", fallbacks, ordinary, row.fallbacks, row.ordinary)
			}
		})
	}
}

func TestAHiddenResultThatCIReplacedDuringAReadOnARequestPoolLeavesTheCheckUnread(t *testing.T) {
	t.Parallel()
	c := newHiddenCICheck(t, "")
	testserver.EachHeadResult(t, c.rig.Handler, c.owner, "k1", "tester", "pass", apitest.HeadCommit)
	handler := testserver.RoutesOnRequests(t, c.rig.Database, c.rig.Served, "GET /api/v1/issues/{key}/results")
	read := func(login string) (displaymodel.CheckBlock, *httptest.ResponseRecorder) {
		t.Helper()
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+c.owner+"/results", nil, login)
		apitest.RequireTaken(t, login+" reads the results", answer, http.StatusOK)
		return apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, answer), "k1"), answer
	}
	if check, _ := read(apitest.UnlistedPerson); check.CI != nil || check.PassStands.Answer != model.PassStandsYes {
		t.Fatalf("while no CI run replaced a result, k1 has CI %+v and stands %+v, want the pass to stand", check.CI, check.PassStands)
	}
	var once sync.Once
	c.listener.BeforeRead = func(context.Context) {
		once.Do(func() { c.seedHiddenPass(t, true, int16(checkkit.CiSupersededFailureForTest)) })
	}
	for _, login := range []string{apitest.UnlistedPerson, apitest.BrokerTestPerson} {
		check, answer := read(login)
		if check.CI == nil || check.CI.State != model.CIStateUnread || check.PassStands.Answer != model.PassStandsUnknown {
			t.Errorf("once a CI run replaced a hidden result, %s reads k1 with CI %+v and standing %+v, want its CI unread and unknown", login, check.CI, check.PassStands)
		}
		if login == apitest.UnlistedPerson && strings.Contains(answer.Body.String(), c.recorder) {
			t.Errorf("the read of a person outside the project names %s: %s", c.recorder, answer.Body)
		}
	}
}

// A read at a cut judges whether a check carrying ci_check is CI's from every result recorded
// against it, as the present read does, and withholds from its reader only the results the reader
// may not see: k1 holds a pass recorded by hand against its words on an issue the unlisted person
// cannot see, so k1 reads as an ordinary check at the cut for that person too.
func TestAReadAtACutJudgesACICheckByAHandResultItsReaderCannotSee(t *testing.T) {
	t.Parallel()
	c := newHiddenCICheck(t, "")
	c.seedHiddenPass(t, false, int16(checkkit.CiNeverSupersededForTest))
	cut := testserver.SettledResultsCut(t, c.rig.Database, c.rig.Served)
	results := "/api/v1/issues/" + c.owner + "/results"
	for _, reader := range []struct {
		login   string
		visible int
	}{
		{apitest.BrokerTestPerson, 1},
		{apitest.UnlistedPerson, 0},
	} {
		answer := apitest.DispatchRequest(t, c.rig.Handler, http.MethodGet, results, nil, reader.login)
		apitest.RequireTaken(t, reader.login+" reads the results", answer, http.StatusOK)
		if live := apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, answer), "k1"); live.CI != nil {
			t.Fatalf("control: the present read of k1 as %s has CI %+v, want an ordinary check", reader.login, live.CI)
		}
		checks, absent := testserver.ReadChecksAtTheCutAs(t, c.rig.Handler, results, cut, reader.login)
		if check, held := checks["k1"]; !held || len(check.Results) != reader.visible {
			t.Fatalf("the read at the cut as %s holds k1 %+v, want it with %d results shown", reader.login, check, reader.visible)
		}
		if slices.Contains(strings.Split(absent, ","), "/checks/*/ci") {
			t.Errorf("the read at the cut as %s names %q as left out, /checks/*/ci among them; want k1 read as an ordinary check", reader.login, absent)
		}
	}
}
