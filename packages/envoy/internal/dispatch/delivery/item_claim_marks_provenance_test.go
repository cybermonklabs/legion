package delivery

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestItemClaimMarksRawIdentityMoveKeepsBothItemsHeadProvenance(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	claimMarkExec(t, database.Pool, `insert into pull_request_heads (repo,number,head_sha,head_ref,base_ref,state)
		values ('Acme/Original.git', 17, 'original-head', 'original-branch', 'main', 'open')`)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	claimMarkExec(t, holder, store.PullRequestHeadLock, "acme/original", 17)
	claimMarkExec(t, holder, store.PullRequestHeadLock, "acme/moved", 18)
	claimMarkExec(t, database.Pool, `update pull_request_heads set repo = 'Acme/Moved.git', number = 18,
		head_sha = 'moved-head', head_ref = 'moved-branch' where repo = 'Acme/Original.git' and number = 17`)
	claimMarkExec(t, database.Pool, `delete from pull_request_heads where repo = 'Acme/Moved.git' and number = 18`)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		repo, sha, branch string
		number            int
	}{
		{"acme/original", "original-head", "original-branch", 17},
		{"acme/moved", "moved-head", "moved-branch", 18},
	} {
		var found bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pull_request_item_heads
			where repo = $1 and number = $2 and head_sha = $3 and head_ref = $4)`, want.repo, want.number, want.sha, want.branch).Scan(&found); err != nil || !found {
			t.Fatalf("retained %s#%d %s/%s=%t error=%v", want.repo, want.number, want.sha, want.branch, found, err)
		}
	}
}

func TestItemClaimMarksAnUnseenLowerIDRetainsItsHeadAfterALaterObservation(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	late, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = late.Rollback(context.Background()) }()
	claimMarkExec(t, late, `insert into pull_request_item_claim_marks (repo,number,head_sha,head_ref)
		values ('acme/late', 4, 'late-old-head', 'old-branch')`)
	claimMarkExec(t, database.Pool, `insert into pull_request_item_claim_marks (repo,number,head_sha,head_ref)
		values ('acme/late', 4, 'seen-new-head', 'new-branch')`)
	if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if err := late.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n := claimMarkCount(t, database.Pool); n != 1 {
		t.Fatalf("late lower-ID mark count=%d, want one", n)
	}
	if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
	var heads []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(head_sha order by head_sha) from pull_request_item_heads
		where repo = 'acme/late' and number = 4`).Scan(&heads); err != nil || !slices.Equal(heads, []string{"late-old-head", "seen-new-head"}) {
		t.Fatalf("retained heads=%v error=%v, want both late and seen provenance", heads, err)
	}
}

