package mergewindow

import (
	"context"
)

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
	// WouldTake is whether the bot would take pr, the evaluator's carried pull request, at its
	// head, leaving the window's own verdict of pr out: the window decides that verdict from the
	// holders this answer makes. unread names the fact the bot could not read, where it answers
	// neither way.
	WouldTake(ctx context.Context, s Snapshot, pr PullRequest) (take bool, unread string)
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
	// that only Dispatch holds: its issue's results and its design gate.
	Revisions map[int]string
	// Unread names why the facts could not be read, "" where they were.
	Unread string
	// Takes is WouldTake's answer for each pull request that could hold others by its rank, by
	// number, which the evaluator asks after the approval carry of the pass that judges.
	Takes map[int]BotTake `json:"-"`
}

// BotTake is one WouldTake answer.
type BotTake struct {
	Take   bool
	Unread string
}
