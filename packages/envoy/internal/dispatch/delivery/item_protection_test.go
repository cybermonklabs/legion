package delivery

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestReadGitHubItemUseClassifiesUnobservedLinkedNumbers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, owner, visibility, default_repo)
			values ('PUB', 'Public', 'alice', 'alice', 'public', 'acme/shared'),
				('HIDE', 'Hidden', 'alice', 'alice', 'private', 'acme/elsewhere'),
				('SEALED', 'Sealed', 'alice', 'alice', 'private', null)`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('PUB-1', 'PUB', 1, 'Public work', 'todo', '{"kind":"system","id":"test"}', '00000001'),
				('HIDE-1', 'HIDE', 1, 'Hidden work', 'todo', '{"kind":"system","id":"test"}', '00000001')`,
		`insert into issue_external_links (issue_key, url, kind)
			values ('PUB-1', 'https://github.com/acme/shared/issues/88', 'url'),
				('PUB-1', 'https://github.com/acme/shared/issues/90', 'url'),
				('PUB-1', 'https://github.com/acme/shared/issues/91', 'url'),
				('HIDE-1', 'https://github.com/acme/shared/pull/91/files', 'url')`,
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, event_at, checked_at)
			values ('acme/shared', 90, '0123456789abcdef0123456789abcdef01234567', 'work', 'main', 'open', 'PUB-1', 'external_link', 'Work', 'https://github.com/acme/shared/pull/90', now(), now())`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed unobserved-kind fixture: %v\n%s", err, statement)
		}
	}

	partial := []string{"PUB"}
	every := []string{"HIDE", "PUB", "SEALED"}

	for _, tc := range []struct {
		name         string
		id           string
		projects     []string
		everyProject bool
		want         GitHubItemUse
	}{
		{"linked unobserved number for partial reader", "88", partial, false, GitHubItemUse{UnobservedKind: true}},
		{"linked unobserved number for every-project reader", "88", every, true, GitHubItemUse{}},
		{"unlinked unobserved number for partial reader", "89", partial, false, GitHubItemUse{UnobservedKind: true}},
		{"stored unread pull request linked by visible issue for partial reader", "90", partial, false, GitHubItemUse{Hidden: true}},
		{"unobserved number linked by hidden and visible issues for partial reader", "91", partial, false, GitHubItemUse{Hidden: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ReadGitHubItemUse(ctx, database.Pool, "acme/shared", "number", tc.id, tc.projects, tc.everyProject, true)
			if err != nil {
				t.Fatalf("ReadGitHubItemUse(%s): %v", tc.id, err)
			}
			if got != tc.want {
				t.Errorf("ReadGitHubItemUse(%s) = %+v, want %+v", tc.id, got, tc.want)
			}
		})
	}

	if err := QueueObservedPullRequest(ctx, database.Pool, "Acme/Shared", 88); err != nil {
		t.Fatalf("QueueObservedPullRequest: %v", err)
	}
	if err := QueueObservedPullRequest(ctx, database.Pool, "acme/shared", 88); err != nil {
		t.Fatalf("QueueObservedPullRequest repeat: %v", err)
	}
	queued, err := ListObservedUnreadPullRequests(ctx, database.Pool, 10, time.Now(), false)
	if err != nil {
		t.Fatalf("ListObservedUnreadPullRequests: %v", err)
	}
	if !slices.Contains(queued, PullRequestKey{Repo: "acme/shared", Number: 88}) {
		t.Errorf("ListObservedUnreadPullRequests = %+v, want acme/shared#88", queued)
	}
	got, err := ReadGitHubItemUse(ctx, database.Pool, "acme/shared", "number", "88", partial, false, true)
	if err != nil {
		t.Fatalf("ReadGitHubItemUse after queue: %v", err)
	}
	if want := (GitHubItemUse{Hidden: true}); got != want {
		t.Errorf("after QueueObservedPullRequest, ReadGitHubItemUse(88) = %+v, want %+v", got, want)
	}
	if err := QueueObservedPullRequest(ctx, database.Pool, "acme/shared", 0); err == nil {
		t.Error("QueueObservedPullRequest accepted number 0")
	}
	if err := QueueObservedPullRequest(ctx, database.Pool, "not a repository", 1); err == nil {
		t.Error("QueueObservedPullRequest accepted an invalid repository")
	}
}

func TestReadPullRequestItemUsesKeepsBatchDecisionsAndTargetsAligned(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, owner, visibility, default_repo)
			values ('PUB', 'Public', 'alice', 'alice', 'public', 'acme/shared'),
				('HIDE', 'Hidden', 'alice', 'alice', 'private', 'acme/shared'),
				('SEALED', 'Sealed', 'alice', 'alice', 'private', null)`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('PUB-1', 'PUB', 1, 'Public work', 'todo', '{"kind":"system","id":"test"}', '00000001'),
				('HIDE-1', 'HIDE', 1, 'Hidden work', 'todo', '{"kind":"system","id":"test"}', '00000001')`,
		`insert into issue_external_links (issue_key, url, kind)
			values ('PUB-1', 'https://github.com/acme/shared/issues/88', 'url'),
				('PUB-1', 'https://github.com/acme/shared/issues/90', 'url'),
				('PUB-1', 'https://github.com/acme/shared/issues/91', 'url'),
				('HIDE-1', 'https://github.com/acme/shared/pull/91/files', 'url'),
				('HIDE-1', 'https://github.com/acme/shared/pull/94/files', 'url')`,
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, event_at, checked_at)
			values ('acme/shared', 90, repeat('a', 40), 'work', 'main', 'open', 'PUB-1', 'external_link', 'Work', 'https://github.com/acme/shared/pull/90', now(), now()),
				('acme/shared', 94, repeat('b', 40), 'PUB-1', 'main', 'open', 'PUB-1', 'branch', 'Work', 'https://github.com/acme/shared/pull/94', now(), now())`,
		`insert into pull_request_items (repo, number, own_issue_keys)
			values ('acme/shared', 93, array['PUB-1', 'HIDE-1'])`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed batch item fixture: %v\n%s", err, statement)
		}
	}
	pulls := []PullRequestKey{
		{Repo: "acme/shared", Number: 94},
		{Repo: "acme/shared", Number: 93},
		{Repo: "acme/shared", Number: 90},
		{Repo: "acme/shared", Number: 88},
		{Repo: "acme/shared", Number: 91},
		{Repo: "acme/shared", Number: 89},
		{Repo: "Acme/Shared.git", Number: 94},
	}
	for _, tc := range []struct {
		name         string
		projects     []string
		everyProject bool
		want         []PullRequestItemUse
	}{
		{
			name:     "partial reader gets no protected projects",
			projects: []string{"PUB"},
			want: []PullRequestItemUse{
				{GitHubItemUse: GitHubItemUse{Hidden: true}},
				{GitHubItemUse: GitHubItemUse{Hidden: true}},
				{GitHubItemUse: GitHubItemUse{Hidden: true}},
				{GitHubItemUse: GitHubItemUse{UnobservedKind: true}},
				{GitHubItemUse: GitHubItemUse{Hidden: true}},
				{GitHubItemUse: GitHubItemUse{UnobservedKind: true}},
				{GitHubItemUse: GitHubItemUse{Hidden: true}},
			},
		},
		{
			name:     "known claims do not imply every project",
			projects: []string{"HIDE", "PUB"},
			want: []PullRequestItemUse{
				{GitHubItemUse: GitHubItemUse{Hidden: true}},
				{TargetProjectKeys: []string{"HIDE", "PUB"}, Observed: true},
				{GitHubItemUse: GitHubItemUse{Hidden: true}},
				{GitHubItemUse: GitHubItemUse{UnobservedKind: true}},
				{GitHubItemUse: GitHubItemUse{UnobservedKind: true}},
				{},
				{GitHubItemUse: GitHubItemUse{Hidden: true}},
			},
		},
		{
			name:         "every-project reader retains unread marker and known projects",
			projects:     []string{"HIDE", "PUB", "SEALED"},
			everyProject: true,
			want: []PullRequestItemUse{
				{TargetProjectKeys: []string{store.EveryProjectTarget, "HIDE", "PUB"}, Observed: true},
				{TargetProjectKeys: []string{"HIDE", "PUB"}, Observed: true},
				{TargetProjectKeys: []string{store.EveryProjectTarget, "PUB"}, Observed: true},
				{TargetProjectKeys: []string{"PUB"}},
				{TargetProjectKeys: []string{"HIDE", "PUB"}},
				{},
				{TargetProjectKeys: []string{store.EveryProjectTarget, "HIDE", "PUB"}, Observed: true},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &itemUseQueryCounter{Queryer: database.Pool}
			got, err := ReadPullRequestItemUses(ctx, q, pulls, tc.projects, tc.everyProject, true)
			if err != nil {
				t.Fatalf("ReadPullRequestItemUses: %v", err)
			}
			if q.queries != 1 {
				t.Errorf("batch issued %d SQL reads, want 1", q.queries)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("batch returned %d answers, want %d in input order", len(got), len(tc.want))
			}
			for index, want := range tc.want {
				if got[index].GitHubItemUse != want.GitHubItemUse || !slices.Equal(got[index].TargetProjectKeys, want.TargetProjectKeys) || got[index].Observed != want.Observed {
					t.Errorf("answer %d for %+v = %+v, want %+v", index, pulls[index], got[index], want)
				}
			}
		})
	}
	q := &itemUseQueryCounter{Queryer: database.Pool}
	if got, err := ReadPullRequestItemUses(ctx, q, nil, []string{"PUB"}, false, true); err != nil || len(got) != 0 || q.queries != 0 {
		t.Errorf("empty batch = %+v, err=%v, queries=%d; want no answers and no SQL", got, err, q.queries)
	}
}

