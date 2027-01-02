//go:build testhooks

package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestReconcileReadsObservedPullRequestWordsEvenWhenLinksDecide(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, citation string
		existing       bool
		body           string
		commits        []string
	}{
		{name: "queued pull request with an exact link"},
		{name: "existing head with an exact link and unread commits", existing: true},
		{name: "existing head with a cited issue link and unread commits", existing: true, citation: "https://github.com/acme/gadgets/issues/60"},
		{name: "body words behind an exact link", body: "Work.\n\nDispatch: HIDE-1", commits: []string{"feat: work"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			const number = 781
			pull := firstSourcePull{title: "Work", branch: "work", body: tc.body, commits: []string{"feat: work\n\nDispatch: HIDE-1"}}
			if tc.commits != nil {
				pull.commits = tc.commits
			}
			link := firstSourceURL(number)
			if tc.citation != "" {
				link, pull.body = tc.citation, "Closes "+tc.citation+"."
			}
			rig.link(t, rig.own, link)
			fake := newFakeGitHub(t)
			reads := serveFirstSourcePull(t, fake, number, &pull)
			client := fake.newTestClient()
			attributor := NewAttributor()
			if tc.existing {
				if err := attributor.RefreshPullRequestHead(rig.ctx, rig.pool, client, nil, nil, gadgetsRepo, number, time.Now()); err != nil {
					t.Fatalf("ordinary refresh: %v", err)
				}
				if got := reads.Load(); got != 0 {
					t.Fatalf("the fixture's ordinary link-decided refresh read commits %d times, want 0", got)
				}
			}
			if err := QueueObservedPullRequest(rig.ctx, rig.pool, gadgetsRepo, number); err != nil {
				t.Fatalf("queue observed pull request: %v", err)
			}
			reconcile := NewReconcile(rig.pool, client, nil, attributor)
			reconcile.readsEveryWord = true
			if err := reconcile.reconcilePullRequestHeads(rig.ctx, time.Now()); err != nil {
				t.Fatalf("reconcile observed pull request: %v", err)
			}
			if got := reads.Load(); got != 1 {
				t.Errorf("commit-list reads = %d, want 1 even when a link decides attribution", got)
			}
			var unread bool
			var commits []string
			if err := rig.pool.QueryRow(rig.ctx, `
				select item_claims_unread, array(select jsonb_array_elements_text(own_inputs->'inputs'->'CommitKeys'))
				from pull_request_items where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&unread, &commits); err != nil {
				t.Fatalf("read completed input evidence: %v", err)
			}
			if unread {
				t.Error("completed input evidence remains unread")
			}
			if tc.commits == nil && !slices.Contains(commits, hiddenIssue) {
				t.Errorf("completed commit inputs %v omit %s", commits, hiddenIssue)
			}
			for _, reader := range []struct {
				projects []string
				hidden   bool
			}{
				{[]string{deliveryProject, "GDGT"}, true},
				{[]string{deliveryProject, "GDGT", "HIDE"}, false},
			} {
				use, err := ReadGitHubItemUse(rig.ctx, rig.pool, gadgetsRepo, "number", fmt.Sprint(number), reader.projects, false, true)
				if err != nil || use.Hidden != reader.hidden || use.UnobservedKind {
					t.Errorf("after complete reconcile, projects=%v use=%+v err=%v, want hidden=%t and known kind", reader.projects, use, err, reader.hidden)
				}
			}
			queued, err := ListObservedUnreadPullRequests(rig.ctx, rig.pool, 10, time.Now(), true)
			if err != nil || slices.Contains(queued, PullRequestKey{Repo: gadgetsRepo, Number: number}) {
				t.Errorf("completed item remains queued: %+v, %v", queued, err)
			}
			var deliveries int
			if err := rig.pool.QueryRow(rig.ctx, `select count(*) from delivery_pull_requests where lower(repo) = $1 and number = $2`, gadgetsRepo, number).Scan(&deliveries); err != nil || deliveries != 0 {
				t.Errorf("open PR repair fabricated %d delivery rows, err=%v, want 0", deliveries, err)
			}
		})
	}
}

func TestReconcileKeepsObservedPullRequestUnreadWhenCommitReadFails(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const number = 782
	rig.link(t, rig.own, firstSourceURL(number))
	fake := newFakeGitHub(t)
	pull := firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}}
	var refuse atomic.Bool
	refuse.Store(true)
	serveFirstSourcePullWith(t, fake, number, &pull, func(w http.ResponseWriter) bool {
		if !refuse.Load() {
			return false
		}
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
		return true
	})
	if err := QueueObservedPullRequest(rig.ctx, rig.pool, gadgetsRepo, number); err != nil {
		t.Fatal(err)
	}
	r := NewReconcile(rig.pool, fake.newTestClient(), nil, NewAttributor())
	r.readsEveryWord = true
	now := time.Now()
	if err := r.reconcilePullRequestHeads(rig.ctx, now); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	var unread, absentInputs bool
	if err := rig.pool.QueryRow(rig.ctx, `select item_claims_unread, own_inputs is null from pull_request_items where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&unread, &absentInputs); err != nil {
		t.Fatal(err)
	}
	if !unread || !absentInputs {
		t.Errorf("failed complete read left unread=%t absentInputs=%t, want both true", unread, absentInputs)
	}
	refuse.Store(false)
	if err := r.reconcilePullRequestHeads(rig.ctx, now.Add(15*time.Minute)); err != nil {
		t.Fatalf("retry reconcile: %v", err)
	}
	if err := rig.pool.QueryRow(rig.ctx, `select item_claims_unread, own_inputs is null from pull_request_items where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&unread, &absentInputs); err != nil {
		t.Fatal(err)
	}
	if unread || absentInputs {
		t.Errorf("successful retry left unread=%t absentInputs=%t, want both false", unread, absentInputs)
	}
}

func TestOnlyAListOfEveryCommitIsWhole(t *testing.T) {
	t.Parallel()
	const head = "1111111111111111111111111111111111111111"
	for _, tc := range []struct {
		name             string
		stated, listed   int
		compared, merged bool
		paged            bool
		last             string
		want             bool
	}{
		{name: "GitHub's list of an open one", stated: 3, listed: 3, last: head, want: true},
		{name: "GitHub's list of a merged one, in pages", stated: 250, listed: 250, merged: true, paged: true, last: head, want: true},
		{name: "GitHub's list of an open one, in pages, which can be of two heads", stated: 250, listed: 250, paged: true, last: head},
		{name: "GitHub's list, which ends at the newest 250", stated: 251, listed: 250, merged: true, paged: true, last: head},
		{name: "GitHub's list of another head", stated: 3, listed: 3, last: "other"},
		{name: "GitHub's list of a merged one, of another head", stated: 3, listed: 3, merged: true, last: "other"},
		{name: "GitHub's list of an unstated number", listed: 249, merged: true, paged: true, last: head, want: true},
		{name: "GitHub's list of an unstated number, which fills it", listed: 250, merged: true, paged: true, last: head},
		{name: "an empty list"},
		{name: "a comparison of an open one", stated: 500, listed: 500, compared: true, paged: true, last: head, want: true},
		{name: "a comparison of a merged one", stated: 500, listed: 500, compared: true, merged: true, paged: true, last: head, want: true},
		{name: "a comparison of an open one that ends after its last page", stated: 501, listed: 500, compared: true, paged: true, last: "other"},
		{name: "a comparison of a merged one that ends after its last page", stated: 501, listed: 500, compared: true, merged: true, paged: true, last: "other"},
		{name: "a comparison of an open one whose base holds a commit", stated: 3, listed: 2, compared: true, last: head},
		{name: "a comparison of a merged one whose base holds a commit", stated: 3, listed: 2, compared: true, merged: true, last: head},
		{name: "a comparison of an unstated number", listed: 2, compared: true, last: head},
	} {
		at := commitHead{sha: head, base: "main", commits: tc.stated, merged: tc.merged, baseRead: true}
		list := githubapp.CommitList{Messages: make([]string, tc.listed), Last: tc.last, FirstPageOnly: !tc.paged}
		if got := at.whole(list, tc.compared); got != tc.want {
			t.Errorf("%s is whole: %t, want %t", tc.name, got, tc.want)
		}
	}
}

func TestReconcileCompletesObservedInputsOnlyFromAWholeCommitList(t *testing.T) {
	t.Parallel()
	const number = 786
	for _, tc := range []struct {
		name     string
		merged   bool
		commits  int
		baseHeld int
		complete bool
	}{
		{"a merged pull request whose list holds 250 commits", true, 250, 250, true},
		{"a merged pull request with one commit more than its list holds", true, 251, 0, true},
		{"a merged pull request with one commit more than its list holds, one of them in its base", true, 251, 1, false},
		{"a merged pull request with one commit more than its comparison pages", true, 501, 0, false},
		{"an open pull request whose comparison fills its last page", false, 500, 0, true},
		{"an open pull request with one of its commits in its base", false, 101, 1, false},
		{"an open pull request with one commit more than its comparison pages", false, 501, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			rig.link(t, rig.own, firstSourceURL(number))
			commits := make([]any, tc.commits)
			for index := range commits {
				commits[index] = map[string]any{"sha": fmt.Sprintf("%040x", index+1), "commit": map[string]any{"message": "feat: work"}}
			}
			commits[0].(map[string]any)["commit"] = map[string]any{"message": "feat: work\n\nDispatch: HIDE-1"}
			commits[len(commits)-1].(map[string]any)["sha"] = firstSourceHead(number)
			page := func(w http.ResponseWriter, r *http.Request, commits []any) []any {
				number, err := strconv.Atoi(r.URL.Query().Get("page"))
				if err != nil {
					t.Errorf("read the page of %s: %v", r.URL, err)
					return nil
				}
				end := min(number*100, len(commits))
				if end < len(commits) {
					w.Header().Set("Link", fmt.Sprintf(`<%s?per_page=100&page=%d>; rel="next"`, githubtest.URL(r, r.URL.Path), number+1))
				}
				return commits[(number-1)*100 : end]
			}
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/acme/gadgets/pulls/786", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, firstSourcePullJSON(number, firstSourcePull{
					title: "Work", branch: "work", merged: tc.merged, commits: make([]string, tc.commits),
				}))
			})
			fake.handle("GET /repos/acme/gadgets/pulls/786/commits", func(w http.ResponseWriter, r *http.Request) {
				mustEncode(t, w, page(w, r, commits[max(0, len(commits)-250):]))
			})
			fake.handle("GET /repos/acme/gadgets/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
				mustEncode(t, w, map[string]any{"commits": page(w, r, commits[tc.baseHeld:])})
			})
			if err := QueueObservedPullRequest(rig.ctx, rig.pool, gadgetsRepo, number); err != nil {
				t.Fatal(err)
			}
			reconcile := NewReconcile(rig.pool, fake.newTestClient(), nil, NewAttributor())
			err := reconcile.readObservedItemClaims(rig.ctx, PullRequestKey{Repo: gadgetsRepo, Number: number}, time.Now(), newCallBudget(attributionBackfillCalls))
			if (err == nil) != tc.complete {
				t.Fatalf("the read answered %v, want it complete: %t", err, tc.complete)
			}
			var saved bool
			if err := rig.pool.QueryRow(rig.ctx, `select own_inputs is not null from pull_request_items where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&saved); err != nil || saved != tc.complete {
				t.Errorf("the read saved its inputs: %t, %v; want %t", saved, err, tc.complete)
			}
			for _, reader := range []struct {
				projects []string
				hidden   bool
			}{
				{[]string{deliveryProject, "GDGT"}, true},
				{[]string{deliveryProject, "GDGT", "HIDE"}, !tc.complete},
			} {
				use, err := ReadGitHubItemUse(rig.ctx, rig.pool, gadgetsRepo, "number", strconv.Itoa(number), reader.projects, false, true)
				if err != nil || use.Hidden != reader.hidden {
					t.Errorf("a reader of %v gets %+v, %v; want hidden %t", reader.projects, use, err, reader.hidden)
				}
			}
		})
	}
}

