package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The attribution stops at the first of the five sources that names an issue Dispatch holds
// (attribution.go): of that source's issues it takes the first that resolves to the pull
// request's repository, and where there is none it credits nobody rather than an issue a later
// source names. A key that names no issue names nothing, so the walk goes on past it, and the
// commit messages are read only where no earlier source names an issue. Within the title and the
// body, and within the commit messages, a key on a `Dispatch:` trailer line ranks above every key
// the same text only mentions: the reading answers the trailer keys of each
// (attribution_keys, migration 20261117122117), and the statement reads them as two sources of
// their own (attributedTerms).
//
// The pull requests here are in acme/gadgets: GDGT-<n> resolves there (seedGadgetsIssue) and
// HEAD-<n> to acme/widgets (seedHeadIssue).
//
// One rule of this build differs from the rule of main's #6058, and the difference is this
// build's own: an issue whose external link names the pull request is held in any repository
// (attributionHeldFor, R19 of the spec of several open pull requests), so a link of an issue of
// another repository credits that issue rather than nobody (row 303).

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
// whether it is merged (open where it is not), and its updated_at (firstSourceUpdated where it is
// empty). A merged one's merge time is firstSourceUpdated whatever its updated_at, so an edit
// after the merge moves its updated_at and not its merge time.
type firstSourcePull struct {
	title, body, branch string
	commits             []string
	linkedBy            string
	merged              bool
	updated             string
}

// firstSourceUpdated is the updated_at of a firstSourcePull that names none, and the merge time
// of every merged one; firstSourceMerged is the same moment as a time.
const firstSourceUpdated = "2026-11-28T12:57:00Z"

var firstSourceMerged = func() time.Time {
	at, err := time.Parse(time.RFC3339, firstSourceUpdated)
	if err != nil {
		panic(err)
	}
	return at
}()

// firstSourcePick is what one of the three readers of the statement answered about a pull
// request: the issue ("" for nobody) and the source that named it.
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

// firstSourceHead is the head commit GitHub answers for pull request number of acme/gadgets
// (serveFirstSourcePull).
func firstSourceHead(number int) string {
	return "402840284028402840284028402840284028" + strconv.Itoa(1000+number)
}

// firstSourceURL is the URL of pull request number of acme/gadgets.
func firstSourceURL(number int) string {
	return "https://github.com/acme/gadgets/pull/" + strconv.Itoa(number)
}

// firstSourcePullJSON is pull as GitHub writes pull request number of acme/gadgets, headed in
// acme/gadgets itself at firstSourceHead: the answer of its read, and the pull_request of a
// webhook (firstSourceEnvelope). A merged pull request is closed and merged, with its merge time.
func firstSourcePullJSON(number int, pull firstSourcePull) map[string]any {
	updated := cmp.Or(pull.updated, firstSourceUpdated)
	answer := map[string]any{
		"number": number, "title": pull.title, "body": pull.body, "html_url": firstSourceURL(number),
		"user": map[string]any{"login": "octocat"}, "state": "open", "merged": pull.merged, "updated_at": updated,
		"head": map[string]any{
			"ref": pull.branch, "sha": firstSourceHead(number),
			"repo": map[string]any{"full_name": "acme/gadgets"},
		},
		"base": map[string]any{"ref": "main"},
	}
	if pull.merged {
		answer["state"], answer["merged_at"] = "closed", firstSourceUpdated
	}
	return answer
}

// firstSourceEnvelope is the payload the listener's normalizer makes of GitHub's `pull_request`
// webhook for action on pull request number of repo as pull says it is (envelopePayload), so a
// body longer than the envelope's cap reaches the intake cut, as contracts cuts it.
func firstSourceEnvelope(t *testing.T, repo string, number int, action string, pull firstSourcePull) map[string]string {
	t.Helper()
	return envelopePayload(t, map[string]any{
		"action": action, "repository": map[string]any{"full_name": repo},
		"pull_request": firstSourcePullJSON(number, pull),
	})
}

