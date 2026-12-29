package delivery

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const pushedHead = "5555555555555555555555555555555555555555"

type changingPull struct {
	*unreadRemovalRig
	firstSourcePull
	key                PullRequestKey
	opened             time.Time
	sha                string
	fake               *fakeGitHub
	reads, commitReads atomic.Int32
	refusal            int
	intake             *Intake
	reconcile          *Reconcile
}

func newChangingPull(t *testing.T, pull firstSourcePull) *changingPull {
	t.Helper()
	p := &changingPull{
		unreadRemovalRig: newUnreadRemovalRig(t), firstSourcePull: pull, fake: newFakeGitHub(t),
		key: PullRequestKey{Repo: gadgetsRepo, Number: unreadRemovalNumber}, sha: firstSourceHead(unreadRemovalNumber),
	}
	p.opened = time.Now().UTC().Truncate(time.Second).Add(-12 * time.Hour)
	p.updated = p.opened.Format(time.RFC3339)
	path := fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", unreadRemovalNumber)
	p.fake.handle(path, func(w http.ResponseWriter, _ *http.Request) {
		p.reads.Add(1)
		mustEncode(t, w, p.json())
	})
	p.fake.handle(path+"/commits", func(w http.ResponseWriter, _ *http.Request) {
		p.reads.Add(1)
		p.commitReads.Add(1)
		if p.refusal != 0 {
			w.WriteHeader(p.refusal)
			fmt.Fprint(w, `{"message":"no commits"}`)
			return
		}
		mustEncode(t, w, p.commitsJSON(min(len(p.commits), pullRequestCommitsLimit)))
	})
	p.fake.handle("GET /repos/acme/gadgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		p.reads.Add(1)
		mustEncode(t, w, map[string]any{"total_commits": len(p.commits), "commits": p.commitsJSON(len(p.commits))})
	})
	client := p.fake.newTestClient()
	p.intake = newIntake(tuningFor(t), nil, p.pool, deliveryTestLeases(t, p.pool), client, events.NewBroker(), nil, NewAttributor())
	p.reconcile = NewReconcile(p.pool, client, nil, NewAttributor())
	return p
}

func (p *changingPull) json() map[string]any {
	answer := firstSourcePullJSON(unreadRemovalNumber, p.firstSourcePull)
	answer["head"].(map[string]any)["sha"] = p.sha
	return answer
}

func (p *changingPull) commitsJSON(count int) []any {
	commits := make([]any, 0, count)
	for i := len(p.commits) - count; i < len(p.commits); i++ {
		sha, message := fmt.Sprintf("%040x", i+1), p.commits[i]
		if i == len(p.commits)-1 {
			sha = p.sha
		}
		commits = append(commits, headReadCommit(sha, message))
	}
	return commits
}

func (p *changingPull) event(t *testing.T, action string) {
	t.Helper()
	payload := envelopePayload(t, map[string]any{
		"action": action, "repository": map[string]any{"full_name": gadgetsRepo}, "pull_request": p.json(),
	})
	if _, err := p.intake.recordPullRequestHead(p.ctx, payload, unreadRemovalNumber); err != nil {
		t.Fatalf("record the %s event at %s: %v", action, p.sha, err)
	}
}

func (p *changingPull) push(t *testing.T, commits ...string) {
	t.Helper()
	p.sha, p.updated, p.commits = pushedHead, p.opened.Add(time.Hour).Format(time.RFC3339), commits
	p.event(t, "synchronize")
}

func (p *changingPull) readHeads(t *testing.T) {
	t.Helper()
	if err := p.reconcile.reconcilePullRequestHeads(p.ctx, time.Now()); err != nil {
		t.Fatalf("read the heads: %v", err)
	}
}

func (p *changingPull) pass(t *testing.T) {
	t.Helper()
	readUnreadWords(p.ctx, p.reconcile, time.Now().Add(time.Minute))
}

func readUnreadWords(ctx context.Context, reconcile *Reconcile, now time.Time) time.Time {
	return reconcile.unreadWords(func() githubrate.QuotaSnapshot { return githubrate.QuotaSnapshot{} }).pass(ctx, now)
}

func listUnread(t *testing.T, ctx context.Context, pool *store.Pool, limit int, now time.Time) []PullRequestKey {
	t.Helper()
	rows, err := pool.Query(ctx, unreadPullRequests, limit, now, []string{})
	if err != nil {
		t.Fatal(err)
	}
	unread, err := pgx.CollectRows(rows, pgx.RowToStructByPos[PullRequestKey])
	if err != nil {
		t.Fatalf("list the unread pull requests: %v", err)
	}
	return unread
}

type itemWordsState struct {
	unread, refused bool
	readHead, owed  string
	due             bool
}

