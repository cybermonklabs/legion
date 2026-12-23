package delivery

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The attribution stops at the first of the five sources that names an issue of the pull
// request's repository, or, for a link, any issue (attribution.go): of that source's issues it
// takes the first that resolves to the pull request's repository, and where a link names none it
// credits nobody rather than an issue a later source names. A key that names no issue and a key of
// an issue of another repository both name nothing, so the walk goes on past either, and the
// commit messages are read wherever their trailers can outrank the sources already read.
//
// The pull requests here are in acme/gadgets: GDGT-<n> resolves there (seedGadgetsIssue) and
// HEAD-<n> to acme/widgets (seedHeadIssue).

// firstSourceIssues are the three issues the pull requests here name: other resolves to
// acme/widgets, and own and bystander to acme/gadgets, the pull requests' own repository.
type firstSourceIssues struct {
	other, own, bystander string
}

func seedFirstSourceIssues(t *testing.T, ctx context.Context, pool *store.Pool) firstSourceIssues {
	t.Helper()
	return firstSourceIssues{
		other:     seedHeadIssue(t, ctx, pool, 47),
		own:       seedGadgetsIssue(t, ctx, pool, 48),
		bystander: seedGadgetsIssue(t, ctx, pool, 647),
	}
}

// firstSourcePull is what one pull request says about itself: its title and body, its head
// branch, its commit messages in commit order, the issue whose external link is its URL, if any,
// whether it is merged (open where it is not), its updated_at (firstSourceUpdated where it is
// empty), the repository its head branch lives in (acme/gadgets, its own, where it is empty,
// and none where forkDeleted: GitHub names no repository for a deleted fork's head), and the
// repository GitHub names for its base (acme/gadgets where it is empty; another name is what
// GitHub answers after a rename or a transfer, which Dispatch's stored key does not follow).
// A merged one's merge time is firstSourceUpdated whatever its updated_at, so an edit after the
// merge moves its updated_at and not its merge time.
type firstSourcePull struct {
	title, body, branch string
	commits             []string
	linkedBy            string
	merged              bool
	updated             string
	headRepo            string
	baseRepo            string
	forkDeleted         bool
}

// headRepository is the repository pull's head branch lives in, "" for a deleted fork's.
func (pull firstSourcePull) headRepository() string {
	if pull.forkDeleted {
		return ""
	}
	return cmp.Or(pull.headRepo, "acme/gadgets")
}

// baseRepository is the repository GitHub names for pull's base.
func (pull firstSourcePull) baseRepository() string {
	return cmp.Or(pull.baseRepo, "acme/gadgets")
}

const firstSourceUpdated = "2026-11-28T12:57:00Z"

var firstSourceMerged = func() time.Time {
	at, err := time.Parse(time.RFC3339, firstSourceUpdated)
	if err != nil {
		panic(err)
	}
	return at
}()

// firstSourcePick is what one of the three places the pick is made concluded about a pull request:
// the issue ("" for nobody) and the source that named it.
type firstSourcePick struct {
	key    string
	source attributionSource
}

// creditedTo is the issue a stored row credits, "" for nobody.
func creditedTo(issue *string) string {
	if issue == nil {
		return ""
	}
	return *issue
}

func firstSourceHead(number int) string {
	return "402840284028402840284028402840284028" + strconv.Itoa(1000+number)
}

func firstSourceURL(number int) string {
	return "https://github.com/acme/gadgets/pull/" + strconv.Itoa(number)
}

func firstSourcePullJSON(number int, pull firstSourcePull) map[string]any {
	updated := cmp.Or(pull.updated, firstSourceUpdated)
	answer := map[string]any{
		"number": number, "title": pull.title, "body": pull.body, "html_url": firstSourceURL(number),
		"user": map[string]any{"login": "octocat"}, "state": "open", "merged": pull.merged, "updated_at": updated,
		"head": map[string]any{
			"ref": pull.branch, "sha": firstSourceHead(number),
			"repo": headRepositoryJSON(pull.headRepository()),
		},
		"base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": pull.baseRepository()}},
	}
	if pull.merged {
		answer["state"], answer["merged_at"] = "closed", firstSourceUpdated
	}
	return answer
}

// headRepositoryJSON is a pull request's head.repo as GitHub answers it: null for a deleted fork.
func headRepositoryJSON(repo string) any {
	if repo == "" {
		return nil
	}
	return map[string]any{"full_name": repo}
}

// firstSourceEnvelope is the payload the listener's normalizer makes of GitHub's `pull_request`
// webhook for action on pull request number of acme/gadgets as pull says it is (envelopePayload),
// so a body longer than the envelope's cap reaches the intake cut, as contracts cuts it.
func firstSourceEnvelope(t *testing.T, number int, action string, pull firstSourcePull) map[string]string {
	t.Helper()
	return envelopePayload(t, map[string]any{
		"action": action, "repository": map[string]any{"full_name": "acme/gadgets"},
		"pull_request": firstSourcePullJSON(number, pull),
	})
}

// firstSourceCommitsJSON is the commit messages of pull, pull request number, as GitHub writes the
// commit list of its pull request, each authored at firstSourceUpdated, the last at its head
// (firstSourceHead).
func firstSourceCommitsJSON(number int, pull firstSourcePull) []any {
	commits := []any{}
	for i, message := range pull.commits {
		sha := fmt.Sprintf("%032x%08x", number, i+1)
		if i == len(pull.commits)-1 {
			sha = firstSourceHead(number)
		}
		commits = append(commits, map[string]any{"sha": sha, "commit": map[string]any{
			"message": message, "author": map[string]any{"date": firstSourceUpdated},
		}})
	}
	return commits
}

// serveFirstSourcePull answers GitHub's two reads of pull request number in acme/gadgets, the pull
// request (firstSourcePullJSON) and its commits (firstSourceCommitsJSON), from pull as it stands
// at each read, and counts the commit reads.
func serveFirstSourcePull(t *testing.T, fake *fakeGitHub, number int, pull *firstSourcePull) *atomic.Int32 {
	t.Helper()
	return serveFirstSourcePullWith(t, fake, number, pull, nil)
}

