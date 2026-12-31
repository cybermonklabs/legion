package mergebot

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// View is the bot's view of the window (mergewindow.BotView): Bot's modes and readiness rule over
// Store's records. The evaluator reads it where startup_github_loops.go builds both. Takes, where
// set, keeps WouldTake's answers between passes (TakeCache), and Records, where set, answers the
// version of the CI records those answers' reads folded.
type View struct {
	Bot     *Bot
	Store   ViewStore
	Takes   *TakeCache
	Records RecordRevisions
}

// RecordRevisions samples the version of the CI records of keys and a local watch generation
// together. The version comes from the records alone, so every process that watches them answers
// the same one, and it moves only with a write or an expiry of one of them: unrelated writes do not
// invalidate a quiet kept answer. A generation change fences an in-flight read. watched is false
// while the watch has not read every record.
type RecordRevisions interface {
	Revisions(keys []string) (version string, generation uint64, watched bool)
}

// TakeCache keeps, by repository and number, each pull request's last WouldTake answer that read
// every fact, with the digest of what it was decided from (takeDigest) and the version of the CI
// records its read folded, so a pass that finds the same digest and the same version asks none of
// the readers again: a judging pass asks WouldTake of every pull request that may hold by rank, and
// the issue results read takes several queries, the listener's records and the conflict worker. It
// also keeps the CI records each pull request's last read at its head folded, kept answer or not,
// whose version Facts gives the window. In the event serving mode an answer that rests on CI has no
// version, so of such an answer it keeps only the fact on the pull request's own ci
// (IssueResults.CI). Its zero value is ready to use.
type TakeCache struct {
	mu      sync.Mutex
	answers map[takeKey]takeAnswer
	reads   map[takeKey]takeRead
}

type takeKey struct {
	repo   string
	number int
}

type takeAnswer struct {
	digest  [sha256.Size]byte
	take    mergewindow.BotTake
	records []string
	version string
	reread  bool
	ownCI   *OwnCI
}

type takeRead struct {
	head    string
	records []string
}

// takeDigest is the digest of every input of WouldTake's answer of pr in s, apart from the
// exclusion it checks first: the repository's bot mode, which decides whether the design gate is
// read, the CI serving mode (Snapshot.EventCIEvidence), the pull request's snapshot facts,
// its base head, the repository's required checks and App pins, its default branch and approval
// check, and the issue revision (BotFacts.Revisions), which moves when the issue results change.
// ok is false where s carries no bot facts.
func (v View) takeDigest(s mergewindow.Snapshot, pr mergewindow.PullRequest, base string) (digest [sha256.Size]byte, ok bool) {
	if s.Bot == nil {
		return digest, false
	}
	encoded, err := json.Marshal(struct {
		Mode          string
		EventCI       bool
		PullRequest   mergewindow.PullRequest
		Base          string
		Required      []string
		CheckApps     map[string][]int64
		DefaultBranch string
		ApprovalCheck mergewindow.ApprovalCheck
		Revision      string
	}{v.Bot.Modes.Of(s.Repo), s.EventCIEvidence, pr, base, s.RequiredChecks, s.Rules.CheckApps, s.DefaultBranch, s.ApprovalCheck,
		s.Bot.Revisions[pr.Number]})
	if err != nil {
		return digest, false
	}
	return sha256.Sum256(encoded), true
}

func (c *TakeCache) answer(key takeKey, digest [sha256.Size]byte, records RecordRevisions) (take mergewindow.BotTake, keys []string, held bool) {
	c.mu.Lock()
	kept, found := c.answers[key]
	c.mu.Unlock()
	if !found || kept.digest != digest || kept.reread {
		return mergewindow.BotTake{}, nil, false
	}
	if records == nil {
		return kept.take, kept.records, true
	}
	version, _, watched := records.Revisions(kept.records)
	return kept.take, kept.records, watched && version == kept.version
}

func (c *TakeCache) ownCI(key takeKey, digest [sha256.Size]byte) *OwnCI {
	c.mu.Lock()
	defer c.mu.Unlock()
	if kept := c.answers[key]; kept.digest == digest {
		return kept.ownCI
	}
	return nil
}