func TestANullAttributionDeliveryKeepsRetainedOwnClaimsInReaderDecisions(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	for _, statement := range []string{
		`insert into pull_request_items (repo, number, own_issue_keys) values
			('acme/gadgets', 892, array['HIDE-1']),
			('acme/gadgets', 893, array['HIDE-1']),
			('acme/gadgets', 894, array['HIDE-1']),
			('acme/gadgets', 895, '{}'::text[])`,
		`insert into delivery_pull_requests (repo, number, title, url, author,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
			select 'acme/gadgets', n, 'Unattributed work', 'https://github.com/acme/gadgets/pull/' || n, 'octocat',
				'{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[], 'acme/gadgets'
			from unnest(array[893, 895]) n`,
		`insert into delivery_pull_requests (repo, number, title, url, author)
			values ('acme/gadgets', 894, 'Unread unattributed work', 'https://github.com/acme/gadgets/pull/894', 'octocat')`,
		`insert into issue_external_links (issue_key, url, kind)
			values ('HIDE-1', 'https://github.com/acme/gadgets/pull/895', 'url')`,
	} {
		if _, err := rig.pool.Exec(rig.ctx, statement); err != nil {
			t.Fatalf("seed retained-own reader fixture: %v\n%s", err, statement)
		}
	}
	storetest.StoreWholeRead(t, rig.pool, gadgetsRepo, 895)
	var overlay HeadAnswers
	overlay.Add(CommitPulls{Heads: []PullRequestHead{{
		Repo: gadgetsRepo, Number: 896, HeadSHA: "other-response-head", HeadRef: "work", BaseRef: "main", State: "open",
	}}})
	for _, source := range []struct {
		name    string
		answers HeadAnswers
	}{{"stored", HeadAnswers{}}, {"response overlay with another item", overlay}} {
		t.Run(source.name, func(t *testing.T) {
			for _, item := range []struct {
				name   string
				number int
			}{
				{"retained own without a delivery", 892},
				{"retained own with complete null attribution", 893},
				{"retained own with unread null attribution", 894},
				{"empty retained set does not suppress a hidden link", 895},
			} {
				t.Run(item.name, func(t *testing.T) {
					requireAnswerItemUse(t, readAnswerItemUse(t, rig, item.number, source.answers,
						[]string{deliveryProject, "GDGT"}, false), PullRequestItemUse{GitHubItemUse: GitHubItemUse{Hidden: true}})
					requireAnswerItemUse(t, readAnswerItemUse(t, rig, item.number, source.answers,
						[]string{deliveryProject, "GDGT", "HIDE"}, false), PullRequestItemUse{TargetProjectKeys: []string{"HIDE"}})
				})
			}
		})
	}
}

func TestDeletingADeliveryKeepsTheClaimsOfItsWords(t *testing.T) {
	t.Parallel()
	const citedGitHubIssue = "https://github.com/acme/gadgets/issues/77"
	for _, tc := range []struct {
		name, issue, branch, body string
		read, linkCited, legacy   bool
		readByDispatch            bool
		hidden                    bool
		presentPull               *firstSourcePull
		hiddenAfterRead           bool
	}{
		{name: "its branch names a hidden issue", issue: hiddenIssue, branch: "legion/HIDE-1", read: true, hidden: true},
		{name: "its words are unread", issue: "GDGT-501", branch: "work", hidden: true},
		{name: "its read words name nobody", branch: "work", read: true, readByDispatch: true},
		{
			name:   "its read words cite a hidden-linked GitHub issue without an own-word pick",
			branch: "work", body: "Fixes " + citedGitHubIssue, read: true, linkCited: true, hidden: true,
			presentPull: &firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}, merged: true},
		},
		{
			name:  "its read words cite a hidden-linked GitHub issue beside a visible own-word pick",
			issue: "GDGT-501", branch: "legion/GDGT-501", body: "Fixes " + citedGitHubIssue, read: true, linkCited: true, hidden: true,
			presentPull:     &firstSourcePull{title: "Work", branch: "legion/GDGT-501", body: "Fixes " + citedGitHubIssue, commits: []string{"feat: work"}, merged: true},
			hiddenAfterRead: true,
		},
		{
			name:  "a legacy pre-fill delivery row with no prior pull_request_items row",
			issue: hiddenIssue, branch: "legion/HIDE-1", read: true, legacy: true, hidden: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newUnreadRemovalRig(t)
			if tc.linkCited {
				rig.link(t, hiddenIssue, citedGitHubIssue)
			}
			var issue *string
			if tc.issue != "" {
				issue = &tc.issue
			}
			pull := firstSourcePull{title: "Work", branch: tc.branch, body: tc.body, commits: []string{"feat: work"}, merged: true}
			if tc.read {
				storeFirstSourceDelivery(t, rig.ctx, rig.pool, unreadRemovalNumber, pull, issue)
			} else if err := UpsertPullRequest(rig.ctx, rig.pool, DeliveryPullRequest{
				Repo: gadgetsRepo, Number: unreadRemovalNumber, Title: pull.title, URL: firstSourceURL(unreadRemovalNumber), Author: "octocat",
				CreatedAt: &firstSourceMerged, MergedAt: &firstSourceMerged, IssueKey: issue,
			}); err != nil {
				t.Fatal(err)
			}
			if tc.legacy {
				claimMarkExec(t, rig.pool, `delete from pull_request_items where repo = $1 and number = $2`, gadgetsRepo, unreadRemovalNumber)
				claimMarkExec(t, rig.pool, `delete from pull_request_item_claim_marks where repo = $1 and number = $2`, gadgetsRepo, unreadRemovalNumber)
			}
			if tc.readByDispatch {
				storetest.StoreWholeRead(t, rig.pool, gadgetsRepo, unreadRemovalNumber)
			}
			rig.recordRun(t, unreadRemovalNumber)
			rig.requireHidden(t, "while only the delivery row holds the item", tc.hidden)
			if left, err := DeletePullRequest(rig.ctx, rig.pool, DeliverySettings{}, gadgetsRepo, unreadRemovalNumber, time.Now().Add(time.Hour)); err != nil || left {
				t.Fatalf("delete the delivery row: left %t, %v", left, err)
			}
			rig.requireHidden(t, "with the delivery row deleted before drain", tc.hidden)
			rig.drain(t)
			rig.requireHidden(t, "with the delivery row deleted after drain", tc.hidden)
			if tc.legacy {
				var items int
				if err := rig.pool.QueryRow(rig.ctx, `select count(*) from pull_request_items where repo = $1 and number = $2`,
					gadgetsRepo, unreadRemovalNumber).Scan(&items); err != nil || items != 1 {
					t.Fatalf("legacy pre-fill delivery delete created %d pull_request_items rows (%v), want 1", items, err)
				}
			}
			if tc.presentPull != nil {
				rig.requireUnread(t, "after cited-issue delivery deletion", true)
				reconcile := rig.serve(t, tc.presentPull, nil)
				if err := rig.read(reconcile); err != nil {
					t.Fatalf("complete present-word read after cited-issue deletion: %v", err)
				}
				rig.requireUnread(t, "after complete present-word read", false)
				rig.requireHidden(t, "after complete present-word read", tc.hiddenAfterRead)
			}
		})
	}
}

type itemUseQueryCounter struct {
	store.Queryer
	queries int
}

func (q *itemUseQueryCounter) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.queries++
	return q.Queryer.Query(ctx, sql, args...)
}

func (q *itemUseQueryCounter) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	q.queries++
	return q.Queryer.QueryRow(ctx, sql, args...)
}

func TestPullRequestItemAnswersUseCanonicalClaimsWithoutStoringThem(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		branch      string
		body        string
		commits     []string
		visibleLink bool
		hiddenLink  string
		source      attributionSource
		issue       string
		hidden      bool
		targets     []string
	}{
		{
			name: "a hidden files link counts beside the own branch", branch: "own", hiddenLink: "files",
			source: sourceBranch, issue: "own", hidden: true, targets: []string{store.EveryProjectTarget, "GDGT", "HIDE"},
		},
		{
			name: "a hidden exact link precedes the viewers own branch", branch: "own", hiddenLink: "exact",
			source: sourceExternalLink, issue: hiddenIssue, hidden: true, targets: []string{store.EveryProjectTarget, "GDGT", "HIDE"},
		},
		{
			name: "a hidden cited issue precedes the viewers own branch", branch: "own",
			body: "Closes https://github.com/acme/gadgets/issues/60.", hiddenLink: "cited",
			source: sourceGitHubIssueLink, issue: hiddenIssue, hidden: true, targets: []string{store.EveryProjectTarget, "GDGT", "HIDE"},
		},
		{
			name: "a hidden commit remains a claim", branch: "work", commits: []string{"feat: work\n\nDispatch: HIDE-1"},
			source: sourceCommitMessage, issue: hiddenIssue, hidden: true, targets: []string{"HIDE"},
		},
		{
			name: "a hidden body remains a claim", branch: "work", body: "Work.\n\nDispatch: HIDE-1",
			source: sourceTitleBody, issue: hiddenIssue, hidden: true, targets: []string{"HIDE"},
		},
		{
			name: "a visible link does not read the skipped commits", branch: "work", visibleLink: true,
			source: sourceExternalLink, issue: "own", hidden: true, targets: []string{store.EveryProjectTarget, "GDGT"},
		},
		{
			name: "a visible link does not erase a hidden files link", branch: "work", visibleLink: true, hiddenLink: "files",
			source: sourceExternalLink, issue: "own", hidden: true, targets: []string{store.EveryProjectTarget, "GDGT", "HIDE"},
		},
		{
			name: "a complete unclaimed read stays unclaimed", branch: "work", commits: []string{"feat: work"},
			source: sourceNone,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			const number = 891
			branch := tc.branch
			if branch == "own" {
				branch = "legion/" + rig.own
			}
			pull := firstSourcePull{title: "Work", branch: branch, body: tc.body, commits: tc.commits}
			if pull.commits == nil {
				pull.commits = []string{"feat: work"}
			}
			if tc.visibleLink {
				rig.link(t, rig.own, firstSourceURL(number))
			}
			switch tc.hiddenLink {
			case "exact":
				rig.link(t, hiddenIssue, firstSourceURL(number))
			case "files":
				rig.link(t, hiddenIssue, firstSourceURL(number)+"/files")
			case "cited":
				rig.link(t, hiddenIssue, "https://github.com/acme/gadgets/issues/60")
			}
			fake := newFakeGitHub(t)
			serveFirstSourcePull(t, fake, number, &pull)
			fake.handle("GET /repos/acme/gadgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{listedPullJSON(number, pull)})
			})
			client := fake.newTestClient()
			requestCtx := store.WithOwnerRules(rig.outsider, t.Name(), []store.OwnerRule{store.OwnerAttributesPullRequests, store.OwnerStoresPullRequestHeads})
			pulls, err := NewAttributor().ReadCommitPulls(requestCtx, rig.requests, client, &CommitMessageReads{},
				gadgetsRepo, firstSourceHead(number), firstSourceMerged.Add(time.Hour))
			if err != nil || !pulls.AtHead || len(pulls.Heads) != 1 {
				t.Fatalf("read response-only pull request: %+v, %v; want one head", pulls, err)
			}
			head := pulls.Heads[0]
			wantIssue, wantHeads := tc.issue, 0
			if tc.issue == "own" {
				wantIssue, wantHeads = rig.own, 1
			}
			if head.AttributionSource != string(tc.source) || creditedTo(head.IssueKey) != wantIssue {
				t.Fatalf("the request's attribution = %s/%s, want %s/%s", creditedTo(head.IssueKey), head.AttributionSource, wantIssue, tc.source)
			}
			var answers HeadAnswers
			answers.Add(pulls)
			if heads, err := NewAttributor().HeadsAttributedTo(requestCtx, rig.requests, rig.own, answers, nil, nil); err != nil || len(heads) != wantHeads {
				t.Errorf("the reader's issue is compared with the heads %+v, %v; want %d", heads, err, wantHeads)
			}
			partial := PullRequestItemUse{TargetProjectKeys: tc.targets}
			if tc.hidden {
				partial = PullRequestItemUse{GitHubItemUse: GitHubItemUse{Hidden: true}}
			}
			for _, reader := range []struct {
				name         string
				projects     []string
				everyProject bool
				want         PullRequestItemUse
			}{
				{"partial", []string{deliveryProject, "GDGT"}, false, partial},
				{"every project", []string{deliveryProject, "GDGT", "HIDE", "SEALED"}, true,
					PullRequestItemUse{TargetProjectKeys: tc.targets}},
			} {
				t.Run(reader.name, func(t *testing.T) {
					got := readAnswerItemUse(t, rig, number, answers, reader.projects, reader.everyProject)
					requireAnswerItemUse(t, got, reader.want)
				})
			}
			var stored int
			if err := rig.pool.QueryRow(rig.ctx, `select
				(select count(*) from pull_request_heads where repo = $1 and number = $2)
				+ (select count(*) from pull_request_items where repo = $1 and number = $2)
				+ (select count(*) from delivery_pull_requests where repo = $1 and number = $2)`,
				gadgetsRepo, number).Scan(&stored); err != nil || stored != 0 {
				t.Fatalf("response-only item left %d stored roots/items, err=%v; want zero", stored, err)
			}
			if written, err := StoreCommitPulls(requestCtx, rig.requests, nil, pulls, StoredCommitPulls{}); err != nil || written != 1 {
				t.Fatalf("store the same read through its canonical owner: written=%d err=%v", written, err)
			}
			for _, reader := range []struct {
				projects []string
				every    bool
			}{
				{[]string{deliveryProject, "GDGT"}, false},
				{[]string{deliveryProject, "GDGT", "HIDE", "SEALED"}, true},
			} {
				want := PullRequestItemUse{TargetProjectKeys: tc.targets}
				if tc.hidden && !reader.every {
					want = PullRequestItemUse{GitHubItemUse: GitHubItemUse{Hidden: true}}
				}
				requireAnswerItemUse(t, readAnswerItemUse(t, rig, number, HeadAnswers{}, reader.projects, reader.every), want)
			}
		})
	}
}

