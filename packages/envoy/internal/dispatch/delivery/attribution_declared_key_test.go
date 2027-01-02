package delivery

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// declaredKeyIssues are three issues of the project WORK, whose default repository is acme/tools and
// which also names acme/gadgets, the repository every first-source pull request is in, and one
// issue of another project. declared names no repository of its own, so it resolves to its
// project's default, acme/tools, as most of a project's issues do. mentioned names acme/gadgets
// itself. unidentified names acme/unread, whose GitHub id no read has recorded. foreign is DLVY's,
// a project that names no repository of acme/gadgets.
type declaredKeyIssues struct {
	declared, mentioned, unidentified, foreign string
}

func seedDeclaredKeyIssues(t *testing.T, ctx context.Context, pool *store.Pool) declaredKeyIssues {
	t.Helper()
	seedProjectRepository(t, ctx, pool, "WORK", "Work", "acme/tools")
	// A project records the GitHub id of every repository it or one of its issues names
	// (recordProjectRepositoryIDs): mentioned names acme/gadgets.
	seedProjectRepositoryID(t, ctx, pool, "WORK", gadgetsRepo, testRepositoryID(gadgetsRepo))
	issues := declaredKeyIssues{declared: "WORK-4651", mentioned: "WORK-302", unidentified: "WORK-9", foreign: seedHeadIssue(t, ctx, pool, 47)}
	for _, issue := range []struct {
		key    string
		number int
		repo   *string
	}{{issues.declared, 4651, nil}, {issues.mentioned, 302, new(gadgetsRepo)}, {issues.unidentified, 9, new("acme/unread")}} {
		if _, err := pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank, repo)
			values ($1, 'WORK', $2, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1, $3)
		`, issue.key, issue.number, issue.repo); err != nil {
			t.Fatalf("seed issue %s: %v", issue.key, err)
		}
	}
	return issues
}

// setWorkVisibility makes the project WORK public or private.
func setWorkVisibility(t *testing.T, ctx context.Context, pool *store.Pool, visibility string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `update projects set visibility = $1 where key = 'WORK'`, visibility); err != nil {
		t.Fatalf("make WORK %s: %v", visibility, err)
	}
}

// seedWindowRepositoryRow makes repo a merge window repository whose last read found it private as
// private says, nil for a row no read recorded that of.
func seedWindowRepositoryRow(t *testing.T, ctx context.Context, pool *store.Pool, repo string, private *bool) {
	t.Helper()
	if _, err := pool.Exec(ctx, storetest.WindowSeed(`insert into merge_window_repositories (repo, followed_branch, followed_commit, required_checks, read_at, private)
		values ($1, 'main', 'base', '{}', now(), $2)`), repo, private); err != nil {
		t.Fatalf("make %s a merge window repository: %v", repo, err)
	}
}

// seedPublicWindowRead records a read of repo, spelled as the window runs for it, that found it
// public before the test's first pass: that pass then turns no check public, so it owes no read of
// every open pull request (hiddenCreditReadsOwed), which a test of another matter would count.
func seedPublicWindowRead(t *testing.T, ctx context.Context, pool *store.Pool, repo string) {
	t.Helper()
	seedWindowRepositoryRow(t, ctx, pool, repo, new(false))
}

// declaredKeyReplay has the shape of the pull request INFRA-6481's repro names, with placeholder
// keys, repository and text: the title ends with the one key of its issue, the branch names that
// key, the body names another issue of the same project once, in prose, and the commits name the
// pull request's issue with no `Dispatch:` trailer.
func declaredKeyReplay(issues declaredKeyIssues) firstSourcePull {
	return firstSourcePull{
		title:  "widgets: give the build nodes public addresses (" + issues.declared + ")",
		branch: "fix/" + issues.declared + "-public-addresses",
		body: "## Summary\n\nGive the build nodes public addresses, so a build reaches the cache without the gateway.\n\n" +
			"## Scope\n\nThe runner nodes keep their private addresses (the recorded " + issues.mentioned + " scope keeps them private).\n\n" +
			"## Tests\n\n- the plan shows two changes and no replacement\n",
		commits: []string{
			"widgets: give the build nodes public addresses (" + issues.declared + ")",
			"widgets: name the address pool (" + issues.declared + ")",
			"Address review on " + issues.declared,
		},
	}
}

// wantDeclaredKeyEachWay checks that the head row's refresh, one stored pull request's judgement
// and the stored rows' batch all credit tc's pull request as tc wants, that the refresh reads its
// commits only where tc says, and that only the credited issue's head set holds it.
func wantDeclaredKeyEachWay(t *testing.T, ctx context.Context, pool *store.Pool, issues declaredKeyIssues, tc firstSourceCase) {
	t.Helper()
	if len(tc.pull.commits) == 0 {
		// A pull request has a commit: an empty list names no last commit, so the head read is not complete.
		tc.pull.commits = []string{"Do the work"}
	}
	picks := attributeEachWay(t, ctx, pool, tc.number, tc.pull)
	want := firstSourcePick{key: tc.want, source: tc.from}
	if picks.head != want {
		t.Errorf("head row: #%d is credited to %q from %q, want %q from %q", tc.number, picks.head.key, picks.head.source, want.key, want.source)
	}
	if picks.stored != want {
		t.Errorf("one stored pull request: #%d is credited to %q from %q, want %q from %q", tc.number, picks.stored.key, picks.stored.source, want.key, want.source)
	}
	if picks.batch != tc.want {
		t.Errorf("the stored rows' batch: #%d is credited to %q, want %q", tc.number, picks.batch, tc.want)
	}
	if reads := picks.commitReads > 0; reads != tc.readsCommits {
		t.Errorf("the refresh read #%d's commits %d times, want reads %v", tc.number, picks.commitReads, tc.readsCommits)
	}
	for _, issue := range []string{issues.declared, issues.mentioned, issues.unidentified, issues.foreign} {
		if holds, credited := headSetHolds(t, ctx, pool, issue, tc.number), issue == tc.want; holds != credited {
			t.Errorf("%s's head set holds #%d: %v, want %v, since #%d is credited to %q", issue, tc.number, holds, credited, tc.number, tc.want)
		}
	}
	// A caller of ResolvedCandidates holds a candidate whose issue resolves to the pull request's
	// repository, or one its project holds for a branch, a title or a link (ProjectHeld).
	pull := PullRequestKey{Repo: gadgetsRepo, Number: tc.number}
	resolved, err := NewAttributor().ResolvedCandidates(ctx, pool, []PullRequestKey{pull})
	if err != nil {
		t.Fatalf("resolve the stored candidates of #%d: %v", tc.number, err)
	}
	resolvedIssue := ""
	for _, candidate := range resolved[pull] {
		if !candidate.TooDeep && (candidate.OwnedHere || candidate.ProjectHeld) {
			resolvedIssue = candidate.Key
			break
		}
	}
	if resolvedIssue != tc.want {
		t.Errorf("the stored candidates of #%d credit %q, want %q", tc.number, resolvedIssue, tc.want)
	}
}

// INFRA-6481 R1: a key the head branch or the title names, as its one key, is the pull request's
// issue wherever its issue resolves within its project, and a key only the body names never
// overrides it. Under rule 20 a pull request of acme/gadgets whose title and branch named WORK-4651,
// an issue that resolves to its project's default acme/tools, was credited to WORK-302, which its
// body named once. A key of a project that names no repository of the pull request still answers
// as a key that names no issue (rule 16).
func TestABranchOrTitleKeyWinsOverABodyKeyAcrossItsProjectsRepositories(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedDeclaredKeyIssues(t, ctx, pool)
	declared, mentioned, foreign := issues.declared, issues.mentioned, issues.foreign
	bodyMention := "Keeps the " + mentioned + " scope."

	for _, tc := range []firstSourceCase{
		{
			name:   "the title's one key wins over the body's key",
			number: 601,
			pull:   firstSourcePull{title: "Give the build nodes public addresses (" + declared + ")", body: bodyMention, branch: "topic"},
			want:   declared, from: sourceTitleBody,
		},
		{
			name:   "the branch's key wins over the body's key",
			number: 602,
			pull:   firstSourcePull{title: "Give the build nodes public addresses", body: bodyMention, branch: "fix/" + strings.ToLower(declared) + "-addresses"},
			want:   declared, from: sourceBranch,
		},
		{
			name:   "the repro's shape: title and branch name the issue, the body another of its project once",
			number: 603,
			pull:   declaredKeyReplay(issues),
			want:   declared, from: sourceBranch,
		},
		{
			name:   "a body key with no title or branch key keeps its credit",
			number: 604,
			pull:   firstSourcePull{title: "Give the build nodes public addresses", body: bodyMention, branch: "topic"},
			want:   mentioned, from: sourceTitleBody, readsCommits: true,
		},
		{
			name:   "a body key of an issue of another repository of the project credits nobody",
			number: 605,
			pull:   firstSourcePull{title: "Give the build nodes public addresses", body: "Follows " + declared + ".", branch: "topic"},
			want:   "", from: sourceNone, readsCommits: true,
		},
		{
			name:   "a title and branch key of another project's issue is passed over, so the body's key decides",
			number: 606,
			pull:   firstSourcePull{title: "Give the build nodes public addresses (" + foreign + ")", body: bodyMention, branch: "fix/" + strings.ToLower(foreign) + "-addresses"},
			want:   mentioned, from: sourceTitleBody, readsCommits: true,
		},
		{
			name:   "control: a title and branch key that names no issue answers as another project's issue does",
			number: 607,
			pull:   firstSourcePull{title: "Give the build nodes public addresses (HEAD-9999)", body: bodyMention, branch: "fix/head-9999-addresses"},
			want:   mentioned, from: sourceTitleBody, readsCommits: true,
		},
		{
			name:   "the title's one key wins over the body's trailer",
			number: 608,
			pull:   firstSourcePull{title: "Give the build nodes public addresses (" + declared + ")", body: "Dispatch: " + mentioned, branch: "topic"},
			want:   declared, from: sourceTitleBody,
		},
		{
			name:   "a body trailer of an issue of another repository of the project credits nobody, and no body mention wins",
			number: 609,
			pull:   firstSourcePull{title: "Give the build nodes public addresses", body: "Dispatch: " + declared + "\n\n" + bodyMention, branch: "topic"},
			want:   "", from: sourceNone,
		},
		{
			name:   "a commit trailer of an issue of another repository of the project credits nobody, and no body mention wins",
			number: 610,
			pull: firstSourcePull{title: "Give the build nodes public addresses", body: bodyMention, branch: "topic",
				commits: []string{"Do the work\n\nDispatch: " + declared}},
			want: "", from: sourceNone, readsCommits: true,
		},
		{
			name:   "an issue of another repository of the project links the pull request, above the body's key",
			number: 611,
			pull:   firstSourcePull{title: "Give the build nodes public addresses", body: bodyMention, branch: "topic", linkedBy: declared},
			want:   declared, from: sourceExternalLink,
		},
		{
			name:   "a title naming two keys of the project has no one key, so the key its repository holds wins as before",
			number: 612,
			pull:   firstSourcePull{title: "Follow " + declared + " and " + mentioned, branch: "topic"},
			want:   mentioned, from: sourceTitleBody,
		},
		{
			name:   "a branch naming two keys of the project's other repositories does not override the title's one key",
			number: 613,
			pull: firstSourcePull{title: "Give the build nodes public addresses (" + mentioned + ")",
				branch: "fix/" + strings.ToLower(declared) + "-" + strings.ToLower(issues.unidentified) + "-addresses"},
			want: mentioned, from: sourceTitleBody,
		},
		{
			name:   "a branch's second key that names no issue leaves its one key, as a key of another project's issue does",
			number: 614,
			pull: firstSourcePull{title: "Give the build nodes public addresses", body: bodyMention,
				branch: "fix/" + strings.ToLower(declared) + "-head-9999-addresses"},
			want: declared, from: sourceBranch,
		},
		{
			name:   "a branch's second key of another project's issue leaves its one key, as a key that names no issue does",
			number: 615,
			pull: firstSourcePull{title: "Give the build nodes public addresses", body: bodyMention,
				branch: "fix/" + strings.ToLower(declared) + "-" + strings.ToLower(foreign) + "-addresses"},
			want: declared, from: sourceBranch,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Not parallel: the rows share the test's one database, and the batch judges every stored row.
			wantDeclaredKeyEachWay(t, ctx, pool, issues, tc)
		})
	}
}

// A head row a rule before 22 credited to a body's key, where the branch and the title name another
// issue of the same project, is offered to the reconcile again (ListStalePullRequestHeads' rule arm)
// and its refresh moves it to the branch's issue, with the move's event on both issues: the path
// by which INFRA-6481's repro moves once this rule is deployed.
func TestARowARuleBeforeCreditedToABodyKeyMovesToItsBranchKeyWhenRejudged(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedDeclaredKeyIssues(t, ctx, pool)
	const number, ruleBefore = 620, 20
	pull := declaredKeyReplay(issues)
	pull.merged = true
	fake := newFakeGitHub(t)
	commitReads := serveFirstSourcePull(t, fake, number, &pull)
	client := fake.newTestClient()
	broker := events.NewBroker()

	read := time.Now().Add(-time.Hour)
	if err := UpsertPullRequestHead(ctx, pool, broker, PullRequestHead{
		Repo: gadgetsRepo, Number: number, HeadSHA: firstSourceHead(number), HeadRef: pull.branch, BaseRef: "main",
		State: "merged", MergeCommitSHA: firstSourceMerge(number), MergedAt: &firstSourceMerged,
		IssueKey: &issues.mentioned, AttributionSource: string(sourceTitleBody), AttributionComplete: true,
		AttributionReason: issues.mentioned + " mentioned in the title or the body",
		Title:             pull.title, URL: firstSourceURL(number), CheckedAt: &read,
	}); err != nil {
		t.Fatalf("store the row rule %d left: %v", ruleBefore, err)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set attribution_rule = $2 where repo = $3 and number = $1`,
		number, ruleBefore, gadgetsRepo); err != nil {
		t.Fatalf("stamp the row with rule %d: %v", ruleBefore, err)
	}
	offered := func() bool {
		t.Helper()
		stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
		if err != nil {
			t.Fatalf("list the stale heads: %v", err)
		}
		for _, head := range stale {
			if head.Repo == gadgetsRepo && head.Number == number {
				return true
			}
		}
		return false
	}
	if !offered() {
		t.Fatalf("#%d under rule %d is not offered, want the rule arm to offer it to rule %d", number, ruleBefore, AttributionRuleVersion)
	}
	if !headSetHolds(t, ctx, pool, issues.mentioned, number) || headSetHolds(t, ctx, pool, issues.declared, number) {
		t.Fatalf("before the rejudge %s's head set should hold #%d and %s's should not", issues.mentioned, number, issues.declared)
	}

	if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, broker, nil, gadgetsRepo, number, time.Now()); err != nil {
		t.Fatalf("refresh #%d: %v", number, err)
	}
	head := readHead(t, ctx, pool, gadgetsRepo, number)
	if creditedTo(head.IssueKey) != issues.declared || head.AttributionSource != string(sourceBranch) || head.attributionRule != AttributionRuleVersion {
		t.Fatalf("after the rejudge #%d is credited to %q from %q under rule %d, want %s from %q under rule %d",
			number, creditedTo(head.IssueKey), head.AttributionSource, head.attributionRule, issues.declared, sourceBranch, AttributionRuleVersion)
	}
	if got := commitReads.Load(); got != 0 {
		t.Errorf("the rejudge read #%d's commits %d times, want none: the branch names its issue", number, got)
	}
	if offered() {
		t.Errorf("#%d is offered again after its rejudge, want its offer ended", number)
	}
	if headSetHolds(t, ctx, pool, issues.mentioned, number) || !headSetHolds(t, ctx, pool, issues.declared, number) {
		t.Errorf("after the rejudge %s's head set should hold #%d and %s's should not", issues.declared, number, issues.mentioned)
	}
	left := attributionEvents(t, ctx, pool, issues.mentioned)
	reached := attributionEvents(t, ctx, pool, issues.declared)
	if len(left) == 0 || len(reached) != 1 {
		t.Fatalf("%s carries %d attribution events and %s %d, want the move on both", issues.mentioned, len(left), issues.declared, len(reached))
	}
	for _, event := range []attributionEvent{left[len(left)-1], reached[0]} {
		if event.Payload.From == nil || *event.Payload.From != issues.mentioned || event.Payload.To == nil || *event.Payload.To != issues.declared ||
			event.Payload.Source != string(sourceBranch) || event.Payload.Reason == "" {
			t.Errorf("the move's event = %+v, want it from %s to %s by the branch, with a reason", event.Payload, issues.mentioned, issues.declared)
		}
	}
}

