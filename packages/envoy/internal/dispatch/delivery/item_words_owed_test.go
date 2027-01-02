package delivery

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

const pushedHead = "5555555555555555555555555555555555555555"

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

// TestAnEventWithoutAReaderAddsItsKeysAndTakesNone: where Dispatch has no GitHub reader, it stores a pull request from its
// event alone. A key in the event's body counts from then on, and the keys that a reader found before stay. That also holds
// where a repository was made again under its name, and its new pull request has the number of the older one. An event whose
// commits are read shows the pull request again. So does one without a reader where the row holds the keys of every commit of
// the same head and base, because the words are all known then.
func TestAnEventWithoutAReaderAddsItsKeysAndTakesNone(t *testing.T) {
	t.Parallel()
	const named = "The work follows " + hiddenIssue + "."
	for _, tc := range []struct {
		name                 string
		read, edited, stated string
		madeAgain, stored    bool
	}{
		{name: "the event names the issue", stated: named},
		{name: "the event names the issue after a reader stored the keys of every commit", stated: named, stored: true},
		{name: "a reader stored the keys of every commit and then found the issue", edited: named, stored: true},
		{name: "a reader found the issue", read: named},
		{name: "the event names the issue in a repository made again", stated: named, madeAgain: true},
		{name: "a reader found the issue before the repository was made again", read: named, madeAgain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newChangingPull(t, firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}})
			p.body = tc.read
			p.event(t, "opened")
			p.recordRun(t, unreadRemovalNumber)
			if tc.stored {
				claimMarkExec(t, p.pool, `update pull_request_heads set commit_keys_head = head_sha, commit_keys_base = base_ref,
					commit_keys = '{}', commit_trailer_keys = '{}', commit_keys_version = $3 where repo = $1 and number = $2`,
					gadgetsRepo, unreadRemovalNumber, attributiontext.Version)
				p.drain(t)
			}
			if tc.edited != "" {
				p.body, p.updated = tc.edited, firstSourceMerged.Add(time.Minute).Format(time.RFC3339)
				p.event(t, "edited")
			}
			p.requireHidden(t, "once a reader read it", tc.read != "" || tc.edited != "")

			repositoryID, pullID := testRepositoryID(gadgetsRepo), testPullRequestID(gadgetsRepo, unreadRemovalNumber)
			if tc.madeAgain {
				repositoryID, pullID = repositoryID+1, pullID+1
				claimMarkExec(t, p.pool, `update project_repository_ids set repository_id = $1 where lower(repo) = $2`, repositoryID, gadgetsRepo)
			}
			later := func(in *Intake, action, body string, after time.Duration) {
				t.Helper()
				p.body, p.updated = body, firstSourceMerged.Add(after).Format(time.RFC3339)
				pull := p.json()
				pull["id"] = pullID
				pull["base"].(map[string]any)["repo"].(map[string]any)["id"] = repositoryID
				payload := envelopePayload(t, map[string]any{
					"action": action, "repository": map[string]any{"full_name": gadgetsRepo}, "pull_request": pull,
				})
				if _, err := in.recordPullRequestHead(p.ctx, payload, unreadRemovalNumber); err != nil {
					t.Fatalf("record the %s event: %v", action, err)
				}
				requirePullProviderIDs(t, p.ctx, p.pool, gadgetsRepo, unreadRemovalNumber, repositoryID, pullID)
			}
			asked, readerless := p.reads.Load(), newPullIntake(tuningFor(t), nil, IntakeDeps{Pool: p.pool, Attributor: NewAttributor()})
			later(readerless, "edited", tc.stated, time.Hour)
			p.requireHidden(t, "after an event without a reader", tc.stated != "" || !tc.stored)
			later(readerless, "edited", "", 2*time.Hour)
			p.requireHidden(t, "after an event without a reader that names no issue", !tc.stored)
			if reads := p.reads.Load(); reads != asked {
				t.Errorf("the events without a reader asked GitHub %d times", reads-asked)
			}

			later(p.intake, "edited", "", 3*time.Hour)
			p.requireHidden(t, "once every word was read without the issue", false)
		})
	}
}

