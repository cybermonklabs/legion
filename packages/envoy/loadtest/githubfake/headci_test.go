package githubfake_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

type fakeApp struct {
	ID   int64  `json:"id"`
	Slug string `json:"slug"`
}

type fakeRun struct {
	ID          int64                      `json:"id"`
	Name        string                     `json:"name"`
	HeadSHA     string                     `json:"head_sha"`
	Status      string                     `json:"status"`
	Conclusion  string                     `json:"conclusion"`
	StartedAt   time.Time                  `json:"started_at"`
	CompletedAt time.Time                  `json:"completed_at"`
	CheckSuite  map[string]json.RawMessage `json:"check_suite"`
	App         fakeApp                    `json:"app"`
}

type fakeSuite struct {
	ID                   int64     `json:"id"`
	HeadSHA              string    `json:"head_sha"`
	Status               string    `json:"status"`
	Conclusion           string    `json:"conclusion"`
	App                  fakeApp   `json:"app"`
	LatestCheckRunsCount int       `json:"latest_check_runs_count"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

type fakeWorkflowRun struct {
	ID           int64     `json:"id"`
	CheckSuiteID int64     `json:"check_suite_id"`
	RunAttempt   int       `json:"run_attempt"`
	HeadSHA      string    `json:"head_sha"`
	Status       string    `json:"status"`
	Conclusion   string    `json:"conclusion"`
	CreatedAt    time.Time `json:"created_at"`
	RunStartedAt time.Time `json:"run_started_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type fakeHeadCI struct {
	runs         []fakeRun
	suites       []fakeSuite
	workflowRuns []fakeWorkflowRun
	bodies       [][]byte
}

func readHeadCI(t *testing.T, base, token, repository, sha string) fakeHeadCI {
	t.Helper()
	var ci fakeHeadCI
	for _, path := range []string{"/commits/" + sha + "/check-runs?filter=all&per_page=100", "/commits/" + sha + "/check-suites?per_page=100", "/actions/runs?head_sha=" + sha} {
		response, body := call(t, http.MethodGet, base+"/repos/"+repository+path, token, nil, nil)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("GET %s of %s answered %d %s", path, repository, response.StatusCode, body)
		}
		ci.bodies = append(ci.bodies, body)
	}
	ci.runs = decode[struct {
		CheckRuns []fakeRun `json:"check_runs"`
	}](t, ci.bodies[0]).CheckRuns
	ci.suites = decode[struct {
		CheckSuites []fakeSuite `json:"check_suites"`
	}](t, ci.bodies[1]).CheckSuites
	ci.workflowRuns = decode[struct {
		WorkflowRuns []fakeWorkflowRun `json:"workflow_runs"`
	}](t, ci.bodies[2]).WorkflowRuns
	return ci
}

func checkOneRecord(t *testing.T, ci fakeHeadCI, sha string, count int, made time.Time) {
	t.Helper()
	if len(ci.runs) != count || len(ci.suites) != 1 || len(ci.workflowRuns) != 1 {
		t.Fatalf("head %s answered %d runs, %d suites and %d workflow runs; want %d runs of one suite and its one workflow run", sha, len(ci.runs), len(ci.suites), len(ci.workflowRuns), count)
	}
	suite, run := ci.suites[0], ci.workflowRuns[0]
	if suite.HeadSHA != sha || suite.App.ID != 15368 || suite.App.Slug != "github-actions" || suite.Status != "completed" ||
		suite.Conclusion != "success" || suite.LatestCheckRunsCount != count || !suite.CreatedAt.Equal(made) {
		t.Errorf("head %s's suite is %+v; want GitHub Actions' completed suite of %d runs at the head, made at %s", sha, suite, count, made)
	}
	done := made.Add(time.Minute)
	for _, r := range ci.runs {
		if r.HeadSHA != sha || string(r.CheckSuite["id"]) != strconv.FormatInt(suite.ID, 10) || len(r.CheckSuite) != 1 || r.App.ID != suite.App.ID ||
			r.Status != "completed" || r.Conclusion != "success" || !r.StartedAt.Equal(made) || !r.CompletedAt.Equal(done) {
			t.Errorf("head %s's run %+v; want a run of suite %d, which it names by its id alone, as GitHub's REST answer does, started at %s and completed at %s", sha, r, suite.ID, made, done)
		}
	}
	if !suite.UpdatedAt.Equal(done) {
		t.Errorf("head %s's suite was updated at %s; want at its runs' completion, %s", sha, suite.UpdatedAt, done)
	}
	if run.CheckSuiteID != suite.ID || run.RunAttempt != 1 || run.HeadSHA != sha || run.Status != "completed" || run.Conclusion != "success" ||
		!run.CreatedAt.Equal(made) || !run.RunStartedAt.Equal(made) || !run.UpdatedAt.Equal(done) {
		t.Errorf("head %s's workflow run is %+v; want suite %d's one attempt, completed, started at %s and updated at %s", sha, run, suite.ID, made, done)
	}
}

