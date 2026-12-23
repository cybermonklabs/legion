package mergewindow

import (
	"context"
	"slices"
	"sync"
)

// takesAtOnce is the most WouldTake calls one repository's pass has open at once: each reads the
// pull request's issue results, a few queries of Dispatch's database.
const takesAtOnce = 8

// HeadRef is one pull request at one head.
type HeadRef struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
}

// BotView is what the window reads of a repository's merge bot, where the bot's mode is not off
// (spec R12): Facts once with each snapshot, and WouldTake for each pull request that could hold
// others by its rank. The bot implements it (mergebot.Bot); this package imports nothing of the
// bot.
type BotView interface {
	// Facts is the bot's facts of s's repository that the verdict reads and GitHub's facts do not
	// carry, nil where the bot's mode is off. An error reads as every such fact unknown.
	Facts(ctx context.Context, s Snapshot) (*BotFacts, error)
	// WouldTake is what the bot would do with pr, a pull request of s, at its head, leaving the
	// window's own verdict of pr out: the window decides that verdict from the holders this answer
	// makes. BotTake.Take is whether it would take pr now, BotTake.Running whether it would take pr
	// once the facts that wait for the CI of its head pass (spec R12, "Running holders"), and
	// BotTake.Unread names the fact the bot could not read, where it answers neither way.
	WouldTake(ctx context.Context, s Snapshot, pr PullRequest) BotTake
}

// BotFacts is what the merge bot told the window of one repository with its snapshot
// (Snapshot.Bot). Every field but Takes is part of the completed input (fingerprintOf), so a
// change of any one makes the repository due though GitHub's facts did not move.
type BotFacts struct {
	// InFlight is each member of a group the bot tests or merges now, at the head it took: a
	// staging not ended, and an entry its journal wrote that is still queued.
	InFlight []HeadRef
	// Excluded is each open pull request at whose current head the bot left a group for its own
	// failure, a conflict or a stale stack (mergebotstore.ExcludedHeads).
	Excluded []HeadRef
	// Revisions is, by number, each open pull request's revision of the facts of R1 at its head
	// that only Dispatch holds: its issue's results, its design gate, and the open heads the gate
	// places for its issue by explicit claims.
	Revisions map[int]string
	// Unread names why the facts could not be read, "" where they were.
	Unread string
	// Takes is WouldTake's answer for each pull request that could hold others by its rank, by
	// number, which the evaluator asks before the conflict questions of the pass that judges.
	Takes map[int]BotTake `json:"-"`
}

// BotTake is one WouldTake answer. Running is whether the bot would take the pull request once
// the facts that wait for the CI of its head pass: every other fact of R1 holds at its head
// (RunningHolder), and of its issue's results every fact holds but before_merge results whose
// answer at that head is not_completed. Checks names the GitHub checks whose runs at that head
// those results wait for (mergebot.IssueResults.NotCompletedRuns): public evidence, which GitHub
// shows every reader of the repository, never the results' block ids, which belong to the issue.
type BotTake struct {
	Take, Running bool
	Checks        []string
	Unread        string
}

// ApprovalSubject is whether p, of s, is a pull request the window judged before it judged every
// one of a bot repository: not a draft, and queued or holding the approval evidence its
// repository's mode reads (approvalEvidence). The merge bot records its groups of these alone, as
// it did then, so an unapproved pull request, which the bot cannot take, adds no left-out entry to
// each group it records.
func ApprovalSubject(s Snapshot, p PullRequest) bool {
	return !p.Draft && (p.Queued || approvalEvidence(s.ApprovalCheck.CheckMode(s.RequiredChecks), p))
}

// approvalEvidence is whether p holds the approval evidence its repository's mode reads, or that
// evidence was not read: in check mode (checkMode) checkEvidence, in review mode a standing
// approval at any commit or its reviews not read.
func approvalEvidence(checkMode bool, p PullRequest) bool {
	if checkMode {
		return checkEvidence(p)
	}
	return len(p.Approvals) > 0 || slices.Contains(p.Unread, UnreadReviews)
}

// botTakes asks the merge bot whether it would take each pull request that may lend a rank or
// hold by rank (window.maySetRank), takesAtOnce at a time, by number.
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