// storeMergedDeclaredHead stores number as a merged head row read an hour ago, with GitHub's ids,
// credited to issue from the title or the body, as a rule before this one left it.
func storeMergedDeclaredHead(t *testing.T, ctx context.Context, pool *store.Pool, number int, pull firstSourcePull, issue string) {
	t.Helper()
	read := time.Now().Add(-time.Hour)
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: gadgetsRepo, Number: number, HeadSHA: firstSourceHead(number), HeadRef: pull.branch, BaseRef: "main",
		PullRepositoryID: testRepositoryID(gadgetsRepo), PullRequestID: testPullRequestID(gadgetsRepo, number),
		State: "merged", MergeCommitSHA: firstSourceMerge(number), MergedAt: &firstSourceMerged,
		IssueKey: &issue, AttributionSource: string(sourceTitleBody), AttributionComplete: true,
		AttributionReason: issue + " mentioned in the title or the body",
		Title:             pull.title, URL: firstSourceURL(number), CheckedAt: &read,
	}); err != nil {
		t.Fatalf("store #%d as a merged head row credited to %s: %v", number, issue, err)
	}
}

func storedDeliveryIssue(t *testing.T, ctx context.Context, pool *store.Pool, number int) string {
	t.Helper()
	var issue *string
	if err := pool.QueryRow(ctx, `select issue_key from delivery_pull_requests where repo = $1 and number = $2`, gadgetsRepo, number).Scan(&issue); err != nil {
		t.Fatalf("read the stored pull request #%d: %v", number, err)
	}
	return creditedTo(issue)
}

