package prclose

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	implementing := func(r *rulesRig, key string) { r.observe(key, legion.FieldPhase, "implementing") }
	open := serialCloseRigs(t)
	for i, tc := range []struct {
		name, status                   string
		entryAge                       time.Duration
		unrecorded, editedInBacklog    bool
		priority                       string
		parentStatus                   string
		ancestorProject, ancestorLabel string
		issueSetup, ancestorSetup      func(*rulesRig, string)
		storedAge, githubAge           time.Duration
		claim, sessionState            string
		envoyUnset, fork               bool
		closes                         bool
	}{
		{name: "done closes at the next pass", status: done, entryAge: time.Minute, priority: "own", closes: true},
		{name: "backlog 59 minutes stays", status: backlog, entryAge: 59 * time.Minute},
		{name: "backlog 61 minutes closes", status: backlog, entryAge: 61 * time.Minute, editedInBacklog: true, closes: true},
		{name: "backlog with no recorded entry closes", status: backlog, entryAge: 61 * time.Minute, unrecorded: true, closes: true},
		{name: "backlog with no recorded entry and updated_at 30 minutes old stays", status: backlog, entryAge: 30 * time.Minute, unrecorded: true},
		{name: "done with no recorded entry closes", status: done, unrecorded: true, closes: true},
		{name: "done issue without a priority closes", status: done, closes: true},
		{name: "done parent with an in_progress issue stays", status: working, parentStatus: done},
		{name: "backlog parent with an in_progress issue stays", status: working, parentStatus: backlog},
		{name: "backlog issue whose Legion phase is implementing stays", status: backlog, entryAge: 61 * time.Minute, issueSetup: implementing},
		{name: "done issue whose Legion phase is done closes", status: done, issueSetup: func(r *rulesRig, key string) { r.observe(key, legion.FieldPhase, "done") }, closes: true},
		{name: "backlog issue of a project with no daemon closes", status: backlog, entryAge: 61 * time.Minute, closes: true},
		{name: "idle priority 8 days, no tree, no claim closes", status: working, priority: "own", storedAge: old + 24*time.Hour, githubAge: old, closes: true},
		{name: "idle priority 6 days stays", status: working, priority: "own", storedAge: 6 * 24 * time.Hour},
		{name: "stored change 8 days old, GitHub's 2 days old stays", status: working, priority: "own", storedAge: old, githubAge: 2 * 24 * time.Hour},
		{name: "inherited priority closes", status: working, priority: "inherited", parentStatus: working, storedAge: old, closes: true},
		{name: "no priority stays", status: working, storedAge: old},
		{name: "gone priority stays", status: working, priority: "gone", storedAge: old},
		{name: "issue Recorded in implementing stays", status: working, priority: "own", storedAge: old, issueSetup: implementing},
		{name: "legion ancestor Recorded in implementing stays", status: working, priority: "own", storedAge: old, ancestorSetup: implementing},
		{name: "legion ancestor labelled Legion in implementing stays", status: working, priority: "own", storedAge: old, ancestorLabel: "Legion", ancestorSetup: implementing},
		{name: "legion ancestor in the waiting line stays", status: working, priority: "own", storedAge: old, ancestorSetup: waiting},
		{name: "legion ancestor blocked stays", status: working, priority: "own", storedAge: old, ancestorSetup: func(r *rulesRig, key string) {
			r.admission(key, legion.Admission{Blocked: []legion.BlockedIssue{{Issue: key}}})
		}},
		{name: "issue in the waiting line stays", status: working, priority: "own", storedAge: old, issueSetup: waiting},
		{name: "legion ancestor Recorded done closes", status: working, priority: "own", storedAge: old, closes: true, ancestorSetup: func(r *rulesRig, key string) { r.observe(key, legion.FieldPhase, "done") }},
		{name: "legion ancestor in another project read under its own project stays", status: working, priority: "own", storedAge: old, ancestorProject: "OTHER", ancestorSetup: implementing},
		{name: "live session claim stays", status: working, priority: "own", storedAge: old, claim: "session", sessionState: envoy.StateLive},
		{name: "unresponsive session claim stays", status: working, priority: "own", storedAge: old, claim: "session", sessionState: envoy.StateUnresponsive},
		{name: "gone session claim closes", status: working, priority: "own", storedAge: old, claim: "session", sessionState: envoy.StateGone, closes: true},
		{name: "person's claim closes", status: working, priority: "own", storedAge: old, claim: "user", closes: true},
		{name: "Envoy unset closes nothing under R2", status: working, priority: "own", storedAge: old, envoyUnset: true},
		{name: "Envoy unavailable closes nothing under R2", status: working, priority: "own", storedAge: old, claim: "session", sessionState: "unavailable"},
		{name: "fork head stays", status: done, fork: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := open(t)
			suffix := fmt.Sprintf("%c%c", 'A'+i/26, 'A'+i%26)
			project := "ACME" + suffix
			pr := 2*i + 1
			var parent *string
			if tc.parentStatus != "" || tc.ancestorSetup != nil {
				parentProject := project
				if tc.ancestorProject != "" {
					parentProject = tc.ancestorProject + suffix
				}
				status := tc.parentStatus
				if status == "" {
					status = working
				}
				var labels []string
				if tc.ancestorSetup != nil {
					label := tc.ancestorLabel
					if label == "" {
						label = legion.Label
					}
					labels = []string{label}
				}
				key := r.issue(parentProject, 99, nil, labels)
				r.move(key, status, r.now.Add(-2*time.Hour), true)
				parent = &key
				if tc.ancestorSetup != nil {
					tc.ancestorSetup(r, key)
				}
			}
			key := r.issue(project, 1, parent, nil)
			if !tc.unrecorded {
				r.move(key, tc.status, r.now.Add(-tc.entryAge), true)
			}
			if tc.editedInBacklog {
				r.move(key, backlog, r.now.Add(-time.Minute), true)
			}
			var priorityIssue string
			switch tc.priority {
			case "own", "gone":
				priorityIssue = key
			case "inherited":
				priorityIssue = *parent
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
			r.pull(pr, key, r.now.Add(-tc.storedAge), r.now.Add(-githubAge), head)
			if tc.unrecorded {
				r.move(key, tc.status, r.now.Add(-tc.entryAge), false)
			}
			var later string
			if tc.sessionState == "unavailable" {
				later = r.issue(project, 2, nil, nil)
				older := r.now.Add(-old - time.Hour)
				r.pull(pr+1, later, older, older, testRepo)
			}
			if priorityIssue != "" || later != "" {
				r.seedCasePriority("ship-widgets-"+strings.ToLower(project), tc.priority == "gone", priorityIssue, later)
			}
			r.pass()
			r.assertPull(pr, key, tc.closes)
			if later != "" {
				r.assertPull(pr+1, later, false)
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
		r.assertPull(1, key, true)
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
				insert into pull_request_closes (repo, number, issue_key, rule, status, idle_since, entered_at, attempted_at)
				values ($1, 1, $2, 'idle', 'todo', $3, $3, $4) returning id`,
				testRepo, key, r.now.Add(-8*24*time.Hour), commentedAt.Add(-time.Second)).Scan(&id))
			const commentID = 23
			if tc.found {
				r.github.mu.Lock()
				r.github.comments[1] = []rulesComment{appComment(githubapp.IssueComment{
					ID: commentID, Body: fmt.Sprintf("Closed by Dispatch.\n\n<!-- dispatch-close: %d -->", id),
					CreatedAt: commentedAt, HTMLURL: "https://github.com/acme/widgets/pull/1#issuecomment-23",
				})}
				r.github.mu.Unlock()
			}

			r.pass()
			r.pass()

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

func TestACloseHappensOncePerEntryAndAfterAFreshRead(t *testing.T) {
	t.Parallel()

	open := serialDoneCases(t)
	for _, state := range []string{"closed", "merged"} {
		t.Run("GitHub reads it "+state+": nothing is written", func(t *testing.T) {
			r, pr, key := open(t)
			r.github.amendPull(pr, func(p *rulesPull) {
				p.state, p.updated = state, p.updated.Add(time.Minute)
			})
			r.pass()
			r.assertPullMethods(pr, http.MethodGet)
			r.assertCloseCounts(pr, key, 0, 0, 0)
			var stored string
			must(t, r.pool.QueryRow(r.ctx, `select state from pull_request_heads where repo = $1 and number = $2`, testRepo, pr).Scan(&stored))
			if stored != state {
				t.Errorf("fresh head state = %q, want %q", stored, state)
			}
		})
	}

	for _, tc := range []struct {
		name         string
		makeReadOnly func(*rulesPull)
	}{
		{"a locked pull request waits", func(p *rulesPull) { p.locked = true }},
		{"a pull request of an archived repository waits", func(p *rulesPull) { p.baseArchived = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, pr, key := open(t)
			r.github.amendPull(pr, tc.makeReadOnly)
			r.pass()
			r.assertGitHubState(pr, "open")
			r.assertPullMethods(pr, http.MethodGet)
			r.assertCloseCounts(pr, key, 1, 0, 0)
			r.github.amendPull(pr, func(p *rulesPull) { p.locked, p.baseArchived = false, false })
			r.pass()
			r.assertGitHubState(pr, "closed")
			r.assertCloseCounts(pr, key, 1, 1, 1)
		})
	}

	t.Run("more locked or archived pull requests with newer entries than the read bound do not stop an older close", func(t *testing.T) {
		t.Parallel()
		r := doneReadWindow.open(t)
		const newer = freshReadsPerPass + 1
		for n := 1; n <= newer; n++ {
			r.github.amendPull(n, func(p *rulesPull) {
				p.locked, p.baseArchived = n%2 == 0, n%2 != 0
			})
		}
		older := newer + 1
		key := r.seedClose(older, "done", doneReadWindow.seededAt.Add(-time.Hour))
		r.pass()
		r.assertPullMethods(older)

		before := len(r.github.requests())
		r.pass()
		var readPaths []string
		for _, req := range r.github.requests()[before:] {
			if rest, ok := strings.CutPrefix(req.path, "/repos/"+testRepo+"/pulls/"); req.method == http.MethodGet && ok && !strings.Contains(rest, "/") {
				readPaths = append(readPaths, req.path)
			}
		}
		if len(readPaths) != freshReadsPerPass || readPaths[0] != pullPath(newer) || readPaths[1] != pullPath(older) {
			t.Errorf("second pass read %v, want the last new unwritable pull request and then the older one before any retries", readPaths)
		}
		r.pass()
		r.assertGitHubState(older, "closed")
		r.assertPull(older, key, true)
	})

	t.Run("more pull requests whose commit list GitHub refuses than the read bound do not stop an older close", func(t *testing.T) {
		t.Parallel()
		r := doneReadWindow.open(t)
		const newer = freshReadsPerPass + 1
		for n := 1; n <= newer; n++ {
			r.github.amendPull(n, func(p *rulesPull) { p.commitStatus = http.StatusNotFound })
		}
		older := newer + 1
		key := r.seedClose(older, "done", doneReadWindow.seededAt.Add(-time.Hour))
		r.pass()
		r.assertPullMethods(older)

		r.pass()
		r.assertGitHubState(older, "closed")
		r.assertCloseCounts(older, key, 1, 1, 1)
		for n := 1; n <= newer; n++ {
			key := fmt.Sprintf("ACME-%d", n)
			r.assertPull(n, key, false)
			r.assertCloseCounts(n, key, 1, 0, 0)
		}
		var deferred int
		must(t, r.pool.QueryRow(r.ctx, `
			select count(*) from pull_request_closes
			where number <> $1 and refused_at is not null and dropped_at is null`, older).Scan(&deferred))
		if deferred != newer {
			t.Errorf("%d attempts are deferred behind new work, want one for each of the %d pull requests whose commit list GitHub refuses", deferred, newer)
		}
	})

	t.Run("a fork head is read once", func(t *testing.T) {
		t.Parallel()
		r, key := openDoneClose(t)
		r.github.amendPull(1, func(p *rulesPull) { p.headRepo = "contributor/widgets" })
		r.pass()
		r.exec(`update pull_request_heads set issue_key = $1, attribution_whole_read_at = clock_timestamp() where repo = $2 and number = 1`, key, testRepo)
		r.pass()
		r.assertPullMethods(1, http.MethodGet)
		r.assertCloseCounts(1, key, 1, 0, 0)
	})

	t.Run("more refused attempts than the read bound do not stop a new close", func(t *testing.T) {
		t.Parallel()
		r := doneReadWindow.open(t)
		const refused = freshReadsPerPass + 1
		for n := 1; n <= refused; n++ {
			r.github.amendPull(n, func(p *rulesPull) { p.refuseClose = true })
		}
		r.pass()
		r.pass()
		var attempted int
		must(t, r.pool.QueryRow(r.ctx, `select count(*) from pull_request_closes where comment_id is not null and refused_at is not null`).Scan(&attempted))
		if attempted != refused {
			t.Fatalf("attempted %d pull requests before the new entry, want %d", attempted, refused)
		}
		newPull := refused + 1
		key := r.seedClose(newPull, "done", r.now)
		before := len(r.github.patches())
		r.pass()
		r.assertGitHubState(newPull, "closed")
		r.assertPull(newPull, key, true)
		got := r.github.patches()[before:]
		want := make([]int, freshReadsPerPass)
		want[0], want[1], want[2] = newPull, freshReadsPerPass, refused
		for n := 3; n < len(want); n++ {
			want[n] = n - 2
		}
		if !slices.Equal(got, want) {
			t.Errorf("PATCH order = %v, want the new entry followed by the oldest refusals: %v", got, want)
		}
	})

	t.Run("issue left backlog between the list and the close", func(t *testing.T) {
		t.Parallel()
		r := newRulesRig(t)
		key := r.seedClose(1, "backlog", r.now.Add(-2*time.Hour))
		r.github.mu.Lock()
		r.github.beforePullRead = func(int) error { return r.moveIssue(key, "todo", r.now, true) }
		r.github.mu.Unlock()
		r.pass()
		r.assertPullMethods(1, http.MethodGet)
		r.assertCloseCounts(1, key, 0, 0, 0)
		var status string
		must(t, r.pool.QueryRow(r.ctx, `select status from issues where key = $1`, key).Scan(&status))
		if status != "todo" {
			t.Errorf("issue status after GitHub's GET = %q, want todo", status)
		}
	})

	t.Run("an unrecorded backlog entry is too recent after an issue edit during the read", func(t *testing.T) {
		t.Parallel()
		r := newRulesRig(t)
		key := r.issue("ACME", 1, nil, nil)
		r.pull(1, key, r.now, r.now, testRepo)
		r.move(key, "backlog", r.now.Add(-2*time.Hour), false)
		r.github.mu.Lock()
		r.github.beforePullRead = func(int) error { return r.moveIssue(key, "backlog", r.now, false) }
		r.github.mu.Unlock()
		r.pass()
		r.assertPullMethods(1, http.MethodGet)
		r.assertCloseCounts(1, key, 0, 0, 0)
	})

	t.Run("fresh read attributes it to another issue: nothing is written", func(t *testing.T) {
		t.Parallel()
		r, key := openDoneClose(t)
		other := r.issue("ACME", 2, nil, nil)
		r.github.amendPull(1, func(p *rulesPull) { p.key, p.updated = other, p.updated.Add(time.Minute) })
		r.pass()
		r.assertPullMethods(1, http.MethodGet)
		r.assertCloseCounts(1, key, 0, 0, 0)
		r.assertCloseCounts(1, other, 0, 0, 0)
		var attributed string
		must(t, r.pool.QueryRow(r.ctx, `select issue_key from pull_request_heads where repo = $1 and number = 1`, testRepo).Scan(&attributed))
		if attributed != other {
			t.Errorf("fresh head attributed to %q, want %q", attributed, other)
		}
	})

	t.Run("an idle pull request moved to another priority issue closes under it", func(t *testing.T) {
		t.Parallel()
		r := newRulesRig(t)
		old := r.now.Add(-8 * 24 * time.Hour)
		first := r.seedClose(1, "in_progress", old)
		second := r.issue("ACME", 2, nil, nil)
		r.priority(first, false)
		r.priority(second, false)
		r.github.mu.Lock()
		r.github.commentRefusal = http.StatusForbidden
		r.github.mu.Unlock()
		r.pass()
		r.assertCloseCounts(1, first, 1, 0, 0)

		r.github.amendPull(1, func(p *rulesPull) { p.key = second })
		r.exec(`update pull_request_heads set issue_key = $1, attribution_whole_read_at = clock_timestamp() where repo = $2 and number = 1`, second, testRepo)
		r.pass()
		r.pass()
		r.assertGitHubState(1, "closed")
		r.assertCloseCounts(1, second, 1, 1, 1)
		var oldAttempts, oldEvents int
		must(t, r.pool.QueryRow(r.ctx, `select count(*) from pull_request_closes where issue_key = $1`, first).Scan(&oldAttempts))
		must(t, r.pool.QueryRow(r.ctx, `select count(*) from events where issue_key = $1 and type = 'issue.pull_request_closed'`, first).Scan(&oldEvents))
		if oldAttempts != 0 || oldEvents != 0 {
			t.Errorf("original issue has %d attempts and %d close events, want none", oldAttempts, oldEvents)
		}
	})

	t.Run("reopened after the close stays at later passes", func(t *testing.T) {
		t.Parallel()
		r, key := openDoneClose(t)
		r.pass()
		r.assertPull(1, key, true)
		r.now = r.now.Add(time.Minute)
		r.pull(1, key, r.now, r.now, testRepo)
		for range 2 {
			r.now = r.now.Add(5 * time.Minute)
			r.pass()
			r.assertGitHubState(1, "open")
			r.assertPull(1, key, true)
		}
	})

	t.Run("issue enters done again: closes once more", func(t *testing.T) {
		t.Parallel()
		r, key := openDoneClose(t)
		r.pass()
		r.assertPull(1, key, true)
		r.now = r.now.Add(time.Minute)
		r.pull(1, key, r.now, r.now, testRepo)
		r.move(key, "todo", r.now, true)
		r.move(key, "done", r.now.Add(time.Minute), true)
		r.now = r.now.Add(5 * time.Minute)
		r.pass()
		r.assertGitHubState(1, "closed")
		r.pass()
		r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodPatch,
			http.MethodGet, http.MethodPost, http.MethodPatch)
		r.assertCloseCounts(1, key, 2, 2, 2)
	})

	for _, tc := range []struct {
		name   string
		status int
	}{
		{"403 closes nothing and records nothing", http.StatusForbidden},
		{"429 stops the batch, fails the pass and records nothing", http.StatusTooManyRequests},
		{"500 closes nothing, and the next pass closes it", http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, key := openDoneClose(t)
			r.github.mu.Lock()
			r.github.commentRefusal = tc.status
			r.github.mu.Unlock()
			var later string
			if tc.status == http.StatusTooManyRequests {
				later = r.seedClose(2, "done", doneClose.seededAt.Add(-time.Minute))
			}

			err := r.closePass()
			if later != "" {
				if _, limited := githubapp.AsRateLimit(err); !limited {
					t.Fatalf("pass error = %v, want a rate limit", err)
				}
				r.assertPullMethods(2)
				r.assertGitHubState(2, "open")
				r.assertCloseCounts(2, later, 0, 0, 0)
			} else {
				must(t, err)
			}
			r.assertGitHubState(1, "open")
			r.assertPullMethods(1, http.MethodGet, http.MethodPost)
			r.assertCloseCounts(1, key, 1, 0, 0)

			if tc.status == http.StatusInternalServerError {
				r.pass()
				r.assertGitHubState(1, "closed")
				r.assertPullMethods(1, http.MethodGet, http.MethodPost,
					http.MethodGet, http.MethodGet, http.MethodPost, http.MethodPatch)
				r.assertCloseCounts(1, key, 1, 1, 1)
			}
		})
	}

	t.Run("grant without pull_requests write: no mint, no write, the pass does not fail", func(t *testing.T) {
		t.Parallel()
		r, key := openDoneClose(t)
		later := r.seedClose(2, "done", doneClose.seededAt.Add(-time.Minute))
		r.github.mu.Lock()
		r.github.noWriteGrant = true
		r.github.mu.Unlock()
		r.pass()
		r.assertPullMethods(1, http.MethodGet)
		r.assertPullMethods(2)
		r.assertCloseCounts(1, key, 0, 0, 0)
		r.assertCloseCounts(2, later, 0, 0, 0)
		for _, req := range r.github.requests() {
			if req.method != http.MethodPost || req.path != "/app/installations/7/access_tokens" {
				continue
			}
			var body struct{ Permissions map[string]string }
			must(t, json.Unmarshal([]byte(req.body), &body))
			if body.Permissions["pull_requests"] == "write" {
				t.Errorf("minted with pull_requests: write despite the missing grant: %s", req.body)
			}
		}
	})

	t.Run("a missing write grant skips open attempts but not a stored closed head", func(t *testing.T) {
		t.Parallel()
		r := newRulesRig(t)
		open := r.seedClose(2, "done", r.now.Add(-time.Minute))
		r.github.amendPull(2, func(p *rulesPull) { p.refuseClose = true })
		r.pass()
		r.assertCloseCounts(2, open, 1, 1, 0)

		closed := r.seedClose(3, "done", r.now.Add(-2*time.Minute))
		r.exec(`alter table pull_request_closes add constraint refuse_close_record check (closed_at is null)`)
		err := r.closePass()
		var rejected *pgconn.PgError
		if !errors.As(err, &rejected) || rejected.ConstraintName != "refuse_close_record" {
			t.Fatalf("pass error = %v, want the close record refused", err)
		}
		r.exec(`alter table pull_request_closes drop constraint refuse_close_record`)
		r.exec(`update pull_request_heads set state = 'closed' where number = 3`)
		r.exec(`update pull_request_closes set refused_at = now() where number = 3`)

		first := r.seedClose(1, "done", r.now)
		r.github.mu.Lock()
		r.github.noWriteGrant = true
		r.github.mu.Unlock()
		r.client = newRulesClient(t, r.github)
		r.pass()
		r.assertPullMethods(1, http.MethodGet)
		r.assertPullMethods(2, http.MethodGet, http.MethodPost, http.MethodPatch)
		r.assertPullMethods(3, http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodGet)
		r.assertCloseCounts(1, first, 0, 0, 0)
		r.assertCloseCounts(2, open, 1, 1, 0)
		r.assertCloseCounts(3, closed, 1, 1, 1)
	})

	t.Run("a repository the App is not installed on costs one read a pass", func(t *testing.T) {
		t.Parallel()
		r, key := openDoneClose(t)
		later := r.seedClose(2, "done", doneClose.seededAt.Add(-time.Minute))
		_, err := r.client.RepositoryToken(r.ctx, "acme", "widgets")
		must(t, err)
		r.github.mu.Lock()
		r.github.noInstallation = true
		r.github.mu.Unlock()
		for _, reads := range [][]string{{http.MethodGet}, {http.MethodGet, http.MethodGet}} {
			r.pass()
			r.assertPullMethods(1, reads...)
			r.assertPullMethods(2)
		}
		r.assertCloseCounts(1, key, 0, 0, 0)
		r.assertCloseCounts(2, later, 0, 0, 0)
	})

	t.Run("a missing pull request does not skip its installed repository", func(t *testing.T) {
		t.Parallel()
		r, key := openDoneClose(t)
		later := r.seedClose(2, "done", doneClose.seededAt.Add(-time.Minute))
		r.github.amendPull(1, func(p *rulesPull) { p.missing = true })
		r.pass()
		r.assertPullMethods(1, http.MethodGet)
		r.assertCloseCounts(1, key, 0, 0, 0)
		r.assertPull(2, later, true)
	})

	t.Run("close refused after the comment: the next pass posts no second comment and closes", func(t *testing.T) {
		t.Parallel()
		r, key := openDoneClose(t)
		r.github.mu.Lock()
		r.github.patchRefusal = http.StatusForbidden
		r.github.mu.Unlock()
		r.pass()
		r.assertGitHubState(1, "open")
		r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodPatch)
		r.assertCloseCounts(1, key, 1, 1, 0)

		r.pass()
		r.assertGitHubState(1, "closed")
		r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodGet, http.MethodPatch)
		r.assertCloseCounts(1, key, 1, 1, 1)
	})

	t.Run("a commit read GitHub fails to answer after the comment: the attempt waits, and a later pass closes", func(t *testing.T) {
		t.Parallel()
		r, key := openDoneClose(t)
		r.github.mu.Lock()
		r.github.patchRefusal = http.StatusForbidden
		r.github.mu.Unlock()
		r.pass()
		r.assertGitHubState(1, "open")
		r.assertCloseCounts(1, key, 1, 1, 0)

		r.exec(`update pull_request_heads set attribution_whole_read_at = null where repo = $1 and number = 1`, testRepo)
		r.github.amendPull(1, func(p *rulesPull) { p.commitStatus = http.StatusServiceUnavailable })
		r.pass()
		r.assertGitHubState(1, "open")
		r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodGet)
		r.assertCloseCounts(1, key, 1, 1, 0)
		var dropped bool
		must(t, r.pool.QueryRow(r.ctx, `select dropped_at is not null from pull_request_closes where number = 1`).Scan(&dropped))
		if dropped {
			t.Error("the attempt was dropped after a commit read GitHub failed to answer")
		}

		r.github.amendPull(1, func(p *rulesPull) { p.commitStatus = 0 })
		r.pass()
		r.assertGitHubState(1, "closed")
		r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodGet, http.MethodGet, http.MethodPatch)
		r.assertCloseCounts(1, key, 1, 1, 1)
	})

	t.Run("a commit read GitHub fails to answer after the comment, over a whole read at that head: the next pass closes", func(t *testing.T) {
		t.Parallel()
		r, key := done(t)
		r.github.mu.Lock()
		r.github.patchRefusal = http.StatusForbidden
		r.github.mu.Unlock()
		r.pass()
		r.assertGitHubState(1, "open")
		r.assertCloseCounts(1, key, 1, 1, 0)

		r.github.amendPull(1, func(p *rulesPull) { p.commitStatus = http.StatusServiceUnavailable })
		r.pass()
		r.assertGitHubState(1, "closed")
		r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodGet, http.MethodPatch)
		r.assertCloseCounts(1, key, 1, 1, 1)
	})

	t.Run("the close is refused, a person closes the pull request, and the next pass appends no event", func(t *testing.T) {
		t.Parallel()
		r, key := openDoneClose(t)
		r.github.amendPull(1, func(p *rulesPull) { p.refuseClose = true })
		r.pass()
		r.assertGitHubState(1, "open")
		r.assertCloseCounts(1, key, 1, 1, 0)

		var commentedAt time.Time
		must(t, r.pool.QueryRow(r.ctx, `select commented_at from pull_request_closes where number = 1`).Scan(&commentedAt))
		r.github.personEvent(1, "closed", commentedAt.Add(time.Second))
		r.pass()
		r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodGet)
		r.assertCloseCounts(1, key, 1, 1, 0)
		var dropped bool
		must(t, r.pool.QueryRow(r.ctx, `select dropped_at is not null from pull_request_closes where number = 1`).Scan(&dropped))
		if !dropped {
			t.Error("the attempt was not dropped after a person's close")
		}
	})

	t.Run("an attempt whose issue left done before the close is dropped and stays open", func(t *testing.T) {
		t.Parallel()
		r, key := openDoneClose(t)
		r.github.amendPull(1, func(p *rulesPull) { p.refuseClose = true })
		r.pass()
		r.assertGitHubState(1, "open")
		r.assertCloseCounts(1, key, 1, 1, 0)

		r.now = r.now.Add(5 * time.Minute)
		r.move(key, "todo", r.now, true)
		r.pass()
		r.pass()
		r.assertGitHubState(1, "open")
		r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodGet)
		r.assertCloseCounts(1, key, 1, 1, 0)
		var dropped bool
		must(t, r.pool.QueryRow(r.ctx, `select dropped_at is not null from pull_request_closes where number = 1`).Scan(&dropped))
		if !dropped {
			t.Error("the unfinished attempt was not marked dropped")
		}
		r.github.amendPull(1, func(p *rulesPull) { p.refuseClose = false })
		r.move(key, "done", r.now.Add(time.Minute), true)
		r.now = r.now.Add(5 * time.Minute)
		r.pass()
		r.assertGitHubState(1, "closed")
		r.assertCloseCounts(1, key, 2, 2, 1)
	})

	t.Run("comment answer lost: the marker is found and no second comment is posted", func(t *testing.T) {
		t.Parallel()
		r, key := openDoneClose(t)
		r.github.mu.Lock()
		r.github.loseCommentAnswer = true
		r.github.mu.Unlock()
		r.pass()
		r.assertGitHubState(1, "open")
		r.assertPullMethods(1, http.MethodGet, http.MethodPost)
		r.assertCloseCounts(1, key, 1, 0, 0)

		r.pass()
		r.assertGitHubState(1, "closed")
		r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodGet, http.MethodGet, http.MethodPatch)
		if !slices.ContainsFunc(r.github.pullRequests(1), func(req rulesRequest) bool {
			return req.method == http.MethodGet && req.path == commentsPath(1) && req.bearer == "Bearer read-token"
		}) {
			t.Error("retry did not read the pull request's comments with the read token")
		}
		r.assertCloseCounts(1, key, 1, 1, 1)
		var commentID int64
		must(t, r.pool.QueryRow(r.ctx, `select comment_id from pull_request_closes where repo = $1 and number = 1`, testRepo).Scan(&commentID))
		if commentID != 901 {
			t.Errorf("recorded comment = %d, want the original GitHub comment 901", commentID)
		}
	})

	t.Run("the conversation is locked after a lost comment answer, then unlocked: one comment, then the close", func(t *testing.T) {
		t.Parallel()
		r, key := openDoneClose(t)
		r.github.mu.Lock()
		r.github.loseCommentAnswer = true
		r.github.mu.Unlock()
		r.pass()
		r.assertCloseCounts(1, key, 1, 0, 0)

		r.github.amendPull(1, func(p *rulesPull) { p.locked = true })
		r.pass()
		r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodGet, http.MethodGet)
		r.assertGitHubState(1, "open")
		r.assertCloseCounts(1, key, 1, 1, 0)

		r.github.amendPull(1, func(p *rulesPull) { p.locked = false })
		r.pass()
		r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodGet, http.MethodGet, http.MethodGet, http.MethodPatch)
		r.assertGitHubState(1, "closed")
		r.assertCloseCounts(1, key, 1, 1, 1)
	})

	t.Run("another author's comment with the marker is not taken as Dispatch's own", func(t *testing.T) {
		t.Parallel()
		r, key := openDoneClose(t)
		r.github.mu.Lock()
		r.github.loseUnstoredAnswer = true
		r.github.mu.Unlock()
		r.pass()
		r.assertGitHubState(1, "open")
		r.assertCloseCounts(1, key, 1, 0, 0)
		r.assertPullMethods(1, http.MethodGet, http.MethodPost)

		var id int64
		var attemptedAt time.Time
		must(t, r.pool.QueryRow(r.ctx, `select id, attempted_at from pull_request_closes where number = 1`).Scan(&id, &attemptedAt))
		r.github.mu.Lock()
		other := rulesComment{IssueComment: githubapp.IssueComment{
			ID: 42, Body: fmt.Sprintf("Not the close comment.\n\n<!-- dispatch-close: %d -->", id),
			CreatedAt: attemptedAt.Add(time.Second), HTMLURL: "https://github.com/acme/widgets/pull/1#issuecomment-42",
		}}
		other.User.Login = "someone"
		r.github.comments[1] = []rulesComment{other}
		r.github.mu.Unlock()

		r.pass()
		r.assertGitHubState(1, "closed")
		r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodGet, http.MethodGet, http.MethodPost, http.MethodPatch)
		r.assertCloseCounts(1, key, 1, 1, 1)
		var commentID int64
		var commentURL string
		must(t, r.pool.QueryRow(r.ctx, `select comment_id from pull_request_closes where number = 1`).Scan(&commentID))
		must(t, r.pool.QueryRow(r.ctx, `
			select payload->>'comment_url' from events where issue_key = $1 and type = 'issue.pull_request_closed'`, key).Scan(&commentURL))
		if commentID != 1901 || commentURL != "https://github.com/acme/widgets/pull/1#issuecomment-1901" {
			t.Errorf("recorded comment = %d and event URL = %q, want the App's comment 1901", commentID, commentURL)
		}
	})

	t.Run("a comment created one second before the attempt is still found", func(t *testing.T) {
		t.Parallel()
		r, key := openDoneClose(t)
		r.github.mu.Lock()
		r.github.loseCommentAnswer = true
		r.github.commentCreatedAt = r.now.Add(-time.Second)
		r.github.mu.Unlock()
		r.pass()
		r.assertGitHubState(1, "open")
		r.assertCloseCounts(1, key, 1, 0, 0)
		r.exec(`update pull_request_closes set attempted_at = $1 where number = 1`, r.now)

		r.pass()
		r.assertGitHubState(1, "closed")
		r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodGet, http.MethodGet, http.MethodPatch)
		r.assertCloseCounts(1, key, 1, 1, 1)
		var commentID int64
		must(t, r.pool.QueryRow(r.ctx, `select comment_id from pull_request_closes where number = 1`).Scan(&commentID))
		if commentID != 901 {
			t.Errorf("recorded comment = %d, want the original GitHub comment 901", commentID)
		}
	})

	t.Run("an attempt inserted since the candidate list still searches for its marker", func(t *testing.T) {
		t.Parallel()
		r, key := openDoneClose(t)
		const commentID = 901
		r.github.mu.Lock()
		r.github.beforePullRead = func(int) error {
			var id int64
			var attemptedAt time.Time
			err := r.pool.QueryRow(r.ctx, `
				insert into pull_request_closes (repo, number, issue_key, rule, status, entry_event, entered_at)
				select $1, 1, $2, 'done', 'done', id, created_at from events where issue_key = $2 and type = 'issue.closed'
				returning id, attempted_at`, testRepo, key).Scan(&id, &attemptedAt)
			if err != nil {
				return err
			}
			r.github.comments[1] = []rulesComment{appComment(githubapp.IssueComment{
				ID: commentID, Body: fmt.Sprintf("<!-- dispatch-close: %d -->", id),
				CreatedAt: attemptedAt, HTMLURL: "https://github.com/acme/widgets/pull/1#issuecomment-901",
			})}
			r.github.comments[1][0].App = nil
			return nil
		}
		r.github.mu.Unlock()
		r.pass()
		r.assertPullMethods(1, http.MethodGet, http.MethodGet, http.MethodPatch)
		r.assertCloseCounts(1, key, 1, 1, 1)
	})

	for _, tc := range []struct {
		name, startStatus, nextStatus string
		archive, reattribute          bool
	}{
		{name: "crash after the close: the next pass records the close and its event"},
		{name: "the issue leaves done between the close and its record: the next pass records the close and its event", nextStatus: "in_progress"},
		{name: "the repository is archived between the close and its record: the next pass records the close and its event", archive: true},
		{name: "the idle issue changes status between the close and its record: the event keeps the status checked before close", startStatus: "in_progress", nextStatus: "done"},
		{name: "the head is reattributed between the close and its record: the event stays on the original issue", reattribute: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRulesRig(t)
			status := tc.startStatus
			if status == "" {
				status = "done"
			}
			key := r.seedClose(1, status, r.now.Add(-8*24*time.Hour))
			if status == "in_progress" {
				r.priority(key, false)
			}
			r.exec(`alter table pull_request_closes add constraint refuse_close_record check (closed_at is null)`)
			err := r.closePass()
			state := store.ReadSQLState(err)
			if !state.Is(pgerrcode.CheckViolation) || state.PgError().ConstraintName != "refuse_close_record" {
				t.Fatalf("pass error = %v, want the close record refused (%s)", err, pgerrcode.CheckViolation)
			}
			r.assertGitHubState(1, "closed")
			r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodPatch)
			r.assertCloseCounts(1, key, 1, 1, 0)
			r.exec(`alter table pull_request_closes drop constraint refuse_close_record`)

			r.now = r.now.Add(time.Minute)
			if tc.nextStatus != "" {
				r.move(key, tc.nextStatus, r.now, true)
			}
			attributed := key
			if tc.reattribute {
				attributed = r.issue("ACME", 2, nil, nil)
				r.exec(`update pull_request_heads set issue_key = $1, attribution_whole_read_at = clock_timestamp() where repo = $2 and number = 1`, attributed, testRepo)
			}
			r.github.amendPull(1, func(p *rulesPull) {
				p.updated, p.baseArchived, p.key = r.now, tc.archive, attributed
			})
			r.pass()
			r.pass()
			r.assertGitHubState(1, "closed")
			r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodGet)
			r.assertCloseCounts(1, key, 1, 1, 1)
			if !t.Failed() {
				var recordedStatus string
				must(t, r.pool.QueryRow(r.ctx, `
					select payload->>'status' from events where issue_key = $1 and type = 'issue.pull_request_closed'`, key).Scan(&recordedStatus))
				if recordedStatus != status {
					t.Errorf("close event status = %q, want %q from before the close", recordedStatus, status)
				}
			}
		})
	}

	t.Run("the comment is posted before the close", func(t *testing.T) {
		t.Parallel()
		r, key := openDoneClose(t)
		r.pass()
		r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodPatch)
		r.assertPull(1, key, true)
		r.assertGitHubState(1, "closed")
	})

	for _, tc := range []struct {
		name, status, body string
	}{
		{
			"done form", "done",
			doneComment,
		},
		{
			"backlog form", "backlog",
			"Dispatch closed this pull request: its issue dispatch://ACME-1 has been in backlog since 2026-01-02T03:04:05Z, and nobody works a backlog issue. " +
				"To keep it: move ACME-1 out of backlog, or link this pull request to the issue that carries its work " +
				"(`dispatch issue-update --issue <that issue> --external-links https://github.com/acme/widgets/pull/1`), and then reopen it. " +
				"Dispatch does not close it again until ACME-1 enters done or backlog again.\n\n<!-- dispatch-close: %d -->",
		},
		{
			"idle form", "in_progress",
			"Dispatch closed this pull request: its issue dispatch://ACME-1 advances a priority, no Legion tree runs it, no running session claims it, " +
				"and nobody changed this pull request for 7 days (last change 2026-01-02T03:04:05Z). To keep it: reopen it, which counts as a change, " +
				"so Dispatch waits 7 more days with no change before it closes it again; give ACME-1 to Legion or claim it from a running session; " +
				"or link this pull request to the issue that carries its work " +
				"(`dispatch issue-update --issue <that issue> --external-links https://github.com/acme/widgets/pull/1`), and then reopen it.\n\n<!-- dispatch-close: %d -->",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRulesRig(t)
			key := r.seedReason(tc.status, testRepo)
			r.pass()
			r.assertPull(1, key, true)
			r.assertCloseComment(1, tc.body)
		})
	}

	t.Run("one issue.pull_request_closed event naming the repository, the number, the rule and the comment", func(t *testing.T) {
		t.Parallel()
		r := newRulesRig(t)
		r.now = time.Date(2026, time.January, 2, 5, 4, 5, 0, time.UTC)
		key := r.seedClose(1, "backlog", r.now.Add(-2*time.Hour))
		r.pass()
		r.assertCloseCounts(1, key, 1, 1, 1)
		var raw []byte
		var actor model.Actor
		must(t, r.pool.QueryRow(r.ctx, `select payload, actor from events where issue_key = $1 and type = 'issue.pull_request_closed'`, key).Scan(&raw, &actor))
		if actor.Kind != "system" || actor.ID != "pull-request-close" {
			t.Errorf("event actor = %+v, want system pull-request-close", actor)
		}
		var payload map[string]any
		must(t, json.Unmarshal(raw, &payload))
		want := map[string]any{
			"repo": testRepo, "number": float64(1), "url": "https://github.com/acme/widgets/pull/1",
			"rule": "backlog", "status": "backlog", "since": "2026-01-02T03:04:05Z",
			"comment_id": float64(901), "comment_url": "https://github.com/acme/widgets/pull/1#issuecomment-901",
		}
		if !maps.Equal(payload, want) {
			t.Errorf("event payload = %s\nwant fields   = %v", raw, want)
		}
	})

	t.Run("the GET of the pull request carries the read token, the POST and the PATCH the write token", func(t *testing.T) {
		t.Parallel()
		r, key := openDoneClose(t)
		r.pass()
		r.assertCloseCounts(1, key, 1, 1, 1)
		want := []rulesRequest{
			{method: http.MethodGet, path: pullPath(1), bearer: "Bearer read-token"},
			{method: http.MethodPost, path: commentsPath(1), bearer: "Bearer close-token"},
			{method: http.MethodPatch, path: pullPath(1), bearer: "Bearer close-token"},
		}
		got := r.github.pullRequests(1)
		if !slices.EqualFunc(got, want, func(a, b rulesRequest) bool {
			return a.method == b.method && a.path == b.path && a.bearer == b.bearer
		}) {
			t.Errorf("requests = %+v, want %+v", got, want)
		}
	})
}

