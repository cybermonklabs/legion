package prclose

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCloseRepair(t *testing.T) {
	t.Parallel()
	t.Run("idle retry records the status it checked before PATCH", func(t *testing.T) {
		t.Parallel()
		r := newRulesRig(t)
		key := r.seedClose(1, "todo", r.now.Add(-8*24*time.Hour))
		r.priority(key, false)
		r.github.mu.Lock()
		r.github.patchRefusal = http.StatusInternalServerError
		r.github.mu.Unlock()
		r.pass()
		r.assertGitHubState(1, "open")
		r.assertCloseCounts(1, key, 1, 1, 0)

		r.now = r.now.Add(5 * time.Minute)
		r.move(key, "in_progress", r.now, true)
		r.pass()
		r.assertGitHubState(1, "closed")
		r.assertCloseCounts(1, key, 1, 1, 1)
		var status, payloadStatus string
		must(t, r.pool.QueryRow(r.ctx, `select status from pull_request_closes where number = 1`).Scan(&status))
		must(t, r.pool.QueryRow(r.ctx, `select payload->>'status' from events where issue_key = $1 and type = 'issue.pull_request_closed'`, key).Scan(&payloadStatus))
		if status != "in_progress" || payloadStatus != "in_progress" {
			t.Errorf("attempt status = %q, event status = %q; want in_progress for both", status, payloadStatus)
		}
	})

	t.Run("a sent close is repaired without the installation grant", func(t *testing.T) {
		t.Parallel()
		r := newRulesRig(t)
		key := r.seedClose(2, "done", r.now.Add(-time.Minute))
		unapplied := r.seedClose(3, "done", r.now)
		r.github.mu.Lock()
		r.github.patchRefusal = http.StatusInternalServerError
		r.github.loseCloseAnswer = true
		r.github.mu.Unlock()
		r.pass()
		r.assertGitHubState(2, "closed")
		r.assertCloseCounts(2, key, 1, 1, 0)
		r.assertGitHubState(3, "open")
		r.assertCloseCounts(3, unapplied, 1, 1, 0)
		var stored string
		must(t, r.pool.QueryRow(r.ctx, `select state from pull_request_heads where number = 2`).Scan(&stored))
		if stored != "open" {
			t.Fatalf("stored head = %q before repair, want open", stored)
		}

		first := r.seedClose(1, "done", r.now)
		r.github.mu.Lock()
		r.github.noWriteGrant = true
		r.github.mu.Unlock()
		r.client = newRulesClient(t, r.github)
		r.pass()
		r.assertCloseCounts(1, first, 0, 0, 0)
		r.assertCloseCounts(2, key, 1, 1, 1)
		r.assertPullMethods(1, http.MethodGet)
		r.assertPullMethods(2, http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodGet)
		r.assertIssueEventPages(2, "1")
		r.assertGitHubState(3, "open")
		r.assertCloseCounts(3, unapplied, 1, 1, 0)
		r.assertIssueEventPages(3, "1")

		r.pass()
		r.assertPullMethods(1, http.MethodGet, http.MethodGet)
		r.assertPullMethods(3, http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodGet)
		r.assertIssueEventPages(3, "1")
	})

	t.Run("one grantless installation cannot exhaust the read budget", func(t *testing.T) {
		t.Parallel()
		r := newRulesRig(t)
		const grantless = freshReadsPerPass + 1
		const otherRepo = "other/widgets"
		r.github.noWriteOn = map[int64]bool{7: true}
		for n := 1; n <= grantless+1; n++ {
			repo, installation := fmt.Sprintf("acme/widgets-%d", n), int64(7)
			if n == grantless+1 {
				repo, installation = otherRepo, 8
			}
			r.github.repos[repo] = rulesRepo{int64(100 + n), installation}
			key := r.issue("ACME", n, nil, nil)
			r.exec(`update issues set repo = $1 where key = $2`, repo, key)
			at := r.now.Add(-time.Duration(n) * time.Minute)
			r.move(key, "done", at, true)
			r.pullInRepo(n, key, at, at, repo, repo)
		}
		r.pass()
		r.assertGitHubState(grantless+1, "closed")
		var reads []string
		for _, req := range r.github.requests() {
			// The close step's fresh read of a pull request whose title alone names its issue is
			// followed by a read of its commit list, and the read bound counts the pull request reads alone.
			if _, rest, ok := strings.Cut(req.path, "/pulls/"); req.method == http.MethodGet && ok && !strings.Contains(rest, "/") {
				reads = append(reads, req.path)
			}
		}
		want := []string{"/repos/acme/widgets-1/pulls/1", fmt.Sprintf("/repos/%s/pulls/%d", otherRepo, grantless+1)}
		if !slices.Equal(reads, want) {
			t.Errorf("fresh reads = %v, want %v", reads, want)
		}
	})

	for _, tc := range []struct {
		name                         string
		appClosed, reopen, manyPages bool
		wantClosed                   int
	}{
		{name: "a person closes after an unapplied 5xx", wantClosed: 0},
		{name: "the App closes and a person reopens", appClosed: true, reopen: true, wantClosed: 1},
		{name: "the App close is on an earlier events page", appClosed: true, reopen: true, manyPages: true, wantClosed: 1},
		{name: "the newest close is a person's even after an App close", appClosed: true, reopen: true, wantClosed: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRulesRig(t)
			key := r.seedClose(1, "done", r.now)
			r.github.mu.Lock()
			r.github.commentCreatedAt = r.now
			if tc.appClosed {
				r.github.loseCloseAnswer = true
			} else {
				r.github.patchRefusal = http.StatusInternalServerError
			}
			r.github.mu.Unlock()
			if tc.manyPages {
				for range 100 {
					r.github.personEvent(1, "labeled", r.now.Add(-time.Minute))
				}
			}
			r.pass()
			r.assertCloseCounts(1, key, 1, 1, 0)
			if tc.reopen {
				r.github.personEvent(1, "reopened", r.now)
			}
			state := "open"
			if tc.wantClosed == 0 {
				// GitHub can record two close events in the same second. The last one wins.
				r.github.personEvent(1, "closed", r.now)
				state = "closed"
			}
			if tc.manyPages {
				for range 100 {
					r.github.personEvent(1, "labeled", r.now.Add(time.Second))
				}
			}
			r.now = r.now.Add(5 * time.Minute)
			r.pass()
			r.assertGitHubState(1, state)
			r.assertPullMethods(1, http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodGet)
			r.assertCloseCounts(1, key, 1, 1, tc.wantClosed)
			var dropped bool
			must(t, r.pool.QueryRow(r.ctx, `select dropped_at is not null from pull_request_closes where number = 1`).Scan(&dropped))
			if dropped != (tc.wantClosed == 0) {
				t.Errorf("attempt dropped = %v, want %v", dropped, tc.wantClosed == 0)
			}
			if tc.manyPages {
				r.assertIssueEventPages(1, "1", "3", "2")
			} else {
				r.assertIssueEventPages(1, "1")
			}
		})
	}

	t.Run("an events refusal leaves the sent close for a later pass", func(t *testing.T) {
		t.Parallel()
		r := newRulesRig(t)
		key := r.seedClose(1, "done", r.now)
		r.github.mu.Lock()
		r.github.loseCloseAnswer = true
		r.github.eventRefusal = http.StatusServiceUnavailable
		r.github.mu.Unlock()
		r.pass()
		r.pass()
		r.assertCloseCounts(1, key, 1, 1, 0)
		r.github.mu.Lock()
		r.github.eventRefusal = 0
		r.github.mu.Unlock()
		r.pass()
		r.assertCloseCounts(1, key, 1, 1, 1)
		r.assertIssueEventPages(1, "1", "1")
	})
}

func (r *rulesRig) assertIssueEventPages(number int, want ...string) {
	r.t.Helper()
	var pages []string
	for _, req := range r.github.requests() {
		if req.path != (rulesPull{number: number, repo: testRepo}).eventsPath() {
			continue
		}
		if req.method != http.MethodGet || req.bearer != "Bearer read-token" {
			r.t.Errorf("issue events request = %+v, want GET with the read token", req)
		}
		query, err := url.ParseQuery(req.query)
		must(r.t, err)
		page := query.Get("page")
		if page == "" {
			page = "1"
		}
		pages = append(pages, page)
	}
	if !slices.Equal(pages, want) {
		r.t.Errorf("issue event pages = %v, want %v", pages, want)
	}
}