// The stored rows' batch moves a merged head row by its own verdict from the inputs the delivery
// row stores (writeMoveHead), with no head read before it, so the batch's own judgement must hold
// the branch's key by its project; it cannot copy a head read that already moved the row.
func TestTheStoredBatchMovesAMergedRowToItsBranchKeyWithNoHeadRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedDeclaredKeyIssues(t, ctx, pool)
	const number = 640
	pull := declaredKeyReplay(issues)
	pull.merged = true
	storeMergedDeclaredHead(t, ctx, pool, number, pull, issues.mentioned)
	storeFirstSourceDelivery(t, ctx, pool, number, pull, &issues.mentioned)

	if _, err := NewAttributor().AttributePullRequests(ctx, pool, events.NewBroker(), AttributionResolveBatch); err != nil {
		t.Fatalf("attribute the stored rows: %v", err)
	}
	if head := readHead(t, ctx, pool, gadgetsRepo, number); creditedTo(head.IssueKey) != issues.declared {
		t.Errorf("after the batch the head row of #%d is credited to %q, want %s", number, creditedTo(head.IssueKey), issues.declared)
	}
	if got := storedDeliveryIssue(t, ctx, pool, number); got != issues.declared {
		t.Errorf("after the batch the stored pull request #%d is credited to %q, want %s", number, got, issues.declared)
	}
	if reached := attributionEvents(t, ctx, pool, issues.declared); len(reached) != 1 ||
		reached[0].Payload.From == nil || *reached[0].Payload.From != issues.mentioned {
		t.Errorf("%s carries the attribution events %+v, want one move from %s", issues.declared, reached, issues.mentioned)
	}
}