func TestRetainedItemClaimsDropRemovedLinksWithoutDroppingOwnWords(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const number = 783
	pull := firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work\n\nDispatch: HIDE-1"}}
	rig.link(t, rig.own, firstSourceURL(number))
	fake := newFakeGitHub(t)
	serveFirstSourcePull(t, fake, number, &pull)
	if err := QueueObservedPullRequest(rig.ctx, rig.pool, gadgetsRepo, number); err != nil {
		t.Fatal(err)
	}
	r := NewReconcile(rig.pool, fake.newTestClient(), nil, NewAttributor())
	r.readsEveryWord = true
	if err := r.reconcilePullRequestHeads(rig.ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(rig.ctx, `delete from pull_request_heads where lower(repo) = $1 and number = $2`, gadgetsRepo, number); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(rig.ctx, `delete from issue_external_links where issue_key = $1 and url = $2`, rig.own, firstSourceURL(number)); err != nil {
		t.Fatal(err)
	}
	rig.settle(t)
	var claims []string
	if err := rig.pool.QueryRow(rig.ctx, `select item_claim_issue_keys from pull_request_items where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&claims); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(claims, rig.own) || !slices.Contains(claims, hiddenIssue) {
		t.Errorf("retained claims after link removal = %v, want own-word %s but not removed link %s", claims, hiddenIssue, rig.own)
	}
}

func TestReconcileDoesNotCompleteObservedInputsAtAnOvertakenHead(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const number = 784
	pull := firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}}
	rig.link(t, rig.own, firstSourceURL(number))
	newer := firstSourceMerged.Add(time.Minute)
	if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, PullRequestHead{
		Repo: gadgetsRepo, Number: number, HeadSHA: firstSourceHead(number), HeadRef: "work", BaseRef: "main",
		Title: "Work", URL: firstSourceURL(number), State: "open", EventAt: &firstSourceMerged,
		IssueKey: &rig.own, AttributionSource: "external_link", AttributionComplete: true, CheckedAt: &firstSourceMerged,
	}); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	serveFirstSourcePullWith(t, fake, number, &pull, func(http.ResponseWriter) bool {
		if _, err := rig.pool.Exec(rig.ctx, `update pull_request_heads set head_sha = $3, event_at = $4 where repo = $1 and number = $2`,
			gadgetsRepo, number, firstSourceHead(number+1), newer); err != nil {
			t.Errorf("advance concurrent head: %v", err)
		}
		return false
	})
	r := NewReconcile(rig.pool, fake.newTestClient(), nil, NewAttributor())
	err := r.readObservedItemClaims(rig.ctx, PullRequestKey{Repo: gadgetsRepo, Number: number}, time.Now(), newCallBudget(attributionBackfillCalls))
	if err == nil {
		t.Fatal("overtaken input read returned no error")
	}
	var head string
	var unread, absentInputs bool
	if err := rig.pool.QueryRow(rig.ctx, `
		select h.head_sha, i.item_claims_unread, i.own_inputs is null
		from pull_request_heads h join pull_request_items i on i.repo = lower(h.repo) and i.number = h.number
		where h.repo = $1 and h.number = $2`, gadgetsRepo, number).Scan(&head, &unread, &absentInputs); err != nil {
		t.Fatal(err)
	}
	if head != firstSourceHead(number+1) || !unread || !absentInputs {
		t.Errorf("overtaken read left head=%s unread=%t absentInputs=%t, want newer head and no completion", head, unread, absentInputs)
	}
}

// TestAPassThatLostItsLeaseStoresNoWordsThatItRead lets another process take the lease over between a read of GitHub and the write
// of what it answered. The other process leaves the head unread, as a new link does, and only the next read may end that.
func TestAPassThatLostItsLeaseStoresNoWordsThatItRead(t *testing.T) {
	t.Parallel()
	const number = 787
	for _, tc := range []struct {
		name   string
		fenced bool
	}{
		{"with the fence of its lease", true},
		{"control: without a fence", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			pull := firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}}
			rig.link(t, rig.own, firstSourceURL(number))
			if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, PullRequestHead{
				Repo: gadgetsRepo, Number: number, HeadSHA: firstSourceHead(number), HeadRef: "work", BaseRef: "main",
				Title: "Work", URL: firstSourceURL(number), State: "open", EventAt: &firstSourceMerged,
				IssueKey: &rig.own, AttributionSource: "external_link", AttributionComplete: true, CheckedAt: &firstSourceMerged,
			}); err != nil {
				t.Fatal(err)
			}
			ctx := rig.ctx
			if tc.fenced {
				fence, err := duty.AdvanceGeneration(ctx, rig.pool, deliveryReconcileLease)
				if err != nil {
					t.Fatalf("take the generation of the lease: %v", err)
				}
				fenced, end := duty.WithFence(ctx, fence)
				defer end()
				ctx = fenced
			}
			fake := newFakeGitHub(t)
			serveFirstSourcePullWith(t, fake, number, &pull, func(http.ResponseWriter) bool {
				if _, err := duty.AdvanceGeneration(rig.ctx, rig.pool, deliveryReconcileLease); err != nil {
					t.Errorf("take the lease over: %v", err)
				}
				if _, err := rig.pool.Exec(rig.ctx, `update pull_request_heads set checked_at = null where repo = $1 and number = $2`, gadgetsRepo, number); err != nil {
					t.Errorf("leave the head unread: %v", err)
				}
				return false
			})
			r := NewReconcile(rig.pool, fake.newTestClient(), nil, NewAttributor())
			err := r.readObservedItemClaims(ctx, PullRequestKey{Repo: gadgetsRepo, Number: number}, time.Now(), newCallBudget(attributionBackfillCalls))
			if tc.fenced && !errors.Is(err, duty.ErrFenced) || !tc.fenced && err != nil {
				t.Fatalf("the late write answered %v, want it refused by the fence: %t", err, tc.fenced)
			}
			var unread, absentInputs bool
			if err := rig.pool.QueryRow(rig.ctx, `
				select h.checked_at is null, i.own_inputs is null
				from pull_request_heads h join pull_request_items i on i.repo = lower(h.repo) and i.number = h.number
				where h.repo = $1 and h.number = $2`, gadgetsRepo, number).Scan(&unread, &absentInputs); err != nil {
				t.Fatal(err)
			}
			if unread != tc.fenced || absentInputs != tc.fenced {
				t.Errorf("after the late write the head is unread: %t, and its words are not stored: %t; want both %t", unread, absentInputs, tc.fenced)
			}
		})
	}
}

// TestARefusedReadLeavesTheKeyOfItsRequestUnmarked refreshes a head within a keyed request, whose key is marked by the step that
// each of its transactions takes at its commit. What GitHub refuses is stored before the request's own write, so a key marked by
// it would answer a repeat for a write that nobody made.
func TestARefusedReadLeavesTheKeyOfItsRequestUnmarked(t *testing.T) {
	t.Parallel()
	const number = 788
	rig := newItemProtectionRig(t)
	rig.link(t, rig.own, firstSourceURL(number))
	if err := QueueObservedPullRequest(rig.ctx, rig.pool, gadgetsRepo, number); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/gadgets/pulls/788", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
	marks := 0
	keyed := store.WithBeforeCommit(rig.ctx, func(context.Context, pgx.Tx) error {
		marks++
		return nil
	})
	if err := NewAttributor().RefreshPullRequestHead(keyed, rig.pool, fake.newTestClient(), nil, nil, gadgetsRepo, number, time.Now()); err != nil {
		t.Fatalf("refresh the head that GitHub refuses: %v", err)
	}
	var refused bool
	if err := rig.pool.QueryRow(rig.ctx, `select item_claims_gone_since is not null from pull_request_items where repo = $1 and number = $2`,
		gadgetsRepo, number).Scan(&refused); err != nil {
		t.Fatal(err)
	}
	if !refused || marks != 0 {
		t.Errorf("the refusal is stored: %t, and marked the key %d times; want it stored and the key unmarked", refused, marks)
	}
	if err := pgx.BeginFunc(keyed, rig.pool, func(tx pgx.Tx) error {
		return refuseItemWords(keyed, tx, gadgetsRepo, refreshItemClaims, number, time.Now())
	}); err != nil || marks != 1 {
		t.Errorf("control: the same write in a transaction of the request marked the key %d times, %v; want once", marks, err)
	}
}

func TestARefusedReadReachesItsItemFromEachSpelling(t *testing.T) {
	t.Parallel()
	for _, repo := range []string{"Acme/Gadgets", "Acme/Gadgets.git"} {
		t.Run(repo, func(t *testing.T) {
			t.Parallel()
			const number = 789
			rig := newItemProtectionRig(t)
			if err := QueueObservedPullRequest(rig.ctx, rig.pool, repo, number); err != nil {
				t.Fatal(err)
			}
			fake := newFakeGitHub(t)
			fake.handle("GET /repos/"+repo+"/pulls/789", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) })
			if err := NewAttributor().RefreshPullRequestHead(rig.ctx, rig.pool, fake.newTestClient(), nil, nil, repo, number, time.Now()); err != nil {
				t.Fatalf("refresh the head that GitHub refuses: %v", err)
			}
			var refused, deferred bool
			if err := rig.pool.QueryRow(rig.ctx, `select item_claims_gone_since is not null, item_claims_retry_after is not null
				from pull_request_items where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&refused, &deferred); err != nil {
				t.Fatal(err)
			}
			if !refused || !deferred {
				t.Errorf("the item stores the refusal: %t, and waits to be read again: %t; want both", refused, deferred)
			}
		})
	}
}

