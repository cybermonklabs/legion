package delivery

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// One pull request of a repository whose name GitHub spells with capitals keeps one head row
// (INFRA-6535). GitHub's events name the repository Acme/Widgets, and the intake keys its write by
// that name; a result's read-through reads the issue's repository, acme/widgets, and writes the
// same pull request. Each write finds the stored row in any letter case and writes onto it, so
// pull_request_heads holds the pull request once, under the name its first write gave it: #77,
// which the event wrote first, under Acme/Widgets, and #78, which the read-through wrote first,
// under acme/widgets. #79 is the one writer itself, which every path writes through, given the
// two spellings in turn. Where each writer keyed the row by the name it was given, each pull
// request had two rows, one under each spelling. The second read of #77 and of #78 reuses the
// commit messages the first stored, since it reads the row the first wrote, so each pull request's
// commits are paged once.
func TestOnePullRequestOfARepositoryWithCapitalsKeepsOneHeadRow(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	heads := map[int]string{77: fakeSHA("c", 77), 78: fakeSHA("c", 78)}
	pull := func(number int) map[string]any {
		return map[string]any{
			"number": number, "title": "work", "body": "", "state": "open",
			"html_url":   fmt.Sprintf("https://github.com/Acme/Widgets/pull/%d", number),
			"updated_at": "2026-11-28T00:00:00Z",
			"head":       map[string]any{"ref": "topic", "sha": heads[number], "repo": map[string]any{"full_name": "Acme/Widgets"}},
			"base":       map[string]any{"ref": "main"},
		}
	}
	// GitHub answers a path in any letter case, so the fake does too.
	widgets := func(r *http.Request) bool {
		return strings.EqualFold(r.PathValue("owner")+"/"+r.PathValue("repo"), "acme/widgets")
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		number, _ := strconv.Atoi(r.PathValue("number"))
		if !widgets(r) || heads[number] == "" {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		mustEncode(t, w, pull(number))
	})
	fake.handle("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		listed := []any{}
		for number, head := range heads {
			if widgets(r) && head == r.PathValue("sha") {
				listed = append(listed, pull(number))
			}
		}
		mustEncode(t, w, listed)
	})
	var mu sync.Mutex
	pages := map[string]int{}
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		pages[r.PathValue("number")]++
		mu.Unlock()
		mustEncode(t, w, []any{})
	})
	client := fake.newTestClient()
	intake := newIntake(tuningFor(t), nil, pool, nil, client, events.NewBroker(), nil, unrenamed())
	event := func(number int) {
		t.Helper()
		if _, err := intake.recordPullRequestHead(ctx, map[string]string{
			"kind": "pr", "action": "synchronize", "repo": "Acme/Widgets", "number": strconv.Itoa(number), "state": "open",
			"title": "work", "head_sha": heads[number], "head_ref": "topic", "head_repo": "Acme/Widgets", "base_ref": "main",
			"updated_at": "2026-11-28T00:00:00Z",
		}, number); err != nil {
			t.Fatalf("the event's head write of #%d: %v", number, err)
		}
	}
	readThrough := func(number int) {
		t.Helper()
		if _, _, err := unrenamed().ReadThroughCommitPulls(ctx, pool, client, "acme/widgets", heads[number], time.Now()); err != nil {
			t.Fatalf("the read-through of #%d's head: %v", number, err)
		}
	}
	event(77)
	readThrough(77)
	readThrough(78)
	event(78)
	at := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	for _, repo := range []string{"Acme/Widgets", "acme/widgets"} {
		if err := unrenamed().UpsertPullRequestHead(ctx, pool, PullRequestHead{
			Repo: repo, Number: 79, HeadSHA: fakeSHA("c", 79), HeadRef: "topic", BaseRef: "main", State: "open",
			Title: "work", URL: "https://github.com/Acme/Widgets/pull/79", EventAt: &at,
		}); err != nil {
			t.Fatalf("write #79 under %s: %v", repo, err)
		}
	}
	for number, want := range map[int]string{77: "Acme/Widgets", 78: "acme/widgets", 79: "Acme/Widgets"} {
		if got := headRepos(t, ctx, pool, number); !slices.Equal(got, []string{want}) {
			t.Errorf("the head rows of #%d are under %v, want one, under %s, the name its first write gave it", number, got, want)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	for _, number := range []string{"77", "78"} {
		if pages[number] != 1 {
			t.Errorf("the commits of #%s were paged %d times, want once: the second read reuses the messages of the row the first wrote", number, pages[number])
		}
	}
}

// A merged pull request whose timeline row is stored under GitHub's spelling of the deploy
// repository, Acme/Widgets, is read as the deploy repository's, acme/widgets as the settings store
// it (INFRA-6535): it waits until a run ships it, its window lists it, and the run that ships it
// writes its issue.deployed. Where these reads compared the name in exact case, the row stored as
// Acme/Widgets was none of the deploy repository's: it waited for nothing, no window listed it, and
// it never got issue.deployed. The control stores the row as acme/widgets.
func TestAMergedPullRequestUnderGitHubsSpellingIsTheDeployRepositorys(t *testing.T) {
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	for _, stored := range []string{"acme/widgets", "Acme/Widgets"} {
		t.Run(stored, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			seedDeployedIssues(t, ctx, pool)
			seedMergedPullRequest(t, ctx, pool, stored, 501, merged, deployedIssue)
			attributor := unrenamed()

			waiting, err := attributor.ListPullRequestsWaitingAt(ctx, pool, settings.DeployRepo, settings.Production(), merged.Add(time.Minute))
			if err != nil || len(waiting) != 1 || waiting[0].Number != 501 {
				t.Errorf("the pull requests waiting at %s in %s = %d (%v), want #501", merged.Add(time.Minute), settings.DeployRepo, len(waiting), err)
			}
			window, err := attributor.listRepoPullRequestsInWindow(ctx, pool, settings.DeployRepo, merged.Add(-time.Hour), merged.Add(time.Hour))
			if err != nil || len(window) != 1 || window[0].Number != 501 {
				t.Errorf("the pull requests of %s merged in the window = %d (%v), want #501", settings.DeployRepo, len(window), err)
			}
			windows, refused, err := listPullRequestsInWindows(ctx, pool, []time.Time{merged.Add(-time.Hour)}, []time.Time{merged.Add(time.Hour)}, settings.DeployRepo)
			if err != nil || refused[0] != nil || len(windows[0]) != 1 || windows[0][0].Number != 501 {
				t.Errorf("the windows' pull requests of %s = %v refused %v (%v), want #501", settings.DeployRepo, windows, refused, err)
			}

			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/widgets/actions/runs/900", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, shippedRun(900))
			})
			fake.handle("GET /repos/acme/widgets/actions/runs/900/jobs", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, shippedRunJobs())
			})
			intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, attributor)
			envelope, err := json.Marshal(map[string]string{
				"kind": "workflow", "action": "completed", "repo": "acme/widgets",
				"path": settings.DeployWorkflowPath, "run_id": "900",
			})
			if err != nil {
				t.Fatalf("encode the envelope: %v", err)
			}
			if handled, err := intake.route(ctx, &settings, string(envelope)); err != nil || !handled {
				t.Fatalf("route the deploy run's envelope = (%v, %v), want handled without error", handled, err)
			}
			requireDeployedEvent(t, ctx, pool, deployedIssue, stored, 501, 900, "2024-01-01T02:10:00Z")
		})
	}
}
