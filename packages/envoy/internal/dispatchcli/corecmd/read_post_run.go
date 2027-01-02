package corecmd

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

type commentReadOutput struct {
	Comment posts.Comment      `json:"comment"`
	Replies []posts.Comment    `json:"replies"`
	History []posts.Correction `json:"history,omitempty"`
}

type messageReadOutput struct {
	Message posts.Message      `json:"message"`
	Replies []posts.Message    `json:"replies"`
	History []posts.Correction `json:"history,omitempty"`
}

func runReadPost(ctx context.Context, x dispatchcli.Exec, target readTarget, options readOptions) error {
	if options.blocks || options.output != "" || options.direction != "" {
		return clikit.Usage("This post reference takes --as-of or, for corrections, --history.")
	}
	if options.asOf != "" && options.history {
		return clikit.Usage("Use --history without --as-of.")
	}
	path := map[string]string{"id": target.slug}
	switch target.kind {
	case "ask":
		return readAskPost(ctx, x, target, path, options.asOf)
	case "message":
		return readMessagePost(ctx, x, target, path, options)
	default:
		return readCommentPost(ctx, x, target, path, options)
	}
}

func readAskPost(ctx context.Context, x dispatchcli.Exec, target readTarget, path map[string]string, asOf string) error {
	var ask posts.Ask
	var replies []posts.Comment
	var out any
	if asOf != "" {
		var read posts.AskRead
		if _, err := x.Step(ctx, "read-ask-at-cut", dispatchcli.StepInput{Path: path, Query: dispatchwire.AsOfQuery{AsOf: asOf}.Values()}, &read); err != nil {
			return err
		}
		ask, replies = read.Ask, read.Replies
		out = struct {
			Ask posts.Ask `json:"ask"`
		}{read.Ask}
	} else {
		var read posts.AskV2
		if _, err := x.Step(ctx, "read-ask", dispatchcli.StepInput{Path: path}, &read); err != nil {
			return err
		}
		ask = read.Ask
		if read.Thread != nil {
			replies = read.Thread.Replies
		}
		out = struct {
			Ask posts.AskV2 `json:"ask"`
		}{read}
	}
	if ask.ID == "" || target.owner != "" && readValue(ask.IssueKey) != target.owner {
		return readFailure("ASK_NOT_FOUND", "No ask matches this reference.")
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Ask: %s\nStatus: %s\nQuestion: %s\n", ask.ID, ask.State, ask.Question)
	if answer := ask.Answer; answer != nil {
		fmt.Fprintf(&text, "Answer: %s\n", readOr(readValue(answer.Text), strings.Join(answer.Selected, ", ")))
	}
	for _, reply := range replies {
		text.WriteString(commentText("reply", reply) + "\n")
	}
	return printReadResult(x, out, text.String())
}

func readCommentPost(ctx context.Context, x dispatchcli.Exec, target readTarget, path map[string]string, options readOptions) error {
	var out commentReadOutput
	if options.asOf != "" {
		var read posts.CommentRead
		if _, err := x.Step(ctx, "read-comment-at-cut", dispatchcli.StepInput{Path: path, Query: posts.CommentReadQuery{AsOf: options.asOf}.Values()}, &read); err != nil {
			return err
		}
		out.Comment, out.Replies = read.Comment, read.Replies
	} else {
		var read posts.CommentReadV2
		if _, err := x.Step(ctx, "read-comment", dispatchcli.StepInput{Path: path}, &read); err != nil {
			return err
		}
		out.Comment, out.Replies = read.Comment, read.Replies
	}
	post := out.Comment
	if post.ID == "" || target.owner != "" && readValue(post.IssueKey) != target.owner {
		return readFailure("POST_NOT_FOUND", "No post matches this reference.")
	}
	var text strings.Builder
	if options.history {
		history, err := readCorrections(ctx, x, "list-comment-correction", path, post.ID, &text)
		if err != nil {
			return err
		}
		out.History = history
		return printReadResult(x, out, text.String())
	}
	text.WriteString(commentText("comment", post) + "\n")
	if len(out.Replies) != 0 {
		text.WriteString("Reply chain:\n")
	}
	for _, reply := range out.Replies {
		text.WriteString(commentText("reply", reply) + "\n")
	}
	return printReadResult(x, out, text.String())
}

func readMessagePost(ctx context.Context, x dispatchcli.Exec, target readTarget, path map[string]string, options readOptions) error {
	var out messageReadOutput
	if options.asOf != "" {
		var read posts.MessageRead
		if _, err := x.Step(ctx, "read-message-at-cut", dispatchcli.StepInput{Path: path, Query: dispatchwire.AsOfQuery{AsOf: options.asOf}.Values()}, &read); err != nil {
			return err
		}
		out.Message, out.Replies = read.Message, read.Replies
	} else {
		var read posts.MessageReadV2
		if _, err := x.Step(ctx, "read-message", dispatchcli.StepInput{Path: path}, &read); err != nil {
			return err
		}
		out.Message, out.Replies = read.Message, read.Replies
	}
	post := out.Message
	if post.ID == "" || target.owner != "" && readValue(post.IssueKey) != target.owner {
		return readFailure("POST_NOT_FOUND", "No post matches this reference.")
	}
	var text strings.Builder
	if options.history {
		history, err := readCorrections(ctx, x, "list-message-correction", path, post.ID, &text)
		if err != nil {
			return err
		}
		out.History = history
		return printReadResult(x, out, text.String())
	}
	text.WriteString(messageText("message", post) + "\n")
	if len(out.Replies) != 0 {
		text.WriteString("Reply chain:\n")
	}
	for _, reply := range out.Replies {
		text.WriteString(messageText("reply", reply) + "\n")
	}
	return printReadResult(x, out, text.String())
}

func readCorrections(ctx context.Context, x dispatchcli.Exec, step string, path map[string]string, id string, text *strings.Builder) ([]posts.Correction, error) {
	var page posts.Corrections
	if _, err := x.Step(ctx, step, dispatchcli.StepInput{Path: path}, &page); err != nil {
		return nil, err
	}
	fmt.Fprintf(text, "History: %s\n", id)
	for _, change := range page.Items {
		fmt.Fprintf(text, "%s · %s\n%s\n", readActor(change.EditedBy), change.EditedAt.Format(time.RFC3339Nano), change.Body)
	}
	return page.Items, nil
}

func readIssueComments(ctx context.Context, x dispatchcli.Exec, path map[string]string, key string) error {
	comments, err := readPostPages[posts.Comment](ctx, x, "list-issue-comment", path, "")
	if err != nil {
		return err
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Key: %s\nComments:\n", key)
	if len(comments) == 0 {
		text.WriteString("- none\n")
	}
	for _, comment := range comments {
		text.WriteString(commentText("comment", comment) + "\n")
	}
	return printReadResult(x, struct {
		Key   string          `json:"key"`
		Items []posts.Comment `json:"items"`
	}{key, comments}, text.String())
}

func readOpenArtifactThreads(ctx context.Context, x dispatchcli.Exec, record artifactRead) ([]string, error) {
	path := map[string]string{"id": record.ID}
	askStep, commentStep := "list-artifact-ask", "list-artifact-comment"
	if record.IssueKey != nil {
		path = map[string]string{"key": *record.IssueKey}
		askStep, commentStep = "list-issue-ask", "list-issue-comment"
	}
	asks, err := readPostPages[posts.AskV2](ctx, x, askStep, path, "open")
	if err != nil {
		return nil, err
	}
	comments, err := readPostPages[posts.Comment](ctx, x, commentStep, path, "")
	if err != nil {
		return nil, err
	}
	var threads []string
	byID := make(map[string]posts.Comment, len(comments))
	for _, comment := range comments {
		byID[comment.ID] = comment
	}
	for _, ask := range asks {
		if ask.State != "open" || ask.Anchor == nil || ask.Anchor.ArtifactID != record.ID {
			continue
		}
		var thread strings.Builder
		fmt.Fprintf(&thread, "ask %s · %s · %s\n> %s\nQuestion: %s", ask.ID, readActor(ask.Author), ask.CreatedAt.Format(time.RFC3339Nano), ask.Anchor.Quote, ask.Question)
		for _, reply := range comments {
			if readValue(reply.AskID) == ask.ID {
				thread.WriteByte('\n')
				thread.WriteString(commentText("reply", reply))
			}
		}
		threads = append(threads, thread.String())
	}
	for _, root := range comments {
		if root.ReplyTo != nil || root.AskID != nil || root.Resolved || root.Anchor == nil || root.Anchor.ArtifactID != record.ID {
			continue
		}
		var thread strings.Builder
		thread.WriteString(commentText("comment", root))
		for _, reply := range comments {
			if reply.ReplyTo != nil && commentRoot(reply, byID) == root.ID {
				thread.WriteByte('\n')
				thread.WriteString(commentText("reply", reply))
			}
		}
		threads = append(threads, thread.String())
	}
	return threads, nil
}

func commentRoot(post posts.Comment, byID map[string]posts.Comment) string {
	seen := make(map[string]bool)
	for post.ReplyTo != nil {
		if seen[post.ID] {
			return ""
		}
		seen[post.ID] = true
		parent, ok := byID[*post.ReplyTo]
		if !ok {
			return ""
		}
		post = parent
	}
	return post.ID
}

func commentText(kind string, post posts.Comment) string {
	line := postHead(kind, post.ID, post.Author, post.CreatedAt)
	if post.Anchor != nil && post.Anchor.Quote != "" {
		line += "\n> " + post.Anchor.Quote
	}
	if post.ReplyTo != nil {
		line += "\nReply to: " + *post.ReplyTo
	}
	if post.Answers != nil && (post.ReplyTo == nil || *post.Answers != *post.ReplyTo) {
		line += "\nAnswers: " + *post.Answers
	}
	return line + postTail(post.DeletedAt, post.DeletedBy, post.EditedAt, post.Body)
}

func messageText(kind string, post posts.Message) string {
	return postHead(kind, post.ID, post.Author, post.CreatedAt) + postTail(post.DeletedAt, post.DeletedBy, post.EditedAt, post.Body)
}

func postHead(kind, id string, author issues.Actor, createdAt time.Time) string {
	return fmt.Sprintf("%s %s · %s · %s", kind, id, readActor(author), createdAt.Format(time.RFC3339Nano))
}

func postTail(deletedAt *time.Time, deletedBy *issues.Actor, editedAt *string, body string) string {
	if deletedAt != nil {
		return "\nDeleted: " + deletedAt.Format(time.RFC3339Nano) + " by " + readActor(readValue(deletedBy))
	}
	tail := ""
	if editedAt != nil {
		tail += "\nEdited: " + *editedAt
	}
	if body != "" {
		tail += "\n" + body
	}
	return tail
}

func readPostPages[T any](ctx context.Context, x dispatchcli.Exec, name string, path map[string]string, state string) ([]T, error) {
	page := dispatchwire.PageQuery{Limit: 50}
	var rows []T
	for {
		var query url.Values
		switch name {
		case "list-issue-comment":
			query = posts.IssueCommentsV2Query{PageQuery: page}.Values()
		case "list-artifact-comment":
			query = documents.ArtifactCommentsV2Query{PageQuery: page}.Values()
		default:
			query = posts.IssueAsksV2Query{PageQuery: page, State: state}.Values()
		}
		var answer dispatchwire.Page[T]
		if _, err := x.Step(ctx, name, dispatchcli.StepInput{Path: path, Query: query}, &answer); err != nil {
			return nil, err
		}
		rows = append(rows, answer.Items...)
		page.Offset += len(answer.Items)
		if page.Offset >= answer.Total {
			return rows, nil
		}
		if len(answer.Items) == 0 {
			return nil, readFailure("POST_PAGE_INCOMPLETE", "Dispatch returned an empty page before the reported total.")
		}
	}
}

func readIssueReferences(ctx context.Context, x dispatchcli.Exec, path map[string]string, options readOptions) ([]string, error) {
	if options.asOf != "" {
		return nil, clikit.Usage("Use --references without --as-of for an issue.")
	}
	var page dispatchwire.Page[artifactRef]
	q := issues.IssueReferencesV2Query{PageQuery: dispatchwire.PageQuery{Limit: 50, Offset: options.offset}, Relation: []string{"mentions_" + options.direction}}
	if _, err := x.Step(ctx, "list-issue-reference", dispatchcli.StepInput{Path: path, Query: q.Values()}, &page); err != nil {
		return nil, err
	}
	var refs []string
	for _, row := range page.Items {
		refs = append(refs, artifactReferenceAddress(row))
	}
	if next := options.offset + len(refs); next < page.Total {
		refs = append(refs, fmt.Sprintf("More: dispatch read %s --references %s --offset %d", path["key"], options.direction, next))
	}
	return refs, nil
}

func readIssueTree(ctx context.Context, x dispatchcli.Exec, key string, options readOptions) error {
	if options.asOf != "" {
		return clikit.Usage("Use --view without --as-of.")
	}
	var nodes []issues.IssueTreeNode
	q := issues.IssueTreeQuery{View: options.view}
	seen := make(map[string]bool)
	for {
		var page issues.IssueTreeRead
		if _, err := x.Step(ctx, "list-tree", dispatchcli.StepInput{Path: map[string]string{"key": key}, Query: q.Values()}, &page); err != nil {
			return err
		}
		nodes = append(nodes, page.Nodes...)
		if page.Cursor == nil || *page.Cursor == "" {
			break
		}
		if seen[*page.Cursor] {
			return readFailure("TREE_PAGE_REPEATED", "Dispatch repeated its tree cursor.")
		}
		seen[*page.Cursor] = true
		q.Cursor = *page.Cursor
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Key: %s\nView: %s\n", key, options.view)
	depth := make(map[string]int)
	for _, node := range nodes {
		if options.view == "plan" {
			if node.PlanPosition != nil {
				fmt.Fprintf(&text, "%d. %s %s: %s\n", *node.PlanPosition, node.Issue, node.BlockID, node.Text)
			}
			if node.PlanStart != nil && node.PlanDone != nil {
				fmt.Fprintf(&text, "%s: start %d, done %d\n", node.Issue, *node.PlanStart, *node.PlanDone)
			}
		} else {
			level := 0
			if node.Parent != nil {
				level = depth[node.Parent.ID] + 1
			}
			depth[node.ID] = level
			fmt.Fprintf(&text, "%s- %s %s %s", strings.Repeat("  ", level), node.Kind, node.State, node.ID)
			for _, actor := range node.Author {
				fmt.Fprintf(&text, " · %s", readActor(actor))
			}
			if node.Revision != "" {
				fmt.Fprintf(&text, " · %s", node.Revision)
			}
			fmt.Fprintf(&text, ": %s\n", node.Text)
		}
	}
	return printReadResult(x, struct {
		Key   string                 `json:"key"`
		View  string                 `json:"view"`
		Items []issues.IssueTreeNode `json:"items"`
	}{key, options.view, nodes}, text.String())
}
