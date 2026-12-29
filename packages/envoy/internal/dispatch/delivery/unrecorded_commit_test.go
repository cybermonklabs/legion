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

// recordedCommit is what a stamp asks of each commit that a stored pull request has.
const recordedCommit = "where not exists (select from public.pull_request_item_heads"

// readUnrecordedCommits lets the stamp of each table give a row of a commit that no item records yet as read.
func readUnrecordedCommits(t *testing.T, ctx context.Context, pool *store.Pool, tables ...string) {
	t.Helper()
	for _, table := range tables {
		var held string
		if err := pool.QueryRow(ctx, `select pg_get_functiondef(($1 || '_row_security_stamp()')::regprocedure)`, "public."+table).Scan(&held); err != nil || !strings.Contains(held, recordedCommit) {
			t.Fatalf("the stamp of %s asks whether a commit is recorded: %t, %v", table, strings.Contains(held, recordedCommit), err)
		}
		claimMarkExec(t, pool, strings.ReplaceAll(held, recordedCommit, strings.Replace(recordedCommit, "where", "where false and", 1)))
	}
}

// A stored head can be without its item: the release before stored it and the key fill has not come to it, or a build that
// registers no writer stored it and its mark is not settled. A commit that no pull request has
// is unread as well, with the item too, since a hidden pull request can have it.
func TestACheckOfAStoredCommitIsUnreadUntilItsItemIsMade(t *testing.T) {
	t.Parallel()
	const headOf, formerOf, throughOf, unknown = "a head", "a former head", "a head that is read through it", "a commit of no pull request"
	for _, item := range []struct {
		name string
		make func(t *testing.T, rig *itemProtectionRig)
	}{
		{"by the key fill", func(t *testing.T, rig *itemProtectionRig) {
			claimMarkExec(t, rig.pool, `delete from pull_request_item_claim_marks`)
			claimMarkExec(t, rig.pool, `select fill_pull_request_item_claims(repo, number) from pull_request_heads`)
		}},
		{"by the settlement of its mark", func(t *testing.T, rig *itemProtectionRig) {
			began := time.Now()
			rig.settle(t)
			t.Logf("the settlement of both pull requests took %s", time.Since(began))
		}},
	} {
		for _, counted := range []bool{false, true} {
			t.Run(item.name+map[bool]string{false: "", true: ", where every word counts as read"}[counted], func(t *testing.T) {
				t.Parallel()
				rig := newItemProtectionRig(t)
				countAsRead := func() {
					t.Helper()
					if !counted {
						return
					}
					// A stamp would mark the words as unread again.
					if err := pgx.BeginFunc(rig.ctx, rig.pool, func(tx pgx.Tx) error {
						if _, err := tx.Exec(rig.ctx, `set local session_replication_role = replica`); err != nil {
							return err
						}
						_, err := tx.Exec(rig.ctx, `update ci_check_runs set words_unread = false`)
						return err
					}); err != nil {
						t.Fatalf("let every word count as read: %v", err)
					}
				}
				claimMarkExec(t, rig.pool, `insert into pull_request_heads
					(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, attribution_complete, title, read_via)
					values ('acme/gadgets', 1, $1, 'work', 'main', 'open', $3, 'title_body', true, 'Work', null),
						('acme/source', 2, $2, 'work', 'main', 'open', $3, 'title_body', true, 'Work', 'acme/gadgets')`, headOf, throughOf, hiddenIssue)
				claimMarkExec(t, rig.pool, `insert into pull_request_former_heads (repo, number, head_sha) values ('acme/gadgets', 1, $1)`, formerOf)
				claimMarkExec(t, rig.pool, `insert into ci_check_runs (stub, check_run_id, repo, head_sha, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
					select true, n, 'acme/gadgets', sha, now(), now(), n, 1, 'check-' || n from unnest($1::text[]) with ordinality c(sha, n)`,
					[]string{headOf, formerOf, throughOf, unknown})
				var items int
				if err := rig.pool.QueryRow(rig.ctx, `select count(*) from pull_request_items where number in (1, 2)`).Scan(&items); err != nil || items != 0 {
					t.Fatalf("%d items, %v; want none before the item is made", items, err)
				}
				requireReads := func(when string, reader context.Context, want ...string) {
					t.Helper()
					rows, err := rig.requests.Query(reader, `select head_sha from ci_check_runs order by check_run_id`)
					if err != nil {
						t.Fatal(err)
					}
					read, err := pgx.CollectRows(rows, pgx.RowTo[string])
					if err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(read, want) {
						t.Errorf("%s, a member reads the checks of %q, want those of %q", when, read, want)
					}
				}
				requireReads("without an item, every project seen", rig.everyone, headOf, formerOf, throughOf, unknown)
				countAsRead()
				if counted {
					requireReads("without an item, HIDE not seen", rig.outsider, headOf, formerOf, throughOf, unknown)
				} else {
					requireReads("without an item, HIDE not seen", rig.outsider)
				}

				item.make(t, rig)
				requireReads("with the item, every project seen", rig.everyone, headOf, formerOf, throughOf, unknown)
				countAsRead()
				if counted {
					requireReads("with the item, HIDE not seen", rig.outsider, unknown)
				} else {
					requireReads("with the item, HIDE not seen", rig.outsider)
				}
				var hidden []string
				if err := rig.pool.QueryRow(rig.ctx, `select array_agg(head_sha order by check_run_id) from ci_check_runs where target_project_keys @> '{HIDE}'`).Scan(&hidden); err != nil {
					t.Fatal(err)
				}
				if want := []string{headOf, formerOf, throughOf}; !slices.Equal(hidden, want) {
					t.Errorf("the item gave its project to the checks of %q, want those of %q", hidden, want)
				}
			})
		}
	}
}

