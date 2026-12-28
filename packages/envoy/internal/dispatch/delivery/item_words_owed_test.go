package delivery

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

const pushedHead = "5555555555555555555555555555555555555555"

// changingPull is one pull request whose words change between the reads that GitHub answers.
type changingPull struct {
	*unreadRemovalRig
	firstSourcePull
	key                PullRequestKey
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
	for i, message := range p.commits[:count] {
		sha := fmt.Sprintf("%040x", i+1)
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
	p.sha, p.updated, p.commits = pushedHead, firstSourceMerged.Add(time.Hour).Format(time.RFC3339), commits
	p.event(t, "synchronize")
}

func (p *changingPull) pass(t *testing.T, everyWord bool) {
	t.Helper()
	p.passAt(t, everyWord, time.Now())
}

func (p *changingPull) passAt(t *testing.T, everyWord bool, now time.Time) {
	t.Helper()
	p.reconcile.readsEveryWord = everyWord
	if err := p.reconcile.reconcileObservedItemClaims(p.ctx, now); err != nil {
		t.Fatalf("read the owed words: %v", err)
	}
}

func (p *changingPull) requireHidden(t *testing.T, when string, want bool) {
	t.Helper()
	p.requireLiveHidden(t, when, want)
	var runs int
	if err := p.requests.QueryRow(p.outsider, `select count(*) from delivery_runs where repo = $1 and pr_number = $2`, p.key.Repo, p.key.Number).Scan(&runs); err != nil {
		t.Fatalf("%s, read the checks run as the outsider: %v", when, err)
	}
	if got := runs == 0; got != want {
		t.Errorf("%s, the checks run is hidden from the outsider: %t, want %t", when, got, want)
	}
}

type itemWordsState struct {
	unread, refused  bool
	readHead, owed   string
	inPass, inSwitch bool
}

func (p *changingPull) requireWords(t *testing.T, when string, want itemWordsState) {
	t.Helper()
	var got itemWordsState
	if err := p.pool.QueryRow(p.ctx, `
		select item_claims_unread or item_words_unread, item_claims_gone_since is not null, coalesce(own_inputs->>'head_sha', ''), coalesce(own_words_owed_head, '')
		from pull_request_items where repo = $1 and number = $2`, p.key.Repo, p.key.Number).Scan(&got.unread, &got.refused, &got.readHead, &got.owed); err != nil {
		t.Fatalf("%s, read the item: %v", when, err)
	}
	for _, everyWord := range []bool{false, true} {
		listed, err := ListObservedUnreadPullRequests(p.ctx, p.pool, 10, time.Now().Add(48*time.Hour), everyWord)
		if err != nil {
			t.Fatal(err)
		}
		if everyWord {
			got.inSwitch = slices.Contains(listed, p.key)
		} else {
			got.inPass = slices.Contains(listed, p.key)
		}
	}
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
	p.requireWords(t, "never read whole", itemWordsState{unread: true, inSwitch: true})
	p.requireHidden(t, "never read whole", true)

	asked, minted := p.reads.Load(), p.fake.tokenMints.Load()
	p.pass(t, false)
	if reads, mints := p.reads.Load(), p.fake.tokenMints.Load(); reads != asked || mints != minted {
		t.Errorf("a pass asked GitHub for a linked pull request %d times and for %d tokens, want neither", reads-asked, mints-minted)
	}

	p.pass(t, true)
	p.requireWords(t, "read whole", itemWordsState{readHead: first})
	p.requireHidden(t, "read whole", false)

	asked = p.reads.Load()
	p.push(t, "feat: work\n\nDispatch: HIDE-1")
	p.requireWords(t, "after a push", itemWordsState{readHead: first, owed: pushedHead, inSwitch: true})
	p.requireHidden(t, "after a push", false)
	p.pass(t, false)
	if got := p.reads.Load(); got != asked {
		t.Errorf("the push and a pass asked GitHub %d times, want 0", got-asked)
	}

	p.link(t, hiddenIssue, firstSourceURL(unreadRemovalNumber)+"/files")
	p.drain(t)
	p.requireHidden(t, "with a hidden issue's link beside the owed words", true)
	claimMarkExec(t, p.pool, `delete from issue_external_links where issue_key = $1`, hiddenIssue)
	p.drain(t)
	p.requireHidden(t, "with that link removed", false)

	p.pass(t, true)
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
		p.sha, p.updated = fmt.Sprintf("%040x", 0x9a5000+pushes), firstSourceMerged.Add(time.Duration(pushes)*time.Hour).Format(time.RFC3339)
		p.event(t, "synchronize")
	}

	p.link(t, p.own, firstSourceURL(unreadRemovalNumber))
	p.event(t, "opened")
	first := began("never read whole")
	push()
	keeps("after a push to words that were never read", first)
	p.pass(t, true)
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
	p.pass(t, true)
	keeps("after a refused read", second)
	p.refusal = 0
	p.passAt(t, true, time.Now().Add(time.Hour))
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
	p.updated = firstSourceMerged.Add(time.Minute).Format(time.RFC3339)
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
			p.pass(t, false)
			if got := p.reads.Load() - asked; got != tc.reads {
				t.Errorf("a push and a pass asked GitHub %d times, want %d", got, tc.reads)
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
				unread: tc.refused, refused: tc.refused, readHead: first, owed: pushedHead, inSwitch: true,
			})
			p.requireHidden(t, "after the push", tc.refused)

			p.refusal = 0
			p.passAt(t, true, time.Now().Add(time.Hour))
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
				want = itemWordsState{unread: true, refused: true, inSwitch: true}
			}
			p.requireWords(t, "after its event", want)
			p.requireHidden(t, "after its event", !tc.whole)
		})
	}
}

func TestAPassStoresAnObservedPullRequestThatStaysHidden(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, branch string
		missing      bool
	}{
		{"its branch names a hidden issue", strings.ToLower(hiddenIssue), false},
		{"GitHub holds no such pull request", "work", true},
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
			p.requireWords(t, "queued", itemWordsState{unread: true, inPass: true, inSwitch: true})
			for pass := range 2 {
				p.pass(t, false)
				if reads, commits := p.reads.Load(), p.commitReads.Load(); reads != 1 || commits != 0 {
					t.Errorf("after pass %d GitHub was asked %d times, %d of them for commits, want once for the pull request alone", pass+1, reads, commits)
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
