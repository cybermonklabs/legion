//go:build testhooks

package checks_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestResultEventsConcealThePrivateRecordingIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Visible issue with verification", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Private recording issue", map[string]any{"parent": parent})
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+parent, "verification.md", apitest.SiblingChecks)
	record := func(issue string) string {
		t.Helper()
		body := apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)
		delete(body, "role")
		response := rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/results", body)
		apitest.RequireTaken(t, "record a result against the visible issue's check", response, http.StatusCreated)
		id := apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
		if id == "" {
			t.Fatalf("result has no ID: %s", response.Body)
		}
		return id
	}
	visibleResult, hiddenResult := record(parent), record(child)
	retract := rig.AsPerson(t, http.MethodPost, "/api/v1/results/"+hiddenResult+"/retract", map[string]any{"reason": "The reported result was mistaken."})
	apitest.RequireTaken(t, "retract the child's result", retract, http.StatusCreated)
	rig.MakePrivate(t)
	for _, authorized := range []bool{true, false} {
		read := func(path string) *httptest.ResponseRecorder {
			t.Helper()
			var response *httptest.ResponseRecorder
			if authorized {
				response = rig.AsPerson(t, http.MethodGet, path, nil)
			} else {
				response = rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
			}
			apitest.RequireTaken(t, path, response, http.StatusOK)
			return response
		}
		readEvents := read("/api/v1/issues/" + parent + "/events")
		seen := map[string]bool{}
		seenVisible := false
		for _, event := range apitest.DecodeBody[[]apitest.FeedEvent](t, readEvents) {
			if event.Type != "result.recorded" && event.Type != "result.retracted" {
				continue
			}
			var fields struct {
				Result     string  `json:"result_id"`
				Issue      *string `json:"issue"`
				CheckIssue string  `json:"check_issue"`
			}
			if err := json.Unmarshal(event.Payload, &fields); err != nil {
				t.Fatal(err)
			}
			if fields.Result == visibleResult {
				seenVisible = true
				if fields.Issue == nil || *fields.Issue != parent {
					t.Errorf("visible result's issue is missing: %s", event.Payload)
				}
			}
			if fields.Result == hiddenResult {
				seen[event.Type] = true
				if fields.CheckIssue != parent || authorized && (fields.Issue == nil || *fields.Issue != child) ||
					!authorized && (fields.Issue != nil || bytes.Contains(event.Payload, []byte(`"issue"`))) {
					t.Errorf("%s for authorized=%t: %s", event.Type, authorized, event.Payload)
				}
			}
		}
		if !seenVisible || !seen["result.recorded"] || !seen["result.retracted"] {
			t.Errorf("wrong result events for authorized=%t: %s", authorized, readEvents.Body)
		}
	}
}

