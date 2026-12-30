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

// unsettledClaims is the condition under which the stamp of a head or a delivery row leaves it to a reader of every project.
const unsettledClaims = "t.item_claims_unread is not false"

// refreshWhole also reads the commits, which a refresh leaves unread where the title names the issue. HIDE names the
// repository, so while a word is unread nobody without HIDE sees the pull request.
func (r *itemProtectionRig) refreshWhole(t *testing.T, fake *fakeGitHub, number int) {
	t.Helper()
	r.refresh(t, fake, number)
	reconcile := NewReconcile(r.pool, fake.newTestClient(), nil, NewAttributor())
	reconcile.readsEveryWord = true
	if err := reconcile.readObservedItemClaims(r.ctx, PullRequestKey{Repo: gadgetsRepo, Number: number}, time.Now(), newCallBudget(attributionBackfillCalls)); err != nil {
		t.Fatalf("read every word of #%d: %v", number, err)
	}
}

// requireStored compares the rows of query, each of which is one text.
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

// markedAndHidden says of each pull request in table whether it holds the target of unsettled claims, and whether it holds HIDE.
func markedAndHidden(table string) string {
	return "select (target_project_keys @> '{" + store.EveryProjectTarget + "}')::text || ' ' || (target_project_keys @> '{HIDE}')::text from " + table +
		" where number in (1, 5) and repo in ('acme/fresh', '" + gadgetsRepo + "')"
}

// A stored head can be without its item: the release before stored it and the key fill has not come to it, or a build that
// registers no writer stored it and its mark is not settled.
func TestACheckTakesTheProjectOfItsCommitWhenTheItemIsMade(t *testing.T) {
	t.Parallel()
	for name, make := range map[string]func(t *testing.T, rig *itemProtectionRig){
		"by the key fill": func(t *testing.T, rig *itemProtectionRig) {
			claimMarkExec(t, rig.pool, `delete from pull_request_item_claim_marks`)
			claimMarkExec(t, rig.pool, `select fill_pull_request_item_claims(repo, number) from pull_request_heads`)
		},
		"by the settlement of its mark": func(t *testing.T, rig *itemProtectionRig) { rig.settle(t) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			claimMarkExec(t, rig.pool, `insert into pull_request_heads
				(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, attribution_complete, title, read_via)
				values ('acme/gadgets', 1, 'head', 'work', 'main', 'open', $1, 'title_body', true, 'Work', null),
					('acme/source', 2, 'through', 'work', 'main', 'open', $1, 'title_body', true, 'Work', 'acme/gadgets')`, hiddenIssue)
			claimMarkExec(t, rig.pool, `insert into pull_request_former_heads (repo, number, head_sha) values ('acme/gadgets', 1, 'former')`)
			claimMarkExec(t, rig.pool, `insert into ci_check_runs (stub, check_run_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
				select true, n, 'acme/gadgets', sha, now(), now(), n, 1, 'check-' || n
				from unnest('{head,former,through,unknown}'::text[]) with ordinality c(sha, n)`)
			rig.requireStored(t, "without an item", `select count(*)::text from pull_request_items where number in (1, 2)`, "0")
			rig.requireStored(t, "without an item", `select concat_ws(' ', head_sha, target_project_keys, words_unread) from ci_check_runs order by check_run_id`,
				"head {} t", "former {} t", "through {} t", "unknown {} t")
			make(t, rig)
			rig.requireStored(t, "with the item", `select concat_ws(' ', head_sha, target_project_keys) from ci_check_runs order by check_run_id`,
				"head {HIDE}", "former {HIDE}", "through {HIDE}", "unknown {}")
			rig.requireStored(t, "with the item", `select words_unread::text from ci_check_runs where head_sha = 'unknown'`, "true")
		})
	}
}

// No project names the repository here, so the source rule hides nothing in it. The title alone names the hidden issue.
func TestAPullRequestIsMarkedUntilItsWordsAreRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ table, insert string }{
		{"pull_request_heads", `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, issue_key, attribution_source)
			values ('acme/fresh', 1, 'a commit', 'work', 'main', 'open', 'HIDE-1: the secret', $1, 'external_link')`},
		{"delivery_pull_requests", `insert into delivery_pull_requests (repo, number, title, url, author, issue_key, merged_at)
			values ('acme/fresh', 1, 'HIDE-1: the secret', 'https://github.com/acme/fresh/pull/1', 'octocat', $1, now())`},
	} {
		for _, asks := range []bool{true, false} {
			t.Run(row.table+map[bool]string{true: "", false: ", where unsettled claims read as read ones"}[asks], func(t *testing.T) {
				t.Parallel()
				rig := newItemProtectionRig(t)
				if !asks {
					var held string
					if err := rig.pool.QueryRow(rig.ctx, `select pg_get_functiondef(('public.' || $1 || '_row_security_stamp()')::regprocedure)`, row.table).Scan(&held); err != nil || !strings.Contains(held, unsettledClaims) {
						t.Fatalf("the stamp of %s asks for unsettled claims: %t, %v", row.table, strings.Contains(held, unsettledClaims), err)
					}
					claimMarkExec(t, rig.pool, strings.ReplaceAll(held, unsettledClaims, "t.item_claims_unread"))
				}
				claimMarkExec(t, rig.pool, row.insert, rig.own)
				rig.requireStored(t, "before the settlement", markedAndHidden(row.table), fmt.Sprintf("%t false", asks))
				rig.settle(t)
				// Nobody has read its commits, so the mark stays beside what its title names.
				rig.requireStored(t, "after the settlement", markedAndHidden(row.table), "true true")
			})
		}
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
				rig.requireStored(t, when, markedAndHidden("pull_request_heads"), stored)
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
			rig.requireStored(t, "after the write", markedAndHidden("pull_request_heads"), write.stored)
		})
	}
}
