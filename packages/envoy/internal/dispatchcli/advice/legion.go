package advice

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatchcli"
)

// Post is a post whose cadence advice may need to know whether Legion runs its issue.
type Post struct {
	Tool     string
	Issue    string
	AskReply bool
}

// LegionRunsPostedIssue says whether Legion runs the issue of post.
func LegionRunsPostedIssue(ctx context.Context, x dispatchcli.Exec, step string, post Post, a *Advice) bool {
	return false
}