func TestItemClaimsFollowChangedAnswerWordsWithoutChangingTheHeadFold(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const number = 892
	rig.link(t, rig.own, firstSourceURL(number))
	rig.link(t, hiddenIssue, "https://github.com/acme/gadgets/issues/60")
	pull := firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work"}}
	fake := newFakeGitHub(t)
	serveFirstSourcePull(t, fake, number, &pull)
	fake.handle("GET /repos/acme/gadgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{listedPullJSON(number, pull)})
	})
	client := fake.newTestClient()
	attributor := NewAttributor()
	requestCtx := store.WithOwnerRules(rig.outsider, t.Name(), []store.OwnerRule{store.OwnerAttributesPullRequests})
	var answers HeadAnswers
	for index, body := range []string{"", "", "Closes https://github.com/acme/gadgets/issues/60.", "", "Closes https://github.com/acme/gadgets/issues/60."} {
		pull.body = body
		pulls, err := attributor.ReadCommitPulls(requestCtx, rig.requests, client, &CommitMessageReads{},
			gadgetsRepo, firstSourceHead(number), firstSourceMerged.Add(time.Hour))
		if err != nil || len(pulls.Heads) != 1 {
			t.Fatalf("read answer %d: %+v %v", index, pulls, err)
		}
		answers.Add(pulls)
		want := []string{store.EveryProjectTarget, "GDGT"}
		if body != "" {
			want = []string{store.EveryProjectTarget, "GDGT", "HIDE"}
		}
		requireAnswerItemUse(t, readAnswerItemUse(t, rig, number, answers,
			[]string{deliveryProject, "GDGT", "HIDE", "SEALED"}, true), PullRequestItemUse{TargetProjectKeys: want})
		heads, err := attributor.HeadsAttributedTo(rig.ctx, rig.pool, rig.own, answers, nil, nil)
		if err != nil || len(heads) != 1 || heads[0].Repo != gadgetsRepo || heads[0].Number != number ||
			heads[0].HeadSHA != firstSourceHead(number) || !heads[0].Open {
			t.Fatalf("answer %d changed ordinary head evidence: %+v, %v", index, heads, err)
		}
	}
	var stored int
	if err := rig.pool.QueryRow(rig.ctx, `select count(*) from pull_request_heads where repo = $1 and number = $2`,
		gadgetsRepo, number).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("folded response wrote %d shared heads, err=%v; want zero", stored, err)
	}
}

func TestAnAnswerWithACutListTakesBackNoStoredKey(t *testing.T) {
	t.Parallel()
	const number = 894
	const head = `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, title,
			commit_keys, commit_trailer_keys, commit_keys_head, commit_keys_base, commit_keys_version)
		values ($1, $2, 'first', 'work', 'main', 'open', 'Work', $3, '{}', 'first', 'main', $4)`
	for _, tc := range []struct {
		name  string
		store func(*testing.T, *itemProtectionRig)
	}{
		{"a key of the stored head's list", func(t *testing.T, rig *itemProtectionRig) {
			claimMarkExec(t, rig.pool, head, gadgetsRepo, number, []string{hiddenIssue}, attributiontext.Version)
		}},
		{"a key of a commit that an event brought", func(t *testing.T, rig *itemProtectionRig) {
			claimMarkExec(t, rig.pool, head, gadgetsRepo, number, []string{}, attributiontext.Version)
			claimMarkExec(t, rig.pool, `select settle_pull_request_item_claim_marks($1, $2)`, gadgetsRepo, number)
			claimMarkExec(t, rig.pool, `update pull_request_items i set own_inputs = jsonb_build_object('version', $3::integer, 'head_sha', h.head_sha,
					'base_ref', h.base_ref, 'head_ref', h.head_ref, 'title', h.title, 'read_inputs_digest', h.read_inputs_digest,
					'url', 'https://github.com/' || h.repo || '/pull/' || h.number, 'inputs', jsonb_build_object('TitleKeys', '[]'::jsonb,
					'CitedIssues', '[]'::jsonb, 'BranchKeys', '[]'::jsonb, 'CommitKeys', jsonb_build_array($4::text),
					'CommitTrailerKeys', '[]'::jsonb, 'TitleOnlyKeys', '[]'::jsonb, 'BodyTrailerKeys', '[]'::jsonb, 'HeadRepo', h.repo))
				from pull_request_heads h where h.repo = $1 and h.number = $2 and i.repo = h.repo and i.number = h.number`,
				gadgetsRepo, number, attributiontext.Version, hiddenIssue)
			claimMarkExec(t, rig.pool, `select refresh_pull_request_item_claims($1, $2)`, gadgetsRepo, number)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			tc.store(t, rig)
			fake := newFakeGitHub(t)
			pull := firstSourcePull{title: "Work", branch: "work", merged: true, commits: slices.Repeat([]string{"feat: work"}, pullRequestCommitsLimit)}
			payload := firstSourcePullJSON(number, pull)
			payload["commits"] = pullRequestCommitsLimit + 50
			fake.handle("GET /repos/acme/gadgets/pulls/894", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, payload) })
			fake.handle("GET /repos/acme/gadgets/pulls/894/commits", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, firstSourceCommitsJSON(number, pull))
			})
			requestCtx := store.WithOwnerRules(rig.everyone, t.Name(), []store.OwnerRule{store.OwnerAttributesPullRequests})
			pulls, err := NewAttributor().ReadPullRequestHead(requestCtx, rig.requests, fake.newTestClient(), &CommitMessageReads{},
				gadgetsRepo, number, firstSourceMerged.Add(time.Hour), HeadAnswers{})
			if err != nil || len(pulls.Heads) != 1 || pulls.Heads[0].itemEvidence == nil {
				t.Fatalf("read the answer: %+v %v", pulls, err)
			}
			if evidence := pulls.Heads[0].itemEvidence; !evidence.commitsRead || evidence.whole {
				t.Fatalf("the answer read commits: %t, and all of them: %t; the case needs true and false", evidence.commitsRead, evidence.whole)
			}
			var answers HeadAnswers
			answers.Add(pulls)
			if use := readAnswerItemUse(t, rig, number, answers, []string{deliveryProject, "GDGT", "HIDE", "SEALED"}, true); !slices.Contains(use.TargetProjectKeys, "HIDE") {
				t.Errorf("beside a cut list the pull request is for readers of %v, want HIDE among them", use.TargetProjectKeys)
			}
			if use := readAnswerItemUse(t, rig, number, answers, []string{deliveryProject, "GDGT"}, false); !use.Hidden {
				t.Errorf("a reader without HIDE sees it: %+v", use)
			}
		})
	}
}

