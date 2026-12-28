package delivery

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const unreadRemovalNumber = 921

type unreadRemovalRig struct {
	*itemProtectionRig
	database *store.Store
}

func newUnreadRemovalRig(t *testing.T) *unreadRemovalRig {
	t.Helper()
	rig := newItemProtectionRig(t)
	return &unreadRemovalRig{itemProtectionRig: rig, database: &store.Store{Pool: rig.pool}}
}

func (r *unreadRemovalRig) drain(t *testing.T) {
	t.Helper()
	r.settle(t)
}

func (r *unreadRemovalRig) storeHead(t *testing.T, issue *string, source string, complete bool) {
	t.Helper()
	claimMarkExec(t, r.pool, `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, attribution_complete, title)
		values ($1, $2, 'removed-head', 'work', 'main', 'open', $3, $4, $5, 'Work')`,
		gadgetsRepo, unreadRemovalNumber, issue, source, complete)
	r.drain(t)
	r.recordRun(t, unreadRemovalNumber)
}

func (r *unreadRemovalRig) removeHead(t *testing.T) {
	t.Helper()
	claimMarkExec(t, r.pool, `delete from pull_request_heads where repo = $1 and number = $2`, gadgetsRepo, unreadRemovalNumber)
}

func (r *unreadRemovalRig) unlink(t *testing.T, issue string) {
	t.Helper()
	claimMarkExec(t, r.pool, `delete from issue_external_links where issue_key = $1 and url = $2`, issue, firstSourceURL(unreadRemovalNumber))
}

func (r *unreadRemovalRig) removeUnreadHead(t *testing.T) {
	t.Helper()
	r.link(t, r.own, firstSourceURL(unreadRemovalNumber))
	r.storeHead(t, &r.own, string(sourceExternalLink), true)
	r.removeHead(t)
	r.unlink(t, r.own)
}

func (r *unreadRemovalRig) serve(t *testing.T, pull *firstSourcePull, beforeCommits func(http.ResponseWriter) bool) *Reconcile {
	t.Helper()
	fake := newFakeGitHub(t)
	serveFirstSourcePullWith(t, fake, unreadRemovalNumber, pull, beforeCommits)
	reconcile := NewReconcile(r.pool, fake.newTestClient(), nil, NewAttributor())
	reconcile.readsEveryWord = true
	return reconcile
}

func (r *unreadRemovalRig) read(reconcile *Reconcile) error {
	return reconcile.readObservedItemClaims(r.ctx, PullRequestKey{Repo: gadgetsRepo, Number: unreadRemovalNumber}, time.Now(), newCallBudget(attributionBackfillCalls))
}

func (r *unreadRemovalRig) requireUnread(t *testing.T, when string, want bool) {
	t.Helper()
	var unread bool
	if err := r.pool.QueryRow(r.ctx, `select own_claims_unread from pull_request_items where repo = $1 and number = $2`,
		gadgetsRepo, unreadRemovalNumber).Scan(&unread); err != nil {
		t.Fatal(err)
	}
	if unread != want {
		t.Fatalf("%s, the retained words are unread: %t, want %t", when, unread, want)
	}
}

func (r *unreadRemovalRig) requireLiveHidden(t *testing.T, when string, want bool) {
	t.Helper()
	use := readAnswerItemUse(t, r.itemProtectionRig, unreadRemovalNumber, HeadAnswers{}, []string{deliveryProject, "GDGT"}, false)
	if use.Hidden != want {
		t.Errorf("%s, the live answer hides the item: %t, want %t", when, use.Hidden, want)
	}
}

func (r *unreadRemovalRig) requireStoredHidden(t *testing.T, when string, want bool) {
	t.Helper()
	for _, targets := range r.targets(t, itemRun, unreadRemovalNumber) {
		hidden := slices.ContainsFunc(targets, func(project string) bool { return project != deliveryProject && project != "GDGT" })
		if hidden != want {
			t.Errorf("%s, the checks run requires %q, want it hidden from the outsider: %t", when, targets, want)
		}
	}
}