// A pull request keeps the issue it is credited to while a GitHub id that would hold that issue is
// unknown (AttributionRuleVersion). Where the issue's project records the pull request's repository
// id, the only id still unknown is that of the issue's own repository, which holds the issue for a
// trailer or a mention alone. So a branch or a title that names another held issue moves the pull
// request, whether or not a mention still names the stored issue; with no such branch or title, an
// issue a mention names is kept and one no mention names is not. A private project's issue is not
// kept on a repository whose public merge window check would hide it, where the verdict passes over
// its key: the check would otherwise differ from the check of a key that names no issue. That holds
// once the project names the repository no more as well, where the project records the id no more
// and the keep is the one for an issue whose project holds nothing there.
func TestAnIssueItsProjectHoldsIsKeptOnlyWhileNoBranchOrTitleNamesAnother(t *testing.T) {
	t.Parallel()
	public := false
	type keepCase struct {
		name        string
		number      int
		title, body string
		publicCheck bool
		namesNoMore bool
		want        func(issues declaredKeyIssues) string
		rule        int
	}
	toMentioned := func(i declaredKeyIssues) string { return i.mentioned }
	toGadgets := func(declaredKeyIssues) string { return "GDGT-1" }
	// WORK names acme/gadgets through mentioned alone; GDGT, a public project, names it as its default.
	namesNoMore := func(t *testing.T, ctx context.Context, pool *store.Pool, issues declaredKeyIssues) {
		t.Helper()
		if _, err := pool.Exec(ctx, `update issues set repo = 'acme/tools' where key = $1`, issues.mentioned); err != nil {
			t.Fatalf("move %s to acme/tools: %v", issues.mentioned, err)
		}
	}
	for _, tc := range []keepCase{
		{name: "the title moves to another issue", number: 630, title: "Do the work (WORK-302)",
			want: toMentioned, rule: AttributionRuleVersion},
		{name: "the title moves to another issue while the body still mentions the issue", number: 633,
			title: "Do the work (WORK-302)", body: "Follows WORK-9.", want: toMentioned, rule: AttributionRuleVersion},
		{name: "control: the title names no issue and the body still mentions the issue", number: 631, title: "Do the work", body: "Follows WORK-9.",
			want: func(i declaredKeyIssues) string { return i.unidentified }, rule: attributionRuleUnidentified},
		{name: "a private project's issue once a public merge window check shows the pull request", number: 635,
			title: "Do the work (WORK-9)", body: "Keeps the WORK-302 scope, as before.", publicCheck: true, want: toMentioned, rule: AttributionRuleVersion},
		{name: "a private project's issue once a public merge window check shows the pull request and the project names the repository no more", number: 636,
			title: "Do the work (WORK-9)", body: "Keeps the GDGT-1 scope.", publicCheck: true, namesNoMore: true, want: toGadgets, rule: AttributionRuleVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issues := seedDeclaredKeyIssues(t, ctx, pool)
			pull := firstSourcePull{title: "Do the work (" + issues.unidentified + ")", branch: "topic", commits: []string{"Do the work"}}
			if tc.publicCheck {
				setWorkVisibility(t, ctx, pool, "private")
				pull.body = "Keeps the " + issues.mentioned + " scope."
			}
			if tc.namesNoMore {
				pull.body = "Keeps the " + seedGadgetsIssue(t, ctx, pool, 1) + " scope."
			}
			fake := newFakeGitHub(t)
			serveFirstSourcePull(t, fake, tc.number, &pull)
			client := fake.newTestClient()
			refresh := func() storedHead {
				t.Helper()
				if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, gadgetsRepo, tc.number, time.Now()); err != nil {
					t.Fatalf("refresh #%d: %v", tc.number, err)
				}
				return readHead(t, ctx, pool, gadgetsRepo, tc.number)
			}
			if head := refresh(); creditedTo(head.IssueKey) != issues.unidentified || head.attributionRule != AttributionRuleVersion {
				t.Fatalf("#%d whose title names %s is credited to %q under rule %d, want %s under rule %d: its project holds it",
					tc.number, issues.unidentified, creditedTo(head.IssueKey), head.attributionRule, issues.unidentified, AttributionRuleVersion)
			}
			if tc.publicCheck {
				seedWindowRepositoryRow(t, ctx, pool, gadgetsRepo, &public)
			}
			if tc.namesNoMore {
				namesNoMore(t, ctx, pool, issues)
			}
			pull.title, pull.body = tc.title, tc.body
			if head, want := refresh(), tc.want(issues); creditedTo(head.IssueKey) != want || head.attributionRule != tc.rule {
				t.Errorf("after its edit #%d is credited to %q under rule %d, want %q under rule %d",
					tc.number, creditedTo(head.IssueKey), head.attributionRule, want, tc.rule)
			}
		})
	}
	for _, tc := range []struct {
		name        string
		number      int
		title, body string
		publicCheck bool
		namesNoMore bool
		want        func(issues declaredKeyIssues) string
	}{
		{name: "the stored rows' batch: the title names another issue", number: 632, title: "Do the work (WORK-302)", want: toMentioned},
		{name: "the stored rows' batch: the title names another issue and the body the stored one", number: 634,
			title: "Do the work (WORK-302)", body: "Follows WORK-9.", want: toMentioned},
		{name: "the stored rows' batch: a private project's issue where a public check shows the pull request", number: 637,
			title: "Do the work (WORK-9)", body: "Keeps the WORK-302 scope.", publicCheck: true, want: toMentioned},
		{name: "the stored rows' batch: a private project's issue where a public check shows the pull request and the project names the repository no more",
			number: 638, title: "Do the work (WORK-9)", body: "Keeps the GDGT-1 scope.", publicCheck: true, namesNoMore: true, want: toGadgets},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issues := seedDeclaredKeyIssues(t, ctx, pool)
			if tc.publicCheck {
				setWorkVisibility(t, ctx, pool, "private")
				seedWindowRepositoryRow(t, ctx, pool, gadgetsRepo, &public)
			}
			if tc.namesNoMore {
				seedGadgetsIssue(t, ctx, pool, 1)
				namesNoMore(t, ctx, pool, issues)
			}
			pull := firstSourcePull{title: tc.title, body: tc.body, branch: "topic", commits: []string{"Do the work"}, merged: true}
			storeMergedDeclaredHead(t, ctx, pool, tc.number, pull, issues.unidentified)
			storeFirstSourceDelivery(t, ctx, pool, tc.number, pull, &issues.unidentified)
			if _, err := NewAttributor().AttributePullRequests(ctx, pool, nil, AttributionResolveBatch); err != nil {
				t.Fatalf("attribute the stored rows: %v", err)
			}
			want := tc.want(issues)
			if head := readHead(t, ctx, pool, gadgetsRepo, tc.number); creditedTo(head.IssueKey) != want {
				t.Errorf("after the batch the head row of #%d is credited to %q, want %s", tc.number, creditedTo(head.IssueKey), want)
			}
			if got := storedDeliveryIssue(t, ctx, pool, tc.number); got != want {
				t.Errorf("after the batch the stored pull request #%d is credited to %q, want %s", tc.number, got, want)
			}
		})
	}
}

