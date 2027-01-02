package mergewindow

import (
	"context"
	"sync"
)

const takesAtOnce = 8

type HeadRef struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
}

type BotView interface {
	Facts(ctx context.Context, s Snapshot) (*BotFacts, error)
	WouldTake(ctx context.Context, s Snapshot, pr PullRequest, base string) BotTake
}

type BotFacts struct {
	InFlight  []HeadRef
	Excluded  []HeadRef
	Revisions map[int]string
	Records   map[int]string
	Unread    string
	Takes     map[int]BotTake `json:"-"`
}

// BotTake reports whether the bot would take the pull request or let it hold while its CI runs.
// Unread names a fact it could not read. ResultsUnread marks a failed read of the issue's
// results. The evaluator schedules a retry because recovery does not change a window input.
// Other unread facts wait for a window input to change.
type BotTake struct {
	Take, Running bool
	Checks        []string
	OwnCI         RunningCheck
	Unread        string
	ResultsUnread bool
}

// Declines is whether t, read as the bot's answer, says that the bot does not take the pull
// request: it neither takes it nor lets it hold while its checks run, and waits on no read.
func (t BotTake) Declines() bool {
	return !t.Take && !t.Running && t.Unread == ""
}

// BotRefusal is a refusal of the merge bot that rests on a pull request's own facts alone, which
// no read of another fact can lift. The bot leaves a pull request it refuses out with the refusal
// as its reason (mergebot.Ready), and while the bot decides, the window tries no outcome in which
// the bot takes it, and names no pull request it refuses as one that may hold another, unless the
// merge queue holds or may hold that pull request or the bot has it in flight, which lands it.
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

func (e *Evaluator) botTakes(ctx context.Context, s Snapshot, w *window) map[int]BotTake {
	if e.Bot == nil || s.Bot == nil || s.Bot.Unread != "" {
		return nil
	}
	var asked []int
	for i := range w.prs {
		if w.maySetRank(i) || w.unreadLayer[i].Fact == UnreadMergeability && w.mayLendUnreadRank(i) {
			asked = append(asked, i)
		}
	}
	if len(asked) == 0 {
		return nil
	}
	answers := make([]BotTake, len(asked))
	slots := make(chan struct{}, takesAtOnce)
	var wg sync.WaitGroup
	for k, i := range asked {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			pr := w.prs[i]
			answers[k] = e.Bot.WouldTake(ctx, s, pr, w.bases[pr.BaseRef])
		})
	}
	wg.Wait()
	takes := make(map[int]BotTake, len(asked))
	for k, i := range asked {
		takes[w.prs[i].Number] = answers[k]
	}
	return takes
}