func TestACloseCreditsALivePullRequestToOneIssueForEveryReader(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	repositoryID, pullID := apitest.TestPullIDs(repo, 81)
	var pulls atomic.Pointer[string]
	options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{repo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" },
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", Handler: func(w http.ResponseWriter, _ *http.Request) {
			if named := pulls.Load(); named != nil {
				fmt.Fprint(w, *named)
				return
			}
			fmt.Fprint(w, `[]`)
		}})
	rig := testserver.NewPrivateProjectRig(t, options)
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		apitest.RequireTaken(t, "name the repository of "+project, rig.AsPerson(t, http.MethodPut, "/api/v1/projects/"+project+"/default-repository",
			map[string]any{"repo": repo}), http.StatusOK)
	}
	visible := rig.Issue(t, apitest.BrokerTestProject, "The work that waits for its check", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "The work of the branch", nil)
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+visible, "verification.md",
		":::check{#k1 when=\"before_merge\" surface=\"cli\" run=\"go test ./...\"}\nThe change passes at its head.\n:::\n")
	body := apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)
	delete(body, "role")
	apitest.RequireTaken(t, "record a pass at a commit GitHub names no pull request for",
		rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+visible+"/results", body), http.StatusCreated)
	rig.MakePrivate(t)

	read := func(who, branch string) []string {
		t.Helper()
		named := fmt.Sprintf(`[{"id":%d,"number":81,"title":%q,"body":"","html_url":"https://github.com/%[3]s/pull/81","state":"open","merged":false,
			"updated_at":"2026-11-05T07:15:08Z","head":{"ref":%[4]q,"sha":%[5]q,"repo":{"id":%[6]d,"full_name":%[3]q}},
			"base":{"ref":"main","repo":{"id":%[6]d,"full_name":%[3]q}}}]`, pullID, visible+": the change", repo, branch, apitest.HeadCommit, repositoryID)
		pulls.Store(&named)
		var response *httptest.ResponseRecorder
		if path := "/api/v2/issues/" + visible + "/close"; who == "a member of both projects" {
			response = rig.AsPerson(t, http.MethodGet, path, nil)
		} else {
			response = rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
		}
		apitest.RequireTaken(t, "read the close as "+who, response, http.StatusOK)
		if strings.Contains(response.Body.String(), hidden) {
			t.Errorf("the close that %s reads names %s: %s", who, hidden, response.Body)
		}
		var held []string
		for _, blocker := range apitest.DecodeBody[api.IssueCloseStateForTest](t, response).Blockers {
			if strings.HasPrefix(blocker.Rule, "CLOSE_CHECK_") {
				held = append(held, blocker.Keys...)
			}
		}
		return held
	}
	for _, who := range []string{"a member of both projects", "a reader of one project"} {
		if held := read(who, "legion/"+hidden); !reflect.DeepEqual(held, []string{"k1"}) {
			t.Errorf("while the branch names the hidden issue, %s reads the held checks %v, want k1: the pass is at another issue's head", who, held)
		}
		if held := read(who, "legion/"+visible); slices.Contains(held, "k1") {
			t.Errorf("while the branch names the visible issue, %s reads the held checks %v, want k1 to stand", who, held)
		}
	}
}

type ciJobCheck struct {
	rig             *testserver.PrivateProjectRig
	listener        *apitest.ListenerBridgeFixture
	owner, recorder string
	check           displaymodel.CheckBlock
}

func newCIJobCheck(t *testing.T, conclusion string) ciJobCheck {
	t.Helper()
	c := ciJobCheck{listener: &apitest.ListenerBridgeFixture{}}
	c.listener.Set(settledBridgeFixture(conclusion), true, nil)
	c.rig = testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{CiRecords: c.listener, StagedCI: true})
	testserver.SeedMember(t, c.rig.Database, c.rig.Deps, "bob", "full", "")
	testserver.SetDefaultRepository(t, c.rig.Handler, apitest.BrokerTestProject, apitest.MarksOwnRepo)
	c.owner = c.rig.Issue(t, apitest.BrokerTestProject, "Owns the check", nil)
	c.recorder = c.rig.Issue(t, apitest.PrivateTestProject, "Records a result of it", nil)
	apitest.WriteHead(t, c.rig.Database, apitest.MarksOwnRepo, 70, apitest.HeadCommit, "open", c.owner)
	apitest.UploadDocument(t, c.rig.Handler, "/api/v1/issues/"+c.owner, "verification.md",
		apitest.CiCheckBlock("k1", `negative_control="Make the fixture fail." ci_check="runme"`))
	testserver.AwaitSettledDocuments(t, c.rig.Database)
	c.check = apitest.CheckOf(t, apitest.ReadResults(t, c.rig.Handler, c.owner), "k1")
	return c
}

func (c ciJobCheck) seedHiddenPass(t *testing.T, ciAbsent bool, superseded int16) {
	t.Helper()
	apitest.SeedExec(t, c.rig.Database, "the result of the other project's issue", `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
			role, commit_sha, commit_repo, verdict, negative_control, actor, ci_absent, ci_superseded)
		values ($1, $2, $3, 'k1', $4, $5, 'tester', $6, $7, 'pass', 'The broken build failed.', '{"kind":"user","id":"alice"}', $8, $9)
	`, c.recorder, c.owner, c.check.ArtifactID, c.check.Version, c.check.SHA256, apitest.HeadCommit, apitest.MarksOwnRepo, ciAbsent, superseded)
}