const doneComment = "Dispatch closed this pull request: its issue dispatch://ACME-1 has been done since 2026-01-02T03:04:05Z, and nobody works a done issue. " +
	"To keep it: move ACME-1 out of done, or link this pull request to the issue that carries its work " +
	"(`dispatch issue-update --issue <that issue> --external-links https://github.com/acme/widgets/pull/1`), and then reopen it. " +
	"Dispatch does not close it again until ACME-1 enters done or backlog again.\n\n<!-- dispatch-close: %d -->"

const (
	unnamedKeep = " To keep it: reopen it, or link this pull request to the issue that carries its work " +
		"(`dispatch issue-update --issue <that issue> --external-links https://github.com/acme/widgets/pull/1`), and then reopen it.\n\n<!-- dispatch-close: %d -->"
	unnamedInPrivateRepository = "Dispatch closed this pull request because nobody works on its issue, an issue of a private project." + unnamedKeep
	unnamedComment             = "Dispatch closed this pull request because nobody works on its Dispatch issue, which is not public." + unnamedKeep
)

func TestTheCloseCommentTellsNothingOfAPrivateProjectsIssue(t *testing.T) {
	t.Parallel()
	recorded := func(private *bool) func(*rulesRig) {
		return func(r *rulesRig) {
			r.exec(`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, private)
				values ($1, 'main', 'base', '{}', $2, $3)`, testRepo, r.now, private)
		}
	}
	for _, tc := range []struct {
		name, repo, status string
		seed               func(*rulesRig)
		body               string
	}{
		{"a private repository", testRepo, "done", recorded(new(true)), unnamedInPrivateRepository},
		{"a private repository that GitHub spells with capitals", "Acme/Widgets", "done", recorded(new(true)), unnamedInPrivateRepository},
		{"a public repository", testRepo, "done", recorded(new(false)), unnamedComment},
		{"a repository whose read recorded no visibility", testRepo, "done", recorded(nil), unnamedComment},
		{"a repository that no read recorded", testRepo, "done", func(*rulesRig) {}, unnamedComment},
		{"an issue in the backlog", testRepo, "backlog", recorded(new(true)), unnamedInPrivateRepository},
		{"an idle issue", testRepo, "in_progress", recorded(new(true)), unnamedInPrivateRepository},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRulesRig(t)
			r.github.repos[tc.repo] = r.github.repos[testRepo]
			r.seedReason(tc.status, tc.repo)
			tc.seed(r)
			r.exec(`update projects set visibility = 'private', owner = 'alex' where key = 'ACME'`)
			r.pass()
			r.assertGitHubState(1, "closed")
			r.assertCloseComment(1, strings.ReplaceAll(tc.body, testRepo, tc.repo))
		})
	}

	t.Run("an issue of a public project in a private repository", func(t *testing.T) {
		t.Parallel()
		r := newRulesRig(t)
		key := r.seedReason("done", testRepo)
		recorded(new(true))(r)
		r.pass()
		r.assertPull(1, key, true)
		r.assertCloseComment(1, doneComment)
	})
}

