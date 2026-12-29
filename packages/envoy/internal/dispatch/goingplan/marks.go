package goingplan

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

const (
	priorityOpen     = "dispatch_priority"
	priorityUpdate   = "dispatch_priority_update"
	resultRecord     = "dispatch_result"
	resultCarry      = "dispatch_result_carry"
	deployRecord     = "dispatch_deploy"
	lensInvoke       = "dispatch_lens"
	handoffWrite     = "dispatch_handoff_write"
	definitionAsk    = "dispatch_definition"
	agentInterrupt   = "dispatch_interrupt"
	decisionAgree    = "dispatch_decision_agree"
	inboxMark        = "dispatch_inbox_mark"
	unsubscribe      = "dispatch_unsubscribe"
	messageEdit      = "dispatch_edit_message"
	messageDelete    = "dispatch_delete_message"
	messageReply     = "dispatch_message_reply"
	messageDelivery  = "dispatch_message_delivery"
	deliveryStateSet = "dispatch_delivery_state"
)

// messageSnapshot is what a mark row reads of the message it acts on: the message, the issue
// it stands on, and whether a correction has already taken its words away.
type messageSnapshot struct {
	ID       string `json:"id"`
	IssueKey string `json:"issue_key"`
	Deleted  bool   `json:"deleted"`
}

// prioritySnapshot is what a mark row reads of the priority it changes.
type prioritySnapshot struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Owner       string `json:"owner"`
	Closed      bool   `json:"closed"`
}

// resultSnapshot is what a retracting row reads of the check result it names.
type resultSnapshot struct {
	ID       string `json:"id"`
	IssueKey string `json:"issue_key"`
	Check    string `json:"check"`
	Verdict  string `json:"verdict"`
}

// sessionSnapshot is what a mark row reads of the agent session it names.
type sessionSnapshot struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
	IssueKey  string `json:"issue_key"`
}

// decisionSnapshot is what an agreeing row reads of the decision it agrees with: the issue's
// document, the decision's block, and the text it was read at, which the route fences on.
type decisionSnapshot struct {
	IssueKey   string `json:"issue_key"`
	BlockID    string `json:"block_id"`
	TextSHA256 string `json:"text_sha256"`
	KeptBy     string `json:"kept_by"`
}

func markArgumentProblem(tool string, args map[string]any) error {
	switch tool {
	case priorityUpdate:
		if remove, _ := args["remove"].(bool); !remove && !namesOne(args, "title", "description", "owner") {
			return refusal("name a value to change: title, description or owner, or remove the priority")
		}
	case resultRecord:
		if !hasText(args["retract"]) && (!hasText(args["issue"]) || !hasText(args["check"]) ||
			!hasText(args["verdict"]) || !hasText(args["commit"])) {
			return refusal("recording a result needs an issue, a check, a verdict and a commit")
		}
		if hasText(args["retract"]) && !hasText(args["reason"]) {
			return refusal("retracting a result needs the reason it is retracted")
		}
	case definitionAsk:
		if !hasText(args["ask"]) && !hasText(args["artifact"]) {
			return refusal("name the ask or the document whose words are defined")
		}
		if words, ok := args["words"].([]any); !ok || len(words) == 0 {
			return refusal("name the words to define")
		}
	case inboxMark:
		if hasText(args["kind"]) != hasText(args["item"]) {
			return refusal("name the thread's kind and its identifier, or neither")
		}
	case unsubscribe:
		if hasText(args["issue"]) == hasText(args["artifact"]) {
			return refusal("name the issue or the document the session stops following, not both")
		}
	case messageReply, messageEdit:
		if !hasText(args["body"]) {
			return refusal("a reply or a correction of a message needs its words")
		}
	}
	return nil
}