// TestAStoredReadWithACutListKeepsWhatItFinds reads a pull request whole, and then once more at the same head, where GitHub
// cuts its list of commits off: its base branch was reset, so that it holds more commits. What its words and its commits lead
// to counts until a whole read finds none of it, and a later push doesn't bring it back.
func TestAStoredReadWithACutListKeepsWhatItFinds(t *testing.T) {
	t.Parallel()
	const number, cited = 895, "https://github.com/acme/gadgets/issues/60"
	for _, tc := range []struct {
		name, title, body, commit string
		linked                    bool
	}{
		{name: "the body", title: "Work", body: "The work follows " + hiddenIssue + ".", commit: "feat: work"},
		{name: "the title", title: "Work of GDGT-501 after " + hiddenIssue, commit: "feat: work"},
		{name: "a commit", title: "Work", commit: "feat: work after " + hiddenIssue},
		{name: "a citation that is linked later", title: "Work", body: "Closes " + cited + ".", commit: "feat: work", linked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			fake := newFakeGitHub(t)
			credited, credits := rig.own, "\n\nDispatch: "+rig.own
			if tc.linked {
				credited, credits = "", ""
			}
			plain := firstSourcePull{title: "Work", branch: "work", commits: []string{"feat: work" + credits}}
			pull, cut := plain, false
			var listed atomic.Int32
			fake.handle("GET /repos/acme/gadgets/pulls/895", func(w http.ResponseWriter, _ *http.Request) {
				payload := firstSourcePullJSON(number, pull)
				if cut {
					payload["commits"] = pullRequestCommitsLimit + 50
				}
				mustEncode(t, w, payload)
			})
			fake.handle("GET /repos/acme/gadgets/pulls/895/commits", func(w http.ResponseWriter, _ *http.Request) {
				listed.Add(1)
				mustEncode(t, w, firstSourceCommitsJSON(number, pull))
			})
			client, attributor := fake.newTestClient(), NewAttributor()
			read := func(after time.Duration) {
				t.Helper()
				if err := attributor.RefreshPullRequestHead(rig.ctx, rig.pool, client, nil, nil, gadgetsRepo, number, firstSourceMerged.Add(after)); err != nil {
					t.Fatalf("store the head: %v", err)
				}
			}
			requireHidden := func(when string, want bool) {
				t.Helper()
				use := readAnswerItemUse(t, rig, number, HeadAnswers{}, []string{deliveryProject, "GDGT", "HIDE", "SEALED"}, true)
				if got := slices.Contains(use.TargetProjectKeys, "HIDE"); got != want {
					t.Errorf("%s, the pull request is for readers of HIDE: %t, want %t", when, got, want)
				}
				if use := readAnswerItemUse(t, rig, number, HeadAnswers{}, []string{deliveryProject, "GDGT"}, false); use.Hidden != want {
					t.Errorf("%s, it is hidden from a reader without HIDE: %t, want %t", when, use.Hidden, want)
				}
			}
			read(time.Hour)
			requireHidden("before "+tc.name+" leads to "+hiddenIssue, false)
			pull.title, pull.body, cut = tc.title, tc.body, true
			pull.updated = firstSourceMerged.Add(90 * time.Minute).Format(time.RFC3339)
			pull.commits = slices.Repeat([]string{tc.commit + credits}, pullRequestCommitsLimit)
			before := listed.Load()
			read(2 * time.Hour)
			if listed.Load() == before {
				t.Fatal("the read asked for no commits, and the case needs a list that is cut off")
			}
			if tc.linked {
				requireHidden("before an issue links what it cites", false)
				rig.link(t, hiddenIssue, cited)
				rig.settle(t)
			}
			requireHidden("once "+tc.name+" leads to "+hiddenIssue+", read with a cut list of commits", true)
			var stored string
			if err := rig.pool.QueryRow(rig.ctx, `select coalesce(issue_key, '') from pull_request_heads where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&stored); err != nil || stored != credited {
				t.Errorf("the pull request is credited to %q, %v; want %q, as its commits say", stored, err, credited)
			}

			pull, cut = plain, false
			pull.updated = firstSourceMerged.Add(150 * time.Minute).Format(time.RFC3339)
			read(3 * time.Hour)
			requireHidden("once a whole read finds none of it", false)
			claimMarkExec(t, rig.pool, `update pull_request_heads set head_sha = repeat('d', 40) where repo = $1 and number = $2`, gadgetsRepo, number)
			rig.settle(t)
			requireHidden("after a push that follows the whole read", false)
		})
	}
}

func TestItemClaimAnswerStampsPreserveStoredWordsAndUncertainty(t *testing.T) {
	t.Parallel()
	for _, own := range []bool{true, false} {
		t.Run(fmt.Sprintf("own_source_%t", own), func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			const number = 893
			branch := "work"
			want := PullRequestItemUse{GitHubItemUse: GitHubItemUse{Hidden: true}}
			everyTargets := []string{store.EveryProjectTarget, "GDGT"}
			if own {
				branch = "legion/" + rig.own
				rig.link(t, hiddenIssue, firstSourceURL(number)+"/files")
				everyTargets = append(everyTargets, "HIDE")
			} else {
				rig.link(t, rig.own, firstSourceURL(number))
			}
			pull := firstSourcePull{title: "Work", branch: branch, commits: []string{"feat: work"}}
			fake := newFakeGitHub(t)
			missing := false
			fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
				if missing {
					w.WriteHeader(http.StatusNotFound)
					mustEncode(t, w, map[string]any{"message": "Not Found"})
					return
				}
				mustEncode(t, w, firstSourcePullJSON(number, pull))
			})
			fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, firstSourceCommitsJSON(number, pull))
			})
			client := fake.newTestClient()
			attributor := NewAttributor()
			if err := attributor.RefreshPullRequestHead(rig.ctx, rig.pool, client, nil, nil, gadgetsRepo, number, firstSourceMerged.Add(time.Hour)); err != nil {
				t.Fatalf("store the pre-existing head: %v", err)
			}
			before := readHead(t, rig.ctx, rig.pool, gadgetsRepo, number)
			missing = true
			requestCtx := store.WithOwnerRules(rig.everyone, t.Name(), []store.OwnerRule{store.OwnerAttributesPullRequests})
			pulls, err := attributor.ReadPullRequestHead(requestCtx, rig.requests, client, &CommitMessageReads{},
				gadgetsRepo, number, firstSourceMerged.Add(2*time.Hour), HeadAnswers{})
			if err != nil || len(pulls.Heads) != 1 {
				t.Fatalf("read timestamp-only refusal: %+v %v", pulls, err)
			}
			var answers HeadAnswers
			answers.Add(pulls)
			requireAnswerItemUse(t, readAnswerItemUse(t, rig, number, answers, []string{deliveryProject, "GDGT"}, false), want)
			requireAnswerItemUse(t, readAnswerItemUse(t, rig, number, answers,
				[]string{deliveryProject, "GDGT", "HIDE", "SEALED"}, true), PullRequestItemUse{TargetProjectKeys: everyTargets})
			after := readHead(t, rig.ctx, rig.pool, gadgetsRepo, number)
			if !sameMoment(before.CheckedAt, after.CheckedAt) {
				t.Errorf("response-only stamp changed shared checked_at from %v to %v", before.CheckedAt, after.CheckedAt)
			}
		})
	}
}

func TestAnAnswerReadThroughAForkHoldsTheKeysOfTheBody(t *testing.T) {
	t.Parallel()
	const number, sha = 941, "9419419419419419419419419419419419419419"
	for _, from := range []string{forkRepo, parentRepo} {
		t.Run(from, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			fake := newFakeGitHub(t)
			pull := parentPullJSON(number, "Work", "work", sha, "open")
			pull["body"] = "The work.\n\nDispatch: " + hiddenIssue
			if from == forkRepo {
				fake.answerInstallation(parentRepo, http.StatusNotFound)
				serveForkOf(t, fake, forkRepo, parentRepo)
			}
			fake.handle("GET /repos/"+from+"/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, []any{pull}) })
			for _, repo := range []string{forkRepo, parentRepo} {
				fake.handle("GET /repos/"+repo+"/pulls/941", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, pull) })
				fake.handle("GET /repos/"+repo+"/pulls/941/commits", func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, []any{map[string]any{"sha": sha, "commit": map[string]any{"message": "feat: work\n\nDispatch: " + rig.own}}})
				})
			}
			requestCtx := store.WithOwnerRules(rig.everyone, t.Name(), []store.OwnerRule{store.OwnerAttributesPullRequests, store.OwnerStoresPullRequestHeads})
			pulls, err := NewAttributor().ReadCommitPulls(requestCtx, rig.requests, fake.newTestClient(), &CommitMessageReads{}, from, sha, time.Now())
			if err != nil || len(pulls.Heads) != 1 || pulls.Heads[0].itemEvidence == nil {
				t.Fatalf("read the pull request of the commit: %+v, %v", pulls, err)
			}
			requireHeld := func(when string, answers HeadAnswers) {
				t.Helper()
				use := readAnswerItemUseIn(t, rig, parentRepo, number, answers, []string{deliveryProject, "GDGT", "HIDE"}, true)
				if !slices.Contains(use.TargetProjectKeys, "HIDE") {
					t.Errorf("%s, a pull request whose body names %s, found in %s, is for readers of %v, want HIDE among them", when, hiddenIssue, from, use.TargetProjectKeys)
				}
				if use := readAnswerItemUseIn(t, rig, parentRepo, number, answers, []string{deliveryProject, "GDGT"}, false); !use.Hidden {
					t.Errorf("%s, a reader without HIDE sees it: %+v", when, use)
				}
			}
			var answers HeadAnswers
			answers.Add(pulls)
			requireHeld("as an answer", answers)
			if from != forkRepo {
				return
			}
			if !pulls.Heads[0].itemEvidence.whole {
				t.Fatal("the read through the fork is not of every commit, which the case needs")
			}
			if stored, err := StoreCommitPulls(requestCtx, rig.requests, nil, pulls, StoredCommitPulls{}); err != nil || stored != 1 {
				t.Fatalf("store the answer: %d heads, %v; want 1", stored, err)
			}
			requireHeld("once stored", HeadAnswers{})
			var unread bool
			if err := rig.pool.QueryRow(rig.ctx, `select own_inputs is null from pull_request_items where repo = $1 and number = $2`,
				parentRepo, number).Scan(&unread); err != nil || unread {
				t.Errorf("a read of every commit through %s left the item without words: %t, %v; want false", from, unread, err)
			}
		})
	}
}

// TestALaterBodyOfAPullRequestReadThroughAForkCounts reads a pull request whole through the fork of its branch and then
// edits its body. The digest of such a head leaves the body out, so it stays the same. What the body names from then on
// counts all the same, also where the second read asks for no commits, because an issue links the pull request, or GitHub
// refuses them.
func TestALaterBodyOfAPullRequestReadThroughAForkCounts(t *testing.T) {
	t.Parallel()
	const number, sha = 942, "9429429429429429429429429429429429429429"
	for _, tc := range []struct {
		name            string
		before, body    string
		linked, refused bool
		hides, owed     bool
	}{
		{name: "the second read is whole", body: "The work.\n\nDispatch: " + hiddenIssue, hides: true},
		{name: "an issue links it before the second read", body: "The work.\n\nDispatch: " + hiddenIssue, linked: true, hides: true, owed: true},
		{name: "an issue links it, and its later body cites another issue", body: "Closes https://github.com/acme/gadgets/issues/60.", linked: true, owed: true},
		{name: "an issue links it, and its later body names nothing", body: "More of the work.", linked: true},
		{name: "an issue links it, and its later body cites the same issue in other letters", linked: true,
			before: "Closes https://github.com/Acme/Gadgets/issues/60.", body: "Closes https://github.com/acme/gadgets/issues/60."},
		{name: "GitHub refuses the commits of the second read", body: "The work.\n\nDispatch: " + hiddenIssue, refused: true, hides: true, owed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			fake := newFakeGitHub(t)
			pull, edited := parentPullJSON(number, "Work", "work", sha, "open"), false
			pull["body"] = tc.before
			fake.answerInstallation(parentRepo, http.StatusNotFound)
			serveForkOf(t, fake, forkRepo, parentRepo)
			fake.handle("GET /repos/"+forkRepo+"/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, []any{pull}) })
			fake.handle("GET /repos/"+forkRepo+"/pulls/942", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, pull) })
			for _, repo := range []string{forkRepo, parentRepo} {
				fake.handle("GET /repos/"+repo+"/pulls/942/commits", func(w http.ResponseWriter, _ *http.Request) {
					if edited && tc.refused {
						http.Error(w, "{}", http.StatusForbidden)
						return
					}
					mustEncode(t, w, []any{map[string]any{"sha": sha, "commit": map[string]any{"message": "feat: work"}}})
				})
			}
			requestCtx := store.WithOwnerRules(rig.everyone, t.Name(), []store.OwnerRule{store.OwnerAttributesPullRequests, store.OwnerStoresPullRequestHeads})
			read := func() PullRequestHead {
				t.Helper()
				pulls, err := NewAttributor().ReadCommitPulls(requestCtx, rig.requests, fake.newTestClient(), &CommitMessageReads{}, forkRepo, sha, time.Now())
				if err != nil || len(pulls.Heads) != 1 || pulls.Heads[0].itemEvidence == nil {
					t.Fatalf("read the pull request of the commit: %+v, %v", pulls, err)
				}
				if stored, err := StoreCommitPulls(rig.ctx, rig.pool, nil, pulls, StoredCommitPulls{}); err != nil || stored != 1 {
					t.Fatalf("store the answer: %d heads, %v; want 1", stored, err)
				}
				rig.settle(t)
				return pulls.Heads[0]
			}
			requireHidden := func(when string, want bool) {
				t.Helper()
				use := readAnswerItemUseIn(t, rig, parentRepo, number, HeadAnswers{}, []string{deliveryProject, "GDGT", "HIDE", "SEALED"}, true)
				outsider := readAnswerItemUseIn(t, rig, parentRepo, number, HeadAnswers{}, []string{deliveryProject, "GDGT"}, false)
				if slices.Contains(use.TargetProjectKeys, "HIDE") != want || outsider.Hidden != want {
					t.Errorf("%s, the pull request is for readers of %v and hidden from a reader without HIDE: %t; want HIDE: %t", when, use.TargetProjectKeys, outsider.Hidden, want)
				}
			}
			if !read().itemEvidence.whole {
				t.Fatal("the first read through the fork is not of every commit, which the case needs")
			}
			requireHidden("before its body changes", false)
			if tc.linked {
				rig.link(t, rig.own, "https://github.com/"+parentRepo+"/pull/942")
				rig.settle(t)
			}
			edited = true
			pull["body"], pull["updated_at"] = tc.body, "2026-12-10T06:13:17Z"
			for _, when := range []string{"once the later body is stored", "once it is stored again"} {
				if whole := read().itemEvidence.whole; whole == (tc.linked || tc.refused) {
					t.Fatalf("%s, the read was of every commit: %t, which the case does not mean", when, whole)
				}
				requireHidden(when, tc.hides)
				var owed bool
				if err := rig.pool.QueryRow(rig.ctx, `select own_words_owed_head is not null from pull_request_items where repo = $1 and number = $2`,
					parentRepo, number).Scan(&owed); err != nil || owed != tc.owed {
					t.Errorf("%s, a read of the commit is owed: %t, %v; want %t", when, owed, err, tc.owed)
				}
			}
		})
	}
}

// TestAStoredReadThatIsNotWholeKeepsItsCitations stores what was found of a pull request whose body cites a GitHub issue. An
// issue of HIDE links that GitHub issue, before or after the read is stored. A reader without HIDE sees the pull request
// neither as an answer nor once it is stored. A whole read of a body without the citation shows it.
func TestAStoredReadThatIsNotWholeKeepsItsCitations(t *testing.T) {
	t.Parallel()
	const number, sha, cited = 943, "9439439439439439439439439439439439439439", "https://github.com/acme/gadgets/issues/60"
	for _, tc := range []struct {
		name                       string
		refused, cut, branch, late bool
	}{
		{name: "every commit is read"},
		{name: "GitHub refuses the commits", refused: true},
		{name: "GitHub cuts the list of commits off", cut: true},
		{name: "GitHub cuts the list of commits off, and its branch names an issue", cut: true, branch: true},
		{name: "every commit is read, and the link comes later", late: true},
		{name: "GitHub refuses the commits, and the link comes later", refused: true, late: true},
		{name: "GitHub cuts the list of commits off, and the link comes later", cut: true, late: true},
		{name: "GitHub cuts the list of commits off, its branch names an issue, and the link comes later", cut: true, branch: true, late: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			fake := newFakeGitHub(t)
			branch, commits := "work", 1
			if tc.branch {
				branch = strings.ToLower(rig.own) + "-work"
			}
			pull := parentPullJSON(number, "Work", branch, sha, "open")
			pull["body"], pull["commits"] = "Closes "+cited+".", 1
			if tc.cut {
				pull["commits"], commits = pullRequestCommitsLimit+50, pullRequestCommitsLimit
			}
			refused := tc.refused
			fake.answerInstallation(parentRepo, http.StatusNotFound)
			serveForkOf(t, fake, forkRepo, parentRepo)
			fake.handle("GET /repos/"+forkRepo+"/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, []any{pull}) })
			fake.handle("GET /repos/"+forkRepo+"/pulls/943", func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, pull) })
			for _, repo := range []string{forkRepo, parentRepo} {
				fake.handle("GET /repos/"+repo+"/pulls/943/commits", func(w http.ResponseWriter, _ *http.Request) {
					if refused {
						http.Error(w, "{}", http.StatusForbidden)
						return
					}
					mustEncode(t, w, slices.Repeat([]any{map[string]any{"sha": sha, "commit": map[string]any{"message": "feat: work"}}}, commits))
				})
			}
			requestCtx := store.WithOwnerRules(rig.everyone, t.Name(), []store.OwnerRule{store.OwnerAttributesPullRequests, store.OwnerStoresPullRequestHeads})
			read := func() HeadAnswers {
				t.Helper()
				pulls, err := NewAttributor().ReadCommitPulls(requestCtx, rig.requests, fake.newTestClient(), &CommitMessageReads{}, forkRepo, sha, time.Now())
				if err != nil || len(pulls.Heads) != 1 || pulls.Heads[0].itemEvidence == nil {
					t.Fatalf("read the pull request of the commit: %+v, %v", pulls, err)
				}
				if whole := pulls.Heads[0].itemEvidence.whole; whole == (refused || commits > 1) {
					t.Fatalf("the read was of every commit: %t, which the case does not mean", whole)
				}
				var answers HeadAnswers
				answers.Add(pulls)
				if stored, err := StoreCommitPulls(rig.ctx, rig.pool, nil, pulls, StoredCommitPulls{}); err != nil || stored != 1 {
					t.Fatalf("store the answer: %d heads, %v; want 1", stored, err)
				}
				rig.settle(t)
				return answers
			}
			requireHidden := func(when string, answers HeadAnswers, want bool) {
				t.Helper()
				if use := readAnswerItemUseIn(t, rig, parentRepo, number, answers, []string{deliveryProject, "GDGT"}, false); use.Hidden != want {
					t.Errorf("%s, the pull request is hidden from a reader without HIDE: %t (%+v); want %t", when, use.Hidden, use, want)
				}
			}
			link := func() {
				rig.link(t, hiddenIssue, cited)
				rig.settle(t)
			}
			if !tc.late {
				link()
			}
			answers := read()
			if tc.late {
				link()
			}
			requireHidden("as an answer", answers, true)
			requireHidden("once stored", HeadAnswers{}, true)
			refused, commits = false, 1
			pull["body"], pull["commits"], pull["updated_at"] = "The work.", 1, "2026-12-10T06:13:17Z"
			read()
			requireHidden("once a whole read finds no citation", HeadAnswers{}, false)
		})
	}
}

func readAnswerItemUse(t *testing.T, rig *itemProtectionRig, number int, answers HeadAnswers, projects []string, everyProject bool) PullRequestItemUse {
	t.Helper()
	return readAnswerItemUseIn(t, rig, gadgetsRepo, number, answers, projects, everyProject)
}

func readAnswerItemUseIn(t *testing.T, rig *itemProtectionRig, repo string, number int, answers HeadAnswers, projects []string, everyProject bool) PullRequestItemUse {
	t.Helper()
	ctx := store.WithOwnerRules(store.WithViewer(rig.ctx, store.Viewer{
		Person: "reader@example.com", Sees: projects, Open: true,
	}), t.Name(), []store.OwnerRule{store.OwnerReadsRepositoryReferences})
	tx, err := rig.requests.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var uses []PullRequestItemUse
	if err := store.AsOwner(ctx, tx, store.OwnerReadsRepositoryReferences, func(tx pgx.Tx) error {
		var err error
		uses, err = ReadPullRequestItemUsesWithAnswers(ctx, tx, []PullRequestKey{{Repo: repo, Number: number}},
			projects, everyProject, true, answers)
		return err
	}); err != nil {
		t.Fatalf("read canonical response-only item metadata: %v", err)
	}
	if len(uses) != 1 {
		t.Fatalf("response-only classification returned %d entries, want one", len(uses))
	}
	return uses[0]
}

func requireAnswerItemUse(t *testing.T, got, want PullRequestItemUse) {
	t.Helper()
	if got.GitHubItemUse != want.GitHubItemUse || !slices.Equal(got.TargetProjectKeys, want.TargetProjectKeys) {
		t.Errorf("item metadata = %+v, want %+v", got, want)
	}
}

func TestObservedUnreadPullRequestInHiddenNamedRepositoryIsHidden(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, default_repo, visibility) values
			('PUB', 'Public', 'owner@example.com', 'acme/public-only', 'public'),
			('SHARED', 'Shared Public', 'owner@example.com', 'acme/both-named', 'public'),
			('HIDE', 'Hidden', 'owner@example.com', 'acme/both-named', 'private')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values
			('PUB-1', 'PUB', 1, 'Public issue', 'todo', '{"kind":"user","id":"owner@example.com"}', '00000001')`,
		`insert into pull_request_heads (repo, number, head_sha, head_ref, state, title, url, event_at) values
			('acme/both-named', 951, '9510000000000000000000000000000000000000', 'work', 'open', 'Unlinked unread shared', 'https://github.com/acme/both-named/pull/951', now()),
			('acme/public-only', 952, '9520000000000000000000000000000000000000', 'work', 'open', 'Unlinked unread public', 'https://github.com/acme/public-only/pull/952', now())`,
		`insert into delivery_pull_requests (repo, number, title, url, author, issue_key,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
		 values ('acme/public-only', 953, 'Own claimed read', 'https://github.com/acme/public-only/pull/953', 'octocat', 'PUB-1',
			'{}', '{}', array['PUB-1'], '{}', '{}', '{}', '{}', 'acme/public-only')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed %s: %v", statement, err)
		}
	}
	storetest.StoreWholeRead(t, database.Pool, "acme/public-only", 953)
	partial := []string{"PUB", "SHARED"}
	all := []string{"PUB", "SHARED", "HIDE"}
	for _, tc := range []struct {
		name         string
		repo, id     string
		projects     []string
		everyProject bool
		open         bool
		want         GitHubItemUse
	}{
		{"unlinked unread in shared repo hidden from partial full member", "acme/both-named", "951", partial, false, true, GitHubItemUse{Hidden: true}},
		{"unlinked unread in shared repo hidden from limited member", "acme/both-named", "951", partial, false, false, GitHubItemUse{Hidden: true}},
		{"unlinked unread in shared repo visible when reader sees every naming project", "acme/both-named", "951", all, false, true, GitHubItemUse{}},
		{"unlinked unread in shared repo visible to every-project reader", "acme/both-named", "951", all, true, true, GitHubItemUse{}},
		{"unlinked unread in public-only repo visible to partial full member", "acme/public-only", "952", partial, false, true, GitHubItemUse{}},
		{"unlinked unread in public-only repo hidden from limited member", "acme/public-only", "952", partial, false, false, GitHubItemUse{Hidden: true}},
		{"own-claimed read PR visible to limited member", "acme/public-only", "953", partial, false, false, GitHubItemUse{}},
		{"unobserved unlinked number in shared repo is of an unknown kind", "acme/both-named", "999", partial, false, true, GitHubItemUse{UnobservedKind: true}},
		{"the same number for a reader who sees each naming project", "acme/both-named", "999", all, false, true, GitHubItemUse{}},
		{"unobserved unlinked number in a repo no hidden project names", "acme/public-only", "999", partial, false, true, GitHubItemUse{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ReadGitHubItemUse(ctx, database.Pool, tc.repo, "number", tc.id, tc.projects, tc.everyProject, tc.open)
			if err != nil {
				t.Fatalf("ReadGitHubItemUse(%s#%s): %v", tc.repo, tc.id, err)
			}
			if got != tc.want {
				t.Errorf("ReadGitHubItemUse(%s#%s) = %+v, want %+v", tc.repo, tc.id, got, tc.want)
			}
		})
	}
}

// Words that nobody read may name a hidden issue. So they withhold a pull request from a reader from whom a project is
// hidden, and from nobody while every project is public, whatever the release that stored its rows wrote of its claims.
func TestUnreadWordsWithholdAPullRequestOnlyWhereAProjectIsHiddenFromTheReader(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	const repo = "acme/shared"
	exec := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, owner, visibility, default_repo) values
			('PUB', 'Public', 'alice', 'alice', 'public', 'acme/shared'),
			('HIDE', 'Hidden', 'alice', 'alice', 'public', 'acme/shared')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values
			('PUB-1', 'PUB', 1, 'Public work', 'todo', '{"kind":"system","id":"test"}', '00000001'),
			('HIDE-1', 'HIDE', 1, 'Hidden work', 'todo', '{"kind":"system","id":"test"}', '00000001')`,
		`insert into issue_external_links (issue_key, url, kind) values ('PUB-1', 'https://github.com/acme/shared/pull/964', 'url')`,
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url) values
			('acme/shared', 961, repeat('1', 40), 'pub-1-work', 'main', 'merged', 'PUB-1', 'branch', 'Work', 'https://github.com/acme/shared/pull/961'),
			('acme/shared', 962, repeat('2', 40), 'hide-1-work', 'main', 'merged', 'HIDE-1', 'branch', 'Work', 'https://github.com/acme/shared/pull/962'),
			('acme/shared', 963, repeat('3', 40), 'work', 'main', 'open', null, 'none', 'Work', 'https://github.com/acme/shared/pull/963'),
			('acme/shared', 964, repeat('4', 40), 'work', 'main', 'open', 'PUB-1', 'external_link', 'Work', 'https://github.com/acme/shared/pull/964')`,
		`insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
			attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
		values
			('acme/shared', 961, 'Work', 'https://github.com/acme/shared/pull/961', 'octocat', now(), 'PUB-1', '{}', '{}', '{PUB-1}', '{}', '{}', '{}', '{}', 'acme/shared'),
			('acme/shared', 962, 'Work', 'https://github.com/acme/shared/pull/962', 'octocat', now(), 'HIDE-1', '{}', '{}', '{HIDE-1}', '{}', '{}', '{}', '{}', 'acme/shared')`,
	} {
		exec(statement)
	}
	items := []struct {
		name                string
		number              int
		withAProjectPrivate GitHubItemUse
	}{
		{"with a delivery row, of an issue the outsider sees", 961, GitHubItemUse{}},
		{"with a delivery row, of a hidden issue", 962, GitHubItemUse{Hidden: true}},
		{"stored without its words", 963, GitHubItemUse{Hidden: true}},
		{"stored without its words, its claims unread", 964, GitHubItemUse{Hidden: true}},
		{"not stored", 965, GitHubItemUse{UnobservedKind: true}},
	}
	pulls := make([]PullRequestKey, len(items))
	for index, item := range items {
		pulls[index] = PullRequestKey{Repo: repo, Number: item.number}
	}
	for _, rows := range []struct {
		name  string
		read  bool
		store func()
	}{
		{"with their marks unsettled", false, func() {}},
		{"with their claims stored", false, func() {
			if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
				t.Fatalf("settle the item claim marks: %v", err)
			}
		}},
		{"read by Dispatch", true, func() { storetest.StoreWholeRead(t, database.Pool, repo, 961, 962) }},
		{"as the release before stored them", false, func() { emptyStoredKeys(t, ctx, database.Pool) }},
	} {
		rows.store()
		for _, visibility := range []string{"public", "private"} {
			exec(`update projects set visibility = '` + visibility + `' where key = 'HIDE'`)
			for _, member := range []bool{false, true} {
				var sees []string
				var everyProject bool
				if err := database.Pool.QueryRow(ctx, `select seen.keys, public.dispatch_projects_cover_all(seen.keys)
					from (select array_agg(key order by key) as keys from projects where visibility = 'public' or $1) seen`, member).Scan(&sees, &everyProject); err != nil {
					t.Fatalf("read what the reader sees: %v", err)
				}
				uses, err := ReadPullRequestItemUses(ctx, database.Pool, pulls, sees, everyProject, true)
				if err != nil {
					t.Fatalf("read the items: %v", err)
				}
				for index, item := range items {
					want := GitHubItemUse{}
					if visibility == "private" && !member {
						want = item.withAProjectPrivate
						want.Hidden = want.Hidden || item.number == 961 && !rows.read
					}
					if got := uses[index].GitHubItemUse; got != want {
						t.Errorf("rows %s, HIDE %s, reader sees %v: a pull request %s answers %+v, want %+v", rows.name, visibility, sees, item.name, got, want)
					}
				}
			}
		}
	}
}

// Its title is all that Dispatch holds of a merged pull request whose head it never stored and whose commits GitHub refuses.
// So the title hides the pull request from who may not see the issue that it names, and shows it to nobody.
func TestTheTitleOfAMergedPullRequestWithoutAHeadHidesItAndNeverShowsIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, requests := t.Context(), storetest.Request(t, database).Pool
	exec := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, owner, visibility, default_repo) values
			('PUB', 'Public', 'alice', 'alice', 'public', 'acme/first'), ('HIDE', 'Hidden', 'alice', 'alice', 'private', 'acme/both')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank, repo) values
			('PUB-1', 'PUB', 1, 'Public work', 'todo', '{"kind":"system","id":"test"}', '1', 'acme/second'),
			('PUB-2', 'PUB', 2, 'Public work', 'todo', '{"kind":"system","id":"test"}', '2', 'acme/both'),
			('HIDE-1', 'HIDE', 1, 'Hidden work', 'todo', '{"kind":"system","id":"test"}', '1', null)`,
		`insert into delivery_pull_requests (repo, number, title, url, author, merged_at)
		select 'acme/' || repo, number, title, 'https://github.com/acme/' || repo || '/pull/' || number, 'octocat', now()
		from (values ('first', 1, 'HIDE-1: work'), ('second', 2, 'Work'), ('second', 3, 'PUB-1: work'), ('both', 4, 'PUB-1: work')) stored(repo, number, title)`,
	} {
		exec(statement)
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/{name}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		number, err := strconv.Atoi(r.PathValue("number"))
		if err != nil {
			t.Error(err)
		}
		mustEncode(t, w, firstSourcePullJSON(number, firstSourcePull{title: "Work", branch: "work", merged: true}))
	})
	fake.handle("GET /repos/acme/{name}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
	})
	if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
	reconcile := NewReconcile(database.Pool, fake.newTestClient(), nil, NewAttributor())
	reconcile.readsEveryWord = true
	if err := reconcile.reconcileObservedItemClaims(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	var refused int
	if err := database.Pool.QueryRow(ctx, `select count(*) from pull_request_items where item_claims_gone_since is not null and item_words_unread`).Scan(&refused); err != nil || refused != 4 {
		t.Fatalf("GitHub refused the words of %d pull requests, %v, want 4", refused, err)
	}

	requireRead := func(when string, open bool, want ...int) {
		t.Helper()
		reader := store.WithOwnerRules(store.WithViewer(ctx, store.Viewer{Person: "reader@example.com", Sees: []string{"PUB"}, Open: open}), "a stored delivery read", nil)
		rows, err := requests.Query(reader, `select stored.number
			from (values ('acme/first', 1), ('acme/second', 2), ('acme/second', 3), ('acme/both', 4)) stored(repo, number)
			cross join lateral public.pull_request_item_admission(stored.repo, stored.number) item
			where item.admitted order by stored.number`)
		if err != nil {
			t.Fatal(err)
		}
		if read, err := pgx.CollectRows(rows, pgx.RowTo[int]); err != nil || !slices.Equal(read, want) {
			t.Errorf("%s, a member of PUB who reads open work: %t reads %v, %v, want %v", when, open, read, err, want)
		}
	}
	requireRead("GitHub refused", true, 2, 3)
	requireRead("GitHub refused", false)

	var claims string
	if err := database.Pool.QueryRow(ctx, `select pg_get_functiondef('public.pull_request_item_claims(text, integer)'::regprocedure)`).Scan(&claims); err != nil {
		t.Fatal(err)
	}
	for _, control := range []struct {
		name              string
		changes           [][2]string
		outsider, limited []int
	}{
		{"without the title", [][2]string{{"coalesce(ak.title_keys, '{}'::text[]) || coalesce(d.attribution_title_keys", "coalesce(d.attribution_title_keys"}}, []int{1, 2, 3}, nil},
		{"with the title taken for all the words", [][2]string{
			{"select false as present, d.url, d.attribution_title_keys as", "select true as present, d.url, d.attribution_title_keys as"},
			{"from deliveries d where not d.unread\n    union all", "from deliveries d\n    union all"},
		}, []int{2, 3, 4}, []int{3, 4}},
	} {
		changed := claims
		for _, change := range control.changes {
			if strings.Count(changed, change[0]) != 1 {
				t.Fatalf("the claims hold %q %d times, want once", change[0], strings.Count(changed, change[0]))
			}
			changed = strings.Replace(changed, change[0], change[1], 1)
		}
		exec(changed)
		exec(`select refresh_pull_request_item_claims(repo, number) from delivery_pull_requests`)
		requireRead(control.name, true, control.outsider...)
		requireRead(control.name, false, control.limited...)
	}
	exec(claims)
	exec(`select refresh_pull_request_item_claims(repo, number) from delivery_pull_requests`)

	exec(`update delivery_pull_requests set title = 'HIDE-1: work' where number = 2`)
	if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatal(err)
	}
	requireRead("the second one renamed for HIDE", true, 3)
}