// INFRA-6481's no-move check: once the replay, merged, is credited to the issue its branch and
// title name, a pass over the stored rows, a second read and a second pass with the same inputs
// record no move, though the body names two other issues of the project and a commit names one of
// them. The pull request is merged because the stored rows' pass moves a merged row alone, and the
// first pass runs before the second read, so a pass that would move the row is not covered by a
// read that moves it back.
func TestTheReplayIsCreditedOnceAndASecondJudgementMovesNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedDeclaredKeyIssues(t, ctx, pool)
	const number = 670
	pull := declaredKeyReplay(issues)
	pull.body += "\nIt also follows " + issues.unidentified + ".\n"
	pull.commits = append(pull.commits, "Keep the "+issues.mentioned+" scope")
	pull.merged = true
	fake := newFakeGitHub(t)
	serveFirstSourcePull(t, fake, number, &pull)
	client, broker := fake.newTestClient(), events.NewBroker()
	moves := func() map[string]int {
		counts := map[string]int{}
		for _, issue := range []string{issues.declared, issues.mentioned, issues.unidentified, issues.foreign} {
			counts[issue] = len(attributionEvents(t, ctx, pool, issue))
		}
		return counts
	}
	var first map[string]int
	want := func(step string) {
		t.Helper()
		if head := readHead(t, ctx, pool, gadgetsRepo, number); creditedTo(head.IssueKey) != issues.declared || head.State != "merged" {
			t.Fatalf("after %s the head row of #%d is %s and credited to %q, want merged and %s", step, number, head.State, creditedTo(head.IssueKey), issues.declared)
		}
		if got := storedDeliveryIssue(t, ctx, pool, number); got != issues.declared {
			t.Fatalf("after %s the stored pull request #%d is credited to %q, want %s", step, number, got, issues.declared)
		}
		if first == nil {
			if first = moves(); first[issues.declared] != 1 || first[issues.mentioned]+first[issues.unidentified]+first[issues.foreign] != 0 {
				t.Fatalf("after %s the issues carry %v attribution events, want one on %s alone", step, first, issues.declared)
			}
			return
		}
		if again := moves(); !sameCounts(again, first) {
			t.Fatalf("after %s the issues carry %v attribution events, want %v: no move", step, again, first)
		}
	}
	read := func(step string) {
		t.Helper()
		if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, broker, nil, gadgetsRepo, number, time.Now()); err != nil {
			t.Fatalf("%s: refresh #%d: %v", step, number, err)
		}
		want(step)
	}
	pass := func(step string) {
		t.Helper()
		if _, err := NewAttributor().AttributePullRequests(ctx, pool, broker, AttributionResolveBatch); err != nil {
			t.Fatalf("%s: attribute the stored rows: %v", step, err)
		}
		want(step)
	}
	if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, broker, nil, gadgetsRepo, number, time.Now()); err != nil {
		t.Fatalf("the first read: refresh #%d: %v", number, err)
	}
	storeFirstSourceDelivery(t, ctx, pool, number, pull, &issues.declared)
	want("the first read")
	pass("the first pass over the stored rows")
	read("the second read")
	pass("the second pass over the stored rows")
}

// GitHub shows a public merge window repository's check to anyone, and the check prints the same
// words for an issue of a private project as for no issue (rule 16). A key of an issue of another
// repository of a private project therefore gets no project hold where such a check shows its pull
// request: a merge window repository that no read found private. There it answers as a key that
// names no issue, so the body's key decides both pull requests with the same words. Elsewhere, and
// for a public project's issue, the title's key wins.
func TestAPrivateProjectsKeyGetsNoProjectHoldWhereAPublicCheckShowsIt(t *testing.T) {
	t.Parallel()
	public, private := false, true
	for _, tc := range []struct {
		name       string
		visibility string
		window     bool
		private    *bool
		held       bool
	}{
		{name: "a private project, a public merge window repository", visibility: "private", window: true, private: &public},
		{name: "a private project, a merge window repository no read found private", visibility: "private", window: true},
		{name: "a private project, a private merge window repository", visibility: "private", window: true, private: &private, held: true},
		{name: "a private project, a repository outside the merge window", visibility: "private", held: true},
		{name: "a public project, a public merge window repository", visibility: "public", window: true, private: &public, held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issues := seedDeclaredKeyIssues(t, ctx, pool)
			setWorkVisibility(t, ctx, pool, tc.visibility)
			if tc.window {
				seedWindowRepositoryRow(t, ctx, pool, "Acme/Gadgets", tc.private)
			}
			body := "Keeps the " + issues.mentioned + " scope."
			named := firstSourceCase{number: 650, pull: firstSourcePull{title: "Give the build nodes public addresses (" + issues.declared + ")", body: body, branch: "topic"},
				want: issues.mentioned, from: sourceTitleBody, readsCommits: true}
			if tc.held {
				named.want, named.from, named.readsCommits = issues.declared, sourceTitleBody, false
			}
			wantDeclaredKeyEachWay(t, ctx, pool, issues, named)
			none := firstSourceCase{number: 651, pull: firstSourcePull{title: "Give the build nodes public addresses (WORK-9999)", body: body, branch: "topic"},
				want: issues.mentioned, from: sourceTitleBody, readsCommits: true}
			wantDeclaredKeyEachWay(t, ctx, pool, issues, none)
			if tc.held {
				return
			}
			// The credit's event carries the reason a reader of the credited issue sees: it must
			// not tell that the title's key names an issue.
			namedReason := creditReason(t, ctx, pool, 652, named.pull, issues.mentioned)
			if noneReason := creditReason(t, ctx, pool, 653, none.pull, issues.mentioned); namedReason != noneReason {
				t.Errorf("the credit of a pull request whose title names %s gives the reason %q, and of one whose title's key names no issue %q: want the same words",
					issues.declared, namedReason, noneReason)
			}
		})
	}
}

// creditReason reads number, a pull request no read stored, once with an event broker, and returns
// the reason of the attribution event its credit to issue records, "" where it records none.
func creditReason(t *testing.T, ctx context.Context, pool *store.Pool, number int, pull firstSourcePull, issue string) string {
	t.Helper()
	if len(pull.commits) == 0 {
		pull.commits = []string{"Do the work"}
	}
	fake := newFakeGitHub(t)
	serveFirstSourcePull(t, fake, number, &pull)
	if err := NewAttributor().RefreshPullRequestHead(ctx, pool, fake.newTestClient(), events.NewBroker(), nil, gadgetsRepo, number, time.Now()); err != nil {
		t.Fatalf("refresh #%d: %v", number, err)
	}
	found := attributionEvents(t, ctx, pool, issue)
	for i := len(found) - 1; i >= 0; i-- {
		if found[i].Payload.Number == number {
			return found[i].Payload.Reason
		}
	}
	t.Errorf("#%d's credit to %s recorded no attribution event", number, issue)
	return ""
}

