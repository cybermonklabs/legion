package mergewindow_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// The window reads a pull request's issue in one of two ways: from the head row the attribution
// writes (delivery.Attributor.LoadWindowSnapshot), or, in a repository where the merge bot reads
// claims, from the pull request's explicit claim (LoadEveryWindowSnapshot, through the claims
// resolver merge_bot_claimed_issue). Its check is public, so in both ways a key that names no
// issue and a key of an issue the pull request's repository does not hold must give one answer:
// the same issue, or none, and the same check, byte for byte. Only an issue's exact external link
// to the pull request attributes it to an issue of another repository.
//
// ACME-1 resolves to the pull request's repository. OTHER-7, where a case writes it, is an issue
// of a private project whose default repository is another one.

const (
	keyAnswerOwn       = "ACME-1"
	keyAnswerOther     = "OTHER-7"
	keyAnswerElsewhere = "o/elsewhere"
	keyAnswerHead      = "<head>"
)

// keyAnswerRig is the window over pull request #1 of mergewindowtest.Repo in one of the two ways
// (claims), with the merge bot's view of it where it reads claims (newVerdictRig).
type keyAnswerRig struct {
	*verdictRig
	claims bool
	head   string
}

func newKeyAnswerRig(t *testing.T, claims bool) *keyAnswerRig {
	t.Helper()
	r := newVerdictRig(t)
	if !claims {
		attributor := delivery.NewAttributor()
		r.h.Evaluator.Bot, r.h.Evaluator.ClaimRepos = nil, nil
		r.h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
			return attributor.LoadWindowSnapshot(ctx, r.h.Store.Pool, repo, now)
		}
	}
	r.issue(keyAnswerOwn, "ACME", 1, "A")
	r.h.Exec(`insert into projects (key, name, default_assignee, default_repo, visibility) values ('OTHER', 'OTHER', 'alice', $1, 'private')`,
		keyAnswerElsewhere)
	r.h.GitHub.ServePullReads()
	return &keyAnswerRig{verdictRig: r, claims: claims}
}

// other writes OTHER-7, the issue of another repository's private project.
func (r *keyAnswerRig) other() {
	r.issue(keyAnswerOther, "OTHER", 1, "B")
}

// keyAnswerPull is what #1 says of itself: its branch, title, body and commit messages, which the
// attribution reads, the key its body's standalone Dispatch line claims ("" for none), which the
// claims read, and the issue whose exact external link is its URL ("" for none), which both read.
type keyAnswerPull struct {
	branch, title, body, claim, linkedBy string
	commits                              []string
}

