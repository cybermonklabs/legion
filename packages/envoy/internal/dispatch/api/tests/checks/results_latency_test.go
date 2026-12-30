//go:build testhooks

package checks_test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func deadlineResults(t *testing.T, handler http.Handler, issue, path string) apitest.IssueResults {
	t.Helper()
	upstream := httptest.NewServer(handler)
	testcleanup.Add(t, upstream.Close)
	request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	request.URL.Scheme, request.URL.Host = "http", upstream.Listener.Addr().String()
	request.RequestURI = ""
	client := upstream.Client()
	client.Timeout = 10 * time.Second
	started := time.Now()
	response, err := client.Do(request)
	var body []byte
	if err == nil {
		body, err = io.ReadAll(response.Body)
		response.Body.Close()
	}
	elapsed := time.Since(started)
	t.Logf("cold %s HTTP elapsed=%s, error=%v", path, elapsed, err)
	if err != nil {
		t.Fatalf("cold %s failed the ten-second client deadline: %v", path, err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("cold %s status=%d body=%s", path, response.StatusCode, body)
	}
	if elapsed >= 8*time.Second {
		t.Errorf("cold %s elapsed=%s, want well inside the ten-second deadline (<8s)", path, elapsed)
	}
	var read apitest.IssueResults
	if err := json.Unmarshal(body, &read); err != nil {
		t.Fatalf("decode complete results body: %v; body=%s", err, body)
	}
	if read.Issue != issue || read.VerificationArtifactID == "" {
		t.Fatalf("results identity = %+v", read)
	}
	return read
}

func latencyResults(t *testing.T, handler http.Handler, issue, check string, count int) ([]string, []string) {
	t.Helper()
	var commits, ids []string
	for index := range count {
		sha := fmt.Sprintf("%040x", 0x100+index)
		response := testserver.RecordResult(t, handler, issue, apitest.ResultBody(check, "pass", sha, nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("record %s: status=%d body=%s", sha, response.Code, response.Body.String())
		}
		commits = append(commits, sha)
		ids = append(ids, apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID)
	}
	return commits, ids
}

func assertLatencyResults(t *testing.T, read apitest.IssueResults, check string, ids []string, answer string) {
	t.Helper()
	for _, id := range ids {
		apitest.StandsAt(t, read, check, id, "the historical result", answer, false)
	}
}

func TestStoredHistoricalResultsReachAnotherProcessWithinTheDeadline(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	issue := rig.issue(t, coldRepo, "Historical results with one stored head", parityBeforeMergeCheck)
	head := rig.github.opened(coldRepo, issue, 97)
	rig.store(t, head)
	var commits, ids []string
	for range 17 {
		sha := rig.github.stray(coldRepo)
		commits = append(commits, sha)
		ids = append(ids, rig.recordKeyless(t, issue, "k1", sha))
	}

	writer := coldSettle{rig: rig, server: rig.server(t, nil)}
	outcome, sent, err := writer.settle(t, issue, delivery.SettlePolicy{Writer: "test", FailedBy: t.Name()}, delivery.NewReadCap(0))
	if err != nil || !outcome.Complete || outcome.Resolved != len(commits) {
		t.Fatalf("settle %s: %+v, %v; want all %d commits resolved", issue, outcome, err, len(commits))
	}
	wantColdCommitPullReads(t, sent, commits...)

	reader := rig.server(t, nil)
	mark := rig.github.mark()
	read := deadlineResults(t, reader.rig.Handler, issue, "read of historical results on the second server")
	if sent := rig.github.since(mark); len(sent) != 0 {
		t.Errorf("the second server sent %s, want no requests", coldRequestsText(sent))
	}
	assertLatencyResults(t, read, "k1", ids, model.CommitOtherCommit)
	wantComparedWith(t, read, "k1", fmt.Sprintf("pull request 97 at %.7s", head.head))
}

func wantColdCommitPullReads(t *testing.T, sent []githubtest.Request, commits ...string) {
	t.Helper()
	asked := map[string]int{}
	for _, request := range sent {
		if strings.Contains(request.Path, "/commits/") && strings.HasSuffix(request.Path, "/pulls") {
			asked[request.Method+" "+request.Path]++
		}
	}
	want := map[string]int{}
	for _, sha := range commits {
		want["GET /repos/"+coldRepo+"/commits/"+sha+"/pulls"] = 1
	}
	if !maps.Equal(asked, want) {
		t.Fatalf("commit-to-pull-request sends = %v, want %v; all sends: %s", asked, want, coldRequestsText(sent))
	}
}
