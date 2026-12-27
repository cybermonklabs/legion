package delivery

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/attributiontext"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/distinct"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AttributionRuleVersion names the rule this build judges a pull request by: the first source, of
// the five above, that names an issue as above, and of that source's issues the first whose issue
// resolves to the repository the pull request is in. pull_request_heads.attribution_rule records
// the rule that last judged a row, and the reconcile re-judges an open or merged row once when the
// rule that judged it is older than this one (ListStalePullRequestHeads, pull_request_heads.go).
// 0 is what a row written before that column has: the rule that took the first candidate
// outright, whatever repository its issue resolved to. 1 held every candidate to the pull request's
// repository and ranked the title and the body first. 2 is the order above, with the two links and
// the head branch over the title and the body. 6 is the rule of 2, with each merged row's merge
// commit and merge time stored: raising it offers each merged row stored before once more, and
// that refresh stores both from GitHub's answer (RefreshPullRequestHead, headRow). It is 6, not 3,
// because cybermonklabs/legion#4230 numbers its own rules 3 to 5.
// 8 is the rule of 6 with a tie between candidates broken by issue key in byte order
// (collate "C"). It is 8, not 7, because cybermonklabs/legion#4230 numbers its own rule 7.
// 10 is the rule of 8 with the walk stopped at the first source that names an issue (above): where
// that source names no issue of the pull request's repository, nobody is credited rather than an
// issue a later source names, and the commit messages are read only where no earlier source names
// an issue; a `Dispatch:` trailer line ranks above every key its own source only mentions. It is
// 10, not 9, because cybermonklabs/legion#4230 numbers its own rule 9.
// 12 is the rule of 10 with a cited GitHub issue whose linking issue resolves to another
// repository, or to none, no candidate, so the walk goes on to the branch and the trailers: under
// 10 an edit that added a bare #N such an issue links moved a pull request to nobody. It is 12,
// not 11, because cybermonklabs/legion#4230 numbers its own rule 11.
// 14 is the rule of 12 with commit trailers above title and body mentions: quoted evidence in a
// body must not outrank a commit's own statement of its issue.
// 16 is the rule of 14 with one answer for a key that names no issue and a key of an issue of
// another repository: a branch's or a mention's key of such an issue is no candidate, so the walk
// goes on past it, and a trailer's key that names no issue is one, so the walk stops there and
// credits nobody. It is 16, not 15, because cybermonklabs/legion#4230 numbers its own rules odd.
//
// Raising this is how a later change to the attribution, or to what a merged row stores, reaches
// the rows already stored. Nothing else revisits every one — the reconcile reads an open or merged
// row a read has stamped again only when a write leaves it unread (ListStalePullRequestHeads), a
// merged row is written once more at most, and the walk of the stored rows (AttributePullRequests)
// judges only the delivery population's merged pull requests, from their stored inputs — so a
// change made without raising it leaves every other pull request judged before it by the rule of
// its day until its next event, and a merged one for good.
//
// A change that alters the keys a merged row stores (what attributionInputsFrom takes from the
// title, body, branch and commits) must also mark those stored inputs unread, as migration
// 20261128154633 did for the trailer keys and 20261215043907 for the head repository
// (deliverystore.AttributionInputsUnread). Without that, the head pass reads the head row under the new rule and
// moves it, with its events, and the walk then judges the old stored keys and moves it back, with
// its own; the head row now carries the new rule, so nothing reads it again.
// Two other stores of such inputs record the parser that read them instead, attributiontext.Version, and
// read as none at another: the commit keys a head write stores (pull_request_heads.commit_keys and
// commit_trailer_keys beside commit_keys_version, storedCommitKeys), and the body inputs a
// listener carries in a cut envelope (`body_inputs`, attributiontext.ParseBodyInputs). The digest of a
// read's other inputs (read_inputs_digest, readInputsDigest) folds the version in, so a digest of
// another version equals no event's. A change to the parser's readings raises attributiontext.Version, and those
// inputs are read again from GitHub rather than judged by this rule.
const AttributionRuleVersion = 18

