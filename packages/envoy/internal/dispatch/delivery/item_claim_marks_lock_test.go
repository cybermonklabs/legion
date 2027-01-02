//go:build testhooks

package delivery

import (
	"cmp"
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A new issue with a link locks its key and then the link's address, so a removal that locked them the other way round
// could deadlock with it.
func TestARemovalLocksTheKeysThatItLeavesBeforeAnAddress(t *testing.T) {
	t.Parallel()
	const repo, number = "acme/removed", 932
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	claimMarkExec(t, database.Pool, `alter table delivery_pull_requests disable trigger user`)
	for spelled, words := range map[string]struct{ keys, cited []string }{
		repo:          {keys: []string{hiddenIssueKey}, cited: []string{}},
		repo + ".git": {keys: []string{}, cited: []string{"https://github.com/acme/removed/issues/9"}},
	} {
		claimMarkExec(t, database.Pool, `insert into delivery_pull_requests (repo, number, title, url, author, attribution_title_keys, attribution_cited_issues,
				attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys,
				attribution_title_only_keys, attribution_head_repo)
			values ($1::text, $2, 'Work', 'https://github.com/acme/removed/pull/932', 'octocat', $3, $4, '{}', '{}', '{}', '{}', '{}', $1::text)`,
			spelled, number, words.keys, words.cited)
	}
	claimMarkExec(t, database.Pool, `alter table delivery_pull_requests enable trigger user`)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	claimMarkExec(t, holder, `select pg_advisory_xact_lock($1, `+store.ValueLockKey("issues", "$2::text")+`)`, store.ValueLockNamespace, hiddenIssueKey)
	removed := make(chan error, 1)
	go func() {
		removed <- pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if err := LockPullRequestHead(ctx, tx, repo, number); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `delete from delivery_pull_requests where repo = $1 and number = $2`, repo, number)
			return err
		})
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
	if early := sharedValueLocksHeld(t, database.Pool); early != 0 {
=======
	if early := sharedValueLocksHeld(t, database.Pool, fmt.Sprintf("%s#%d", repo, number)); early != 0 {
>>>>>>> 7d74987e09d8
		t.Errorf("the removal waits for the key that it leaves and holds %d locks on addresses, want none", early)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the removal to commit", removed); err != nil {
		t.Fatal(err)
	}
}

