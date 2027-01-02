package commentcmd

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/issueref"
	"github.com/sjawhar/envoy/internal/dispatchcli/postref"
	"github.com/sjawhar/envoy/internal/dispatchcli/wholelist"
)

func runFollowerList(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	comment, hasComment := flagValue(x, "comment")
	issue, hasIssue := flagValue(x, "issue")
	if hasComment && hasIssue {
		return clikit.Usage(followerListFlagRule)
	}
	flags := x.Command().Flags()
	paged := flags.Changed("limit") || flags.Changed("offset")
	if hasComment {
		if err := checkThread("--comment", comment); err != nil {
			return err
		}
		if paged {
			return clikit.Usage("--comment lists every follower of the thread in one answer, so it takes no --limit or --offset.")
		}
		if x.DryRun() {
			return dryRun(x, field{"comment", comment})
		}
		return listThreadFollowers(ctx, x, comment)
	}
	all, _ := flags.GetBool("all")
	limit, _ := flags.GetInt("limit")
	offset, _ := flags.GetInt("offset")
	switch {
	case all && paged:
		return clikit.Usage("--all reads every row, so it takes no --limit or --offset.")
	case limit < 1 || limit > subscriberLimitMax:
		return clikit.Usage(fmt.Sprintf("--limit must be from 1 to %d.", subscriberLimitMax))
	case offset < 0:
		return clikit.Usage("--offset must be zero or greater.")
	}
	owner, err := subscribedIssue(ctx, x, issue, hasIssue)
	if err != nil {
		return err
	}
	if x.DryRun() {
		return dryRun(x, field{"issue", orNil(optional(x, "issue"))}, field{"limit", changedInt(x, "limit", limit)}, field{"offset", changedInt(x, "offset", offset)}, field{"all", changedBool(x, "all", all)})
	}
	key, err := issueref.Key(ctx, x, "resolve-issue", owner)
	if err != nil {
		return err
	}
	if all {
		return listAllSubscribers(ctx, x, key)
	}
	var page dispatchwire.Page[posts.Subscriber]
	answer, err := x.Step(ctx, "list-issue-subscriber", dispatchcli.StepInput{Path: map[string]string{"key": key}, Query: posts.SubscriberPageQuery{Limit: limit, Offset: offset}.Values()}, &page)
	if err != nil {
		return err
	}
	text := subscriberText(key, page.Total, page.Items)
	if len(page.Items) > 0 && offset+len(page.Items) < page.Total {
		text += fmt.Sprintf("\n\nNext page: offset %d.", offset+len(page.Items))
	}
	return x.Print(clikit.List, answer.Body, text)
}

func subscribedIssue(ctx context.Context, x dispatchcli.Exec, issue string, named bool) (string, error) {
	if !named {
		return issueref.Default(ctx, x)
	}
	switch {
	case issue == "":
		return "", clikit.Usage("--issue is empty, so the call names no issue: a variable that gives it may be empty or unset")
	case nativeIssue.MatchString(strings.ToUpper(issue)):
		return strings.ToUpper(issue), nil
	case externalIssue.MatchString(issue):
		return issue, nil
	}
	return "", clikit.Usage("issue must be a native issue key (e.g. LEGION-3) or an external owner/repo#n reference")
}

func listThreadFollowers(ctx context.Context, x dispatchcli.Exec, value string) error {
	id, err := postref.CommentThread(ctx, x, value, followSteps)
	if err != nil {
		return err
	}
	var answer posts.CommentThreadFollowers[json.RawMessage]
	if _, err := x.Step(ctx, "list-comment-follower", dispatchcli.StepInput{Path: map[string]string{"id": id}}, &answer); err != nil {
		return postref.Missing(err, postref.Comment, id)
	}
	lines := []string{fmt.Sprintf("Thread of comment %s: %d followers", id, len(answer.Followers))}
	rows := make([]json.RawMessage, 0, len(answer.Followers))
	for _, raw := range answer.Followers {
		var follower posts.CommentThreadFollower
		if err := json.Unmarshal(raw, &follower); err != nil {
			return err
		}
		lines = append(lines, fmt.Sprintf("%s %s %s", follower.SessionID, follower.How, dashed(follower.Title)))
		rows = append(rows, raw)
	}
	return printRows(x, rows, strings.Join(lines, "\n"))
}

func listAllSubscribers(ctx context.Context, x dispatchcli.Exec, key string) error {
	path := map[string]string{"key": key}
	read := func(ctx context.Context, limit, offset int) (wholelist.Page[json.RawMessage], error) {
		var page wholelist.Page[json.RawMessage]
		_, err := x.Step(ctx, "list-issue-subscriber", dispatchcli.StepInput{Path: path, Query: posts.SubscriberPageQuery{Limit: limit, Offset: offset}.Values()}, &page)
		return page, err
	}
	sessionOf := func(raw json.RawMessage) string {
		var row posts.Subscriber
		_ = json.Unmarshal(raw, &row)
		return row.SessionID
	}
	raw, err := wholelist.Read(ctx, read, sessionOf, wholelist.Moved("/api/v2/issues/"+key+"/subscribers"))
	if err != nil {
		return err
	}
	type listed struct {
		row posts.Subscriber
		raw json.RawMessage
	}
	all := make([]listed, len(raw))
	for i, r := range raw {
		if err := json.Unmarshal(r, &all[i].row); err != nil {
			return err
		}
		all[i].raw = r
	}
	slices.SortStableFunc(all, func(a, b listed) int {
		return cmp.Or(cmp.Compare(b.row.LastSeen, a.row.LastSeen), strings.Compare(a.row.SessionID, b.row.SessionID))
	})
	subscribers := make([]posts.Subscriber, len(all))
	rows := make([]json.RawMessage, len(all))
	for i, entry := range all {
		subscribers[i], rows[i] = entry.row, entry.raw
	}
	return printRows(x, rows, subscriberText(key, len(rows), subscribers))
}

func subscriberText(key string, total int, subscribers []posts.Subscriber) string {
	lines := []string{fmt.Sprintf("%s: %d subscribers", key, total)}
	for _, s := range subscribers {
		line := fmt.Sprintf("%s %s %s", s.SessionID, dashed(deref(s.State)), dashed(s.Title))
		if s.UnsubscribeRequested != nil && *s.UnsubscribeRequested {
			line += " (unsubscribe requested)"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

func printRows(x dispatchcli.Exec, rows []json.RawMessage, text string) error {
	total := len(rows)
	body, err := json.Marshal(dispatchwire.CountedPage[json.RawMessage]{Items: rows, Total: &total})
	if err != nil {
		return err
	}
	return x.Print(clikit.List, body, text)
}

func dashed(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func changedInt(x dispatchcli.Exec, name string, value int) any {
	if !x.Command().Flags().Changed(name) {
		return nil
	}
	return value
}

func changedBool(x dispatchcli.Exec, name string, value bool) any {
	if !x.Command().Flags().Changed(name) {
		return nil
	}
	return value
}
