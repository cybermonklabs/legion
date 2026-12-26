package delivery

import (
	"cmp"
	"context"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/citebody"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/distinct"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AttributionRuleVersion identifies the attribution policy applied by this build.
// Raising it offers previously judged open and merged heads to the reconcile again.
// A policy change that changes stored input keys must also mark those inputs unread;
// otherwise the stored-input pass can undo a newer head attribution with stale keys.
const AttributionRuleVersion = 18

var dispatchTrailer = regexp.MustCompile(`(?im)^[ \t]*dispatch:[ \t]+(.*)$`)

func trailerKeys(text string) []string {
	keys := distinct.New()
	addTrailerKeys(keys, text)
	return keys.List()
}

func addTrailerKeys(keys *distinct.Strings, text string) {
	for _, line := range dispatchTrailer.FindAllStringSubmatch(text, -1) {
		keys.Add(issueKeyCandidate.FindAllString(line[1], -1)...)
	}
}

func commitTrailerKeys(messages []string) []string {
	keys := distinct.New()
	for _, message := range messages {
		_, below, _ := strings.Cut(message, "\n")
		addTrailerKeys(keys, below)
	}
	return keys.List()
}

type attributionFacts struct {
	Repo           string
	URL            string
	Title          string
	Body           string
	HeadRef        string
	CommitMessages []string
}

var (
	githubIssuePath     = regexp.MustCompile(`/([\w.-]+)/([\w.-]+)/issues/([1-9][0-9]*)\b`)
	githubBareReference = regexp.MustCompile(`(?:^|[^\w&/#])#([1-9][0-9]{1,5})\b`)
)

const (
	maxHostName   = 253
	citationReach = 2*maxHostName + 1
)

func citesGitHubIssue(text string, pathAt int) bool {
	host := authorityBefore(text, pathAt)
	if host < 0 {
		return false
	}
	parsed, err := url.Parse("//" + text[host:])
	return err == nil && strings.EqualFold(parsed.Hostname(), "github.com") &&
		parsed.EscapedPath() == text[pathAt:]
}

func authorityBefore(body string, pathAt int) int {
	at := pathAt
	digits := at
	for digits > 0 && at-digits < maxHostName && isDigitByte(body[digits-1]) {
		digits--
	}
	if digits < at && digits > 0 && body[digits-1] == ':' {
		at = digits - 1
	}
	start := at
	for start > 0 && at-start < maxHostName && isHostByte(body[start-1]) {
		start--
	}
	if start == at || at-start >= maxHostName {
		return -1
	}
	return start
}

func isDigitByte(b byte) bool { return b >= '0' && b <= '9' }

func isHostByte(b byte) bool {
	return isDigitByte(b) || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '.' || b == '-'
}

func attributionInputsFrom(facts attributionFacts) deliverydata.AttributionInputs {
	titleAndBody := distinct.New()
	titleAndBody.Add(issueKeyCandidate.FindAllString(facts.Title, -1)...)
	titleOnly := titleAndBody.List()
	titleAndBody.Add(issueKeyCandidate.FindAllString(facts.Body, -1)...)
	return deliverydata.AttributionInputs{
		TitleOnlyKeys:     titleOnly,
		TitleKeys:         titleAndBody.List(),
		CitedIssues:       citedIssues(facts.Repo, citebody.New(facts.Body, nil)),
		BranchKeys:        uniqueKeys(strings.ToUpper(facts.HeadRef)),
		CommitKeys:        uniqueKeys(facts.CommitMessages...),
		BodyTrailerKeys:   trailerKeys(facts.Body),
		CommitTrailerKeys: commitTrailerKeys(facts.CommitMessages),
	}
}

func uniqueKeys(texts ...string) []string {
	keys := distinct.New()
	for _, text := range texts {
		keys.Add(issueKeyCandidate.FindAllString(text, -1)...)
	}
	return keys.List()
}

func citedIssues(repo string, body citebody.Body) []string {
	type citation struct {
		at  int
		url string
	}
	citations := []citation{}
	for _, match := range body.Find(githubIssuePath) {
		from := max(0, match[0]-citationReach)
		if !citesGitHubIssue(body.Span(from, match[1]), match[0]-from) {
			continue
		}
		citations = append(citations, citation{match[0], "https://github.com/" + body.Span(match[2], match[3]) + "/" + body.Span(match[4], match[5]) + "/issues/" + body.Span(match[6], match[7])})
	}
	for _, match := range body.Find(githubBareReference) {
		citations = append(citations, citation{match[2], "https://github.com/" + repo + "/issues/" + body.Span(match[2], match[3])})
	}
	slices.SortStableFunc(citations, func(a, b citation) int { return cmp.Compare(a.at, b.at) })
	urls := distinct.New()
	for _, c := range citations {
		urls.Add(c.url)
	}
	return urls.List()
}

// Attributor attributes pull requests, orchestrates their head writes, and loads merge-window snapshots.
// Its configuration is process-held; read-only discoveries remain in each request's HeadAnswers.
type Attributor struct {
	mergeWindow        []string
	mergeBotClaims     []string
	approvalCheck      mergewindow.ApprovalCheck
	mergeableReadSince time.Time
	waits              pageClock
}

// NewAttributor returns an attributor whose reads wait on the real clock.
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
