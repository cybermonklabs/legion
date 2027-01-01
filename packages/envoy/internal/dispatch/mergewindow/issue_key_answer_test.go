package mergewindow_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

const (
	keyAnswerOwn       = "ACME-1"
	keyAnswerOther     = "OTHER-7"
	keyAnswerElsewhere = "o/elsewhere"
	keyAnswerHead      = "<head>"
)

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

func (r *keyAnswerRig) other() {
	r.issue(keyAnswerOther, "OTHER", 1, "B")
}

type keyAnswerPull struct {
	branch, title, body, claim, linkedBy string
	commits                              []string
}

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

func (r *keyAnswerRig) attribute(t *testing.T) {
	t.Helper()
	if err := delivery.NewAttributor().RefreshPullRequestHead(t.Context(), r.h.Store.Pool, r.h.GitHubClient(), nil, nil,
		mergewindowtest.Repo, 1, time.Now()); err != nil {
		t.Fatalf("the attribution's read of #1: %v", err)
	}
}

type keyAnswer struct {
	headIssue string
	rank      mergewindow.DeliveryRank
	ready     mergebot.Readiness
	run       mergewindowtest.PostedCheckRun
}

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
			snapshot.DefaultBranch, mergewindow.BaseHeads(snapshot)[pr.BaseRef], 0)
	}
	run, ok := r.h.GitHub.LatestCheckRun(r.head)
	if !ok {
		t.Fatalf("no check run was posted at #1's head %s", r.head)
	}
	run.Summary = strings.ReplaceAll(strings.ReplaceAll(run.Summary, r.head, keyAnswerHead), r.head[:7], keyAnswerHead)
	answer.run = run
	return answer
}

type rankFacts struct {
	known, hasIssue                   bool
	unread, issue, project, boardRank string
}

func rankFactsOf(r mergewindow.DeliveryRank) rankFacts {
	return rankFacts{known: r.Known, hasIssue: r.HasIssue, unread: r.Unread, issue: r.IssueKey, project: r.Project, boardRank: r.BoardRank}
}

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

var keyAnswerModes = []struct {
	name   string
	claims bool
}{{"attribution", false}, {"claims", true}}

// TestAKeyOfAnIssueOfAnotherRepositoryAnswersAsAKeyThatNamesNoIssue: in each place #1 names
// OTHER-7, where OTHER-7 names no issue and where it is an issue of another repository's private
// project, #1 gets one answer: the same issue, rank and merge bot readiness, and the same check,
// byte for byte. A branch name or prose that names OTHER-7 is passed over to ACME-1, the issue of
// #1's own repository a lower source names. The title's own issue wins over a body or commit
// trailer. Without that title, neither an unknown nor a foreign trailer credits an issue.
// A claim of OTHER-7 is a complete read that found no claim #1 can take, and the merge bot
// leaves #1 out for it either way.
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
		{"a body trailer below a title", false, keyAnswerPull{branch: "widgets", title: "feat: " + keyAnswerOwn + " widgets", body: "Dispatch: " + keyAnswerOther}, keyAnswerOwn},
		{"a commit trailer below a title", false, keyAnswerPull{branch: "widgets", title: "feat: " + keyAnswerOwn + " widgets", commits: []string{"Do the work\n\nDispatch: " + keyAnswerOther}}, keyAnswerOwn},
		{"a body trailer alone", false, keyAnswerPull{branch: "widgets", title: "feat: widgets", body: "Dispatch: " + keyAnswerOther}, ""},
		{"a commit trailer alone", false, keyAnswerPull{branch: "widgets", title: "feat: widgets", commits: []string{"Do the work\n\nDispatch: " + keyAnswerOther}}, ""},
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
			rank, summary := hiddenAnswer.rank, "#1 (no public Dispatch issue;"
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

// TestAnUnreadClaimOfAnIssueOfAnotherRepositoryIsNoPartOfThatIssuesGate: in claims mode the gate
// of an issue places the open heads its claims propose (delivery.MergeBotClaimedHeads), and keeps
// a head whose claim is unread, since that read may yet find the claim. #2 is OTHER-7's by its
// exact link. #1's body claims OTHER-7, an issue of another repository, and its claim is unread.
// A claim proposes a head only where its issue resolves to the head's repository, as the claims
// read takes it, so OTHER-7's gate holds #2 alone. The control moves OTHER-7's project to #1's
// repository: the claim then proposes #1, so the gate holds both.
func TestAnUnreadClaimOfAnIssueOfAnotherRepositoryIsNoPartOfThatIssuesGate(t *testing.T) {
	t.Parallel()
	r := newKeyAnswerRig(t, true)
	r.other()
	r.open(t, keyAnswerPull{branch: "widgets", title: "feat: widgets", claim: keyAnswerOther})
	r.h.Exec(`update pull_request_heads set checked_at = null where repo = $1 and number = 1`, mergewindowtest.Repo)
	head2 := r.h.Commit(r.base, "#2 edits t.txt", map[string]string{"t.txt": "#2\n"})
	r.h.OpenLinked(2, keyAnswerOther, head2, "b2", "main")
	gate := func() []int {
		t.Helper()
		heads, err := delivery.MergeBotClaimedHeads(t.Context(), r.h.Store.Pool, mergewindowtest.Repo, keyAnswerOther, 2, nil)
		if err != nil {
			t.Fatalf("read %s's gate: %v", keyAnswerOther, err)
		}
		numbers := make([]int, len(heads))
		for i, head := range heads {
			numbers[i] = head.Number
		}
		return numbers
	}
	if got := gate(); !slices.Equal(got, []int{2}) {
		t.Errorf("%s's gate holds %v; want #2 alone, since #1's unread claim names an issue of another repository", keyAnswerOther, got)
	}
	r.h.Exec(`update projects set default_repo = $1 where key = 'OTHER'`, mergewindowtest.Repo)
	if got := gate(); !slices.Equal(got, []int{1, 2}) {
		t.Errorf("once %s resolves to #1's repository, its gate holds %v; want #1 and #2", keyAnswerOther, got)
	}
}