// A pull request keeps its number when its repository is renamed, so what Dispatch knows of it can be stored under several
// names. A name that another repository uses since then says nothing of it, and a row under another name than the asked one
// opens nothing, since it can be of a repository that had that name before. A name that is empty is no other name's. The
// function that a request asks answers as the server does, and by the asked name alone it would show a pull request that a
// hidden issue links.
func TestAnItemIsJudgedUnderEveryStoredNameOfItsRepository(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	exec := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, owner, visibility, default_repo) values
			('ALSO', 'Public too', 'alice', 'alice', 'public', 'acme/also'),
			('PUB', 'Public', 'alice', 'alice', 'public', 'acme/old'),
			('HIDE', 'Hidden', 'alice', 'alice', 'private', 'acme/new'),
			('HUSH', 'Hidden too', 'alice', 'alice', 'private', 'acme/closed')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values
			('ALSO-1', 'ALSO', 1, 'Public work too', 'todo', '{"kind":"system","id":"test"}', '00000001'),
			('PUB-1', 'PUB', 1, 'Public work', 'todo', '{"kind":"system","id":"test"}', '00000001'),
			('HIDE-1', 'HIDE', 1, 'Hidden work', 'todo', '{"kind":"system","id":"test"}', '00000001')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank, repo) values
			('HUSH-1', 'HUSH', 1, 'Hidden work too', 'todo', '{"kind":"system","id":"test"}', '00000001', 'acme/taken'),
			('HUSH-2', 'HUSH', 2, 'Hidden work too', 'todo', '{"kind":"system","id":"test"}', '00000002', 'acme/shut'),
			('HUSH-3', 'HUSH', 3, 'Hidden work too', 'todo', '{"kind":"system","id":"test"}', '00000003', 'acme/earlier'),
			('HUSH-4', 'HUSH', 4, 'Hidden work too', 'todo', '{"kind":"system","id":"test"}', '00000004', 'acme/hushed'),
			('HUSH-5', 'HUSH', 5, 'Hidden work too', 'todo', '{"kind":"system","id":"test"}', '00000005', 'acme/muted'),
			('PUB-2', 'PUB', 2, 'Public work', 'todo', '{"kind":"system","id":"test"}', '00000002', 'acme/shown'),
			('PUB-3', 'PUB', 3, 'Public work', 'todo', '{"kind":"system","id":"test"}', '00000003', 'acme/later')`,
		`insert into issue_external_links (issue_key, url, kind) values
			('HIDE-1', 'https://github.com/acme/new/pull/7', 'url'),
			('HIDE-1', 'https://github.com/acme/moved/pull/7', 'url'),
			('HIDE-1', 'https://github.com/acme/is/pull/7', 'url'),
			('HIDE-1', 'https://github.com/acme/closed/pull/12', 'url'),
			('ALSO-1', 'https://github.com/acme/shut/pull/15', 'url'),
			('PUB-1', 'https://github.com/acme/closed/pull/13', 'url'),
			('PUB-1', 'https://github.com/acme/closed/pull/14', 'url')`,
		`insert into github_repository_observations
			(source, source_key, repository_id, repository, previous_repository, action, observed_at, last_observed_at) values
			('github_delivery', 'renamed', 9, 'Acme/New', 'Acme/Old', 'renamed', '2026-12-01', '2026-12-01'),
			('github_delivery', 'left', 10, 'acme/moved', 'acme/reused', 'renamed', '2026-12-01', '2026-12-01'),
			('github_delivery', 'opened', 14, 'acme/opened', 'acme/closed', 'renamed', '2026-12-01', '2026-12-01'),
			('github_delivery', 'shown', 17, 'acme/shown', 'acme/shut', 'renamed', '2026-12-01', '2026-12-01'),
			('github_delivery', 'quiet', 19, 'acme/quiet', 'acme/hushed', 'renamed', '2026-12-01', '2026-12-01'),
			('github_delivery', 'first', 15, 'acme/gone', 'acme/before', 'renamed', '2026-12-01', '2026-12-01'),
			('github_delivery', 'second', 16, 'acme/taken', 'acme/before', 'renamed', '2026-12-02', '2026-12-02')`,
		`insert into github_repository_observations
			(source, source_key, repository_id, queried_repository, visibility, observed_at, last_observed_at) values
			('repository_authority_rest', 'reused', 12, 'acme/reused', 'PUBLIC', '2026-12-02', '2026-12-02'),
			('repository_authority_rest', 'earlier', 18, 'acme/earlier', 'PUBLIC', '2026-12-02', '2026-12-02'),
			('repository_authority_rest', 'later', 18, 'acme/later', 'PUBLIC', '2026-12-02', '2026-12-02'),
			('repository_authority_rest', 'muted', 20, 'acme/muted', 'PUBLIC', '2026-12-02', '2026-12-02'),
			('repository_authority_rest', 'still', 20, 'acme/still', 'PUBLIC', '2026-12-02', '2026-12-02'),
			('repository_authority_rest', 'was', 13, 'acme/was', 'PUBLIC', '2026-12-02', '2026-12-02'),
			('repository_authority_rest', 'is', 13, 'acme/is', 'PUBLIC', '2026-12-02', '2026-12-02')`,
	} {
		exec(statement)
	}
	for _, pull := range []struct {
		repo   string
		number int
		issue  string
		read   bool
	}{
		{"acme/old", 7, "PUB-1", true},
		{"acme/old", 8, "PUB-1", true},
		{"acme/old", 9, "", false},
		{"acme/new", 11, "HIDE-1", true},
		{"acme/reused", 7, "PUB-1", true},
		{"acme/was", 7, "PUB-1", true},
		{"acme/opened", 7, "PUB-1", true},
		{"acme/opened", 9, "", false},
		{"acme/opened", 12, "PUB-1", true},
		{"acme/opened", 14, "", false},
		{"acme/shown", 9, "", false},
		{"acme/shown", 15, "PUB-1", true},
		{"acme/quiet", 9, "", false},
		{"acme/before", 7, "PUB-1", true},
	} {
		sha, url := fmt.Sprintf("%040x", pull.number), fmt.Sprintf("https://github.com/%s/pull/%d", pull.repo, pull.number)
		exec(fmt.Sprintf(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url)
			values ('%s', %d, '%s', 'work-%[2]d', 'main', 'merged', nullif('%[4]s', ''), '%[5]s', 'Work', '%[6]s')`,
			pull.repo, pull.number, sha, pull.issue, map[bool]string{true: "branch", false: "none"}[pull.read], url))
		if pull.read {
			exec(fmt.Sprintf(`insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key,
				attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys,
				attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
				values ('%s', %d, 'Work', '%s', 'octocat', now(), '%s', '{}', '{}', '{%[4]s}', '{}', '{}', '{}', '{}', '%[1]s')`,
				pull.repo, pull.number, url, pull.issue))
		}
	}
	if err := database.SettleItemClaimMarks(ctx, ""); err != nil {
		t.Fatalf("settle the claims of the fixture: %v", err)
	}
	for repo, numbers := range map[string][]int{"acme/old": {7, 8}, "acme/new": {11}, "acme/reused": {7}, "acme/was": {7}, "acme/opened": {7, 12}, "acme/shown": {15}, "acme/before": {7}} {
		storetest.StoreWholeRead(t, database.Pool, repo, numbers...)
	}
	hidden := GitHubItemUse{Hidden: true}
	const linked, unlinked = true, false
	itemProvesRead := map[string]bool{
		"linked by a hidden issue under the new name":               linked,
		"of an issue the outsider sees":                             unlinked,
		"of a repository that GitHub answered for under both names": linked,
		"linked by a hidden issue under the old name":               linked,
		"that another project links under the old name":             linked,
		"a branch of an issue the outsider sees, by the new name":   unlinked,
	}
	items := []struct {
		name     string
		pull     PullRequestKey
		outsider GitHubItemUse
		targets  []string
	}{
		{"linked by a hidden issue under the new name", PullRequestKey{Repo: "acme/old", Number: 7}, hidden, []string{"HIDE", "PUB"}},
		{"of an issue the outsider sees", PullRequestKey{Repo: "acme/old", Number: 8}, GitHubItemUse{}, []string{"PUB"}},
		{"whose words nobody read, where a hidden project uses the new name", PullRequestKey{Repo: "acme/old", Number: 9}, hidden, nil},
		{"not stored, where a hidden project uses the new name", PullRequestKey{Repo: "acme/old", Number: 10}, GitHubItemUse{UnobservedKind: true}, nil},
		{"stored and read under the old name alone, where a hidden project uses the new name", PullRequestKey{Repo: "acme/new", Number: 8}, GitHubItemUse{UnobservedKind: true}, []string{"PUB"}},
		{"of another repository that had the old name before, where a hidden project uses the new one", PullRequestKey{Repo: "acme/taken", Number: 7}, GitHubItemUse{UnobservedKind: true}, []string{"PUB"}},
		{"of a hidden issue, asked for by the old name", PullRequestKey{Repo: "acme/old", Number: 11}, hidden, []string{"HIDE"}},
		{"of the repository that uses the old name since", PullRequestKey{Repo: "acme/reused", Number: 7}, GitHubItemUse{}, []string{"PUB"}},
		{"of a repository that GitHub answered for under both names", PullRequestKey{Repo: "acme/was", Number: 7}, hidden, []string{"HIDE", "PUB"}},
		{"of an issue the outsider sees, where a hidden project uses the old name", PullRequestKey{Repo: "acme/opened", Number: 7}, GitHubItemUse{}, []string{"PUB"}},
		{"whose words nobody read, where a hidden project uses the old name", PullRequestKey{Repo: "acme/opened", Number: 9}, GitHubItemUse{}, nil},
		{"not stored, where a hidden project uses the old name", PullRequestKey{Repo: "acme/opened", Number: 10}, GitHubItemUse{}, nil},
		{"whose words nobody read, where a hidden project alone uses the repository, by the old name", PullRequestKey{Repo: "acme/quiet", Number: 9}, hidden, nil},
		{"not stored, where a hidden project alone uses the repository, by the old name", PullRequestKey{Repo: "acme/quiet", Number: 10}, GitHubItemUse{UnobservedKind: true}, nil},
		{"whose words nobody read, where a hidden project uses the old name and the outsider's the new one", PullRequestKey{Repo: "acme/shown", Number: 9}, GitHubItemUse{}, nil},
		{"not stored, where a hidden project uses the old name and the outsider's the new one", PullRequestKey{Repo: "acme/shown", Number: 10}, GitHubItemUse{}, nil},
		{"not stored, where a hidden project alone uses a repository whose last name is unknown, by the other name", PullRequestKey{Repo: "acme/still", Number: 10}, GitHubItemUse{UnobservedKind: true}, nil},
		{"not stored, where a hidden project uses the other name of such a repository and the outsider's the asked one", PullRequestKey{Repo: "acme/later", Number: 10}, GitHubItemUse{}, nil},
		{"linked by a hidden issue under the old name", PullRequestKey{Repo: "acme/opened", Number: 12}, hidden, []string{"HIDE", "PUB"}},
		{"that another project links under the old name", PullRequestKey{Repo: "acme/shown", Number: 15}, GitHubItemUse{}, []string{"ALSO", "PUB"}},
		{"not stored and linked under the old name", PullRequestKey{Repo: "acme/opened", Number: 13}, GitHubItemUse{UnobservedKind: true}, []string{"PUB"}},
		{"whose words nobody read, linked under the old name", PullRequestKey{Repo: "acme/opened", Number: 14}, hidden, []string{store.EveryProjectTarget, "PUB"}},
	}
	pulls := make([]PullRequestKey, len(items))
	for index, item := range items {
		pulls[index] = item.pull
	}
	requests := storetest.Request(t, database).Pool
	admitted := func(sees []string) map[PullRequestKey][]string {
		t.Helper()
		repositories, numbers := make([]string, len(pulls)), make([]int, len(pulls))
		for index, pull := range pulls {
			repositories[index], numbers[index] = pull.Repo, pull.Number
		}
		rows, err := requests.Query(store.WithViewer(ctx, store.Viewer{Person: "reader@example.com", Sees: sees, Open: true}),
			`select repo, number, target_project_keys from public.pull_request_items_admission($1::text[], $2::integer[]) where admitted`, repositories, numbers)
		if err != nil {
			t.Fatal(err)
		}
		answer := map[PullRequestKey][]string{}
		var pull PullRequestKey
		var targets []string
		if _, err := pgx.ForEachRow(rows, []any{&pull.Repo, &pull.Number, &targets}, func() error { answer[pull] = targets; return nil }); err != nil {
			t.Fatal(err)
		}
		return answer
	}
	for _, reader := range []struct{ everyProject, unfilled bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		everyProject, sees := reader.everyProject, []string{"ALSO", "PUB"}
		if everyProject {
			sees = []string{"ALSO", "HIDE", "HUSH", "PUB"}
		}
		if reader.unfilled && !everyProject {
			exec(`delete from pull_request_item_claim_marks`)
			exec(`delete from pull_request_item_heads`)
			if tag, err := database.Pool.Exec(ctx, `delete from pull_request_items`); err != nil || tag.RowsAffected() == 0 {
				t.Fatalf("remove the items: %d rows, %v; want at least one", tag.RowsAffected(), err)
			}
		}
		who := fmt.Sprintf("a reader who sees %v, without item rows %t", sees, reader.unfilled)
		q := &itemUseQueryCounter{Queryer: database.Pool}
		uses, err := ReadPullRequestItemUses(ctx, q, pulls, sees, everyProject, true)
		if err != nil {
			t.Fatalf("read the items: %v", err)
		}
		if q.queries != 1 {
			t.Errorf("%s: sent %d statements, want 1", who, q.queries)
		}
		asked := admitted(sees)
		for index, item := range items {
			want, targets := item.outsider, item.targets
			if link, proven := itemProvesRead[item.name]; reader.unfilled && proven {
				want = hidden
				if link {
					targets = slices.Concat([]string{store.EveryProjectTarget}, targets)
				}
			}
			if everyProject {
				want = GitHubItemUse{}
			} else if want != (GitHubItemUse{}) {
				targets = nil
			}
			if got := uses[index]; got.GitHubItemUse != want || !slices.Equal(got.TargetProjectKeys, targets) {
				t.Errorf("%s: a pull request %s answers %+v, want %+v for %v", who, item.name, got, want, targets)
			}
			if got, shown := asked[item.pull]; shown != (want == GitHubItemUse{}) || !slices.Equal(got, targets) {
				t.Errorf("%s: the function of a request admits a pull request %s: %t for %v, want %t for %v", who, item.name, shown, got, want == GitHubItemUse{}, targets)
			}
		}
		for _, head := range []struct {
			name, repo, kind, id string
			outsider             GitHubItemUse
		}{
			{"a commit of a hidden issue's pull request, by the old name", "acme/old", "commit", fmt.Sprintf("%040x", 11), hidden},
			{"a branch of a hidden issue's pull request, by the old name", "acme/old", "branch", "work-11", hidden},
			{"a commit that a hidden issue links by the new name", "acme/old", "commit", fmt.Sprintf("%040x", 7), hidden},
			{"a commit of the repository that uses the old name since", "acme/reused", "commit", fmt.Sprintf("%040x", 7), GitHubItemUse{}},
			{"a branch of an issue the outsider sees, by the new name", "acme/new", "branch", "work-8", GitHubItemUse{}},
			{"a branch without a pull request whose name holds a hidden issue's key", "acme/old", "branch", "legion/hide-1-next", hidden},
			{"a branch without a pull request whose name holds the outsider's key", "acme/old", "branch", "legion/PUB-1", GitHubItemUse{}},
			{"a branch without a pull request whose name holds the key of no issue", "acme/old", "branch", "legion/HIDE-99", GitHubItemUse{}},
		} {
			want := head.outsider
			if _, proven := itemProvesRead[head.name]; reader.unfilled && proven {
				want = hidden
			}
			if everyProject {
				want = GitHubItemUse{}
			}
			got, err := ReadGitHubItemUse(ctx, database.Pool, head.repo, head.kind, head.id, sees, everyProject, true)
			if err != nil || got != want {
				t.Errorf("%s: %s answers %+v, %v; want %+v", who, head.name, got, err, want)
			}
		}
	}

	var names int
	if err := database.Pool.QueryRow(ctx, `select count(*) from public.pull_request_repository_names(array[''])`).Scan(&names); err != nil || names != 1 {
		t.Errorf("an empty name has %d names, %v; want itself alone", names, err)
	}

	exec(`create or replace function public.pull_request_repository_names(p_repos text[]) returns table (asked text, name text, present boolean)
		language sql stable as $$ select repo, repo, true from unnest(p_repos) repo $$`)
	if _, shown := admitted([]string{"PUB"})[PullRequestKey{Repo: "acme/was", Number: 7}]; !shown {
		t.Error("control: by the asked name alone the function still hides a pull request that a hidden issue links under another name")
	}
}
