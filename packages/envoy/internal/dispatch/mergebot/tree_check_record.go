package mergebot

import (
	"time"

	"github.com/google/uuid"
)

// TreeCheck is a row of merge_bot_tree_checks, the merge-bot check runs an earlier bot posted on
// merge groups and pull request heads, as GET /api/v2/merge-bot/tree-checks serves them. The bot
// writes no new row: it posts merge-bot only on a head it merges next (landing.go), and its merges
// are in its merge journal (MergeAction).
type TreeCheck struct {
	Repo                      string
	ID                        uuid.UUID
	Kind                      TreeCheckKind
	HeadSHA, HeadRef, BaseSHA string
	Members                   []QueueEntry
	Verdict                   TreeCheckVerdict
	Staging                   uuid.UUID
	State                     TreeCheckState
	CheckRun                  int64
	CIRun                     int64
	CISends                   int
	Conclusion                string
	IntendedAt                time.Time // database time
	SendingAt                 time.Time // database time of the latest post or CI send claim
}

type (
	TreeCheckState   string
	TreeCheckKind    string
	TreeCheckVerdict string
)
