package corecmd

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

type readAnchor struct {
	ArtifactID string `json:"artifact_id"`
	Quote      string `json:"quote"`
}

type readComment struct {
	ID        string        `json:"id"`
	IssueKey  *string       `json:"issue_key"`
	Author    issues.Actor  `json:"author"`
	Body      string        `json:"body"`
	Anchor    *readAnchor   `json:"anchor"`
	ReplyTo   *string       `json:"reply_to"`
	Answers   *string       `json:"answers"`
	AskID     *string       `json:"ask_id"`
	Resolved  bool          `json:"resolved"`
	DeletedAt *time.Time    `json:"deleted_at"`
	DeletedBy *issues.Actor `json:"deleted_by"`
	EditedAt  *string       `json:"edited_at"`
	CreatedAt time.Time     `json:"created_at"`
}

type readAsk struct {
	ID        string          `json:"id"`
	IssueKey  *string         `json:"issue_key"`
	Author    issues.Actor    `json:"author"`
	State     string          `json:"state"`
	Question  string          `json:"question"`
	Anchor    *readAnchor     `json:"anchor"`
	Answer    json.RawMessage `json:"answer"`
	CreatedAt time.Time       `json:"created_at"`
	Thread    *struct {
		Replies []readComment `json:"replies"`
	} `json:"thread,omitempty"`
}

type correction struct {
	Body string       `json:"body"`
	At   string       `json:"at"`
	By   issues.Actor `json:"by"`
}

func runReadPost(ctx context.Context, x dispatchcli.Exec, target readTarget, options readOptions) error {
	if options.blocks || options.output != "" || options.direction != "" {
		return clikit.Usage("This post reference takes --as-of or, for corrections, --history.")
	}
	path := map[string]string{"id": target.slug}
	query := url.Values{}
	name := "read-" + target.kind
	if options.asOf != "" {
		if options.history {
			return clikit.Usage("Use --history without --as-of.")
		}
		name += "-at-cut"
		query.Set("as_of", options.asOf)
	}
	var text strings.Builder
	if target.kind == "ask" {
		var ask readAsk
		var legacy struct {
			Ask     readAsk       `json:"ask"`
			Replies []readComment `json:"replies"`
		}
		if options.asOf != "" {
			if _, err := x.Step(ctx, name, dispatchcli.StepInput{Path: path, Query: query}, &legacy); err != nil {
				return err
			}
			ask = legacy.Ask
		} else if _, err := x.Step(ctx, name, dispatchcli.StepInput{Path: path, Query: query}, &ask); err != nil {
			return err
		}
		if ask.ID == "" || target.owner != "" && readValue(ask.IssueKey) != target.owner {
			return readFailure("ASK_NOT_FOUND", "No ask matches this reference.")
		}
		fmt.Fprintf(&text, "Ask: %s\nStatus: %s\nQuestion: %s\n", ask.ID, ask.State, ask.Question)
		if len(ask.Answer) > 0 && string(ask.Answer) != "null" {
			fmt.Fprintf(&text, "Answer: %s\n", readAnswer(ask.Answer))
		}
		replies := legacy.Replies
		if ask.Thread != nil {
			replies = ask.Thread.Replies
		}
		for _, reply := range replies {
			text.WriteString(commentText("reply", reply) + "\n")
		}
		return printReadResult(x, struct {
			Ask readAsk `json:"ask"`
		}{ask}, text.String())
	}
	var thread struct {
		readComment
		Comment readComment   `json:"comment"`
		Message readComment   `json:"message"`
		Replies []readComment `json:"replies"`
		History []correction  `json:"history,omitempty"`
	}
	if _, err := x.Step(ctx, name, dispatchcli.StepInput{Path: path, Query: query}, &thread); err != nil {
		return err
	}
	post := thread.readComment
	if options.asOf != "" {
		post = thread.Comment
		if target.kind == "message" {
			post = thread.Message
		}
	}
	if post.ID == "" || target.owner != "" && readValue(post.IssueKey) != target.owner {
		return readFailure("POST_NOT_FOUND", "No post matches this reference.")
	}
	if target.kind == "message" {
		thread.Message = post
	} else {
		thread.Comment = post
	}
	if options.history {
		var page dispatchwire.Page[correction]
		if _, err := x.Step(ctx, "list-"+target.kind+"-correction", dispatchcli.StepInput{Path: path}, &page); err != nil {
			return err
		}
		thread.History = page.Items
		fmt.Fprintf(&text, "History: %s\n", post.ID)
		for _, change := range thread.History {
			fmt.Fprintf(&text, "%s · %s\n%s\n", readActor(change.By), change.At, change.Body)
		}
	} else {
		text.WriteString(commentText(target.kind, post) + "\n")
		if len(thread.Replies) != 0 {
			text.WriteString("Reply chain:\n")
		}
		for _, reply := range thread.Replies {
			text.WriteString(commentText("reply", reply) + "\n")
		}
	}
	return printReadResult(x, thread, text.String())
}

