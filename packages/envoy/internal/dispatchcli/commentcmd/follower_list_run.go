package commentcmd

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/postref"
)

func runFollowerList(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	comment, hasComment := flagString(x, "comment")
	issue, hasIssue := flagString(x, "issue")
	if hasComment && hasIssue {
		return clikit.Usage("give --comment or --issue, not both")
	}
	if !hasComment && !hasIssue {
		if issue = x.Getenv("LEGION_ISSUE"); issue == "" {
			return clikit.Usage("give --comment ID or --issue KEY; LEGION_ISSUE names no issue here")
		}
	}
	if x.DryRun() {
		if hasComment {
			return dryRun(x, field{"comment", comment})
		}
		return dryRun(x, field{"issue", issue})
	}
	if hasComment {
		id, err := postref.CommentThread(ctx, x, comment)
		if err != nil {
			return err
		}
		var read posts.CommentFollowers
		answer, err := x.Step(ctx, "list-follower", dispatchcli.StepInput{Path: map[string]string{"id": id}}, &read)
		if err != nil {
			return err
		}
		lines := []string{fmt.Sprintf("Thread of comment %s: %d followers", id, len(read.Followers))}
		for _, f := range read.Followers {
			lines = append(lines, fmt.Sprintf("%s %s %s", f.SessionID, f.How, orDash(f.Title)))
		}
		return x.Print(clikit.List, answer.Body, strings.Join(lines, "\n"))
	}
	subscribers, body, err := everySubscriber(ctx, x, issue)
	if err != nil {
		return err
	}
	slices.SortStableFunc(subscribers, func(a, b posts.Subscriber) int {
		if a.LastSeen != b.LastSeen {
			return int(b.LastSeen - a.LastSeen)
		}
		return strings.Compare(a.SessionID, b.SessionID)
	})
	lines := []string{fmt.Sprintf("%s: %d subscribers", issue, len(subscribers))}
	for _, s := range subscribers {
		line := fmt.Sprintf("%s %s %s", s.SessionID, orDash(s.State), orDash(s.Title))
		if s.UnsubscribeRequested != nil && *s.UnsubscribeRequested {
			line += " (unsubscribe requested)"
		}
		lines = append(lines, line)
	}
	return x.Print(clikit.List, body, strings.Join(lines, "\n"))
}

func everySubscriber(ctx context.Context, x dispatchcli.Exec, key string) ([]posts.Subscriber, []byte, error) {
	var page posts.SubscriberPage
	answer, err := x.Step(ctx, "list-subscriber", dispatchcli.StepInput{
		Path: map[string]string{"key": key}, Query: url.Values{"limit": {"100"}, "offset": {"0"}},
	}, &page)
	if err != nil {
		return nil, nil, err
	}
	return page.Items, answer.Body, nil
}
