package goingplan

import (
	"context"
	"encoding/json"
	"maps"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

// The operations of the Record class: what a person does to a document, to a thread on one, or
// to an ask, from the page that holds it.
const (
	documentRename     = "dispatch_artifact_rename"
	documentDelete     = "dispatch_artifact_delete"
	documentApproval   = "dispatch_request_approval"
	documentReview     = "dispatch_review"
	documentPlanReview = "dispatch_plan_approve"
	documentRebuild    = "dispatch_artifact_rebuild"
	documentVersion    = "dispatch_artifact_version"

	threadResolve = "dispatch_resolve_comment"
	threadReopen  = "dispatch_reopen_comment"
	threadAccept  = "dispatch_accept_suggestion"
	threadReject  = "dispatch_reject_suggestion"
	threadEdit    = "dispatch_edit_comment"
	threadDelete  = "dispatch_delete_comment"
	threadDeliver = "dispatch_comment_deliver"

	askOpen    = "dispatch_ask"
	askEdit    = "dispatch_edit_ask"
	askResolve = "dispatch_resolve_ask"
	askDecline = "dispatch_decline_ask"
	askAnswer  = "dispatch_answer"
)

// recordSnapshot is the record a Record row acts on, as the person reads it before the change:
// a document of an issue or a project, a thread on one, or an ask. ID is what the row's route
// names in its path, and Issue the issue that holds the record, empty for a project's own
// document and for a thread or an ask on one.
type recordSnapshot struct {
	ID       string `json:"id"`
	Issue    string `json:"issue,omitempty"`
	Name     string `json:"name,omitempty"`
	State    string `json:"state,omitempty"`
	Body     string `json:"body,omitempty"`
	Question string `json:"question,omitempty"`
	Version  int    `json:"version,omitempty"`
}

func recordArgumentProblem(tool string, args map[string]any) error {
	switch tool {
	case documentRename:
		if !hasText(args["name"]) {
			return refusal("renaming a document needs a name")
		}
	case documentReview:
		verdict, _ := args["verdict"].(string)
		if verdict == "changes_requested" && !hasText(args["reason"]) {
			return refusal("a request for changes needs a reason")
		}
	case threadEdit:
		if !hasText(args["body"]) {
			return refusal("editing a post needs its new words")
		}
	case askEdit:
		if !hasText(args["question"]) {
			return refusal("rewording an ask needs its new question")
		}
	case askOpen:
		if !hasText(args["question"]) {
			return refusal("opening an ask needs a question")
		}
	case askAnswer:
		options, _ := args["options"].([]any)
		if len(options) == 0 && !hasText(args["text"]) {
			return refusal("answering an ask needs a chosen option or the person's words")
		}
	}
	return nil
}

// readRecordTarget reads the record the row acts on through the person's own visibility, and
// builds the body the route takes.
func readRecordTarget(ctx context.Context, lookups Lookups, tool goingtools.Tool, args map[string]any, change *fieldChange) error {
	if lookups.Person.Kind != "user" || !hasText(lookups.Person.ID) || lookups.Record == nil {
		return refusal("a plan lookup needs an authenticated person")
	}
	raw, err := lookups.Record(ctx, tool.Spec.Name, args)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &change.record); err != nil {
		return err
	}
	if change.record.ID == "" {
		return refusal("the target does not exist or is not available to this person")
	}
	change.issue.Key, change.ask.ID = change.record.Issue, change.record.ID
	change.body = recordBody(tool, args)
	return nil
}

// recordBody is what the row sends to its route: the fixed values the route's state takes, and
// the values the person's request names.
func recordBody(tool goingtools.Tool, args map[string]any) map[string]any {
	body := map[string]any{}
	if route, _, found := routeOf(tool, args); found {
		maps.Copy(body, route.Body)
	}
	switch tool.Spec.Name {
	case documentRename:
		body["name"] = args["name"]
	case documentApproval:
		maps.Copy(body, pickFields(args, "summary", "include_verification"))
	case documentReview:
		maps.Copy(body, pickFields(args, "version", "reason"))
		body["state"] = args["verdict"]
	case documentPlanReview:
		maps.Copy(body, pickFields(args, "version"))
	case documentRebuild:
		maps.Copy(body, pickFields(args, "markdown"))
	case documentVersion:
		maps.Copy(body, pickFields(args, "summary"))
	case threadEdit:
		maps.Copy(body, pickFields(args, "body"))
	case threadDeliver:
		maps.Copy(body, pickFields(args, "delivery", "target"))
	case askOpen:
		maps.Copy(body, pickFields(args, "question", "kind", "options", "multiple", "urgency", "anchor", "asked_of"))
	case askEdit:
		maps.Copy(body, pickFields(args, "question", "options", "multiple", "urgency"))
	case askResolve, askDecline:
		maps.Copy(body, pickFields(args, "reason"))
	case askAnswer:
		maps.Copy(body, pickFields(args, "text"))
		if options, named := args["options"]; named {
			body["selected"] = options
		}
		body["expected_edited_at"] = answerPrecondition(args["edited_at"])
	case documentDelete, threadDelete:
		return nil
	}
	return body
}

// answerPrecondition is the wording an answer answers: the ask's edited_at, or null where the
// ask was never edited, which the tool takes as the word null.
func answerPrecondition(value any) any {
	if edited, said := value.(string); said && edited != "" && edited != "null" {
		return edited
	}
	return nil
}

// observeRecord says what the person reads beside a Record row: the names of what changes,
// what each holds now, and what the row would leave.
func observeRecord(tool goingtools.Tool, args map[string]any, change fieldChange) (fields []string, before, after any) {
	record := change.record
	switch tool.Spec.Name {
	case documentRename:
		return []string{"name"}, map[string]any{"name": record.Name}, map[string]any{"name": args["name"]}
	case documentDelete:
		return []string{"deleted"}, map[string]any{"deleted": false}, map[string]any{"deleted": true}
	case threadEdit:
		return []string{"body"}, map[string]any{"body": record.Body}, map[string]any{"body": args["body"]}
	case threadDelete:
		return []string{"deleted"}, map[string]any{"deleted": false}, map[string]any{"deleted": true}
	case askEdit:
		return []string{"question"}, map[string]any{"question": record.Question}, map[string]any{"question": args["question"]}
	case askAnswer:
		return []string{"answer"},
			map[string]any{"question": record.Question, "state": record.State},
			map[string]any{"question": record.Question, "state": "answered", "answer": pickFields(args, "options", "text")}
	case documentVersion:
		return []string{"version"},
			map[string]any{"version": record.Version},
			map[string]any{"version": record.Version + 1, "summary": args["summary"]}
	}
	if state, moves := recordState(tool, args); moves {
		return []string{"state"}, map[string]any{"state": record.State}, map[string]any{"state": state}
	}
	return []string{recordAct(tool.Spec.Name)}, nil, change.body
}

// recordState is the state a row moves its thread or its ask to, where it moves one.
func recordState(tool goingtools.Tool, args map[string]any) (string, bool) {
	route, _, found := routeOf(tool, args)
	if !found {
		return "", false
	}
	state, moves := route.Body["state"].(string)
	return state, moves
}

// recordAct names, for a row that adds a record of its own rather than changing a value, what
// the row adds.
func recordAct(tool string) string {
	switch tool {
	case documentApproval:
		return "approval_request"
	case documentReview:
		return "review"
	case documentPlanReview:
		return "plan_review"
	case documentRebuild:
		return "rebuild"
	case threadDeliver:
		return "delivery"
	case askOpen:
		return "ask"
	}
	return strings.TrimPrefix(tool, "dispatch_")
}
