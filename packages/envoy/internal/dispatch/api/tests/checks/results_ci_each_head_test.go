//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	ciEachHeadH1 = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	ciEachHeadH2 = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	ciEachHeadH3 = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
)

func TestCIReadBoundHasDeadline(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	deadline := fake.Now().Add(10 * time.Second)
	bound, cancel := api.ServerCiReadBoundForTest(testserver.DirectServer(core.Deps{Clock: fake}), context.Background())
	defer cancel()
	if armed := fake.Armed(); len(armed) != 1 || !armed[0].Equal(deadline) {
		t.Fatalf("ciReadBound armed %v on the server's clock at %s, want the one deadline %s",
			armed, fake.Now(), deadline)
	}
	fake.Set(deadline.Add(-time.Nanosecond))
	if err := bound.Err(); err != nil {
		t.Fatalf("ciReadBound ended with %v at %s, a nanosecond before its deadline %s", err, fake.Now(), deadline)
	}
	fake.Set(deadline)
	testwait.Receive(t, "ciReadBound to end once the server's clock reaches its deadline", bound.Done())
	if err := bound.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ciReadBound ended at its deadline with %v, want %v", err, context.DeadlineExceeded)
	}
}

const ciEachHeadVerification = ":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\"}\n" +
	"The server builds at the head.\n" +
	":::\n"

type ciEachHeadGitHub struct {
	record  *apitest.CiRecordRig
	counter *githubtest.Counter
}

func newCIEachHeadGitHub() *ciEachHeadGitHub {
	return &ciEachHeadGitHub{}
}

func (g *ciEachHeadGitHub) Deliver(t *testing.T, repo, sha string, runs ...map[string]any) {
	t.Helper()
	apitest.DeliverCIRuns(t, g.record, repo, sha, runs)
}

func (g *ciEachHeadGitHub) requireNoCIRead(t *testing.T, what string) {
	t.Helper()
	apitest.RequireNoCIReadOfGitHub(t, g.counter, what)
}

func resultsGitHubOfHeads(t *testing.T, repos map[string]bool, github *ciEachHeadGitHub) (http.Handler, *store.Store, *api.ServerForTest) {
	t.Helper()
	options, counter := testserver.ResultsGitHubCountedOptions(t, repos, nil, "main", func(string, string) (int, string) { return http.StatusOK, "diverged" })
	github.record, github.counter = apitest.NewCIRecordRig(t), counter
	options.CiRecord = github.record
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	testserver.ProbeGitHubOf(t, served, slices.Sorted(maps.Keys(repos))[0])
	return handler, database, served
}

type legacyEachHeadGitHub struct {
	mu     sync.Mutex
	runs   map[string][]map[string]any
	asked  map[string]int
	held   map[string]*apitest.CiHeldRead
	record *apitest.ListenerCIRig
}

func newLegacyEachHeadGitHub() *legacyEachHeadGitHub {
	return &legacyEachHeadGitHub{runs: map[string][]map[string]any{}, asked: map[string]int{}, held: map[string]*apitest.CiHeldRead{}}
}

func ciEachHeadKey(repo, sha string) string { return repo + "@" + sha }

func (g *legacyEachHeadGitHub) Set(repo, sha string, runs ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[ciEachHeadKey(repo, sha)] = runs
}

func (g *legacyEachHeadGitHub) Deliver(t *testing.T, repo string, number int, sha string) {
	t.Helper()
	g.mu.Lock()
	runs := g.runs[ciEachHeadKey(repo, sha)]
	g.mu.Unlock()
	apitest.DeliverListenerCIRuns(t, g.record, repo, number, sha, runs)
}

func resultsLegacyOfHeads(t *testing.T, repos map[string]bool, github *legacyEachHeadGitHub) (http.Handler, *store.Store, *api.ServerForTest) {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, resultsGitHubOfHeadsOptions(t, repos, github))
	return handler, database, served
}

func resultsGitHubOfHeadsOptions(t *testing.T, repos map[string]bool, github *legacyEachHeadGitHub, routes ...apitest.GitHubRoute) testserver.TestServerOptions {
	t.Helper()
	github.record = apitest.NewListenerCIRig(t)
	options := testserver.ResultsGitHubOptions(t, repos, nil, "main", func(string, string) (int, string) { return http.StatusOK, "diverged" },
		append([]apitest.GitHubRoute{checkRunsRoute(github.Serve)}, routes...)...)
	options.StagedCI, options.CiRecords = true, github.record.Reader
	return options
}

func (g *legacyEachHeadGitHub) Hold(t *testing.T, repo, sha string) *apitest.CiHeldRead {
	t.Helper()
	held := apitest.NewCIHeldRead(t)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.held[ciEachHeadKey(repo, sha)] = held
	return held
}

func (g *legacyEachHeadGitHub) Requests(repo, sha string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asked[ciEachHeadKey(repo, sha)]
}