// A project holds a pull request's repository id only while it names the repository it recorded
// the id for, as its default repository or as an issue's own (recordProjectRepositoryIDs). Once no
// issue of WORK names acme/gadgets, the id WORK recorded holds nothing, and a title's key of a WORK
// issue answers there as a key that names no issue does: it credits nobody, after a commit read.
func TestAProjectThatNamesTheRepositoryNoMoreHoldsNoKeyThere(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedDeclaredKeyIssues(t, ctx, pool)
	title := func(key string) string { return "Give the build nodes public addresses (" + key + ")" }
	wantDeclaredKeyEachWay(t, ctx, pool, issues, firstSourceCase{number: 660,
		pull: firstSourcePull{title: title(issues.declared), branch: "topic"}, want: issues.declared, from: sourceTitleBody})
	if _, err := pool.Exec(ctx, `update issues set repo = 'acme/tools' where key = $1`, issues.mentioned); err != nil {
		t.Fatalf("move %s to acme/tools: %v", issues.mentioned, err)
	}
	named := firstSourceCase{number: 661, pull: firstSourcePull{title: title(issues.declared), branch: "topic"}, from: sourceNone, readsCommits: true}
	wantDeclaredKeyEachWay(t, ctx, pool, issues, named)
	none := firstSourceCase{number: 662, pull: firstSourcePull{title: title("WORK-9999"), branch: "topic"}, from: sourceNone, readsCommits: true}
	wantDeclaredKeyEachWay(t, ctx, pool, issues, none)
}