// envelopePayload is the payload the listener's normalizer makes of a GitHub webhook body, as
// the intake decodes it from the envelope it publishes: the one place a test here sees what a
// publisher sends, the cut of a long body included (contracts' own cap).
func envelopePayload(t *testing.T, body map[string]any) map[string]string {
	t.Helper()
	envelope := contracts.GithubEnvelope(contracts.GithubEnvelopeInput{
		Event: "pull_request", Delivery: "delivery", EventID: "event", TraceID: "trace", Body: body,
	})
	var payload map[string]string
	if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
		t.Fatalf("decode the envelope's payload: %v", err)
	}
	return payload
}

// firstSourceCommitsJSON is pull's commit messages as GitHub writes the commit list of its pull
// request, each authored at firstSourceUpdated.
func firstSourceCommitsJSON(pull firstSourcePull) []any {
	commits := []any{}
	for _, message := range pull.commits {
		commits = append(commits, map[string]any{"commit": map[string]any{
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
	return serveFirstSourcePullIn(t, fake, "acme/gadgets", number, pull, nil)
}

// serveFirstSourcePullIn is serveFirstSourcePull for a pull request of repo, with beforeCommits,
// which runs as each read of the commits arrives, before it is answered: it may change pull,
// which the answer is then made from, or answer the read itself and say so (true). A nil
// beforeCommits does neither.
func serveFirstSourcePullIn(t *testing.T, fake *fakeGitHub, repo string, number int, pull *firstSourcePull, beforeCommits func(w http.ResponseWriter) (answered bool)) *atomic.Int32 {
	t.Helper()
	path := "/repos/" + repo + "/pulls/" + strconv.Itoa(number)
	fake.handle("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, firstSourcePullJSON(number, *pull))
	})
	var commitReads atomic.Int32
	fake.handle("GET "+path+"/commits", func(w http.ResponseWriter, r *http.Request) {
		if restRead(r) {
			commitReads.Add(1)
		}
		if beforeCommits != nil && beforeCommits(w) {
			return
		}
		mustEncode(t, w, firstSourceCommitsJSON(*pull))
	})
	return &commitReads
}

// storeFirstSourceDelivery stores pull as the merged timeline row of pull request number of
// acme/gadgets, credited to issue (nil for nobody), as a merge stores one (completePullRequest):
// the one setup of a stored timeline row here, so a column a later change adds reaches every test
// that stores one. No writer of this build stores an issue of its own on such a row: the pass
// writes the statement's answer to it (SyncAttributions).
func storeFirstSourceDelivery(t *testing.T, ctx context.Context, pool *store.Pool, number int, pull firstSourcePull, issue *string) {
	t.Helper()
	if err := UpsertPullRequest(ctx, pool, DeliveryPullRequest{
		Repo: "acme/gadgets", Number: number, Title: pull.title, URL: firstSourceURL(number), Author: "octocat",
		CreatedAt: &firstSourceMerged, MergedAt: &firstSourceMerged, IssueKey: issue,
		Sessions: sessionTrailers(pull.commits),
	}); err != nil {
		t.Fatalf("store #%d as a merged timeline row: %v", number, err)
	}
}

// firstSourcePicks is what the three readers of the statement answered about one pull request
// (attributeEachWay): the answer for the results row the reconcile's refresh wrote, the answer
// the pass writes to the stored rows (SyncAttributions, read back from the timeline row, which
// stores no source), and whether the credited issue's head set holds the pull request; and how
// many times the refresh read the pull request's commits.
type firstSourcePicks struct {
	head        firstSourcePick
	stored      firstSourcePick
	timeline    string
	commitReads int32
}

// attributeEachWay runs pull, as pull request number of acme/gadgets, through the three readers
// of the one statement, which must answer alike: the answer for its results row after the
// reconcile's refresh (RefreshPullRequestHead, the one path that reads the commit messages from
// GitHub, and only where it must), the answer the statement gives that row's own stored texts
// again (PullRequestIssues of the refreshed row), and the issue a pass writes to its stored rows
// (SyncAttributions).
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
	if _, _, err := unrenamed().RefreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, "acme/gadgets", number, time.Now()); err != nil {
		t.Fatalf("refresh #%d: %v", number, err)
	}
	head := readHead(t, unrenamed(), ctx, pool, "acme/gadgets", number)
	picks.head = firstSourcePick{key: creditedTo(head.IssueKey), source: attributionSource(head.AttributionSource)}
	picks.commitReads = commitReads.Load()

	storeFirstSourceDelivery(t, ctx, pool, number, pull, nil)
	if _, err := unrenamed().SyncAttributions(ctx, pool); err != nil {
		t.Fatalf("write the issue of every stored pull request: %v", err)
	}
	stored := storedAttributionOf(t, ctx, pool, "acme/gadgets", number)
	key, source, _ := strings.Cut(stored, " by ")
	if key == "nobody" {
		key = ""
	}
	picks.stored = firstSourcePick{key: key, source: attributionSource(source)}
	picks.timeline = timelineIssueOf(t, ctx, pool, "acme/gadgets", number)
	if picks.timeline == "nobody" {
		picks.timeline = ""
	}
	return picks
}

// headSetHolds reports whether issue's head set (HeadsAttributedTo, what the results read compares
// a before_merge check with) holds pull request number of acme/gadgets.
func headSetHolds(t *testing.T, ctx context.Context, pool *store.Pool, issue string, number int) bool {
	t.Helper()
	heads, err := unrenamed().HeadsAttributedTo(ctx, pool, issue, HeadAnswers{})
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

// firstSourceCase is one pull request, as pull request number of acme/gadgets, and what each
// reader of the statement must answer about it: the issue ("" for nobody) and the source that
// named it, and whether the refresh reads the commit messages, which it does only where no source
// above them names an issue.
type firstSourceCase struct {
	name         string
	number       int
	pull         firstSourcePull
	want         string
	from         attributionSource
	readsCommits bool
}

// wantAttributedEachWay runs tc through the three readers (attributeEachWay) and fails where any
// of them credits another issue than tc.want, or names another source than tc.from (the timeline
// row stores no source), or where the refresh reads the commit messages when tc.readsCommits says
// it must not, or the other way round. It also fails where the head set of an issue of
// acme/gadgets (headSetHolds) holds the pull request though the issue is not credited, or lacks it
// though it is: that set is what a before_merge check of the issue is compared with. An issue of
// another repository is left out, since its head set also holds a pull request of acme/gadgets
// that it links (linkedPullRequestTerms).
func wantAttributedEachWay(t *testing.T, ctx context.Context, pool *store.Pool, issues firstSourceIssues, tc firstSourceCase) {
	t.Helper()
	picks := attributeEachWay(t, ctx, pool, tc.number, tc.pull)
	want := firstSourcePick{key: tc.want, source: tc.from}
	if picks.head != want {
		t.Errorf("the results row: #%d is credited to %q from %q, want %q from %q", tc.number, picks.head.key, picks.head.source, want.key, want.source)
	}
	if picks.stored != want {
		t.Errorf("the stored row after a pass: #%d is credited to %q from %q, want %q from %q", tc.number, picks.stored.key, picks.stored.source, want.key, want.source)
	}
	if picks.timeline != tc.want {
		t.Errorf("the timeline row after a pass: #%d is credited to %q, want %q", tc.number, picks.timeline, tc.want)
	}
	if reads := picks.commitReads > 0; reads != tc.readsCommits {
		t.Errorf("the refresh read #%d's commits %d times, want reads %v: they are read only where no source above them names an issue",
			tc.number, picks.commitReads, tc.readsCommits)
	}
	for _, issue := range []string{issues.own, issues.bystander} {
		if holds, credited := headSetHolds(t, ctx, pool, issue, tc.number), issue == tc.want; holds != credited {
			t.Errorf("%s's head set holds #%d: %v, want %v, since #%d is credited to %q", issue, tc.number, holds, credited, tc.number, tc.want)
		}
	}
}

// TestAttributionStopsAtTheFirstSourceThatNamesAnIssue: each case the rule makes, through each of
// the three readers of the statement.
//
// The rows from 401 hold the rule's second half: a `Dispatch:` trailer line is the pull request's
// own statement of its issue, so within one source it outranks a key the same source only
// mentions. Stopping at the first source that names an issue left the mention free to win inside
// that source: a body whose trailer names an issue of another repository and whose prose names an
// issue of this one was credited to the issue the prose names, which is row 302's failure inside
// one source, and the commit messages did the same with a merge commit's prose above the last
// commit's trailer.
//
// Rows 404, 405, 406 and 409 hold what a trailer line is: `dispatch:` and then a space or a tab
// (attribution_keys). A Dispatch link, `dispatch://` and a key, is no trailer, so the key it names
// is a mention of its text, not a statement that outranks the text's other mentions; a tab after
// the colon makes a trailer as a space does.
func TestAttributionStopsAtTheFirstSourceThatNamesAnIssue(t *testing.T) {
	fastPageRetries(t)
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
			// The shape of a production pull request rules 1 to 8 credited to an issue only its
			// merge commit mentions: they passed the declared issue over for its repository.
			name:   "the first source names only an issue of another repository, so nobody is credited and the walk stops",
			number: 302,
			pull: firstSourcePull{
				title: "feat: the work", body: "Dispatch: " + other, branch: "topic",
				commits: []string{"Keep the " + bystander + " rows", "Do the work\n\nDispatch: " + other},
			},
			want: "", from: sourceNone,
		},
		{
			// This build holds a link that names the pull request in any repository
			// (attributionHeldFor), where main's #6058 credits nobody here: the link is the first
			// source either way, and the two rules differ over the hold, not over the stop.
			name:   "an issue of another repository links the pull request, above a title naming this repository's issue",
			number: 303,
			pull:   firstSourcePull{title: own + ": the work", branch: "topic", linkedBy: other},
			want:   other, from: sourceExternalLink,
		},
		{
			name:   "the branch names an issue of another repository, above a title naming this repository's issue",
			number: 304,
			pull:   firstSourcePull{title: own + ": the work", branch: "legion/head-47"},
			want:   "", from: sourceNone,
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
			want: own, from: sourceTitleBody,
		},
		{
			name:   "one source names an issue of another repository and then one of this repository, which wins",
			number: 307,
			pull: firstSourcePull{
				title: other + ": the other repository's issue, and " + own + " (this one)", branch: "topic",
				commits: []string{"Keep the " + bystander + " rows"},
			},
			want: own, from: sourceTitleBody,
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
			name:   "a body line that begins with a Dispatch link is no trailer, so the body's first mention wins",
			number: 404,
			pull: firstSourcePull{
				title: "feat: the work", body: "Keeps the " + bystander + " rows.\n\ndispatch://" + other, branch: "topic",
			},
			want: bystander, from: sourceTitleBody,
		},
		{
			name:   "a tab after the body trailer's colon makes a trailer, which outranks the body's mention",
			number: 405,
			pull: firstSourcePull{
				title: "feat: the work", body: "Keeps the " + bystander + " rows.\n\nDispatch:\t" + own, branch: "topic",
			},
			want: own, from: sourceTitleBody,
		},
		{
			name:   "a commit line below the subject that begins with a Dispatch link is no trailer",
			number: 406,
			pull: firstSourcePull{
				title: "feat: the work", branch: "topic",
				commits: []string{"Keep the " + bystander + " rows", "Do the work\n\ndispatch://" + other},
			},
			want: bystander, from: sourceCommitMessage, readsCommits: true,
		},
		{
			name:   "a tab after a commit trailer's colon makes a trailer, which outranks an earlier commit's mention",
			number: 409,
			pull: firstSourcePull{
				title: "feat: the work", branch: "topic",
				commits: []string{"Keep the " + bystander + " rows", "Do the work\n\nDispatch:\t" + own},
			},
			want: own, from: sourceCommitMessage, readsCommits: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantAttributedEachWay(t, ctx, pool, issues, tc)
		})
	}
}

