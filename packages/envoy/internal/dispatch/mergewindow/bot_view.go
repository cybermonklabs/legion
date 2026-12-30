package mergewindow

import (
	"context"
	"slices"
	"sync"
)

const takesAtOnce = 8

type HeadRef struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
}

type BotView interface {
	Facts(ctx context.Context, s Snapshot) (*BotFacts, error)
	WouldTake(ctx context.Context, s Snapshot, pr PullRequest) BotTake
}

type BotFacts struct {
	InFlight  []HeadRef
	Excluded  []HeadRef
	Revisions map[int]string
	Records   map[int]string
	Unread    string
	Takes     map[int]BotTake `json:"-"`
}

// BotTake is BotView.WouldTake's answer: whether the bot would take the pull request, and in
// Unread the fact it could not read. ResultsUnread marks an Unread that is a failed read of the
// issue's results. No input of the window moves once that read works again, so the pass sets a
// retry for it (Evaluator.end). Any other unread fact sets none: a fact of the snapshot's moves the
// input when its read works, and the pull request's own ci waits for another input to move.
type BotTake struct {
	Take          bool
	Unread        string
	ResultsUnread bool
}

// BotRefusal is a refusal of the merge bot that rests on a pull request's own facts alone, which
// no read of another fact can lift. The bot leaves a pull request it refuses out with the refusal
// as its reason (mergebot.Ready), and while the bot decides, the window names no pull request it
// refuses as one that may hold another, and tries no outcome in which the bot takes it. Neither
// applies to a pull request that the merge queue holds or may hold, or that the bot has in flight.
type BotRefusal string

// The merge bot's refusals, in the order BotRefuses tries them.
const (
	// BotRefusesFork is a pull request whose head branch is in a fork (PullRequest.CrossRepository):
	// the bot stages only code from branches of the repository.
	BotRefusesFork BotRefusal = "from_fork"
	// BotRefusesUnknownIssue is a pull request whose body declares an issue key that names no issue
	// of the repository (PullRequest.ClaimIssueMissing).
	BotRefusesUnknownIssue BotRefusal = "dispatch_claim_unknown_issue"
)

var botRefusals = []struct {
	refusal BotRefusal
	holds   func(PullRequest) bool
}{
	{BotRefusesFork, func(p PullRequest) bool { return p.CrossRepository }},
	{BotRefusesUnknownIssue, func(p PullRequest) bool { return p.ClaimIssueMissing }},
}

// BotRefuses is the first refusal of the merge bot that p's own facts give, or "" where they give
// none. The bot's readiness and the window ask it, so a refusal added here reaches both.
func BotRefuses(p PullRequest) BotRefusal {
	for _, r := range botRefusals {
		if r.holds(p) {
			return r.refusal
		}
	}
	return ""
}

func ApprovalSubject(s Snapshot, p PullRequest) bool {
	return !p.Draft && (p.Queued || approvalEvidence(s.ApprovalCheck.CheckMode(s.RequiredChecks), p))
}

func approvalEvidence(checkMode bool, p PullRequest) bool {
	if checkMode {
		return checkEvidence(p)
	}
	return len(p.Approvals) > 0 || slices.Contains(p.Unread, UnreadReviews)
}

func (e *Evaluator) botTakes(ctx context.Context, s Snapshot, w *window) map[int]BotTake {
	if e.Bot == nil || s.Bot == nil || s.Bot.Unread != "" {
		return nil
	}
	var asked []int
	for i := range w.prs {
		if w.maySetRank(i) {
			asked = append(asked, i)
		}
	}
	answers := make([]BotTake, len(asked))
	slots := make(chan struct{}, takesAtOnce)
	var wg sync.WaitGroup
	for k, i := range asked {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			answers[k] = e.Bot.WouldTake(ctx, s, w.prs[i])
		})
	}
	wg.Wait()
	takes := make(map[int]BotTake, len(asked))
	for k, i := range asked {
		takes[w.prs[i].Number] = answers[k]
	}
	return takes
}