func (c *TakeCache) keep(key takeKey, answer takeAnswer) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.answers == nil {
		c.answers = map[takeKey]takeAnswer{}
	}
	c.answers[key] = answer
}

func (c *TakeCache) noteRead(key takeKey, head string, records []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reads == nil {
		c.reads = map[takeKey]takeRead{}
	}
	c.reads[key] = takeRead{head: head, records: records}
}

func (c *TakeCache) readAt(key takeKey, head string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if read := c.reads[key]; read.head == head {
		return read.records
	}
	return nil
}

// ViewStore is what the bot's view of the window reads (mergebotstore.Store).
type ViewStore interface {
	// InFlightMembers is each member of repo's stagings that have not ended, at the head the
	// staging took. A staging ends only once none of its queue entries is queued, so its members
	// also hold every entry its journal wrote that is still queued (JournalledQueueEntries).
	InFlightMembers(ctx context.Context, repo string) ([]mergewindow.HeadRef, error)
	// ExcludedHeads is, by number, each candidate head that left a staging for its own failure, a
	// conflict or a stale stack.
	ExcludedHeads(ctx context.Context, repo string, candidates []Member) (map[int][]string, error)
	// IssueRevisions is, by issue key, the revision of what an issue's results, acceptance and
	// design gate are computed from: its newest event, its newest design-gate change, the newest
	// write of its plan, of a run of one of its acceptance steps or of a step that names a pull
	// request, and the open heads of repo the gate places for it by explicit claims. An issue
	// Dispatch holds no row of is left out.
	IssueRevisions(ctx context.Context, repo string, issues []string) (map[string]string, error)
}

// Facts is the bot's facts of s's repository (mergewindow.BotView), nil where its mode is off:
// the members of its groups in flight, the open pull requests it excluded at their current heads,
// each open pull request's revision of its issue's results and design gate, and the version of
// the CI records that its last read at its current head folded, from Records' watch, so a write of
// one makes the repository due with no read of the bucket. While that watch has not read every
// record the facts are unread (BotFacts.Unread), even with no read of a pull request's results kept
// yet: a first read can fold a record the watch has not seen. A snapshot read in the event serving
// mode (Snapshot.EventCIEvidence) reads no version, whatever pull requests it holds: its reads fold
// none of those records.
func (v View) Facts(ctx context.Context, s mergewindow.Snapshot) (*mergewindow.BotFacts, error) {
	if v.Bot.Modes.Of(s.Repo) == ModeOff {
		return nil, nil
	}
	if v.Store == nil {
		return nil, errors.New("the merge bot has no store to read its view of the window from")
	}
	inFlight, err := v.Store.InFlightMembers(ctx, s.Repo)
	if err != nil {
		return nil, fmt.Errorf("read the members of the groups in flight: %w", err)
	}
	slices.SortFunc(inFlight, compareHeadRefs)
	candidates := make([]Member, 0, len(s.PullRequests))
	var issues []string
	for _, pr := range s.PullRequests {
		if pr.Head != "" {
			candidates = append(candidates, Member{Number: pr.Number, Head: pr.Head})
		}
		if pr.Rank.IssueKey != "" && !slices.Contains(issues, pr.Rank.IssueKey) {
			issues = append(issues, pr.Rank.IssueKey)
		}
	}
	excludedHeads, err := v.Store.ExcludedHeads(ctx, s.Repo, candidates)
	if err != nil {
		return nil, fmt.Errorf("read the excluded heads: %w", err)
	}
	var excluded []mergewindow.HeadRef
	for _, c := range candidates {
		if slices.Contains(excludedHeads[c.Number], c.Head) {
			excluded = append(excluded, mergewindow.HeadRef{Number: c.Number, Head: c.Head})
		}
	}
	slices.SortFunc(excluded, compareHeadRefs)
	revisions, err := v.Store.IssueRevisions(ctx, s.Repo, issues)
	if err != nil {
		return nil, fmt.Errorf("read the issues' revisions: %w", err)
	}
	facts := &mergewindow.BotFacts{InFlight: inFlight, Excluded: excluded, Revisions: map[int]string{}}
	for _, pr := range s.PullRequests {
		if revision, ok := revisions[pr.Rank.IssueKey]; ok {
			facts.Revisions[pr.Number] = revision
		}
	}
	if v.Takes != nil {
		v.Takes.forgetClosed(s)
		if v.Records != nil && !s.EventCIEvidence && !v.readRecordVersions(s, facts) {
			facts.Unread = recordRevisionsUnread
		}
	}
	return facts, nil
}