func TestAWordReadKeepsTheSpellingOfTheHeadItStores(t *testing.T) {
	t.Parallel()
	const number = 790
	for _, tc := range []struct {
		name, given, item, want string
		stored                  bool
	}{
		{"a head stored with .git", "Acme/Gadgets.git", "acme/gadgets", "Acme/Gadgets.git", true},
		{"a queued name", "Acme/Gadgets.git", "acme/gadgets", "acme/gadgets", false},
		{"a queued name with a repeated suffix", "Acme/Gadgets.git.git", "acme/gadgets.git", "acme/gadgets.git.git", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			if tc.stored {
				rig.spelledHead(t, tc.given, number, "stored", rig.own)
				rig.settle(t)
			} else if err := QueueObservedPullRequest(rig.ctx, rig.pool, tc.given, number); err != nil {
				t.Fatal(err)
			}
			fake := newFakeGitHub(t)
			pull := firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}}
			path := "GET /repos/" + tc.item + "/pulls/790"
			fake.handle(path, func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, firstSourcePullJSON(number, pull)) })
			fake.handle(path+"/commits", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, firstSourceCommitsJSON(number, pull)) })
			r := NewReconcile(rig.pool, fake.newTestClient(), nil, NewAttributor())
			r.readsEveryWord = true
			if err := r.readObservedItemClaims(rig.ctx, PullRequestKey{Repo: tc.item, Number: number}, time.Now(), newCallBudget(attributionBackfillCalls)); err != nil {
				t.Fatal(err)
			}
			var heads []string
			if err := rig.pool.QueryRow(rig.ctx, `select array_agg(repo || ' ' || head_sha order by repo) from pull_request_heads where number = $1`, number).Scan(&heads); err != nil {
				t.Fatal(err)
			}
			if want := []string{tc.want + " " + firstSourceHead(number)}; !slices.Equal(heads, want) {
				t.Errorf("the read stores the heads %q, want %q", heads, want)
			}
			var read string
			if err := rig.pool.QueryRow(rig.ctx, `select coalesce(own_inputs->>'head_sha', '') from pull_request_items where repo = $1 and number = $2 and not item_words_unread`,
				tc.item, number).Scan(&read); err != nil || read != firstSourceHead(number) {
				t.Errorf("the item %s holds the words of %q, %v, want those of the read head", tc.item, read, err)
			}
		})
	}
}