// TestOnlyAnExactLinkAttributesAPullRequestToAnIssueOfAnotherRepository: OTHER-7 is an issue of
// another repository. Where it links #1's URL, #1 is ranked by it, in both ways, though its check
// on this public repository names no public issue, OTHER-7 being of a private project; where #1's
// branch, title and claim only name it, #1 has no issue; and where they name ACME-1, an issue of
// #1's own repository, #1 is ranked by ACME-1.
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
					keyAnswerOther, "#1 (no public Dispatch issue;"},
				{"a bare key", keyAnswerPull{branch: keyAnswerOther + "-widgets", title: "feat: " + keyAnswerOther + " widgets", claim: keyAnswerOther},
					"", "#1 (no public Dispatch issue;"},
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

// TestOnAPublicRepositoryTheInformationReadsAPrivateIssueAsNoIssue: the information names a
// conflict only with a pull request of higher rank that has a public Dispatch issue. On a public
// repository it compares ranks as if an issue of a private project were no issue, for the pull
// request it judges and for a rank that a layer above lends. So each window below, built once with
// an issue of a private project and once with no issue, gives the same information, byte for byte,
// and where the other pull request varies, neither shows it, even under a public lender above #1.
// The controls: with a public issue in place, the other pull request is named, and the rows of the
// judged pull request show information.
func TestOnAPublicRepositoryTheInformationReadsAPrivateIssueAsNoIssue(t *testing.T) {
	t.Parallel()
	private := func(place int) mergewindow.DeliveryRank {
		own := deliveryrank.Base{Issue: fmt.Sprintf("PRIV-%d", place), Project: "PRIV", Board: fmt.Sprintf("%04d", place), Private: true}
		return rankOf(own, own)
	}
	none := mergewindow.DeliveryRank{Known: true}
	for _, row := range []struct {
		name   string
		build  func(mergewindow.DeliveryRank) mergewindow.Snapshot
		public mergewindow.DeliveryRank
		shown  bool
	}{
		{name: "the other pull request's issue", build: func(r mergewindow.DeliveryRank) mergewindow.Snapshot {
			return window(pull(1, issueAt("ACME", 20)), pull(2, r, failedChecks))
		}, public: issueAt("ACME", 15)},
		{name: "the other pull request's issue, under a public lender", build: func(r mergewindow.DeliveryRank) mergewindow.Snapshot {
			return window(pull(1, issueAt("ACME", 20)), pull(2, r, failedChecks), pull(3, issueAt("ACME", 10), layerOf(2, "b2")))
		}, public: issueAt("ACME", 25)},
		{name: "the judged pull request's issue", build: func(r mergewindow.DeliveryRank) mergewindow.Snapshot {
			return window(pull(1, r), pull(2, issueAt("ACME", 10), failedChecks))
		}, shown: true},
		{name: "the judged pull request's issue, under a public lender", build: func(r mergewindow.DeliveryRank) mergewindow.Snapshot {
			return window(pull(1, r), pull(2, issueAt("ACME", 10), failedChecks), pull(4, issueAt("ACME", 15), layerOf(1, "b1")))
		}, shown: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			information := func(r mergewindow.DeliveryRank) (string, []mergewindow.InformationConflict) {
				s := row.build(r)
				h, v := verdictOf(t, mergewindow.EvaluateInformed(s, answer(s), informedOf(s, edge{headOf(1), headOf(2)})).Heads, 1)
				var sentences []string
				for _, line := range strings.Split(h.Summary, "\n") {
					if k := strings.Index(line, "As information only:"); k >= 0 {
						sentences = append(sentences, line[k:])
					}
				}
				return strings.Join(sentences, "\n"), v.Information
			}
			if row.public.Known {
				if text, _ := information(row.public); !strings.Contains(text, "#2 (") {
					t.Fatalf("control: with a public issue, the information %q does not name #2", text)
				}
			}
			withPrivate, privateConflicts := information(private(1))
			withNone, noneConflicts := information(none)
			if withPrivate != withNone || len(privateConflicts) != len(noneConflicts) {
				t.Fatalf("the information differs.\nAn issue of a private project (%d conflicts):\n%s\nNo issue (%d conflicts):\n%s",
					len(privateConflicts), withPrivate, len(noneConflicts), withNone)
			}
			if shown := withNone != ""; shown != row.shown || len(noneConflicts) > 0 != row.shown {
				t.Fatalf("the information is %q, of the conflicts %+v; want information shown %t", withNone, noneConflicts, row.shown)
			}
		})
	}
}