func (p *changingPull) requireWords(t *testing.T, when string, want itemWordsState) {
	t.Helper()
	var got itemWordsState
	if err := p.pool.QueryRow(p.ctx, `
		select item_claims_unread or item_words_unread, item_claims_gone_since is not null, coalesce(own_inputs->>'head_sha', ''), coalesce(own_words_owed_head, '')
		from pull_request_items where repo = $1 and number = $2`, p.key.Repo, p.key.Number).Scan(&got.unread, &got.refused, &got.readHead, &got.owed); err != nil {
		t.Fatalf("%s, read the item: %v", when, err)
	}
	got.due = slices.Contains(listUnread(t, p.ctx, p.pool, 10, time.Now().Add(time.Hour)), p.key)
	if got != want {
		t.Errorf("%s, the item = %+v, want %+v", when, got, want)
	}
}

func TestALinkedPullRequestKeepsItsLastDecisionUntilItsPushedWordsAreRead(t *testing.T) {
	t.Parallel()
	p := newChangingPull(t, firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}})
	first := p.sha
	p.link(t, p.own, firstSourceURL(unreadRemovalNumber))
	p.event(t, "opened")
	p.recordRun(t, unreadRemovalNumber)
	p.requireWords(t, "never read whole", itemWordsState{unread: true, due: true})
	p.requireHidden(t, "never read whole", true)

	asked, minted := p.reads.Load(), p.fake.tokenMints.Load()
	p.readHeads(t)
	if reads, mints := p.reads.Load(), p.fake.tokenMints.Load(); reads != asked || mints != minted {
		t.Errorf("the pass over the heads asked GitHub for a linked pull request %d times and for %d tokens, want neither", reads-asked, mints-minted)
	}

	p.pass(t)
	p.requireWords(t, "read whole", itemWordsState{readHead: first})
	p.requireHidden(t, "read whole", false)

	asked = p.reads.Load()
	p.push(t, "feat: work\n\nDispatch: HIDE-1")
	p.requireWords(t, "after a push", itemWordsState{readHead: first, owed: pushedHead, due: true})
	p.requireHidden(t, "after a push", false)
	p.readHeads(t)
	if got := p.reads.Load(); got != asked {
		t.Errorf("the push and a pass over the heads asked GitHub %d times, want 0", got-asked)
	}

	p.link(t, hiddenIssue, firstSourceURL(unreadRemovalNumber)+"/files")
	p.drain(t)
	p.requireHidden(t, "with a hidden issue's link beside the owed words", true)
	claimMarkExec(t, p.pool, `delete from issue_external_links where issue_key = $1`, hiddenIssue)
	p.drain(t)
	p.requireHidden(t, "with that link removed", false)

	p.pass(t)
	p.requireWords(t, "after the pushed words were read", itemWordsState{readHead: pushedHead})
	p.requireHidden(t, "after the pushed words were read", true)
}

func TestAnItemHoldsWhenItWasFirstUnread(t *testing.T) {
	t.Parallel()
	p := newChangingPull(t, firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}})
	since := func(when string) *time.Time {
		t.Helper()
		var held *time.Time
		if err := p.pool.QueryRow(p.ctx, `select first_unread_at from pull_request_items where repo = $1 and number = $2`, p.key.Repo, p.key.Number).Scan(&held); err != nil {
			t.Fatalf("%s, read since when the item is unread: %v", when, err)
		}
		return held
	}
	began := func(when string) time.Time {
		t.Helper()
		held := since(when)
		if held == nil {
			t.Fatalf("%s, the item is not unread", when)
		}
		return *held
	}
	keeps := func(when string, want time.Time) {
		t.Helper()
		if held := began(when); !held.Equal(want) {
			t.Errorf("%s, the item is unread since %s, want %s", when, held, want)
		}
	}
	pushes := 0
	push := func() {
		t.Helper()
		pushes++
		p.sha, p.updated = fmt.Sprintf("%040x", 0x9a5000+pushes), p.opened.Add(time.Duration(pushes)*time.Hour).Format(time.RFC3339)
		p.event(t, "synchronize")
	}

	p.link(t, p.own, firstSourceURL(unreadRemovalNumber))
	p.event(t, "opened")
	first := began("never read whole")
	push()
	keeps("after a push to words that were never read", first)
	p.pass(t)
	if held := since("read whole"); held != nil {
		t.Errorf("read whole, the item is unread since %s", held)
	}

	push()
	second := began("after a push to words that were read")
	if !second.After(first) {
		t.Errorf("a push after a whole read is unread since %s, want a time after %s", second, first)
	}
	push()
	keeps("after a second push", second)
	p.refusal = http.StatusForbidden
	p.pass(t)
	keeps("after a refused read", second)
	p.refusal = 0
	readUnreadWords(p.ctx, p.reconcile, time.Now().Add(time.Hour))
	if held := since("read whole again"); held != nil {
		t.Errorf("read whole again, the item is unread since %s", held)
	}
}