func TestItemClaimMarksDeferredOwnHeadInsertDeleteRetainsCanonicalOwnKeys(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	holder, err := rig.pool.Begin(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	claimMarkExec(t, holder, store.PullRequestHeadLock, gadgetsRepo, 905)
	claimMarkExec(t, rig.pool, `insert into pull_request_heads (repo,number,head_sha,head_ref,base_ref,state,issue_key,attribution_source)
		values ($1, 905, 'own-deferred', 'hidden-work', 'main', 'open', $2, 'title')`, gadgetsRepo, hiddenIssue)
	claimMarkExec(t, rig.pool, `delete from pull_request_heads where repo = $1 and number = 905`, gadgetsRepo)
	if err := holder.Rollback(rig.ctx); err != nil {
		t.Fatal(err)
	}
	if err := (&store.Store{Pool: rig.pool}).SettleItemClaimMarks(rig.ctx, ""); err != nil {
		t.Fatal(err)
	}
	var keys []string
	if err := rig.pool.QueryRow(rig.ctx, `select own_issue_keys from pull_request_items where repo = $1 and number = 905`, gadgetsRepo).Scan(&keys); err != nil || !slices.Equal(keys, []string{hiddenIssue}) {
		t.Fatalf("retained own keys=%v error=%v, want [%s]", keys, err, hiddenIssue)
	}
}

func (r *itemProtectionRig) spelledHead(t *testing.T, repo string, number int, sha, issue string) {
	t.Helper()
	claimMarkExec(t, r.pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source)
		values ($1, $2, $3, 'work', 'main', 'open', $4, 'branch')`, repo, number, sha, issue)
}

func (r *itemProtectionRig) readWhole(t *testing.T, repo string, number int, issue string) {
	t.Helper()
	claimMarkExec(t, r.pool, `insert into delivery_pull_requests (repo, number, title, url, author, issue_key,
		attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
		attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
		values ($1, $2, 'Work', 'https://github.com/' || $1::text || '/pull/' || $2::integer, 'octocat', $3,
			'{}', '{}', array[$3::text], '{}', '{}', '{}', '{}', $1)`, repo, number, issue)
	storetest.StoreWholeRead(t, r.pool, repo, number)
}

func (r *itemProtectionRig) requireSpelledAdmission(t *testing.T, when, repo string, number int, outsider, member bool) {
	t.Helper()
	for _, reader := range []struct {
		name string
		ctx  context.Context
		want bool
	}{{"a reader without HIDE", r.outsider, outsider}, {"a reader of HIDE", r.both, member}} {
		var role string
		var admitted bool
		if err := r.requests.QueryRow(reader.ctx, `select current_user::text, admitted from public.pull_request_item_admission($1::text, $2::integer)`,
			repo, number).Scan(&role, &admitted); err != nil {
			t.Fatal(err)
		}
		if role != store.RequestRole || admitted != reader.want {
			t.Errorf("%s, %s as %s is admitted to %s#%d: %t, want %t", when, reader.name, role, repo, number, admitted, reader.want)
		}
	}
}

func TestARepeatedGitSuffixNamesItsOwnItem(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	rig.spelledHead(t, "Acme/Twice", 17, "bare", rig.own)
	rig.spelledHead(t, "Acme/Twice.git", 18, "once", rig.own)
	rig.spelledHead(t, "Acme/Twice.git.git", 17, "twice", hiddenIssue)
	rig.settle(t)
	if left := claimMarkCount(t, rig.pool); left != 0 {
		t.Errorf("the settlement left %d marks", left)
	}
	var held []string
	if err := rig.pool.QueryRow(rig.ctx, `select array_agg(repo || '#' || number || ' ' || head_sha order by repo collate "C", number)
		from pull_request_item_heads where repo like 'acme/twice%'`).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if want := []string{"acme/twice#17 bare", "acme/twice#18 once", "acme/twice.git#17 twice"}; !slices.Equal(held, want) {
		t.Errorf("the items hold %q, want %q", held, want)
	}
	for _, spelled := range []struct {
		repo   string
		hidden bool
	}{{"acme/twice", false}, {"Acme/Twice.git", false}, {"Acme/Twice.git.git", true}} {
		rig.requireSpelledAdmission(t, "once settled", spelled.repo, 17, !spelled.hidden, true)
		use, err := ReadGitHubItemUse(rig.ctx, rig.pool, spelled.repo, "number", "17", []string{deliveryProject, "GDGT"}, false, true)
		if err != nil || use.Hidden != spelled.hidden {
			t.Errorf("the lookup of %s#17 hides it: %t, %v, want %t", spelled.repo, use.Hidden, err, spelled.hidden)
		}
	}
}

func (r *itemProtectionRig) requireUnsettledWrite(t *testing.T, repo string, number int, write func(pgx.Tx), hides bool, wantMarks int) {
	t.Helper()
	r.requireSpelledAdmission(t, "before the write", repo, number, true, true)
	if err := pgx.BeginFunc(r.ctx, r.pool, func(tx pgx.Tx) error {
		claimMarkExec(t, tx, store.PullRequestHeadLock, repo, number)
		write(tx)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.requireSpelledAdmission(t, "before the mark settles", repo, number, !hides, true)
	if waiting := claimMarkCount(t, r.pool); waiting != wantMarks {
		t.Fatalf("the committed write left %d marks, want %d that wait for the worker", waiting, wantMarks)
	}
	r.settle(t)
	if left := claimMarkCount(t, r.pool); left != 0 {
		t.Errorf("the settlement left %d marks", left)
	}
	r.requireSpelledAdmission(t, "once settled", repo, number, !hides, true)
}

func TestAnUnsettledWriteHidesAPullRequestThatWasReadable(t *testing.T) {
	t.Parallel()
	const privateLink = `insert into issue_external_links (issue_key, url, kind) values ('HIDE-1', 'https://github.com/' || $1::text || '/pull/' || $2::integer, 'url')`
	for _, repo := range []string{"acme/readable", "Acme/Readable.git", "Acme/Readable.git.git"} {
		for _, write := range []struct {
			name, statement string
			hides           bool
		}{
			{"a private link", privateLink, true},
			{"a title that names a private issue", `update pull_request_heads set title = 'HIDE-1: work' where repo = $1 and number = $2`, true},
			{"a branch that names a private issue", `update pull_request_heads set head_ref = 'legion/HIDE-1' where repo = $1 and number = $2`, true},
			{"a title that names a readable issue", `update pull_request_heads set title = 'GDGT-501: work' where repo = $1 and number = $2`, false},
		} {
			t.Run(repo+" "+write.name, func(t *testing.T) {
				t.Parallel()
				rig := newItemProtectionRig(t)
				rig.spelledHead(t, repo, 19, "readable", rig.own)
				if write.statement == privateLink {
					rig.readWhole(t, repo, 19, rig.own)
				}
				rig.settle(t)
				rig.requireUnsettledWrite(t, repo, 19, func(tx pgx.Tx) {
					claimMarkExec(t, tx, write.statement, repo, 19)
				}, write.hides, 1)
			})
		}
	}
	for _, producer := range []string{"installed-80704", "renderer"} {
		t.Run("direct-link-int32/"+producer, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			if producer == "renderer" {
				claimMarkExec(t, rig.pool, itemClaimMarksTriggersSQL())
			}
			readable := func(t *testing.T, repo string, number int) {
				t.Helper()
				rig.spelledHead(t, repo, number, "readable", rig.own)
				rig.readWhole(t, repo, number, rig.own)
				var claimsUnread, wordsUnread bool
				var cited []string
				if err := rig.pool.QueryRow(rig.ctx, `select item_claims_unread, item_words_unread, cited_addresses
					from pull_request_items where repo = $1 and number = $2`, repo, number).Scan(&claimsUnread, &wordsUnread, &cited); err != nil {
					t.Fatal(err)
				}
				if claimsUnread || wordsUnread || len(cited) != 0 {
					t.Fatalf("the settled item has unread claims %t, unread words %t and citations %q, want all read and no citations",
						claimsUnread, wordsUnread, cited)
				}
			}
			for _, number := range []int{1, 999999999, 1000000000, 2147483647} {
				t.Run(strconv.Itoa(number), func(t *testing.T) {
					for _, link := range []struct {
						name, repo, issue string
						hides             bool
					}{
						{"private", "acme/int32-private", hiddenIssue, true},
						{"readable", "acme/int32-readable", rig.own, false},
					} {
						t.Run(link.name, func(t *testing.T) {
							readable(t, link.repo, number)
							rig.requireUnsettledWrite(t, link.repo, number, func(tx pgx.Tx) {
								claimMarkExec(t, tx, `insert into issue_external_links (issue_key, url, kind)
									values ($1, $2, 'url')`, link.issue,
									"https://github.com/"+link.repo+"/pull/"+strconv.Itoa(number))
							}, link.hides, 1)
						})
					}
				})
			}
			const invalidRepo, controlNumber = "acme/int32-invalid", 19
			readable(t, invalidRepo, controlNumber)
			for _, invalid := range []struct{ name, digits string }{
				{"zero", "0"},
				{"negative", "-1"},
				{"overflow", "2147483648"},
				{"very-long", strings.Repeat("9", 1024)},
			} {
				t.Run(invalid.name, func(t *testing.T) {
					rig.requireUnsettledWrite(t, invalidRepo, controlNumber, func(tx pgx.Tx) {
						claimMarkExec(t, tx, `insert into issue_external_links (issue_key, url, kind)
							values ($1, $2, 'url')`, hiddenIssue,
							"https://github.com/"+invalidRepo+"/pull/"+invalid.digits)
					}, false, 0)
				})
			}
		})
	}
}

func TestALinkAHeadAndANamingCountForOneItem(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	rig.spelledHead(t, "Acme/Pair", 21, "bare", rig.own)
	rig.readWhole(t, "Acme/Pair", 21, rig.own)
	rig.spelledHead(t, "Acme/Pair.git.git", 21, "twice", rig.own)
	rig.settle(t)
	rig.link(t, hiddenIssue, "https://github.com/acme/pair.git/pull/21")
	claimMarkExec(t, rig.pool, `insert into pull_request_item_claim_marks (repo, number) values ('acme/pair.git', 21)`)
	for _, when := range []string{"before the marks settle", "once the marks settled"} {
		rig.requireSpelledAdmission(t, when, "acme/pair", 21, false, true)
		rig.requireSpelledAdmission(t, when, "acme/pair.git.git", 21, true, true)
		rig.settle(t)
	}

	rig.spelledHead(t, "Acme/Seen.git", 22, "seen", rig.own)
	claimMarkExec(t, rig.pool, `delete from pull_request_item_claim_marks`)
	claimMarkExec(t, rig.pool, `update issues set repo = 'acme/named.git' where key = $1`, hiddenIssue)
	for _, item := range []struct {
		name            string
		observed, named bool
	}{{"acme/seen", true, false}, {"acme/seen.git", false, false}, {"acme/named", false, true}, {"acme/named.git", false, false}} {
		var observed, named bool
		if err := rig.pool.QueryRow(rig.ctx, `select c.observed, public.pull_request_repository_named_unseen($1, array['GDGT'])
			from public.pull_request_item_current_claims($1, 22) c`, item.name).Scan(&observed, &named); err != nil {
			t.Fatal(err)
		}
		if observed != item.observed || named != item.named {
			t.Errorf("item %s#22 is observed: %t, and a hidden project names its repository: %t; want %t and %t", item.name, observed, named, item.observed, item.named)
		}
	}
}

func TestAHeadWriteSettlesItsItemOnlyUnderTheItemsOwnKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		repo    string
		settles bool
	}{{"Acme/Keyed", true}, {"Acme/Keyed.git", false}} {
		t.Run(tc.repo, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			if err := withPullRequestHeadLock(rig.ctx, rig.pool, tc.repo, 20, func(tx pgx.Tx) error {
				_, err := tx.Exec(rig.ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source)
					values ($1, 20, 'abcdef0123', 'secret-work', 'main', 'open', $2, 'branch')`, tc.repo, hiddenIssue)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if settled := claimMarkCount(t, rig.pool) == 0; settled != tc.settles {
				t.Errorf("the write settled its item: %t, want %t", settled, tc.settles)
			}
			for _, when := range []string{"before the worker", "after the worker"} {
				for kind, id := range map[string]string{"commit": "abcdef01", "branch": "secret-work"} {
					use, err := ReadGitHubItemUse(rig.ctx, rig.pool, "acme/keyed", kind, id, []string{deliveryProject, "GDGT"}, false, true)
					if err != nil || !use.Hidden {
						t.Errorf("%s, the %s of a hidden pull request is hidden: %t, %v", when, kind, use.Hidden, err)
					}
				}
				rig.settle(t)
			}
		})
	}
}

