package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord/cirecordtest"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAQueueMoveWhoseTimeCannotBeReadIsJournalledWithItsRecordedTime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedWindowRepository(t, ctx, pool)
	logs := captureIntakeLogs(t)
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
	})
	in := newIntake(tuningFor(t), nil, pool, nil, fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	in.windowRepos = []string{deliveryRepo}
	const row = "acme/widgets #24 added_to_merge_queue head=head-24 github: at=recorded"
	for i, step := range []struct{ name, delivery, want string }{
		{"an entry", "entry-1", row},
		{"the same delivery again", "entry-1", row},
		{"a later entry at the same head", "entry-2", row + "\n" + row},
	} {
		envelope := mergeGroupEnvelope(t, step.delivery, map[string]string{"kind": "pr", "action": "enqueued", "repo": deliveryRepo, "number": "24",
			"head_sha": "head-24", "head_ref": "feature-24", "base_ref": "main", "state": "open", "draft": "false", "stack_read": "true",
			"updated_at": "2026-01-01T00:55:00Z"})
		envelope.Topic = contracts.GithubResourceSubject("acme", "widgets", "pr", "24")
		if _, failures := in.route(ctx, nil, envelope); failures != nil {
			t.Fatalf("%s: route returned the failures %v", step.name, failures)
		}
		if got := journalRowsSince(t, ctx, pool, 0); got != step.want {
			t.Errorf("%s: the journal holds\n%s\nwant\n%s", step.name, got, step.want)
		}
		if i == 0 {
			var lines []map[string]any
			for _, line := range logs() {
				if line["level"] == "WARN" || line["level"] == "ERROR" {
					lines = append(lines, line)
				}
			}
			if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["number"] != float64(24) || lines[0]["action"] != "enqueued" || lines[0]["error"] == nil {
				t.Errorf("an entry whose time GitHub does not answer logged %v, want one WARN that names it", lines)
			}
		}
	}
}