func (v View) readRecordVersions(s mergewindow.Snapshot, facts *mergewindow.BotFacts) bool {
	if _, _, watched := v.Records.Revisions(nil); !watched {
		return false
	}
	facts.Records = map[int]string{}
	for _, pr := range s.PullRequests {
		if records := v.Takes.readAt(takeKey{repo: s.Repo, number: pr.Number}, pr.Head); len(records) > 0 {
			version, _, watched := v.Records.Revisions(records)
			if !watched {
				return false
			}
			facts.Records[pr.Number] = version
		}
	}
	return true
}

const recordRevisionsUnread = "the listener's CI record revisions"

func (c *TakeCache) forgetClosed(s mergewindow.Snapshot) {
	c.mu.Lock()
	defer c.mu.Unlock()
	closed := func(key takeKey) bool {
		return key.repo == s.Repo && !slices.ContainsFunc(s.PullRequests, func(pr mergewindow.PullRequest) bool { return pr.Number == key.number })
	}
	maps.DeleteFunc(c.answers, func(key takeKey, _ takeAnswer) bool { return closed(key) })
	maps.DeleteFunc(c.reads, func(key takeKey, _ takeRead) bool { return closed(key) })
}

// WouldTake is whether the bot would take pr at its head (mergewindow.BotView): Ready holds there,
// with the window's own verdict of pr taken as free, and the bot did not exclude that head
// (BotFacts.Excluded). A fact Ready could not read answers unread, naming it, and so does a head
// GitHub has not answered mergeable or conflicting: it may be ready a moment later. An answer that
// read every fact is kept in Takes, and given again while its digest stands (takeDigest) and the CI
// records its read folded keep their version (Records), unless a check the listener's CI record
// could not decide decided it (IssueResults.RecordUndecided). A read in the event serving mode
// (Snapshot.EventCIEvidence) folds none of those records, so Records neither keeps nor fences its
// answer, and an answer that rests on CI (IssueResults.DependsOnCI) is read again each time: no
// input of the digest moves when a read of its evidence starts to fail. That read takes the fact on
// the pull request's own ci from the answer before it while the digest stands, since GitHub answers
// that fact and the digest holds the checks at the head. Neither an answer nor that fact is kept
// where the pull request's own ci stopped at its limit (OwnCIStoppedAtLimit, R16): the digest holds
// ci's name and conclusion, not its run or attempt, so that stop and a later attempt's failure at
// the same head give the same digest, and the fact is read again at each pass. A kept answer given
// again notes its records as the head's read, since a read between them in the other serving mode may
// have noted none, and BotFacts.Records versions only the records the last noted read folded.
// Where only required checks still running keep the head from Ready (requiredChecksWhileRunning)
// and the issue's results allow a wait (issueReadinessWithWait), the answer is a running take
// (BotTake.Running) that names the checks and the pull request's own ci it waits on, so the bot
// may hold the head while they run.
func (v View) WouldTake(ctx context.Context, s mergewindow.Snapshot, pr mergewindow.PullRequest) mergewindow.BotTake {
	take, check := v.prepareTake(s, pr, nil)
	if check == nil {
		return take
	}
	return v.readTake(ctx, s, pr, *check, nil)
}

type legionPullBatch interface {
	LegionPullRequests(ctx context.Context, repo string, pulls []mergewindow.PullRequest) (map[int]bool, error)
}