// A head's CI is one record: its check runs name one completed GitHub Actions suite by its id
// alone, as GitHub's REST answer does, its check-suites list holds that suite counting those runs,
// and its workflow-runs list holds that suite's one attempt, and each read answers the same bytes.
// Each is made at 2026-12-01 until the fake is told to make every head's CI (CIMadePath), and from
// then on a minute before that call, run for that minute, so no time it answers is after the call.
// A head that draws no check run has no suite and no workflow run.
func TestAHeadsCIIsOneRecordMadeWhenTheFakeIsTold(t *testing.T) {
	t.Parallel()
	const repository = "acme/widgets"
	sample := sampleOf(nil, 0, 4)
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Sample: sample})
	installation := mint(t, base, repository)
	var withRuns, bare string
	for number := 1; withRuns == "" || bare == ""; number++ {
		switch sha := githubfake.HeadSHA(repository, number); sample.CheckRunCount(sha) {
		case 4:
			withRuns = cmp.Or(withRuns, sha)
		case 0:
			bare = cmp.Or(bare, sha)
		}
	}

	checkOneRecord(t, readHeadCI(t, base, installation, repository, withRuns), withRuns, 4, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	called := time.Now().UTC().Truncate(time.Second)
	response, body := call(t, http.MethodPost, base+githubfake.CIMadePath, "", nil, nil)
	answered := time.Now()
	made := decode[struct {
		MadeAt time.Time `json:"made_at"`
	}](t, body).MadeAt
	if done := made.Add(time.Minute); response.StatusCode != http.StatusOK || done.Before(called) || done.After(answered) || made.Nanosecond() != 0 {
		t.Fatalf("POST %s answered %d %s; want 200 and a minute before the fake's clock as it answered, in whole seconds", githubfake.CIMadePath, response.StatusCode, body)
	}
	after := readHeadCI(t, base, installation, repository, withRuns)
	checkOneRecord(t, after, withRuns, 4, made)
	if again := readHeadCI(t, base, installation, repository, withRuns); !slices.EqualFunc(after.bodies, again.bodies, bytes.Equal) {
		t.Errorf("head %s answered its CI differently on a second read:\n%s\nthen\n%s", withRuns, after.bodies, again.bodies)
	}
	if none := readHeadCI(t, base, installation, repository, bare); len(none.runs)+len(none.suites)+len(none.workflowRuns) != 0 {
		t.Errorf("head %s draws no check run and answered %+v; want no run, suite or workflow run", bare, none)
	}
	response, body = call(t, http.MethodPut, base+githubfake.CIMadePath, "", nil, nil)
	allowed := strings.Split(strings.ReplaceAll(response.Header.Get("Allow"), " ", ""), ",")
	slices.Sort(allowed)
	if response.StatusCode != http.StatusMethodNotAllowed || !slices.Equal(allowed, []string{http.MethodGet, http.MethodPost}) {
		t.Errorf("PUT %s answered %d %s (Allow %q); want 405 naming GET and POST", githubfake.CIMadePath, response.StatusCode, body, response.Header.Get("Allow"))
	}
	if counts := countsOf(t, base); counts.Unhandled != 0 || sum(counts.Requests["GET /repos/{owner}/{repo}/commits/{sha}/check-suites"]) != 4 {
		t.Errorf("the fake counted %d unhandled and the check-suites reads %v; want none unhandled and the 4 reads, the calls to %s uncounted", counts.Unhandled, counts.Requests["GET /repos/{owner}/{repo}/commits/{sha}/check-suites"], githubfake.CIMadePath)
	}
}