// The intake journals each GitHub event of a window repository in merge_window_events (source
// github) as route takes its envelope, with GitHub's own time and identity where the payload
// carries them: a pull request's push (opened, synchronize; source_id the head), close, reopen,
// draft change, label change and change of base branch at pull_request.updated_at; a queue entry
// and exit at the createdAt of the pull request's newest timeline event of that move, read from
// GitHub as the envelope arrives; an approval and a request for
// changes, each at its review's submitted_at under its review id; a dismissal under its review id
// at the time Dispatch recorded it, since the payload carries no time of the dismissal; and a push
// to the default branch as number 0 under its sha at the payload's pushed_at. An edit that keeps
// the base, a review that only comments and a push of another branch write none. The check runs of
// a required check come from the CI intake (TestTheCIIntakeJournalsTheCheckRunsOfARequiredCheck).
// Each event delivered again writes no second row, and the same event of a repository outside the
// window writes none.
func TestMergeWindowEventsJournalEachGitHubEvent(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if _, err := pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, required_check_apps)
		values ('acme/widgets', 'main', 'base', '{ci-ok,lint,e2e,merge-bot,merge-window,"Legion merge order"}', now(), '{"merge-bot":[15368,5341240]}')`); err != nil {
		t.Fatal(err)
	}
	natsClient := intakeTestClient(t)
	listener, records := openJournalCIStore(t, ctx)
	timelines := map[float64][][2]string{
		7: {{"AddedToMergeQueueEvent", "2026-01-01T00:05:00Z"}, {"RemovedFromMergeQueueEvent", "2026-01-01T00:06:00Z"}, {"AddedToMergeQueueEvent", "2026-01-01T00:07:30Z"}},
		8: {{"AddedToMergeQueueEvent", "2026-01-01T00:07:45Z"}, {"RemovedFromMergeQueueEvent", "2026-01-01T00:08:30Z"}},
	}
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, r *http.Request) {
		variables, ok := decodeGraphQLRequest(t, w, r)
		if !ok {
			return
		}
		typename := map[any]string{"ADDED_TO_MERGE_QUEUE_EVENT": "AddedToMergeQueueEvent", "REMOVED_FROM_MERGE_QUEUE_EVENT": "RemovedFromMergeQueueEvent"}[variables["type"]]
		timeline, held := timelines[variables["number"].(float64)]
		if !held || typename == "" || variables["owner"] != "acme" || variables["repo"] != "widgets" {
			mustEncode(t, w, map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": nil}},
				"errors": []any{map[string]any{"type": "NOT_FOUND", "message": "Could not resolve to a PullRequest."}}})
			return
		}
		nodes := []any{}
		for i := len(timeline) - 1; i >= 0; i-- {
			if timeline[i][0] == typename {
				nodes = append(nodes, map[string]any{"__typename": typename, "createdAt": timeline[i][1]})
				break
			}
		}
		mustEncode(t, w, map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"timelineItems": map[string]any{"nodes": nodes}}}}})
	})
	in := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	in.windowRepos, in.windowCI = []string{"acme/widgets"}, records
	route := func(t *testing.T, fields map[string]any) {
		t.Helper()
		payload, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := in.route(ctx, nil, &contracts.Envelope{Payload: string(payload)}); err != nil {
			t.Fatalf("route %s: %v", payload, err)
		}
	}
	pr := func(number int, action, head, base, state, updatedAt string) map[string]any {
		return map[string]any{"kind": "pr", "action": action, "repo": "acme/widgets", "number": strconv.Itoa(number),
			"head_sha": head, "head_ref": fmt.Sprintf("feature-%d", number), "base_ref": base, "state": state, "draft": "false",
			"stack_read": "true", "updated_at": updatedAt}
	}
	review := func(number int, action, state, id, head, submittedAt string) map[string]any {
		return map[string]any{"kind": "review", "action": action, "repo": "acme/widgets", "number": strconv.Itoa(number),
			"author": "alice", "review_id": id, "state": state, "commit_id": head, "head_sha": head, "submitted_at": submittedAt}
	}
	push := func(ref, after string) map[string]any {
		return map[string]any{"kind": "push", "repo": "acme/widgets", "ref": ref, "before": "base", "after": after, "pushed_at": "2026-01-01T00:16:30Z"}
	}
	settlement := func(number int, head string, runs ...cirecord.CheckRunRef) map[string]any {
		return map[string]any{"kind": "checks", "repo": "acme/widgets", "number": strconv.Itoa(number), "sha": head,
			"check_runs": runs, "generation": 1}
	}
	run := func(number int, head, name string, id uint64, status, conclusion, completedAt string) contracts.CIObservation {
		return contracts.CIObservation{Owner: "acme", Repo: "widgets", Number: strconv.Itoa(number), SHA: head, CheckName: name,
			CheckRunID: id, URL: fmt.Sprintf("https://github.com/acme/widgets/runs/%d", id), Status: status, Conclusion: conclusion, ObservedAt: completedAt}
	}
	headC, headD, headE, headF, headG := sha("c"), sha("d"), sha("e"), sha("f"), sha("9")
	for _, tc := range []struct {
		name  string
		setup []map[string]any
		runs  []contracts.CIObservation
		event map[string]any
		want  []string
	}{
		{name: "a pull request opened", event: pr(1, "opened", "head-1", "main", "open", "2026-01-01T00:01:00Z"),
			want: []string{"acme/widgets #1 push head=head-1 github:head-1 at=2026-01-01T00:01:00Z"}},
		{name: "a push to a pull request", event: pr(2, "synchronize", "head-2", "main", "open", "2026-01-01T00:02:00Z"),
			want: []string{"acme/widgets #2 push head=head-2 github:head-2 at=2026-01-01T00:02:00Z"}},
		{name: "a close", event: pr(3, "closed", "head-3", "main", "closed", "2026-01-01T00:03:00Z"),
			want: []string{"acme/widgets #3 closed head=head-3 github: at=2026-01-01T00:03:00Z"}},
		{name: "a reopen", event: pr(4, "reopened", "head-4", "main", "open", "2026-01-01T00:04:00Z"),
			want: []string{"acme/widgets #4 reopened head=head-4 github: at=2026-01-01T00:04:00Z"}},
		{name: "a return to draft", event: pr(5, "converted_to_draft", "head-5", "main", "open", "2026-01-01T00:05:00Z"),
			want: []string{"acme/widgets #5 convert_to_draft head=head-5 github: at=2026-01-01T00:05:00Z"}},
		{name: "ready for review", event: pr(6, "ready_for_review", "head-6", "main", "open", "2026-01-01T00:06:00Z"),
			want: []string{"acme/widgets #6 ready_for_review head=head-6 github: at=2026-01-01T00:06:00Z"}},
		{name: "a queue entry", event: pr(7, "enqueued", "head-7", "main", "open", "2026-01-01T00:07:00Z"),
			want: []string{"acme/widgets #7 added_to_merge_queue head=head-7 github: at=2026-01-01T00:07:30Z"}},
		{name: "a queue exit", event: pr(8, "dequeued", "head-8", "main", "open", "2026-01-01T00:08:00Z"),
			want: []string{"acme/widgets #8 removed_from_merge_queue head=head-8 github: at=2026-01-01T00:08:30Z"}},
		{name: "a label added", event: pr(9, "labeled", "head-9", "main", "open", "2026-01-01T00:09:00Z"),
			want: []string{"acme/widgets #9 labeled head=head-9 github: at=2026-01-01T00:09:00Z"}},
		{name: "a label removed", event: pr(10, "unlabeled", "head-10", "main", "open", "2026-01-01T00:10:00Z"),
			want: []string{"acme/widgets #10 unlabeled head=head-10 github: at=2026-01-01T00:10:00Z"}},
		{name: "a change of base branch",
			setup: []map[string]any{pr(11, "opened", "head-11", "main", "open", "2026-01-01T00:11:00Z")},
			event: pr(11, "edited", "head-11", "release/1", "open", "2026-01-01T00:12:00Z"),
			want: []string{
				"acme/widgets #11 push head=head-11 github:head-11 at=2026-01-01T00:11:00Z",
				"acme/widgets #11 base_ref_changed head=head-11 github: at=2026-01-01T00:12:00Z",
			}},
		{name: "an edit that keeps the base",
			setup: []map[string]any{pr(12, "opened", "head-12", "main", "open", "2026-01-01T00:12:00Z")},
			event: pr(12, "edited", "head-12", "main", "open", "2026-01-01T00:13:00Z"),
			want:  []string{"acme/widgets #12 push head=head-12 github:head-12 at=2026-01-01T00:12:00Z"}},
		{name: "an approval", event: review(13, "submitted", "approved", "1301", "head-13", "2026-01-01T00:13:30Z"),
			want: []string{"acme/widgets #13 approved head=head-13 github:1301 at=2026-01-01T00:13:30Z"}},
		{name: "a review that asks for changes", event: review(14, "submitted", "changes_requested", "1401", "head-14", "2026-01-01T00:14:00Z"),
			want: []string{"acme/widgets #14 changes_requested head=head-14 github:1401 at=2026-01-01T00:14:00Z"}},
		{name: "a review that only comments", event: review(16, "submitted", "commented", "1601", "head-16", "2026-01-01T00:14:30Z")},
		{name: "a dismissal", event: review(15, "dismissed", "dismissed", "1501", "head-15", "2026-01-01T00:05:00Z"),
			want: []string{"acme/widgets #15 review_dismissed head=head-15 github:1501 at=recorded"}},
		{name: "a push of another branch", event: push("refs/heads/feature", "feature-2")},
		{name: "a push to the default branch", event: push("refs/heads/main", "main-2"),
			want: []string{"acme/widgets #0 main_push head=main-2 github:main-2 at=2026-01-01T00:16:30Z"}},
		{name: "a legacy settlement at the current head",
			setup: []map[string]any{pr(20, "opened", headC, "main", "open", "2026-01-01T00:19:00Z")},
			runs: []contracts.CIObservation{
				run(20, headC, "ci-ok", 901, "completed", "success", "2026-01-01T00:20:00Z"),
				run(20, headC, "lint", 902, "completed", "failure", "2026-01-01T00:21:00Z"),
				run(20, headC, "docs", 903, "completed", "success", "2026-01-01T00:22:00Z"),
				run(20, headC, "e2e", 907, "in_progress", "", "2026-01-01T00:18:00Z"),
				run(20, headC, "merge-bot", 904, "completed", "success", "2026-01-01T00:23:00Z"),
				run(20, headC, "merge-window", 905, "completed", "success", "2026-01-01T00:24:00Z"),
				run(20, headC, "Legion merge order", 906, "completed", "success", "2026-01-01T00:25:00Z"),
			},
			event: settlement(20, headC,
				cirecord.CheckRunRef{Name: "Legion merge order", ID: 906, Conclusion: "success"},
				cirecord.CheckRunRef{Name: "ci-ok", ID: 901, Conclusion: "success"},
				cirecord.CheckRunRef{Name: "docs", ID: 903, Conclusion: "success"},
				cirecord.CheckRunRef{Name: "e2e", ID: 907},
				cirecord.CheckRunRef{Name: "lint", ID: 902, Conclusion: "failure"},
				cirecord.CheckRunRef{Name: "merge-bot", ID: 904, Conclusion: "success"},
				cirecord.CheckRunRef{Name: "merge-window", ID: 905, Conclusion: "success"}),
			want: []string{
				"acme/widgets #20 push head=" + headC + " github:" + headC + " at=2026-01-01T00:19:00Z",
				"acme/widgets #20 check_run head=" + headC + " github:901 at=2026-01-01T00:20:00Z",
				"acme/widgets #20 check_run head=" + headC + " github:902 at=2026-01-01T00:21:00Z",
			}},
		{name: "a legacy settlement at an older head",
			setup: []map[string]any{
				pr(21, "opened", headD, "main", "open", "2026-01-01T00:30:00Z"),
				pr(21, "synchronize", headE, "main", "open", "2026-01-01T00:31:00Z"),
			},
			runs:  []contracts.CIObservation{run(21, headD, "ci-ok", 911, "completed", "success", "2026-01-01T00:32:00Z")},
			event: settlement(21, headD, cirecord.CheckRunRef{Name: "ci-ok", ID: 911, Conclusion: "success"}),
			want: []string{
				"acme/widgets #21 push head=" + headD + " github:" + headD + " at=2026-01-01T00:30:00Z",
				"acme/widgets #21 push head=" + headE + " github:" + headE + " at=2026-01-01T00:31:00Z",
			}},
		{name: "a legacy settlement of a closed pull request",
			setup: []map[string]any{
				pr(22, "opened", headF, "main", "open", "2026-01-01T00:40:00Z"),
				pr(22, "closed", headF, "main", "closed", "2026-01-01T00:41:00Z"),
			},
			runs:  []contracts.CIObservation{run(22, headF, "ci-ok", 921, "completed", "success", "2026-01-01T00:42:00Z")},
			event: settlement(22, headF, cirecord.CheckRunRef{Name: "ci-ok", ID: 921, Conclusion: "success"}),
			want: []string{
				"acme/widgets #22 push head=" + headF + " github:" + headF + " at=2026-01-01T00:40:00Z",
				"acme/widgets #22 closed head=" + headF + " github: at=2026-01-01T00:41:00Z",
			}},
		{name: "a legacy settlement missing from the listener's record",
			setup: []map[string]any{pr(23, "opened", headG, "main", "open", "2026-01-01T00:50:00Z")},
			event: settlement(23, headG, cirecord.CheckRunRef{Name: "ci-ok", ID: 931, Conclusion: "success"}),
			want: []string{
				"acme/widgets #23 push head=" + headG + " github:" + headG + " at=2026-01-01T00:50:00Z",
				"acme/widgets #23 check_run head=" + headG + " github:931 at=recorded",
			}},
		{name: "a legacy settlement of merge-bot from another App the rules take it from",
			setup: []map[string]any{pr(25, "opened", "head-25", "main", "open", "2026-01-01T01:00:00Z")},
			runs:  []contracts.CIObservation{run(25, "head-25", "merge-bot", 941, "completed", "failure", "2026-01-01T01:01:00Z")},
			event: settlement(25, "head-25", cirecord.CheckRunRef{Name: "merge-bot", ID: 941, Conclusion: "failure", AppID: 15368}),
			want: []string{
				"acme/widgets #25 push head=head-25 github:head-25 at=2026-01-01T01:00:00Z",
				"acme/widgets #25 check_run head=head-25 github:941 at=2026-01-01T01:01:00Z",
			}},
		{name: "a legacy settlement of the bot's own merge-bot",
			setup: []map[string]any{pr(26, "opened", "head-26", "main", "open", "2026-01-01T01:10:00Z")},
			runs:  []contracts.CIObservation{run(26, "head-26", "merge-bot", 951, "completed", "failure", "2026-01-01T01:11:00Z")},
			event: settlement(26, "head-26", cirecord.CheckRunRef{Name: "merge-bot", ID: 951, Conclusion: "failure", AppID: 5341240}),
			want:  []string{"acme/widgets #26 push head=head-26 github:head-26 at=2026-01-01T01:10:00Z"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			since := journalLastID(t, ctx, pool)
			for _, fields := range tc.setup {
				route(t, fields)
			}
			for _, observation := range tc.runs {
				if _, err := listener.Record(ctx, observation); err != nil {
					t.Fatalf("record run %d: %v", observation.CheckRunID, err)
				}
			}
			want := strings.Join(tc.want, "\n")
			route(t, tc.event)
			if got := journalRowsSince(t, ctx, pool, since); got != want {
				t.Fatalf("the journal after %s:\n%s\nwant\n%s", tc.name, got, want)
			}
			route(t, tc.event)
			if got := journalRowsSince(t, ctx, pool, since); got != want {
				t.Fatalf("the journal after %s delivered again:\n%s\nwant\n%s", tc.name, got, want)
			}
			other := maps.Clone(tc.event)
			other["repo"] = "other/repo"
			route(t, other)
			if got := journalRowsSince(t, ctx, pool, since); got != want {
				t.Fatalf("the journal after %s of a repository outside the window:\n%s\nwant\n%s", tc.name, got, want)
			}
		})
	}
}

// The CI intake journals the runs of each check a window repository requires at an open pull
// request's current head as it records the window's view of the head (CIWindow.RecordHead,
// journalWindowCheckRuns): the newest run of each such name that concluded, under its run id, at
// the completed_at Dispatch's CI record holds, or at the time recorded where the record holds none.
// A run of a check the repository does not require, a run with no conclusion, the bot's and the
// window's own check by either name, a run at an older head and a run of a closed pull request
// write none, and the same runs delivered again write no second row.
func TestTheCIIntakeJournalsTheCheckRunsOfARequiredCheck(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	window := CIWindow{Repos: []string{"acme/widgets"}}
	required := []string{"ci-ok", "lint", "e2e", "merge-bot", "merge-window", "Legion merge order"}
	open := func(t *testing.T, number int, head string) {
		t.Helper()
		seedWindowLanePull(t, ctx, pool, window.Repos, "acme/widgets", number, head, required...)
	}
	type laneRun struct {
		name                    string
		id                      int64
		conclusion, completedAt string
	}
	headC, headD, headE, headF, headG, headH := sha("c"), sha("d"), sha("e"), sha("f"), sha("9"), sha("8")
	for _, tc := range []struct {
		name   string
		setup  func(t *testing.T)
		head   string
		runs   []laneRun
		want   []string
		appIDs map[int64]int64
	}{
		{name: "runs at the current head", setup: func(t *testing.T) { open(t, 20, headC) }, head: headC,
			runs: []laneRun{
				{"ci-ok", 901, "success", "2026-12-19T05:20:00Z"},
				{"lint", 902, "failure", "2026-12-19T05:21:00Z"},
				{"docs", 903, "success", "2026-12-19T05:22:00Z"},
				{"e2e", 907, "", ""},
				{"merge-bot", 904, "success", "2026-12-19T05:23:00Z"},
				{"merge-window", 905, "success", "2026-12-19T05:24:00Z"},
				{"Legion merge order", 906, "success", "2026-12-19T05:25:00Z"},
			},
			want: []string{
				"acme/widgets #20 check_run head=" + headC + " github:901 at=2026-12-19T05:20:00Z",
				"acme/widgets #20 check_run head=" + headC + " github:902 at=2026-12-19T05:21:00Z",
			}},
		{name: "a run at an older head", setup: func(t *testing.T) { open(t, 21, headD); open(t, 21, headE) }, head: headD,
			runs: []laneRun{{"ci-ok", 911, "success", "2026-12-19T05:32:00Z"}}},
		{name: "a run of a closed pull request", head: headF,
			setup: func(t *testing.T) {
				open(t, 22, headF)
				if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 22, HeadSHA: headF, HeadRef: "feature-22",
					BaseRef: "main", State: "closed"}); err != nil {
					t.Fatal(err)
				}
			},
			runs: []laneRun{{"ci-ok", 921, "success", "2026-12-19T05:42:00Z"}}},
		{name: "a run whose record holds no completed_at", setup: func(t *testing.T) { open(t, 23, headG) }, head: headG,
			runs: []laneRun{{"ci-ok", 931, "success", ""}},
			want: []string{"acme/widgets #23 check_run head=" + headG + " github:931 at=recorded"}},
		{name: "only the other pinned App's merge-bot is journaled",
			setup: func(t *testing.T) { open(t, 25, headH) }, head: headH,
			runs: []laneRun{
				{"merge-bot", 941, "failure", "2026-12-19T05:51:00Z"},
				{"merge-bot", 951, "failure", "2026-12-19T05:52:00Z"},
				{"merge-bot", 961, "success", "2026-12-19T05:53:00Z"},
			},
			appIDs: map[int64]int64{941: 15368, 951: 5341240, 961: 12345},
			want:   []string{"acme/widgets #25 check_run head=" + headH + " github:941 at=2026-12-19T05:51:00Z"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.setup(t)
			if tc.appIDs != nil {
				if _, err := pool.Exec(ctx, `update merge_window_repositories set required_check_apps = '{"merge-bot":[15368,5341240]}' where repo = 'acme/widgets'`); err != nil {
					t.Fatal(err)
				}
			}
			since := journalLastID(t, ctx, pool)
			deliver := func() {
				t.Helper()
				after := windowLanePosition(t, ctx, pool)
				messages := make([]contracts.Envelope, 0, len(tc.runs))
				for i, run := range tc.runs {
					lane := windowLaneRun{repo: "acme/widgets", sha: tc.head, name: run.name, id: run.id, app: 15368, status: "completed", conclusion: run.conclusion}
					if app, ok := tc.appIDs[run.id]; ok {
						lane.app = app
					}
					if run.conclusion == "" {
						lane.status = "in_progress"
					}
					message := windowLaneEnvelope(t, lane, fmt.Sprintf("delivery-%d", after+1+uint64(i)))
					if run.conclusion != "" {
						message = windowLaneCompletedAt(t, message, run.completedAt)
					}
					messages = append(messages, message)
				}
				applyWindowLane(t, ctx, pool, window, "acme/widgets", tc.head, after, messages...)
			}
			want := strings.Join(tc.want, "\n")
			deliver()
			if got := journalRowsSince(t, ctx, pool, since); got != want {
				t.Fatalf("the journal after %s:\n%s\nwant\n%s", tc.name, got, want)
			}
			deliver()
			if got := journalRowsSince(t, ctx, pool, since); got != want {
				t.Fatalf("the journal after %s delivered again:\n%s\nwant\n%s", tc.name, got, want)
			}
		})
	}
}

func windowLaneCompletedAt(t *testing.T, message contracts.Envelope, completedAt string) contracts.Envelope {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(message.Payload), &body); err != nil {
		t.Fatal(err)
	}
	var at any
	if completedAt != "" {
		at = completedAt
	}
	body["check_run"].(map[string]any)["completed_at"] = at
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	message.Payload = string(payload)
	return message
}

// The CI intake journals the newest run of each App of a required check (journalWindowCheckRuns),
// as #11280 journals a settlement's runs by App: GitHub Actions' run of lint, which completes after
// another App's newer run of lint, is journalled beside that run, at its own completed_at, and the
// same run delivered again writes no second row. Mutant: the newest run across Apps alone
// journalled (run 100's row missing; fails).
func TestTheCIIntakeJournalsTheNewestRunOfEachApp(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	window := CIWindow{Repos: []string{"acme/widgets"}}
	head := sha("e")
	seedWindowLanePull(t, ctx, pool, window.Repos, "acme/widgets", 24, head, "lint")
	since := journalLastID(t, ctx, pool)
	deliver := func(run windowLaneRun, completedAt string) {
		t.Helper()
		after := windowLanePosition(t, ctx, pool)
		message := windowLaneEnvelope(t, run, fmt.Sprintf("delivery-%d", after+1))
		if run.conclusion != "" {
			message = windowLaneCompletedAt(t, message, completedAt)
		}
		applyWindowLane(t, ctx, pool, window, "acme/widgets", head, after, message)
	}
	actions := windowLaneRun{repo: "acme/widgets", sha: head, name: "lint", id: 100, app: 15368, status: "in_progress"}
	other := windowLaneRun{repo: "acme/widgets", sha: head, name: "lint", id: 200, app: 5341240, status: "completed", conclusion: "failure"}
	deliver(actions, "")
	deliver(other, "2026-01-01T00:17:00Z")
	want := "acme/widgets #24 check_run head=" + head + " github:200 at=2026-01-01T00:17:00Z"
	if got := journalRowsSince(t, ctx, pool, since); got != want {
		t.Fatalf("before GitHub Actions' run completes:\n%s\nwant\n%s", got, want)
	}
	actions.status, actions.conclusion = "completed", "success"
	deliver(actions, "2026-01-01T00:18:00Z")
	deliver(actions, "2026-01-01T00:18:00Z")
	want += "\nacme/widgets #24 check_run head=" + head + " github:100 at=2026-01-01T00:18:00Z"
	if got := journalRowsSince(t, ctx, pool, since); got != want {
		t.Fatalf("after GitHub Actions' run completes, delivered twice:\n%s\nwant\n%s", got, want)
	}
}

func TestMergeWindowEventsJournalTheOlderRunOfAPinnedApp(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const completedAt = "2026-01-01T00:18:00Z"
	head := sha("e")
	pool, ctx := deliveryTestPool(t)
	if _, err := pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, required_check_apps, read_at)
		values ($1, 'main', 'base', '{lint}', '{"lint":[15368]}', now())`, repo); err != nil {
		t.Fatal(err)
	}
	seedApprovedSeven(t, ctx, pool, head)
	listener, records := openJournalCIStore(t, ctx)
	record := func(run contracts.CIObservation) {
		t.Helper()
		if _, err := listener.Record(ctx, run); err != nil {
			t.Fatalf("record run %d: %v", run.CheckRunID, err)
		}
	}
	journal := func() {
		t.Helper()
		st, found, err := records.Head(ctx, "acme", "widgets", "7", head)
		if err != nil || !found {
			t.Fatalf("read the listener record: found=%t, err=%v", found, err)
		}
		s := cirecord.SummaryOf(st)
		if len(s.CheckRuns) != 1 || s.CheckRuns[0].ID != 200 || len(s.CheckRunsByApp) != 2 {
			t.Fatalf("want run 200 as the primary and both runs by App: %+v", s)
		}
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		p := map[string]string{"kind": "checks", "repo": repo, "number": "7", "sha": head}
		if err := RecordWindowEvents(ctx, pool, nil, []string{repo}, p, fields, "", records); err != nil {
			t.Fatal(err)
		}
	}
	actions := contracts.CIObservation{Owner: "acme", Repo: "widgets", Number: "7", SHA: head, CheckName: "lint",
		CheckRunID: 100, AppID: "15368", Status: "in_progress", ObservedAt: "2026-01-01T00:16:00Z"}
	other := actions
	other.CheckRunID, other.AppID, other.Status, other.Conclusion, other.ObservedAt = 200, "5341240", "completed", "failure", "2026-01-01T00:17:00Z"
	record(actions)
	record(other)
	since := journalLastID(t, ctx, pool)
	journal()
	want := "acme/widgets #7 check_run head=" + head + " github:200 at=2026-01-01T00:17:00Z"
	if got := journalRowsSince(t, ctx, pool, since); got != want {
		t.Fatalf("before the pinned run completes:\n%s\nwant\n%s", got, want)
	}
	actions.Status, actions.Conclusion, actions.ObservedAt = "completed", "success", completedAt
	record(actions)
	journal()
	journal()
	want += "\nacme/widgets #7 check_run head=" + head + " github:100 at=" + completedAt
	if got := journalRowsSince(t, ctx, pool, since); got != want {
		t.Fatalf("after the pinned run completes and the settlement is replayed:\n%s\nwant\n%s", got, want)
	}
}