func readAnswer(raw json.RawMessage) string {
	var body struct {
		Text     string   `json:"text"`
		Selected []string `json:"selected"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return string(raw)
	}
	return readOr(body.Text, strings.Join(body.Selected, ", "))
}

func readIssueComments(ctx context.Context, x dispatchcli.Exec, path map[string]string, key string) error {
	comments, err := readPostPages[readComment](ctx, x, "list-issue-comment", path, nil)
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
		Key   string        `json:"key"`
		Items []readComment `json:"items"`
	}{key, comments}, text.String())
}

func readOpenArtifactThreads(ctx context.Context, x dispatchcli.Exec, record artifactRead) ([]string, error) {
	path := map[string]string{"id": record.ID}
	askStep, commentStep := "list-artifact-ask", "list-artifact-comment"
	if record.IssueKey != nil {
		path = map[string]string{"key": *record.IssueKey}
		askStep, commentStep = "list-issue-ask", "list-issue-comment"
	}
	asks, err := readPostPages[readAsk](ctx, x, askStep, path, url.Values{"state": {"open"}})
	if err != nil {
		return nil, err
	}
	comments, err := readPostPages[readComment](ctx, x, commentStep, path, nil)
	if err != nil {
		return nil, err
	}
	var threads []string
	byID := make(map[string]readComment, len(comments))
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

func commentRoot(post readComment, byID map[string]readComment) string {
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

func commentText(kind string, post readComment) string {
	line := fmt.Sprintf("%s %s · %s · %s", kind, post.ID, readActor(post.Author), post.CreatedAt.Format(time.RFC3339Nano))
	if post.Anchor != nil && post.Anchor.Quote != "" {
		line += "\n> " + post.Anchor.Quote
	}
	if post.ReplyTo != nil {
		line += "\nReply to: " + *post.ReplyTo
	}
	if post.Answers != nil && (post.ReplyTo == nil || *post.Answers != *post.ReplyTo) {
		line += "\nAnswers: " + *post.Answers
	}
	if post.DeletedAt != nil {
		return line + "\nDeleted: " + post.DeletedAt.Format(time.RFC3339Nano) + " by " + readActor(readValue(post.DeletedBy))
	}
	if post.EditedAt != nil {
		line += "\nEdited: " + *post.EditedAt
	}
	if post.Body != "" {
		line += "\n" + post.Body
	}
	return line
}

func readPostPages[T any](ctx context.Context, x dispatchcli.Exec, name string, path map[string]string, filters url.Values) ([]T, error) {
	q := documents.LookupQuery{Limit: 50}
	var rows []T
	for {
		query := q.Values()
		for key, values := range filters {
			query[key] = values
		}
		var page dispatchwire.Page[T]
		if _, err := x.Step(ctx, name, dispatchcli.StepInput{Path: path, Query: query}, &page); err != nil {
			return nil, err
		}
		rows = append(rows, page.Items...)
		q.Offset += len(page.Items)
		if q.Offset >= page.Total {
			return rows, nil
		}
		if len(page.Items) == 0 {
			return nil, readFailure("POST_PAGE_INCOMPLETE", "Dispatch returned an empty page before the reported total.")
		}
	}
}

func readIssueReferences(ctx context.Context, x dispatchcli.Exec, path map[string]string, options readOptions) ([]string, error) {
	if options.asOf != "" {
		return nil, clikit.Usage("Use --references without --as-of for an issue.")
	}
	var page dispatchwire.Page[artifactRef]
	query := url.Values{"relation": {"mentions_" + options.direction}, "limit": {"50"}, "offset": {strconv.Itoa(options.offset)}}
	if _, err := x.Step(ctx, "list-issue-reference", dispatchcli.StepInput{Path: path, Query: query}, &page); err != nil {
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

type issueTreeNode struct {
	ID       string         `json:"id"`
	Issue    string         `json:"issue"`
	Kind     string         `json:"kind"`
	State    string         `json:"state"`
	BlockID  string         `json:"block_id"`
	Text     string         `json:"text"`
	Author   []issues.Actor `json:"author"`
	Revision string         `json:"revision"`
	Parent   *struct {
		ID string `json:"id"`
	} `json:"parent"`
	PlanPosition *int `json:"plan_position"`
	PlanStart    *int `json:"plan_start"`
	PlanDone     *int `json:"plan_done"`
}

func readIssueTree(ctx context.Context, x dispatchcli.Exec, key string, options readOptions) error {
	if options.asOf != "" {
		return clikit.Usage("Use --view without --as-of.")
	}
	var nodes []issueTreeNode
	query := url.Values{"view": {options.view}}
	seen := make(map[string]bool)
	for {
		var page struct {
			Nodes  []issueTreeNode `json:"nodes"`
			Cursor *string         `json:"cursor"`
		}
		if _, err := x.Step(ctx, "list-tree", dispatchcli.StepInput{Path: map[string]string{"key": key}, Query: query}, &page); err != nil {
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
		query.Set("cursor", *page.Cursor)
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
		Key   string          `json:"key"`
		View  string          `json:"view"`
		Items []issueTreeNode `json:"items"`
	}{key, options.view, nodes}, text.String())
}
