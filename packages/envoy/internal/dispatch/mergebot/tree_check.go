package mergebot

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// MergeGroup is a live merge group recorded by the merge window.
type MergeGroup struct {
	Repo, HeadSHA, HeadRef, BaseSHA string
	ReceivedAt                      time.Time
}

type TreeCheckState string

const (
	TreeBinding          TreeCheckState = "binding"
	TreePostIntended     TreeCheckState = "post_intended"
	TreeCIIntended       TreeCheckState = "ci_intended"
	TreeCISending        TreeCheckState = "ci_sending"
	TreeCIDispatched     TreeCheckState = "ci_dispatched"
	TreeCIRunning        TreeCheckState = "ci_running"
	TreeCompleteIntended TreeCheckState = "complete_intended"
	TreeDone             TreeCheckState = "done"
)

// TreeCheck persists a check-run post and any CI dispatch it owes.
type TreeCheck struct {
	Repo                      string
	ID                        uuid.UUID // UUIDv7: the check run's external_id and the dispatch's merge-bot-intent
	Kind                      string    // merge_group or head
	HeadSHA, HeadRef, BaseSHA string
	Members                   []QueueEntry // bound by CumulativeMembers; nil while binding or unbound after grace
	Verdict                   string       // tested_tree, earlier_part, runs_ci or head_tested
	Staging                   uuid.UUID
	State                     TreeCheckState
	CheckRun                  int64
	CIRun                     int64
	CISends                   int
	Conclusion                string
	IntendedAt                time.Time // database time
	SendingAt                 time.Time // database time of the newest move to ci_sending
}

const (
	MembershipGrace = 10 * time.Minute
	DispatchGrace   = 5 * time.Minute
	CISendLimit     = 3
)

func (b *Bot) treeStep(ctx context.Context, repo string) {}