func TestReconcileComparesCommitsWhenTheListDoesNotProveTheObservedHead(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const number = 785
	pull := firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work\n\nDispatch: HIDE-1"}}
	rig.link(t, rig.own, firstSourceURL(number))
	fake := newFakeGitHub(t)
	serveFirstSourcePullWith(t, fake, number, &pull, func(w http.ResponseWriter) bool {
		mustEncode(t, w, []any{map[string]any{"sha": firstSourceHead(number + 1), "commit": map[string]any{"message": "an unrelated later head"}}})
		return true
	})
	var compared atomic.Int32
	fake.handle("GET /repos/acme/gadgets/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		compared.Add(1)
		mustEncode(t, w, map[string]any{"commits": firstSourceCommitsJSON(number, pull)})
	})
	if err := QueueObservedPullRequest(rig.ctx, rig.pool, gadgetsRepo, number); err != nil {
		t.Fatal(err)
	}
	r := NewReconcile(rig.pool, fake.newTestClient(), nil, NewAttributor())
	budget := newCallBudget(attributionBackfillCalls)
	if err := r.readObservedItemClaims(rig.ctx, PullRequestKey{Repo: gadgetsRepo, Number: number}, time.Now(), budget); err != nil {
		t.Fatal(err)
	}
	if got := compared.Load(); got != 1 || budget.spent != 3 {
		t.Errorf("comparison reads=%d spent=%d, want 1 and 3 (payload, list, comparison)", got, budget.spent)
	}
	use, err := ReadGitHubItemUse(rig.ctx, rig.pool, gadgetsRepo, "number", fmt.Sprint(number), []string{deliveryProject, "GDGT"}, false, true)
	if err != nil || !use.Hidden {
		t.Errorf("head-proven commit's hidden issue disappeared: use=%+v err=%v", use, err)
	}
}

