package corecmd

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
)

type issueRead = issues.IssueReadFields[artifactRow, readAsk]
type issueEvent = events.Event[issues.Actor, json.RawMessage, struct{}]

type issueReadOutput struct {
	issueRead
	Events     []issueEvent `json:"events,omitempty"`
	References []string     `json:"references,omitempty"`
}

func runReadIssue(ctx context.Context, x dispatchcli.Exec, target readTarget, options readOptions) error {
	if target.version != 0 || options.blocks || options.output != "" {
		return clikit.Usage("Use @vN, --blocks or --output with a document reference.")
	}
	key, err := docref.ResolveIssue(ctx, x, target.doc, options.asOf, "")
	if err != nil {
		return err
	}
	if options.view != "" {
		return readIssueTree(ctx, x, key, options)
	}
	q := issues.IssueReadV2Query{AsOfQuery: dispatchwire.AsOfQuery{AsOf: options.asOf}}
	switch target.kind {
	case "children":
		q.Include = []string{"children"}
	case "issue":
		q.Include = []string{"open_asks", "progress"}
		if options.asOf == "" {
			q.Include = append(q.Include, "legion")
		}
	}
	var out issueReadOutput
	path := map[string]string{"key": key}
	_, err = x.Step(ctx, "read-issue", dispatchcli.StepInput{Path: path, Query: q.Values()}, &out.issueRead)
	if err != nil {
		return err
	}
	if out.Key == "" {
		return readFailure("ISSUE_NOT_FOUND", "Dispatch did not return the requested issue.")
	}
	if target.kind == "comments" {
		return readIssueComments(ctx, x, path, out.Key)
	}
	var text strings.Builder
	switch {
	case options.direction != "":
		out.References, err = readIssueReferences(ctx, x, path, options)
		if err != nil {
			return err
		}
		fmt.Fprintf(&text, "Key: %s\n", out.Key)
		for _, ref := range out.References {
			fmt.Fprintln(&text, ref)
		}
	case target.kind == "children":
		fmt.Fprintf(&text, "Key: %s\nChildren:\n", out.Key)
		if out.Children != nil {
			for _, child := range *out.Children {
				fmt.Fprintf(&text, "- %s: %s (%s)\n", child.Key, child.Title, child.Status)
			}
		}
	default:
		if target.kind == "log" {
			fmt.Fprintf(&text, "Key: %s\n", out.Key)
		} else {
			formatIssueSummary(&text, out.issueRead)
		}
		out.Events, err = readIssueEvents(ctx, x, path, out.LastSeq, options)
		if err != nil {
			return err
		}
		text.WriteString("Events:\n")
		if len(out.Events) == 0 {
			text.WriteString("- none\n")
		}
		for _, event := range out.Events {
			fmt.Fprintln(&text, readEventLine(event))
		}
		if target.kind == "issue" {
			formatIssueStart(&text, out.issueRead)
		}
	}
	return printReadResult(x, out, text.String())
}

func formatIssueSummary(text *strings.Builder, issue issueRead) {
	fmt.Fprintf(text, "Title: %s\nKey: %s\nStatus: %s\n", issue.Title, issue.Key, issue.Status)
	text.WriteString(readIssueClaimLine(issue))
	fmt.Fprintf(text, "Assignee: %s\n", readOr(readValue(issue.Assignee), "unassigned"))
	if issue.ResolvedPriority != nil {
		fmt.Fprintf(text, "Priority: %d", *issue.ResolvedPriority)
		if issue.PriorityFrom != nil {
			fmt.Fprintf(text, " (from %s)", *issue.PriorityFrom)
		}
		text.WriteByte('\n')
	}
	fmt.Fprintf(text, "Labels: %s\n", readOr(strings.Join(issue.Labels, ", "), "none"))
	if issue.Route != nil {
		fmt.Fprintf(text, "Route: %s\n", *issue.Route)
	}
	if issue.ResolvedRepo != nil {
		fmt.Fprintf(text, "Repository: %s\n", *issue.ResolvedRepo)
	}
	if issue.DueDate != nil {
		fmt.Fprintf(text, "Due date: %s\n", *issue.DueDate)
	}
	if issue.Parent != nil {
		fmt.Fprintf(text, "Parent: %s\n", *issue.Parent)
	}
	text.WriteString("External links:\n")
	if len(issue.ExternalLinks) == 0 {
		text.WriteString("- none\n")
	}
	for _, link := range issue.ExternalLinks {
		fmt.Fprintf(text, "- %s", link.URL)
		if link.Kind != "" {
			fmt.Fprintf(text, " (%s)", link.Kind)
		}
		text.WriteByte('\n')
	}
	text.WriteString("Documents:\n")
	if len(issue.Artifacts) == 0 {
		text.WriteString("- none\n")
	}
	for _, row := range issue.Artifacts {
		fmt.Fprintf(text, "- %s — dispatch://%s/artifact/%s\n", row.Name, issue.Key, row.Slug)
	}
	text.WriteString("Open asks:\n")
	if issue.OpenAsks == nil || len(*issue.OpenAsks) == 0 {
		text.WriteString("- none\n")
	} else {
		for _, ask := range *issue.OpenAsks {
			fmt.Fprintf(text, "- %s: %s\n", ask.ID, ask.Question)
		}
	}
}

