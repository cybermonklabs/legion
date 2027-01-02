package delivery

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const unsettledClaims = "t.item_claims_unread is not false"

func (r *itemProtectionRig) refreshWhole(t *testing.T, fake *fakeGitHub, number int) {
	t.Helper()
	r.refresh(t, fake, number)
	reconcile := NewReconcile(r.pool, fake.newTestClient(), nil, NewAttributor())
	reconcile.readsEveryWord = true
	if err := reconcile.readObservedItemClaims(r.ctx, PullRequestKey{Repo: gadgetsRepo, Number: number}, time.Now(), newCallBudget(attributionBackfillCalls)); err != nil {
		t.Fatalf("read every word of #%d: %v", number, err)
	}
}

func (r *itemProtectionRig) requireStored(t *testing.T, when, query string, want ...string) {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, query)
	if err != nil {
		t.Fatal(err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(held, want) {
		t.Errorf("%s, the stamps store %q, want %q", when, held, want)
	}
}

const markedAndHiddenHeads = "select (target_project_keys @> '{" + store.EveryProjectTarget + "}')::text || ' ' || (target_project_keys @> '{HIDE}')::text" +
	" from pull_request_heads where number in (1, 5) and repo in ('acme/fresh', '" + gadgetsRepo + "')"

// No project names the repository here, so the source rule hides nothing in it. The title alone names the hidden issue.
func TestAPullRequestIsMarkedUntilItsWordsAreRead(t *testing.T) {
	t.Parallel()
	for _, asks := range []bool{true, false} {
		t.Run(fmt.Sprintf("the stamp asks for unsettled claims: %t", asks), func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			if !asks {
				var held string
				if err := rig.pool.QueryRow(rig.ctx, `select pg_get_functiondef('public.pull_request_heads_row_security_stamp()'::regprocedure)`).Scan(&held); err != nil || !strings.Contains(held, unsettledClaims) {
					t.Fatalf("the stamp of the heads asks for unsettled claims: %t, %v", strings.Contains(held, unsettledClaims), err)
				}
				claimMarkExec(t, rig.pool, strings.ReplaceAll(held, unsettledClaims, "t.item_claims_unread"))
			}
			claimMarkExec(t, rig.pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, issue_key, attribution_source)
				values ('acme/fresh', 1, 'a commit', 'work', 'main', 'open', 'HIDE-1: the secret', $1, 'external_link')`, rig.own)
			rig.requireStored(t, "before the settlement", markedAndHiddenHeads, fmt.Sprintf("%t false", asks))
			rig.settle(t)
			rig.requireStored(t, "after the settlement", markedAndHiddenHeads, "true true")
		})
	}
}

// The policy reads the keys that are stored, and the guard the mark of the write that changed the claims.
func TestTheGuardRefusesAMarkedPullRequestBeforeItsKeysMove(t *testing.T) {
	t.Parallel()
	for _, marked := range []bool{true, false} {
		t.Run(fmt.Sprintf("with the mark %t", marked), func(t *testing.T) {
			t.Parallel()
			const number = 5
			rig, fake := newItemProtectionRig(t), newFakeGitHub(t)
			serveFirstSourcePull(t, fake, number, &firstSourcePull{title: rig.own + ": work", branch: "work", commits: []string{"Do the work"}})
			rig.refreshWhole(t, fake, number)
			require := func(when, stored string, admitted bool) {
				t.Helper()
				rig.requireStored(t, when, markedAndHiddenHeads, stored)
				var admits bool
				if err := rig.requests.QueryRow(rig.outsider, `select admitted from public.pull_request_item_admission($1, $2)`, gadgetsRepo, number).Scan(&admits); err != nil || admits != admitted {
					t.Errorf("%s, the guard admits a member without HIDE: %t, %v; want %t", when, admits, err, admitted)
				}
			}
			require("with its words read", "false false", true)
			claimMarkExec(t, rig.pool, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, hiddenIssue, firstSourceURL(number))
			if !marked {
				claimMarkExec(t, rig.pool, `delete from pull_request_item_claim_marks`)
			}
			require("after a hidden issue linked it", "false false", !marked)
			if marked {
				rig.settle(t)
				require("after the settlement", "false true", false)
			}
		})
	}
}

// The member sees HIDE but not every project, so a row that kept the reserved target of unsettled claims would stay hidden.
func TestAWriteOfAMemberLeavesNoMarkOnItsPullRequest(t *testing.T) {
	t.Parallel()
	const number = 5
	pull := func(t *testing.T, rig *itemProtectionRig, title string) {
		t.Helper()
		fake := newFakeGitHub(t)
		serveFirstSourcePull(t, fake, number, &firstSourcePull{title: title, branch: "work", commits: []string{"Do the work"}})
		rig.refreshWhole(t, fake, number)
	}
	link := func(t *testing.T, rig *itemProtectionRig, ctx context.Context, pool *store.Pool) {
		t.Helper()
		if _, err := pool.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, hiddenIssue, firstSourceURL(number)); err != nil {
			t.Fatalf("link the hidden issue: %v", err)
		}
	}
	for _, write := range []struct {
		name          string
		do            func(t *testing.T, rig *itemProtectionRig)
		marks, stored string
	}{
		{"a push", func(t *testing.T, rig *itemProtectionRig) { pull(t, rig, hiddenIssue+": work") }, "false", "false true"},
		{"a link in their request", func(t *testing.T, rig *itemProtectionRig) {
			pull(t, rig, rig.own+": work")
			link(t, rig, rig.both, rig.requests)
		}, "false", "false true"},
		{"a link that no request settles", func(t *testing.T, rig *itemProtectionRig) {
			pull(t, rig, rig.own+": work")
			link(t, rig, rig.ctx, rig.pool)
		}, "true", "false false"},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			write.do(t, rig)
			rig.requireStored(t, "after the write", `select exists (select from pull_request_item_claim_marks where repo = '`+gadgetsRepo+`' and number = 5)::text`, write.marks)
			rig.requireStored(t, "after the write", markedAndHiddenHeads, write.stored)
		})
	}
}