type slowCIRecords struct {
	CIRecords
	wait func()
}

func (s slowCIRecords) Head(ctx context.Context, owner, repo, number, sha string) (cirecord.State, bool, error) {
	s.wait()
	return s.CIRecords.Head(ctx, owner, repo, number, sha)
}

func TestMergeWindowEventsJournalACheckRunsTimeAfterASlowRead(t *testing.T) {
	t.Parallel()
	const repo, completedAt, bound = "acme/widgets", "2026-01-01T00:17:00Z", 500 * time.Millisecond
	head := sha("f")
	pool, ctx := deliveryTestPool(t)
	if _, err := pool.Exec(ctx, `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{lint}', now())`, repo); err != nil {
		t.Fatal(err)
	}
	seedApprovedSeven(t, ctx, pool, head)
	listener, records := openJournalCIStore(t, ctx)
	if _, err := listener.Record(ctx, contracts.CIObservation{Owner: "acme", Repo: "widgets", Number: "7", SHA: head, CheckName: "lint",
		CheckRunID: 300, Status: "completed", Conclusion: "success", ObservedAt: completedAt}); err != nil {
		t.Fatal(err)
	}
	short := storetest.Reopened(t, &store.Store{Pool: pool}, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = strconv.FormatInt(bound.Milliseconds(), 10)
	}).Pool
	since := journalLastID(t, ctx, pool)
	slow := slowCIRecords{CIRecords: records, wait: func() {
		testwait.Span(t, 3*bound, "the CI read takes longer than the transaction's idle bound")
	}}
	if err := RecordWindowEvents(ctx, short, nil, []string{repo}, map[string]string{"kind": "checks", "repo": repo, "number": "7", "sha": head},
		map[string]json.RawMessage{"check_runs": json.RawMessage(`[{"name":"lint","id":300,"conclusion":"success"}]`)}, "", slow); err != nil {
		t.Fatalf("journal a check run whose record took %s to read: %v", 3*bound, err)
	}
	want := repo + " #7 check_run head=" + head + " github:300 at=" + completedAt
	if got := journalRowsSince(t, ctx, pool, since); got != want {
		t.Fatalf("the journal after a read of %s:\n%s\nwant GitHub's own time:\n%s", 3*bound, got, want)
	}

	fake := clocktest.New(time.Now())
	message, end := fake.WithTimeout(ctx, intakeMessageTimeout)
	defer end()
	var logs lockedBuffer
	runs, err := windowLegacyCheckRuns(message, pool, repo, slowCIRecords{CIRecords: records, wait: func() { fake.Advance(intakeMessageTimeout) }},
		slog.New(slog.NewTextHandler(&logs, nil)), map[string]string{"kind": "checks", "repo": repo, "number": "7", "sha": head},
		map[string]json.RawMessage{"check_runs": json.RawMessage(`[{"name":"lint","id":300,"conclusion":"success"}]`)})
	if err == nil {
		err = applyWindowSourceTx(message, pool, runs, mergewindow.ApprovalCheck{}, windowSource{
			repo:   repo,
			p:      map[string]string{"kind": "checks", "repo": repo, "number": "7", "sha": head},
			fields: map[string]json.RawMessage{"check_runs": json.RawMessage(`[{"name":"lint","id":300,"conclusion":"success"}]`)},
		}, nil)
	}
	if err == nil {
		t.Fatal("the journal of a message whose limit ended while its CI record was read succeeded")
	}
	for _, part := range []string{"journal the merge window's GitHub events", "reached its own limit", "delivery.readWindowCIRecord"} {
		if !strings.Contains(logs.String(), part) {
			t.Errorf("a message whose limit ended while its CI record was read logged %q, want it to hold %q", logs.String(), part)
		}
	}
}