// A public repository's merge window check shows anyone the words it gives a pull request's issue,
// and for an issue of a private project those of a key that names no issue (rule 16). A pull
// request of acme/widgets whose title names PRIV-1, an issue of another repository of the private
// project PRIV, is credited to it by PRIV's hold while no merge window read has recorded
// acme/widgets, and its head does not change after. #21, whose title's key names no issue, has the
// same body. The window's first complete read records acme/widgets as public and, in the same
// write, owes both pull requests a read, so the check takes the issue of each as not read: not as
// an issue of a private project for #20, whose words would differ from those #21 gets, and not as
// LINK-1 for #21 beside not read for #20. The reads the window owes judge both again: PRIV's hold
// refuses #20's title key there, so the body's LINK-1 decides both. The window's next read turns
// nothing, so it owes neither a read.
func TestTheFirstPublicCheckShowsNoCreditJudgedBeforeTheWindowReadTheRepository(t *testing.T) {
	t.Parallel()
	const named, none = 20, 21
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx, pool := t.Context(), r.pool
	seedLinkIssues(t, ctx, pool, 1)
	// PRIV names acme/widgets through PRIV-2 and records its id; PRIV-1 resolves to acme/tools.
	seedProjectRepository(t, ctx, pool, "PRIV", "Private", "acme/tools")
	seedProjectRepositoryID(t, ctx, pool, "PRIV", "acme/widgets", testRepositoryID("acme/widgets"))
	for _, issue := range []struct {
		key    string
		number int
		repo   *string
	}{{"PRIV-1", 1, nil}, {"PRIV-2", 2, new("acme/widgets")}} {
		if _, err := pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank, repo)
			values ($1, 'PRIV', $2, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1, $3)`,
			issue.key, issue.number, issue.repo); err != nil {
			t.Fatalf("seed issue %s: %v", issue.key, err)
		}
	}
	if _, err := pool.Exec(ctx, `update projects set visibility = 'private' where key = 'PRIV'`); err != nil {
		t.Fatalf("make PRIV private: %v", err)
	}
	for number, title := range map[int]string{named: "the work (PRIV-1)", none: "the work (PRIV-9999)"} {
		seedReadyPull(t, ctx, pool, number, "")
		pull := linkTestPull(number, title)
		pull["body"] = "Keeps the LINK-1 scope."
		fake.mu.Lock()
		fake.rest[number] = pull
		fake.pulls = append(fake.pulls, windowTestPull(number, "main"))
		fake.mu.Unlock()
		if err := NewAttributor().RefreshPullRequestHead(ctx, pool, r.github, nil, nil, "acme/widgets", number, time.Now()); err != nil {
			t.Fatalf("read #%d before any merge window read: %v", number, err)
		}
	}
	if got := headIssue(readHead(t, ctx, pool, "acme/widgets", named)); got != "PRIV-1, read" {
		t.Fatalf("setup: #%d before any merge window read = %s, want PRIV-1, read: PRIV holds its title's key", named, got)
	}
	if got := headIssue(readHead(t, ctx, pool, "acme/widgets", none)); got != "LINK-1, read" {
		t.Fatalf("setup: #%d before any merge window read = %s, want LINK-1, read: its title's key names no issue", none, got)
	}
	if windowRepositoryRead(t, ctx, pool, "acme/widgets") || linkReadOwed(t, ctx, pool, "acme/widgets", named) || linkReadOwed(t, ctx, pool, "acme/widgets", none) {
		t.Fatalf("setup: acme/widgets has a merge window read, or a pull request owes a read, before the window's first pass")
	}
	want := func(step, issue string, owed bool) {
		t.Helper()
		for _, number := range []int{named, none} {
			if got := linkReadOwed(t, ctx, pool, "acme/widgets", number); got != owed {
				t.Errorf("after %s #%d owes a read: %v, want %v", step, number, got, owed)
			}
			if got := windowRankBy(t, ctx, pool, windowAttributor(), number); got != issue {
				t.Errorf("after %s the check ranks #%d by %s, want %s", step, number, got, issue)
			}
		}
	}
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the window's first complete pass: %v", err)
	}
	if !windowRepositoryRead(t, ctx, pool, "acme/widgets") {
		t.Fatal("the window's first complete pass recorded no read of acme/widgets")
	}
	if got := headIssue(readHead(t, ctx, pool, "acme/widgets", named)); got != "PRIV-1, read" {
		t.Fatalf("after the first pass #%d = %s, want PRIV-1, read: its head did not change", named, got)
	}
	want("the first pass, which recorded acme/widgets as public", "not read", true)
	if err := r.Refresh(ctx); err != nil {
		t.Fatalf("the refresh after the first pass: %v", err)
	}
	for _, number := range []int{named, none} {
		if got := headIssue(readHead(t, ctx, pool, "acme/widgets", number)); got != "LINK-1, read" {
			t.Fatalf("after the read the window owed #%d = %s, want LINK-1, read: PRIV's hold refuses a title key where the check is public", number, got)
		}
	}
	want("the reads the window owed", "LINK-1", false)
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the window's second pass: %v", err)
	}
	want("the window's second pass, which turned nothing", "LINK-1", false)
}

// windowPullTitle is an acme/widgets pull request seedBodyKeyedWindowPulls stores, by its number
// and title.
type windowPullTitle struct {
	number int
	title  string
}

// seedBodyKeyedWindowPulls stores each of pulls as an open pull request of acme/widgets whose body
// names LINK-1, serves it from r's GitHub, and reads it once, as a read before any merge window
// read does.
func seedBodyKeyedWindowPulls(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, pulls []windowPullTitle) {
	t.Helper()
	ctx := t.Context()
	for _, p := range pulls {
		seedReadyPull(t, ctx, r.pool, p.number, "")
		pull := linkTestPull(p.number, p.title)
		pull["body"] = "Keeps the LINK-1 scope."
		fake.mu.Lock()
		fake.rest[p.number] = pull
		fake.pulls = append(fake.pulls, windowTestPull(p.number, "main"))
		fake.mu.Unlock()
		if err := NewAttributor().RefreshPullRequestHead(ctx, r.pool, r.github, nil, nil, "acme/widgets", p.number, time.Now()); err != nil {
			t.Fatalf("read #%d: %v", p.number, err)
		}
	}
}

// wantWindowRank checks whether acme/widgets#number owes the window a read, and what the check
// ranks it by (windowRankBy).
func wantWindowRank(t *testing.T, ctx context.Context, pool *store.Pool, step string, number int, rank string, owed bool) {
	t.Helper()
	if got := linkReadOwed(t, ctx, pool, "acme/widgets", number); got != owed {
		t.Errorf("after %s #%d owes a read: %v, want %v", step, number, got, owed)
	}
	if got := windowRankBy(t, ctx, pool, windowAttributor(), number); got != rank {
		t.Errorf("after %s the check ranks #%d by %s, want %s", step, number, got, rank)
	}
}

// A read that turns a repository's merge window check public or private owes every open pull
// request of it a read, whatever any project records (hiddenCreditReadsOwed). #30 and #31 are
// alike: neither title names a key, and the body of each names LINK-1, an issue of a public
// project, so both are credited to it. Whether or not the private project PRIV records
// acme/widgets' id, the window's first complete read records acme/widgets as public and owes both
// a read, so the check takes both as not read, and once the reads judge them again it ranks both
// by LINK-1. A turn that owed the reads only while a private project recorded an id of the
// repository ranked both by LINK-1 where PRIV records none and took both as not read where it
// does: anyone who reads the check could tell that a private project records the repository.
func TestATurnOfTheCheckOwesEveryPullRequestAReadWhateverAProjectRecords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		records bool
	}{
		{name: "a private project records the repository's id", records: true},
		{name: "no private project records the repository's id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx, pool := t.Context(), r.pool
			seedLinkIssues(t, ctx, pool, 1)
			if tc.records {
				seedProjectRepository(t, ctx, pool, "PRIV", "Private", "acme/tools")
				seedProjectRepositoryID(t, ctx, pool, "PRIV", "acme/widgets", testRepositoryID("acme/widgets"))
				if _, err := pool.Exec(ctx, `update projects set visibility = 'private' where key = 'PRIV'`); err != nil {
					t.Fatalf("make PRIV private: %v", err)
				}
			}
			pulls := []windowPullTitle{{30, "the work"}, {31, "the work"}}
			seedBodyKeyedWindowPulls(t, r, fake, pulls)
			for _, p := range pulls {
				if got := headIssue(readHead(t, ctx, pool, "acme/widgets", p.number)); got != "LINK-1, read" {
					t.Fatalf("setup: #%d before any merge window read = %s, want LINK-1, read: its body names LINK-1", p.number, got)
				}
			}
			if err := r.Pass(ctx); err != nil {
				t.Fatalf("the window's first complete pass: %v", err)
			}
			if !windowRepositoryRead(t, ctx, pool, "acme/widgets") {
				t.Fatal("the window's first complete pass recorded no read of acme/widgets")
			}
			for _, p := range pulls {
				wantWindowRank(t, ctx, pool, "the first pass, which recorded acme/widgets as public", p.number, "not read", true)
			}
			if err := r.Refresh(ctx); err != nil {
				t.Fatalf("the refresh after the first pass: %v", err)
			}
			for _, p := range pulls {
				wantWindowRank(t, ctx, pool, "the reads the window owed", p.number, "LINK-1", false)
			}
		})
	}
}

// A credit only a project's hold gave, judged while the project was public, is one a public merge
// window check would hide once the project turns private (hiddenCredit). From that moment the
// check takes the issue as not read (windowPullRequestsQuery), not as an issue of a private
// project, whose words differ from those it gives a key that names no issue. The repository's next
// read owes the pull request a read (hiddenCreditReadsOwed), and each later read of the repository
// gives that read a new generation, so a read that began before does not answer it. The owed read
// judges it again: PRIV's hold refuses the title's key where the check is public, so the body's
// LINK-1 decides it, as it decides #41, whose title's key names no issue. acme/widgets stays public
// throughout, so only the first read turns its check.
func TestAProjectTurnedPrivateShowsNoCreditItsHoldGaveBeforeAReadJudgesItAgain(t *testing.T) {
	t.Parallel()
	const named, none = 40, 41
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx, pool := t.Context(), r.pool
	seedLinkIssues(t, ctx, pool, 1)
	// PRIV names acme/widgets through PRIV-2 and records its id; PRIV-1 resolves to acme/tools.
	seedProjectRepository(t, ctx, pool, "PRIV", "Private", "acme/tools")
	seedProjectRepositoryID(t, ctx, pool, "PRIV", "acme/widgets", testRepositoryID("acme/widgets"))
	for _, issue := range []struct {
		key    string
		number int
		repo   *string
	}{{"PRIV-1", 1, nil}, {"PRIV-2", 2, new("acme/widgets")}} {
		if _, err := pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank, repo)
			values ($1, 'PRIV', $2, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1, $3)`,
			issue.key, issue.number, issue.repo); err != nil {
			t.Fatalf("seed issue %s: %v", issue.key, err)
		}
	}
	seedBodyKeyedWindowPulls(t, r, fake, []windowPullTitle{{named, "the work (PRIV-1)"}, {none, "the work (PRIV-9999)"}})
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the window's first complete pass: %v", err)
	}
	if err := r.Refresh(ctx); err != nil {
		t.Fatalf("the refresh after the first pass: %v", err)
	}
	wantWindowRank(t, ctx, pool, "the first pass and its reads, PRIV public", named, "PRIV-1", false)
	wantWindowRank(t, ctx, pool, "the first pass and its reads, PRIV public", none, "LINK-1", false)

	if _, err := pool.Exec(ctx, `update projects set visibility = 'private' where key = 'PRIV'`); err != nil {
		t.Fatalf("make PRIV private: %v", err)
	}
	wantWindowRank(t, ctx, pool, "PRIV turned private, before a read of acme/widgets", named, "not read", false)
	wantWindowRank(t, ctx, pool, "PRIV turned private, before a read of acme/widgets", none, "LINK-1", false)
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("the window's pass after PRIV turned private: %v", err)
	}
	wantWindowRank(t, ctx, pool, "the pass after PRIV turned private", named, "not read", true)
	wantWindowRank(t, ctx, pool, "the pass after PRIV turned private", none, "LINK-1", false)

	// A read of #40 that began before the next read of acme/widgets holds the generation the pass
	// gave, and judges #40 under whatever that read does not see.
	generation := func() int64 {
		t.Helper()
		var g int64
		if err := pool.QueryRow(ctx, `select generation from pull_request_link_reads where repo = 'acme/widgets' and number = $1`, named).Scan(&g); err != nil {
			t.Fatalf("read the generation of the read #%d owes: %v", named, err)
		}
		return g
	}
	began := generation()
	if _, err := pool.Exec(ctx, hiddenCreditReadsOwed, "acme/widgets", false, MergeWindowRefreshChannel, "dispatch_test_window"); err != nil {
		t.Fatalf("owe the reads the next read of acme/widgets owes: %v", err)
	}
	if now := generation(); now == began {
		t.Fatalf("the next read of acme/widgets, which turned nothing, left the read #%d owes at generation %d: a read that began before it answers it", named, began)
	}
	if err := r.answerLinkRead(ctx, windowLinkRead{repo: "acme/widgets", number: named, generation: began}, true); err != nil {
		t.Fatalf("answer the read that began before: %v", err)
	}
	wantWindowRank(t, ctx, pool, "the answer of a read that began before the next read of acme/widgets", named, "not read", true)

	if err := r.Refresh(ctx); err != nil {
		t.Fatalf("the refresh after PRIV turned private: %v", err)
	}
	if got := headIssue(readHead(t, ctx, pool, "acme/widgets", named)); got != "LINK-1, read" {
		t.Fatalf("after the read the window owed #%d = %s, want LINK-1, read: PRIV's hold refuses a title key where the check is public", named, got)
	}
	wantWindowRank(t, ctx, pool, "the read the window owed", named, "LINK-1", false)
	wantWindowRank(t, ctx, pool, "the read the window owed", none, "LINK-1", false)
}