func TestReconcileObservedUnreadBackoffAndFairness(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	now := firstSourceMerged.Add(time.Hour)
	const failingRepo, laterRepo = gadgetsRepo, "acme/widgets"
	const failingNumber, laterNumber, freshNumber = 1, 2, 3
	laterURL := func(number int) string {
		return fmt.Sprintf("https://github.com/%s/pull/%d", laterRepo, number)
	}
	rig.link(t, rig.own, firstSourceURL(failingNumber))
	rig.link(t, rig.away, laterURL(laterNumber))
	claimMarkExec(t, rig.pool, `
		insert into pull_request_item_claim_marks (repo, number, head_sha, own_unread)
		select $1, n, 'unread-head-' || n, true from generate_series(1, $2::int) n`,
		failingRepo, attributionBackfillRows)
	if err := settleItemMarks(rig.ctx, rig.pool); err != nil {
		t.Fatal(err)
	}
	if err := QueueObservedPullRequest(rig.ctx, rig.pool, failingRepo, failingNumber); err != nil {
		t.Fatal(err)
	}
	if err := QueueObservedPullRequest(rig.ctx, rig.pool, laterRepo, laterNumber); err != nil {
		t.Fatal(err)
	}
	pull := firstSourcePull{
		title: "Visible work", branch: "work", commits: []string{"feat: ok"},
		headRepo: laterRepo, baseRepo: laterRepo,
	}
	fake := newFakeGitHub(t)
	fake.installationRepos = []string{failingRepo, laterRepo}
	fake.handle("GET /repos/acme/gadgets/pulls/{number}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	serve := func(number int) {
		t.Helper()
		path := fmt.Sprintf("/repos/%s/pulls/%d", laterRepo, number)
		fake.handle("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			payload := firstSourcePullJSON(number, pull)
			payload["html_url"] = laterURL(number)
			mustEncode(t, w, payload)
		})
		fake.handle("GET "+path+"/commits", func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, firstSourceCommitsJSON(number, pull))
		})
	}
	serve(laterNumber)
	r := NewReconcile(rig.pool, fake.newTestClient(), nil, NewAttributor())
	r.readsEveryWord = true
	prefix := make([]PullRequestKey, attributionBackfillRows)
	for index := range prefix {
		prefix[index] = PullRequestKey{Repo: failingRepo, Number: index + 1}
	}
	selected, err := ListObservedUnreadPullRequests(rig.ctx, rig.pool, attributionBackfillRows, now, true)
	if err != nil || !slices.Equal(selected, prefix) {
		t.Fatalf("first batch = %+v, %v, want the failing prefix %+v", selected, err, prefix)
	}
	if err := r.reconcileObservedItemClaims(rig.ctx, now); err != nil {
		t.Fatalf("first reconcile pass: %v", err)
	}
	backedOff := observedUnreadState{
		unread: true, ownUnread: true, goneSince: now, retryAfter: now.Add(15 * time.Minute),
	}
	for _, key := range prefix {
		requireObservedUnreadState(t, rig, key, backedOff)
	}
	later := PullRequestKey{Repo: laterRepo, Number: laterNumber}
	requireObservedUnreadState(t, rig, later, observedUnreadState{unread: true})
	use, err := ReadGitHubItemUse(rig.ctx, rig.pool, failingRepo, "number", "1", []string{deliveryProject, "GDGT"}, false, true)
	if err != nil || !use.Hidden {
		t.Fatalf("backed-off unread item became visible: use=%+v err=%v", use, err)
	}
	queuedNow, err := ListObservedUnreadPullRequests(rig.ctx, rig.pool, attributionBackfillRows+1, now.Add(time.Minute), true)
	if err != nil || !slices.Equal(queuedNow, []PullRequestKey{later}) {
		t.Fatalf("next batch = %+v, %v, want only the later readable item %+v", queuedNow, err, later)
	}

	rig.link(t, rig.away, laterURL(freshNumber))
	if err := QueueObservedPullRequest(rig.ctx, rig.pool, laterRepo, freshNumber); err != nil {
		t.Fatal(err)
	}
	serve(freshNumber)
	fresh := PullRequestKey{Repo: laterRepo, Number: freshNumber}
	wantOrder := append([]PullRequestKey{later, fresh}, prefix...)
	dueOrder, err := ListObservedUnreadPullRequests(rig.ctx, rig.pool, len(wantOrder), now.Add(15*time.Minute), true)
	if err != nil || !slices.Equal(dueOrder, wantOrder) {
		t.Fatalf("fresh-first order at retry_after = %+v, %v, want %+v", dueOrder, err, wantOrder)
	}
	if err := deferObservedItemRead(rig.ctx, rig.pool, fresh, now.Add(-15*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := r.reconcileObservedItemClaims(rig.ctx, now.Add(time.Minute)); err != nil {
		t.Fatalf("second reconcile pass: %v", err)
	}
	for _, key := range []PullRequestKey{later, fresh} {
		requireObservedUnreadState(t, rig, key, observedUnreadState{hasInputs: true})
		use, err := ReadGitHubItemUse(rig.ctx, rig.pool, key.Repo, "number", strconv.Itoa(key.Number), []string{deliveryProject, "GDGT"}, false, true)
		if err != nil || use.Hidden || use.UnobservedKind {
			t.Errorf("completed later item %+v remained unavailable: use=%+v err=%v", key, use, err)
		}
	}
	for _, key := range prefix {
		requireObservedUnreadState(t, rig, key, backedOff)
	}

	if err := deferObservedItemRead(rig.ctx, rig.pool, prefix[0], now.Add(16*time.Minute)); err != nil {
		t.Fatal(err)
	}
	beforeDue, err := ListObservedUnreadPullRequests(rig.ctx, rig.pool, len(prefix), now.Add(32*time.Minute-time.Microsecond), true)
	if err != nil || !slices.Equal(beforeDue, prefix[1:]) {
		t.Fatalf("before the later retry is due = %+v, %v, want %+v", beforeDue, err, prefix[1:])
	}
	wantOrder = append(slices.Clone(prefix[1:]), prefix[0])
	dueOrder, err = ListObservedUnreadPullRequests(rig.ctx, rig.pool, len(prefix), now.Add(32*time.Minute), true)
	if err != nil || !slices.Equal(dueOrder, wantOrder) {
		t.Fatalf("due-time order = %+v, %v, want %+v", dueOrder, err, wantOrder)
	}
}

func TestReconcileObservedUnreadRateLimitDoesNotDeferItem(t *testing.T) {
	t.Parallel()
	rig := newUnreadRemovalRig(t)
	rig.removeUnreadHead(t)
	rig.drain(t)
	now := firstSourceMerged.Add(time.Hour)
	fake := newFakeGitHub(t)
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", unreadRemovalNumber), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	})
	r := NewReconcile(rig.pool, fake.newTestClient(), nil, NewAttributor())
	r.readsEveryWord = true
	err := r.reconcileObservedItemClaims(rig.ctx, now)
	if limited, ok := githubapp.AsRateLimit(err); !ok || limited.Status != http.StatusForbidden || limited.Wait != 10*time.Minute {
		t.Fatalf("rate-limited pass returned %v, want GitHub's 403 limit with a ten-minute wait", err)
	}
	key := PullRequestKey{Repo: gadgetsRepo, Number: unreadRemovalNumber}
	requireObservedUnreadState(t, rig.itemProtectionRig, key, observedUnreadState{unread: true, ownUnread: true})
	rig.requireHidden(t, "after a rate limit", true)
	queued, err := ListObservedUnreadPullRequests(rig.ctx, rig.pool, 1, now, true)
	if err != nil || !slices.Equal(queued, []PullRequestKey{key}) {
		t.Fatalf("rate-limited item left the due batch: %+v, %v", queued, err)
	}
}

// TestAPassReadsItsHeadsAfterALimitOnTheObservedWords: GitHub limits the read of an observed pull request's words. The
// pass still reads the head that is due, and answers the limit.
func TestAPassReadsItsHeadsAfterALimitOnTheObservedWords(t *testing.T) {
	t.Parallel()
	rig := newUnreadRemovalRig(t)
	rig.removeUnreadHead(t)
	rig.drain(t)
	const due = unreadRemovalNumber + 1
	if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, PullRequestHead{
		Repo: gadgetsRepo, Number: due, HeadSHA: firstSourceHead(due), HeadRef: "due", BaseRef: "main",
		Title: "Due", URL: firstSourceURL(due), State: "open", EventAt: &firstSourceMerged,
	}); err != nil {
		t.Fatal(err)
	}
	fake := newFakeGitHub(t)
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", unreadRemovalNumber), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	})
	pull := firstSourcePull{title: "Due", branch: "due", commits: []string{"feat: due"}}
	serveFirstSourcePull(t, fake, due, &pull)
	r := NewReconcile(rig.pool, fake.newTestClient(), nil, NewAttributor())
	r.readsEveryWord = true
	err := r.reconcilePullRequestHeads(rig.ctx, firstSourceMerged.Add(time.Hour))
	if _, limited := githubapp.AsRateLimit(err); !limited {
		t.Errorf("the pass answered %v, want the limit on the observed words", err)
	}
	if got := readHead(t, rig.ctx, rig.pool, gadgetsRepo, due); got.CheckedAt == nil {
		t.Error("the pass did not read the head that was due")
	}
}

