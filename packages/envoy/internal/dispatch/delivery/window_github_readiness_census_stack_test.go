package delivery

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/logtest"
)

// TestAStackErrorOfOnePullRequestLeavesTheReadinessCensusRunning answers the readiness census
// with a GraphQL error at the stack of #7, its first node, at the stack field itself or at a field
// below it. The error makes only #7's stack unread, and the census's log line names it: the census
// reads on and stores #8's observation, on the same page or on the next one. Where nothing else
// answers #7, the census ends incomplete for #7's stack instead of refused as a whole. Where #7 is a
// draft, which keeps it from being ready whatever its stack, the census counts #7 as answered and
// still logs its unread stack.
func TestAStackErrorOfOnePullRequestLeavesTheReadinessCensusRunning(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		below []any
		draft bool
		paged bool
	}{
		{"at the stack", nil, false, false},
		{"below the stack", []any{"baseRefName"}, false, false},
		{"at the stack of a draft", nil, true, false},
		{"at the stack, with #8 on the next page", nil, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newReadinessTestReconcile(t)
			var logs logtest.Buffer
			r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
			seven := readinessTestPull("MERGEABLE", "base")
			seven["isDraft"] = row.draft
			eight := readinessTestPull("MERGEABLE", "base")
			maps.Copy(eight, windowTestPull(8, "main"))
			eight["potentialMergeCommit"] = map[string]any{
				"oid": "test-merge-8", "parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": "head-8"}}},
				"statusCheckRollup": nil,
			}
			fake.mu.Lock()
			fake.pulls = []map[string]any{seven, eight}
			if row.paged {
				fake.pullsPerPage = 1
			}
			fake.mu.Unlock()
			if err := r.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			readiness := func(number int) map[string]any {
				t.Helper()
				var raw []byte
				if err := r.pool.QueryRow(t.Context(), `select github_readiness from pull_request_window_facts
					where repo = 'acme/widgets' and number = $1`, number).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var got map[string]any
				if len(raw) != 0 {
					if err := json.Unmarshal(raw, &got); err != nil {
						t.Fatal(err)
					}
				}
				return got
			}
			if got := readiness(8); got != nil {
				t.Fatalf("control: the pass stored a readiness observation of #8 before the census: %v", got)
			}
			fake.mu.Lock()
			fake.stackRefused, fake.stackRefusedBelow = true, row.below
			fake.mu.Unlock()
			err := r.sweepGitHubReadiness(t.Context())
			if row.draft {
				if err != nil && strings.Contains(err.Error(), "#7") {
					t.Fatalf("the census with an error at the stack of #7, a draft, answered %v; want #7 answered", err)
				}
			} else if !errors.Is(err, errReadinessIncomplete) || !strings.Contains(err.Error(), "#7: its stack is unread") ||
				!strings.Contains(err.Error(), "Resource not accessible by integration") {
				t.Fatalf("the census with an error at #7's stack answered %v; want it incomplete for #7's stack", err)
			}
			if got := readiness(8); got == nil || got["head"] != "head-8" || got["conflict"] != "MERGEABLE" || got["rules"] == nil {
				t.Fatalf("the census did not store the observation of #8 past the error at #7's stack: %v", got)
			}
			var cause string
			for _, line := range logtest.JSONLines(t, logs.Lines("dispatch: merge window reconcile: a pull request's facts are left unread")) {
				if line["repo"] == "acme/widgets" && line["number"] == float64(7) {
					unread, _ := line["unread"].(map[string]any)
					cause, _ = unread["github_readiness_stack"].(string)
				}
			}
			if !strings.Contains(cause, "Resource not accessible by integration") {
				t.Errorf("the census logged #7's unread stack as %q; want GitHub's answer", cause)
			}
		})
	}
}

// TestACensusErrorNamesAPullRequestOnlyByAWholeIndex: a GraphQL error at a stack names the pull
// request at the path's node index. An index that is not a whole number of the page's nodes names
// none, so the error refuses the page instead of marking a pull request it does not name; a whole
// index marks only that pull request's stack unread.
func TestACensusErrorNamesAPullRequestOnlyByAWholeIndex(t *testing.T) {
	t.Parallel()
	page := func(t *testing.T) (*windowReadinessCensusRead, *windowOpenRead) {
		t.Helper()
		const raw = `{"repository":{"nameWithOwner":"acme/widgets","pullRequests":{"nodes":[{"number":7},{"number":8}]}}}`
		var census windowReadinessCensusRead
		var open windowOpenRead
		if err := json.Unmarshal([]byte(raw), &census); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(raw), &open); err != nil {
			t.Fatal(err)
		}
		return &census, &open
	}
	for _, row := range []struct {
		index  any
		marked int
	}{
		{float64(1), 8},
		{float64(0.9), 0},
		{float64(1.5), 0},
		{float64(-1), 0},
		{float64(2), 0},
		{"0", 0},
	} {
		t.Run(fmt.Sprintf("%v", row.index), func(t *testing.T) {
			t.Parallel()
			census, open := page(t)
			e := windowGraphQLError{Type: "FORBIDDEN", Message: "Resource not accessible by integration",
				Path: []any{"repository", "pullRequests", "nodes", row.index, "stack"}}
			for _, read := range []struct {
				name  string
				dest  any
				nodes func() []windowGitHubPull
			}{
				{"the census", census, func() []windowGitHubPull { return census.Repository.Pulls.Nodes }},
				{"the list", open, func() []windowGitHubPull { return open.Repository.PullRequests.Nodes }},
			} {
				name := read.name
				err := acceptWindowErrors(read.dest, []windowGraphQLError{e})
				nodes := read.nodes()
				var marked []int
				for _, p := range nodes {
					if p.StackUnread || p.Refused != "" {
						marked = append(marked, p.Number)
					}
				}
				switch {
				case row.marked == 0 && err == nil:
					t.Errorf("%s accepted an error at index %v and marked %v; want it refused", name, row.index, marked)
				case row.marked == 0 && len(marked) != 0:
					t.Errorf("%s marked %v for an error at index %v; want none", name, marked, row.index)
				case row.marked != 0 && (err != nil || len(marked) != 1 || marked[0] != row.marked):
					t.Errorf("%s answered %v and marked %v for an error at index %v; want only #%d marked", name, err, marked, row.index, row.marked)
				}
				if row.marked != 0 && name == "the census" && nodes[1].Causes[mergewindow.UnreadStack] == "" {
					t.Errorf("%s marked #8's stack unread with no cause", name)
				}
			}
		})
	}
}
