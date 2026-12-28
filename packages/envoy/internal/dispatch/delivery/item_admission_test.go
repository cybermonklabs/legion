package delivery

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPullRequestItemAdmissionUsesOnlyTheBoundRawViewer(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	seedAdmissionItems(t, rig)
	for _, reader := range []struct {
		name   string
		viewer store.Viewer
		want   []PullRequestItemUse
	}{
		{"partial", store.Viewer{Person: "reader@example.com", Sees: []string{deliveryProject, "GDGT"}, Open: true}, []PullRequestItemUse{
			{TargetProjectKeys: []string{"GDGT"}},
			{GitHubItemUse: GitHubItemUse{Hidden: true}},
			{GitHubItemUse: GitHubItemUse{UnobservedKind: true}},
			{GitHubItemUse: GitHubItemUse{UnobservedKind: true}},
			{GitHubItemUse: GitHubItemUse{Hidden: true}},
			{GitHubItemUse: GitHubItemUse{Hidden: true}},
			{GitHubItemUse: GitHubItemUse{Hidden: true}},
		}},
		{"all keys without the authoritative marker", store.Viewer{Person: "reader@example.com", Sees: []string{deliveryProject, "GDGT", "HIDE", "SEALED"}, Open: true}, []PullRequestItemUse{
			{TargetProjectKeys: []string{"GDGT"}},
			{TargetProjectKeys: []string{"GDGT", "HIDE"}},
			{GitHubItemUse: GitHubItemUse{UnobservedKind: true}},
			{},
			{GitHubItemUse: GitHubItemUse{Hidden: true}},
			{TargetProjectKeys: []string{"GDGT", "HIDE"}},
			{TargetProjectKeys: []string{"GDGT", "HIDE"}},
		}},
		{"authoritative every project", store.Viewer{Person: "reader@example.com", Sees: []string{deliveryProject, "GDGT", "HIDE", "SEALED"}, Open: true, EveryProject: true}, []PullRequestItemUse{
			{TargetProjectKeys: []string{"GDGT"}},
			{TargetProjectKeys: []string{"GDGT", "HIDE"}},
			{TargetProjectKeys: []string{"GDGT"}},
			{},
			{TargetProjectKeys: []string{store.EveryProjectTarget, "GDGT"}},
			{TargetProjectKeys: []string{"GDGT", "HIDE"}},
			{TargetProjectKeys: []string{"GDGT", "HIDE"}},
		}},
	} {
		t.Run(reader.name, func(t *testing.T) {
			for _, owner := range []bool{false, true} {
				t.Run(fmt.Sprintf("owner_%t", owner), func(t *testing.T) {
					ctx := store.WithViewer(rig.ctx, reader.viewer)
					pool := rig.requests
					if owner {
						pool = rig.pool
					}
					tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(ctx)
					if owner {
						if err := store.SetViewer(ctx, tx, reader.viewer); err != nil {
							t.Fatal(err)
						}
					}
					for index, want := range reader.want {
						admitted, targets := readSQLItemAdmission(t, ctx, tx, 901+index)
						if expected := !want.Hidden && !want.UnobservedKind; admitted != expected || !slices.Equal(targets, want.TargetProjectKeys) {
							t.Errorf("#%d admitted=%t targets=%v, want admitted=%t targets=%v", 901+index, admitted, targets, expected, want.TargetProjectKeys)
						}
					}
				})
			}
		})
	}
}