func TestAHiddenSupersededResultRefusesAnAgentResultToEverybody(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		superseded int16
		refusal    string
	}{
		{"CI's own run replaced it", int16(core.CiSupersededFailureForTest), "CHECK_PROVED_BY_CI"},
		{"no CI run replaced it", int16(core.CiNeverSupersededForTest), ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newCIJobCheck(t, "")
			c.seedHiddenPass(t, true, row.superseded)
			for _, private := range []bool{false, true} {
				if private {
					c.rig.MakePrivate(t)
				}
				for _, version := range []string{"v1", "v2"} {
					for _, write := range []struct {
						suffix string
						taken  int
					}{{"/dry-run", http.StatusOK}, {"", http.StatusCreated}} {
						want := write.taken
						if row.refusal != "" {
							want = http.StatusConflict
						}
						path := "/api/" + version + "/issues/" + c.owner + "/results" + write.suffix
						for _, login := range []string{"bob", apitest.BrokerTestPerson} {
							response := apitest.DispatchRequest(t, c.rig.Handler, http.MethodPost, path,
								apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"role": ""}), login)
							if response.Code != want || apitest.ResponseCode(t, response) != row.refusal || strings.Contains(response.Body.String(), c.recorder) {
								t.Fatalf("private=%t: POST %s as %s = %d %s, want %d %s without %s",
									private, path, login, response.Code, response.Body, want, row.refusal, c.recorder)
							}
						}
					}
				}
			}
		})
	}
}

func TestAHiddenResultTakesACheckFromItsCIJobForEverybody(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		recorded bool
		refusal  string
	}{
		{"a result that did not wait for the job", true, ""},
		{"no result", false, "CHECK_PROVED_BY_CI"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newCIJobCheck(t, "success")
			if row.recorded {
				c.seedHiddenPass(t, false, int16(core.CiNeverSupersededForTest))
			}
			record := func(login, path string, taken int) {
				t.Helper()
				want := taken
				if row.refusal != "" {
					want = http.StatusConflict
				}
				response := apitest.DispatchRequest(t, c.rig.Handler, http.MethodPost, path,
					apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"role": ""}), login)
				if response.Code != want || apitest.ResponseCode(t, response) != row.refusal || strings.Contains(response.Body.String(), c.recorder) {
					t.Errorf("POST %s as %s = %d %s, want %d %s without %s", path, login, response.Code, response.Body, want, row.refusal, c.recorder)
				}
			}
			for _, private := range []bool{false, true} {
				if private {
					c.rig.MakePrivate(t)
				}
				for _, version := range []string{"v1", "v2"} {
					for _, login := range []string{apitest.BrokerTestPerson, "bob"} {
						record(login, "/api/"+version+"/issues/"+c.owner+"/results/dry-run", http.StatusOK)
					}
				}
			}
			record("bob", "/api/v1/issues/"+c.owner+"/results", http.StatusCreated)
		})
	}
}

