package delivery

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestPullRequestItemAdmissionHasOnlyMetadataAuthority(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	for _, function := range []string{
		"public.pull_request_item_admission(text,integer)", "public.pull_request_items_admission(text[],integer[])",
		"public.pull_request_repository_names(text[])",
	} {
		var stable, definer, pinned bool
		var grantees []string
		if err := rig.pool.QueryRow(rig.ctx, `select p.provolatile = 's', p.prosecdef,
			coalesce(p.proconfig @> array['search_path=pg_catalog, public, pg_temp'], false),
			array(select distinct a.grantee::regrole::text from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a
				where a.grantee <> p.proowner order by 1)
			from pg_proc p where p.oid = $1::text::regprocedure`, function).Scan(&stable, &definer, &pinned, &grantees); err != nil {
			t.Fatal(err)
		}
		if !stable || !definer || !pinned || !slices.Equal(grantees, []string{store.RequestRole, store.OpenRole}) {
			t.Errorf("%s stable=%t definer=%t pinned=%t granted to %v, want true, true, true and the two request roles alone",
				function, stable, definer, pinned, grantees)
		}
	}
	for _, raw := range []string{
		"public.pull_request_item_claims(text,integer)", "public.pull_request_item_current_claims(text,integer)",
		"public.pull_request_repository_named_unseen(text,text[])",
	} {
		var other bool
		if err := rig.pool.QueryRow(rig.ctx, `select exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a
				where a.grantee <> p.proowner)
			from pg_proc p where p.oid = $1::text::regprocedure`, raw).Scan(&other); err != nil {
			t.Fatal(err)
		}
		if other {
			t.Errorf("%s names issues and projects, and a role other than its owner may call it", raw)
		}
	}
	ctx := store.WithViewer(rig.ctx, store.Viewer{Person: "reader@example.com", Sees: []string{deliveryProject, "GDGT"}, Open: true})
	var role string
	if err := rig.requests.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("ordinary admission caller role=%q err=%v", role, err)
	}
}

func seedAdmissionItems(t *testing.T, rig *itemProtectionRig) {
	t.Helper()
	for _, number := range []int{901, 902, 906, 907} {
		pull := firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}}
		if number == 901 {
			pull.branch = "legion/" + rig.own
		}
		if number == 906 {
			pull.body = "Closes https://github.com/acme/gadgets/issues/61."
		}
		if number == 907 {
			pull.commits = []string{"feat: work\n\nDispatch: HIDE-1"}
		}
		storeFirstSourceDelivery(t, rig.ctx, rig.pool, number, pull, &rig.own)
		source := "external_link"
		if number == 901 {
			source = "branch"
		}
		if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, PullRequestHead{Repo: gadgetsRepo, Number: number,
			HeadSHA: firstSourceHead(number), HeadRef: pull.branch, BaseRef: "main", State: "open", IssueKey: &rig.own,
			AttributionSource: source, AttributionComplete: true, Title: pull.title, URL: firstSourceURL(number), EventAt: &firstSourceMerged}); err != nil {
			t.Fatal(err)
		}
		rig.link(t, rig.own, firstSourceURL(number))
	}
	storetest.StoreWholeRead(t, rig.pool, gadgetsRepo, 901, 902, 906, 907)
	rig.link(t, hiddenIssue, firstSourceURL(902)+"/files")
	rig.link(t, hiddenIssue, "https://github.com/acme/gadgets/issues/61")
	rig.link(t, rig.own, firstSourceURL(903))
	rig.link(t, rig.own, firstSourceURL(905))
	if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, PullRequestHead{Repo: gadgetsRepo, Number: 905,
		HeadSHA: firstSourceHead(905), HeadRef: "work", BaseRef: "main", State: "open", IssueKey: &rig.own,
		AttributionSource: "external_link", AttributionComplete: true, Title: "Work", URL: firstSourceURL(905), EventAt: &firstSourceMerged}); err != nil {
		t.Fatal(err)
	}
}

func TestNewestPullRequestItemHeadRetainsItsCanonicalRowIdentity(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 950)
	other := seedHeadIssue(t, ctx, pool, 951)
	none := seedHeadIssue(t, ctx, pool, 952)
	const fork = "acme/fork"
	const parent = "acme/widgets"
	const number = 950
	parentHead := PullRequestHead{
		Repo: parent, Number: number, HeadSHA: firstSourceHead(number), HeadRef: "legion/" + issue,
		BaseRef: "main", State: "open", IssueKey: &issue, AttributionSource: "branch",
		AttributionComplete: true, Title: "Work", URL: fmt.Sprintf("https://github.com/%s/pull/%d", parent, number),
		ReadVia: fork, EventAt: &firstSourceMerged, CheckedAt: &firstSourceMerged,
	}
	forkHead := parentHead
	forkHead.Repo, forkHead.ReadVia, forkHead.IssueKey = fork, "", &other
	forkHead.HeadRef, forkHead.URL = "legion/"+other, fmt.Sprintf("https://github.com/%s/pull/%d", fork, number)
	for _, head := range []PullRequestHead{parentHead, forkHead} {
		if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
			t.Fatal(err)
		}
	}
	var answers HeadAnswers
	for _, ephemeral := range []bool{false, true} {
		if ephemeral {
			head := parentHead
			head.HeadSHA, head.EventAt, head.CheckedAt = firstSourceHead(number+1), new(firstSourceMerged.Add(time.Minute)), new(firstSourceMerged.Add(time.Minute))
			answers.Add(CommitPulls{Heads: []PullRequestHead{head}})
		}
		want := NewestHead{Repo: fork, Number: number, HeadSHA: firstSourceHead(number)}
		if ephemeral {
			want.HeadSHA = firstSourceHead(number + 1)
		}
		q := &itemUseQueryCounter{Queryer: pool}
		got, key, found, err := NewestPullRequestItemHead(ctx, q, issue, answers)
		if err != nil || !found || got != want || key != (PullRequestKey{Repo: parent, Number: number}) {
			t.Errorf("ephemeral=%t newest=%+v key=%+v found=%t err=%v, want %+v canonical %s#%d", ephemeral, got, key, found, err, want, parent, number)
		}
		if q.queries != 1 {
			t.Errorf("ephemeral=%t newest metadata issued %d SQL reads, want 1", ephemeral, q.queries)
		}
		legacy, legacyFound, err := NewestPullRequestHead(ctx, pool, issue, answers)
		if err != nil || legacyFound != found || legacy != got {
			t.Errorf("ephemeral=%t existing newest wrapper=%+v found=%t err=%v, want same selection %+v/%t", ephemeral, legacy, legacyFound, err, got, found)
		}
	}
	got, key, found, err := NewestPullRequestItemHead(ctx, pool, none, HeadAnswers{})
	if err != nil || found || got != (NewestHead{}) || key != (PullRequestKey{}) {
		t.Errorf("issue without a head returned %+v key=%+v found=%t err=%v, want zero identities and false", got, key, found, err)
	}
}
