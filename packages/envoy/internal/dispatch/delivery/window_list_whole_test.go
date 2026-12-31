package delivery

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const windowListAsBefore = "testdata/window_list_as_before.txt"

var storedTime = regexp.MustCompile(`"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d[^"]*"`)

func windowRowsOf(t *testing.T, r *WindowReconcile) string {
	t.Helper()
	var lines []string
	for _, table := range []string{"merge_window_repositories", "merge_window_reconcile_attempts", "pull_request_heads", "pull_request_window_facts",
		"pull_request_reviews", "merge_window_repairs", "merge_window_code_owners", "merge_window_mergeable_attempts", "pull_request_window_files"} {
		rows, err := r.pool.Query(t.Context(), `select jsonb_strip_nulls(to_jsonb(r))::text from `+table+` r`)
		if err != nil {
			t.Fatal(err)
		}
		var found []string
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				t.Fatal(err)
			}
			found = append(found, table+" "+storedTime.ReplaceAllString(row, `"t"`))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		slices.Sort(found)
		lines = append(lines, found...)
	}
	return strings.Join(lines, "\n")
}

func windowReadyLine(t *testing.T, r *WindowReconcile) string {
	t.Helper()
	read, err := ReadWindow(t.Context(), r.pool, callsRepo)
	if err != nil || read.Repository == nil {
		t.Fatalf("read the window: %+v, %v", read.Repository, err)
	}
	var line strings.Builder
	reviews := windowReviewsOf(read)
	for _, p := range read.PullRequests {
		ready := mergewindow.Ready(reviews(windowPullRequest(p), p), read.Repository.RequiredChecks, read.ApprovalCheck)
		fmt.Fprintf(&line, " #%d=%t/%s/%s", p.Head.Number, ready.Ready, ready.Fact, ready.Unread)
	}
	return line.String()
}

func shortHash(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text)))[:12] }