func TestPullRequestItemAdmissionHasOnlyMetadataAuthority(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	for _, function := range []string{"public.pull_request_item_admission(text,integer)", "public.pull_request_items_admission(text[],integer[])"} {
		var stable, definer, pinned, public, request, reader bool
		if err := rig.pool.QueryRow(rig.ctx, `select p.provolatile = 's', p.prosecdef,
			coalesce(p.proconfig @> array['search_path=pg_catalog, public, pg_temp'], false),
			exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) a where a.grantee = 0 and a.privilege_type = 'EXECUTE'),
			has_function_privilege('dispatch_app', p.oid, 'EXECUTE'),
			has_function_privilege('dispatch_reader', p.oid, 'EXECUTE')
			from pg_proc p where p.oid = $1::text::regprocedure`, function).Scan(&stable, &definer, &pinned, &public, &request, &reader); err != nil {
			t.Fatal(err)
		}
		if !stable || !definer || !pinned || public || !request || reader {
			t.Errorf("%s stable=%t definer=%t pinned=%t public=%t request=%t reader=%t", function, stable, definer, pinned, public, request, reader)
		}
	}
	for _, raw := range []string{
		"public.pull_request_item_claims(text,integer)", "public.pull_request_item_current_claims(text,integer)",
		"public.pull_request_repository_named_unseen(text,text[])",
	} {
		var request, reader bool
		if err := rig.pool.QueryRow(rig.ctx, `select has_function_privilege('dispatch_app', $1::text::regprocedure, 'EXECUTE'),
			has_function_privilege('dispatch_reader', $1::text::regprocedure, 'EXECUTE')`, raw).Scan(&request, &reader); err != nil {
			t.Fatal(err)
		}
		if request || reader {
			t.Errorf("%s, which names issues and projects, request=%t reader=%t, want neither", raw, request, reader)
		}
	}
	ctx := store.WithViewer(rig.ctx, store.Viewer{Person: "reader@example.com", Sees: []string{deliveryProject, "GDGT"}, Open: true})
	var role string
	if err := rig.requests.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("ordinary admission caller role=%q err=%v", role, err)
	}
}

func TestDeliveryItemAdmissionPrecedesTheBoundAndCount(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	seedAdmissionItems(t, rig)
	for _, number := range []int{901, 902} {
		merged := firstSourceMerged.Add(time.Duration(903-number) * time.Minute)
		if number == 902 {
			merged = firstSourceMerged
		}
		if _, err := rig.pool.Exec(rig.ctx, `update delivery_pull_requests set merged_at=$3, unfetchable_at=now(), unfetchable_reason='unavailable' where repo=$1 and number=$2`, gadgetsRepo, number, merged); err != nil {
			t.Fatal(err)
		}
	}
	q := &admissionBoundQueryer{Queryer: rig.requests}
	rows, err := ListPullRequestsInWindow(rig.outsider, q, firstSourceMerged, firstSourceMerged.Add(time.Hour))
	if err != nil || len(rows) != 1 || rows[0].Number != 901 {
		t.Fatalf("one admitted slot returned %+v err=%v, want own-source #901 after hidden earlier #902", rows, err)
	}
	if q.queries != 1 {
		t.Errorf("bounded window issued %d candidate reads, want one", q.queries)
	}
	count, err := CountUnfetchablePullRequests(rig.outsider, rig.requests)
	if err != nil || count != 1 {
		t.Errorf("unfetchable admitted count=%d err=%v, want 1", count, err)
	}
	day := time.Date(firstSourceMerged.Year(), firstSourceMerged.Month(), firstSourceMerged.Day(), 0, 0, 0, 0, time.UTC)
	q.queries = 0
	days, refused, err := ListPullRequestsOnDays(rig.outsider, q, []time.Time{day})
	if err != nil || len(days) != 1 || len(days[0]) != 1 || days[0][0].Number != 901 || len(refused) != 1 || refused[0] != nil {
		t.Errorf("bounded day rows=%+v refused=%+v err=%v, want one admitted #901 and no refusal", days, refused, err)
	}
	if q.queries != 1 {
		t.Errorf("bounded day issued %d candidate reads, want one", q.queries)
	}
}

func TestSharedPullRequestItemChoosesTheFirstAdmittedAssociation(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const from = "1111111111111111111111111111111111111111"
	const to = "2222222222222222222222222222222222222222"
	for _, number := range []int{911, 912} {
		pull := firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}}
		source := "external_link"
		if number == 912 {
			pull.branch, source = "legion/"+rig.own, "branch"
		}
		storeFirstSourceDelivery(t, rig.ctx, rig.pool, number, pull, &rig.own)
		if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, PullRequestHead{Repo: gadgetsRepo, Number: number,
			HeadSHA: to, HeadRef: pull.branch, BaseRef: "main", State: "open", IssueKey: &rig.own,
			AttributionSource: source, AttributionComplete: true, Title: pull.title,
			URL: firstSourceURL(number), EventAt: &firstSourceMerged}); err != nil {
			t.Fatal(err)
		}
		if _, err := rig.pool.Exec(rig.ctx, `insert into pull_request_former_heads(repo,number,head_sha,event_at) values($1,$2,$3,$4)`, gadgetsRepo, number, from, firstSourceMerged); err != nil {
			t.Fatal(err)
		}
		if number == 911 {
			rig.link(t, hiddenIssue, firstSourceURL(number)+"/files")
		}
	}
	q := &itemUseQueryCounter{Queryer: rig.requests}
	got, targets, found, err := NewAttributor().SharedPullRequestItem(rig.outsider, q, rig.own, from, to)
	if err != nil || !found || got.RowRepo() != gadgetsRepo || got.Number != 912 || !slices.Equal(targets, []string{"GDGT"}) {
		t.Fatalf("shared admitted association=%+v targets=%v found=%t err=%v, want #912/GDGT after hidden #911", got, targets, found, err)
	}
	if q.queries != 1 {
		t.Errorf("shared association issued %d SQL reads, want one", q.queries)
	}
	background, err := NewAttributor().SharedPullRequestHeadRepo(rig.ctx, rig.pool, rig.own, from, to)
	if err != nil || background != gadgetsRepo {
		t.Errorf("background shared association repo=%q err=%v", background, err)
	}
}