func TestReconcileObservedUnreadBackoffGrowsAndClearsOnCompleteRead(t *testing.T) {
	t.Parallel()
	rig := newUnreadRemovalRig(t)
	rig.removeUnreadHead(t)
	rig.drain(t)
	now := firstSourceMerged.Add(time.Hour)
	key := PullRequestKey{Repo: gadgetsRepo, Number: unreadRemovalNumber}
	var refuse atomic.Bool
	refuse.Store(true)
	r := rig.serve(t, &firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}}, func(w http.ResponseWriter) bool {
		if !refuse.Load() {
			return false
		}
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
		return true
	})
	for _, tc := range []struct {
		at, retry time.Duration
	}{
		{0, 15 * time.Minute},
		{15 * time.Minute, 30 * time.Minute},
		{30 * time.Minute, time.Hour},
		{2 * time.Hour, 4 * time.Hour},
		{72 * time.Hour, 96 * time.Hour},
	} {
		if err := r.reconcileObservedItemClaims(rig.ctx, now.Add(tc.at)); err != nil {
			t.Fatalf("reconcile after %s: %v", tc.at, err)
		}
		requireObservedUnreadState(t, rig.itemProtectionRig, key, observedUnreadState{
			unread: true, ownUnread: true, goneSince: now, retryAfter: now.Add(tc.retry),
		})
		rig.requireHidden(t, "after a refused read", true)
	}
	refuse.Store(false)
	if err := r.reconcileObservedItemClaims(rig.ctx, now.Add(96*time.Hour)); err != nil {
		t.Fatalf("complete read at retry_after: %v", err)
	}
	requireObservedUnreadState(t, rig.itemProtectionRig, key, observedUnreadState{hasInputs: true})
	rig.requireHidden(t, "after a complete read", false)
}