func (r *rulesRig) seedReason(status, repo string) string {
	r.t.Helper()
	since := time.Date(2026, time.January, 2, 4, 4, 5, 0, time.FixedZone("UTC+1", 3600))
	r.now = since.Add(8 * 24 * time.Hour)
	key := r.issue("ACME", 1, nil, nil)
	r.move(key, status, since, true)
	r.pullInRepo(1, key, since, since, repo, repo)
	if status == "in_progress" {
		r.priority(key, false)
	}
	return key
}

func (r *rulesRig) assertCloseComment(number int, format string) {
	r.t.Helper()
	r.github.mu.Lock()
	pull := r.github.pulls[number]
	r.github.mu.Unlock()
	var id int64
	must(r.t, r.pool.QueryRow(r.ctx, `select id from pull_request_closes where repo = $1 and number = $2`, pull.repo, number).Scan(&id))
	var bodies []string
	for _, req := range r.github.requests() {
		if req.method != http.MethodPost || req.path != pull.commentsPath() {
			continue
		}
		var comment struct{ Body string }
		must(r.t, json.Unmarshal([]byte(req.body), &comment))
		bodies = append(bodies, comment.Body)
	}
	if want := []string{fmt.Sprintf(format, id)}; !slices.Equal(bodies, want) {
		r.t.Errorf("comments = %q\nwant     = %q", bodies, want)
	}
}

