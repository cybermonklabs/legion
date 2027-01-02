package corecmd

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/docref"
)

type issueRead = issues.IssueReadFields[artifactRow, posts.AskV2]
type issueEvent = events.Event[issues.Actor, json.RawMessage, struct{}]

type issueReadOutput struct {
	issueRead
	Events     []issueEvent `json:"events,omitempty"`
	LeftOut    []string     `json:"left_out,omitempty"`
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
			q.Include = append(q.Include, "legion", "reach")
		}
	}
	var out issueReadOutput
	path := map[string]string{"key": key}
	answer, err := x.Step(ctx, "read-issue", dispatchcli.StepInput{Path: path, Query: q.Values()}, &out.issueRead)
	if err != nil {
		return err
	}
	if out.Key == "" {
		return readFailure("ISSUE_NOT_FOUND", "Dispatch did not return the requested issue.")
	}
	if options.asOf != "" {
		out.Reach, out.ClaimLiveness, out.Legion = nil, nil, nil
		out.StartWait, out.StartHoldReason = "", ""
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
		if out.Children == nil || len(*out.Children) == 0 {
			text.WriteString("- none\n")
		} else {
			for _, child := range *out.Children {
				fmt.Fprintf(&text, "- %s: %s (%s)\n", child.Key, child.Title, child.Status)
			}
		}
	default:
		if target.kind == "log" {
			fmt.Fprintf(&text, "Key: %s\n", out.Key)
		} else {
			formatIssueSummary(ctx, x, &text, &out, answer.Body, options.asOf)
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
	}
	return printReadResult(x, out, text.String())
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

func printReadResult(x dispatchcli.Exec, out any, text string) error {
	body, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return x.Print(clikit.Composite, body, text)
}

func readOr(value, otherwise string) string {
	if value != "" {
		return value
	}
	return otherwise
}