// requireRunRead is what the outsider reads of the checks run, whether its keys or its unread words decide it.
func (r *unreadRemovalRig) requireRunRead(t *testing.T, when string, want bool) {
	t.Helper()
	var runs int
	if err := r.requests.QueryRow(r.outsider, `select count(*) from delivery_runs where repo = $1 and pr_number = $2`, gadgetsRepo, unreadRemovalNumber).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if (runs != 0) != want {
		t.Errorf("%s, the outsider reads %d checks runs, want them read: %t", when, runs, want)
	}
}

func (r *unreadRemovalRig) requireHidden(t *testing.T, when string, want bool) {
	t.Helper()
	r.requireLiveHidden(t, when, want)
	r.requireStoredHidden(t, when, want)
}

func (r *unreadRemovalRig) state(t *testing.T) string {
	t.Helper()
	var state string
	if err := r.pool.QueryRow(r.ctx, `
		select jsonb_build_object('item', to_jsonb(i),
			'marks', (select jsonb_agg(to_jsonb(m) order by m.id) from pull_request_item_claim_marks m where m.repo = i.repo and m.number = i.number),
			'heads', (select jsonb_agg(h.head_sha order by h.head_sha) from pull_request_heads h where lower(h.repo) = i.repo and h.number = i.number))::text
		from pull_request_items i where i.repo = $1 and i.number = $2`, gadgetsRepo, unreadRemovalNumber).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestAnUnreadRemovalHidesUntilACompletePresentRead(t *testing.T) {
	t.Parallel()
	const cited = "https://github.com/acme/gadgets/issues/60"
	for _, tc := range []struct {
		name         string
		pull         firstSourcePull
		keptOwn      bool
		keptHidden   bool
		hiddenLink   string
		hiddenAtHead bool
		targets      []string
	}{
		{name: "nothing claims it"},
		{name: "its commit names a hidden issue", pull: firstSourcePull{commits: []string{"feat: work\n\nDispatch: HIDE-1"}},
			hiddenAtHead: true, targets: []string{"HIDE"}},
		{name: "a hidden issue is kept", keptHidden: true, targets: []string{"HIDE"}},
		{name: "a visible issue is kept beside a hidden link", keptOwn: true, hiddenLink: firstSourceURL(unreadRemovalNumber) + "/files",
			hiddenAtHead: true, targets: []string{"GDGT", "HIDE"}},
		{name: "a hidden issue links a GitHub issue it cites", pull: firstSourcePull{body: "Closes " + cited + "."}, hiddenLink: cited,
			hiddenAtHead: true, targets: []string{"HIDE"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newUnreadRemovalRig(t)
			rig.removeUnreadHead(t)
			rig.requireHidden(t, "with the removal's mark open", true)
			rig.drain(t)
			rig.requireHidden(t, "with the removal settled", true)
			rig.requireUnread(t, "with the removal settled", true)

			claimMarkExec(t, rig.pool, `update pull_request_items set own_inputs = '{}'::jsonb where repo = $1 and number = $2`, gadgetsRepo, unreadRemovalNumber)
			rig.requireUnread(t, "after a write of inputs that is no read", true)
			rig.requireHidden(t, "after a write of inputs that is no read", true)

			pull := tc.pull
			pull.title, pull.branch = "Work", "work"
			if pull.commits == nil {
				pull.commits = []string{"feat: work"}
			}
			var refuse atomic.Bool
			refuse.Store(true)
			reconcile := rig.serve(t, &pull, func(w http.ResponseWriter) bool {
				if !refuse.Load() {
					return false
				}
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
				return true
			})
			if err := rig.read(reconcile); err == nil {
				t.Fatal("a refused commit read completed")
			}
			rig.requireUnread(t, "after a refused commit read", true)
			rig.requireHidden(t, "after a refused commit read", true)

			for kept, keeps := range map[string]bool{rig.own: tc.keptOwn, hiddenIssue: tc.keptHidden} {
				if keeps {
					claimMarkExec(t, rig.pool, `update pull_request_items set own_issue_keys = array[$3::text] where repo = $1 and number = $2`,
						gadgetsRepo, unreadRemovalNumber, kept)
				}
			}
			if tc.hiddenLink != "" {
				rig.link(t, hiddenIssue, tc.hiddenLink)
			}
			refuse.Store(false)
			if err := rig.read(reconcile); err != nil {
				t.Fatal(err)
			}
			rig.requireUnread(t, "after the complete read", false)
			rig.requireHidden(t, "while the read head decides", tc.hiddenAtHead)

			rig.removeHead(t)
			hidden := slices.Contains(tc.targets, "HIDE")
			rig.requireLiveHidden(t, "with the read head removed", hidden)
			rig.drain(t)
			rig.requireHidden(t, "with the read head's removal settled", hidden)
			rig.requireUnread(t, "with the read head's removal settled", false)
			requireAnswerItemUse(t, readAnswerItemUse(t, rig.itemProtectionRig, unreadRemovalNumber, HeadAnswers{},
				[]string{deliveryProject, "GDGT", "HIDE"}, false), PullRequestItemUse{TargetProjectKeys: tc.targets})
		})
	}
}

func TestARemovalIsUnreadUnlessItsWordsWereRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		erased   bool
		complete bool
		unread   bool
	}{
		{"a link of another repository's issue erased its attribution", true, true, true},
		{"its commits were not read", false, false, true},
		{"its complete attribution names nobody", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newUnreadRemovalRig(t)
			if tc.erased {
				rig.link(t, rig.away, firstSourceURL(unreadRemovalNumber))
			}
			rig.storeHead(t, nil, string(sourceNone), tc.complete)
			rig.removeHead(t)
			if tc.erased {
				rig.unlink(t, rig.away)
			}
			// A head row holds no words of the body, so they stay unread whatever its attribution says.
			rig.requireLiveHidden(t, "with the removal's mark open", true)
			rig.drain(t)
			rig.requireLiveHidden(t, "with the removal settled", true)
			rig.requireStoredHidden(t, "with the removal settled", tc.unread)
			rig.requireUnread(t, "with the removal settled", tc.unread)
		})
	}
}