// unsettledClaims is the condition under which the stamp of a head or a delivery row leaves it to a reader of every project.
const unsettledClaims = "t.item_claims_unread is not false"

// No project names the repository here, so the source rule hides nothing in it. The title alone names the hidden issue.
func TestAStoredPullRequestIsHiddenUntilItsClaimsAreSettled(t *testing.T) {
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
				requireReads := func(when string, reader context.Context, want int) {
					t.Helper()
					var read int
					if err := rig.requests.QueryRow(reader, `select count(*) from `+row.table+` where repo = 'acme/fresh'`).Scan(&read); err != nil || read != want {
						t.Errorf("%s reads %d rows, %v; want %d", when, read, err, want)
					}
				}
				requireReads("before the settlement, a reader of every project", rig.everyone, 1)
				requireReads("before the settlement, a member without HIDE", rig.outsider, map[bool]int{true: 0, false: 1}[asks])
				rig.settle(t)
				requireReads("after the settlement, a reader of every project", rig.everyone, 1)
				requireReads("after the settlement, a member without HIDE", rig.outsider, 0)
			})
		}
	}
}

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

// The policy reads the keys that are stored, and the guard the mark of the write that changed the claims.
func TestTheGuardRefusesAMarkedPullRequestThatThePolicyStillShows(t *testing.T) {
	t.Parallel()
	for _, marked := range []bool{true, false} {
		t.Run(fmt.Sprintf("with the mark %t", marked), func(t *testing.T) {
			t.Parallel()
			const number = 5
			rig, fake := newItemProtectionRig(t), newFakeGitHub(t)
			serveFirstSourcePull(t, fake, number, &firstSourcePull{title: rig.own + ": work", branch: "work", commits: []string{"Do the work"}})
			rig.refreshWhole(t, fake, number)
			require := func(when string, shown, admitted bool) {
				t.Helper()
				var shows, admits bool
				if err := rig.requests.QueryRow(rig.outsider, `select exists (select from pull_request_heads where repo = $1 and number = $2),
					(select admitted from public.pull_request_item_admission($1, $2))`, gadgetsRepo, number).Scan(&shows, &admits); err != nil || shows != shown || admits != admitted {
					t.Errorf("%s, the policy shows the head: %t, and the guard admits it: %t, %v; want %t and %t", when, shows, admits, err, shown, admitted)
				}
			}
			require("with its words read", true, true)
			rig.link(t, hiddenIssue, firstSourceURL(number))
			if !marked {
				claimMarkExec(t, rig.pool, `delete from pull_request_item_claim_marks`)
			}
			require("after a hidden issue linked it", true, !marked)
			if marked {
				rig.settle(t)
				require("after the settlement", false, false)
			}
		})
	}
}

// The member sees HIDE but not every project, so a row that kept the reserved target of unsettled claims would stay hidden.
func TestAMemberReadsThePullRequestOfTheirOwnWriteAtOnce(t *testing.T) {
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
		name    string
		do      func(t *testing.T, rig *itemProtectionRig)
		settled bool
	}{
		{"a push", func(t *testing.T, rig *itemProtectionRig) { pull(t, rig, hiddenIssue+": work") }, true},
		{"a link in their request", func(t *testing.T, rig *itemProtectionRig) {
			pull(t, rig, rig.own+": work")
			link(t, rig, rig.both, rig.requests)
		}, true},
		{"a link that no request settles", func(t *testing.T, rig *itemProtectionRig) {
			pull(t, rig, rig.own+": work")
			link(t, rig, rig.ctx, rig.pool)
		}, false},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			write.do(t, rig)
			var marks int
			if err := rig.pool.QueryRow(rig.ctx, `select count(*) from pull_request_item_claim_marks where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&marks); err != nil || (marks == 0) != write.settled {
				t.Fatalf("%d marks are left, %v; want none: %t", marks, err, write.settled)
			}
			for _, reader := range []struct {
				name string
				as   context.Context
				want bool
			}{{"the member", rig.both, true}, {"a member without HIDE", rig.outsider, !write.settled}} {
				var shown bool
				if err := rig.requests.QueryRow(reader.as, `select exists (select from pull_request_heads where repo = $1 and number = $2)`, gadgetsRepo, number).Scan(&shown); err != nil || shown != reader.want {
					t.Errorf("%s reads the head: %t, %v; want %t", reader.name, shown, err, reader.want)
				}
			}
		})
	}
}