// serveFirstSourcePullWith is serveFirstSourcePull with beforeCommits, which runs as each read of
// the commits arrives, before it is answered: it may change pull, which the answer is then made
// from, or answer the read itself and say so (true). A nil beforeCommits does neither.
func serveFirstSourcePullWith(t *testing.T, fake *fakeGitHub, number int, pull *firstSourcePull, beforeCommits func(w http.ResponseWriter) (answered bool)) *atomic.Int32 {
	t.Helper()
	path := "/repos/acme/gadgets/pulls/" + strconv.Itoa(number)
	fake.handle("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, firstSourcePullJSON(number, *pull))
	})
	var commitReads atomic.Int32
	fake.handle("GET "+path+"/commits", func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		if beforeCommits != nil && beforeCommits(w) {
			return
		}
		mustEncode(t, w, firstSourceCommitsJSON(number, *pull))
	})
	return &commitReads
}

// storeFirstSourceDelivery stores pull as the merged delivery row of pull request number of
// acme/gadgets, credited to issue (nil for nobody), with the attribution inputs, the head
// repository a read of GitHub stores for it (headRepositoryOf: the row's own key where GitHub
// names one repository for the head and the base, else the head's own name) and the session
// trailers a read of pull makes (attributionInputsFrom, sessionTrailers), as completePullRequest
// stores them: the one setup of a stored delivery row here, so an input a later change adds
// reaches every test that stores one.
func storeFirstSourceDelivery(t *testing.T, ctx context.Context, pool *store.Pool, number int, pull firstSourcePull, issue *string) {
	t.Helper()
	inputs := attributionInputsFrom(attributionFacts{
		Repo: "acme/gadgets", URL: firstSourceURL(number), Title: pull.title, Body: pull.body, HeadRef: pull.branch,
		CommitMessages: pull.commits,
	})
	headRepo := pull.headRepository()
	if strings.EqualFold(headRepo, pull.baseRepository()) {
		headRepo = "acme/gadgets"
	}
	inputs.HeadRepo = &headRepo
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/gadgets", Number: number, Title: pull.title, URL: firstSourceURL(number), Author: "octocat",
		CreatedAt: &firstSourceMerged, MergedAt: &firstSourceMerged, IssueKey: issue,
		Sessions: sessionTrailers(pull.commits), Attribution: &inputs,
	}); err != nil {
		t.Fatalf("store #%d as a merged delivery row: %v", number, err)
	}
}