func TestAnUnreadMarkAfterACompleteReadHidesAgain(t *testing.T) {
	t.Parallel()
	rig := newUnreadRemovalRig(t)
	rig.removeUnreadHead(t)
	rig.drain(t)
	late, err := rig.pool.Begin(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = late.Rollback(context.Background()) }()
	claimMarkExec(t, late, `insert into pull_request_item_claim_marks (repo, number, head_sha, own_unread) values ($1, $2, 'late-head', true)`,
		gadgetsRepo, unreadRemovalNumber)
	reconcile := rig.serve(t, &firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}}, nil)
	if err := rig.read(reconcile); err != nil {
		t.Fatal(err)
	}
	rig.removeHead(t)
	rig.drain(t)
	rig.requireUnread(t, "before the late mark commits", false)
	rig.requireHidden(t, "before the late mark commits", false)

	if err := late.Commit(rig.ctx); err != nil {
		t.Fatal(err)
	}
	rig.requireLiveHidden(t, "with the late mark open", true)
	rig.drain(t)
	rig.requireHidden(t, "with the late mark settled", true)
	rig.requireUnread(t, "with the late mark settled", true)

	if err := rig.read(reconcile); err != nil {
		t.Fatal(err)
	}
	rig.requireUnread(t, "after the next complete read", false)
	rig.requireHidden(t, "after the next complete read", false)
}