func (g *legacyEachHeadGitHub) Serve(w http.ResponseWriter, r *http.Request) {
	key := ciEachHeadKey(r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("sha"))
	g.mu.Lock()
	g.asked[key]++
	runs, listed := g.runs[key]
	held := g.held[key]
	g.mu.Unlock()
	if held != nil {
		held.Wait(r)
		return
	}
	if !listed {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = fmt.Fprintf(w, `{"message":"No commit found for SHA: %s"}`, r.PathValue("sha"))
		return
	}
	if page, _ := strconv.Atoi(r.URL.Query().Get("page")); page > 1 {
		runs = nil
	}
	body, _ := json.Marshal(map[string]any{"total_count": len(runs), "check_runs": runs})
	_, _ = w.Write(body)
}

type ciEachHeadSubject struct {
	Basis struct {
		Commit string `json:"commit"`
	} `json:"basis"`
	Answer string `json:"answer"`
	Reason string `json:"reason"`
}

func ciEachHeadRead(t *testing.T, handler http.Handler, issue string) map[string]ciEachHeadSubject {
	t.Helper()
	return ciEachHeadSubjectsOf(t, issue, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice"))
}

func ciEachHeadSubjectsOf(t *testing.T, issue string, response *httptest.ResponseRecorder) map[string]ciEachHeadSubject {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	var read struct {
		Checks []struct {
			BlockID    string `json:"block_id"`
			PassStands struct {
				Subjects []ciEachHeadSubject `json:"subjects"`
			} `json:"pass_stands"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the results of %s: %v", issue, err)
	}
	for _, check := range read.Checks {
		if check.BlockID == "c1" {
			subjects := map[string]ciEachHeadSubject{}
			for _, subject := range check.PassStands.Subjects {
				subjects[subject.Basis.Commit] = subject
			}
			return subjects
		}
	}
	t.Fatalf("the read of %s holds no check c1: %s", issue, response.Body.String())
	return nil
}

func ciEachHeadWants(t *testing.T, what string, subjects map[string]ciEachHeadSubject, head, answer, reason string) {
	t.Helper()
	subject, named := subjects[head]
	if !named {
		t.Fatalf("%s: c1 names no subject at %s, only %+v", what, head, subjects)
	}
	if subject.Answer != answer || subject.Reason != reason {
		t.Fatalf("%s: the head at %s reads %q (reason %q), want %q (reason %q)", what, head, subject.Answer, subject.Reason, answer, reason)
	}
}

func TestACheckCIProvesDerivesAResultAtEachOpenHead(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{"acme/widgets": true, "acme/infra": true}, github)
	issue := testserver.IssueInRepository(t, handler, "RESEH", "acme/widgets", "A check CI proves at each head")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	apitest.WriteHead(t, database, "acme/widgets", 70, ciEachHeadH1, "open", issue.Key)
	apitest.WriteHead(t, database, "acme/widgets", 71, ciEachHeadH2, "open", issue.Key)

	github.Deliver(t, "acme/widgets", ciEachHeadH1, apitest.CompletedRun(51, "go-checks", "success"))
	github.Deliver(t, "acme/widgets", ciEachHeadH2, apitest.CompletedRun(52, "go-checks", "success"))
	subjects := ciEachHeadRead(t, handler, issue.Key)
	ciEachHeadWants(t, "a success at H1", subjects, ciEachHeadH1, "yes", "")
	ciEachHeadWants(t, "a success at H2", subjects, ciEachHeadH2, "yes", "")
	github.requireNoCIRead(t, "a read of H1 and H2")

	github.Deliver(t, "acme/widgets", ciEachHeadH1, apitest.CompletedRun(53, "go-checks", "failure"))
	ciEachHeadWants(t, "a failure at H1", ciEachHeadRead(t, handler, issue.Key), ciEachHeadH1, "no", "fail")

	github.Deliver(t, "acme/widgets", ciEachHeadH2, apitest.CompletedRun(54, "go-checks", "failure"), apitest.CompletedRun(55, "go-checks", "success"))
	ciEachHeadWants(t, "the newer run's success at H2", ciEachHeadRead(t, handler, issue.Key), ciEachHeadH2, "yes", "")

	t.Run("each head in its own repository", func(t *testing.T) {
		apitest.WriteHead(t, database, "acme/infra", 9, ciEachHeadH3, "open", issue.Key)
		github.Deliver(t, "acme/infra", ciEachHeadH3, apitest.CompletedRun(56, "go-checks", "success"))
		github.Deliver(t, "acme/widgets", ciEachHeadH3, apitest.CompletedRun(57, "go-checks", "failure"))
		ciEachHeadWants(t, "a success at H3 in acme/infra", ciEachHeadRead(t, handler, issue.Key), ciEachHeadH3, "yes", "")
		github.requireNoCIRead(t, "a read of H3 in acme/infra")
	})
}

//nolint:paralleltest // it writes the package variable githubapp.RequestTimeout, which every results read of the test binary reads.
func TestTheLegacyCIReadDerivesAResultAtEachOpenHead(t *testing.T) {
	github := newLegacyEachHeadGitHub()
	handler, database, served := resultsLegacyOfHeads(t, map[string]bool{"acme/widgets": true, "acme/infra": true}, github)
	issue := testserver.IssueInRepository(t, handler, "RESEH", "acme/widgets", "A check CI proves at each head")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	apitest.WriteHead(t, database, "acme/widgets", 70, ciEachHeadH1, "open", issue.Key)
	apitest.WriteHead(t, database, "acme/widgets", 71, ciEachHeadH2, "open", issue.Key)

	github.Set("acme/widgets", ciEachHeadH1, apitest.CompletedRun(51, "go-checks", "success"))
	github.Deliver(t, "acme/widgets", 70, ciEachHeadH1)
	github.Set("acme/widgets", ciEachHeadH2, apitest.CompletedRun(52, "go-checks", "success"))
	github.Deliver(t, "acme/widgets", 71, ciEachHeadH2)
	subjects := ciEachHeadRead(t, handler, issue.Key)
	ciEachHeadWants(t, "a success at H1", subjects, ciEachHeadH1, "yes", "")
	ciEachHeadWants(t, "a success at H2", subjects, ciEachHeadH2, "yes", "")
	if h1, h2 := github.Requests("acme/widgets", ciEachHeadH1), github.Requests("acme/widgets", ciEachHeadH2); h1 != 1 || h2 != 1 {
		t.Fatalf("one read asked GitHub %d times at H1 and %d at H2, want once at each", h1, h2)
	}

	github.Set("acme/widgets", ciEachHeadH1, apitest.CompletedRun(53, "go-checks", "failure"))
	github.Deliver(t, "acme/widgets", 70, ciEachHeadH1)
	ciEachHeadWants(t, "a failure at H1", ciEachHeadRead(t, handler, issue.Key), ciEachHeadH1, "no", "fail")

	github.Set("acme/widgets", ciEachHeadH2, apitest.CompletedRun(54, "go-checks", "failure"), apitest.CompletedRun(55, "go-checks", "success"))
	github.Deliver(t, "acme/widgets", 71, ciEachHeadH2)
	ciEachHeadWants(t, "the newer run's success at H2", ciEachHeadRead(t, handler, issue.Key), ciEachHeadH2, "yes", "")

	t.Run("each head in its own repository", func(t *testing.T) {
		apitest.WriteHead(t, database, "acme/infra", 9, ciEachHeadH3, "open", issue.Key)
		github.Set("acme/infra", ciEachHeadH3, apitest.CompletedRun(56, "go-checks", "success"))
		github.Deliver(t, "acme/infra", 9, ciEachHeadH3)
		ciEachHeadWants(t, "a success at H3 in acme/infra", ciEachHeadRead(t, handler, issue.Key), ciEachHeadH3, "yes", "")
		if infra, widgets := github.Requests("acme/infra", ciEachHeadH3), github.Requests("acme/widgets", ciEachHeadH3); infra != 1 || widgets != 0 {
			t.Fatalf("H3 was read %d times in acme/infra and %d in acme/widgets, want once in its own repository alone", infra, widgets)
		}
	})

	t.Run("a read that does not end", func(t *testing.T) {
		bounds := testserver.HoldCIReadBounds(t, served)
		savedTimeout := githubapp.RequestTimeout
		githubapp.RequestTimeout = 24 * time.Hour
		testcleanup.Add(t, func() { githubapp.RequestTimeout = savedTimeout })
		held := github.Hold(t, "acme/widgets", ciEachHeadH2)
		started := time.Now()
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/results", nil, "alice")
		}()
		testwait.Receive(t, "H2's read to reach GitHub", held.Entered)
		testwait.Receive(t, "the read of the first of H1 and H3 to return", bounds.Ended)
		testwait.Receive(t, "the read of the second of H1 and H3 to return", bounds.Ended)
		reads := time.Since(started)
		bounds.Expire(t)
		testwait.Receive(t, "H2's held read to see its context end", held.Cancelled)
		subjects := ciEachHeadSubjectsOf(t, issue.Key, testwait.Receive(t, "the results read to answer", answered))
		t.Logf("H1 and H3 were read %s after the results read began; H2's held read saw its bound end and the read answered %s after it began",
			reads, time.Since(started))
		ciEachHeadWants(t, "H2 held until its bound ended", subjects, ciEachHeadH2, "unknown", "read_failed")
		ciEachHeadWants(t, "H1 beside the held H2", subjects, ciEachHeadH1, "no", "fail")
	})
}