func TestAGitSpelledHeadWriteAndAHolderOfItsItemBothFinish(t *testing.T) {
	t.Parallel()
	const number = 931
	const spelled = gadgetsRepo + ".git"
	for _, holder := range []struct {
		name string
		hold func(ctx context.Context, pool *store.Pool) error
	}{
		{"a settlement", func(ctx context.Context, pool *store.Pool) error {
			return (&store.Store{Pool: pool}).SettleItemClaimMarks(ctx, "")
		}},
		{"a refused read", func(ctx context.Context, pool *store.Pool) error {
			return refuseObservedItemRead(ctx, pool, PullRequestKey{Repo: gadgetsRepo, Number: number}, time.Now())
		}},
	} {
		for _, step := range []struct {
			name  string
			write func(ctx context.Context, tx pgx.Tx) error
		}{
			{"storing refused words", func(ctx context.Context, tx pgx.Tx) error {
				return storeReadWords(ctx, tx, PullRequestHead{Repo: spelled, Number: number, itemWordsRefused: true})
			}},
			{"locking the rows ahead of its delivery row", func(ctx context.Context, tx pgx.Tx) error {
				return lockRowsAheadOfDeliveries(ctx, tx, []string{spelled}, []int{number})
			}},
		} {
			t.Run(step.name+" beside "+holder.name, func(t *testing.T) {
				t.Parallel()
				rig := newItemProtectionRig(t)
				for _, repo := range []string{gadgetsRepo, spelled} {
					claimMarkExec(t, rig.pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source)
						values ($1, $2, 'stored', 'work', 'main', 'open', $3, 'external_link')`, repo, number, rig.own)
				}
				claimMarkExec(t, rig.pool, `insert into delivery_pull_requests (repo, number, title, url, author) values ($1, $2, 'Work', $3, 'carol')`,
					spelled, number, firstSourceURL(number))
				rig.settle(t)
				claimMarkExec(t, rig.pool, `insert into pull_request_item_claim_marks (repo, number, own_issue_keys) values ($1, $2, array[$3::text])`,
					gadgetsRepo, number, hiddenIssue)
				writer, err := rig.pool.Begin(rig.ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = writer.Rollback(context.Background()) }()
				if err := lockHeadLinkReadOf(rig.ctx, writer, spelled, number); err != nil {
					t.Fatal(err)
				}
				claimMarkExec(t, writer, `update pull_request_heads set head_sha = 'pushed' where repo = $1 and number = $2`, spelled, number)
				held := make(chan error, 1)
				go func() { held <- holder.hold(rig.ctx, rig.pool) }()
				storetest.WaitForLockWaiters(t, writer, 1)
				if err := step.write(rig.ctx, writer); err != nil {
					t.Fatalf("beside %s: %v", holder.name, err)
				}
				if err := writer.Commit(rig.ctx); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, holder.name+" after the head write", held); err != nil {
					t.Fatal(err)
				}
				rig.settle(t)
				var claimed int
				if err := rig.pool.QueryRow(rig.ctx, `select count(*) from pull_request_heads where number = $1 and $2 = any(item_claim_issue_keys)`,
					number, hiddenIssue).Scan(&claimed); err != nil || claimed != 2 {
					t.Errorf("%d heads hold the claim of the mark, %v, want both spellings", claimed, err)
				}
			})
		}
	}
}
