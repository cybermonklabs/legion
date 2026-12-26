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

// AttributionRuleVersion identifies the attribution policy applied by this build.
// Raising it offers previously judged open and merged heads to the reconcile again.
// A policy change that changes stored input keys must also mark those inputs unread;
// otherwise the stored-input pass can undo a newer head attribution with stale keys.
// Parser-dependent commit keys, body inputs and read digests are fenced by attributiontext.Version.
const AttributionRuleVersion = 18

func commitTrailerKeys(messages []string) []string {
	belows := make([]string, len(messages))
	for i, message := range messages {
		_, belows[i], _ = strings.Cut(message, "\n")
	}
	return attributiontext.TrailerKeys(belows...)
}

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

func readInputsDigest(inputs deliverydata.AttributionInputs) string {
	encoded, _ := json.Marshal(struct {
		Version                                                 int
		TitleOnly, TitleAndBody, Cited, Branch, BodyTrailerKeys []string
	}{attributiontext.Version, inputs.TitleOnlyKeys, inputs.TitleKeys, inputs.CitedIssues, inputs.BranchKeys, inputs.BodyTrailerKeys})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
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

// WithMergeWindow sets the lowercased repositories served by the merge window.
// The API and intake must share this list because issue-link edits owe reads by the same rule.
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

// WithPageWaits sets the clock for reads that have no caller-supplied pass or intake clock.
func (a *Attributor) WithPageWaits(waits pageClock) *Attributor {
	a.waits = waits
	return a
}

// WithApprovalCheck sets the approval check required by the merge window's repository rules.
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

// AttributionResolveBatch bounds the stored-attribution population resolved in one reconcile pass.
const AttributionResolveBatch = 1000
