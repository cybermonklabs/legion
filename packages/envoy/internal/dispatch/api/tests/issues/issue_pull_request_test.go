//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func readIssueAnswer(t *testing.T, handler http.Handler, key string) map[string]any {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[map[string]any](t, response)
}

func pullRequestReads(t *testing.T, handler http.Handler, key string) map[string]map[string]any {
	t.Helper()
	const included = "?exclude=artifacts&include=pull_request"
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+included, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s%s: status=%d body=%s", key, included, response.Code, response.Body.String())
	}
	return map[string]map[string]any{
		"/api/v1": readIssueAnswer(t, handler, key),
		"/api/v2": apitest.DecodeBody[map[string]any](t, response),
	}
}

func wantPullRequest(t *testing.T, handler http.Handler, key, repo string, number int, state, url string) {
	t.Helper()
	want := map[string]any{"repo": repo, "number": float64(number), "state": state, "url": url}
	for version, read := range pullRequestReads(t, handler, key) {
		got, held := read["pull_request"]
		if !held {
			t.Fatalf("the %s read of %s carries no pull_request, want %v", version, key, want)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("the %s read of %s names the pull request %v, want %v", version, key, got, want)
		}
	}
}

func wantNoPullRequest(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	for version, read := range pullRequestReads(t, handler, key) {
		if got, held := read["pull_request"]; held {
			t.Fatalf("the %s read of %s carries pull_request %v, want no field", version, key, got)
		}
	}
}

func TestIssuePullRequestsV2PagesCreditedPullRequests(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "PULL")
	issue := apitest.CreateOutcomeIssue(t, handler, "PULL", "Work with multiple credited pull requests")
	other := apitest.CreateOutcomeIssue(t, handler, "PULL", "Work with other credited pull requests")
	apitest.WritePullRequestHeads(t, database,
		apitest.PullRequestHead{Repo: "acme/one", Number: 42, State: "open", Issue: other},
		apitest.PullRequestHead{Repo: "acme/widgets", Number: 13, State: "closed", Issue: issue},
		apitest.PullRequestHead{Repo: "acme/widgets", Number: 7, State: "open", Issue: issue},
		apitest.PullRequestHead{Repo: "acme/widgets", Number: 12, State: "open"},
	)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issue_external_links (issue_key, url, kind)
		values ($1, 'https://github.com/acme/widgets/pull/12', 'url')
	`, issue); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		offset int
		want   []int
	}{
		{0, []int{7}},
		{1, []int{13}},
		{2, []int{}},
	} {
		target := fmt.Sprintf("/api/v2/issues/%s/pull-requests?limit=1&offset=%d", issue, tc.offset)
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read offset %d: %d %s", tc.offset, response.Code, response.Body.String())
		}
		page := apitest.DecodeBody[struct {
			Items []struct {
				Repo   string `json:"repo"`
				Number int    `json:"number"`
			} `json:"items"`
			Total, Limit, Offset int
		}](t, response)
		if page.Items == nil || page.Total != 2 || page.Limit != 1 || page.Offset != tc.offset || len(page.Items) != len(tc.want) {
			t.Fatalf("offset %d: want total 2, limit 1 and pulls %v, got %+v", tc.offset, tc.want, page)
		}
		for i, item := range page.Items {
			if item.Repo != "acme/widgets" || item.Number != tc.want[i] {
				t.Errorf("offset %d: got %v, want acme/widgets#%d", tc.offset, item, tc.want[i])
			}
		}
	}
}

func TestIssuePullRequestsV2RevisionChangesWithSameCount(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "PULL")
	issue := apitest.CreateOutcomeIssue(t, handler, "PULL", "Work with a changing list of credited pull requests")
	apitest.WritePullRequestHeads(t, database,
		apitest.PullRequestHead{Repo: "acme/widgets", Number: 7, State: "open", Issue: issue},
		apitest.PullRequestHead{Repo: "acme/widgets", Number: 13, State: "closed", Issue: issue},
		apitest.PullRequestHead{Repo: "acme/widgets", Number: 42, State: "open"},
	)
	read := func(offset, wantNumber int) string {
		t.Helper()
		target := fmt.Sprintf("/api/v2/issues/%s/pull-requests?limit=1&offset=%d", issue, offset)
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read offset %d: %d %s", offset, response.Code, response.Body.String())
		}
		page := apitest.DecodeBody[struct {
			Items    []issues.IssuePullRequestV2ForTest `json:"items"`
			Total    int                                `json:"total"`
			Revision string                             `json:"revision"`
		}](t, response)
		if page.Total != 2 || len(page.Items) != 1 || page.Items[0].Number != wantNumber {
			t.Fatalf("offset %d: got %+v, want total 2 and pull #%d", offset, page, wantNumber)
		}
		return page.Revision
	}
	before := read(0, 7)
	if again := read(1, 13); before == "" || again != before {
		t.Errorf("unchanged list must have one nonempty revision across pages: %q, %q", before, again)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		update pull_request_heads
		set issue_key = case when number = 42 then $1::text end
		where repo = 'acme/widgets' and number in (7, 42)
	`, issue); err != nil {
		t.Fatal(err)
	}
	if after := read(1, 42); after == "" || after == before {
		t.Errorf("credit changed without changing the total, but the revision stayed %q (now %q)", before, after)
	}
}