// TestWhenAnIssueTurnsPrivateTheNextPassDropsItsConflictFromTheInformation: #1, of higher rank and
// not ready, conflicts with the ready #2, so #2's check names #1 as information only while #1's
// issue is of a public project; that is the control. After #1's project turns private, the next
// pass posts #2's check again, and it names no conflict as information.
func TestWhenAnIssueTurnsPrivateTheNextPassDropsItsConflictFromTheInformation(t *testing.T) {
	t.Parallel()
	r := newVerdictRig(t)
	r.issue("HIDE-1", "HIDE", 1, "A")
	r.open(1, "HIDE-1", false, "s.txt")
	r.issue("ACME-2", "ACME", 1, "B")
	lower := r.open(2, "ACME-2", true, "s.txt")
	r.pass(true)
	requireInformation(t, r, "the pass while #1's issue is public", 2, lower, 1, "s.txt")
	r.h.Exec(`update projects set visibility = 'private' where key = 'HIDE'`)
	r.pass(false)
	requireFreeCheck(t, r, "the pass after #1's issue turned private", 2, lower)
	run, _ := r.h.GitHub.LatestCheckRun(lower)
	if v, _ := r.verdict(t, 2); len(v.Information) > 0 || strings.Contains(run.Summary, informationWords) || strings.Contains(run.Summary, "#1 (") {
		t.Fatalf("after #1's issue turned private, #2's verdict gives the information conflicts %+v and its check says:\n%s\nwant no information", v.Information, run.Summary)
	}
}

// TestOnAPublicRepositoryAPrivateProjectsIssueReadsAsNoPublicIssue: #1's branch names PRIV-7. In
// one database PRIV-7 is no issue; in the other it is an issue of the private project PRIV, whose
// default repository is #1's own, so the attribution credits #1 to it. On a public repository the
// check is the same, byte for byte, in both and says no public Dispatch issue, while the head rows
// differ. The control runs the same two on a private repository: there the check says which it
// is, an issue of a private project or no Dispatch issue.
func TestOnAPublicRepositoryAPrivateProjectsIssueReadsAsNoPublicIssue(t *testing.T) {
	t.Parallel()
	const key = "PRIV-7"
	pull := keyAnswerPull{branch: key + "-widgets", title: "feat: widgets"}
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("private=%t", private), func(t *testing.T) {
			t.Parallel()
			missing := newKeyAnswerRig(t, false)
			missing.h.SetPrivate(private)
			missing.open(t, pull)
			attributed := newKeyAnswerRig(t, false)
			attributed.h.SetPrivate(private)
			attributed.h.Exec(`insert into projects (key, name, default_assignee, default_repo, visibility) values ('PRIV', 'PRIV', 'alice', $1, 'private')`,
				mergewindowtest.Repo)
			attributed.issue(key, "PRIV", 1, "C")
			attributed.open(t, pull)
			missingAnswer, attributedAnswer := missing.pass(t), attributed.pass(t)
			if missingAnswer.headIssue != "" || attributedAnswer.headIssue != key {
				t.Fatalf("the head rows credit %q and %q; want nobody where %s is no issue and %s where it is one",
					missingAnswer.headIssue, attributedAnswer.headIssue, key, key)
			}
			if !private {
				for _, field := range []struct{ name, missing, attributed string }{
					{"title", missingAnswer.run.Title, attributedAnswer.run.Title},
					{"conclusion", missingAnswer.run.Conclusion, attributedAnswer.run.Conclusion},
					{"summary", missingAnswer.run.Summary, attributedAnswer.run.Summary},
				} {
					if field.missing != field.attributed {
						t.Errorf("on a public repository the check's %s differs.\nNo issue:\n%s\nAn issue of a private project:\n%s",
							field.name, field.missing, field.attributed)
					}
				}
				if !strings.Contains(attributedAnswer.run.Summary, "#1 (no public Dispatch issue;") {
					t.Errorf("#1's check does not say it has no public Dispatch issue:\n%s", attributedAnswer.run.Summary)
				}
				return
			}
			if !strings.Contains(attributedAnswer.run.Summary, "#1 (an issue of a private project;") ||
				!strings.Contains(missingAnswer.run.Summary, "#1 (no Dispatch issue;") {
				t.Errorf("on a private repository the checks read\n%s\nand\n%s\nwant an issue of a private project and no Dispatch issue",
					attributedAnswer.run.Summary, missingAnswer.run.Summary)
			}
		})
	}
}