func TestAnEventThatReadsTheCommitsReadsThePullRequestWhole(t *testing.T) {
	t.Parallel()
	p := newChangingPull(t, firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}})
	first, opened := p.sha, p.firstSourcePull
	p.event(t, "opened")
	p.recordRun(t, unreadRemovalNumber)
	p.requireWords(t, "opened", itemWordsState{readHead: first})
	p.requireHidden(t, "opened", false)

	p.push(t, "feat: work\n\nDispatch: HIDE-1")
	p.requireWords(t, "after a push", itemWordsState{readHead: pushedHead})
	p.requireHidden(t, "after a push", true)
	if got := p.commitReads.Load(); got != 2 {
		t.Errorf("the two events read the commits %d times, want once each", got)
	}

	p.sha, p.firstSourcePull = first, opened
	p.updated = p.opened.Add(time.Minute).Format(time.RFC3339)
	p.event(t, "edited")
	p.requireWords(t, "after an event older than the push", itemWordsState{readHead: pushedHead})
	p.requireHidden(t, "after an event older than the push", true)
}

func TestAPushAsksGitHubOnlyForWhatItsAttributionReads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		named bool
		reads int32
	}{
		{"its title names its issue", true, 0},
		{"nothing names an issue", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newChangingPull(t, firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}})
			if tc.named {
				p.title = p.own + ": work"
			}
			p.event(t, "opened")
			asked := p.reads.Load()
			p.push(t, "feat: more work")
			p.readHeads(t)
			if got := p.reads.Load() - asked; got != tc.reads {
				t.Errorf("a push and a pass over the heads asked GitHub %d times, want %d", got, tc.reads)
			}
		})
	}
}

func TestARefusedReadOfPushedWordsHidesAndAFailedOneDoesNot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		status  int
		refused bool
	}{
		{"GitHub refuses the commits", http.StatusForbidden, true},
		{"GitHub is out", http.StatusBadGateway, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newChangingPull(t, firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}})
			first := p.sha
			p.event(t, "opened")
			p.recordRun(t, unreadRemovalNumber)
			p.requireHidden(t, "read whole", false)

			p.refusal = tc.status
			p.push(t, "feat: work")
			p.requireWords(t, "after the push", itemWordsState{
				unread: tc.refused, refused: tc.refused, readHead: first, owed: pushedHead, due: true,
			})
			p.requireHidden(t, "after the push", tc.refused)

			p.refusal = 0
			readUnreadWords(p.ctx, p.reconcile, time.Now().Add(time.Hour))
			p.requireWords(t, "once GitHub answers", itemWordsState{readHead: pushedHead})
			p.requireHidden(t, "once GitHub answers", false)
		})
	}
}

func TestACommitListThatIsCutOffIsNoWholeRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		merged  bool
		commits int
		whole   bool
	}{
		{"a merged pull request with fewer commits than the list holds", true, pullRequestCommitsLimit - 1, true},
		{"a merged pull request whose commits fill the list", true, pullRequestCommitsLimit + 1, false},
		{"an open one, whose commits a comparison gives", false, pullRequestCommitsLimit + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			commits := slices.Repeat([]string{"feat: work"}, tc.commits)
			p := newChangingPull(t, firstSourcePull{title: "Work", branch: "work", commits: commits, merged: tc.merged})
			action := "opened"
			if tc.merged {
				action = "closed"
			}
			p.event(t, action)
			p.recordRun(t, unreadRemovalNumber)
			want := itemWordsState{readHead: p.sha}
			if !tc.whole {
				want = itemWordsState{unread: true, refused: true, due: true}
			}
			p.requireWords(t, "after its event", want)
			p.requireHidden(t, "after its event", !tc.whole)
		})
	}
}

func TestAPassStoresAnObservedPullRequestThatStaysHidden(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, branch   string
		missing        bool
		reads, commits int32
	}{
		{"its branch names a hidden issue", strings.ToLower(hiddenIssue), false, 2, 1},
		{"GitHub holds no such pull request", "work", true, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newChangingPull(t, firstSourcePull{title: "Work", branch: tc.branch, commits: []string{"feat: work"}})
			if tc.missing {
				p.key.Number++
				p.fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", p.key.Number), func(w http.ResponseWriter, _ *http.Request) {
					p.reads.Add(1)
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"message":"Not Found"}`)
				})
			}
			if err := QueueObservedPullRequest(p.ctx, p.pool, p.key.Repo, p.key.Number); err != nil {
				t.Fatal(err)
			}
			p.requireWords(t, "queued", itemWordsState{unread: true, due: true})
			for pass := range 2 {
				p.pass(t)
				if reads, commits := p.reads.Load(), p.commitReads.Load(); reads != tc.reads || commits != tc.commits {
					t.Errorf("after pass %d GitHub was asked %d times, %d of them for commits, want %d and %d", pass+1, reads, commits, tc.reads, tc.commits)
				}
			}
			var stored bool
			if err := p.pool.QueryRow(p.ctx, `select exists (select from pull_request_heads where repo = $1 and number = $2)`,
				p.key.Repo, p.key.Number).Scan(&stored); err != nil || stored == tc.missing {
				t.Errorf("a pass stored the head: %t, %v; want %t", stored, err, !tc.missing)
			}
			use := readAnswerItemUse(t, p.itemProtectionRig, p.key.Number, HeadAnswers{}, []string{deliveryProject, "GDGT"}, false)
			if !use.Hidden {
				t.Error("the outsider sees the pull request after the passes")
			}
		})
	}
}