// open opens #1 as pull says, approved at a head whose checks passed and which GitHub answers
// mergeable. The attribution then reads it from GitHub (RefreshPullRequestHead), and where the
// window reads claims, the claim of its body is stored at the head row that read wrote, as the
// merge bot's read of the body stores it.
func (r *keyAnswerRig) open(t *testing.T, pull keyAnswerPull) {
	t.Helper()
	r.head = r.h.Commit(r.base, "#1 edits s.txt", map[string]string{"s.txt": "#1\n"})
	r.h.Open(1, "", r.head, pull.branch, "main")
	r.h.GitHub.Edit(1, func(p *mergewindowtest.Pull) {
		p.Title, p.Body, p.Commits, p.Mergeable = pull.title, pull.body, pull.commits, mergewindow.MergeableYes
	})
	r.h.Settle(1, r.head)
	r.h.Approve(1, r.head)
	if pull.linkedBy != "" {
		r.h.Exec(`insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			pull.linkedBy, "https://github.com/"+mergewindowtest.Repo+"/pull/1")
	}
	r.attribute(t)
	if r.claims {
		r.h.Exec(`insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
			select repo, number, head_sha, event_at, $2, true from pull_request_heads where repo = $1 and number = 1`,
			mergewindowtest.Repo, pull.claim)
	}
}

// attribute is the attribution's read of #1 from GitHub, as the reconcile's refresh of a head row
// makes it.
func (r *keyAnswerRig) attribute(t *testing.T) {
	t.Helper()
	if err := delivery.NewAttributor().RefreshPullRequestHead(t.Context(), r.h.Store.Pool, r.h.GitHubClient(), nil, nil,
		mergewindowtest.Repo, 1, time.Now()); err != nil {
		t.Fatalf("the attribution's read of #1: %v", err)
	}
}

// keyAnswer is what one pass answered of #1: where the window reads the attribution, the issue its
// head row names ("" for none; the claims read ranks by the claim, not the head row); the rank the
// window read for it; the merge bot's readiness of it where the window reads claims; and the check
// posted last at its head, with that head written as keyAnswerHead: each rig makes its commit at
// the second it runs, so two rigs' heads differ.
type keyAnswer struct {
	headIssue string
	rank      mergewindow.DeliveryRank
	ready     mergebot.Readiness
	run       mergewindowtest.PostedCheckRun
}

// pass reads GitHub and runs one pass of the evaluator, and answers what that pass answered of #1.
func (r *keyAnswerRig) pass(t *testing.T) keyAnswer {
	t.Helper()
	r.verdictRig.pass(true)
	var answer keyAnswer
	if !r.claims {
		var issue *string
		if err := r.h.Store.Pool.QueryRow(t.Context(), `select issue_key from pull_request_heads where repo = $1 and number = 1`,
			mergewindowtest.Repo).Scan(&issue); err != nil {
			t.Fatalf("read #1's head row: %v", err)
		}
		if issue != nil {
			answer.headIssue = *issue
		}
	}
	_, snapshot := r.last(t)
	at := slices.IndexFunc(snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 1 })
	if at < 0 {
		t.Fatal("#1 is not in the snapshot")
	}
	pr := snapshot.PullRequests[at]
	answer.rank = pr.Rank
	if r.claims {
		answer.ready = mergebot.Ready(pr, mergewindow.Admission{Kind: mergewindow.Free}, mergebot.IssueResults{Read: true},
			snapshot.RequiredChecks, snapshot.DefaultBranch, snapshot.ApprovalCheck)
	}
	run, ok := r.h.GitHub.LatestCheckRun(r.head)
	if !ok {
		t.Fatalf("no check run was posted at #1's head %s", r.head)
	}
	run.Summary = strings.ReplaceAll(strings.ReplaceAll(run.Summary, r.head, keyAnswerHead), r.head[:7], keyAnswerHead)
	answer.run = run
	return answer
}

// rankFacts is what a rank says of a pull request's issue, without the times its issues were made
// at, which two databases do not share.
type rankFacts struct {
	known, hasIssue                   bool
	unread, issue, project, boardRank string
}

func rankFactsOf(r mergewindow.DeliveryRank) rankFacts {
	return rankFacts{known: r.Known, hasIssue: r.HasIssue, unread: r.Unread, issue: r.IssueKey, project: r.Project, boardRank: r.BoardRank}
}

// requireSameAnswer fails the test unless the two answers credit the same issue, read the same
// rank and readiness, and post the same check, byte for byte but for the rig's own head.
func requireSameAnswer(t *testing.T, missing, hidden keyAnswer) {
	t.Helper()
	if missing.headIssue != hidden.headIssue {
		t.Errorf("the head row credits %q for a key that names no issue and %q for a key of an issue of another repository",
			missing.headIssue, hidden.headIssue)
	}
	if missingRank, hiddenRank := rankFactsOf(missing.rank), rankFactsOf(hidden.rank); missingRank != hiddenRank {
		t.Errorf("the window reads the rank %+v for a key that names no issue and %+v for a key of an issue of another repository",
			missingRank, hiddenRank)
	}
	if missing.ready != hidden.ready {
		t.Errorf("the merge bot's readiness is %+v for a key that names no issue and %+v for a key of an issue of another repository",
			missing.ready, hidden.ready)
	}
	for _, field := range []struct{ name, missing, hidden string }{
		{"title", missing.run.Title, hidden.run.Title},
		{"conclusion", missing.run.Conclusion, hidden.run.Conclusion},
		{"summary", missing.run.Summary, hidden.run.Summary},
	} {
		if field.missing != field.hidden {
			t.Errorf("the check's %s differs.\nA key that names no issue:\n%s\nA key of an issue of another repository:\n%s",
				field.name, field.missing, field.hidden)
		}
	}
}

// keyAnswerModes are the two ways the window reads a pull request's issue.
var keyAnswerModes = []struct {
	name   string
	claims bool
}{{"attribution", false}, {"claims", true}}

// TestAKeyOfAnIssueOfAnotherRepositoryAnswersAsAKeyThatNamesNoIssue: in each place #1 names
// OTHER-7, where OTHER-7 names no issue and where it is an issue of another repository's private
// project, #1 gets one answer: the same issue, rank and merge bot readiness, and the same check,
// byte for byte. A branch name or prose that names OTHER-7 is passed over to ACME-1, the issue of
// #1's own repository a lower source names. A `Dispatch:` trailer of the body or of a commit stops
// the walk at OTHER-7 either way, so #1 has no issue though its title names ACME-1. A claim of
// OTHER-7 is a complete read that found no claim #1 can take, and the merge bot leaves #1 out for
// it either way. Before the change each place told the two keys apart: the attribution stopped at
// an issue of another repository's branch key, mention or trailer and went on past a key that
// names no issue, and the claims read took an issue of another repository and named it as an
// issue of a private project.
func TestAKeyOfAnIssueOfAnotherRepositoryAnswersAsAKeyThatNamesNoIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		claims bool
		pull   keyAnswerPull
		issue  string
	}{
		{"a branch name", false, keyAnswerPull{branch: keyAnswerOther + "-widgets", title: "feat: " + keyAnswerOwn + " widgets"}, keyAnswerOwn},
		{"prose", false, keyAnswerPull{branch: "widgets", title: "feat: " + keyAnswerOther + " widgets", commits: []string{"Follow " + keyAnswerOwn}}, keyAnswerOwn},
		{"a body trailer", false, keyAnswerPull{branch: "widgets", title: "feat: " + keyAnswerOwn + " widgets", body: "Dispatch: " + keyAnswerOther}, ""},
		{"a commit trailer", false, keyAnswerPull{branch: "widgets", title: "feat: " + keyAnswerOwn + " widgets", commits: []string{"Do the work\n\nDispatch: " + keyAnswerOther}}, ""},
		{"a claim", true, keyAnswerPull{branch: "widgets", title: "feat: widgets", claim: keyAnswerOther}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			missing := newKeyAnswerRig(t, tc.claims)
			missing.open(t, tc.pull)
			hidden := newKeyAnswerRig(t, tc.claims)
			hidden.other()
			hidden.open(t, tc.pull)
			missingAnswer, hiddenAnswer := missing.pass(t), hidden.pass(t)
			requireSameAnswer(t, missingAnswer, hiddenAnswer)
			rank, summary := hiddenAnswer.rank, "#1 (no Dispatch issue;"
			if tc.issue != "" {
				summary = "#1 (" + tc.issue + " at board rank A;"
			}
			if !rank.Known || rank.HasIssue != (tc.issue != "") || rank.IssueKey != tc.issue {
				t.Errorf("#1 is ranked %+v; want ranked by %q", rank, tc.issue)
			}
			if !tc.claims && hiddenAnswer.headIssue != tc.issue {
				t.Errorf("#1's head row credits %q; want %q", hiddenAnswer.headIssue, tc.issue)
			}
			if tc.claims && hiddenAnswer.ready.Reason != mergebot.LeftOutDispatchClaimUnknownIssue {
				t.Errorf("the merge bot's readiness of #1 is %+v; want it left out as %s", hiddenAnswer.ready, mergebot.LeftOutDispatchClaimUnknownIssue)
			}
			if !strings.Contains(hiddenAnswer.run.Summary, summary) {
				t.Errorf("#1's check does not read %q:\n%s", summary, hiddenAnswer.run.Summary)
			}
		})
	}
}

// TestOnlyAnExactLinkAttributesAPullRequestToAnIssueOfAnotherRepository: OTHER-7 is an issue of
// another repository. Where it links #1's URL, #1 is ranked by it, in both ways, and its check
// names it as an issue of a private project; where #1's branch, title and claim only name it, #1
// has no issue; and where they name ACME-1, an issue of #1's own repository, #1 is ranked by
// ACME-1.
func TestOnlyAnExactLinkAttributesAPullRequestToAnIssueOfAnotherRepository(t *testing.T) {
	t.Parallel()
	for _, mode := range keyAnswerModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct {
				name    string
				pull    keyAnswerPull
				issue   string
				summary string
			}{
				{"an exact link", keyAnswerPull{branch: "widgets", title: "feat: widgets", linkedBy: keyAnswerOther},
					keyAnswerOther, "#1 (an issue of a private project;"},
				{"a bare key", keyAnswerPull{branch: keyAnswerOther + "-widgets", title: "feat: " + keyAnswerOther + " widgets", claim: keyAnswerOther},
					"", "#1 (no Dispatch issue;"},
				{"a bare key of the pull request's own repository", keyAnswerPull{branch: keyAnswerOwn + "-widgets", title: "feat: widgets", claim: keyAnswerOwn},
					keyAnswerOwn, "#1 (" + keyAnswerOwn + " at board rank A;"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					r := newKeyAnswerRig(t, mode.claims)
					r.other()
					r.open(t, tc.pull)
					answer := r.pass(t)
					if !answer.rank.Known || answer.rank.HasIssue != (tc.issue != "") || answer.rank.IssueKey != tc.issue {
						t.Errorf("#1 is ranked %+v; want ranked by %q", answer.rank, tc.issue)
					}
					if !strings.Contains(answer.run.Summary, tc.summary) {
						t.Errorf("#1's check does not read %q:\n%s", tc.summary, answer.run.Summary)
					}
				})
			}
		})
	}
}

// TestAStoredOpenPullRequestTakesTheAnswerAtTheNextPass: an open pull request whose stored answer
// told the two keys apart is corrected by the paths that already re-read it, with no event of its
// own. In the attribution, the head row a release before this one stored credited nobody for its
// branch's OTHER-7 under its older rule (attribution_rule 14); the reconcile offers the row again
// for that rule (ListStalePullRequestHeads), its read credits ACME-1, and the next pass posts the
// check a key that names no issue gets. In the claims read, #1's claim of OTHER-7 was taken while
// OTHER-7's project resolved to #1's repository; once the project's default repository is
// another, the next pass posts the check a claim of a key that names no issue gets.
func TestAStoredOpenPullRequestTakesTheAnswerAtTheNextPass(t *testing.T) {
	t.Parallel()
	pull := keyAnswerPull{branch: keyAnswerOther + "-widgets", title: "feat: " + keyAnswerOwn + " widgets", claim: keyAnswerOther}
	for _, mode := range keyAnswerModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			missing := newKeyAnswerRig(t, mode.claims)
			missing.open(t, pull)
			want := missing.pass(t)

			r := newKeyAnswerRig(t, mode.claims)
			r.other()
			if mode.claims {
				r.h.Exec(`update projects set default_repo = $1 where key = 'OTHER'`, mergewindowtest.Repo)
				r.open(t, pull)
				if before := r.pass(t); !before.rank.HasIssue || before.rank.IssueKey != keyAnswerOther {
					t.Fatalf("while OTHER-7 resolves to #1's repository, #1 is ranked %+v; want ranked by its claim", before.rank)
				}
				r.h.Exec(`update projects set default_repo = $1 where key = 'OTHER'`, keyAnswerElsewhere)
			} else {
				r.open(t, pull)
				r.h.Exec(`update pull_request_heads set issue_key = null, attribution_source = 'none', attribution_rule = 14
					where repo = $1 and number = 1`, mergewindowtest.Repo)
				if before := r.pass(t); before.rank.HasIssue {
					t.Fatalf("the stored row ranks #1 by %+v; want no issue, as the older rule stored it", before.rank)
				}
				stale, err := delivery.ListStalePullRequestHeads(t.Context(), r.h.Store.Pool, delivery.PullRequestHeadBatch)
				if err != nil {
					t.Fatalf("list the stale head rows: %v", err)
				}
				if !slices.ContainsFunc(stale, func(head delivery.PullRequestHead) bool { return head.Number == 1 }) {
					t.Fatalf("the reconcile does not offer #1's row, stored under an older rule, again: %+v", stale)
				}
				r.attribute(t)
			}
			requireSameAnswer(t, want, r.pass(t))
		})
	}
}
