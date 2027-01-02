//go:build testhooks

package checks_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var shortResults = apitest.ResultsAsk{Standing: true, NoComparisons: true}

func ciUnreadOf(t *testing.T, handler http.Handler, path, blockID string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	var read struct {
		Checks []map[string]json.RawMessage `json:"checks"`
		Items  []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode GET %s: %v", path, err)
	}
	for _, check := range slices.Concat(read.Checks, read.Items) {
		if string(check["block_id"]) == strconv.Quote(blockID) {
			return string(check["ci_unread"])
		}
	}
	t.Fatalf("GET %s holds no check %s: %s", path, blockID, response.Body.String())
	return ""
}

func TestACheckSaysThatTheCIOfOneOfItsHeadsCouldNotBeRead(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{"acme/widgets": true}, github)
	issue := testserver.IssueInRepository(t, handler, "RESCIN", "acme/widgets", "Two pull requests, the CI of one unread")
	apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", ciEachHeadVerification)
	apitest.WriteHead(t, database, "acme/widgets", 70, ciEachHeadH1, "open", issue.Key)
	apitest.WriteHead(t, database, "acme/widgets", 71, ciEachHeadH2, "open", issue.Key)
	github.Deliver(t, "acme/widgets", ciEachHeadH2, apitest.CompletedRun(62, "go-checks", "failure"))

	short := apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, apitest.DispatchRequest(t, handler, http.MethodGet, shortResults.Path(issue.Key), nil, "alice")), "c1")
	if short.CI == nil || short.CI.State != model.CIStateFail || short.PassStands.Answer != model.PassStandsNo || len(short.PassStands.Subjects) != 0 {
		t.Fatalf("control: the short answer reads ci %+v and pass_stands %+v, want the fail of #71 and no head", short.CI, short.PassStands)
	}
	reads := []struct{ what, path, unread string }{
		{"the full answer", apitest.ResultsPath(issue.Key), "true"},
		{"the standing answer", apitest.ResultsAsk{Standing: true}.Path(issue.Key), "true"},
		{"the short answer", shortResults.Path(issue.Key), "true"},
		{"the check's complete history", apitest.ResultsAsk{Check: "c1"}.Path(issue.Key), "true"},
		{"the /api/v2 answer", "/api/v2/issues/" + issue.Key + "/checks", "true"},
		{"the read at the head whose CI could not be read", apitest.ResultsAsk{At: ciEachHeadH1}.Path(issue.Key), "true"},
		{"the read at the head whose CI failed", apitest.ResultsAsk{At: ciEachHeadH2}.Path(issue.Key), ""},
	}
	for _, read := range reads {
		if got := ciUnreadOf(t, handler, read.path, "c1"); got != read.unread {
			t.Errorf("%s gives ci_unread %q, want %q", read.what, got, read.unread)
		}
	}

	github.Deliver(t, "acme/widgets", ciEachHeadH1, apitest.CompletedRun(61, "go-checks", "success"))
	for _, read := range reads {
		if got := ciUnreadOf(t, handler, read.path, "c1"); got != "" {
			t.Errorf("once the CI of each head was read, %s gives ci_unread %q, want it left out", read.what, got)
		}
	}
	requireV2ReadsTheSameResults(t, handler, issue.Key, "c1")
}

func TestAPassThatCannotBePlacedIsNoUnreadCI(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubOfHeads(t, map[string]bool{"acme/widgets": true}, github)
	issue := testserver.IssueInRepository(t, handler, "RESCIP", "acme/widgets", "A pass of a repository Dispatch cannot see")
	apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", otherRepositoryVerification)
	apitest.WriteHead(t, database, "acme/widgets", 70, ciEachHeadH1, "open", issue.Key)
	github.Deliver(t, "acme/widgets", ciEachHeadH1, apitest.CompletedRun(63, "go-checks", "success"))
	pass := testserver.RecordStored(t, handler, issue.Key, "k1", ciEachHeadH3)
	if _, err := database.Pool.Exec(t.Context(), `update check_results set commit_repo = 'acme/hidden' where id = $1::uuid`, pass.ID); err != nil {
		t.Fatalf("store acme/hidden as the repository of k1's pass: %v", err)
	}

	for _, ask := range []apitest.ResultsAsk{{}, shortResults} {
		path := ask.Path(issue.Key)
		read := apitest.DecodeBody[apitest.IssueResults](t, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"))
		if stands := apitest.CheckOf(t, read, "k1").PassStands; stands.Answer != model.PassStandsUnknown || stands.Reason != "" {
			t.Fatalf("control: GET %s reads k1 %+v, want unknown with no reason for a pass at no known head", path, stands)
		}
		for _, check := range []string{"k1", "c1"} {
			if got := ciUnreadOf(t, handler, path, check); got != "" {
				t.Errorf("GET %s gives %s ci_unread %q, want it left out: its CI was read, or it has none", path, check, got)
			}
		}
	}
}

func TestAReadAtACutNamesUnreadCIOnlyForACheckThatCIProves(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESCIC", "Unread CI at a cut", "A spec\n")
	apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", apitest.PastResultsChecks+"\n"+apitest.CiCheckBlock("c1", apitest.CiCheckKept))
	proved := testserver.SettledResultsCut(t, database, served)
	apitest.UploadDocument(t, handler, apitest.IssueOwner(issue.Key), "verification.md", apitest.PastResultsChecks)
	ordinary := testserver.SettledResultsCut(t, database, served)

	for _, at := range []struct {
		what   string
		cut    asof.Cut
		checks int
		named  bool
	}{
		{"with a check that CI proves", proved, 3, true},
		{"with ordinary checks alone", ordinary, 2, false},
	} {
		checks, absent := testserver.ReadChecksAtTheCut(t, handler, issue.Key, at.cut)
		if len(checks) != at.checks {
			t.Fatalf("the read at the cut %s holds %d checks, want %d", at.what, len(checks), at.checks)
		}
		for _, pointer := range []string{"/" + apitest.ChecksMember + "/*/ci", "/" + apitest.ChecksMember + "/*/ci_unread"} {
			if named := slices.Contains(strings.Split(absent, ","), pointer); named != at.named {
				t.Errorf("the read at the cut %s names %q as left out; it names %s: %t, want %t", at.what, absent, pointer, named, at.named)
			}
		}
	}
}