func TestBothTrailerIssuesSeeTheSamePullRequest(t *testing.T) {
	fastPageRetries(t)
	pool, ctx := deliveryTestPool(t)
	issues := seedFirstSourceIssues(t, ctx, pool)
	weaker := seedGadgetsIssue(t, ctx, pool, 648)
	trailers := "Dispatch: " + issues.own + "\nDispatch: " + issues.bystander
	for _, tc := range []struct {
		number     int
		body       string
		commits    []string
		wantSecond bool
	}{
		{410, trailers, []string{"Work\n\nDispatch: " + weaker}, true},
		{411, "Dispatch: " + issues.own, []string{"Work\n\nDispatch: " + weaker}, false},
		{412, "", []string{"Work\n\n" + trailers}, true},
	} {
		pull := firstSourcePull{title: "feat: the work", body: tc.body, branch: "topic", commits: tc.commits, merged: true}
		attributeEachWay(t, ctx, pool, tc.number, pull)
		reads, err := unrenamed().ListPullRequestsOfIssues(ctx, pool, []string{issues.own, issues.bystander, weaker})
		if err != nil {
			t.Fatal(err)
		}
		timeline := map[string]int{}
		for _, read := range reads {
			if read.Repo == "acme/gadgets" && read.Number == tc.number && read.IssueKey != nil {
				timeline[*read.IssueKey]++
			}
		}
		for _, entry := range []struct {
			key  string
			want bool
		}{
			{issues.own, true}, {issues.bystander, tc.wantSecond}, {weaker, false},
		} {
			if got := headSetHolds(t, ctx, pool, entry.key, tc.number); got != entry.want {
				t.Errorf("issue %s compares with #%d: %v, want %v", entry.key, tc.number, got, entry.want)
			}
			if n := timeline[entry.key]; (n == 1) != entry.want || n > 1 {
				t.Errorf("issue %s has %d timeline rows for #%d, want one: %v", entry.key, n, tc.number, entry.want)
			}
		}
	}
}