// TestAnEventWhoseCommitsAreNotReadKeepsWhatItsBodyLeadsTo sends an event while GitHub gives no commits. A reader without
// HIDE does not see the pull request whose body names an issue of HIDE, or cites a GitHub issue that one links later. The event of
// a body without either, whose commits are read, shows it again.
func TestAnEventWhoseCommitsAreNotReadKeepsWhatItsBodyLeadsTo(t *testing.T) {
	t.Parallel()
	const cited = "https://github.com/acme/gadgets/issues/60"
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests, http.StatusBadGateway} {
		for _, tc := range []struct {
			name, body   string
			keys, issues []string
			edited       bool
		}{
			{name: "opened with a key", body: "The work follows " + hiddenIssue + ".", keys: []string{hiddenIssue}},
			{name: "opened with a citation", body: "Closes " + cited + ".", issues: []string{cited}},
			{name: "edited to a key", body: "The work follows " + hiddenIssue + ".", keys: []string{hiddenIssue}, edited: true},
			{name: "edited to a citation", body: "Closes " + cited + ".", issues: []string{cited}, edited: true},
		} {
			t.Run(fmt.Sprintf("%s, %d", tc.name, status), func(t *testing.T) {
				t.Parallel()
				p := newChangingPull(t, firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}})
				action := "opened"
				if tc.edited {
					p.event(t, action)
					p.recordRun(t, unreadRemovalNumber)
					p.requireHidden(t, "before the edit", false)
					action = "edited"
				}
				p.body, p.refusal, p.updated = tc.body, status, firstSourceMerged.Add(time.Hour).Format(time.RFC3339)
				p.event(t, action)
				if !tc.edited {
					p.recordRun(t, unreadRemovalNumber)
				}
				p.link(t, hiddenIssue, cited)
				p.drain(t)
				p.requireHidden(t, "without its commits", true)
				var keys, issues []string
				if err := p.pool.QueryRow(p.ctx, `select own_issue_keys, own_cited_issues from pull_request_items where repo = $1 and number = $2`,
					p.key.Repo, p.key.Number).Scan(&keys, &issues); err != nil || !slices.Equal(keys, tc.keys) || !slices.Equal(issues, tc.issues) {
					t.Errorf("the item keeps the keys %q and the citations %q, %v; want %q and %q", keys, issues, err, tc.keys, tc.issues)
				}

				p.body, p.refusal, p.updated = "", 0, firstSourceMerged.Add(2*time.Hour).Format(time.RFC3339)
				p.event(t, "edited")
				p.requireHidden(t, "once every word was read without it", false)
			})
		}
	}
}

func TestAnEventReadsOnlyACommitListThatProvesItselfWhole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		merged  bool
		commits int
		whole   bool
	}{
		{"a merged pull request with fewer commits than the list holds", true, pullRequestCommitsLimit - 1, true},
		{"a merged pull request whose commits fill the list", true, pullRequestCommitsLimit, false},
		{"a merged pull request with more commits than the list holds", true, pullRequestCommitsLimit + 1, false},
		{"an open one, whose commits a comparison gives", false, pullRequestCommitsLimit + 1, false},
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
				want = itemWordsState{unread: true, inSwitch: true}
			}
			p.requireWords(t, "after its event", want)
			p.requireHidden(t, "after its event", !tc.whole)

			p.pass(t, true)
			p.requireWords(t, "after a read that knows the number of commits", itemWordsState{readHead: p.sha})
			p.requireHidden(t, "after a read that knows the number of commits", false)
		})
	}
}

func TestAnEventWithACutListKeepsTheKeysOfItsCommits(t *testing.T) {
	t.Parallel()
	commits := slices.Repeat([]string{"feat: work"}, pullRequestCommitsLimit)
	commits[0] = "feat: work after " + hiddenIssue
	p := newChangingPull(t, firstSourcePull{title: "Work", branch: "work", commits: commits, merged: true})
	p.event(t, "closed")
	var kept []string
	if err := p.pool.QueryRow(t.Context(), `select own_issue_keys from pull_request_items where repo = $1 and number = $2`,
		gadgetsRepo, unreadRemovalNumber).Scan(&kept); err != nil || !slices.Contains(kept, hiddenIssue) {
		t.Errorf("an event with a full list, one commit of which names %s, keeps the keys %v, %v", hiddenIssue, kept, err)
	}
}