func TestANewEntryWhoseCommitReadGitHubFailsToAnswerWaitsWithNoAttempt(t *testing.T) {
	t.Parallel()
	r, key := openDoneClose(t)
	r.github.amendPull(1, func(p *rulesPull) { p.commitStatus = http.StatusServiceUnavailable })
	r.pass()
	r.assertGitHubState(1, "open")
	r.assertPullMethods(1, http.MethodGet)
	r.assertCloseCounts(1, key, 0, 0, 0)

	r.github.amendPull(1, func(p *rulesPull) { p.commitStatus = 0 })
	r.pass()
	r.assertGitHubState(1, "closed")
	r.assertCloseCounts(1, key, 1, 1, 1)
}

// A person who links the pull request to another issue while GitHub answers the close's read keeps
// it open: that read's answer holds the issue of before the link.
func TestALinkThatOvertakesTheClosesReadKeepsThePullRequestOpen(t *testing.T) {
	t.Parallel()
	r, key := openDoneClose(t)
	other := r.issue("ACME", 2, nil, nil)
	link := sync.OnceFunc(func() {
		url := r.github.pulls[1].url()
		r.exec(`insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, other, url)
		if err := delivery.NewAttributor().LeaveLinkedHeadsUnread(r.ctx, r.pool, []string{url}); err != nil {
			t.Errorf("mark the link: %v", err)
		}
	})
	linked := false
	r.github.beforeRequest = func(_, path, _ string) {
		if path == pullPath(1)+"/commits" {
			link()
			linked = true
		}
	}
	for reads, pass := range []string{"the pass whose read the link overtook", "the next pass, which reads it again"} {
		r.pass()
		if !linked {
			t.Fatal("setup: the close's read listed no commits, so no link landed during it")
		}
		r.assertGitHubState(1, "open")
		r.assertPullMethods(1, slices.Repeat([]string{http.MethodGet}, reads+1)...)
		r.assertCloseCounts(1, key, 0, 0, 0)
		if t.Failed() {
			t.Fatalf("after %s", pass)
		}
	}
}

func (r *rulesRig) seedClose(number int, status string, at time.Time) string {
	r.t.Helper()
	key := r.issue("ACME", number, nil, nil)
	r.move(key, status, at, true)
	r.pull(number, key, at, at, testRepo)
	return key
}

func (r *rulesRig) assertGitHubState(number int, want string) {
	r.t.Helper()
	if got := r.github.pullState(number); got != want {
		r.t.Errorf("GitHub pull %d state = %q, want %q", number, got, want)
	}
}

func (r *rulesRig) assertPullMethods(number int, want ...string) {
	r.t.Helper()
	var got []string
	for _, req := range r.github.pullRequests(number) {
		got = append(got, req.method)
	}
	if !slices.Equal(got, want) {
		r.t.Errorf("pull %d request methods = %v, want %v", number, got, want)
	}
}

func (r *rulesRig) assertCloseCounts(number int, key string, wantAttempts, wantComments, wantClosed int) {
	r.t.Helper()
	var attempts, comments, closed, events int
	must(r.t, r.pool.QueryRow(r.ctx, `
		select count(*), count(comment_id), count(closed_at)
		from pull_request_closes where repo = $1 and number = $2`, testRepo, number).Scan(&attempts, &comments, &closed))
	must(r.t, r.pool.QueryRow(r.ctx, `
		select count(*) from events where issue_key = $1 and type = 'issue.pull_request_closed'`, key).Scan(&events))
	if attempts != wantAttempts || comments != wantComments || closed != wantClosed || events != wantClosed {
		r.t.Errorf("pull %d: attempts, recorded comments, closes, events = %d, %d, %d, %d; want %d, %d, %d, %d",
			number, attempts, comments, closed, events, wantAttempts, wantComments, wantClosed, wantClosed)
	}
}