// An issue's read names its pull request (R22 of dispatch://INFRA-6229): of the rows
// pull_request_heads attributes to the issue, the open one with the highest number first, else
// the one that merged last (missing merge times last), else the closed one with the highest number.
// It reads the row's repository, number, state and address, which is the stored url, or the one
// built from the repository and the number where the row stores none. An issue with none carries
// no field, and the answer's other fields are what they were before the read named one.
func TestIssueDetailsPullRequest(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "PULL")
	base := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
	at := func(hours int) *time.Time {
		moment := base.Add(time.Duration(hours) * time.Hour)
		return &moment
	}
	address := func(repo string, number int) string {
		return fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
	}

	t.Run("an issue with no pull request has no pull_request field", func(t *testing.T) {
		key := apitest.CreateOutcomeIssue(t, handler, "PULL", "Work with no pull request yet")
		wantNoPullRequest(t, handler, key)
	})

	t.Run("an attributed open pull request reads its repository, number, state and address", func(t *testing.T) {
		key := apitest.CreateOutcomeIssue(t, handler, "PULL", "Work with one open pull request")
		apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{
			Repo: "acme/widgets", Number: 41, State: "open", Issue: key,
			Url: "https://github.com/Acme/Widgets/pull/41", EventAt: at(0),
		})
		wantPullRequest(t, handler, key, "acme/widgets", 41, "open", "https://github.com/Acme/Widgets/pull/41")
	})

	t.Run("an open pull request comes before a newer merged one", func(t *testing.T) {
		key := apitest.CreateOutcomeIssue(t, handler, "PULL", "Work reopened after a merge")
		const repo = "acme/open-first"
		apitest.WritePullRequestHeads(t, database,
			apitest.PullRequestHead{Repo: repo, Number: 12, State: "open", Issue: key, Url: address(repo, 12), EventAt: at(0)},
			apitest.PullRequestHead{Repo: repo, Number: 13, State: "merged", Issue: key, Url: address(repo, 13), EventAt: at(1), MergedAt: at(1)},
		)
		wantPullRequest(t, handler, key, repo, 12, "open", address(repo, 12))
	})

	t.Run("of two merged pull requests the one merged last is read, though the other's event_at is newer", func(t *testing.T) {
		key := apitest.CreateOutcomeIssue(t, handler, "PULL", "Work merged twice")
		const repo = "acme/merged-twice"
		apitest.WritePullRequestHeads(t, database,
			apitest.PullRequestHead{Repo: repo, Number: 20, State: "merged", Issue: key, Url: address(repo, 20), EventAt: at(1), MergedAt: at(1)},
			apitest.PullRequestHead{Repo: repo, Number: 21, State: "merged", Issue: key, Url: address(repo, 21), EventAt: at(2), MergedAt: at(0)},
		)
		wantPullRequest(t, handler, key, repo, 20, "merged", address(repo, 20))
	})

	t.Run("of two open pull requests the higher number is read, though the other's event_at is newer", func(t *testing.T) {
		key := apitest.CreateOutcomeIssue(t, handler, "PULL", "Work with two open pull requests")
		const repo = "acme/open-twice"
		apitest.WritePullRequestHeads(t, database,
			apitest.PullRequestHead{Repo: repo, Number: 22, State: "open", Issue: key, Url: address(repo, 22), EventAt: at(1)},
			apitest.PullRequestHead{Repo: repo, Number: 23, State: "open", Issue: key, Url: address(repo, 23), EventAt: at(0)},
		)
		wantPullRequest(t, handler, key, repo, 23, "open", address(repo, 23))
	})

	t.Run("a closed pull request is read only where no open or merged one is", func(t *testing.T) {
		const repo = "acme/closed-last"
		besideMerged := apitest.CreateOutcomeIssue(t, handler, "PULL", "A newer closed pull request beside a merged one")
		besideOpen := apitest.CreateOutcomeIssue(t, handler, "PULL", "A newer closed pull request beside an open one")
		closedOnly := apitest.CreateOutcomeIssue(t, handler, "PULL", "Two closed pull requests and nothing else")
		apitest.WritePullRequestHeads(t, database,
			apitest.PullRequestHead{Repo: repo, Number: 31, State: "closed", Issue: besideMerged, Url: address(repo, 31), EventAt: at(2)},
			apitest.PullRequestHead{Repo: repo, Number: 30, State: "merged", Issue: besideMerged, Url: address(repo, 30), EventAt: at(0), MergedAt: at(0)},
			apitest.PullRequestHead{Repo: repo, Number: 33, State: "closed", Issue: besideOpen, Url: address(repo, 33), EventAt: at(2)},
			apitest.PullRequestHead{Repo: repo, Number: 32, State: "open", Issue: besideOpen, Url: address(repo, 32), EventAt: at(0)},
			apitest.PullRequestHead{Repo: repo, Number: 34, State: "closed", Issue: closedOnly, Url: address(repo, 34), EventAt: at(1)},
			apitest.PullRequestHead{Repo: repo, Number: 35, State: "closed", Issue: closedOnly, Url: address(repo, 35), EventAt: at(0)},
		)
		wantPullRequest(t, handler, besideMerged, repo, 30, "merged", address(repo, 30))
		wantPullRequest(t, handler, besideOpen, repo, 32, "open", address(repo, 32))
		wantPullRequest(t, handler, closedOnly, repo, 35, "closed", address(repo, 35))
	})

	t.Run("a merged pull request with no merged_at comes after one with a merge time", func(t *testing.T) {
		key := apitest.CreateOutcomeIssue(t, handler, "PULL", "A merged pull request without a merge time beside one with a time")
		const repo = "acme/undated"
		apitest.WritePullRequestHeads(t, database,
			apitest.PullRequestHead{Repo: repo, Number: 40, State: "merged", Issue: key, Url: address(repo, 40), EventAt: at(0), MergedAt: at(0)},
			apitest.PullRequestHead{Repo: repo, Number: 41, State: "merged", Issue: key, Url: address(repo, 41), EventAt: at(1)},
		)
		wantPullRequest(t, handler, key, repo, 40, "merged", address(repo, 40))
	})

	t.Run("of two merged pull requests with one merge time the higher number is read", func(t *testing.T) {
		key := apitest.CreateOutcomeIssue(t, handler, "PULL", "Two pull requests merged at the same time")
		const repo = "acme/merge-time-tie"
		mergedAt := at(0)
		apitest.WritePullRequestHeads(t, database,
			apitest.PullRequestHead{Repo: repo, Number: 50, State: "merged", Issue: key, Url: address(repo, 50), EventAt: at(2), MergedAt: mergedAt},
			apitest.PullRequestHead{Repo: repo, Number: 51, State: "merged", Issue: key, Url: address(repo, 51), EventAt: at(1), MergedAt: mergedAt},
		)
		wantPullRequest(t, handler, key, repo, 51, "merged", address(repo, 51))
	})

	t.Run("of two merged pull requests with one number and one merge time the repository first by name is read, as the results read takes it", func(t *testing.T) {
		key := apitest.CreateOutcomeIssue(t, handler, "PULL", "Two repositories merged one number at the same time")
		mergedAt := at(0)
		apitest.WritePullRequestHeads(t, database,
			apitest.PullRequestHead{Repo: "acme/tie-z", Number: 60, State: "merged", Issue: key, Url: address("acme/tie-z", 60), EventAt: at(1), MergedAt: mergedAt},
			apitest.PullRequestHead{Repo: "acme/tie-a", Number: 60, State: "merged", Issue: key, Url: address("acme/tie-a", 60), EventAt: at(1), MergedAt: mergedAt},
		)
		wantPullRequest(t, handler, key, "acme/tie-a", 60, "merged", address("acme/tie-a", 60))
		newest, found, err := delivery.NewestPullRequestHead(context.Background(), database.Pool, key, delivery.HeadAnswers{})
		if err != nil || !found || newest.Repo != "acme/tie-a" || newest.Number != 60 {
			t.Fatalf("the results read's newest head of %s = %+v, %t, %v; want acme/tie-a#60, the one the issue read names", key, newest, found, err)
		}
	})

	t.Run("at a past time the read leaves pull_request out and names it in Dispatch-As-Of-Absent, though a pull request is attributed now", func(t *testing.T) {
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		apitest.CreateReferenceAPIProject(t, handler, "PULL")
		key := apitest.CreateOutcomeIssue(t, handler, "PULL", "Work with an open pull request at a cut")
		const repo, number = "acme/at-cut", 52
		url := address(repo, number)
		apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{
			Repo: repo, Number: number, State: "open", Issue: key, Url: url, EventAt: at(0),
		})
		testserver.SettleServed(t, served)
		cut := apitest.DatabaseCut(t, database)

		response := apitest.DispatchRequest(t, handler, http.MethodGet, testserver.WithAsOf(t, "/api/v1/issues/"+key, cut), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("the issue read at the cut: status=%d body=%s", response.Code, response.Body.String())
		}
		if got, held := apitest.DecodeBody[map[string]any](t, response)["pull_request"]; held {
			t.Errorf("the issue read at the cut carries pull_request %v, want no field", got)
		}
		if absent := response.Header().Get(contracts.DispatchAsOfAbsentHeader); !slices.Contains(apitest.AbsentPointers(absent), "/pull_request") {
			t.Errorf("%s = %q, want it to name /pull_request", contracts.DispatchAsOfAbsentHeader, absent)
		}
		wantPullRequest(t, handler, key, repo, number, "open", url)
	})

	t.Run("a pull request with no stored address reads https://github.com/<repo>/pull/<number>", func(t *testing.T) {
		key := apitest.CreateOutcomeIssue(t, handler, "PULL", "A pull request whose event named no address")
		apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{
			Repo: "acme/no-address", Number: 77, State: "open", Issue: key, EventAt: at(0),
		})
		wantPullRequest(t, handler, key, "acme/no-address", 77, "open", "https://github.com/acme/no-address/pull/77")
	})

	t.Run("a pull request attributed to another issue is not read", func(t *testing.T) {
		const repo = "acme/two-issues"
		merged := apitest.CreateOutcomeIssue(t, handler, "PULL", "The issue whose pull request merged")
		open := apitest.CreateOutcomeIssue(t, handler, "PULL", "Another issue whose pull request is open")
		none := apitest.CreateOutcomeIssue(t, handler, "PULL", "An issue in the same repository with no pull request")
		apitest.WritePullRequestHeads(t, database,
			apitest.PullRequestHead{Repo: repo, Number: 80, State: "merged", Issue: merged, Url: address(repo, 80), EventAt: at(0), MergedAt: at(0)},
			apitest.PullRequestHead{Repo: repo, Number: 81, State: "open", Issue: open, Url: address(repo, 81), EventAt: at(1)},
			apitest.PullRequestHead{Repo: repo, Number: 82, State: "open", Url: address(repo, 82), EventAt: at(2)},
		)
		wantPullRequest(t, handler, merged, repo, 80, "merged", address(repo, 80))
		wantPullRequest(t, handler, open, repo, 81, "open", address(repo, 81))
		wantNoPullRequest(t, handler, none)
	})

	t.Run("the answer's other fields are unchanged", func(t *testing.T) {
		fixture := testserver.BuildFullIssueRead(t, handler)
		before := readIssueAnswer(t, handler, fixture.Key)
		const repo = "acme/batch"
		apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{
			Repo: repo, Number: 90, State: "open", Issue: fixture.Key, Url: address(repo, 90), EventAt: at(0),
		})
		after := readIssueAnswer(t, handler, fixture.Key)
		want := append(slices.Sorted(maps.Keys(before)), "pull_request")
		slices.Sort(want)
		if keys := slices.Sorted(maps.Keys(after)); !slices.Equal(keys, want) {
			t.Fatalf("the read of %s with a pull request answers the keys\n%q\nwant those of the read without one and pull_request\n%q",
				fixture.Key, keys, want)
		}
		delete(after, "pull_request")
		for key, value := range before {
			if !reflect.DeepEqual(after[key], value) {
				t.Errorf("the read of %s answers %s = %v once it names a pull request, and %v before", fixture.Key, key, after[key], value)
			}
		}
	})
}