func formatIssueStart(text *strings.Builder, issue issueRead) {
	if issue.Status == "todo" && issue.Parent != nil {
		if issue.StartWait != "" {
			fmt.Fprintf(text, "Start wait: %s\n", issue.StartWait)
		}
		if issue.StartHoldReason != "" {
			fmt.Fprintf(text, "Hold reason: %s\n", issue.StartHoldReason)
		}
	}
	var blockers []string
	if issue.StartWait == "dependency" {
		blockers = issue.UnmetBlockers
		if len(blockers) == 0 {
			blockers = issue.BlockedBy
		}
	}
	if issue.Legion != nil && issue.Legion.State != nil {
		state := issue.Legion.State
		if state.Phase != "" {
			fmt.Fprintf(text, "Phase: %s\n", state.Phase)
		}
		if len(state.BlockedBy) > 0 {
			blockers = state.BlockedBy
		}
		if len(blockers) > 0 {
			fmt.Fprintf(text, "Blocked by: %s\n", strings.Join(blockers, ", "))
		}
		if state.WaitingLine != nil {
			fmt.Fprintf(text, "Place in line: %d of %d\n", state.WaitingLine.Place, state.WaitingLine.Length)
		}
	} else if len(blockers) > 0 {
		fmt.Fprintf(text, "Blocked by: %s\n", strings.Join(blockers, ", "))
	}
}

func readIssueEvents(ctx context.Context, x dispatchcli.Exec, path map[string]string, last int, options readOptions) ([]issueEvent, error) {
	count := min(last, options.events)
	if options.allEvents {
		count = last
	}
	q := events.IssuePageQuery{After: last - count, AsOf: options.asOf}
	var rows []issueEvent
	for len(rows) < count {
		q.Limit = min(200, count-len(rows))
		in := dispatchcli.StepInput{Path: path, Query: q.Values()}
		var page []issueEvent
		if options.asOf == "" {
			var answer dispatchwire.Page[issueEvent]
			if _, err := x.Step(ctx, "list-event", in, &answer); err != nil {
				return nil, err
			}
			page = answer.Items
		} else if _, err := x.Step(ctx, "list-event-at-cut", in, &page); err != nil {
			return nil, err
		}
		for _, row := range page {
			if row.Seq <= q.After {
				return nil, readFailure("EVENT_PAGE_OUT_OF_ORDER", "Dispatch returned events outside the requested sequence.")
			}
			if row.Seq > last {
				return rows, nil
			}
			rows = append(rows, row)
			q.After = row.Seq
			if len(rows) == count {
				return rows, nil
			}
		}
		if len(page) < q.Limit {
			break
		}
	}
	return rows, nil
}

func readEventLine(event issueEvent) string {
	var payload struct {
		ID       string `json:"id"`
		Under    string `json:"under"`
		Title    string `json:"title"`
		Body     string `json:"body"`
		Question string `json:"question"`
		Nodes    []struct {
			Address string `json:"address"`
		} `json:"nodes"`
	}
	_ = json.Unmarshal(event.Payload, &payload)
	line := fmt.Sprintf("- #%d %s", event.Seq, event.Type)
	kind, _, _ := strings.Cut(event.Type, ".")
	if kind == "suggestion" {
		kind = "comment"
	}
	if payload.ID != "" && event.IssueKey != nil && (kind == "ask" || kind == "comment" || kind == "message") {
		line += fmt.Sprintf(" dispatch://%s/%s/%s", *event.IssueKey, kind, payload.ID)
	}
	if event.Type == "node.changed" && len(payload.Nodes) == 1 {
		line += " " + payload.Nodes[0].Address
	}
	if payload.Under != "" && (event.Type == "ask.opened" || event.Type == "comment.created") {
		line += " under " + payload.Under
	}
	line += " · " + readActor(event.Actor) + " · " + event.CreatedAt.Format(time.RFC3339Nano)
	if head := readOr(payload.Title, readOr(payload.Question, payload.Body)); head != "" {
		line += " · " + strings.Join(strings.Fields(head), " ")
	}
	return line
}

func printReadResult(x dispatchcli.Exec, out any, text string) error {
	body, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return x.Print(clikit.Composite, body, text)
}

func readActor(actor issues.Actor) string {
	text := strings.TrimSpace(actor.Kind + " " + actor.ID)
	if actor.Kind == "session" && actor.Origin != nil && actor.Origin.SessionTitle != "" {
		text += " (" + actor.Origin.SessionTitle + ")"
	}
	return readOr(text, "unknown actor")
}

func readOr(value, otherwise string) string {
	if value != "" {
		return value
	}
	return otherwise
}

func readIssueClaimLine(issueRead) string { return "" }