func TestAHiddenResultThatCIReplacedDuringAReadLeavesTheCheckUnread(t *testing.T) {
	t.Parallel()
	c := newCIJobCheck(t, "")
	results := "/api/v1/issues/" + c.owner + "/results"
	testserver.EachHeadResult(t, c.rig.Handler, c.owner, "k1", "tester", "pass", apitest.HeadCommit)
	c.rig.MakePrivate(t)
	read := func(login string) (displaymodel.CheckBlock, string) {
		t.Helper()
		response := apitest.DispatchRequest(t, c.rig.Handler, http.MethodGet, results, nil, login)
		apitest.RequireTaken(t, login+" reads the results", response, http.StatusOK)
		return apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, response), "k1"), response.Body.String()
	}
	if check, _ := read("bob"); check.CI != nil || check.PassStands.Answer != model.PassStandsYes {
		t.Fatalf("while no CI run replaced a result, k1 has CI %+v and stands %+v, want the pass to stand", check.CI, check.PassStands)
	}
	var once sync.Once
	c.listener.BeforeRead = func(context.Context) {
		once.Do(func() { c.seedHiddenPass(t, true, int16(core.CiSupersededFailureForTest)) })
	}
	for _, login := range []string{"bob", apitest.BrokerTestPerson} {
		check, body := read(login)
		if check.CI == nil || check.CI.State != model.CIStateUnread || !strings.Contains(check.CI.Detail, "superseded the agent's result") ||
			check.PassStands.Answer != model.PassStandsUnknown {
			t.Errorf("once a CI run replaced a hidden result, %s reads k1 with CI %+v and standing %+v, want its CI unread and unknown", login, check.CI, check.PassStands)
		}
		if login == "bob" && strings.Contains(body, c.recorder) {
			t.Errorf("the read of a person outside the project names %s: %s", c.recorder, body)
		}
	}
}

type hiddenMeasurement struct {
	rig                                       *testserver.PrivateProjectRig
	owner, recorder                           string
	earlier, hidden, later                    string
	visibleFail, hiddenPass, hiddenPassOfNone string
}

func newHiddenMeasurement(t *testing.T) hiddenMeasurement {
	t.Helper()
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	github.Carry("main", apitest.HeadCommit)
	rig := testserver.NewPrivateProjectRig(t, options)
	for _, person := range []string{"bob", "carol"} {
		testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "")
	}
	testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.MarksOwnRepo)
	m := hiddenMeasurement{rig: rig, owner: rig.Issue(t, apitest.BrokerTestProject, "Owns the checks", nil)}
	m.recorder = rig.Issue(t, apitest.PrivateTestProject, "Records results of them", map[string]any{"parent": m.owner})
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+m.owner, "verification.md", branchNewestChecks+"\n"+apitest.SiblingChecks)
	record := func(issue, check, verdict string) string {
		t.Helper()
		fields := map[string]any{"role": "", "run_branch": "main"}
		if verdict == "fail" {
			fields["failed"] = 1
		}
		return apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, "bob",
			apitest.ResultBody("dispatch://"+m.owner+"/artifact/verification-md#b-"+check, verdict, apitest.HeadCommit, fields)).ID
	}
	m.earlier, m.hidden, m.later = record(m.owner, "d9", "fail"), record(m.recorder, "d9", "fail"), record(m.owner, "d9", "pass")
	m.visibleFail, m.hiddenPass = record(m.owner, "k1", "fail"), record(m.recorder, "k1", "pass")
	m.hiddenPassOfNone = record(m.recorder, "k3", "pass")
	annotateTestResult(t, rig.Handler, m.later, m.hidden)
	return m
}

func TestAHiddenExplanationRefusesASecondOneInTheSameWords(t *testing.T) {
	t.Parallel()
	m := newHiddenMeasurement(t)
	explain := func() *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, m.rig.Handler, http.MethodPut, "/api/v2/results/"+m.later+"/supersession",
			apitest.SupersessionBody(m.earlier, "The repaired gateway passed the same check."), "carol")
	}
	public := explain()
	if public.Code != http.StatusConflict || apitest.ResponseCode(t, public) != "RESULT_SUPERSESSION_CONFLICT" {
		t.Fatalf("a second explanation while every project is public = %d %s, want 409 RESULT_SUPERSESSION_CONFLICT", public.Code, public.Body)
	}
	m.rig.MakePrivate(t)
	private := explain()
	if private.Code != public.Code || private.Body.String() != public.Body.String() {
		t.Errorf("a second explanation beside a hidden one = %d %s, want the answer beside a visible one: %d %s",
			private.Code, private.Body, public.Code, public.Body)
	}
	for _, name := range []string{m.hidden, m.recorder} {
		if strings.Contains(private.Body.String(), name) {
			t.Errorf("the refusal names %s: %s", name, private.Body)
		}
	}
	var stored string
	if err := m.rig.Database.Pool.QueryRow(t.Context(), `
		select string_agg(earlier_result_id::text, ' ') from check_result_supersessions where later_result_id = $1
	`, m.later).Scan(&stored); err != nil || stored != m.hidden {
		t.Errorf("the stored explanation names %q (%v), want the hidden result %s", stored, err, m.hidden)
	}
	apitest.SeedExec(t, m.rig.Database, "no hidden explanation", `delete from check_result_supersessions where later_result_id = $1`, m.later)
	apitest.RequireTaken(t, "explain the result once no explanation stands", explain(), http.StatusOK)
}