func TestARemovalDuringAnInputReadStaysUnread(t *testing.T) {
	t.Parallel()
	for _, settled := range []bool{false, true} {
		t.Run(fmt.Sprintf("settled during the read %t", settled), func(t *testing.T) {
			t.Parallel()
			rig := newUnreadRemovalRig(t)
			rig.removeUnreadHead(t)
			rig.drain(t)
			reconcile := rig.serve(t, &firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}}, func(http.ResponseWriter) bool {
				if _, err := rig.pool.Exec(rig.ctx, `insert into pull_request_heads
					(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source)
					values ($1, $2, 'passing-head', 'work', 'main', 'open', $3, 'external_link')`, gadgetsRepo, unreadRemovalNumber, rig.own); err != nil {
					t.Errorf("store the passing head: %v", err)
				}
				if _, err := rig.pool.Exec(rig.ctx, `delete from pull_request_heads where repo = $1 and number = $2`, gadgetsRepo, unreadRemovalNumber); err != nil {
					t.Errorf("remove the passing head: %v", err)
				}
				if settled {
					if err := rig.database.SettleItemClaimMarks(rig.ctx, ""); err != nil {
						t.Errorf("settle the passing head's marks: %v", err)
					}
				}
				return false
			})
			if err := rig.read(reconcile); err != nil {
				t.Fatal(err)
			}
			rig.requireUnread(t, "after a read the removal overtook", true)
			rig.removeHead(t)
			rig.requireLiveHidden(t, "with the read head removed", true)
			rig.drain(t)
			rig.requireHidden(t, "with the read head's removal settled", true)
		})
	}
}

func TestARolledBackItemClaimWriteChangesNoFlagOrClaim(t *testing.T) {
	t.Parallel()
	const settle = `select settle_pull_request_item_claim_marks($1, $2)`
	requireRolledBack := func(t *testing.T, rig *unreadRemovalRig, statements ...string) {
		t.Helper()
		before := rig.state(t)
		tx, err := rig.pool.Begin(rig.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		for _, statement := range statements {
			claimMarkExec(t, tx, statement, gadgetsRepo, unreadRemovalNumber)
		}
		var unread bool
		if err := tx.QueryRow(rig.ctx, `select own_claims_unread from pull_request_items where repo = $1 and number = $2`,
			gadgetsRepo, unreadRemovalNumber).Scan(&unread); err != nil || !unread {
			t.Fatalf("inside the transaction the item is unread: %t, %v; want true", unread, err)
		}
		if err := tx.Rollback(rig.ctx); err != nil {
			t.Fatal(err)
		}
		if after := rig.state(t); after != before {
			t.Errorf("the rollback left %s, want %s", after, before)
		}
	}
	t.Run("a removal and its settling", func(t *testing.T) {
		t.Parallel()
		rig := newUnreadRemovalRig(t)
		rig.link(t, rig.own, firstSourceURL(unreadRemovalNumber))
		rig.storeHead(t, &rig.own, string(sourceExternalLink), true)
		requireRolledBack(t, rig, `delete from pull_request_heads where repo = $1 and number = $2`, settle)
	})
	t.Run("the settling of a committed removal", func(t *testing.T) {
		t.Parallel()
		rig := newUnreadRemovalRig(t)
		rig.removeUnreadHead(t)
		requireRolledBack(t, rig, settle)
		rig.requireHidden(t, "after the settling rolled back", true)
	})
	t.Run("a complete read", func(t *testing.T) {
		t.Parallel()
		rig := newUnreadRemovalRig(t)
		rig.removeUnreadHead(t)
		rig.drain(t)
		claimMarkExec(t, rig.pool, `create function refuse_saved_inputs() returns trigger language plpgsql as $$
			begin raise exception 'saved inputs refused'; end $$;
			create trigger refuse_saved_inputs before update of own_inputs on pull_request_items for each row execute function refuse_saved_inputs()`)
		before := rig.state(t)
		if err := rig.read(rig.serve(t, &firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}}, nil)); err == nil {
			t.Fatal("a read whose saved inputs were refused completed")
		}
		if after := rig.state(t); after != before {
			t.Errorf("the refused read left %s, want %s", after, before)
		}
		rig.requireHidden(t, "after the read rolled back", true)
	})
}