func TestItemAdmissionSharesTheContentStatementsSnapshot(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	seedAdmissionItems(t, rig)
	ctx := rig.outsider
	tx, err := rig.requests.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `update issues set title='A completed earlier write' where key=$1`, rig.own); err != nil {
		t.Fatal(err)
	}
	read := func() int {
		t.Helper()
		var count int
		if err := tx.QueryRow(ctx, `select count(*) from delivery_pull_requests d cross join lateral public.pull_request_item_admission(d.repo,d.number) a where d.repo=$1 and d.number=902 and a.admitted`, gadgetsRepo).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if got := read(); got != 0 {
		t.Fatalf("before concurrent link removal count=%d, want 0", got)
	}
	blocker, err := rig.pool.Begin(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { _ = blocker.Rollback(rig.ctx) })
	defer release()
	if _, err := blocker.Exec(rig.ctx, `select pg_advisory_xact_lock(74108, 902)`); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		count int
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		var got answer
		got.err = tx.QueryRow(ctx, `with paused as materialized (
			select pg_advisory_xact_lock(74108, 902)
		) select count(*) from paused cross join delivery_pull_requests d
		cross join lateral public.pull_request_item_admission(d.repo,d.number) a
		where d.repo=$1 and d.number=902 and a.admitted`, gadgetsRepo).Scan(&got.count)
		answered <- got
	}()
	storetest.WaitForLockWaiters(t, blocker, 1)
	if _, err := rig.pool.Exec(rig.ctx, `delete from issue_external_links where issue_key=$1 and url=$2`, hiddenIssue, firstSourceURL(902)+"/files"); err != nil {
		t.Fatal(err)
	}
	release()
	got := testwait.Receive(t, "the paused candidate statement", answered)
	if got.err != nil || got.count != 0 {
		t.Errorf("in-flight RC statement count=%d err=%v, want its original hidden claim snapshot", got.count, got.err)
	}
	if got := read(); got != 1 {
		t.Errorf("next RC statement count=%d, want 1 after completed link removal", got)
	}
	var title string
	if err := tx.QueryRow(ctx, `select title from issues where key=$1`, rig.own).Scan(&title); err != nil || title != "A completed earlier write" {
		t.Errorf("prior write title=%q err=%v", title, err)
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

func TestFullMemberWithoutPrivateProjectsInvokesNoItemAdmission(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const number = 921
	pull := firstSourcePull{title: "Work", branch: "legion/" + rig.own, commits: []string{"feat: work"}}
	storeFirstSourceDelivery(t, rig.ctx, rig.pool, number, pull, &rig.own)
	settings, started, from := seedAdmissionDeploy(t, rig)
	if _, err := rig.pool.Exec(rig.ctx, `update delivery_pull_requests set unfetchable_at=now(), unfetchable_reason='unavailable' where repo=$1 and number=$2`, gadgetsRepo, number); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(rig.ctx, `update projects set visibility='public'`); err != nil {
		t.Fatal(err)
	}
	var active bool
	if err := rig.requests.QueryRow(rig.everyone, `select public.dispatch_privacy_active()`).Scan(&active); err != nil || active {
		t.Fatalf("full member no-private setup privacy_active=%t err=%v, want false", active, err)
	}
	if _, err := rig.pool.Exec(rig.ctx, `do $install$
		begin
			execute format('create or replace function public.pull_request_items_admission(%s)
				returns table (repo text, number integer, admitted boolean, target_project_keys text[])
				language plpgsql stable security definer
				set search_path = pg_catalog, public, pg_temp as $trap$
				begin raise exception ''the no-private read invoked item admission''; end $trap$',
				pg_get_function_identity_arguments('public.pull_request_items_admission(text[],integer[])'::regprocedure));
		end $install$`); err != nil {
		t.Fatal(err)
	}
	var admitted bool
	var targets []string
	err := rig.requests.QueryRow(rig.everyone, `select admitted,target_project_keys from public.pull_request_item_admission($1::text,$2::integer)`, gadgetsRepo, number).Scan(&admitted, &targets)
	var trap *pgconn.PgError
	if !errors.As(err, &trap) || trap.Code != "P0001" || trap.Message != "the no-private read invoked item admission" {
		t.Fatalf("direct admission call did not reach its invocation trap: %v", err)
	}
	q := &admissionBoundQueryer{Queryer: rig.requests}
	rows, err := ListPullRequestsInWindow(rig.everyone, q, firstSourceMerged, firstSourceMerged.Add(time.Hour))
	if err != nil || len(rows) != 1 || rows[0].Number != number {
		t.Errorf("no-private window rows=%+v err=%v, want #%d without invoking admission", rows, err, number)
	}
	day := time.Date(firstSourceMerged.Year(), firstSourceMerged.Month(), firstSourceMerged.Day(), 0, 0, 0, 0, time.UTC)
	days, refused, err := ListPullRequestsOnDays(rig.everyone, q, []time.Time{day})
	if err != nil || len(days) != 1 || len(days[0]) != 1 || days[0][0].Number != number || len(refused) != 1 || refused[0] != nil {
		t.Errorf("no-private days=%+v refused=%+v err=%v, want #%d without invoking admission", days, refused, err, number)
	}
	waiting, err := ListPullRequestsWaitingAt(rig.everyone, q, gadgetsRepo, firstSourceMerged.Add(time.Hour))
	if err != nil || len(waiting) != 1 || waiting[0].Number != number {
		t.Errorf("no-private waiting rows=%+v err=%v, want #%d without invoking admission", waiting, err, number)
	}
	count, err := CountUnfetchablePullRequests(rig.everyone, rig.requests)
	if err != nil || count != 1 {
		t.Errorf("no-private unfetchable count=%d err=%v, want 1 without invoking admission", count, err)
	}
	deploys, err := deploysOf(rig.everyone, q, settings, from, started)
	if err != nil || len(deploys.Earlier) != 1 || deploys.Earlier[0].Number != number {
		t.Errorf("no-private deploys.Earlier=%+v err=%v, want #%d without invoking admission", deploys.Earlier, err, number)
	}
	earlier, earlierRefused, err := listEarlierPullRequests(rig.everyone, q, gadgetsRepo, []time.Time{from}, [][]Apply{deploys.Applies})
	if err != nil || len(earlier) != 1 || len(earlier[0]) != 1 || earlier[0][0].Number != number ||
		len(earlierRefused) != 1 || earlierRefused[0] != nil {
		t.Errorf("no-private batched earlier=%+v refused=%+v err=%v, want #%d without invoking admission", earlier, earlierRefused, err, number)
	}
}

func TestPullRequestItemAdmissionDeniesAnUnsetRawViewer(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	seedAdmissionItems(t, rig)
	for _, owner := range []bool{false, true} {
		t.Run(fmt.Sprintf("owner_%t", owner), func(t *testing.T) {
			tx, err := rig.pool.Begin(rig.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(rig.ctx)
			if !owner {
				if _, err := tx.Exec(rig.ctx, `set local role dispatch_app`); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := tx.Exec(rig.ctx, `select
				set_config('dispatch.viewer_sees','',true), set_config('dispatch.viewer_open','',true),
				set_config('dispatch.viewer_person','',true), set_config('dispatch.viewer_session','',true),
				set_config('dispatch.viewer_project','',true)`); err != nil {
				t.Fatal(err)
			}
			for _, number := range []int{0, 901, 902, 903, 904, 905} {
				admitted, targets := readSQLItemAdmission(t, rig.ctx, tx, number)
				if admitted || len(targets) != 0 {
					t.Errorf("unset raw viewer admitted #%d=%t targets=%v, want false and no keys", number, admitted, targets)
				}
			}
		})
	}
}

func TestHiddenPullRequestAdditionsDoNotChangeDeliveryReads(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const visible = 941
	storeFirstSourceDelivery(t, rig.ctx, rig.pool, visible, firstSourcePull{
		title: "Visible work", branch: "legion/" + rig.own, commits: []string{"feat: visible work"},
	}, &rig.own)
	if _, err := rig.pool.Exec(rig.ctx, `update delivery_pull_requests
		set merged_at=$3, unfetchable_at=now(), unfetchable_reason='unavailable'
		where repo=$1 and number=$2`, gadgetsRepo, visible, firstSourceMerged.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		window, waiting []DeliveryPullRequest
		days            [][]DeliveryPullRequest
		refused         []*RefusedWindow
		count           int
	}
	read := func() answer {
		t.Helper()
		var got answer
		var err error
		q := &admissionBoundQueryer{Queryer: rig.requests}
		got.window, err = ListPullRequestsInWindow(rig.outsider, q, firstSourceMerged, firstSourceMerged.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		got.waiting, err = ListPullRequestsWaitingAt(rig.outsider, q, gadgetsRepo, firstSourceMerged.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		day := time.Date(firstSourceMerged.Year(), firstSourceMerged.Month(), firstSourceMerged.Day(), 0, 0, 0, 0, time.UTC)
		got.days, got.refused, err = ListPullRequestsOnDays(rig.outsider, q, []time.Time{day})
		if err != nil {
			t.Fatal(err)
		}
		got.count, err = CountUnfetchablePullRequests(rig.outsider, rig.requests)
		if err != nil {
			t.Fatal(err)
		}
		if q.queries != 3 {
			t.Errorf("window, waiting and day readers made %d SQL reads, want 3", q.queries)
		}
		return got
	}
	before := read()
	if len(before.window) != 1 || before.window[0].Number != visible ||
		len(before.waiting) != 1 || before.waiting[0].Number != visible ||
		len(before.days) != 1 || len(before.days[0]) != 1 || before.days[0][0].Number != visible ||
		len(before.refused) != 1 || before.refused[0] != nil || before.count != 1 {
		t.Fatalf("baseline=%+v, want #%d alone in every reader and count 1", before, visible)
	}
	for _, number := range []int{940, 942} {
		pull := firstSourcePull{title: "Hidden work", branch: "work", commits: []string{"feat: hidden work"}}
		storeFirstSourceDelivery(t, rig.ctx, rig.pool, number, pull, &rig.own)
		rig.link(t, hiddenIssue, firstSourceURL(number)+"/files")
		if _, err := rig.pool.Exec(rig.ctx, `update delivery_pull_requests
			set merged_at=$3, unfetchable_at=now(), unfetchable_reason='unavailable'
			where repo=$1 and number=$2`, gadgetsRepo, number, firstSourceMerged.Add(time.Duration(number-940)*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if after := read(); !reflect.DeepEqual(after, before) {
			t.Errorf("after adding hidden #%d: %+v, want unchanged %+v", number, after, before)
		}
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

func TestEarlierDeployPullRequestAdmissionPrecedesBothBounds(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const hidden, visible = 960, 961
	storeFirstSourceDelivery(t, rig.ctx, rig.pool, hidden, firstSourcePull{
		title: "Hidden work", branch: "work", commits: []string{"feat: hidden work"},
	}, &rig.own)
	rig.link(t, hiddenIssue, firstSourceURL(hidden)+"/files")
	storeFirstSourceDelivery(t, rig.ctx, rig.pool, visible, firstSourcePull{
		title: "Visible work", branch: "legion/" + rig.own, commits: []string{"feat: visible work"},
	}, &rig.own)
	if _, err := rig.pool.Exec(rig.ctx, `update delivery_pull_requests set merged_at=$3
		where repo=$1 and number=$2`, gadgetsRepo, visible, firstSourceMerged.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	settings, started, from := seedAdmissionDeploy(t, rig)
	baseline, err := deploysOf(rig.ctx, rig.pool, settings, from, started)
	if err != nil || len(baseline.Applies) != 1 || len(baseline.Earlier) != 2 ||
		baseline.Earlier[0].Number != hidden || baseline.Earlier[1].Number != visible {
		t.Fatalf("owner shipping baseline=%+v err=%v, want hidden #%d before visible #%d", baseline, err, hidden, visible)
	}
	for _, pull := range baseline.Earlier {
		if pull.Deploy == nil || pull.Deploy.RunID == nil || *pull.Deploy.RunID != baseline.Applies[0].RunID {
			t.Fatalf("baseline #%d shipment=%+v, want the window's actual deploy", pull.Number, pull.Deploy)
		}
	}
	q := &admissionBoundQueryer{Queryer: rig.requests}
	deploys, err := deploysOf(rig.outsider, q, settings, from, started)
	if err != nil || len(deploys.Earlier) != 1 || deploys.Earlier[0].Number != visible {
		t.Errorf("one-slot deploys.Earlier=%+v err=%v, want visible #%d after hidden #%d", deploys.Earlier, err, visible, hidden)
	}
	earlier, refused, err := listEarlierPullRequests(rig.outsider, q, gadgetsRepo, []time.Time{from}, [][]Apply{baseline.Applies})
	if err != nil || len(earlier) != 1 || len(earlier[0]) != 1 || earlier[0][0].Number != visible ||
		len(refused) != 1 || refused[0] != nil {
		t.Errorf("one-slot batched earlier=%+v refused=%+v err=%v, want visible #%d without hidden #%d", earlier, refused, err, visible, hidden)
	}
	if q.queries != 2 {
		t.Errorf("single and batched earlier reads issued %d SQL queries, want 2", q.queries)
	}
	allEarlier, allRefused, err := listEarlierPullRequests(rig.outsider, rig.requests, gadgetsRepo, []time.Time{from}, [][]Apply{baseline.Applies})
	if err != nil || len(allEarlier) != 1 || len(allEarlier[0]) != 1 || allEarlier[0][0].Number != visible ||
		len(allRefused) != 1 || allRefused[0] != nil {
		t.Errorf("unclamped batched earlier=%+v refused=%+v err=%v, want visible #%d alone", allEarlier, allRefused, err, visible)
	}
}

func seedAdmissionDeploy(t *testing.T, rig *itemProtectionRig) (DeliverySettings, RunsWithJobs, time.Time) {
	t.Helper()
	const runID = 970
	from := firstSourceMerged.Add(time.Hour)
	started, completed := from.Add(time.Hour), from.Add(2*time.Hour)
	settings := DeliverySettings{DeployRepo: gadgetsRepo, ProductionJobNames: []string{"admission-release"}}
	run := DeliveryRun{
		Repo: gadgetsRepo, RunID: runID, Kind: DeliveryRunKindDeploy, HeadSHA: firstSourceHead(runID),
		HeadCommitAt: started, StartedAt: started, CreatedAt: &started, CompletedAt: &completed,
		HeadBranch: new("main"), Event: new("push"),
		URL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", gadgetsRepo, runID),
	}
	if err := UpsertRun(rig.ctx, rig.pool, run); err != nil {
		t.Fatal(err)
	}
	if err := UpsertRunJobs(rig.ctx, rig.pool, gadgetsRepo, runID, nil, []DeliveryRunJob{{
		Repo: gadgetsRepo, RunID: runID, Name: "admission-release", StartedAt: &started,
		CompletedAt: &completed, Conclusion: new(DeliveryJobConclusionSuccess),
	}}, ListedAfterEnd(nil)); err != nil {
		t.Fatal(err)
	}
	attributeLinearHistory(t, rig.ctx, rig.pool, gadgetsRepo, settings.Production())
	rows, err := listRunsWithJobsStartedIn(rig.ctx, rig.pool, gadgetsRepo, DeliveryRunKindDeploy, "main", "",
		from, from.Add(3*time.Hour), settings.Production().JudgedJobNames())
	if err != nil || len(rows.Runs) != 1 || rows.Runs[0].RunID != runID {
		t.Fatalf("stored deploy run=%+v err=%v, want actual run %d", rows, err, runID)
	}
	return settings, rows, from
}

func readSQLItemAdmission(t *testing.T, ctx context.Context, q store.Queryer, number int) (bool, []string) {
	t.Helper()
	var admitted bool
	var targets []string
	if err := q.QueryRow(ctx, `select admitted,target_project_keys from public.pull_request_item_admission($1::text,$2::integer)`, gadgetsRepo, number).Scan(&admitted, &targets); err != nil {
		t.Fatalf("admit #%d: %v", number, err)
	}
	return admitted, targets
}

type admissionBoundQueryer struct {
	store.Queryer
	queries int
}

func (q *admissionBoundQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.queries++
	args = append([]any(nil), args...)
	args[len(args)-1] = 1
	return q.Queryer.Query(ctx, sql, args...)
}