func TestReconcileObservedUnreadNewWordsResetBackoff(t *testing.T) {
	t.Parallel()
	rig := newUnreadRemovalRig(t)
	rig.removeUnreadHead(t)
	rig.drain(t)
	now := firstSourceMerged.Add(time.Hour)
	key := PullRequestKey{Repo: gadgetsRepo, Number: unreadRemovalNumber}
	fake := newFakeGitHub(t)
	var missing atomic.Bool
	missing.Store(true)
	pull := firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}}
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", unreadRemovalNumber), func(w http.ResponseWriter, _ *http.Request) {
		if missing.Load() {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
			return
		}
		mustEncode(t, w, firstSourcePullJSON(unreadRemovalNumber, pull))
	})
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", unreadRemovalNumber), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, firstSourceCommitsJSON(unreadRemovalNumber, pull))
	})
	r := NewReconcile(rig.pool, fake.newTestClient(), nil, NewAttributor())
	r.readsEveryWord = true
	if err := r.reconcileObservedItemClaims(rig.ctx, now); err != nil {
		t.Fatal(err)
	}
	backedOff := observedUnreadState{
		unread: true, ownUnread: true, goneSince: now, retryAfter: now.Add(15 * time.Minute),
	}
	requireObservedUnreadState(t, rig.itemProtectionRig, key, backedOff)
	claimMarkExec(t, rig.pool, `
		insert into pull_request_item_claim_marks (repo, number, own_issue_keys)
		values ($1, $2, array[$3::text])`, gadgetsRepo, unreadRemovalNumber, rig.own)
	rig.drain(t)
	requireObservedUnreadState(t, rig.itemProtectionRig, key, backedOff)

	rig.removeUnreadHead(t)
	rig.drain(t)
	requireObservedUnreadState(t, rig.itemProtectionRig, key, observedUnreadState{unread: true, ownUnread: true})
	rig.requireHidden(t, "after settling new unread words", true)
	queued, err := ListObservedUnreadPullRequests(rig.ctx, rig.pool, 1, now.Add(time.Minute), true)
	if err != nil || !slices.Equal(queued, []PullRequestKey{key}) {
		t.Fatalf("new unread words did not retry immediately: %+v, %v", queued, err)
	}
	missing.Store(false)
	if err := r.reconcileObservedItemClaims(rig.ctx, now.Add(time.Minute)); err != nil {
		t.Fatalf("read new words before the old retry_after: %v", err)
	}
	requireObservedUnreadState(t, rig.itemProtectionRig, key, observedUnreadState{hasInputs: true})
	rig.requireHidden(t, "after reading the new words", false)
}

type observedUnreadState struct {
	unread, ownUnread, hasInputs bool
	goneSince, retryAfter        time.Time
}

func requireObservedUnreadState(t *testing.T, rig *itemProtectionRig, key PullRequestKey, want observedUnreadState) {
	t.Helper()
	var got observedUnreadState
	var goneSince, retryAfter *time.Time
	if err := rig.pool.QueryRow(rig.ctx, `
		select item_claims_unread, own_claims_unread, own_inputs is not null,
			item_claims_gone_since, item_claims_retry_after
		from pull_request_items where repo = $1 and number = $2`,
		key.Repo, key.Number).Scan(&got.unread, &got.ownUnread, &got.hasInputs, &goneSince, &retryAfter); err != nil {
		t.Fatal(err)
	}
	if goneSince != nil {
		got.goneSince = goneSince.UTC()
	}
	if retryAfter != nil {
		got.retryAfter = retryAfter.UTC()
	}
	if got != want {
		t.Fatalf("observed item %+v = %+v, want %+v", key, got, want)
	}
}

