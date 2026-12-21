package mergewindow

import (
	"context"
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
	// WouldTake asks whether the bot would take pr at this head and target base,
	// without the window's own verdict. An unread answer names the missing fact.
	WouldTake(ctx context.Context, s Snapshot, pr PullRequest, base string) (take bool, unread string)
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

// BotTake is one WouldTake answer.
type BotTake struct {
	Take   bool
	Unread string
}

// botTakes asks the merge bot whether it would take each pull request of w that may hold others by
// rank (window.mayHoldByRank), takesAtOnce at a time, by number; nil where s has no bot facts, or
// facts not read, since no pull request then holds by rank.
func (e *Evaluator) botTakes(ctx context.Context, s Snapshot, w *window) map[int]BotTake {
	if e.Bot == nil || s.Bot == nil || s.Bot.Unread != "" {
		return nil
	}
	var asked []int
	for i := range w.prs {
		if w.mayHoldByRank(i) {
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
			answers[k].Take, answers[k].Unread = e.Bot.WouldTake(ctx, s, pr, w.bases[pr.BaseRef])
		})
	}
	wg.Wait()
	takes := make(map[int]BotTake, len(asked))
	for k, i := range asked {
		takes[w.prs[i].Number] = answers[k]
	}
	return takes
}