// PrepareTakes reads the workflow classification for fresh take checks together and returns
// each pull's check by its position in pulls. An unreadable batch leaves the classification to
// the individual checks, so a malformed issue's workflow affects only that issue's pulls.
func (v View) UnbatchedTakesControl(ctx context.Context, s mergewindow.Snapshot, pulls []mergewindow.PullRequest) func(int) mergewindow.BotTake {
	reader, supported := v.Bot.Stagings.(legionPullBatch)
	if !supported || !readsDesignGate(v.Bot.Modes.Of(s.Repo)) {
		return nil
	}
	type prepared struct {
		take  mergewindow.BotTake
		check *takeCheck
	}
	work := make([]prepared, len(pulls))
	bases := mergewindow.BaseHeads(s)
	records := v.recordsForTake(s)
	var classify []mergewindow.PullRequest
	for i, pr := range pulls {
		take, check := v.prepareTake(s, pr, bases)
		work[i] = prepared{take, check}
		if check == nil || !pr.Rank.HasIssue || pr.Rank.IssueKey == "" {
			continue
		}
		if check.cached {
			if _, _, held := v.Takes.answer(check.key, check.digest, records); held {
				continue
			}
		}
		classify = append(classify, pr)
	}
	var legion map[int]bool
	if len(classify) > 0 {
		if read, err := reader.LegionPullRequests(ctx, s.Repo, classify); err == nil {
			legion = read
		}
	}
	return func(i int) mergewindow.BotTake {
		p := work[i]
		if p.check == nil {
			return p.take
		}
		pr := pulls[i]
		var classified *bool
		if isLegion, found := legion[pr.Number]; found {
			classified = &isLegion
		}
		return v.readTake(ctx, s, pr, *p.check, classified)
	}
}

type takeCheck struct {
	key           takeKey
	digest        [sha256.Size]byte
	base          string
	cached        bool
	waitingChecks []mergewindow.RunningCheck
	canHold       bool
}

func (v View) prepareTake(s mergewindow.Snapshot, pr mergewindow.PullRequest, bases map[string]string) (mergewindow.BotTake, *takeCheck) {
	if s.Bot != nil && slices.Contains(s.Bot.Excluded, mergewindow.HeadRef{Number: pr.Number, Head: pr.Head}) {
		return mergewindow.BotTake{}, nil
	}
	r := readyAtSnapshot(pr, nil, IssueResults{Read: true}, s)
	waitingChecks, canHold := requiredChecksWhileRunning(pr, s)
	if !r.Ready && !canHold {
		return takeOf(r, pr), nil
	}
	if bases == nil {
		bases = mergewindow.BaseHeads(s)
	}
	key := takeKey{repo: s.Repo, number: pr.Number}
	base := bases[pr.BaseRef]
	digest, cached := v.takeDigest(s, pr, base)
	return mergewindow.BotTake{}, &takeCheck{key: key, digest: digest, base: base, cached: cached && v.Takes != nil,
		waitingChecks: waitingChecks, canHold: canHold}
}

func (v View) recordsForTake(s mergewindow.Snapshot) RecordRevisions {
	if s.EventCIEvidence {
		return nil
	}
	return v.Records
}