func TestAnObservedFinalHeadAndACitedLinkWriterDoNotDeadlock(t *testing.T) {
	t.Parallel()
	t.Run("a closed head ends its commit hold before waiting for its owner", func(t *testing.T) {
		m := newEveryMove(t)
		const number = 2394
		m.link(m.issues.own, firstSourceURL(number))
		head := crossingHead(gadgetsRepo, number, m.issues.own, firstSourceHead(number), formerHeadsAt(0))
		if err := UpsertPullRequestHead(m.ctx, m.pool, nil, head); err != nil {
			t.Fatal(err)
		}
		pull := firstSourcePull{title: "Work", body: "Dispatch: " + m.issues.own,
			branch: head.HeadRef, commits: []string{"Work"}}
		m.fake.handle("GET /repos/acme/gadgets/pulls/2394", func(w http.ResponseWriter, _ *http.Request) {
			payload := firstSourcePullJSON(number, pull)
			payload["state"] = "closed"
			mustEncode(t, w, payload)
		})
		m.fake.handle("GET /repos/acme/gadgets/pulls/2394/commits", func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, firstSourceCommitsJSON(number, pull))
		})
		now := time.Now()
		if err := RecordCommitPullAnswered(m.ctx, m.pool, gadgetsRepo, head.HeadSHA, now.Add(CommitPullHeldMost), now, false); err != nil {
			t.Fatal(err)
		}
		holder := holdIssueOwnerLock(t, m.ctx, m.pool, m.issues.own)
		writer, writerPID := oneConnectionPool(t, m.pool)
		done := make(chan error, 1)
		go func() {
			r := NewReconcile(writer, m.fake.newTestClient(), m.broker, NewAttributor())
			r.readsEveryWord = true
			done <- r.readObservedItemClaims(m.ctx, PullRequestKey{Repo: gadgetsRepo, Number: number},
				now, newCallBudget(attributionBackfillCalls))
		}()
		if err, ended := storetest.WaitForQueuedBehind(t, holder, writerPID, done); ended {
			t.Fatalf("the closed observed head answered %v before waiting for its owner", err)
		}
		if !rowLockedByAnother(t, m.ctx, m.pool, `select 1 from commit_pull_reads where repo=$1 and sha=$2`, gadgetsRepo, head.HeadSHA) {
			t.Error("the observed write waited for its owner before ending its commit hold")
		}
		if rowLockedByAnother(t, m.ctx, m.pool, `select 1 from pull_request_heads where repo=$1 and number=$2`, gadgetsRepo, number) {
			t.Error("the closed observed head locked its row before its event owner")
		}
		if err := holder.Rollback(m.ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "the closed observed head after its owner is released", done); err != nil {
			t.Fatal(err)
		}
		requireHolds(t, m.ctx, m.pool, "after the closed observed head")
		if got := readHead(t, m.ctx, m.pool, gadgetsRepo, number); got.State != "closed" {
			t.Errorf("the observed head has state %q, want closed", got.State)
		}
		if got := finalizedPayloads(t, m.ctx, m.pool, m.issues.own); len(got) != 1 || got[0].State != "closed" {
			t.Errorf("the observed closed head appended %+v, want one closed event", got)
		}
	})
	m := newEveryMove(t)
	const number = 2393
	const cited = "https://github.com/acme/gadgets/issues/8393"
	m.link(m.issues.own, firstSourceURL(number))
	head := crossingHead(gadgetsRepo, number, m.issues.own, firstSourceHead(number), formerHeadsAt(0))
	if err := UpsertPullRequestHead(m.ctx, m.pool, nil, head); err != nil {
		t.Fatal(err)
	}
	pull := &firstSourcePull{title: "Work", body: "Dispatch: " + m.issues.own + "\nFixes " + cited,
		branch: head.HeadRef, commits: []string{"Work"}, merged: true}
	serveFirstSourcePull(t, m.fake, number, pull)
	hold := &statementHold{}
	writer, writerPID := crossingPool(t, m.pool, hold, endsTheCycle)
	reached, release := hold.arm(statementWith("public.owner_lock("))
	defer release()
	done := make(chan error, 1)
	go func() {
		r := NewReconcile(writer, m.fake.newTestClient(), m.broker, NewAttributor())
		r.readsEveryWord = true
		done <- r.readObservedItemClaims(m.ctx, PullRequestKey{Repo: gadgetsRepo, Number: number},
			time.Now(), newCallBudget(attributionBackfillCalls))
	}()
	testwait.Receive(t, "the observed head's first owner acquisition", reached)
	if rowLockedByAnother(t, m.ctx, m.pool, `select 1 from pull_request_heads where repo=$1 and number=$2`, gadgetsRepo, number) {
		t.Error("the observed head locked its row before its event owners")
	}
	other, otherPID := crossingPool(t, m.pool, nil, leavesTheCycle)
	linked := make(chan error, 1)
	go func() { linked <- writeIssueLinkInPatchOrder(m.ctx, other, m.issues.own, cited) }()
	linkErr, ended := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: m.pool}, writerPID, otherPID, linked)
	release()
	requireNotDeadlocked(t, "the observed finalization", testwait.Receive(t, "the observed head", done))
	if !ended {
		linkErr = testwait.Receive(t, "the observed head's cited link writer", linked)
	}
	requireNotDeadlocked(t, "the observed head's cited link writer", linkErr)
	if got := finalizedPayloads(t, m.ctx, m.pool, m.issues.own); len(got) != 1 || got[0].State != "merged" {
		t.Errorf("the observed final head appended %+v, want one merged event", got)
	}
}
