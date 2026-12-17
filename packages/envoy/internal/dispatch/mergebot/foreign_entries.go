package mergebot

import (
	"context"
	"time"
)

// ForeignDequeue is the bot's removal of one queue entry its journal did not write, as the journal
// keeps it: the pull request and head, the issue the window read names for it, and GitHub's
// answer. ConfirmedAt is zero until GitHub confirmed the removal or the entry was read gone.
type ForeignDequeue struct {
	ID          int64
	Repo        string
	Number      int
	Head        string
	IssueKey    string
	ConfirmedAt time.Time
}

// ForeignTeller tells a pull request's Dispatch issue that the bot removed its queue entry, and
// why, once for each removal.
type ForeignTeller interface {
	TellForeignDequeue(ctx context.Context, d ForeignDequeue) (told bool, err error)
}