// Two repositories at one commit hold two CI records: GitHub numbers check suites, check runs and
// workflow runs across every repository, so a head's ids are drawn from its repository and its SHA,
// and no id of one repository's record is an id of the other's.
func TestTwoRepositoriesAtOneCommitHoldDistinctCIIDs(t *testing.T) {
	t.Parallel()
	const widgets, plant = "acme/widgets", "globex/plant"
	sample := sampleOf(nil, 4)
	base := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Sample: sample})
	sha := githubfake.HeadSHA(widgets, 1)
	made := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	owner := map[int64]string{}
	for _, repository := range []string{widgets, plant} {
		ci := readHeadCI(t, base, mint(t, base, repository), repository, sha)
		checkOneRecord(t, ci, sha, 4, made)
		ids := []int64{ci.suites[0].ID}
		for _, r := range ci.runs {
			ids = append(ids, r.ID)
		}
		for _, id := range ids {
			if other, taken := owner[id]; taken {
				t.Errorf("%s and %s at %s both answer id %d; want each repository's suite, workflow run and check runs under ids of its own", other, repository, sha, id)
			}
			owner[id] = repository
		}
	}
}

const backfillEpoch = int64(1766000000000000)

func activateLane(t *testing.T, pool *store.Pool, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control)
		values (1, 'activate', 'githubfake-test', 'githubfake-test', $1, $2, 0, 'lane-control:1:githubfake-test', '{}')`, at, backfillEpoch); err != nil {
		t.Fatalf("record the CI lane's activation at %s: %v", at, err)
	}
}

func backfillRead(t *testing.T, base string, pool *store.Pool, repository, sha string, listed func(member string) bool) cievents.Head {
	t.Helper()
	ctx := t.Context()
	owner, name, _ := strings.Cut(repository, "/")
	client := appClient(t, base)
	token, err := client.RepositoryToken(ctx, owner, name)
	if err != nil {
		t.Fatalf("mint a token of %s through the server's client: %v", repository, err)
	}
	started := time.Now().UTC()
	commit := githubapp.RepoPath(owner, name) + "/commits/" + url.PathEscape(sha)
	var raws []cievents.Raw
	for _, list := range []struct{ kind, member, path string }{
		{contracts.GithubCheckRun, "check_runs", commit + "/check-runs?filter=all"},
		{contracts.GithubCheckSuite, "check_suites", commit + "/check-suites"},
		{contracts.GithubWorkflowRun, "workflow_runs", githubapp.RepoPath(owner, name) + "/actions/runs?head_sha=" + url.QueryEscape(sha)},
	} {
		err := client.ReadListPages(ctx, token, list.path, 100, 0, githubapp.PollResponseLimit, nil, func(page []byte) (bool, error) {
			var answer map[string]json.RawMessage
			if err := json.Unmarshal(page, &answer); err != nil {
				t.Fatalf("decode a page of %s: %v", list.path, err)
			}
			var bodies []json.RawMessage
			if err := json.Unmarshal(answer[list.member], &bodies); err != nil || bodies == nil {
				t.Fatalf("the page of %s holds no list %s: %s", list.path, list.member, page)
			}
			if !listed(list.member) {
				return false, nil
			}
			for _, body := range bodies {
				var named struct {
					ID int64 `json:"id"`
				}
				if err := json.Unmarshal(body, &named); err != nil || named.ID <= 0 {
					t.Fatalf("the page of %s holds an object with no id: %s", list.path, body)
				}
				envelope := contracts.GithubCIRepairEnvelope(contracts.RepairInput{
					Kind: list.kind, Repo: repository, ObjectID: named.ID, HeadSHA: sha, Reason: contracts.RepairColdStart,
					BoundaryEpoch: backfillEpoch, ReadAt: started, Status: http.StatusOK, Phase: contracts.RepairPhaseObject,
					BackfillStartedAt: started, Body: body,
				})
				data, err := json.Marshal(envelope)
				if err != nil {
					t.Fatal(err)
				}
				raws = append(raws, cievents.Raw{Subject: envelope.Topic, Data: data, StreamEpoch: backfillEpoch, StreamSeq: uint64(len(raws) + 1), PublishedAt: started})
			}
			return false, nil
		})
		if err != nil {
			t.Fatalf("read the %s of %s through the server's client: %v", list.member, sha, err)
		}
	}
	statuses, end, err := client.CommitStatusList(ctx, token, owner, name, sha, nil, 10, nil)
	if err != nil || !end || len(statuses) != 0 {
		t.Fatalf("the status list of %s read %d statuses, end %t, %v; want its end, empty", sha, len(statuses), end, err)
	}
	cieventstest.Apply(t, pool, raws...)
	head, err := cievents.Read(ctx, pool, repository, sha)
	if err != nil {
		t.Fatalf("read the record of %s: %v", sha, err)
	}
	return head
}

func gapReasons(head cievents.Head) []string {
	reasons := make([]string, 0, len(head.Missing))
	for _, gap := range head.Missing {
		reasons = append(reasons, gap.Reason)
	}
	return reasons
}

// The CI backfill (cmd/dispatch's ci-backfill) reads a head's check runs, check suites and workflow
// runs, and its status list, through the server's own client on the backfill's paths, and
// publishes each object it lists as a cold-start answer, which the CI intake's handlers apply to
// Dispatch's record (cieventstest.Apply). On a lane activated 11 minutes before the fake is told to
// make every head's CI (CIMadePath), as cluster.sh's lane step tells it after its 10-minute wait,
// the record reads the head whole, its suite current and of all its runs: each run's source time
// is its listed suite's created_at, since a run names its suite by id alone. With the check-suites
// list emptied, as the fake answered it before, the record holds the suite the runs name missing;
// and a fake never told to make its CI answers times before the activation, which hold the head.
// Both need Dispatch's database, so the test skips without DISPATCH_TEST_DATABASE_URL.
func TestTheBackfillReadsAHeadWholeFromTheFakesCIAfterAnActivation(t *testing.T) {
	t.Parallel()
	const repository = "acme/widgets"
	sample := sampleOf(nil, 3)
	sha := githubfake.HeadSHA(repository, 7)
	activatedAt := time.Now().UTC().Add(-11 * time.Minute).Truncate(time.Microsecond)
	told := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Sample: sample})
	if response, body := call(t, http.MethodPost, told+githubfake.CIMadePath, "", nil, nil); response.StatusCode != http.StatusOK {
		t.Fatalf("POST %s answered %d %s", githubfake.CIMadePath, response.StatusCode, body)
	}
	untold := serve(t, githubfake.Options{Latency: githubfake.LatencyNone, Sample: sample})
	every := func(string) bool { return true }
	for _, c := range []struct {
		name   string
		base   string
		listed func(member string) bool
		gap    string
	}{
		{"the fake's CI, made after the activation", told, every, ""},
		{"the control: its check-suites list emptied", told, func(member string) bool { return member != "check_suites" }, cievents.GapSuiteMissing},
		{"the control: a fake never told to make its CI", untold, every, cievents.GapHeadBeforeActivation},
	} {
		t.Run(c.name, func(t *testing.T) {
			database := storetest.Open(t)
			activateLane(t, database.Pool, activatedAt)
			head := backfillRead(t, c.base, database.Pool, repository, sha, c.listed)
			if !head.Known || len(head.Runs) != 3 {
				t.Fatalf("the record holds %d runs of %s (known %t); want the 3 the fake listed", len(head.Runs), sha, head.Known)
			}
			if c.gap == "" {
				if !head.Whole() || len(head.Suites) != 1 || !head.Suites[0].Current || head.Suites[0].Short || head.Suites[0].Workflow == nil {
					t.Errorf("the record reads %s with the gaps %v and the suites %+v; want it whole, its one suite current, of all its runs, with its workflow run", sha, gapReasons(head), head.Suites)
				}
				return
			}
			if head.Whole() || !slices.Contains(gapReasons(head), c.gap) {
				t.Errorf("the record reads %s with the gaps %v; want it not whole, with the gap %s", sha, gapReasons(head), c.gap)
			}
			t.Logf("the record reads %s with the gaps %v", sha, gapReasons(head))
		})
	}
}