// TestATruncatedEnvelopeBodyIsNoSourceOfTheAttribution: a `pull_request` envelope carries only the
// first part of a long body, as the listener's normalizer cuts it (envelopePayload), so a trailer
// past the cut is not in it. Under the first-source walk a mention before the cut would decide: an
// unrelated issue of this repository would be credited, or an issue of another repository would
// credit nobody. This build's intake writes no fact of the envelope: it reads the pull request
// from GitHub and stores the whole body as the texts the statement reads
// (recordPullRequestHead, storePullRequestFacts), so the cut body is no source at all, and the
// trailer past the cut credits the pull request at the envelope's own event.
//
// The rows from 415 are a pull request that a read credited, whose long body was then edited, and
// whose edit and merge arrived cut. Each merge stores the pull request's timeline row too
// (completePullRequest), and the two rows must agree after a pass.
func TestATruncatedEnvelopeBodyIsNoSourceOfTheAttribution(t *testing.T) {
	fastPageRetries(t)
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
			pull := firstSourcePull{title: "feat: the work", body: tc.earlier, branch: "topic", commits: []string{"Do the work"}}
			fake := newFakeGitHub(t)
			serveFirstSourcePull(t, fake, tc.number, &pull)
			client := fake.newTestClient()
			if tc.earlier != "" {
				if _, _, err := unrenamed().RefreshPullRequestHead(ctx, pool, client, nil, "acme/gadgets", tc.number, time.Now()); err != nil {
					t.Fatalf("read #%d before its edit: %v", tc.number, err)
				}
				read := readHead(t, unrenamed(), ctx, pool, "acme/gadgets", tc.number)
				if creditedTo(read.IssueKey) != issues.bystander || read.CheckedAt == nil {
					t.Fatalf("the read before the edit left #%d credited to %q and read at %v, want %s and read", tc.number, creditedTo(read.IssueKey), read.CheckedAt, issues.bystander)
				}
			}

			pull.body = tc.body
			intake := newIntake(tuningFor(t), nil, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), nil, unrenamed())
			settings := DeliverySettings{DeployRepo: "acme/widgets", PopulationAuthors: []string{"octocat"}}
			for minute, action := range tc.actions {
				pull.merged, pull.updated = action == "closed", fmt.Sprintf("2026-11-28T12:%02d:00Z", 58+minute)
				payload := firstSourceEnvelope(t, "acme/gadgets", tc.number, action, pull)
				if kept := utf8.RuneCountInString(payload["body"]); kept >= utf8.RuneCountInString(pull.body) {
					t.Fatalf("the %s envelope of #%d kept %d runes of a %d-rune body, want it cut: lengthen the body past the envelope's cap",
						action, tc.number, kept, utf8.RuneCountInString(pull.body))
				}
				wrote, err := intake.handlePullRequestEnvelope(ctx, &settings, payload)
				if err != nil || wrote != pull.merged {
					t.Fatalf("handle the %s envelope of #%d = stored a timeline row %v, %v; want %v, nil", action, tc.number, wrote, err, pull.merged)
				}
			}
			fromEnvelopes := readHead(t, unrenamed(), ctx, pool, "acme/gadgets", tc.number)
			if creditedTo(fromEnvelopes.IssueKey) != issues.own || fromEnvelopes.AttributionSource != string(sourceTitleBody) {
				t.Errorf("the envelopes left #%d credited to %q from %q, want %s from the whole body's trailer: the intake reads the pull request, not the envelope's cut body",
					tc.number, creditedTo(fromEnvelopes.IssueKey), fromEnvelopes.AttributionSource, issues.own)
			}
			if _, err := unrenamed().SyncAttributions(ctx, pool); err != nil {
				t.Fatalf("write the issue of every stored pull request: %v", err)
			}
			if !pull.merged {
				return
			}
			if timeline := timelineIssueOf(t, ctx, pool, "acme/gadgets", tc.number); timeline != issues.own {
				t.Errorf("#%d's timeline row, which its merge stored, is credited to %q and its results row to %s: both read the whole body",
					tc.number, timeline, issues.own)
			}
		})
	}
}

