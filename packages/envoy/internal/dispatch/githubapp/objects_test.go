package githubapp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/google/go-github/v93/github"
)

func TestCheckRunsSuitesAndStatusesDecodeTypedWithInt64IDs(t *testing.T) {
	t.Parallel()
	const largeID = int64(9007199254740993)
	runsBody := recordedPageBody(t, "link-pages-1.txt")
	suitesBody := githubtest.ReadFixture(t, "check-suites-recorded.json")
	statusesBody := bytes.Replace(githubtest.ReadFixture(t, "statuses-example.json"), []byte(`"id":1,`), []byte(`"id":9007199254740993,`), 1)
	c := objectListing(t, map[string][]byte{"check-runs": runsBody, "check-suites": suitesBody, "status": statusesBody})
	ctx := t.Context()
	var runExample struct {
		Runs []struct {
			ID int64 `json:"id"`
		} `json:"check_runs"`
	}
	var suiteExample struct {
		Suites []struct {
			ID int64 `json:"id"`
		} `json:"check_suites"`
	}
	if err := json.Unmarshal(runsBody, &runExample); err != nil || len(runExample.Runs) == 0 {
		t.Fatalf("read check runs fixture: %v", err)
	}
	if err := json.Unmarshal(suitesBody, &suiteExample); err != nil || len(suiteExample.Suites) == 0 {
		t.Fatalf("read check suites fixture: %v", err)
	}
	var runs []github.CheckRun
	runs, err := c.CommitCheckRuns(ctx, "token", "acme", "widgets", "c0ffee", 100, nil)
	if err != nil || len(runs) == 0 || runs[0].GetID() != runExample.Runs[0].ID || runs[0].App.GetID() == 0 {
		t.Fatalf("typed check runs: %d entries, %v; want recorded ID %d and App ID", len(runs), err, runExample.Runs[0].ID)
	}
	var scanned []github.CheckRun
	err = c.ScanCommitCheckRuns(ctx, "token", "acme", "widgets", "c0ffee", 100, func(page []github.CheckRun) {
		scanned = append(scanned, page...)
	})
	if err != nil || len(scanned) != len(runs) || scanned[0].GetID() != runExample.Runs[0].ID || scanned[0].App.GetID() == 0 {
		t.Fatalf("typed check runs by ScanCommitCheckRuns: %d entries, %v; want the %d runs with recorded ID %d and App ID", len(scanned), err, len(runs), runExample.Runs[0].ID)
	}
	var suites []github.CheckSuite
	suites, err = c.CommitCheckSuites(ctx, "token", "acme", "widgets", "c0ffee", 100, nil)
	if err != nil || len(suites) == 0 || suites[0].GetID() != suiteExample.Suites[0].ID {
		t.Fatalf("typed check suites: %d entries, %v; want recorded ID %d", len(suites), err, suiteExample.Suites[0].ID)
	}
	var statuses []github.RepoStatus
	statuses, err = c.CommitStatuses(ctx, "token", "acme", "widgets", "c0ffee", 100, nil)
	if err != nil || len(statuses) != 2 || statuses[0].GetID() != largeID || statuses[0].GetContext() != "continuous-integration/jenkins" {
		t.Fatalf("typed statuses: %+v, %v; want ID %d and its context", statuses, err, largeID)
	}
	empty := objectListing(t, map[string][]byte{"status": githubtest.ReadFixture(t, "statuses-recorded.json")})
	statuses, err = empty.CommitStatuses(ctx, "token", "acme", "widgets", "c0ffee", 100, nil)
	if err != nil || len(statuses) != 0 {
		t.Fatalf("recorded combined status: %+v, %v; want no commit statuses", statuses, err)
	}
}

func TestAnObjectWithARenamedFieldFailsItsDecode(t *testing.T) {
	t.Parallel()
	runs := recordedPageBody(t, "link-pages-1.txt")
	suites := githubtest.ReadFixture(t, "check-suites-recorded.json")
	statuses := githubtest.ReadFixture(t, "statuses-example.json")
	for _, row := range []struct {
		endpoint string
		body     []byte
		members  []string
	}{
		{"check-runs", runs, []string{"id", "name", "status"}},
		{"check-suites", suites, []string{"id", "status"}},
		{"status", statuses, []string{"id", "context", "state"}},
	} {
		for _, member := range row.members {
			t.Run(row.endpoint+"/"+member, func(t *testing.T) {
				start := bytes.IndexByte(row.body, '[')
				if start < 0 {
					t.Fatal("fixture has no item array")
				}
				body := append(bytes.Clone(row.body[:start]), bytes.Replace(row.body[start:], []byte(`"`+member+`":`), []byte(`"renamed_`+member+`":`), 1)...)
				c := objectListing(t, map[string][]byte{row.endpoint: body})
				var err error
				switch row.endpoint {
				case "check-runs":
					_, err = c.CommitCheckRuns(t.Context(), "token", "acme", "widgets", "c0ffee", 100, nil)
				case "check-suites":
					_, err = c.CommitCheckSuites(t.Context(), "token", "acme", "widgets", "c0ffee", 100, nil)
				case "status":
					_, err = c.CommitStatuses(t.Context(), "token", "acme", "widgets", "c0ffee", 100, nil)
				}
				if err == nil || !strings.Contains(err.Error(), "missing "+member) {
					t.Fatalf("read with its %s renamed: %v; want an error naming the missing member", member, err)
				}
			})
		}
	}
}

func recordedPageBody(t *testing.T, fixture string) []byte {
	t.Helper()
	_, _, body := githubtest.ReadHTTPFixture(t, fixture)
	return body
}

func objectListing(t *testing.T, bodies map[string][]byte) *Client {
	t.Helper()
	const path = "/repos/acme/widgets/commits/c0ffee/"
	base := githubtest.Server(t, githubtest.Spec{Token: "token", Handle: func(w http.ResponseWriter, r *http.Request) {
		endpoint, ok := strings.CutPrefix(r.URL.Path, path)
		if !ok || bodies[endpoint] == nil {
			githubtest.Unexpected(t, w, r)
			return
		}
		_, _ = w.Write(bodies[endpoint])
	}})
	return pageTestClient(t, base)
}
