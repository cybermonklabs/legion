package corecmd

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
)

func readEventLine(event issueEvent) string {
	var payload events.IssueLogPayload
	_ = json.Unmarshal(event.Payload, &payload)
	line := fmt.Sprintf("- #%d %s", event.Seq, event.Type)
	if ref := eventRef(event, payload); ref != "" {
		line += " " + ref
	}
	if payload.Under != "" && (event.Type == "ask.opened" || event.Type == "comment.created") {
		line += " under " + payload.Under
	}
	line += " · " + readActor(event.Actor) + " · " + event.CreatedAt.Format(time.RFC3339Nano)
	if head := eventHead(event.Type, payload); head != "" {
		line += " · " + head
	}
	return line
}

func eventRef(event issueEvent, payload events.IssueLogPayload) string {
	if event.Type == "node.changed" && len(payload.Nodes) == 1 {
		return payload.Nodes[0].Address
	}
	if payload.ID == "" || event.IssueKey == nil {
		return ""
	}
	kind, _, _ := strings.Cut(event.Type, ".")
	switch kind {
	case "suggestion":
		kind = "comment"
	case "ask", "comment", "message":
	default:
		return ""
	}
	return "dispatch://" + *event.IssueKey + "/" + kind + "/" + payload.ID
}

func eventHead(kind string, payload events.IssueLogPayload) string {
	switch kind {
	case "ask.opened", "ask.anchor_refreshed", "ask.edited", "ask.handed_back", "ask.resolved":
		return eventTextHead(payload.Question)
	case "ask.answered":
		answer := readValue(payload.Answer)
		head := eventTextHead(payload.Question) + " -> " + eventAskAnswerHead(answer.Selected, answer.Text)
		if previous := payload.PreviousAnswer; previous != nil {
			head += " (was: " + eventAskAnswerHead(previous.Selected, previous.Text) + ")"
		}
		return head
	case "ask.asked_of":
		return eventTextHead(payload.Question) + " -> asked of " + readOr(readValue(payload.AskedOf), "the assignee of its issue")
	case "comment.created", "comment.answered", "comment.anchor_refreshed", "comment.edited", "comment.resolved", "comment.reopened", "comment.deleted", "suggestion.accepted", "suggestion.rejected", "message.created", "message.answered", "message.edited", "message.deleted":
		return postEventHead(payload)
	case "artifact.version":
		version := readValue(payload.Version)
		return eventTextHead(fmt.Sprintf("%s v%d%s", payload.Name, version.Number, eventReason(readValue(version.Summary))))
	case "artifact.approved", "artifact.changes_requested":
		return artifactReviewEventHead(kind, payload)
	case "artifact.human_edited":
		editors := ""
		if len(payload.Editors) != 0 {
			editors = ", edited by " + strings.Join(payload.Editors, ", ")
		}
		return eventTextHead(fmt.Sprintf("%s v%s to v%s%s", readOr(payload.Name, "document"), eventVersionNumber(payload.FromVersion), eventVersionNumber(payload.ToVersion), editors))
	case "node.changed":
		heads := make([]string, len(payload.Nodes))
		for i, node := range payload.Nodes {
			heads[i] = changedNodeHead(node)
		}
		return eventTextHead(strings.Join(heads, "; "))
	case "artifact.removed", "artifact.restored":
		return eventTextHead(readValue(payload.Artifact).Name)
	case "issue.created", "issue.updated", "issue.closed":
		return issueStatusEventHead(kind, payload)
	case "issue.pull_request_attribution_changed":
		return fmt.Sprintf("Pull request %s#%d moved from %s to %s, decided by %s%s", payload.Repo, payload.Number, readOr(readValue(payload.From), "no issue"), readOr(readValue(payload.To), "no issue"), payload.Source, eventReason(payload.Reason))
	}
	return ""
}

func eventTextHead(value string) string {
	flat := strings.Join(strings.FieldsFunc(value, func(r rune) bool {
		return (unicode.IsSpace(r) && r != '\u0085') || r == '\ufeff'
	}), " ")
	head, cut := dispatchtext.HeadUnits16(flat, 120)
	if cut {
		return head + "…"
	}
	return head
}