func commitTrailerKeys(messages []string) []string {
	belows := make([]string, len(messages))
	for i, message := range messages {
		_, belows[i], _ = strings.Cut(message, "\n")
	}
	return attributiontext.TrailerKeys(belows...)
}

// attributionFacts is what the attribution reads of a pull request. body is the inputs the
// listener read from the whole body of an envelope whose body it cut (attributiontext.BodyInputs), which stand
// in for Body, nil where Body is the whole body; commits is the keys the commit messages at the head
// name as a write stored them (storedCommitKeys), which stand in for CommitMessages, nil where
// CommitMessages are the messages read.
type attributionFacts struct {
	Repo           string
	URL            string
	Title          string
	Body           string
	HeadRef        string
	CommitMessages []string
	body           *attributiontext.BodyInputs
	commits        *commitKeys
}

type commitKeys struct {
	keys, trailerKeys []string
}

func (f *attributionFacts) bodyInputs() attributiontext.BodyInputs {
	if f.body != nil {
		return *f.body
	}
	return attributiontext.ReadBody(f.Repo, f.Body)
}

func (f *attributionFacts) bodyTrailerLines() []string {
	if f.body != nil {
		return f.body.Trailers
	}
	return attributiontext.TrailerLines(f.Body)
}

func attributionInputsFrom(facts attributionFacts) deliverydata.AttributionInputs {
	body := facts.bodyInputs()
	titleAndBody := distinct.New()
	titleAndBody.Add(attributiontext.Keys(facts.Title)...)
	titleAndBody.Add(body.Keys...)
	inputs := deliverydata.AttributionInputs{
		TitleOnlyKeys:     attributiontext.Keys(facts.Title),
		TitleKeys:         titleAndBody.List(),
		CitedIssues:       body.Cites,
		BranchKeys:        attributiontext.Keys(strings.ToUpper(facts.HeadRef)),
		CommitKeys:        attributiontext.Keys(facts.CommitMessages...),
		BodyTrailerKeys:   attributiontext.TrailerKeys(body.Trailers...),
		CommitTrailerKeys: commitTrailerKeys(facts.CommitMessages),
	}
	if facts.commits != nil {
		inputs.CommitKeys, inputs.CommitTrailerKeys = facts.commits.keys, facts.commits.trailerKeys
	}
	return inputs
}