// readMarkTarget reads the record a mark row acts on through the person's own visibility,
// fills the route's path arguments, and builds the body the route takes.
func readMarkTarget(ctx context.Context, lookups Lookups, tool goingtools.Tool, args map[string]any, change *fieldChange) error {
	change.path = map[string]string{}
	name := func(argument, value string) { change.path[argument] = value }
	text := func(argument string) string {
		value, _ := args[argument].(string)
		return value
	}
	switch tool.Spec.Name {
	case priorityOpen:
		change.mark = strings.TrimSpace(text("priority"))
		change.body = pickFields(args, "title", "description", "owner")
		change.body["id"] = change.mark
	case priorityUpdate:
		priority, err := readPlanItem[prioritySnapshot](ctx, lookups, "priority", text("priority"))
		if err != nil {
			return err
		}
		if priority.ID == "" {
			return fmt.Errorf("priority lookup %q returned no identifier", text("priority"))
		}
		change.mark, change.priority = priority.ID, priority
		name("priority", priority.ID)
		if remove, _ := args["remove"].(bool); !remove {
			change.body = pickFields(args, "title", "description", "owner")
		}
	case resultRecord:
		if reference := text("retract"); reference != "" {
			result, err := readPlanItem[resultSnapshot](ctx, lookups, "result", reference)
			if err != nil {
				return err
			}
			if result.ID == "" {
				return fmt.Errorf("result lookup %q returned no identifier", reference)
			}
			change.mark, change.result, change.issue.Key = result.ID, result, result.IssueKey
			name("retract", result.ID)
			change.body = map[string]any{"state": "retracted", "reason": args["reason"]}
			return nil
		}
		if err := readMarkIssue(ctx, lookups, args, change); err != nil {
			return err
		}
		change.body = pickFields(args, "check", "role", "surface", "run", "observed", "commit",
			"negative_control", "verdict", "failed", "skipped", "excluded", "screenshots")
	case resultCarry:
		if err := readMarkIssue(ctx, lookups, args, change); err != nil {
			return err
		}
		change.body = pickFields(args, "check", "commit", "carried_from", "reason")
	case deployRecord:
		change.mark = text("repo")
		change.body = pickFields(args, "repo", "program", "commit", "deployed_at", "url")
	case lensInvoke:
		if err := readMarkIssue(ctx, lookups, args, change); err != nil {
			return err
		}
		change.body = pickFields(args, "on", "kind", "verdict", "findings", "triggered_by", "visibility")
	case handoffWrite:
		if err := readMarkIssue(ctx, lookups, args, change); err != nil {
			return err
		}
		change.body = pickFields(args, "phase", "body")
	case definitionAsk:
		if reference := text("ask"); reference != "" {
			ask, err := readPlanItem[askTarget](ctx, lookups, "ask", reference)
			if err != nil {
				return err
			}
			change.ask, change.mark = ask, ask.ID
			if ask.IssueKey != nil {
				change.issue.Key = *ask.IssueKey
			}
			change.body = map[string]any{"ask_id": ask.ID, "words": args["words"]}
			return nil
		}
		issue, artifact, err := documentTarget(ctx, lookups, args)
		if err != nil {
			return err
		}
		change.mark, change.issue.Key = artifact, issue
		change.body = map[string]any{"document": artifact, "words": args["words"]}
	case agentInterrupt:
		session, err := readPlanItem[sessionSnapshot](ctx, lookups, "agent_session", text("session"))
		if err != nil {
			return err
		}
		if session.SessionID == "" {
			return fmt.Errorf("session lookup %q returned no session", text("session"))
		}
		change.mark, change.session, change.issue.Key = session.SessionID, session, session.IssueKey
		name("session", session.SessionID)
		change.body = map[string]any{"turn_id": args["turn"]}
	case decisionAgree:
		decision, err := readPlanItem[decisionSnapshot](ctx, lookups, "decision",
			text("issue")+"#"+text("decision"))
		if err != nil {
			return err
		}
		if decision.BlockID == "" {
			return fmt.Errorf("decision lookup %q returned no block", text("decision"))
		}
		change.mark, change.decision, change.issue.Key = decision.IssueKey, decision, decision.IssueKey
		name("issue", decision.IssueKey)
		name("decision", decision.BlockID)
		change.body = map[string]any{"text_sha256": decision.TextSHA256, "state": "kept"}
		if remove, _ := args["remove"].(bool); remove {
			change.body["state"] = "open"
		}
	case inboxMark:
		change.mark = lookups.Person.ID
		if kind := text("kind"); kind != "" {
			name("kind", kind)
			name("item", text("item"))
			change.body = map[string]any{"arm": args["arm"]}
			return nil
		}
		change.body = map[string]any{"filter": map[string]any{}, "set": args["arm"]}
	case unsubscribe:
		name("session", text("session"))
		if reference := text("artifact"); reference != "" {
			issue, artifact, err := documentTarget(ctx, lookups, args)
			if err != nil {
				return err
			}
			change.mark, change.issue.Key = artifact, issue
			name("artifact", artifact)
			return nil
		}
		if err := readMarkIssue(ctx, lookups, args, change); err != nil {
			return err
		}
	case messageEdit, messageDelete, messageReply, messageDelivery, deliveryStateSet:
		message, err := readPlanItem[messageSnapshot](ctx, lookups, "message", text("message"))
		if err != nil {
			return err
		}
		if message.ID == "" {
			return fmt.Errorf("message lookup %q returned no identifier", text("message"))
		}
		if message.Deleted {
			return refusal("the message is deleted, and a deleted message takes no further change")
		}
		change.mark, change.message, change.issue.Key = message.ID, message, message.IssueKey
		name("message", message.ID)
		switch tool.Spec.Name {
		case messageEdit:
			change.body = pickFields(args, "body")
		case messageReply:
			change.body = pickFields(args, "attempt", "body")
		case messageDelivery:
			change.body = pickFields(args, "delivery")
		case deliveryStateSet:
			name("attempt", markNumber(args["attempt"]))
			change.body = pickFields(args, "state")
		}
	}
	return nil
}