func eventAskAnswerHead(options []string, answer *string) string {
	selected, text := strings.Join(options, ", "), readValue(answer)
	if selected != "" && text != "" {
		return eventTextHead(selected + " - " + text)
	}
	return eventTextHead(selected + text)
}

func postEventHead(payload events.IssueLogPayload) string {
	if payload.DeletedAt != nil {
		by := "its author"
		if payload.DeletedBy != nil {
			by = readPlainActor(*payload.DeletedBy)
		}
		return "Deleted by " + by + " at " + *payload.DeletedAt
	}
	if payload.Body == nil {
		return ""
	}
	head := eventTextHead(*payload.Body)
	if payload.EditedAt != nil {
		head += " · edited " + *payload.EditedAt
	}
	return head
}

func artifactReviewEventHead(kind string, payload events.IssueLogPayload) string {
	verb := "approved"
	if kind == "artifact.changes_requested" {
		verb = "changes requested"
	}
	version := readValue(payload.Version).Number
	reviewer := ""
	switch payload.Kind {
	case "plan_review":
		reviewer = " by plan review"
	case "parent_owner":
		reviewer = " by the parent architect"
	case "person":
		reviewer = " by a person"
	}
	return eventTextHead(fmt.Sprintf("%s v%d %s%s%s", payload.Name, version, verb, reviewer, eventReason(payload.Reason)))
}

func eventVersionNumber(number *int) string {
	if number == nil {
		return "?"
	}
	return fmt.Sprint(*number)
}

func changedNodeHead(node events.ChangedNode) string {
	act := readOr(node.Act, "changed")
	if node.Kind == "supersession" {
		branch := readOr(node.Under, "?")
		if node.Fields["of"] == "answer" {
			branch = "the answer to " + branch
		}
		return act + " supersession of " + branch
	}
	return act + " " + readOr(node.Kind, "node") + " " + readOr(node.Address, "?")
}

func issueStatusEventHead(kind string, payload events.IssueLogPayload) string {
	head := "status " + payload.Status
	if kind == "issue.created" && payload.Forced != nil {
		if len(payload.Forced.Past) == 0 {
			return head + " · forced, the near-copy check did not answer"
		}
		return head + " · forced past " + strings.Join(payload.Forced.Past, ", ")
	}
	if kind == "issue.closed" && payload.Close != nil && payload.Close.Disposition == "cancelled" {
		if payload.Close.FoldedInto != "" {
			return head + " · folded into dispatch://" + payload.Close.FoldedInto
		}
		return head + " · closed as cancelled" + eventReason(eventTextHead(payload.Close.Reason))
	}
	return head
}

func eventReason(reason string) string {
	if reason == "" {
		return ""
	}
	return ": " + reason
}

func readActor(actor issues.Actor) string {
	label := readPlainActor(actor)
	if actor.Kind == "session" && actor.Origin != nil && actor.Origin.SessionTitle != "" {
		label += " (" + actor.Origin.SessionTitle + ")"
	}
	return label
}

func readPlainActor(actor issues.Actor) string {
	label := readOr(strings.TrimSpace(actor.Kind+" "+actor.ID), "unknown actor")
	if actor.Kind == "session" && actor.Service != nil {
		service := *actor.Service
		parts := strings.Split(service, ":")
		if len(parts) == 4 && parts[0] == "system" && parts[1] == "serviceaccount" && parts[2] != "" && parts[3] != "" {
			service = parts[2] + "/" + parts[3]
		}
		return label + " (as " + service + ")"
	}
	if actor.Kind != "user" || actor.Act == nil {
		return label
	}
	act := actor.Act
	switch {
	case act.Agent == "command-bar" && act.TokenName != "":
		return label + ", through the command bar with token " + act.TokenName
	case act.Agent == "command-bar":
		return label + ", through the command bar"
	case act.Session != "":
		return label + ", acting through session " + act.Session
	case act.TokenName != "":
		return label + ", acting through token " + act.TokenName
	default:
		return label
	}
}
