package githubapp

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/go-github/v93/github"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestCheckRunsSuitesAndStatusesDecodeTypedWithInt64IDs(t *testing.T) {
	// Move the first status's small example ID above float64's exact range.
	const largeID = int64(9007199254740993)
	runsBody := recordedPageBody(t, "link-pages-1.txt")
	suitesBody := githubtest.ReadFixture(t, "check-suites-recorded.json")
	statusesBody := statusList(t, bytes.Replace(githubtest.ReadFixture(t, "statuses-example.json"), []byte(`"id":1,`), []byte(`"id":9007199254740993,`), 1))
	c := objectListing(t, map[string][]byte{"check-runs": runsBody, "check-suites": suitesBody, "statuses": statusesBody})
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
	var suites []github.CheckSuite
	suites, err = c.CommitCheckSuites(ctx, "token", "acme", "widgets", "c0ffee", 100, nil)
	if err != nil || len(suites) == 0 || suites[0].GetID() != suiteExample.Suites[0].ID {
		t.Fatalf("typed check suites: %d entries, %v; want recorded ID %d", len(suites), err, suiteExample.Suites[0].ID)
	}
	var statuses []github.RepoStatus
	statuses, err = c.CommitStatusList(ctx, "token", "acme", "widgets", "c0ffee", 100, nil)
	if err != nil || len(statuses) != 2 || statuses[0].GetID() != largeID || statuses[0].GetContext() != "continuous-integration/jenkins" {
		t.Fatalf("typed statuses: %+v, %v; want ID %d and its context", statuses, err, largeID)
	}
	empty := objectListing(t, map[string][]byte{"statuses": statusList(t, githubtest.ReadFixture(t, "statuses-recorded.json"))})
	statuses, err = empty.CommitStatusList(ctx, "token", "acme", "widgets", "c0ffee", 100, nil)
	if err != nil || len(statuses) != 0 {
		t.Fatalf("recorded commit with no status: %+v, %v; want no commit statuses", statuses, err)
	}
}

// A listing refuses an object missing a member its readers need wherever the object stands in the
// page: the first item, and the last, after items that decode.
func TestAnObjectWithARenamedFieldFailsItsDecode(t *testing.T) {
	runs := recordedPageBody(t, "link-pages-1.txt")
	suites := githubtest.ReadFixture(t, "check-suites-recorded.json")
	statuses := statusList(t, githubtest.ReadFixture(t, "statuses-example.json"))
	for _, row := range []struct {
		endpoint string
		body     []byte
		members  []string
	}{
		{"check-runs", runs, []string{"id", "name", "status"}},
		{"check-suites", suites, []string{"id", "status", "head_sha"}},
		{"statuses", statuses, []string{"context", "state", "created_at"}},
	} {
		for _, member := range row.members {
			for _, last := range []bool{false, true} {
				where := "first"
				if last {
					where = "last"
				}
				t.Run(row.endpoint+"/"+member+"/"+where, func(t *testing.T) {
					body := renamedMember(t, row.body, member, last)
					c := objectListing(t, map[string][]byte{row.endpoint: body})
					var err error
					var got int
					switch row.endpoint {
					case "check-runs":
						var listed []github.CheckRun
						listed, err = c.CommitCheckRuns(t.Context(), "token", "acme", "widgets", "c0ffee", 100, nil)
						got = len(listed)
					case "check-suites":
						var listed []github.CheckSuite
						listed, err = c.CommitCheckSuites(t.Context(), "token", "acme", "widgets", "c0ffee", 100, nil)
						got = len(listed)
					case "statuses":
						var listed []github.RepoStatus
						listed, err = c.CommitStatusList(t.Context(), "token", "acme", "widgets", "c0ffee", 100, nil)
						got = len(listed)
					}
					if err == nil || !strings.Contains(err.Error(), "missing "+member) || got != 0 {
						t.Fatalf("read with the %s item's %s renamed: %d items, %v; want no item and an error naming the missing member", where, member, got, err)
					}
				})
			}
		}
	}
}

// renamedMember is page, a listing GitHub answers as a bare array of items or as an object holding
// one, with member of its first item, or of its last where last is set, renamed, so the item lacks
// it. A last item needs a valid one before it, so a page of one item fails the test.
func renamedMember(t *testing.T, page []byte, member string, last bool) []byte {
	t.Helper()
	var items []map[string]any
	var wrapper map[string]any
	listKey := ""
	if err := json.Unmarshal(page, &items); err != nil {
		if err := json.Unmarshal(page, &wrapper); err != nil {
			t.Fatalf("read the page: %v", err)
		}
		for key, value := range wrapper {
			if list, ok := value.([]any); ok {
				listKey = key
				for _, item := range list {
					object, ok := item.(map[string]any)
					if !ok {
						t.Fatalf("an item of %s is no object", key)
					}
					items = append(items, object)
				}
			}
		}
	}
	if len(items) == 0 || (last && len(items) < 2) {
		t.Fatalf("the page holds %d items, want at least %d", len(items), map[bool]int{false: 1, true: 2}[last])
	}
	item := items[0]
	if last {
		item = items[len(items)-1]
	}
	value, ok := item[member]
	if !ok {
		t.Fatalf("the item has no %s member", member)
	}
	delete(item, member)
	item["renamed_"+member] = value
	var out []byte
	var err error
	if listKey == "" {
		out, err = json.Marshal(items)
	} else {
		wrapper[listKey] = items
		out, err = json.Marshal(wrapper)
	}
	if err != nil {
		t.Fatalf("write the page: %v", err)
	}
	return out
}

func recordedPageBody(t *testing.T, fixture string) []byte {
	t.Helper()
	_, _, body := githubtest.ReadHTTPFixture(t, fixture)
	return body
}

// statusList is the statuses of a combined-status fixture as GET .../commits/{sha}/statuses lists
// them: the same objects, in a bare array.
func statusList(t *testing.T, combined []byte) []byte {
	t.Helper()
	var answer struct {
		Statuses json.RawMessage `json:"statuses"`
	}
	if err := json.Unmarshal(combined, &answer); err != nil || answer.Statuses == nil {
		t.Fatalf("read the combined status fixture's statuses: %v", err)
	}
	return answer.Statuses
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
