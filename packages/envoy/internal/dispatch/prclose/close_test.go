package prclose

import (
	"fmt"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

func TestTheReconcileClosesPullRequestsOfDoneAndBacklogIssues(t *testing.T) {
	t.Parallel()
	const (
		done    = "done"
		backlog = "backlog"
		working = "in_progress"
		old     = 8 * 24 * time.Hour
	)
	ancestorWorking := func(r *rulesRig, key string) { r.observe(key, legion.FieldPhase, "implementing") }
	for _, tc := range []struct {
		name, status              string
		entryAge                  time.Duration
		unrecorded                bool
		priority                  string
		parentStatus              string
		ancestorProject           string
		issueSetup, ancestorSetup func(*rulesRig, string)
		storedAge, githubAge      time.Duration
		claim, sessionState       string
		envoyUnset, fork          bool
		closes                    bool
	}{
		{name: "done closes at the next pass", status: done, entryAge: time.Minute, priority: "own", closes: true},
		{name: "backlog 59 minutes stays", status: backlog, entryAge: 59 * time.Minute},
		{name: "backlog 61 minutes closes", status: backlog, entryAge: 61 * time.Minute, closes: true},
		{name: "backlog with no recorded entry closes", status: backlog, unrecorded: true, closes: true},
		{name: "done with no recorded entry closes", status: done, unrecorded: true, closes: true},
		{name: "done issue without a priority closes", status: done, closes: true},
		{name: "done parent with an in_progress issue stays", status: working, parentStatus: done},
		{name: "backlog parent with an in_progress issue stays", status: working, parentStatus: backlog},
		{name: "backlog issue whose Legion phase is implementing stays", status: backlog, entryAge: 61 * time.Minute, issueSetup: ancestorWorking},
		{name: "done issue whose Legion phase is done closes", status: done, issueSetup: func(r *rulesRig, key string) { r.observe(key, legion.FieldPhase, "done") }, closes: true},
		{name: "backlog issue of a project with no daemon closes", status: backlog, entryAge: 61 * time.Minute, closes: true},
		{name: "idle priority 8 days, no tree, no claim closes", status: working, priority: "own", storedAge: old + 24*time.Hour, githubAge: old, closes: true},
		{name: "idle priority 6 days stays", status: working, priority: "own", storedAge: 6 * 24 * time.Hour},
		{name: "stored change 8 days old, GitHub's 2 days old stays", status: working, priority: "own", storedAge: old, githubAge: 2 * 24 * time.Hour},
		{name: "inherited priority closes", status: working, priority: "inherited", parentStatus: working, storedAge: old, closes: true},
		{name: "no priority stays", status: working, storedAge: old},
		{name: "gone priority stays", status: working, priority: "gone", storedAge: old},
		{name: "issue Recorded in implementing stays", status: working, priority: "own", storedAge: old, issueSetup: ancestorWorking},
		{name: "legion ancestor Recorded in implementing stays", status: working, priority: "own", storedAge: old, ancestorSetup: ancestorWorking},
		{name: "legion ancestor in the waiting line stays", status: working, priority: "own", storedAge: old, ancestorSetup: waiting},
		{name: "legion ancestor blocked stays", status: working, priority: "own", storedAge: old, ancestorSetup: func(r *rulesRig, key string) {
			r.admission(key, legion.Admission{Blocked: []legion.BlockedIssue{{Issue: key}}})
		}},
		{name: "issue in the waiting line stays", status: working, priority: "own", storedAge: old, issueSetup: waiting},
		{name: "legion ancestor Recorded done closes", status: working, priority: "own", storedAge: old, closes: true, ancestorSetup: func(r *rulesRig, key string) { r.observe(key, legion.FieldPhase, "done") }},
		{name: "legion ancestor in another project read under its own project stays", status: working, priority: "own", storedAge: old, ancestorProject: "OTHER", ancestorSetup: ancestorWorking},
		{name: "live session claim stays", status: working, priority: "own", storedAge: old, claim: "session", sessionState: envoy.StateLive},
		{name: "unresponsive session claim stays", status: working, priority: "own", storedAge: old, claim: "session", sessionState: envoy.StateUnresponsive},
		{name: "gone session claim closes", status: working, priority: "own", storedAge: old, claim: "session", sessionState: envoy.StateGone, closes: true},
		{name: "person's claim closes", status: working, priority: "own", storedAge: old, claim: "user", closes: true},
		{name: "Envoy unset closes nothing under R2", status: working, priority: "own", storedAge: old, envoyUnset: true},
		{name: "Envoy unavailable closes nothing under R2", status: working, priority: "own", storedAge: old, claim: "session", sessionState: "unavailable"},
		{name: "fork head stays", status: done, fork: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRulesRig(t)
			var parent *string
			if tc.parentStatus != "" || tc.ancestorSetup != nil {
				project := tc.ancestorProject
				if project == "" {
					project = "ACME"
				}
				status := tc.parentStatus
				if status == "" {
					status = working
				}
				var labels []string
				if tc.ancestorSetup != nil {
					labels = []string{"legion"}
				}
				key := r.issue(project, 99, nil, labels)
				r.move(key, status, r.now.Add(-2*time.Hour), true)
				parent = &key
				if tc.ancestorSetup != nil {
					tc.ancestorSetup(r, key)
				}
			}
			key := r.issue("ACME", 1, parent, nil)
			r.move(key, tc.status, r.now.Add(-tc.entryAge), !tc.unrecorded)
			if tc.name == "backlog 61 minutes closes" {
				// An edit that keeps the issue in backlog does not restart the hour.
				r.move(key, backlog, r.now.Add(-time.Minute), true)
			}
			switch tc.priority {
			case "own", "gone":
				r.priority(key, tc.priority == "gone")
			case "inherited":
				r.priority(*parent, false)
			}
			if tc.issueSetup != nil {
				tc.issueSetup(r, key)
			}
			if tc.claim != "" {
				r.claim(key, model.Actor{Kind: tc.claim, ID: "holder"})
			}
			if tc.envoyUnset {
				r.envoy = nil
			} else if tc.sessionState != "" {
				r.envoy = registry(t, tc.sessionState)
			}
			githubAge := tc.githubAge
			if githubAge == 0 {
				githubAge = tc.storedAge
			}
			head := testRepo
			if tc.fork {
				head = "contributor/widgets"
			}
			r.pull(1, key, r.now.Add(-tc.storedAge), r.now.Add(-githubAge), head)
			var later string
			if tc.sessionState == "unavailable" {
				later = r.issue("ACME", 2, nil, nil)
				r.priority(later, false)
				older := r.now.Add(-old - time.Hour)
				r.pull(2, later, older, older, testRepo)
			}
			r.pass()
			r.assertPull(1, key, tc.closes)
			if later != "" {
				r.assertPull(2, later, false)
			}
		})
	}

	t.Run("first sweep closes 5 a pass until every candidate is closed", func(t *testing.T) {
		t.Parallel()
		r := newRulesRig(t)
		for n := 1; n <= 12; n++ {
			key := r.issue("ACME", n, nil, nil)
			age := time.Duration(n) * time.Minute
			status, updated := done, r.now
			if n > 9 {
				status, updated = working, r.now.Add(-old-age)
				r.priority(key, false)
			} else if n > 5 {
				status, age = backlog, age+time.Hour
			}
			r.move(key, status, r.now.Add(-age), true)
			r.pull(n, key, updated, updated, testRepo)
		}
		for _, want := range [][]int{{1, 2, 3, 4, 5}, {6, 7, 8, 9, 10}, {11, 12}} {
			before := len(r.github.patches())
			r.pass()
			if got := r.github.patches()[before:]; !slices.Equal(got, want) {
				t.Fatalf("PATCH order this pass = %v, want %v", got, want)
			}
		}
		for n := 1; n <= 12; n++ {
			r.assertPull(n, fmt.Sprintf("ACME-%d", n), true)
		}
	})

	t.Run("a done move during the sweep closes at the next pass", func(t *testing.T) {
		t.Parallel()
		r := newRulesRig(t)
		for n := 1; n <= 11; n++ {
			key := r.issue("ACME", n, nil, nil)
			status := done
			if n == 11 {
				status = working
			}
			r.move(key, status, r.now.Add(-time.Duration(n)*time.Minute), true)
			r.pull(n, key, r.now, r.now, testRepo)
		}
		r.pass()
		r.assertPull(11, "ACME-11", false)
		r.move("ACME-11", done, r.now, true)
		r.now = r.now.Add(5 * time.Minute)
		r.pass()
		if got := r.github.patches(); !slices.Equal(got, []int{1, 2, 3, 4, 5, 11, 6, 7, 8, 9}) {
			t.Fatalf("PATCH order over both passes = %v", got)
		}
		r.assertPull(11, "ACME-11", true)
	})

	t.Run("reopened pull request of a backlog issue is not taken by R2", func(t *testing.T) {
		t.Parallel()
		r := newRulesRig(t)
		key := r.issue("ACME", 1, nil, nil)
		r.move(key, backlog, r.now.Add(-61*time.Minute), true)
		r.priority(key, false)
		r.pull(1, key, r.now, r.now, testRepo)
		r.pass()
		r.assertPull(1, key, true)
		r.now = r.now.Add(old)
		r.pull(1, key, r.now.Add(-old+time.Minute), r.now.Add(-old+time.Minute), testRepo)
		r.pass()
		r.assertPull(1, key, true) // Still just the first pass's writes and event.
	})
}