// eraseFirstSourceTrailerKeys sets the two trailer columns of pull request number's delivery row
// to null, as a row stored before 20261128154633, or by the release before it, holds them.
func eraseFirstSourceTrailerKeys(t *testing.T, ctx context.Context, pool *store.Pool, number int) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		update delivery_pull_requests set attribution_body_trailer_keys = null, attribution_commit_trailer_keys = null
		where repo = 'acme/gadgets' and number = $1`, number); err != nil {
		t.Fatalf("store #%d as a row with no trailer keys: %v", number, err)
	}
}

// firstSourcePicks is what the three places the pick is made concluded about one pull request
// (attributeEachWay): the head row the reconcile's refresh writes, one stored pull request's pick,
// and the issue the stored rows' batch credits ("" for nobody), which stores no source; and how
// many times the refresh read the pull request's commits.
type firstSourcePicks struct {
	head, stored firstSourcePick
	batch        string
	commitReads  int32
}

// attributeEachWay runs pull, as pull request number of acme/gadgets, through each of the three
// places the pick is made, which must answer alike: the head row the reconcile's refresh writes
// (RefreshPullRequestHead, through headAttribution and attributeHead, the one path that reads the
// commit messages from GitHub, and only where it must), one stored pull request's pick
// (resolvedKey), and the stored rows' pick in SQL (AttributePullRequests).
func attributeEachWay(t *testing.T, ctx context.Context, pool *store.Pool, number int, pull firstSourcePull) firstSourcePicks {
	t.Helper()
	url := firstSourceURL(number)
	if pull.linkedBy != "" {
		if _, err := pool.Exec(ctx, `
			insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')
			on conflict do nothing`, pull.linkedBy, url); err != nil {
			t.Fatalf("link %s to %s: %v", pull.linkedBy, url, err)
		}
	}
	var picks firstSourcePicks

	fake := newFakeGitHub(t)
	commitReads := serveFirstSourcePull(t, fake, number, &pull)
	if err := NewAttributor().RefreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, nil, "acme/gadgets", number, time.Now()); err != nil {
		t.Fatalf("refresh #%d: %v", number, err)
	}
	head := readHead(t, ctx, pool, "acme/gadgets", number)
	picks.head = firstSourcePick{key: creditedTo(head.IssueKey), source: attributionSource(head.AttributionSource)}
	picks.commitReads = commitReads.Load()

	facts := attributionFacts{
		Repo: "acme/gadgets", URL: url, Title: pull.title, Body: pull.body, HeadRef: pull.branch,
		CommitMessages: pull.commits,
	}
	key, source := resolvedKey(t, ctx, pool, facts)
	picks.stored = firstSourcePick{key: key, source: source}

	storeFirstSourceDelivery(t, ctx, pool, number, pull, nil)
	if _, err := NewAttributor().AttributePullRequests(ctx, pool, nil, AttributionResolveBatch); err != nil {
		t.Fatalf("attribute the stored rows: %v", err)
	}
	var batch *string
	if err := pool.QueryRow(ctx, `select issue_key from delivery_pull_requests where repo = 'acme/gadgets' and number = $1`,
		number).Scan(&batch); err != nil {
		t.Fatalf("read the stored pull request #%d: %v", number, err)
	}
	picks.batch = creditedTo(batch)
	return picks
}

// headSetHolds reports whether issue's head set (HeadsAttributedTo, what the results read compares
// a before_merge check with) holds pull request number of acme/gadgets.
func headSetHolds(t *testing.T, ctx context.Context, pool *store.Pool, issue string, number int) bool {
	t.Helper()
	heads, err := NewAttributor().HeadsAttributedTo(ctx, pool, issue, HeadAnswers{})
	if err != nil {
		t.Fatalf("HeadsAttributedTo(%s): %v", issue, err)
	}
	for _, h := range heads {
		if h.Repo == "acme/gadgets" && h.Number == number {
			return true
		}
	}
	return false
}

// firstSourceCase is one pull request, as pull request number of acme/gadgets, and what each of
// the three places the pick is made must conclude about it: the issue ("" for nobody) and the
// source that named it, and whether the refresh reads the commit messages, which it does only
// where no source above them names an issue.
type firstSourceCase struct {
	name         string
	number       int
	pull         firstSourcePull
	want         string
	from         attributionSource
	readsCommits bool
}

// wantAttributedEachWay runs tc through the three places the pick is made (attributeEachWay) and
// fails where any of them credits another issue than tc.want, or names another source than tc.from
// (the batch stores no source), or where the refresh reads the commit messages when
// tc.readsCommits says it must not, or the other way round. It also fails where the head set of an
// issue of acme/gadgets (headSetHolds) holds the pull request though the issue is not credited, or
// lacks it though it is: that set is what a before_merge check of the issue is compared with. An
// issue of another repository is left out, since its head set also holds a pull request of
// acme/gadgets that it links (linkedPullRequestTerms).
func wantAttributedEachWay(t *testing.T, ctx context.Context, pool *store.Pool, issues firstSourceIssues, tc firstSourceCase) {
	t.Helper()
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
		t.Errorf("the refresh read #%d's commits %d times, want reads %v: they are read only where no source above them names an issue",
			tc.number, picks.commitReads, tc.readsCommits)
	}
	pull := PullRequestKey{Repo: "acme/gadgets", Number: tc.number}
	resolved, err := NewAttributor().ResolvedCandidates(ctx, pool, []PullRequestKey{pull})
	if err != nil {
		t.Fatalf("resolve bulk candidates: %v", err)
	}
	resolvedIssue := ""
	for _, candidate := range resolved[pull] {
		if !candidate.TooDeep && (candidate.OwnedHere || candidate.Owned == "" && candidate.Project == "GDGT") {
			resolvedIssue = candidate.Key
			break
		}
	}
	if resolvedIssue != tc.want {
		t.Errorf("bulk resolved candidates credit %q, want %q", resolvedIssue, tc.want)
	}
	for _, issue := range []string{issues.own, issues.bystander} {
		if holds, credited := headSetHolds(t, ctx, pool, issue, tc.number), issue == tc.want; holds != credited {
			t.Errorf("%s's head set holds #%d: %v, want %v, since #%d is credited to %q", issue, tc.number, holds, credited, tc.number, tc.want)
		}
	}
}

// TestAttributionStopsAtTheFirstSourceThatNamesAnIssue: each case the rule makes, through each of
// the three places the pick is made.
//
// Trailer rows hold that a Dispatch trailer is the pull request's own statement of its issue.
// Body trailers outrank commit trailers, and both outrank prose mentions, including quoted
// evidence in the body. A trailer stops the walk at any key it names, so a trailer of another
// repository's issue and a trailer of a key that names no issue both credit nobody, while a branch
// or a mention of either key names nothing and the walk goes on past it.
func TestAttributionStopsAtTheFirstSourceThatNamesAnIssue(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	other, own, bystander := issues.other, issues.own, issues.bystander

	for _, tc := range []firstSourceCase{
		{
			name:   "the first source names an issue of this repository, which wins",
			number: 301,
			pull: firstSourcePull{
				title: "feat: the work", body: "Dispatch: " + own, branch: "topic",
				commits: []string{"Keep the " + bystander + " rows", "Do the work\n\nDispatch: " + own},
			},
			want: own, from: sourceTitleBody,
		},
		{
			name:   "the first source names only an issue of another repository, so nobody is credited and the walk stops",
			number: 302,
			pull: firstSourcePull{
				title: "feat: the work", body: "Dispatch: " + other, branch: "topic",
				commits: []string{"Keep the " + bystander + " rows", "Do the work\n\nDispatch: " + other},
			},
			want: "", from: sourceNone,
		},
		{
			name:   "an issue of another repository links the pull request, above a title naming this repository's issue",
			number: 303,
			pull:   firstSourcePull{title: own + ": the work", branch: "topic", linkedBy: other},
			want:   "", from: sourceNone,
		},
		{
			name:   "the branch names an issue of another repository, so the walk goes on to the title's issue of this repository",
			number: 304,
			pull:   firstSourcePull{title: own + ": the work", branch: "legion/head-47", commits: []string{"the work"}},
			want:   own, from: sourceTitleBody, readsCommits: true,
		},
		{
			name:   "the first sources' keys name no issue, so the walk goes on to the commit messages",
			number: 305,
			pull: firstSourcePull{
				title: "Handle UTF-8 and SHA-256 for GDGT-9999", body: "See HEAD-9999.", branch: "legion/gdgt-9998",
				commits: []string{"wip", "Do the work\n\nDispatch: " + own},
			},
			want: own, from: sourceCommitMessage, readsCommits: true,
		},
		{
			name:   "the branch's key names no issue, so the walk goes on to the title",
			number: 306,
			pull: firstSourcePull{
				title: own + ": the work", branch: "legion/head-9999",
				commits: []string{"Keep the " + bystander + " rows"},
			},
			want: own, from: sourceTitleBody, readsCommits: true,
		},
		{
			name:   "one source names an issue of another repository and then one of this repository, which wins",
			number: 307,
			pull: firstSourcePull{
				title: other + ": the other repository's issue, and " + own + " (this one)", branch: "topic",
				commits: []string{"Keep the " + bystander + " rows"},
			},
			want: own, from: sourceTitleBody, readsCommits: true,
		},
		{
			name:   "no source names an issue",
			number: 308,
			pull: firstSourcePull{
				title: "chore: tidy", body: "No key here.", branch: "topic",
				commits: []string{"wip", "Tidy\n\nDispatch: NOPE-1"},
			},
			want: "", from: sourceNone, readsCommits: true,
		},
		{
			name:   "the body's trailer names an issue of another repository, its prose one of this repository",
			number: 401,
			pull: firstSourcePull{
				title: "feat: the work", body: "Dispatch: " + other + "\n\nKeeps the " + bystander + " rows.", branch: "topic",
			},
			want: "", from: sourceNone,
		},
		{
			name:   "the body's trailer names a key that names no issue, its prose one of this repository",
			number: 411,
			pull: firstSourcePull{
				title: "feat: the work", body: "Dispatch: GDGT-9999\n\nKeeps the " + bystander + " rows.", branch: "topic",
			},
			want: "", from: sourceNone,
		},
		{
			name:   "a merge commit's prose names an issue of this repository, the last commit's trailer the pull request's own",
			number: 407,
			pull: firstSourcePull{
				title: "feat: the work", branch: "topic",
				commits: []string{"Merge main\n\nKeep the " + bystander + " rows.", "Do the work\n\nDispatch: " + own},
			},
			want: own, from: sourceCommitMessage, readsCommits: true,
		},
		{
			name:   "a merge commit's prose names an issue of this repository, the last commit's trailer one of another repository",
			number: 408,
			pull: firstSourcePull{
				title: "feat: UTF-8", body: "See GDGT-9999.", branch: "topic",
				commits: []string{"Keep the " + bystander + " rows.", "Do the work\n\nDispatch: " + other},
			},
			want: "", from: sourceNone, readsCommits: true,
		},
		{
			name:   "a merge commit's prose names an issue of this repository, the last commit's trailer a key that names no issue",
			number: 412,
			pull: firstSourcePull{
				title: "feat: UTF-8", body: "See GDGT-9999.", branch: "topic",
				commits: []string{"Keep the " + bystander + " rows.", "Do the work\n\nDispatch: GDGT-9998"},
			},
			want: "", from: sourceNone, readsCommits: true,
		},
		{
			name:   "a commit subject that begins with the word dispatch is no trailer",
			number: 403,
			pull: firstSourcePull{
				title: "feat: the work", branch: "topic",
				commits: []string{"dispatch: keep the " + bystander + " rows", "Do the work\n\nDispatch: " + own},
			},
			want: own, from: sourceCommitMessage, readsCommits: true,
		},
		{
			name:   "the title mentions an unrelated issue of this repository, the body's trailer names the pull request's own",
			number: 402,
			pull:   firstSourcePull{title: "Follow " + bystander, body: "Dispatch: " + own, branch: "topic"},
			want:   own, from: sourceTitleBody,
		},
		{
			name:   "body mentions and quoted evidence cannot outrank another repository's commit trailers",
			number: 409,
			pull: firstSourcePull{
				title: "feat: the work", body: "Works on " + own + ".\n\n> Evidence from " + bystander, branch: "topic",
				commits: []string{"Do the work\n\nDispatch: " + other, "Keep the rows\n\nDispatch: " + other},
			},
			want: "", from: sourceNone, readsCommits: true,
		},
		{
			name:   "a commit trailer names the own issue above a body mention of a bystander",
			number: 410,
			pull: firstSourcePull{
				title: "feat: the work", body: "Follows " + bystander, branch: "topic",
				commits: []string{"Do the work\n\nDispatch: " + own},
			},
			want: own, from: sourceCommitMessage, readsCommits: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Not parallel: the rows share the test's one database, every stored row of which each
			// row's batch (AttributePullRequests) reads.
			wantAttributedEachWay(t, ctx, pool, issues, tc)
		})
	}
}

// TestATruncatedEnvelopeBodyLeavesTheAttributionToTheReconcile: a `pull_request` envelope carries
// only the first part of a long body, as the listener's normalizer cuts it (envelopePayload), so a
// trailer past the cut is not in it. Under the first-source walk a mention before the cut would
// decide: an unrelated issue of this repository would be credited, or an issue of another
// repository would credit nobody, and the write would be stamped read at this build's rule. So
// the envelope attributes nothing from a cut body, and its write is an incomplete one: it adds no
// issue to a new row, takes none from a stored one, and leaves the row unread, whatever read
// stamped it before, so the reconcile's own read of the whole pull request decides.
//
// The rows from 415 are a pull request that a read credited, whose long body was then edited, and
// whose edit and merge arrived cut. A merged row is offered to the reconcile only while it is
// unread (ListStalePullRequestHeads), so an incomplete write that kept the earlier read's time
// kept that read's credit for good. Each merge stores the pull request's delivery row too
// (completePullRequest), from the whole body it reads from GitHub, and the two rows must agree.
func TestATruncatedEnvelopeBodyLeavesTheAttributionToTheReconcile(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	evidence := strings.Repeat("Evidence. ", 300)
	// declares is a long body whose first line is a trailer naming issue; mentions is a long body
	// whose first line mentions issue and whose trailer, past the cut, names issues.own.
	declares := func(issue string) string { return "Dispatch: " + issue + "\n\n" + evidence }
	mentions := func(issue string) string {
		return "Keeps the " + issue + " rows.\n\n" + evidence + "\n\nDispatch: " + issues.own
	}
	for _, tc := range []struct {
		name   string
		number int
		// earlier is the body GitHub answers a read made before the envelopes, "" for no read;
		// body is the body the envelopes carry, and GitHub answers after them.
		earlier, body string
		actions       []string
	}{
		{"opened: the kept part mentions an unrelated issue of this repository", 411, "", mentions(issues.bystander), []string{"opened"}},
		{"opened: the kept part mentions an issue of another repository", 412, "", mentions(issues.other), []string{"opened"}},
		{"merged: the kept part mentions an unrelated issue of this repository", 413, "", mentions(issues.bystander), []string{"closed"}},
		{"merged: the kept part mentions an issue of another repository", 414, "", mentions(issues.other), []string{"closed"}},
		{
			"merged after a read credited another issue: the kept part mentions an unrelated issue of this repository",
			415, declares(issues.bystander), mentions(issues.bystander), []string{"edited", "closed"},
		},
		{
			"merged after a read credited another issue: the kept part mentions an issue of another repository",
			416, declares(issues.bystander), mentions(issues.other), []string{"edited", "closed"},
		},
		{
			"merged after a read credited another issue: the trailer the kept part holds was edited",
			417, declares(issues.bystander), declares(issues.own), []string{"edited", "closed"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Not parallel: the rows share the test's one database, every unread row of which each
			// row's reconcile pass (runOnce) reads.
			pull := firstSourcePull{title: "feat: the work", body: tc.earlier, branch: "topic", commits: []string{"Do the work"}}
			fake := newFakeGitHub(t)
			serveFirstSourcePull(t, fake, tc.number, &pull)
			client := fake.newTestClient()
			credited := ""
			if tc.earlier != "" {
				if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, nil, nil, "acme/gadgets", tc.number, time.Now()); err != nil {
					t.Fatalf("read #%d before its edit: %v", tc.number, err)
				}
				credited = issues.bystander
				if read := readHead(t, ctx, pool, "acme/gadgets", tc.number); creditedTo(read.IssueKey) != credited || read.CheckedAt == nil {
					t.Fatalf("the read before the edit left #%d credited to %q and read at %v, want %s and read", tc.number, creditedTo(read.IssueKey), read.CheckedAt, credited)
				}
			}

			pull.body = tc.body
			intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, NewAttributor())
			settings := DeliverySettings{DeployRepo: "acme/widgets", PopulationAuthors: []string{"octocat"}}
			for minute, action := range tc.actions {
				pull.merged, pull.updated = action == "closed", fmt.Sprintf("2026-11-28T12:%02d:00Z", 58+minute)
				payload := firstSourceEnvelope(t, tc.number, action, pull)
				if kept := utf8.RuneCountInString(payload["body"]); kept >= utf8.RuneCountInString(pull.body) {
					t.Fatalf("the %s envelope of #%d kept %d runes of a %d-rune body, want it cut: lengthen the body past the envelope's cap",
						action, tc.number, kept, utf8.RuneCountInString(pull.body))
				}
				wrote, err := intake.handlePullRequestEnvelope(ctx, &settings, payload)
				if err != nil || wrote != pull.merged {
					t.Fatalf("handle the %s envelope of #%d = stored a delivery row %v, %v; want %v, nil", action, tc.number, wrote, err, pull.merged)
				}
			}
			if fromEnvelopes := readHead(t, ctx, pool, "acme/gadgets", tc.number); creditedTo(fromEnvelopes.IssueKey) != credited || fromEnvelopes.CheckedAt != nil {
				t.Errorf("the envelopes left #%d credited to %q and read at %v, want %q and unread: a cut body is no read of the pull request",
					tc.number, creditedTo(fromEnvelopes.IssueKey), fromEnvelopes.CheckedAt, credited)
			}

			NewReconcile(pool, client, events.NewBroker(), NewAttributor()).runOnce(ctx)
			after := readHead(t, ctx, pool, "acme/gadgets", tc.number)
			if creditedTo(after.IssueKey) != issues.own || after.AttributionSource != string(sourceTitleBody) {
				t.Fatalf("after a reconcile pass #%d is credited to %q from %q, want %s from the whole body's trailer",
					tc.number, creditedTo(after.IssueKey), after.AttributionSource, issues.own)
			}
			if !pull.merged {
				return
			}
			if delivery := storedIssueKey(t, ctx, pool, "acme/gadgets", tc.number); delivery != issues.own {
				t.Errorf("#%d's delivery row, which its merge stored, is credited to %q and its head row to %s: both are read from the whole body",
					tc.number, delivery, issues.own)
			}
		})
	}
}

// TestTheReconcileTakesAStoredPullRequestFromAnIssueOnlyItsMergeCommitMentions: a row rule 8
// credited to the issue a merge commit mentions is credited to nobody by the next reconcile pass,
// and the move is recorded on the issue it left. A row a read stamped, open or merged, is read
// again only because the rule that judged it is older than AttributionRuleVersion
// (ListStalePullRequestHeads): no pass reads an open row a read has stamped on a timer.
func TestTheReconcileTakesAStoredPullRequestFromAnIssueOnlyItsMergeCommitMentions(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"open", "merged"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issues := seedFirstSourceIssues(t, ctx, pool)
			const number = 4028
			pull := firstSourcePull{
				title: "gadgets: one scan exception row", body: "Dispatch: " + issues.other,
				branch: "agent/licence-rows",
				commits: []string{
					"Merge main\n\nKeep every main exception row, including the " + issues.bystander + " rows.",
					"Do the work\n\nDispatch: " + issues.other,
				},
				merged: state == "merged",
			}
			fake := newFakeGitHub(t)
			serveFirstSourcePull(t, fake, number, &pull)

			// The row as rule 8 left it: credited to the mentioned issue, read a day ago.
			read := time.Now().Add(-24 * time.Hour)
			broker := events.NewBroker()
			if err := UpsertPullRequestHead(ctx, pool, broker, PullRequestHead{
				Repo: "acme/gadgets", Number: number, HeadSHA: firstSourceHead(number), HeadRef: pull.branch, BaseRef: "main",
				State: state, IssueKey: &issues.bystander, AttributionSource: string(sourceCommitMessage), AttributionComplete: true,
				AttributionReason: issues.bystander + " mentioned in commit 1 of 1",
				Title:             pull.title, URL: firstSourceURL(number), CheckedAt: &read,
			}); err != nil {
				t.Fatalf("store the row rule 8 left: %v", err)
			}
			if _, err := pool.Exec(ctx, `update pull_request_heads set attribution_rule = 8 where repo = 'acme/gadgets' and number = $1`, number); err != nil {
				t.Fatalf("stamp the row with rule 8: %v", err)
			}

			NewReconcile(pool, fake.newTestClient(), broker, NewAttributor()).runOnce(ctx)

			head := readHead(t, ctx, pool, "acme/gadgets", number)
			if head.IssueKey != nil || head.AttributionSource != string(sourceNone) || head.attributionRule != AttributionRuleVersion {
				t.Fatalf("the %s row after a pass = %s from %q under rule %d, want nobody from %q under rule %d",
					state, creditedTo(head.IssueKey), head.AttributionSource, head.attributionRule, sourceNone, AttributionRuleVersion)
			}
			if headSetHolds(t, ctx, pool, issues.bystander, number) {
				t.Fatalf("%s's head set still holds #4028 after the pass", issues.bystander)
			}
			left := attributionEvents(t, ctx, pool, issues.bystander)
			if len(left) != 2 || left[1].Payload.From == nil || *left[1].Payload.From != issues.bystander || left[1].Payload.To != nil {
				t.Fatalf("%s carries %+v, want the event that credited it and one that leaves it credited to nobody", issues.bystander, left)
			}
		})
	}
}

// TestAReadThroughTakesCommitTrailersAboveBodyMentions holds the results read-through and live
// envelope write to the same trailer rank as the complete refresh and stored-row resolution.
func TestAReadThroughTakesCommitTrailersAboveBodyMentions(t *testing.T) {
	t.Parallel()
	for _, foreign := range []bool{false, true} {
		t.Run(strconv.FormatBool(foreign), func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issues := seedFirstSourceIssues(t, ctx, pool)
			key, want := issues.own, issues.own
			if foreign {
				key, want = issues.other, ""
			}
			const number = 1910
			pull := firstSourcePull{
				title: "feat: the work", body: "Follows " + issues.bystander, branch: "topic",
				commits: []string{"Do the work\n\nDispatch: " + key},
			}
			fake := newFakeGitHub(t)
			reads := serveFirstSourcePull(t, fake, number, &pull)
			fake.handle("GET /repos/acme/gadgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
				mustEncode(t, w, []any{firstSourcePullJSON(number, pull)})
			})
			client := fake.newTestClient()
			if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, "acme/gadgets", firstSourceHead(number), time.Now()); err != nil {
				t.Fatalf("read through the commit: %v", err)
			}
			if got := readHead(t, ctx, pool, "acme/gadgets", number); creditedTo(got.IssueKey) != want {
				t.Errorf("read-through credits %q, want %q", creditedTo(got.IssueKey), want)
			}
			intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, NewAttributor())
			if _, err := intake.recordPullRequestHead(ctx, firstSourceEnvelope(t, number, "opened", pull), number); err != nil {
				t.Fatalf("write the live head: %v", err)
			}
			if got := readHead(t, ctx, pool, "acme/gadgets", number); creditedTo(got.IssueKey) != want {
				t.Errorf("live head credits %q, want %q", creditedTo(got.IssueKey), want)
			}
			if got := reads.Load(); got != 2 {
				t.Errorf("commit reads = %d, want one for each path", got)
			}
		})
	}
}

// TestACommitReadFailureDoesNotCreditAProvisionalMention keeps an unread commit trailer from
// being replaced by a weaker title mention, even on the first insert of a head.
func TestACommitReadFailureDoesNotCreditAProvisionalMention(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	const number = 1911
	pull := firstSourcePull{title: issues.own + ": the work", branch: "topic"}
	fake := newFakeGitHub(t)
	reads := serveFirstSourcePullWith(t, fake, number, &pull, func(w http.ResponseWriter) bool {
		w.WriteHeader(http.StatusInternalServerError)
		return true
	})
	intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
	if _, err := intake.recordPullRequestHead(ctx, firstSourceEnvelope(t, number, "opened", pull), number); err != nil {
		t.Fatalf("write the incomplete head: %v", err)
	}
	got := readHead(t, ctx, pool, "acme/gadgets", number)
	if got.IssueKey != nil || got.CheckedAt != nil || got.AttributionSource != string(sourceNone) || reads.Load() != 1 {
		t.Errorf("head = %+v after %d commit reads, want nobody credited and the head unread", got, reads.Load())
	}
	if found := attributionEvents(t, ctx, pool, issues.own); len(found) != 0 {
		t.Errorf("an incomplete read recorded %d attribution events, want none", len(found))
	}
}

// TestARefreshWhoseCommitReadIsRefusedIsNotReadAgainAtEveryPass keeps the head stamped and the
// merge window's retry delayed after a commit history GitHub refuses for good, here a page that
// does not decode, or a merged pull request whose comparison counts other than the pull request,
// after the comparison's page 1 (commitReadRefusedForGood), unless a link overtakes the read. A
// merged pull request owes the merge window no link read.
func TestARefreshWhoseCommitReadIsRefusedIsNotReadAgainAtEveryPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		number         int
		linkDuringRead bool
		// merged serves a merged pull request of 300 commits whose comparison counts 299, in place
		// of a commit list that does not decode.
		merged      bool
		wantChecked bool
		// wantReads is the commit list's pages and the comparison's the refresh read.
		wantReads int32
	}{
		{name: "nothing else changes", number: 5821, wantChecked: true, wantReads: 1},
		{name: "overtaken by a link", number: 5822, linkDuringRead: true, wantReads: 1},
		{name: "a merged pull request whose comparison counts otherwise", number: 5825, merged: true, wantChecked: true, wantReads: 3 + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issues := seedFirstSourceIssues(t, ctx, pool)
			pull := firstSourcePull{title: issues.own + ": the work", branch: "topic"}
			fake := newFakeGitHub(t)
			var reads func() int32
			if tc.merged {
				history := historyOfLength(tc.number, 300, func(i int) string { return fmt.Sprintf("step %d", i) })
				calls := serveHistory(t, fake, &servedHistory{repo: "acme/gadgets", number: tc.number, merged: true, base: fmt.Sprintf("%040d", 0),
					title: pull.title, branch: pull.branch, history: history, compared: history[1:]})
				reads = func() int32 { return calls.list.Load() + calls.compare.Load() }
			} else {
				listed := serveFirstSourcePullWith(t, fake, tc.number, &pull, func(w http.ResponseWriter) bool {
					if tc.linkDuringRead {
						if _, err := pool.Exec(ctx, `
							insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')
						`, issues.own, firstSourceURL(tc.number)); err != nil {
							t.Errorf("link %s to pull request #%d: %v", issues.own, tc.number, err)
						}
					}
					fmt.Fprint(w, "{")
					return true
				})
				reads = listed.Load
			}
			attributor := NewAttributor().WithMergeWindow([]string{"acme/gadgets"})
			if err := attributor.RefreshPullRequestHead(ctx, pool, fake.newTestClient(), events.NewBroker(), nil, "acme/gadgets", tc.number, time.Now()); err != nil {
				t.Fatalf("refresh #%d: %v", tc.number, err)
			}
			got := readHead(t, ctx, pool, "acme/gadgets", tc.number)
			if creditedTo(got.IssueKey) != "" || got.AttributionSource != string(sourceNone) {
				t.Errorf("head credits %q with source %q, want nobody with source none", creditedTo(got.IssueKey), got.AttributionSource)
			}
			if checked := got.CheckedAt != nil; checked != tc.wantChecked {
				t.Errorf("head is checked = %t, want %t", checked, tc.wantChecked)
			}
			if got := reads(); got != tc.wantReads {
				t.Errorf("commit reads = %d, want %d", got, tc.wantReads)
			}
			if tc.wantChecked && !tc.merged {
				var dueInFuture bool
				if err := pool.QueryRow(ctx, `
					select due_at > clock_timestamp() from pull_request_link_reads
					where repo = 'acme/gadgets' and number = $1
				`, tc.number).Scan(&dueInFuture); err != nil {
					t.Fatalf("read the link read's due time for #%d: %v", tc.number, err)
				}
				if !dueInFuture {
					t.Error("the merge window's link read is due immediately, want a future retry")
				}
			}
		})
	}
}

// TestARefreshWhoseCommitReadGitHubFailsToAnswerIsReadAgainOnALaterPass: a row the rule before
// AttributionRuleVersion credited to the issue its title mentions, whose commit carries a
// Dispatch trailer of another issue of the same repository, is one the rule arm of
// ListStalePullRequestHeads offers. A refresh whose read of the commits GitHub fails to answer,
// with a 503 or with a connection closed before any answer (a transport failure that is no
// timeout, which readGitHubPage does not ask again for), or whose history does not add up for an
// open pull request, here a commit list of 300 commits' newest 250 that ends before the head a push
// moved, leaves the row incomplete and unread: it keeps its issue and its older rule, and the next
// pass offers it again. Stamped under the current rule instead, the row would keep the
// title's issue for good. The refresh after GitHub answers credits the trailer's issue, stamps the
// current rule and records the move on both issues.
func TestARefreshWhoseCommitReadGitHubFailsToAnswerIsReadAgainOnALaterPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		number int
		// fail answers a read of the commits as GitHub fails to answer it; nil serves a history of
		// 300 commits whose list ends before the head while GitHub fails.
		fail func(t *testing.T, w http.ResponseWriter)
	}{
		{name: "a 503", number: 5823, fail: func(_ *testing.T, w http.ResponseWriter) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}},
		{name: "a connection closed with no answer", number: 5824, fail: closeWithNoAnswer},
		{name: "a list whose head moved", number: 5826},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issues := seedFirstSourceIssues(t, ctx, pool)
			number := tc.number
			pull := firstSourcePull{
				title: issues.bystander + ": the work", branch: "topic",
				commits: []string{"Do the work\n\nDispatch: " + issues.own},
			}
			fake := newFakeGitHub(t)
			// GitHub fails every read of the commits until the test turns failing off, after the
			// first refresh. Go's transport sends a GET again on another connection when a reused
			// one closes before any byte of its answer, so that refresh may ask more than once.
			var failing atomic.Bool
			failing.Store(true)
			var reads func() int32
			if tc.fail != nil {
				listed := serveFirstSourcePullWith(t, fake, number, &pull, func(w http.ResponseWriter) bool {
					if !failing.Load() {
						return false
					}
					tc.fail(t, w)
					return true
				})
				reads = listed.Load
			} else {
				// The trailer is in a commit older than the newest 250, which only the whole
				// history holds.
				history := historyOfLength(number, 300, func(i int) string {
					if i == 10 {
						return pull.commits[0]
					}
					return fmt.Sprintf("step %d", i)
				})
				history[len(history)-1].SHA = firstSourceHead(number)
				calls := serveHistory(t, fake, &servedHistory{repo: "acme/gadgets", number: number, base: fmt.Sprintf("%040d", 0),
					title: pull.title, branch: pull.branch, history: history,
					fail: func(w http.ResponseWriter, r *http.Request, what string, _ int) bool {
						if !failing.Load() || what != "list" {
							return false
						}
						writeListPage(t, w, r, history[49:299])
						return true
					}})
				reads = calls.list.Load
			}
			client := fake.newTestClient()
			broker := events.NewBroker()

			// The row as the rule before this one left it: credited to the title's issue, read an hour ago.
			read := time.Now().Add(-time.Hour)
			if err := UpsertPullRequestHead(ctx, pool, broker, PullRequestHead{
				Repo: "acme/gadgets", Number: number, HeadSHA: firstSourceHead(number), HeadRef: pull.branch, BaseRef: "main",
				State: "open", IssueKey: &issues.bystander, AttributionSource: string(sourceTitleBody), AttributionComplete: true,
				AttributionReason: issues.bystander + " mentioned in the title",
				Title:             pull.title, URL: firstSourceURL(number), CheckedAt: &read,
			}); err != nil {
				t.Fatalf("store the row the rule before this one left: %v", err)
			}
			if _, err := pool.Exec(ctx, `update pull_request_heads set attribution_rule = $2 where repo = 'acme/gadgets' and number = $1`,
				number, AttributionRuleVersion-1); err != nil {
				t.Fatalf("stamp the row with rule %d: %v", AttributionRuleVersion-1, err)
			}
			before := readHead(t, ctx, pool, "acme/gadgets", number)
			offered := func() bool {
				t.Helper()
				stale, err := ListStalePullRequestHeads(ctx, pool, PullRequestHeadBatch)
				if err != nil {
					t.Fatalf("list the stale heads: %v", err)
				}
				for _, head := range stale {
					if head.Repo == "acme/gadgets" && head.Number == number {
						return true
					}
				}
				return false
			}
			if before.CheckedAt == nil || before.attributionRule != AttributionRuleVersion-1 {
				t.Fatalf("the stored #%d is read at %v under rule %d, want it read under rule %d", number, before.CheckedAt, before.attributionRule, AttributionRuleVersion-1)
			}
			if !offered() {
				t.Fatalf("#%d under rule %d is not offered before any refresh, want it offered by the rule arm", number, AttributionRuleVersion-1)
			}

			if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, broker, nil, "acme/gadgets", number, time.Now()); err != nil {
				t.Fatalf("the refresh whose commit read GitHub failed to answer with %s: %v", tc.name, err)
			}
			if got := reads(); got < 1 {
				t.Errorf("commit reads after the first refresh = %d, want at least 1", got)
			}
			after := readHead(t, ctx, pool, "acme/gadgets", number)
			if creditedTo(after.IssueKey) != issues.bystander || after.AttributionSource != string(sourceTitleBody) ||
				after.CheckedAt != nil || after.attributionRule != AttributionRuleVersion-1 {
				t.Fatalf("after the refresh GitHub failed to answer #%d is credited to %q from %q, read at %v under rule %d; want %s from %q, unread, under rule %d",
					number, creditedTo(after.IssueKey), after.AttributionSource, after.CheckedAt, after.attributionRule,
					issues.bystander, sourceTitleBody, AttributionRuleVersion-1)
			}
			if !offered() {
				t.Errorf("#%d is not offered after the refresh GitHub failed to answer, want the next pass to read it again", number)
			}
			if found := attributionEvents(t, ctx, pool, issues.own); len(found) != 0 {
				t.Errorf("the refresh GitHub failed to answer recorded %d attribution events on %s, want none", len(found), issues.own)
			}

			failing.Store(false)
			if err := NewAttributor().RefreshPullRequestHead(ctx, pool, client, broker, nil, "acme/gadgets", number, time.Now()); err != nil {
				t.Fatalf("the refresh after GitHub answers: %v", err)
			}
			head := readHead(t, ctx, pool, "acme/gadgets", number)
			if creditedTo(head.IssueKey) != issues.own || head.AttributionSource != string(sourceCommitMessage) || head.attributionRule != AttributionRuleVersion {
				t.Fatalf("after the refresh GitHub answered #%d is credited to %q from %q under rule %d, want %s from %q under rule %d",
					number, creditedTo(head.IssueKey), head.AttributionSource, head.attributionRule, issues.own, sourceCommitMessage, AttributionRuleVersion)
			}
			if offered() {
				t.Errorf("#%d is still offered after the refresh GitHub answered, want its offer ended", number)
			}
			left := attributionEvents(t, ctx, pool, issues.bystander)
			reached := attributionEvents(t, ctx, pool, issues.own)
			if len(left) == 0 || len(reached) != 1 {
				t.Fatalf("%s carries %d attribution events and %s %d, want the move on both", issues.bystander, len(left), issues.own, len(reached))
			}
			for _, event := range []attributionEvent{left[len(left)-1], reached[0]} {
				if event.Payload.From == nil || *event.Payload.From != issues.bystander || event.Payload.To == nil || *event.Payload.To != issues.own ||
					event.Payload.Reason == "" {
					t.Errorf("the move's event = %+v, want it from %s to %s with a reason", event.Payload, issues.bystander, issues.own)
				}
			}
		})
	}
}

// TestEveryCallerTakesTheIssueOfTheWholeHistory: a pull request of 300 commits whose commit list
// GitHub cuts at its newest 250, through four callers that read a history: the record-time
// read-through (ReadThroughCommitPulls, whose commit's pull requests carry no count, so its history
// read reads the pull request), the intake's head write (recordPullRequestHead, which reads it
// too), a refresh (RefreshPullRequestHead) and the backfill (readAttributionInputs,
// whose inputs the stored rows' walk then credits). Each reads the whole history and credits the
// issue the first commit trailer of a held issue names, in commit order, so all four credit the
// same issue: an older commit's trailer above a newer one's, an older trailer where the newer names
// no held issue, the newer where no older one names an issue, and an older trailer above a title
// that mentions a third issue. A read of the cut list would credit the newer trailer or nobody in
// the first, second and fourth rows.
func TestEveryCallerTakesTheIssueOfTheWholeHistory(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	mentioned := seedGadgetsIssue(t, ctx, pool, 649)
	older, newer := issues.bystander, issues.own
	for _, row := range []struct {
		name               string
		number             int
		olderKey, newerKey string
		title, want        string
	}{
		{name: "an older trailer and a newer one", number: 6110, olderKey: older, newerKey: newer, title: "feat: the work", want: older},
		{name: "an older trailer alone of a held issue", number: 6120, olderKey: older, newerKey: "GDGT-9999", title: "feat: the work", want: older},
		{name: "a newer trailer alone", number: 6130, newerKey: newer, title: "feat: the work", want: newer},
		{name: "an older trailer, a newer one and a title that mentions a third", number: 6140, olderKey: older, newerKey: newer, title: mentioned + ": the work", want: older},
	} {
		t.Run(row.name, func(t *testing.T) {
			// serve serves the row's pull request as number, merged where the caller reads a
			// merged row, and answers what serving it counts.
			serve := func(number int, merged bool) (*fakeGitHub, *servedHistory, *historyCalls) {
				fake := newFakeGitHub(t)
				h := &servedHistory{repo: "acme/gadgets", number: number, merged: merged, base: fmt.Sprintf("%040d", number),
					title: row.title, branch: "topic",
					history: historyOfLength(number, 300, func(i int) string {
						switch {
						case i == 10 && row.olderKey != "":
							return "An older step\n\nDispatch: " + row.olderKey
						case i == 280 && row.newerKey != "":
							return "A newer step\n\nDispatch: " + row.newerKey
						}
						return fmt.Sprintf("step %d", i)
					})}
				return fake, h, serveHistory(t, fake, h)
			}
			credited := map[string]string{}
			read := map[string]int32{}

			fake, h, calls := serve(row.number+1, false)
			if _, _, err := NewAttributor().ReadThroughCommitPulls(ctx, pool, fake.newTestClient(), nil, "acme/gadgets", h.headSHA(), time.Now()); err != nil {
				t.Fatalf("read through #%d's head: %v", h.number, err)
			}
			credited["the read-through"], read["the read-through"] = creditedTo(readHead(t, ctx, pool, "acme/gadgets", h.number).IssueKey), calls.compare.Load()

			fake, h, calls = serve(row.number+2, false)
			intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, NewAttributor())
			envelope := envelopePayload(t, map[string]any{"action": "opened", "repository": map[string]any{"full_name": "acme/gadgets"}, "pull_request": h.pullJSON(false)})
			if _, err := intake.recordPullRequestHead(ctx, envelope, h.number); err != nil {
				t.Fatalf("write #%d's head from its envelope: %v", h.number, err)
			}
			credited["the intake"], read["the intake"] = creditedTo(readHead(t, ctx, pool, "acme/gadgets", h.number).IssueKey), calls.compare.Load()

			fake, h, calls = serve(row.number+3, false)
			if err := NewAttributor().RefreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, nil, "acme/gadgets", h.number, time.Now()); err != nil {
				t.Fatalf("refresh #%d: %v", h.number, err)
			}
			credited["the refresh"], read["the refresh"] = creditedTo(readHead(t, ctx, pool, "acme/gadgets", h.number).IssueKey), calls.compare.Load()

			fake, h, calls = serve(row.number+4, true)
			if _, err := pool.Exec(ctx, `
				insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, partial)
				values ('acme/gadgets', $1, $2, $3, 'octocat', $4, $4, false)`,
				h.number, row.title, h.url(), firstSourceMerged); err != nil {
				t.Fatalf("store #%d as a merged row whose inputs are unread: %v", h.number, err)
			}
			unread, err := ListUnreadAttributionPullRequests(ctx, pool, attributionBackfillRows)
			if err != nil {
				t.Fatalf("list the unread rows: %v", err)
			}
			reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())
			for _, pr := range unread {
				if pr.Repo == "acme/gadgets" && pr.Number == h.number {
					if err := reconcile.readAttributionInputs(ctx, pr, newCallBudget(attributionBackfillCalls)); err != nil {
						t.Fatalf("read #%d's attribution inputs: %v", h.number, err)
					}
				}
			}
			if _, err := NewAttributor().AttributePullRequests(ctx, pool, nil, AttributionResolveBatch); err != nil {
				t.Fatalf("attribute the stored rows: %v", err)
			}
			credited["the backfill"], read["the backfill"] = storedIssueKey(t, ctx, pool, "acme/gadgets", h.number), calls.compare.Load()
			if credited["the backfill"] == "none" {
				credited["the backfill"] = ""
			}

			for caller, issue := range credited {
				if issue != row.want {
					t.Errorf("%s credits %q, want %q, which the whole history's first held trailer names", caller, issue, row.want)
				}
				if read[caller] == 0 {
					t.Errorf("%s read no page of the comparison: it did not read the whole history", caller)
				}
			}
		})
	}
}

// closeWithNoAnswer closes the connection a request came on before any byte of an answer, so the
// client's read fails as on a reset or dropped connection: a failure with no status and no
// timeout. The fake serves HTTP/1.1 (httptest.NewServer), whose ResponseWriter hands over its
// connection (http.Hijacker).
func closeWithNoAnswer(t *testing.T, w http.ResponseWriter) {
	t.Helper()
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		t.Errorf("the fake GitHub's response writer %T cannot hand over its connection", w)
		return
	}
	conn, _, err := hijacker.Hijack()
	if err != nil {
		t.Errorf("take over the connection of a read of the commits: %v", err)
		return
	}
	if err := conn.Close(); err != nil {
		t.Errorf("close the connection of a read of the commits: %v", err)
	}
}