func TestItemClaimMarksOverlappingAliasRemovalsKeepBothClaims(t *testing.T) {
	t.Parallel()
	for _, first := range []int{0, 1} {
		for _, drained := range []bool{false, true} {
			t.Run(fmt.Sprintf("alias %d commits first, drained between %t", first, drained), func(t *testing.T) {
				t.Parallel()
				rig := newUnreadRemovalRig(t)
				aliases := []struct{ repo, issue string }{{gadgetsRepo, rig.own}, {gadgetsRepo + ".git", hiddenIssue}}
				for _, alias := range aliases {
					claimMarkExec(t, rig.pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source)
						values ($1, $2, 'alias-' || $3::text, 'work', 'main', 'open', $3, 'branch')`, alias.repo, unreadRemovalNumber, alias.issue)
				}
				rig.drain(t)
				removals := make([]pgx.Tx, len(aliases))
				for index, alias := range aliases {
					tx, err := rig.pool.Begin(rig.ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = tx.Rollback(context.Background()) }()
					claimMarkExec(t, tx, `delete from pull_request_heads where repo = $1 and number = $2`, alias.repo, unreadRemovalNumber)
					removals[index] = tx
				}
				second := removals[1-first]
				if err := removals[first].Commit(rig.ctx); err != nil {
					t.Fatal(err)
				}
				settling := make(chan error, 1)
				if drained {
					go func() { settling <- rig.database.SettleItemClaimMarks(rig.ctx, "") }()
					storetest.WaitForLockWaiters(t, second, 1)
				}
				if err := second.Commit(rig.ctx); err != nil {
					t.Fatal(err)
				}
				if drained {
					if err := testwait.Receive(t, "the first removal to settle", settling); err != nil {
						t.Fatal(err)
					}
				}
				rig.requireLiveHidden(t, "before the last drain", true)
				rig.drain(t)
				rig.requireLiveHidden(t, "after the last drain", true)
				var kept []string
				if err := rig.pool.QueryRow(rig.ctx, `select own_issue_keys from pull_request_items where repo = $1 and number = $2`,
					gadgetsRepo, unreadRemovalNumber).Scan(&kept); err != nil || !slices.Equal(kept, []string{rig.own, hiddenIssue}) {
					t.Errorf("both removals kept %q, %v; want %q", kept, err, []string{rig.own, hiddenIssue})
				}
				requireAnswerItemUse(t, readAnswerItemUse(t, rig.itemProtectionRig, unreadRemovalNumber, HeadAnswers{},
					[]string{deliveryProject, "GDGT", "HIDE"}, false), PullRequestItemUse{TargetProjectKeys: []string{"GDGT", "HIDE"}})
			})
		}
	}
}

func TestAResponseOnlyReadLeavesTheRemovalUnread(t *testing.T) {
	t.Parallel()
	rig := newUnreadRemovalRig(t)
	rig.removeUnreadHead(t)
	rig.drain(t)
	pull := firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}}
	fake := newFakeGitHub(t)
	serveFirstSourcePull(t, fake, unreadRemovalNumber, &pull)
	fake.handle("GET /repos/acme/gadgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{firstSourcePullJSON(unreadRemovalNumber, pull)})
	})
	before := rig.state(t)
	requestCtx := store.WithOwnerRules(rig.outsider, t.Name(), []store.OwnerRule{store.OwnerStoresPullRequestHeads})
	pulls, err := NewAttributor().ReadCommitPulls(requestCtx, rig.requests, fake.newTestClient(), &CommitMessageReads{},
		gadgetsRepo, firstSourceHead(unreadRemovalNumber), firstSourceMerged.Add(time.Hour))
	if err != nil || len(pulls.Heads) != 1 {
		t.Fatalf("read the response-only head: %+v, %v; want one head", pulls, err)
	}
	var answers HeadAnswers
	answers.Add(pulls)
	requireAnswerItemUse(t, readAnswerItemUse(t, rig.itemProtectionRig, unreadRemovalNumber, answers,
		[]string{deliveryProject, "GDGT"}, false), PullRequestItemUse{})
	if after := rig.state(t); after != before {
		t.Errorf("the response-only read left %s, want %s", after, before)
	}
	rig.requireHidden(t, "beside a response-only read", true)
}