// TestAListUpToTheBoundIsReadAsBefore compares an hour of a repository with as many open pull requests as
// one pass reads whole with testdata/window_list_as_before.txt. That is this test's transcript at the
// commit before lists were read in parts: each query with its variables, and after each pass its REST
// reads, its rows and each pull request's readiness. Only totalCount is new in a query.
func TestAListUpToTheBoundIsReadAsBefore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const open = 5
	w := newCountedWindow(t, open)
	r, fake := w.r, w.fake
	clock := r.clock.(censusPacingClock).Fake
	r.WithEventFeed(caughtUpFeed()).WithEveryPullRequest([]string{callsRepo})
	r.list.whole = open
	r.ci.(*windowTestCI).set(cievents.Head{}, true, nil)
	in := &Intake{pool: r.pool, github: r.github, attributor: NewAttributor(), windowRepos: []string{callsRepo}, heldDurable: heldDurable{tuning: tuningFor(t)}}

	var transcript, details []string
	line := func(format string, args ...any) { transcript = append(transcript, fmt.Sprintf(format, args...)) }
	fake.mu.Lock()
	fake.pulls, fake.perPage = w.pulls, 2
	fake.asked = func(query string, variables map[string]any) {
		said, err := json.Marshal(variables)
		if err != nil {
			t.Error(err)
		}
		line("  asks %s %s", shortHash(strings.Replace(query, "{totalCount ", "{", 1)), said)
	}
	fake.mu.Unlock()

	route := func(envelope *contracts.Envelope) {
		t.Helper()
		if _, err := in.route(ctx, nil, envelope); err != nil {
			t.Fatalf("route %s: %v", envelope.SourceEventID, err)
		}
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := r.pool.Exec(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`delete from pull_request_heads where number = 7`)
	approve := func(number int) {
		t.Helper()
		head := fmt.Sprintf("head-%d", number)
		approved := windowTestPull(number, "main")["latestOpinionatedReviews"]
		fake.mu.Lock()
		for _, pull := range fake.pulls {
			if pull["number"] == number {
				pull["latestOpinionatedReviews"] = approved
				fake.direct[number] = pull
			}
		}
		fake.mu.Unlock()
		route(windowBodyEnvelope(t, "review-"+head, fmt.Sprintf("pr.%d.review", number), "pull_request_review",
			windowReviewBody(number, int64(number), "alice", "approved", head, head, "2026-01-01T00:00:00Z")))
	}
	mergeable := func(answer string) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		for _, pull := range fake.pulls {
			pull["mergeable"] = answer
		}
	}
	rest := map[string]int{}
	step := func(name string, change func()) {
		t.Helper()
		line("%s", name)
		if change != nil {
			change()
		}
		clock.Advance(time.Minute)
		repairErr, refreshErr := r.Repair(ctx), r.Refresh(ctx)
		rows := windowRowsOf(t, r)
		var readWhole bool
		if err := r.pool.QueryRow(ctx, `select read_at = complete_read_at from merge_window_repositories where repo = $1`, callsRepo).Scan(&readWhole); err != nil {
			t.Fatal(err)
		}
		fake.mu.Lock()
		var reads []string
		for key, count := range fake.restRead {
			if count > rest[key] {
				reads = append(reads, fmt.Sprintf("%s x%d", key, count-rest[key]))
				rest[key] = count
			}
		}
		fake.mu.Unlock()
		slices.Sort(reads)
		line("  repair failed=%t refresh failed=%t rest=%v read_at is the complete read's=%t", repairErr != nil, refreshErr != nil, reads, readWhole)
		line("  rows %s", shortHash(rows))
		line("  ready%s", windowReadyLine(t, r))
		details = append(details, name+"\n"+rows)
	}

	step("a quiet pass", nil)
	step("a push whose event was lost", func() {
		fake.mu.Lock()
		fake.base = "base-2"
		fake.mu.Unlock()
		mergeable("UNKNOWN")
	})
	step("GitHub has computed the conflicts", func() { mergeable("MERGEABLE") })
	step("an approval in a repair pass", func() { approve(3) })
	step("a push", func() {
		fake.mu.Lock()
		fake.base = "base-3"
		fake.mu.Unlock()
		route(windowBodyEnvelope(t, "push-3", "push.branch.main", "push", windowPushBody("base-2", "base-3", ".github/CODEOWNERS")))
	})
	step("a gap, and an approval in the pass after it", func() {
		if err := recordWindowGap(ctx, r.pool, callsRepo, "a test"); err != nil {
			t.Fatal(err)
		}
		approve(5)
	})
	step("a new head", func() {
		fake.mu.Lock()
		moved := windowTestPullAt(4, "main", "head-4b")
		moved["mergeable"], moved["commits"] = "MERGEABLE", approvalCheckAnswer("head-4b")
		moved["changedFiles"], moved["additions"], moved["deletions"], moved["files"] = 1, 1, 0, w.pulls[3]["files"]
		fake.pulls[3], fake.direct[4] = moved, moved
		fake.rest[4]["head"] = map[string]any{"sha": "head-4b", "ref": "branch-4"}
		fake.mu.Unlock()
		route(windowBodyEnvelope(t, "synchronize-4", "pr.4", "pull_request", windowPullRequestBody("synchronize", 4, "head-4b", "2026-12-31T12:00:00Z", 1, 1, 0)))
	})
	step("the hourly read, after a pull request closed and one opened with no event", func() {
		opened := windowTestPull(6, "main")
		opened["mergeable"], opened["commits"] = "MERGEABLE", approvalCheckAnswer("head-6")
		opened["changedFiles"], opened["additions"], opened["deletions"], opened["files"] = 1, 1, 0, w.pulls[3]["files"]
		fake.mu.Lock()
		closed := fake.pulls[0]
		closed["state"] = "CLOSED"
		fake.direct[1], fake.direct[6] = closed, opened
		fake.rest[1]["state"] = "closed"
		fake.rest[6] = windowRESTPullAt(6, "a change", "main", "head-6")
		fake.pulls = append(slices.Clone(fake.pulls[1:]), opened)
		fake.mu.Unlock()
		exec(`update merge_window_repositories set complete_read_at = complete_read_at - interval '61 minutes'`)
	})
	step("a pass that ends in its list", func() {
		if err := recordWindowGap(ctx, r.pool, "", "a second test"); err != nil {
			t.Fatal(err)
		}
		pages := 0
		fake.mu.Lock()
		fake.beforeList = func() {
			if pages++; pages == 2 {
				clock.Advance(windowPassTimeout)
			}
		}
		fake.mu.Unlock()
	})
	step("the pass after it", func() {
		fake.mu.Lock()
		fake.beforeList = nil
		fake.mu.Unlock()
	})
	step("a process start", func() {
		var now time.Time
		if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		r.WithMergeableReadSince(now, r.mergeableLiveWindow)
	})
	step("a quiet pass after the start", nil)

	got := strings.Join(transcript, "\n") + "\n"
	want, err := os.ReadFile(windowListAsBefore)
	if err != nil {
		t.Error(err)
	}
	if got == string(want) {
		return
	}
	wanted := strings.Split(string(want), "\n")
	for i, said := range strings.Split(got, "\n") {
		if i >= len(wanted) || said != wanted[i] {
			t.Errorf("line %d of the transcript is %q, not as before", i+1, said)
			break
		}
	}
	t.Logf("the transcript:\n%s", got)
	t.Logf("the rows:\n%s", strings.Join(details, "\n\n"))
}