// A pull request credited to an issue of its own repository (attributionHeld) keeps it when a later
// read names no GitHub id of the pull request's repository, as under rule 20, also for an issue of
// a private project where a public merge window check shows the pull request: the own repository's
// hold credits that issue whatever the check, and the stored head row still holds the id the
// credit was judged with. A credit only the project hold gave is not kept there, since that hold
// refuses the key where the check is public. The later read's title names no key and its body
// mentions the credited issue, so only the keep can decide (case 631 of the keep test). For the
// merged pull request the stored rows' pass, which reads the stored id, credits as the read does.
func TestAPrivateProjectsIssueItsOwnRepositoryHoldsIsKeptWhenAReadNamesNoRepositoryID(t *testing.T) {
	t.Parallel()
	public := false
	for _, tc := range []struct {
		name   string
		number int
		merged bool
		key    func(issues declaredKeyIssues) string
		kept   bool
	}{
		{name: "an open pull request, an issue of its own repository", number: 690,
			key: func(i declaredKeyIssues) string { return i.mentioned }, kept: true},
		{name: "a merged pull request, an issue of its own repository", number: 692, merged: true,
			key: func(i declaredKeyIssues) string { return i.mentioned }, kept: true},
		{name: "control: an open pull request, an issue only the project hold credited", number: 691,
			key: func(i declaredKeyIssues) string { return i.unidentified }},
		{name: "control: a merged pull request, an issue only the project hold credited", number: 693, merged: true,
			key: func(i declaredKeyIssues) string { return i.unidentified }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issues := seedDeclaredKeyIssues(t, ctx, pool)
			setWorkVisibility(t, ctx, pool, "private")
			key := tc.key(issues)
			pull := firstSourcePull{title: "Do the work (" + key + ")", branch: "topic", commits: []string{"Do the work"}, merged: tc.merged}
			fake := newFakeGitHub(t)
			serveFirstSourcePull(t, fake, tc.number, &pull)
			client := fake.newTestClient()
			refresh := func() storedHead {
				t.Helper()
				if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, gadgetsRepo, tc.number, time.Now()); err != nil {
					t.Fatalf("refresh #%d: %v", tc.number, err)
				}
				return readHead(t, ctx, pool, gadgetsRepo, tc.number)
			}
			if head := refresh(); creditedTo(head.IssueKey) != key || head.attributionRule != AttributionRuleVersion {
				t.Fatalf("setup: #%d, read with its repository's id before any merge window read, is credited to %q under rule %d, want %s under rule %d",
					tc.number, creditedTo(head.IssueKey), head.attributionRule, key, AttributionRuleVersion)
			}
			seedWindowRepositoryRow(t, ctx, pool, gadgetsRepo, &public)
			pull.title, pull.body, pull.noRepositoryID = "Do the work", "Follows "+key+".", true
			want, wantRule := "", ""
			if tc.kept {
				want, wantRule = key, " under rule 0, kept until the id is known"
			}
			head := refresh()
			var complete bool
			if err := pool.QueryRow(ctx, `select attribution_complete from pull_request_heads where repo = $1 and number = $2`,
				gadgetsRepo, tc.number).Scan(&complete); err != nil {
				t.Fatalf("read whether #%d is complete: %v", tc.number, err)
			}
			if creditedTo(head.IssueKey) != want || tc.kept && head.attributionRule != attributionRuleUnidentified {
				t.Fatalf("#%d, read with no id of its repository under a public check, is credited to %q under rule %d (source %q, complete %v, checked %v), want %q%s",
					tc.number, creditedTo(head.IssueKey), head.attributionRule, head.AttributionSource, complete, head.CheckedAt != nil, want, wantRule)
			}
			var stored int64
			if err := pool.QueryRow(ctx, `select coalesce(pull_repository_id, 0) from pull_request_heads where repo = $1 and number = $2`,
				gadgetsRepo, tc.number).Scan(&stored); err != nil || stored != testRepositoryID(gadgetsRepo) {
				t.Fatalf("setup: #%d stores pull_repository_id %d (%v), want %d: a read with no id keeps the stored one", tc.number, stored, err, testRepositoryID(gadgetsRepo))
			}
			if !tc.merged {
				return
			}
			var credited *string
			if want != "" {
				credited = &want
			}
			storeFirstSourceDelivery(t, ctx, pool, tc.number, pull, credited)
			if _, err := NewAttributor().AttributePullRequests(ctx, pool, nil, AttributionResolveBatch); err != nil {
				t.Fatalf("attribute the stored rows: %v", err)
			}
			if head := readHead(t, ctx, pool, gadgetsRepo, tc.number); creditedTo(head.IssueKey) != want {
				t.Errorf("after the batch the head row of #%d is credited to %q, want %q", tc.number, creditedTo(head.IssueKey), want)
			}
			if got := storedDeliveryIssue(t, ctx, pool, tc.number); got != want {
				t.Errorf("after the batch the stored pull request #%d is credited to %q, want %q", tc.number, got, want)
			}
		})
	}
}
