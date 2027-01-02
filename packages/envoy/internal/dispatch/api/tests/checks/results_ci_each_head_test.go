//go:build testhooks

package checks_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	ciEachHeadH1 = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	ciEachHeadH2 = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	ciEachHeadH3 = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
)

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