// TestAStoredRowCreditedByAMergeCommitsProseIsTakenFromThatIssue: a results row rule 8 credited to
// the issue a merge commit mentions is credited to nobody at the next read of the statement, and a
// pass records the move on the issue it left. The row holds the texts its read of GitHub stored,
// so no read of GitHub is needed: the statement reads those texts under the rule of this build.
func TestAStoredRowCreditedByAMergeCommitsProseIsTakenFromThatIssue(t *testing.T) {
	for _, state := range []string{"open", "merged"} {
		t.Run(state, func(t *testing.T) {
			fastPageRetries(t)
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
			broker := events.NewBroker()

			// The row as rule 8 left it: the texts of a read of GitHub, with the issue that rule
			// credited stored on the row and the rule stamped.
			if _, _, err := unrenamed().RefreshPullRequestHead(ctx, pool, fake.newTestClient(), nil, "acme/gadgets", number, time.Now()); err != nil {
				t.Fatalf("read #%d: %v", number, err)
			}
			if _, err := pool.Exec(ctx, `
				update pull_request_heads set state = $2, issue_key = $3, attribution_source = 'commit_message', attribution_rule = 8
				where repo = 'acme/gadgets' and number = $1`, number, state, issues.bystander); err != nil {
				t.Fatalf("store the row rule 8 left: %v", err)
			}

			head := readHead(t, unrenamed(), ctx, pool, "acme/gadgets", number)
			if head.IssueKey != nil || head.AttributionSource != string(sourceNone) {
				t.Fatalf("the %s row reads as %s from %q, want nobody from %q: its first naming source names an issue of another repository",
					state, creditedTo(head.IssueKey), head.AttributionSource, sourceNone)
			}
			if headSetHolds(t, ctx, pool, issues.bystander, number) {
				t.Fatalf("%s's head set still holds #%d", issues.bystander, number)
			}
			if _, err := unrenamed().SyncAttributions(ctx, pool); err != nil {
				t.Fatalf("write the issue of every stored pull request: %v", err)
			}
			if _, err := unrenamed().AppendAttributionEvents(ctx, pool, broker); err != nil {
				t.Fatalf("append the events of the queued moves: %v", err)
			}
			if stored := storedAttributionOf(t, ctx, pool, "acme/gadgets", number); stored != "nobody by none" {
				t.Fatalf("the %s row after a pass stores %q, want %q", state, stored, "nobody by none")
			}
			left := attributionEvents(t, ctx, pool, issues.bystander)
			if len(left) != 1 || left[0].Payload.From == nil || *left[0].Payload.From != issues.bystander || left[0].Payload.To != nil {
				t.Fatalf("%s carries %+v, want one event that leaves it credited to nobody", issues.bystander, left)
			}
		})
	}
}