// readInputsDigest is the digest of the inputs other than the commits that a read of a pull
// request decides its issue from (pull_request_heads.read_inputs_digest): the keys of its title,
// of its title and body, of its branch and of its body's `Dispatch:` trailers, and the GitHub
// issues its body cites, as attributiontext.Version reads them. Two reads of one head and base with one
// digest differ at most in what Dispatch answers for those inputs, so an event whose digest is the
// one the row's read stored cannot change the issue that read decided (keptHeadRead).
func readInputsDigest(inputs deliverydata.AttributionInputs) string {
	encoded, _ := json.Marshal(struct {
		Version                                                 int
		TitleOnly, TitleAndBody, Cited, Branch, BodyTrailerKeys []string
	}{attributiontext.Version, inputs.TitleOnlyKeys, inputs.TitleKeys, inputs.CitedIssues, inputs.BranchKeys, inputs.BodyTrailerKeys})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// Attributor attributes pull requests to issues, writes the pull_request_heads rows, reads the
// heads an issue's results are compared with, its linked pull requests' included
// (linked_pull_requests.go), and loads the merge window's snapshot (LoadWindowSnapshot).
// NewAttributor builds its statements once. cmd/dispatch's main builds one Attributor and gives
// it to the delivery reconcile (NewReconcile), the intakes (StartIntakes) and the merge window
// (WindowReconcile.WithHeads, and its evaluator's LoadWindowSnapshot). The API builds its own
// (api.NewDeps). mergeWindow is the repositories the merge window runs for (WithMergeWindow),
// none by default, approvalCheck the window's approval check (WithApprovalCheck), none by
// default, and waits the clock its own reads wait on between a page's tries (WithPageWaits), the
// real clock by default.
type Attributor struct {
	mergeWindow        []string
	mergeBotClaims     []string
	approvalCheck      mergewindow.ApprovalCheck
	mergeableReadSince time.Time
	waits              pageClock
}

// NewAttributor is an Attributor with its statements built, whose own reads wait on the real clock.
func NewAttributor() *Attributor {
	return &Attributor{waits: clock.Real()}
}

// WithMergeWindow gives a the repositories the merge window runs for: the boot's
// DISPATCH_MERGE_WINDOW_REPOS, each `owner/name` lowercased, where the window runs, and none where
// it does not. They are the one list that says which open pull requests a link change owes the
// window a read of (QueueLinkedReads), so the API's Attributor and the process's own are given the
// same list (cmd/dispatch's main, api.NewDeps). It answers a.
func (a *Attributor) WithMergeWindow(repos []string) *Attributor {
	a.mergeWindow = slices.Clone(repos)
	return a
}

// WithMergeBotClaims gives the repositories where the window needs the current pull request body.
func (a *Attributor) WithMergeBotClaims(repos []string) *Attributor {
	a.mergeBotClaims = slices.Clone(repos)
	return a
}

func (a *Attributor) readsMergeBotClaims(repo string) bool {
	return slices.ContainsFunc(a.mergeBotClaims, func(configured string) bool { return strings.EqualFold(configured, repo) })
}

// WithPageWaits makes the reads a caller makes through a itself, which hold no pass's or intake's
// clock (ReadCommitPulls, ReadPullRequestHead, RefreshPullRequestHead and FreshPullRequestHead),
// wait on waits rather than on the real clock NewAttributor gives a. Only a test gives it one, a
// fake (clocktest.Fake) it moves past each wait, so a results read whose GitHub answers 502 spends
// its tries rather than their seconds; the waits themselves are held by delivery's own tests
// (askGitHubPage). waits is a clock, never nil. It answers a.
func (a *Attributor) WithPageWaits(waits pageClock) *Attributor {
	a.waits = waits
	return a
}

// WithApprovalCheck gives a the merge window's approval check: the boot's
// DISPATCH_MERGE_WINDOW_APPROVAL_CHECK and DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID where the window
// runs, and none where it does not. The window's snapshot reads each pull request's approval by it
// in a repository whose rules require it (LoadWindowSnapshot), and the intake asks the window's
// reconcile for a read of it where a settlement names a run of it (Intake.route,
// recordWindowChecks). It answers a.
func (a *Attributor) WithApprovalCheck(check mergewindow.ApprovalCheck) *Attributor {
	a.approvalCheck = check
	return a
}

// WithMergeableReadSince makes evaluator snapshots require an affirmative mergeability read
// begun at or after this process's database-clock start. Zero leaves ordinary readers unchanged.
func (a *Attributor) WithMergeableReadSince(since time.Time) *Attributor {
	a.mergeableReadSince = since
	return a
}

type attributionCandidate struct {
	key    string
	source deliverydata.AttributionSource
	rank   int
	n      int
	held   bool
}

func (a *Attributor) resolveAttributionCandidates(ctx context.Context, db store.Queryer, repo, url string, inputs deliverydata.AttributionInputs) ([]attributionCandidate, error) {
	rows, err := deliverystore.ResolveAttributionCandidates(ctx, db, repo, url, inputs)
	if err != nil {
		return nil, err
	}
	candidates := make([]attributionCandidate, len(rows))
	for i, row := range rows {
		candidates[i] = attributionCandidate{key: row.Key, source: row.Source, rank: row.Rank, n: row.N, held: row.Held}
	}
	return candidates, nil
}

func firstHeldCandidate(candidates []attributionCandidate) int {
	return slices.IndexFunc(candidates, func(candidate attributionCandidate) bool { return candidate.held })
}

// AttributionResolveBatch is how many stored rows one reconcile pass resolves again
// (AttributePullRequests): a 28-day population is about 4,000 rows, so a pass costs a bounded
// few milliseconds however large the table grows, and the walk comes round to every row in a
// handful of passes at today's size.
const AttributionResolveBatch = 1000
