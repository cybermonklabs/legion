package cireconcile

import (
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

func headReader(t *testing.T, github *fakeGitHub, options ...githubapp.Option) (*Reconciler, pullHead) {
	t.Helper()
	github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	client := github.client(nil, options...)
	token, err := client.RepositoryToken(t.Context(), gitHubOwner, gitHubName)
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}
	return &Reconciler{GitHub: client, Logger: slog.New(slog.NewTextHandler(t.Output(), nil))},
		pullHead{token: token, scope: client.TokenScope(token), owner: gitHubOwner, repo: gitHubName, number: pullNumber, sha: headSHA}
}

func TestTheSecondReadOfAnUnchangedHeadIsANotModified(t *testing.T) {
	t.Parallel()
	github := newFakeGitHub(t)
	github.setCheckRuns(gitHubRepository, headSHA, checkRun(81, "go-checks", "completed", "success", 15368, "2026-03-01T00:00:00Z"))
	github.setCheckSuites(gitHubRepository, headSHA, checkSuite(900, "completed", "success", 15368, "2026-03-01T00:00:00Z"))
	r, head := headReader(t, github)

	var answers [2]headAnswer
	var ok, notModified [2]int
	for i := range answers {
		from := len(github.received())
		var err error
		answers[i], err = r.readWhole(t.Context(), head, &counts{})
		if err != nil {
			t.Fatalf("read %d of the head: %v", i+1, err)
		}
		for _, request := range github.received()[from:] {
			if !strings.Contains(request.url, "/commits/"+headSHA+"/") {
				continue
			}
			if request.ifNoneMatch != "" && request.ifNoneMatch == github.etagOf(request.url) {
				notModified[i]++
			} else {
				ok[i]++
			}
		}
	}
	t.Logf("GitHub's answers to two reads of an unchanged head: first read %d 200, %d 304; second read %d 200, %d 304",
		ok[0], notModified[0], ok[1], notModified[1])
	if ok[0] != 2 || notModified[0] != 0 {
		t.Fatalf("the first read was answered %d times 200 and %d times 304, want its check runs and check suites 200", ok[0], notModified[0])
	}
	if ok[1] != 0 || notModified[1] != 2 {
		t.Fatalf("the second read of the unchanged head was answered %d times 200 and %d times 304, want its check runs and check suites 304", ok[1], notModified[1])
	}
	if !reflect.DeepEqual(answers[0], answers[1]) {
		t.Fatalf("the second read answered %+v, want what the first answered %+v", answers[1], answers[0])
	}
}

func TestAHeadsWorkflowRunListIsNotModifiedUntilItGainsARun(t *testing.T) {
	t.Parallel()
	github := newFakeGitHub(t)
	github.countable = true
	github.setCheckRuns(gitHubRepository, headSHA, checkRun(81, "go-checks", "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"))
	completedAt := harnessStart.Add(4 * time.Minute).Format(time.RFC3339)
	ciAnswer := ciRun()
	ciAnswer["updated_at"] = completedAt
	github.setWorkflowRuns(gitHubRepository, headSHA, ciAnswer)
	counter := githubrate.NewCounterWithClock(github.clock.Now)
	r, head := headReader(t, github, githubapp.WithRateCounter(counter))
	whole, err := r.readWhole(t.Context(), head, &counts{})
	if err != nil {
		t.Fatalf("read the head's check runs: %v", err)
	}

	type listing struct {
		runs              []githubapp.HeadWorkflowRun
		status, counted   int
		ifNoneMatch, etag string
	}
	var statuses []int
	ctx := githubapp.WithRequestObserver(githubrate.WithCaller(t.Context(), VerifyCaller), func(answer githubapp.RequestAnswer) {
		statuses = append(statuses, answer.Answer)
	})
	installation := strconv.FormatInt(github.installationID(), 10)
	read := func(n int) listing {
		t.Helper()
		from := github.count()
		statuses = nil
		answer := headAnswer{runs: whole.runs}
		if err := r.readWorkflowRuns(ctx, head, headRecord{}, &answer, &counts{}); err != nil {
			t.Fatalf("read %d of the head's workflow runs: %v", n, err)
		}
		sent := github.sincePath(from, workflowRunsPath)
		if !answer.listed || len(sent) != 1 || len(statuses) != 1 {
			t.Fatalf("read %d of the head's workflow runs: listed %t, %d requests answered %v; want the runs listed by one request", n, answer.listed, len(sent), statuses)
		}
		core, _ := counter.Own(installation)
		return listing{
			runs: answer.workflowRuns, status: statuses[0], counted: core[VerifyCaller],
			ifNoneMatch: sent[0].ifNoneMatch, etag: github.etagOf(sent[0].url),
		}
	}

	first, second := read(1), read(2)
	github.setWorkflowRuns(gitHubRepository, headSHA,
		workflowRun(5002, 901, "push", ".github/workflows/nightly.yaml", 1, "2026-11-05T03:05:00Z"), ciAnswer)
	third := read(3)

	t.Logf("GitHub's answers to three reads of a head's workflow runs, the third after the list gained a run: %d, %d, %d; core calls counted after each: %d, %d, %d",
		first.status, second.status, third.status, first.counted, second.counted, third.counted)
	ci := githubapp.HeadWorkflowRun{
		ID: 5001, CheckSuiteID: 900, Event: "pull_request", Path: ".github/workflows/ci.yaml", RunAttempt: 1,
		RunStartedAt: "2026-11-05T03:00:00Z", Status: "completed", Conclusion: "success", UpdatedAt: completedAt,
	}
	nightly := githubapp.HeadWorkflowRun{
		ID: 5002, CheckSuiteID: 901, Event: "push", Path: ".github/workflows/nightly.yaml", RunAttempt: 1,
		RunStartedAt: "2026-11-05T03:05:00Z", Status: "completed", Conclusion: "success",
	}
	if first.status != http.StatusOK || first.ifNoneMatch != "" || first.etag == "" || first.counted != 1 ||
		!slices.Equal(first.runs, []githubapp.HeadWorkflowRun{ci}) {
		t.Fatalf("the first read was %+v, want run 5001 from a 200 with an ETag, to a request with no If-None-Match, and one core call counted", first)
	}
	if second.status != http.StatusNotModified || second.ifNoneMatch != first.etag || second.counted != 1 ||
		!slices.Equal(second.runs, []githubapp.HeadWorkflowRun{ci}) {
		t.Fatalf("the second read was %+v, want run 5001 again from a 304 to the first answer's ETag %s, and still one core call counted", second, first.etag)
	}
	if third.status != http.StatusOK || third.ifNoneMatch != first.etag || third.etag == first.etag || third.counted != 2 ||
		!slices.Equal(third.runs, []githubapp.HeadWorkflowRun{nightly, ci}) {
		t.Fatalf("the third read was %+v, want runs 5002 and 5001 from a 200 with a new ETag, to a request with the first answer's ETag %s, and two core calls counted", third, first.etag)
	}
}