func waiting(r *rulesRig, key string) { r.admission(key, legion.Admission{Waiting: []string{key}}) }

func TestAnIdleCloseRecoversTheCommentBeforeJudgingTheUpdatedHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                         string
		found, changed, reattributed bool
	}{
		{name: "the lost comment explains the update", found: true},
		{name: "a later update keeps the pull request open despite the comment", found: true, changed: true},
		{name: "no marker and a new update discard the attempt", changed: true},
		{name: "no marker and a different attributed issue discard the attempt", reattributed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRulesRig(t)
			key := r.issue("ACME", 1, nil, nil)
			r.priority(key, false)
			commentedAt := r.now.Add(-5 * time.Minute)
			updatedAt := commentedAt
			if tc.changed {
				updatedAt = r.now
			}
			r.pull(1, key, updatedAt, updatedAt, testRepo)
			if tc.reattributed {
				other := r.issue("ACME", 2, nil, nil)
				r.github.mu.Lock()
				pull := r.github.pulls[1]
				pull.key = other
				r.github.pulls[1] = pull
				r.github.mu.Unlock()
			}
			var id int64
			must(t, r.pool.QueryRow(r.ctx, `
				insert into pull_request_closes (repo, number, issue_key, rule, idle_since, entered_at, attempted_at)
				values ($1, 1, $2, 'idle', $3, $3, $4) returning id`,
				testRepo, key, r.now.Add(-8*24*time.Hour), commentedAt.Add(-time.Second)).Scan(&id))
			const commentID = 23
			if tc.found {
				r.github.mu.Lock()
				r.github.comments = map[int][]githubapp.IssueComment{1: {{
					ID: commentID, Body: fmt.Sprintf("Closed by Dispatch.\n\n<!-- dispatch-close: %d -->", id),
					CreatedAt: commentedAt, HTMLURL: "https://github.com/acme/widgets/pull/1#issuecomment-23",
				}}}
				r.github.mu.Unlock()
			}

			r.pass()
			r.pass() // A completed, discarded or superseded attempt does not probe the marker again.

			var headReads, markerReads, posts, patches int
			for _, req := range r.github.requests() {
				switch {
				case req.path == pullPath(1) && req.method == http.MethodGet:
					headReads++
				case req.path == commentsPath(1) && req.method == http.MethodGet:
					markerReads++
				case req.path == commentsPath(1) && req.method == http.MethodPost:
					posts++
				case req.path == pullPath(1) && req.method == http.MethodPatch:
					patches++
				}
			}
			wantClosed := 0
			if tc.found && !tc.changed {
				wantClosed = 1
			}
			if headReads != 1 || markerReads != 1 || posts != 0 || patches != wantClosed {
				t.Errorf("head reads = %d, marker reads = %d, POSTs = %d, PATCHes = %d; want 1, 1, 0, %d",
					headReads, markerReads, posts, patches, wantClosed)
			}
			var attempts, recovered, closed, closeEvents int
			must(t, r.pool.QueryRow(r.ctx, `
				select count(*), count(*) filter (where comment_id = $2 and commented_at = $3), count(closed_at)
				from pull_request_closes where id = $1`, id, commentID, commentedAt).Scan(&attempts, &recovered, &closed))
			must(t, r.pool.QueryRow(r.ctx, `
				select count(*) from events where issue_key = $1 and type = 'issue.pull_request_closed'`, key).Scan(&closeEvents))
			wantAttempt := 0
			if tc.found {
				wantAttempt = 1
			}
			if attempts != wantAttempt || recovered != wantAttempt || closed != wantClosed || closeEvents != wantClosed {
				t.Errorf("attempts = %d, recovered comments = %d, closes = %d, close events = %d; want %d, %d, %d, %d",
					attempts, recovered, closed, closeEvents, wantAttempt, wantAttempt, wantClosed, wantClosed)
			}
		})
	}
}