// TestAnIssuesPullRequestsLeaveOutTheOnesOfAnIssueItsReaderDoesNotSee credits three pull requests to one issue: #12 names
// an issue of HID in its title, an issue of HID links #11, and #7 belongs to nobody else. While HID is public, alice and bob
// read all three in each answer. Once it is private, bob, whom it does not name, reads the issue as if only #7 were there,
// and alice, whom it names, reads what she read.
func TestAnIssuesPullRequestsLeaveOutTheOnesOfAnIssueItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.SetPlan(t, apitest.GraphTask("work"))
	apitest.CreateTestProject(t, rig.Handler, "HID")
	hidden := apitest.CreateOutcomeIssue(t, rig.Handler, "HID", "Work that bob may not see")
	const repo = "acme/widgets"
	key := rig.Issue.Key
	apitest.WritePullRequestHeads(t, rig.Database,
		apitest.PullRequestHead{Repo: repo, Number: 12, State: "open", Issue: key},
		apitest.PullRequestHead{Repo: repo, Number: 11, State: "open", Issue: key},
		apitest.PullRequestHead{Repo: repo, Number: 7, State: "closed", Issue: key},
	)
	apitest.SeedExec(t, rig.Database, "a title that names the other issue", `update pull_request_heads set title = $1 where number = 12`, "fix: "+hidden)
	apitest.SeedExec(t, rig.Database, "the other issue's link", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		hidden, "https://github.com/"+repo+"/pull/11")
	for _, number := range []int{12, 7} {
		apitest.WantStatus(t, "store a merge", rig.Call(t, http.MethodPut, "/steps/"+uuid.NewString(), rig.Daemon, map[string]any{
			"task": "work", "step": 0, "kind": "merge", "role": "merger", "generation": 1,
			"started_at": apitest.StepStart, "session": fmt.Sprintf("merger-of-%d", number), "repo": repo, "pull_request": number,
		}), http.StatusOK)
	}

	type pull struct {
		Number int `json:"number"`
	}
	type answers struct {
		Field          map[string]int
		Listed         []pull
		Total          int
		Merges, Pulls  []pull
		SecondPageFrom []pull
	}
	read := func(login string) (got answers, revision string) {
		t.Helper()
		get := func(target string) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.WantStatus(t, login+" "+target, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, login), http.StatusOK)
		}
		got.Field = map[string]int{}
		for _, target := range []string{"/api/v1/issues/" + key, "/api/v2/issues/" + key + "?exclude=artifacts&include=pull_request"} {
			got.Field[target[:7]] = apitest.DecodeBody[struct {
				PullRequest pull `json:"pull_request"`
			}](t, get(target)).PullRequest.Number
		}
		type page struct {
			Items    []pull `json:"items"`
			Total    int    `json:"total"`
			Revision string `json:"revision"`
		}
		whole := apitest.DecodeBody[page](t, get("/api/v2/issues/"+key+"/pull-requests"))
		second := apitest.DecodeBody[page](t, get("/api/v2/issues/"+key+"/pull-requests?limit=1&offset=1"))
		got.Listed, got.Total, got.SecondPageFrom = whole.Items, whole.Total, second.Items
		if second.Total != whole.Total || second.Revision != whole.Revision {
			t.Errorf("%s reads %d pull requests at revision %s on the second page, and %d at %s on the whole list", login, second.Total, second.Revision, whole.Total, whole.Revision)
		}
		evidence := apitest.DecodeBody[struct {
			Evidence struct {
				Merges []pull `json:"merges"`
				Pulls  []pull `json:"pull_requests"`
			} `json:"blocker_evidence"`
		}](t, get("/api/v2/issues/"+key+"?include=blocker_evidence")).Evidence
		got.Merges, got.Pulls = evidence.Merges, evidence.Pulls
		slices.SortFunc(got.Merges, func(a, b pull) int { return a.Number - b.Number })
		return got, whole.Revision
	}
	all := answers{Field: map[string]int{"/api/v1": 12, "/api/v2": 12}, Listed: []pull{{7}, {11}, {12}}, Total: 3, SecondPageFrom: []pull{{11}}, Merges: []pull{{7}, {12}}, Pulls: []pull{{7}, {11}, {12}}}
	left := answers{Field: map[string]int{"/api/v1": 7, "/api/v2": 7}, Listed: []pull{{7}}, Total: 1, SecondPageFrom: []pull{}, Merges: []pull{{7}}, Pulls: []pull{{7}}}
	want := func(when, login string, want answers) string {
		t.Helper()
		got, revision := read(login)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s, %s reads\n%+v\nwant\n%+v", when, login, got, want)
		}
		return revision
	}
	public := want("while HID is public", "bob", all)
	if alices := want("while HID is public", "alice", all); alices != public {
		t.Errorf("while HID is public, alice and bob read the revisions %s and %s of one list", alices, public)
	}
	apitest.SeedExec(t, rig.Database, "make HID private", `update projects set owner = 'alice', visibility = 'private' where key = 'HID'`)
	if alices := want("once HID is private", "alice", all); alices != public {
		t.Errorf("alice's list did not change, and its revision went from %s to %s", public, alices)
	}
	short := want("once HID is private", "bob", left)
	apitest.SeedExec(t, rig.Database, "the public pull request leaves the issue", `update pull_request_heads set issue_key = null where number = 7`)
	want("once only HID's pull requests are left", "bob", answers{Field: map[string]int{"/api/v1": 0, "/api/v2": 0}, Listed: []pull{}, SecondPageFrom: []pull{}, Merges: left.Merges, Pulls: []pull{}})
	apitest.SeedExec(t, rig.Database, "the public pull request is back", `update pull_request_heads set issue_key = $1 where number = 7`, key)
	apitest.SeedExec(t, rig.Database, "HID's two pull requests leave the issue", `update pull_request_heads set issue_key = null where number in (11, 12)`)
	if only := want("without HID's pull requests", "alice", answers{Field: left.Field, Listed: left.Listed, Total: 1, SecondPageFrom: left.SecondPageFrom, Merges: all.Merges, Pulls: left.Pulls}); only != short {
		t.Errorf("the list of #7 alone has the revision %s, and bob's list of it had %s", only, short)
	}
}