func TestAReadKeepsTheVerdictOfTheResultsThatItHides(t *testing.T) {
	t.Parallel()
	m := newHiddenMeasurement(t)
	m.rig.MakePrivate(t)
	member := testserver.AsRequestOf(m.rig.Served, apitest.BrokerTestPerson)
	body, reader, err := m.rig.Served.ReadIssueChecksView(member, m.owner, apitest.HeadCommit, true, nil, nil, core.ResultsView{})
	if err != nil {
		t.Fatal(err)
	}
	read := func() string {
		t.Helper()
		text, err := json.Marshal(body.Checks)
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	judged := read()
	given, err := m.rig.Served.HideUnseenResults(member, reader, body.Checks)
	if err != nil || len(given) != 0 || read() != judged {
		t.Fatalf("a member of both projects loses results: given=%v error=%v\n%s\nwant\n%s", given, err, read(), judged)
	}
	verdicts := map[string]string{}
	for _, check := range body.Checks {
		verdicts[check.BlockID] = check.PassStands.Answer + " " + check.PassStands.Reason
	}
	if verdicts["k1"] != "unknown pass_and_fail" || verdicts["k3"] != "yes " {
		t.Fatalf("the verdicts of every result = %v, want k1 unknown for pass_and_fail and k3 yes", verdicts)
	}

	given, err = m.rig.Served.HideUnseenResults(testserver.AsRequestOf(m.rig.Served, "carol"), reader, body.Checks)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string][]string{}
	for _, check := range body.Checks {
		if got := check.PassStands.Answer + " " + check.PassStands.Reason; got != verdicts[check.BlockID] {
			t.Errorf("the verdict of %s = %q once results are hidden, want %q", check.BlockID, got, verdicts[check.BlockID])
		}
		if len(check.PassStands.Roles) != 0 || check.BlockID == "k3" && check.PassStands.NoRole {
			t.Errorf("the verdict of %s tells who recorded a hidden pass: %+v", check.BlockID, check.PassStands)
		}
		for _, result := range check.Results {
			seen[check.BlockID] = append(seen[check.BlockID], result.ID)
			if result.Supersession != nil {
				t.Errorf("result %s names the hidden result that it supersedes: %+v", result.ID, result.Supersession)
			}
		}
	}
	if want := map[string][]string{"d9": {m.later, m.earlier}, "k1": {m.visibleFail}}; !reflect.DeepEqual(seen, want) {
		t.Errorf("a reader of one project sees the results %v, want %v", seen, want)
	}
	for _, name := range []string{m.hidden, m.hiddenPass, m.hiddenPassOfNone, m.recorder} {
		if strings.Contains(read(), name) {
			t.Errorf("the checks that a reader of one project gets name %s: %s", name, read())
		}
	}
	if k1, k3 := given["k1"], given["k3"]; k1.Answer != "no" || k1.Reason != "fail" || k3.Answer != "no" || k3.Reason != "no_result" {
		t.Errorf("the visible results alone give k1 %+v and k3 %+v, want no for fail and no for no_result", k1, k3)
	}
}