<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
func sharedValueLocksHeld(t *testing.T, q store.Queryer) (held int) {
	t.Helper()
	if err := q.QueryRow(t.Context(), `select count(*) from pg_locks where locktype = 'advisory' and granted and mode = 'ShareLock'
		and classid = $1 and database = (select oid from pg_database where datname = current_database())`, store.ValueLockNamespace).Scan(&held); err != nil {
=======
func sharedValueLocksHeld(t *testing.T, q store.Queryer, items ...string) (held int) {
	t.Helper()
	if err := q.QueryRow(t.Context(), `select count(*) from pg_locks where locktype = 'advisory' and granted and mode = 'ShareLock'
		and classid = $1 and database = (select oid from pg_database where datname = current_database())
		and objid::bigint not in (select `+store.ValueLockKey("pull_request_items", "item")+`::bigint & 4294967295 from unnest($2::text[]) item)`,
		store.ValueLockNamespace, items).Scan(&held); err != nil {
>>>>>>> 7d74987e09d8
		t.Fatal(err)
	}
	return held
}

// A head stores its title first and its body last, and each settles its item. So the first settlement could take the address
// that a mark of the item holds before the second asks for what the body names. The item can store that key already, for the
// title that the head has until then.
func TestAHeadLocksWhatItsWordsNameBeforeItsFirstWrite(t *testing.T) {
	t.Parallel()
	const number, unmade = 934, "GDGT-900"
	address := store.ValueLockKey("issue_external_links", store.GitHubItemNamed("$2::text"))
	for _, tc := range []struct {
		name, title     string
		stored, address bool
	}{
		{name: "a new head whose body names a key"},
		{name: "a stored head whose title named the key that its body names now", title: unmade + ": work", stored: true},
		{name: "a stored head whose body names a key", stored: true},
		{name: "a stored head whose body cites an address", stored: true, address: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			var cited, marked string
			if err := rig.pool.QueryRow(rig.ctx, `with cited as (
					select url, `+store.ValueLockKey("issue_external_links", store.GitHubItemNamed("url"))+` as key
					from generate_series(1, 99) number cross join lateral (select 'https://github.com/acme/gadgets/issues/' || number as url) address)
				select (array_agg(url order by key))[1], (array_agg(url order by key desc))[1] from cited`).Scan(&cited, &marked); err != nil {
				t.Fatal(err)
			}
			pull := firstSourcePull{title: cmp.Or(tc.title, "Work"), branch: "work", commits: []string{"feat: work"}}
			fake := newFakeGitHub(t)
			serveFirstSourcePull(t, fake, number, &pull)
			read := func() error {
				return NewAttributor().RefreshPullRequestHead(rig.ctx, rig.pool, fake.newTestClient(), nil, nil, gadgetsRepo, number, time.Now())
			}
			if tc.stored {
				if err := read(); err != nil {
					t.Fatalf("store the head: %v", err)
				}
			}
			citingDelivery(t, rig.pool, number, []string{marked})

			holder, err := rig.pool.Begin(rig.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			pull.title, pull.updated = "Later work", firstSourceMerged.Add(time.Hour).Format(time.RFC3339)
			if tc.address {
				pull.body = "Closes " + cited + "."
				claimMarkExec(t, holder, `select pg_advisory_xact_lock($1, `+address+`)`, store.ValueLockNamespace, cited)
			} else {
				pull.body = "The work.\n\nDispatch: " + unmade
				claimMarkExec(t, holder, `select pg_advisory_xact_lock($1, `+store.ValueLockKey("issues", "$2::text")+`)`, store.ValueLockNamespace, unmade)
			}
			stored := make(chan error, 1)
			go func() { stored <- read() }()
			storetest.WaitForLockWaiters(t, holder, 1)
			if early := sharedValueLocksHeld(t, rig.pool); early != 0 {
				t.Errorf("the head waits for what its body names and holds %d locks on other keys and addresses, want none", early)
			}
			if err := holder.Rollback(rig.ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the head to be stored", stored); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A move settles the item of each name of the pull request, and the title that it takes along names a key that the item of
// the new name does not hold.
func TestAMoveLocksTheKeysOfBothItemsBeforeAnAddress(t *testing.T) {
	t.Parallel()
	const unmade = "GDGT-900"
	for _, kept := range []bool{false, true} {
		t.Run(fmt.Sprintf("onto a stored row %t", kept), func(t *testing.T) {
			t.Parallel()
			pool, _ := deliveryTestPool(t)
			ctx := testwait.Context(t)
			var number int
			if err := pool.QueryRow(ctx, `select min(number) from generate_series(700, 799) number
				where `+store.PullRequestHeadLockKeyOf("$1::text")+` < `+store.PullRequestHeadLockKeyOf("$2::text"), forkRepo, parentRepo).Scan(&number); err != nil {
				t.Fatal(err)
			}
			storeForkKeyedRow(t, ctx, pool, number, parentURL(number), "open", seedHeadIssue(t, ctx, pool, 61), time.Now().Add(-48*time.Hour))
			if !kept {
				claimMarkExec(t, pool, `update pull_request_heads set title = $1 where repo = $2 and number = $3`, unmade+": work", forkRepo, number)
			}
			if err := (&store.Store{Pool: pool}).SettleItemClaimMarks(ctx, ""); err != nil {
				t.Fatal(err)
			}
			if kept {
				claimMarkExec(t, pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, url, attribution_source, event_at)
					select $1, number, head_sha, head_ref, base_ref, state, $2, url, 'none', event_at from pull_request_heads where repo = $3 and number = $4`,
					parentRepo, unmade+": work", forkRepo, number)
			}
			claimMarkExec(t, pool, `insert into delivery_pull_requests (repo, number, title, url, author, attribution_title_keys, attribution_cited_issues,
					attribution_branch_keys, attribution_commit_keys)
				values ($1, $2, 'Work', $3, 'octocat', '{}', array['https://github.com/acme/gadgets/issues/9'], '{}', '{}')`, forkRepo, number, parentURL(number))

			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			claimMarkExec(t, holder, `select pg_advisory_xact_lock($1, `+store.ValueLockKey("issues", "$2::text")+`)`, store.ValueLockNamespace, unmade)
			moved := make(chan error, 1)
			go func() { moved <- moveForkHead(ctx, pool, number) }()
			storetest.WaitForLockWaiters(t, holder, 1)
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
			if early := sharedValueLocksHeld(t, pool); early != 0 {
=======
			if early := sharedValueLocksHeld(t, pool, fmt.Sprintf("%s#%d", forkRepo, number), fmt.Sprintf("%s#%d", parentRepo, number)); early != 0 {
>>>>>>> 7d74987e09d8
				t.Errorf("the move waits for the key of the title and holds %d locks on addresses, want none", early)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the move to end", moved); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTheWordsOfOnePullRequestTakeABoundedNumberOfLocks(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const number, named = 935, 20000
	tx, err := rig.pool.Begin(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	claimMarkExec(t, tx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, commit_keys, commit_trailer_keys)
		select $1, $2, 'first', 'work', 'main', 'open', 'Work', array(select 'GDGT-' || n from generate_series(1000, 999 + $3::integer) n), '{}'`, gadgetsRepo, number, named)
	cited := make([]string, named)
	for index := range cited {
		cited[index] = fmt.Sprintf("https://github.com/acme/cited/issues/%d", index+1)
	}
	citingDelivery(t, tx, number, cited)
	claimMarkExec(t, tx, `select settle_pull_request_item_claim_marks($1, $2)`, gadgetsRepo, number)
	var keys, addresses int
	if err := tx.QueryRow(rig.ctx, `select cardinality(unfound_issue_keys), cardinality(cited_addresses) from pull_request_items where repo = $1 and number = $2`,
		gadgetsRepo, number).Scan(&keys, &addresses); err != nil {
		t.Fatal(err)
	}
	if keys != named || addresses != named {
		t.Fatalf("the item holds %d keys and %d addresses, want %d of each", keys, addresses, named)
	}
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
	if held := sharedValueLocksHeld(t, tx); held != 2*store.ValueLocks {
=======
	if held := sharedValueLocksHeld(t, tx, fmt.Sprintf("%s#%d", gadgetsRepo, number)); held != 2*store.ValueLocks {
>>>>>>> 7d74987e09d8
		t.Errorf("a pull request with %d keys and %d addresses holds %d locks on them, want %d for each kind", named, named, held, store.ValueLocks)
	}
}

func TestItemClaimMarkOnlyLinkCommitsWhileItemChildAndGrandchildAreHeld(t *testing.T) {
	t.Parallel()
	for _, held := range []struct{ name, sql string }{
		{"item", `select from pull_request_items where repo = 'acme/gadgets' and number = 906 for update`},
		{"child", `select from delivery_runs where repo = 'acme/gadgets' and run_id = 906 for update`},
		{"grandchild", `select from delivery_run_jobs where repo = 'acme/gadgets' and run_id = 906 for update`},
	} {
		t.Run(held.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			claimMarkExec(t, rig.pool, `insert into pull_request_heads (repo,number,head_sha,head_ref,base_ref,state,issue_key,attribution_source)
				values ($1,906,'held-closure','work','main','open',$2,'external_link')`, gadgetsRepo, rig.own)
			database := &store.Store{Pool: rig.pool}
			if err := database.SettleItemClaimMarks(rig.ctx, ""); err != nil {
				t.Fatal(err)
			}
			rig.recordRun(t, 906)
			holder, err := rig.pool.Begin(rig.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			claimMarkExec(t, holder, held.sql)
			writer, err := rig.pool.Begin(rig.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Rollback(context.Background()) }()
			written := make(chan error, 1)
			go func() {
				_, err := writer.Exec(rig.ctx, `insert into issue_external_links(issue_key,url,kind)
					values ($1,'https://github.com/acme/gadgets/pull/906/files','url')`, hiddenIssue)
				if err == nil {
					err = writer.Commit(rig.ctx)
				}
				written <- err
			}()
			if err := testwait.Receive(t, "the link to commit without acquiring a held "+held.name, written); err != nil {
				t.Fatal(err)
			}
			if n := claimMarkCount(t, rig.pool); n == 0 {
				t.Fatal("the unmarked link committed without a repair mark")
			}
			if err := holder.Rollback(rig.ctx); err != nil {
				t.Fatal(err)
			}
			if err := database.SettleItemClaimMarks(rig.ctx, ""); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestItemClaimMarkedWriterConsumesVisibleMarksInItsTransaction(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	claimMarkExec(t, rig.pool, `insert into pull_request_item_claim_marks(repo,number,head_sha,head_ref,own_issue_keys)
		values ('acme/gadgets',907,'earlier-head','earlier-branch',array['HIDE-1'])`)
	head := PullRequestHead{Repo: gadgetsRepo, Number: 907, HeadSHA: "current-head", HeadRef: "work", BaseRef: "main",
		State: "open", IssueKey: &rig.own, AttributionSource: "branch", AttributionComplete: true}
	if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, head); err != nil {
		t.Fatal(err)
	}
	var marks int
	var retained bool
	if err := rig.pool.QueryRow(rig.ctx, `select
		(select count(*) from pull_request_item_claim_marks where repo=$1 and number=907),
		exists(select from pull_request_item_heads where repo=$1 and number=907 and head_sha='earlier-head')`, gadgetsRepo).Scan(&marks, &retained); err != nil || marks != 0 || !retained {
		t.Fatalf("same-transaction visible marks=%d retained earlier head=%t error=%v", marks, retained, err)
	}
}

// A settlement does its work in the one statement that waits for the locks, so the role's limit ends it beside a save that
// stays open. Another save could wait for the locks that it holds.
func TestASettlementThatWaitsForASaveEndsAndKeepsItsMarks(t *testing.T) {
	t.Parallel()
	const repo, number, limit = "acme/waiting", 936, 2 * time.Second
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	storetest.SetRoleDefault(t, database, limit)
	limited := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	claimMarkExec(t, database.Pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title, attribution_source)
		values ($1, $2, 'first', 'work', 'main', 'open', $3, 'none')`, repo, number, hiddenIssueKey+": work")
	marks := func() (left int) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select count(*) from pull_request_item_claim_marks where repo = $1 and number = $2`, repo, number).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return left
	}
	before := marks()
	if before == 0 {
		t.Fatal("the head left no mark, or this test reads nothing")
	}
	save, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = save.Rollback(context.Background()) }()
	claimMarkExec(t, save, `select pg_advisory_xact_lock($1, `+store.ValueLockKey("issues", "$2::text")+`)`, store.ValueLockNamespace, hiddenIssueKey)
	if err := limited.SettleItemClaimMarks(ctx, ""); !store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("the settlement beside the open save ends with %v, want it ended by the limit of %s", err, limit)
	}
	if after := marks(); after != before {
		t.Errorf("the settlement that ended left %d marks, want %d as before it", after, before)
	}
	if err := save.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := limited.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatalf("the next settlement: %v", err)
	}
	if after := marks(); after != 0 {
		t.Errorf("the next settlement left %d marks, want none", after)
	}
}