func TestIssueBlockerEvidenceIncludesPullRequestsAndGenerationStarts(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const project, repo, linkedRepo = "PULL", "acme/widgets", "acme/tools"
	apitest.CreateReferenceAPIProject(t, handler, project)
	key := apitest.CreateOutcomeIssue(t, handler, project, "A code dependency")
	first := apitest.CreateOutcomeIssue(t, handler, project, "First dependent")
	second := apitest.CreateOutcomeIssue(t, handler, project, "Second dependent")
	other := apitest.CreateOutcomeIssue(t, handler, project, "Not a dependent")
	path := "/api/v2/issues/" + key + "?exclude=artifacts"
	plain := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if plain.Code != http.StatusOK {
		t.Fatalf("plain issue read: %d %s", plain.Code, plain.Body)
	}
	if value, present := apitest.DecodeBody[map[string]any](t, plain)["blocker_evidence"]; present {
		t.Fatalf("plain issue read includes blocker_evidence: %v", value)
	}
	createdAt := blockerEvidenceTime(t, database, `select created_at from issues where key = $1`, key)
	wantEmpty := map[string]any{
		"created_at": createdAt, "reopened_at": []any{}, "generations": []any{}, "plans": []any{},
		"merges": []any{}, "pull_requests": []any{}, "dependents": []any{},
		"generation_observed": false, "generation_cleared_at": nil,
	}
	if got := readBlockerEvidence(t, handler, key); !reflect.DeepEqual(got, wantEmpty) {
		t.Errorf("empty blocker_evidence = %v, want %v", got, wantEmpty)
	}
	missing := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+project+"-999?include=blocker_evidence", nil, "alice")
	if missing.Code != http.StatusNotFound {
		t.Errorf("read blocker evidence for missing issue: %d %s, want 404", missing.Code, missing.Body)
	}

	patch := func(fields map[string]any) model.Issue {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, fields, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("patch blocker with %v: %d %s", fields, response.Code, response.Body)
		}
		return apitest.DecodeBody[model.Issue](t, response)
	}
	reopen := func() string {
		t.Helper()
		opened := patch(map[string]any{"status": "todo"})
		return blockerEvidenceTime(t, database, `select created_at from events where issue_key = $1 and seq = $2`, key, opened.LastSeq)
	}
	const linkedURL = "https://github.com/acme/tools/pull/45"
	patch(map[string]any{"repo": repo})
	apitest.LinkPullRequests(t, handler, key, linkedURL)
	closed := patch(map[string]any{"status": "done"})
	stillDone := patch(map[string]any{"external_links": []map[string]string{{"url": linkedURL, "kind": "github_pr"}}})
	if stillDone.Status != "done" || stillDone.LastSeq <= closed.LastSeq {
		t.Fatalf("the edit of a done issue did not append a done state: status=%s seq=%d after %d",
			stillDone.Status, stillDone.LastSeq, closed.LastSeq)
	}
	firstReopen := reopen()
	patch(map[string]any{"title": "A renamed code dependency"})
	apitest.CloseIssue(t, handler, key)
	secondReopen := reopen()
	apitest.LinkPullRequests(t, handler, key, linkedURL, "https://github.com/acme/widgets/pull/41",
		"https://github.com/acme/widgets/pull/46", "https://github.com/ACME/Widgets/pull/46",
		"https://github.com/acme/tools/pull/47", "https://github.com/acme/tools/issues/48")
	apitest.LinkPullRequests(t, handler, other, "https://github.com/acme/widgets/pull/49")

	actor := apitest.DaemonSessionOf(project)
	firstPlan, secondPlan, artifact := uuid.NewString(), uuid.NewString(), uuid.NewString()
	writePlan := func(id string, generation, version int, tasks ...map[string]any) string {
		t.Helper()
		apitest.PutPlanRecordOK(t, handler, key, id, map[string]any{
			"actor": actor, "generation": generation, "source": "owner",
			"artifact_id": artifact, "version": version, "tasks": tasks,
		})
		return blockerEvidenceTime(t, database, `
			select at from workflow_tuples where from_kind = 'plan' and from_id = $1 and kind = 'tasks'
			order by seq desc limit 1`, id)
	}
	firstMade := writePlan(firstPlan, 1, 1, map[string]any{"id": "old", "steps": apitest.DefaultStepLine})
	revisionMade := writePlan(firstPlan, 1, 2, map[string]any{"id": "old", "steps": apitest.DefaultStepLine, "needs": []string{}})
	secondMade := writePlan(secondPlan, 2, 1,
		map[string]any{"id": "build", "steps": apitest.DefaultStepLine, "needs": []string{}},
		map[string]any{"id": "ship", "steps": apitest.DefaultStepLine, "needs": []string{"build"}},
	)

	mergeRun := func(task string, generation int) map[string]any {
		return map[string]any{"actor": actor, "task": task, "step": 0, "kind": "merge", "role": "merger", "generation": generation}
	}
	firstStart, secondStart := apitest.StepStart, apitest.StepStart.Add(time.Minute)
	apitest.PutStepOK(t, handler, key, uuid.NewString(), apitest.WithFields(mergeRun("old", 1), map[string]any{
		"started_at": firstStart, "repo": repo, "pull_request": 11,
	}))
	apitest.PutStepOK(t, handler, key, uuid.NewString(), apitest.WithFields(mergeRun("old", 1), map[string]any{"started_at": firstStart}))
	apitest.PutStepOK(t, handler, key, uuid.NewString(), apitest.WithFields(mergeRun("ship", 2), map[string]any{
		"started_at": secondStart, "repo": repo, "pull_request": 12,
	}))
	apitest.PutStepOK(t, handler, key, uuid.NewString(), apitest.WithFields(mergeRun("ship", 3), map[string]any{
		"ended_at": secondStart, "result": "failed", "repo": repo, "pull_request": 14,
	}))
	apitest.PutStepOK(t, handler, key, uuid.NewString(), apitest.WithFields(apitest.ImplementerStart(actor), map[string]any{
		"started_at": firstStart.Add(-time.Minute), "repo": repo, "pull_request": 13,
	}))
	apitest.PutStepOK(t, handler, key, uuid.NewString(), apitest.WithFields(apitest.ImplementerStart(actor), map[string]any{
		"generation": 2, "started_at": secondStart.Add(-time.Second),
	}))

	const spelledRepo = "Acme/widgets"
	apitest.WritePullRequestHeads(t, database,
		apitest.PullRequestHead{Repo: spelledRepo, Number: 41, State: "open", Issue: key, EventAt: &firstStart},
		apitest.PullRequestHead{Repo: repo, Number: 42, State: "merged", Issue: key, EventAt: &secondStart, MergedAt: &secondStart},
		apitest.PullRequestHead{Repo: repo, Number: 43, State: "merged", Issue: other},
		apitest.PullRequestHead{Repo: repo, Number: 44, State: "closed", Issue: key},
		apitest.PullRequestHead{Repo: linkedRepo, Number: 45, State: "open"},
		apitest.PullRequestHead{Repo: spelledRepo, Number: 49, State: "open", Issue: other},
	)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issue_links (issue_key, kind, target_key, created_at) values
			($2, 'blocked_by', $3, $6), ($1, 'blocked_by', $3, $5), ($3, 'blocked_by', $4, $6)
	`, first, second, key, other, secondStart, firstStart); err != nil {
		t.Fatalf("seed the dependency links: %v", err)
	}
	got := readBlockerEvidence(t, handler, key)
	want := map[string]any{
		"created_at": createdAt, "reopened_at": []any{firstReopen, secondReopen},
		"generation_observed": false, "generation_cleared_at": nil,
		"generations": []any{
			map[string]any{"generation": float64(1), "started_at": firstStart.Add(-time.Minute).Format(time.RFC3339Nano)},
			map[string]any{"generation": float64(2), "started_at": secondStart.Add(-time.Second).Format(time.RFC3339Nano)},
		},
		"plans": []any{
			map[string]any{"generation": float64(1), "made_at": firstMade, "tasks": []any{
				map[string]any{"id": "old", "needs": nil},
			}},
			map[string]any{"generation": float64(1), "made_at": revisionMade, "tasks": []any{
				map[string]any{"id": "old", "needs": []any{}},
			}},
			map[string]any{"generation": float64(2), "made_at": secondMade, "tasks": []any{
				map[string]any{"id": "build", "needs": []any{}},
				map[string]any{"id": "ship", "needs": []any{"build"}},
			}},
		},
		"merges": []any{
			map[string]any{"generation": float64(1), "task": "old", "repo": repo, "number": float64(11), "started_at": firstStart.Format(time.RFC3339Nano)},
			map[string]any{"generation": float64(2), "task": "ship", "repo": repo, "number": float64(12), "started_at": secondStart.Format(time.RFC3339Nano)},
		},
		"pull_requests": []any{
			map[string]any{"repo": linkedRepo, "number": float64(45)},
			map[string]any{"repo": linkedRepo, "number": float64(47)},
			map[string]any{"repo": spelledRepo, "number": float64(41)},
			map[string]any{"repo": repo, "number": float64(42)},
			map[string]any{"repo": repo, "number": float64(44)},
			map[string]any{"repo": repo, "number": float64(46)},
		},
		"dependents": []any{
			map[string]any{"key": first, "linked_at": secondStart.Format(time.RFC3339Nano)},
			map[string]any{"key": second, "linked_at": firstStart.Format(time.RFC3339Nano)},
		},
	}
	for member, value := range want {
		if !reflect.DeepEqual(got[member], value) {
			t.Errorf("blocker_evidence.%s = %v, want %v", member, got[member], value)
		}
	}
	if len(got) != len(want) {
		t.Errorf("unexpected blocker_evidence members: %v", slices.Sorted(maps.Keys(got)))
	}
}

func TestIssueBlockerEvidenceReadsObservedGenerationBeforeItsFirstStep(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const project = "PULL"
	apitest.CreateReferenceAPIProject(t, handler, project)
	apitest.CreateReferenceAPIProject(t, handler, "OTHER")
	key := apitest.CreateOutcomeIssue(t, handler, project, "The blocker starts another change")
	other := apitest.CreateOutcomeIssue(t, handler, project, "Another issue starts another change")
	first := apitest.StepStart.Add(-time.Minute)
	second := apitest.StepStart.Add(time.Minute)
	apitest.SeedLegionObservation(t, database, project, key, "generation", "null", second.Add(time.Second))
	apitest.SeedLegionObservation(t, database, project, other, "generation", "3", second)
	apitest.SeedLegionObservation(t, database, "OTHER", key, "generation", "3", second)
	never := readBlockerEvidence(t, handler, key)
	if never["generation_observed"] != false {
		t.Errorf("generation_observed from null or another issue or project = %v, want false", never["generation_observed"])
	}
	if cleared, present := never["generation_cleared_at"]; !present || cleared != nil {
		t.Errorf("generation_cleared_at without a prior observation = %v (present: %t), want null", cleared, present)
	}
	apitest.SeedLegionObservation(t, database, project, key, "generation", "1", apitest.StepStart.Add(time.Second))
	apitest.SeedLegionObservation(t, database, project, key, "generation", "2", second)
	apitest.SeedLegionObservation(t, database, project, key, "generation", "2", second.Add(2*time.Second))
	apitest.PutStepOK(t, handler, key, uuid.NewString(), apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(project)), map[string]any{
		"started_at": first,
	}))
	want := []any{
		map[string]any{"generation": float64(1), "started_at": first.Format(time.RFC3339Nano)},
		map[string]any{"generation": float64(2), "started_at": second.Format(time.RFC3339Nano)},
	}
	check := func() {
		t.Helper()
		got := readBlockerEvidence(t, handler, key)
		if got["generation_observed"] != true {
			t.Errorf("generation_observed = %v, want true", got["generation_observed"])
		}
		if !reflect.DeepEqual(got["generations"], want) {
			t.Fatalf("generation starts = %v, want %v", got["generations"], want)
		}
	}
	check()
	apitest.PutStepOK(t, handler, key, uuid.NewString(), apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(project)), map[string]any{
		"generation": 2, "started_at": second.Add(time.Minute),
	}))
	check()
}

func TestIssueBlockerEvidenceKeepsHistoryWhenTheDaemonStopsReportingGeneration(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const project = "PULL"
	apitest.CreateReferenceAPIProject(t, handler, project)
	key := apitest.CreateOutcomeIssue(t, handler, project, "Foreign blocker with a merged generation")
	if cleared, present := readBlockerEvidence(t, handler, key)["generation_cleared_at"]; !present || cleared != nil {
		t.Errorf("generation_cleared_at before the first observation = %v (present: %t), want null", cleared, present)
	}
	daemon := apitest.NewFakeLegionDaemon(t, handler, project)
	daemon.Read(t, database, apitest.LegionStateOf(project, fmt.Sprintf(`%q:{"phase":"verifying","generation":1}`, key)))
	before := readBlockerEvidence(t, handler, key)
	starts, ok := before["generations"].([]any)
	if before["generation_observed"] != true || !ok || len(starts) != 1 {
		t.Fatalf("evidence before rollback does not record generation one: %v", before)
	}
	if cleared, present := before["generation_cleared_at"]; !present || cleared != nil {
		t.Errorf("generation_cleared_at while observed = %v (present: %t), want null", cleared, present)
	}

	daemon.Read(t, database, apitest.LegionStateOf(project, fmt.Sprintf(`%q:{"phase":"verifying"}`, key)))
	after := readBlockerEvidence(t, handler, key)
	if after["generation_observed"] != false {
		t.Errorf("generation_observed after a whole read without generation = %v, want false", after["generation_observed"])
	}
	wantCleared := blockerEvidenceTime(t, database, `
		select observed_at from legion_current
		where project = $1 and issue_key = $2 and field = 'generation' and value = 'null'::jsonb`, project, key)
	if got := after["generation_cleared_at"]; got != wantCleared {
		t.Errorf("generation_cleared_at after a whole read without generation = %v, want %s", got, wantCleared)
	}
	if !reflect.DeepEqual(after["generations"], starts) {
		t.Errorf("generation starts after rollback = %v, want %v", after["generations"], starts)
	}

	daemon.Read(t, database, apitest.LegionStateOf(project, fmt.Sprintf(`%q:{"phase":"verifying","generation":1}`, key)))
	restored := readBlockerEvidence(t, handler, key)
	if cleared, present := restored["generation_cleared_at"]; restored["generation_observed"] != true || !present || cleared != nil {
		t.Errorf("evidence after the observation is restored = %v, want observed and no clear time", restored)
	}
}

func TestIssueBlockerEvidenceReadsReopenBeyondEventPageLimit(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateReferenceAPIProject(t, handler, "PULL")
	key := apitest.CreateOutcomeIssue(t, handler, "PULL", "A dependency with a long event log")
	const reopenAt = 4102
	const cutoff = 8205
	if _, err := database.Pool.Exec(t.Context(), `
		with added as (
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select i.key, i.last_seq + n,
				case when n in ($2 - 2, $3 + 1) then 'issue.closed'
				     when n in ($2, $3 + 2) then 'issue.updated'
				     else 'comment.created' end,
				'{"kind":"user","id":"alice"}',
				case when n in ($2 - 2, $3 + 1) then '{"status":"done"}'::jsonb
				     else '{"status":"todo"}'::jsonb end,
				false, i.created_at + n * interval '1 microsecond'
			from issues i cross join generate_series(1, $3 + 2) n where i.key = $1
		)
		update issues set last_seq = last_seq + $3 where key = $1
	`, key, reopenAt, cutoff); err != nil {
		t.Fatalf("seed the long event log: %v", err)
	}
	want := []any{blockerEvidenceTime(t, database, `
		select created_at + $2::int * interval '1 microsecond' from issues where key = $1`, key, reopenAt)}
	if got := readBlockerEvidence(t, handler, key)["reopened_at"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("reopened_at with %d events added = %v, want %v", cutoff, got, want)
	}
}

func readBlockerEvidence(t *testing.T, handler http.Handler, key string) map[string]any {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+"?exclude=artifacts&include=blocker_evidence", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read blocker_evidence: %d %s", response.Code, response.Body)
	}
	evidence, ok := apitest.DecodeBody[map[string]any](t, response)["blocker_evidence"].(map[string]any)
	if !ok {
		t.Fatalf("read did not include a blocker_evidence object: %s", response.Body)
	}
	return evidence
}

func blockerEvidenceTime(t *testing.T, database *store.Store, query string, args ...any) string {
	t.Helper()
	var at time.Time
	if err := database.Pool.QueryRow(t.Context(), query, args...).Scan(&at); err != nil {
		t.Fatalf("read fixture timestamp: %v", err)
	}
	return at.UTC().Format(time.RFC3339Nano)
}