func TestMergeWindowEventsJournalHoldsNoRowOfAMalformedEvent(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	in := &Intake{pool: pool, attributor: NewAttributor(), windowRepos: []string{"acme/widgets"}, heldDurable: heldDurable{tuning: tuningFor(t)}}
	if handled, failures := in.route(ctx, nil, &contracts.Envelope{Payload: `{"kind":"review","action":"submitted","repo":"acme/widgets","number":"7","state":"approved","author":"alice","head_sha":"h1","submitted_at":"2026-01-01T00:00:00Z"}`}); !errors.Is(joined(failures), errWindowMalformed) || handled {
		t.Fatalf("route of an approval the journal cannot record = %t, %v; want not handled and malformed", handled, failures)
	}
	if gaps := windowGapsRecorded(t, ctx, pool); gaps != 0 {
		t.Fatalf("%d gaps recorded before settling the malformed approval, want none", gaps)
	}
	if got := journalRowsSince(t, ctx, pool, 0); got != "" {
		t.Fatalf("the journal after an approval with no review id:\n%s\nwant no row", got)
	}
}

func openJournalCIStore(t *testing.T, ctx context.Context) (*cirecordtest.Store, *cirecord.Reader) {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	listener, err := cirecordtest.Open(ctx, envoybustest.Fixture(conn), logging.New("listener"), cirecordtest.WithReplicas(1), cirecordtest.WithTTL(time.Hour), cirecordtest.WithClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	if err != nil {
		t.Fatalf("open the listener's CI store: %v", err)
	}
	t.Cleanup(listener.StopWatch)
	if err := listener.WaitForCacheReady(testnats.Context(t)); err != nil {
		t.Fatalf("the listener's CI cache is not ready: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	records, err := cirecord.OpenReader(ctx, conn, js)
	if err != nil {
		t.Fatalf("open a reader of the CI record bucket: %v", err)
	}
	return listener, records
}

func journalLastID(t *testing.T, ctx context.Context, pool *store.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(ctx, `select coalesce(max(id), 0) from merge_window_events`).Scan(&id); err != nil {
		t.Fatalf("read the journal's last id: %v", err)
	}
	return id
}

func journalRowsSince(t *testing.T, ctx context.Context, pool *store.Pool, since int64) string {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select repo || ' #' || number || ' ' || kind || ' head=' || head || ' ' || source || ':' || source_id || ' at='
			|| case when event_at = recorded_at then 'recorded'
				else to_char(event_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') end
		from merge_window_events where id > $1 order by id`, since)
	if err != nil {
		t.Fatalf("read the journal: %v", err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("read the journal: %v", err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the journal: %v", err)
	}
	return strings.Join(lines, "\n")
}
