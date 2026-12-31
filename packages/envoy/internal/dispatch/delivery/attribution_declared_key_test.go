package delivery

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// declaredKeyIssues are two issues of the project WORK, whose default repository is acme/tools and
// which also names acme/gadgets, the repository every first-source pull request is in, and one
// issue of another project. declared names no repository of its own, so it resolves to its
// project's default, acme/tools, as most of a project's issues do. mentioned names acme/gadgets
// itself. foreign is DLVY's, a project that names no repository of acme/gadgets.
type declaredKeyIssues struct {
	declared, mentioned, foreign string
}

func seedDeclaredKeyIssues(t *testing.T, ctx context.Context, pool *store.Pool) declaredKeyIssues {
	t.Helper()
	seedProjectRepository(t, ctx, pool, "WORK", "Work", "acme/tools")
	// A project records the GitHub id of every repository it or one of its issues names
	// (recordProjectRepositoryIDs): mentioned names acme/gadgets.
	seedProjectRepositoryID(t, ctx, pool, "WORK", gadgetsRepo, testRepositoryID(gadgetsRepo))
	issues := declaredKeyIssues{declared: "WORK-4651", mentioned: "WORK-302", foreign: seedHeadIssue(t, ctx, pool, 47)}
	for _, issue := range []struct {
		key    string
		number int
		repo   *string
	}{{issues.declared, 4651, nil}, {issues.mentioned, 302, new(gadgetsRepo)}} {
		if _, err := pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, status, created_by, rank, repo)
			values ($1, 'WORK', $2, $1, 'todo', '{"kind":"system","id":"test"}'::jsonb, $1, $3)
		`, issue.key, issue.number, issue.repo); err != nil {
			t.Fatalf("seed issue %s: %v", issue.key, err)
		}
	}
	return issues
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
	for _, issue := range []string{issues.declared, issues.mentioned, issues.foreign} {
		if holds, credited := headSetHolds(t, ctx, pool, issue, tc.number), issue == tc.want; holds != credited {
			t.Errorf("%s's head set holds #%d: %v, want %v, since #%d is credited to %q", issue, tc.number, holds, credited, tc.number, tc.want)
		}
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
