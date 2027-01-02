package advice

import (
	"context"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatchcli"
)

// Post is a post whose cadence line depends on whether Legion runs its issue: the tool that
// posted, the issue it posted on (empty for none) and whether it replied to an ask.
type Post struct {
	Tool     string
	Issue    string
	AskReply bool
}

type chainIssue struct {
	Key     string   `json:"key"`
	Project string   `json:"project"`
	Parent  *string  `json:"parent"`
	Labels  []string `json:"labels"`
}

// LegionRunsPostedIssue says whether Legion runs the issue of post, so its cadence line is left
// out. It reads nothing when the advice holds no cadence line for the post. It takes the server's
// legion_managed_status when the advice holds it; else it reads the issue through step, then each
// parent in the same project, until one carries the label legion. A read that fails, a parent in
// another project, the top of the tree and a loop each answer false.
func LegionRunsPostedIssue(ctx context.Context, x dispatchcli.Exec, step string, post Post, a *Advice) bool {
	if _, ok := cadence(post.Tool, a, post.AskReply); post.Issue == "" || !ok {
		return false
	}
	if a.LegionManagedStatus != nil {
		return *a.LegionManagedStatus
	}
	read := func(key string) (chainIssue, bool) {
		var issue chainIssue
		in := dispatchcli.StepInput{Path: map[string]string{"key": key}, Query: url.Values{"exclude": {"artifacts"}}}
		_, err := x.Step(ctx, step, in, &issue)
		return issue, err == nil
	}
	issue, ok := read(post.Issue)
	if !ok {
		return false
	}
	project := issue.Project
	seen := map[string]bool{}
	for !legionLabel(issue.Labels) {
		seen[issue.Key] = true
		if issue.Parent == nil || seen[*issue.Parent] {
			return false
		}
		if issue, ok = read(*issue.Parent); !ok || issue.Project != project {
			return false
		}
	}
	return true
}

func legionLabel(labels []string) bool {
	for _, label := range labels {
		if strings.EqualFold(label, "legion") {
			return true
		}
	}
	return false
}