func (v View) readTake(ctx context.Context, s mergewindow.Snapshot, pr mergewindow.PullRequest, check takeCheck, classified *bool) mergewindow.BotTake {
	records := v.recordsForTake(s)
	var settled func([]string) (string, bool)
	var ownCI *OwnCI
	if check.cached {
		if take, keys, held := v.Takes.answer(check.key, check.digest, records); held {
			v.Takes.noteRead(check.key, pr.Head, keys)
			return take
		}
		settled, ownCI = fence(records), v.Takes.ownCI(check.key, check.digest)
	}
	results, err := v.Bot.readIssueResults(ctx, s.Repo, s.EventCIEvidence, pr, pr.Head, check.base, classified)
	if err != nil {
		v.Bot.log().Warn("dispatch: merge bot: read the issue's results for the merge window", "repo", s.Repo, "number", pr.Number,
			"issue", pr.Rank.IssueKey, "head", pr.Head, "error", err)
		return mergewindow.BotTake{Unread: fmt.Sprintf("the Dispatch results of #%d's issue", pr.Number), ResultsUnread: true}
	}
	issueAllowsHold := check.canHold && issueReadinessWithWait(results, true).Ready
	switch {
	case issueReadiness(results).Ready:
		results.CI = v.Bot.ownCIFor(ctx, s.Repo, pr, pr.Head, results, ownCI)
	case issueAllowsHold && v.Bot.OwnCI != nil:
		results.CI = cmp.Or(ownCI, v.Bot.readOwnCI(ctx, s.Repo, pr, pr.Head))
	}
	if v.Takes != nil {
		v.Takes.noteRead(check.key, pr.Head, results.RecordKeys)
	}
	r := readyAtSnapshot(pr, nil, results, s)
	take := takeOf(r, pr)
	switch {
	case r.Ready:
	case issueAllowsHold:
		ciRequired := slices.Contains(s.RequiredChecks, CICheck)
		own, refused := ownCIReadiness(results.CI, ciRequired)
		var waitingOwnCI mergewindow.RunningCheck
		if refused {
			if !ownCIWaiting(results.CI) {
				take = takeOf(own, pr)
				break
			}
			requiredCIWaits := ciRequired && slices.ContainsFunc(check.waitingChecks, func(check mergewindow.RunningCheck) bool {
				return check.Name == CICheck
			})
			if mergewindow.OwnCIAfterCutover(s.Repo, s.RequiredChecks) {
				waitingOwnCI = mergewindow.WaitingOwnCI(pr)
			}
			if !requiredCIWaits && waitingOwnCI.Name == "" {
				take = takeOf(own, pr)
				break
			}
		}
		if len(check.waitingChecks) > 0 || len(results.NotCompleted) > 0 || waitingOwnCI.Name != "" {
			take = mergewindow.BotTake{Running: true, Checks: slices.Clone(results.NotCompletedRuns), OwnCI: waitingOwnCI}
		}
	default:
		if issue := issueReadiness(results); issue.Reason == LeftOutFactNotRead {
			take = takeOf(issue, pr)
		}
	}
	if settled != nil && take.Unread == "" && len(results.RecordUndecided) == 0 && !restsOnCIStoppedAtLimit(results) {
		if records == nil && results.DependsOnCI {
			v.Takes.keep(check.key, takeAnswer{digest: check.digest, reread: true, ownCI: cmp.Or(results.CI, ownCI)})
		} else if version, unchanged := settled(results.RecordKeys); unchanged {
			v.Takes.keep(check.key, takeAnswer{digest: check.digest, take: take, records: results.RecordKeys, version: version})
		}
	}
	return take
}

// restsOnCIStoppedAtLimit is whether results hold the fact on the pull request's own ci as a stop at
// its limit, which no input of the take digest tells from a later failure of ci at the same head.
func restsOnCIStoppedAtLimit(results IssueResults) bool {
	return results.CI != nil && results.CI.State == OwnCIStoppedAtLimit
}

func fence(records RecordRevisions) func(keys []string) (version string, unchanged bool) {
	if records == nil {
		return func([]string) (string, bool) { return "", true }
	}
	_, before, watched := records.Revisions(nil)
	return func(keys []string) (string, bool) {
		version, after, still := records.Revisions(keys)
		return version, watched && still && after == before
	}
}

// takeOf is WouldTake's answer of r, Ready's answer of pr.
func takeOf(r Readiness, pr mergewindow.PullRequest) mergewindow.BotTake {
	switch {
	case r.Ready:
		return mergewindow.BotTake{Take: true}
	case r.Reason == LeftOutFactNotRead && r.Fact == LeftOutFactRank:
		return mergewindow.BotTake{Unread: mergewindow.UnreadRankFact(pr)}
	case r.Reason == LeftOutFactNotRead:
		return mergewindow.BotTake{Unread: fmt.Sprintf("the %s of #%d", factWords(r.Fact), pr.Number), ResultsUnread: r.Fact == LeftOutFactIssueResults}
	case r.Reason == LeftOutNotMergeable && pr.Mergeable == mergewindow.MergeableUnknown:
		return mergewindow.BotTake{Unread: mergewindow.PendingMergeability(pr.Number)}
	}
	return mergewindow.BotTake{}
}

// factWords is a LeftOutFact name as a line of the window's check run says it.
func factWords(fact string) string {
	switch fact {
	case LeftOutFactRank:
		return "delivery rank"
	case LeftOutFactIssueResults:
		return "Dispatch results of the issue"
	case LeftOutFactDefaultBranch:
		return "default branch"
	case LeftOutFactApprovalCheck:
		return "approval check"
	case LeftOutFactOwnCI:
		return "pull request's own CI"
	}
	return fact
}

func compareHeadRefs(a, b mergewindow.HeadRef) int {
	return cmp.Or(cmp.Compare(a.Number, b.Number), cmp.Compare(a.Head, b.Head))
}