// readMarkIssue reads the issue a mark row stands on, and makes it the row's item.
func readMarkIssue(ctx context.Context, lookups Lookups, args map[string]any, change *fieldChange) error {
	issue, err := readPlanIssue(ctx, lookups, args["issue"].(string))
	if err != nil {
		return err
	}
	change.issue, change.mark = issue, issue.Key
	return nil
}

func markNumber(value any) string {
	switch held := value.(type) {
	case string:
		return held
	case float64:
		return strconv.FormatInt(int64(held), 10)
	}
	return ""
}

// markTarget is the record a mark row acts on as the person sees it, and the issue it stands
// on where it stands on one.
func markTarget(change fieldChange) (item, issue string) {
	return change.mark, change.issue.Key
}

// observeMark says what the person reads beside a mark row: the names of what it writes, what
// the record holds now, and what the row would leave.
func observeMark(tool goingtools.Tool, args map[string]any, change fieldChange) (fields []string, before, after any) {
	switch tool.Spec.Name {
	case priorityOpen:
		return []string{"priority"}, nil, change.body
	case priorityUpdate:
		held := map[string]any{"title": change.priority.Title, "description": change.priority.Description,
			"owner": change.priority.Owner, "closed": change.priority.Closed}
		if remove, _ := args["remove"].(bool); remove {
			return []string{"closed"}, map[string]any{"closed": change.priority.Closed}, map[string]any{"closed": true}
		}
		was, wants := map[string]any{}, map[string]any{}
		for field, value := range change.body {
			was[field], wants[field] = held[field], value
		}
		return markFields(wants), was, wants
	case resultRecord:
		if change.result.ID != "" {
			return []string{"result"},
				map[string]any{"check": change.result.Check, "verdict": change.result.Verdict},
				map[string]any{"check": change.result.Check, "verdict": "retracted"}
		}
		return []string{"result"}, nil, change.body
	case resultCarry:
		return []string{"result"}, nil, change.body
	case deployRecord:
		return []string{"deploy"}, nil, change.body
	case lensInvoke:
		return []string{"lens"}, nil, change.body
	case handoffWrite:
		return []string{"handoff"}, nil, change.body
	case definitionAsk:
		return []string{"definition"}, nil, map[string]any{"words": args["words"]}
	case agentInterrupt:
		return []string{"turn"}, map[string]any{"agent": change.session.Title},
			map[string]any{"turn": args["turn"], "stopped": true}
	case decisionAgree:
		agreed := change.decision.KeptBy != ""
		remove, _ := args["remove"].(bool)
		return []string{"agreed"}, map[string]any{"agreed": agreed}, map[string]any{"agreed": !remove}
	case inboxMark:
		named := hasText(args["kind"])
		return []string{"mark"}, map[string]any{"thread": named},
			map[string]any{"arm": args["arm"], "thread": named}
	case unsubscribe:
		return []string{"following"}, followingValue(true), followingValue(false)
	case messageEdit:
		return []string{"message"}, nil, change.body
	case messageDelete:
		return []string{"message"}, map[string]any{"deleted": false}, map[string]any{"deleted": true}
	case messageReply:
		return []string{"reply"}, nil, change.body
	case messageDelivery, deliveryStateSet:
		return []string{"delivery"}, nil, change.body
	}
	return []string{"mark"}, nil, change.body
}

func markFields(values map[string]any) []string {
	fields := make([]string, 0, len(values))
	for field := range values {
		fields = append(fields, field)
	}
	slices.Sort(fields)
	return fields
}