func TestStoredCommitKeysProveNothingThatTheItemHasNotRead(t *testing.T) {
	t.Parallel()
	commits := slices.Repeat([]string{"feat: work"}, pullRequestCommitsLimit+1)
	p := newChangingPull(t, firstSourcePull{title: "Work", branch: "work", commits: commits})
	p.event(t, "opened")
	p.recordRun(t, unreadRemovalNumber)
	claimMarkExec(t, p.pool, `update pull_request_heads set commit_keys_head = head_sha, commit_keys_base = base_ref,
		commit_keys = '{}', commit_trailer_keys = '{}', commit_keys_version = $3 where repo = $1 and number = $2`,
		gadgetsRepo, unreadRemovalNumber, attributiontext.Version)
	change := func(hours int, title string) {
		t.Helper()
		p.title, p.updated = title, firstSourceMerged.Add(time.Duration(hours)*time.Hour).Format(time.RFC3339)
		asked := p.commitReads.Load()
		p.event(t, "edited")
		if reads := p.commitReads.Load(); reads != asked {
			t.Errorf("the event with the title %q read the commits %d times, want none beside the stored keys", title, reads-asked)
		}
	}
	change(1, "Other work")
	p.requireWords(t, "after an event that took the stored keys", itemWordsState{unread: true, inSwitch: true})
	p.requireHidden(t, "after an event that took the stored keys", true)

	p.pass(t, true)
	p.requireWords(t, "after a whole read", itemWordsState{readHead: p.sha})
	change(2, "More work")
	p.requireWords(t, "after an event that took the keys of the whole read", itemWordsState{readHead: p.sha})
	p.requireHidden(t, "after an event that took the keys of the whole read", false)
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

func TestADeliveryRowIsNoProofThatEveryCommitWasRead(t *testing.T) {
	t.Parallel()
	for _, state := range []struct {
		name                    string
		head, dropHead, dropRow bool
	}{
		{"beside its head row", true, false, false},
		{"alone", false, false, false},
		{"once its head row is deleted", true, true, false},
		{"once it is deleted itself", false, false, true},
		{"once both rows are deleted", true, true, true},
	} {
		for _, oldest := range []struct {
			name, message string
			hidden        bool
		}{{"names a hidden issue", "feat: work\n\nDispatch: " + hiddenIssue, true}, {"names nobody", "feat: work", false}} {
			t.Run("the row "+state.name+", and the commit that it lacks "+oldest.name, func(t *testing.T) {
				t.Parallel()
				rig := newUnreadRemovalRig(t)
				pull := firstSourcePull{title: "Work", branch: "work", merged: true, commits: []string{oldest.message, "feat: the rest"}}
				if state.head {
					rig.storeMergedHead(t, pull)
				}
				listed := pull
				listed.commits = pull.commits[1:]
				storeFirstSourceDelivery(t, rig.ctx, rig.pool, unreadRemovalNumber, listed, nil)
				rig.drain(t)
				rig.recordRun(t, unreadRemovalNumber)
				if state.dropHead {
					rig.removeHead(t)
				}
				if state.dropRow {
					if left, err := DeletePullRequest(rig.ctx, rig.pool, DeliverySettings{}, gadgetsRepo, unreadRemovalNumber, time.Now().Add(time.Hour)); err != nil || left {
						t.Fatalf("delete the delivery row: left %t, %v", left, err)
					}
				}
				rig.requireHidden(t, "before Dispatch has read it, with the marks open", true)
				rig.drain(t)
				rig.requireHidden(t, "before Dispatch has read it", true)
				rig.requireWordsUnread(t, "before Dispatch has read it", true)

				if err := rig.read(rig.serve(t, &pull, nil)); err != nil {
					t.Fatal(err)
				}
				rig.requireWordsUnread(t, "once Dispatch has read it", false)
				rig.requireHidden(t, "once Dispatch has read it", oldest.hidden)
			})
		}
	}
}

func TestADeliveryRowTakesNoClaimOfAnEarlierRead(t *testing.T) {
	t.Parallel()
	rig := newUnreadRemovalRig(t)
	pull := firstSourcePull{title: "Work", branch: "work", merged: true, commits: []string{"feat: work\n\nDispatch: " + hiddenIssue, "feat: the rest"}}
	rig.storeMergedHead(t, pull)
	rig.drain(t)
	if err := rig.read(rig.serve(t, &pull, nil)); err != nil {
		t.Fatal(err)
	}
	claimMarkExec(t, rig.pool, `update pull_request_heads set head_sha = $3 where repo = $1 and number = $2`, gadgetsRepo, unreadRemovalNumber, pushedHead)
	pull.commits = pull.commits[1:]
	storeFirstSourceDelivery(t, rig.ctx, rig.pool, unreadRemovalNumber, pull, nil)
	rig.drain(t)
	rig.recordRun(t, unreadRemovalNumber)
	rig.requireHidden(t, "with a delivery row that lacks the commit that was read", true)
	requireAnswerItemUse(t, readAnswerItemUse(t, rig.itemProtectionRig, unreadRemovalNumber, HeadAnswers{},
		[]string{deliveryProject, "GDGT", "HIDE"}, false), PullRequestItemUse{TargetProjectKeys: []string{"HIDE"}})
}

func (r *unreadRemovalRig) storeMergedHead(t *testing.T, pull firstSourcePull) {
	t.Helper()
	if err := UpsertPullRequestHead(r.ctx, r.pool, nil, PullRequestHead{
		Repo: gadgetsRepo, Number: unreadRemovalNumber, HeadSHA: firstSourceHead(unreadRemovalNumber), HeadRef: pull.branch, BaseRef: "main",
		State: "merged", AttributionSource: string(sourceNone), AttributionComplete: true, Title: pull.title,
		URL: firstSourceURL(unreadRemovalNumber), EventAt: &firstSourceMerged, MergedAt: &firstSourceMerged,
	}); err != nil {
		t.Fatal(err)
	}
}

func (r *unreadRemovalRig) requireWordsUnread(t *testing.T, when string, want bool) {
	t.Helper()
	var unread bool
	if err := r.pool.QueryRow(r.ctx, `select item_words_unread from pull_request_items where repo = $1 and number = $2`,
		gadgetsRepo, unreadRemovalNumber).Scan(&unread); err != nil {
		t.Fatal(err)
	}
	if unread != want {
		t.Errorf("%s, its words are unread: %t, want %t", when, unread, want)
	}
}

func TestAKeyThatALaterListLacksCountsUntilAWholeRead(t *testing.T) {
	t.Parallel()
	p := newChangingPull(t, firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}})
	p.event(t, "opened")
	p.recordRun(t, unreadRemovalNumber)
	p.requireHidden(t, "read whole", false)
	listAt := func(head string, keys ...string) {
		t.Helper()
		keys = append([]string{}, keys...)
		claimMarkExec(t, p.pool, `update pull_request_heads set head_sha = $3, commit_keys_head = $3, commit_keys_base = base_ref,
			commit_keys = $4, commit_trailer_keys = '{}', commit_keys_version = $5 where repo = $1 and number = $2`,
			p.key.Repo, p.key.Number, head, keys, attributiontext.Version)
		p.drain(t)
	}
	const second, third, fourth = "2222222222222222222222222222222222222222", "3333333333333333333333333333333333333333", "4444444444444444444444444444444444444444"

	listAt(second, hiddenIssue)
	p.requireHidden(t, "with the key in the list of the second head", true)
	listAt(third)
	p.requireHidden(t, "with a list of the third head that lacks the key", true)

	p.sha, p.updated = third, firstSourceMerged.Add(time.Hour).Format(time.RFC3339)
	p.pass(t, true)
	p.requireWords(t, "with the third head read whole", itemWordsState{readHead: third})
	p.requireHidden(t, "with the third head read whole", false)
	listAt(fourth)
	p.requireHidden(t, "with a list of the fourth head", false)
}
