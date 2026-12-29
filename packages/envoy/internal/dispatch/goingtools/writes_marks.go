package goingtools

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

// Mark is a record a person puts beside the work rather than in it: a check result, a
// deploy, a priority, a reasoning record, a mark in their own Inbox, a correction or a
// delivery of a message, the end of an agent's turn, or agreement with a decision. The
// row's item is the record it acts on, and its issue the issue that record stands on.
const Mark WriteClass = "mark"

const (
	priorityPath         = "/api/v2/priorities"
	onePriorityPath      = priorityPath + "/{id}"
	resultStatePath      = "/api/v2/results/{id}/state"
	issueResultsPath     = Issue + "/results"
	issueCarriesPath     = Issue + "/result-carries"
	deployPath           = "/api/v2/deploys"
	issueLensPath        = Issue + "/lenses"
	issueHandoffPath     = Issue + "/handoffs"
	definitionPath       = "/api/v2/definitions"
	interruptPath        = "/api/v2/agents/{session_id}/interrupts"
	decisionStatePath    = Issue + "/decisions/{block_id}/state"
	marksPath            = "/api/v2/me/marks"
	oneMarkPath          = marksPath + "/{kind}/{id}"
	issueSubscriberPath  = Issue + "/subscribers/{session_id}"
	artifactSubscriber   = Document + "/subscribers/{session_id}"
	messagePath          = "/api/v2/messages/{id}"
	messageRepliesPath   = messagePath + "/replies"
	messageDeliveryPath  = messagePath + "/deliveries"
	deliveryStatePath    = messageDeliveryPath + "/{attempt}/state"
	markArmArgumentHelp  = "read: the mark is read. unread: it is unread again. The Inbox shows it either way."
	deliveryArgumentHelp = "btw: the agent reads it at its own pace. aside: it reads it next. steer: it stops for it."
	interruptArgument    = "The identifier of the turn to stop, as the agent's conversation shows it."
)

// markSpecs describes the operations of the mark class the command bar has that no agent tool
// offers. They are not part of toolspec.DispatchTools, so no agent reads them and no CLI
// command answers to them; they exist because a person reaches these routes from the dashboard.
var markSpecs = []toolspec.DispatchTool{
	{
		Name: "dispatch_priority",
		Description: "Open a priority: a line of work that issues are ranked under. Name the identifier " +
			"it is known by and its title.",
		Arguments: []toolspec.ToolField{
			{Name: "priority", Kind: toolspec.ToolFieldString, Required: true,
				Description: "The identifier the priority is known by, in lower case, such as merge-queue."},
			{Name: "title", Kind: toolspec.ToolFieldString, Required: true, Description: "The priority's title."},
			{Name: "description", Kind: toolspec.ToolFieldString, Description: "What the priority covers."},
			{Name: "owner", Kind: toolspec.ToolFieldString, Description: "The login of the person who owns it."},
		},
		Example: json.RawMessage(`{"priority":"merge-queue","title":"The merge queue"}`),
	},
	{
		Name: "dispatch_priority_update",
		Description: "Change a priority's title, description or owner, or close it. Set remove true to " +
			"close it. Name the priority and each value to change.",
		Arguments: []toolspec.ToolField{
			{Name: "priority", Kind: toolspec.ToolFieldString, Required: true, Description: "The priority's identifier."},
			{Name: "title", Kind: toolspec.ToolFieldString, Description: "The priority's title."},
			{Name: "description", Kind: toolspec.ToolFieldString, Description: "What the priority covers."},
			{Name: "owner", Kind: toolspec.ToolFieldString, Description: "The login of the person who owns it."},
			{Name: "remove", Kind: toolspec.ToolFieldBoolean, Description: "True closes the priority."},
		},
		Example: json.RawMessage(`{"priority":"merge-queue","title":"The merge queue, held"}`),
	},
	{
		Name: "dispatch_result_carry",
		Description: "Carry a check result recorded on another issue onto this one, where the same commit " +
			"answers for both. Name the issue, the check and the issue the result is carried from.",
		Arguments: []toolspec.ToolField{
			{Name: "issue", Kind: toolspec.ToolFieldString, Required: true, Description: "The issue the result is carried onto."},
			{Name: "check", Kind: toolspec.ToolFieldString, Required: true, Description: "The check the result answers for."},
			{Name: "carried_from", Kind: toolspec.ToolFieldString, Required: true,
				Description: "The key of the issue whose result is carried."},
			{Name: "reason", Kind: toolspec.ToolFieldString, Required: true,
				Description: "One line saying why the carried result still holds."},
			{Name: "commit", Kind: toolspec.ToolFieldString, Description: "The commit the carried result was recorded on."},
		},
		Example: json.RawMessage(`{"issue":"CORE-12","check":"build","carried_from":"CORE-11"}`),
	},
	{
		Name: "dispatch_definition",
		Description: "Ask Dispatch to define the words of an ask or of a document, so the reader reads them " +
			"as the writer meant them. Name the ask or the document, and the words.",
		Arguments: []toolspec.ToolField{
			{Name: "ask", Kind: toolspec.ToolFieldString, Description: "The ask whose words are defined."},
			{Name: "artifact", Kind: toolspec.ToolFieldString, Description: "The document whose words are defined."},
			{Name: "words", Kind: toolspec.ToolFieldArray, Required: true,
				Item:        &toolspec.ToolField{Kind: toolspec.ToolFieldString},
				Description: "The words to define, as they stand in the text."},
		},
		Example: json.RawMessage(`{"ask":"1f0c2f44-0d8c-4a6b-8a2f-1f0c2f440d8c","words":["lane"]}`),
	},
	{
		Name: "dispatch_interrupt",
		Description: "Stop an agent's turn. The agent finishes what it is writing and takes no further step " +
			"of that turn. Name the agent's session and the turn.",
		Arguments: []toolspec.ToolField{
			{Name: "session", Kind: toolspec.ToolFieldString, Required: true, Description: "The agent's session identifier."},
			{Name: "turn", Kind: toolspec.ToolFieldString, Required: true, Description: interruptArgument},
		},
		Example: json.RawMessage(`{"session":"01a2be39-e8b2-75ca-ad23-721d75814379","turn":"3"}`),
	},
	{
		Name: "dispatch_decision_agree",
		Description: "Agree with a decision of an issue's document, as it stands. Name the issue and the " +
			"decision's block. Set remove true to take agreement back.",
		Arguments: []toolspec.ToolField{
			{Name: "issue", Kind: toolspec.ToolFieldString, Required: true, Description: "The issue whose decision is agreed with."},
			{Name: "decision", Kind: toolspec.ToolFieldString, Required: true,
				Description: "The decision's block, as the document names it."},
			{Name: "remove", Kind: toolspec.ToolFieldBoolean, Description: "True takes the agreement back."},
		},
		Example: json.RawMessage(`{"issue":"CORE-12","decision":"one-queue"}`),
	},
	{
		Name: "dispatch_inbox_mark",
		Description: "Mark a thread of your own Inbox read or unread. Name the kind and the identifier of " +
			"the thread, or leave both out to mark every thread the Inbox shows.",
		Arguments: []toolspec.ToolField{
			{Name: "kind", Kind: toolspec.ToolFieldString, Description: `The thread's kind, such as "issue" or "ask".`},
			{Name: "item", Kind: toolspec.ToolFieldString, Description: "The thread's identifier."},
			{Name: "arm", Kind: toolspec.ToolFieldEnum, Required: true, Values: []string{"read", "unread"},
				Description: markArmArgumentHelp},
		},
		Example: json.RawMessage(`{"kind":"issue","item":"CORE-12","arm":"read"}`),
	},
	{
		Name: "dispatch_unsubscribe",
		Description: "Take an agent's session off what it follows, so Dispatch sends it no more of that " +
			"issue or document. Name the session and the issue or the document.",
		Arguments: []toolspec.ToolField{
			{Name: "session", Kind: toolspec.ToolFieldString, Required: true, Description: "The agent's session identifier."},
			{Name: "issue", Kind: toolspec.ToolFieldString, Description: "The issue the session stops following."},
			{Name: "artifact", Kind: toolspec.ToolFieldString, Description: "The document the session stops following."},
		},
		Example: json.RawMessage(`{"session":"01a2be39-e8b2-75ca-ad23-721d75814379","issue":"CORE-12"}`),
	},
	{
		Name: "dispatch_message_reply",
		Description: "Answer an agent's message in its own thread. Name the message, the delivery attempt " +
			"it answers, and the words.",
		Arguments: []toolspec.ToolField{
			{Name: "message", Kind: toolspec.ToolFieldString, Required: true, Description: "The message answered."},
			{Name: "attempt", Kind: toolspec.ToolFieldNumber, Required: true,
				Description: "The delivery attempt the answer belongs to, as the thread numbers them."},
			{Name: "body", Kind: toolspec.ToolFieldString, Required: true, Description: "The answer's words."},
		},
		Example: json.RawMessage(`{"message":"1f0c2f44-0d8c-4a6b-8a2f-1f0c2f440d8c","attempt":1,"body":"Go ahead."}`),
	},
	{
		Name: "dispatch_message_delivery",
		Description: "Send a message to its agent again, where the first delivery did not reach it. Name " +
			"the message and how it is delivered.",
		Arguments: []toolspec.ToolField{
			{Name: "message", Kind: toolspec.ToolFieldString, Required: true, Description: "The message delivered again."},
			{Name: "delivery", Kind: toolspec.ToolFieldEnum, Required: true, Values: []string{"btw", "aside", "steer"},
				Description: deliveryArgumentHelp},
		},
		Example: json.RawMessage(`{"message":"1f0c2f44-0d8c-4a6b-8a2f-1f0c2f440d8c","delivery":"aside"}`),
	},
	{
		Name: "dispatch_delivery_state",
		Description: "Say that a delivery attempt of a message was taken. Name the message, the attempt " +
			"and the state it is left in.",
		Arguments: []toolspec.ToolField{
			{Name: "message", Kind: toolspec.ToolFieldString, Required: true, Description: "The message delivered."},
			{Name: "attempt", Kind: toolspec.ToolFieldString, Required: true,
				Description: "The delivery attempt, as the thread numbers them."},
			{Name: "state", Kind: toolspec.ToolFieldEnum, Required: true, Values: []string{"accepted"},
				Description: "accepted: the agent has taken the message."},
		},
		Example: json.RawMessage(`{"message":"1f0c2f44-0d8c-4a6b-8a2f-1f0c2f440d8c","attempt":"1","state":"accepted"}`),
	},
}

// markWrites binds each mark operation to the routes the person's own click takes. A mark is a
// record of what happened, so none of them is put back by an Undo: a result, a deploy, a
// reasoning record, a delivery and the end of a turn stand as they were written, and the ones a
// later row can change (a priority's values, a mark of the Inbox) are changed by a new row.
var markWrites = map[string]fieldWrite{
	"dispatch_priority": {
		class: Mark, undo: NotUndone, event: "priority.created",
		routes: []Route{{Method: http.MethodPost, Pattern: priorityPath}},
	},
	"dispatch_priority_update": {
		class: Mark, undo: NotUndone, event: "priority.updated",
		routes: []Route{
			{
				Method: http.MethodDelete, Pattern: onePriorityPath, WhenArgument: "remove", WhenValue: true,
				Path: map[string]string{"id": "priority"},
			},
			{Method: http.MethodPatch, Pattern: onePriorityPath, Path: map[string]string{"id": "priority"}},
		},
	},
	"dispatch_result": {
		class: Mark, undo: NotUndone, event: "result.recorded",
		routes: []Route{
			{Method: http.MethodPut, Pattern: resultStatePath, Path: map[string]string{"id": "retract"}},
			{Method: http.MethodPost, Pattern: issueResultsPath, Path: map[string]string{"key": "issue"}},
		},
	},
	"dispatch_result_carry": {
		class: Mark, undo: NotUndone, event: "result.recorded",
		routes: []Route{{Method: http.MethodPost, Pattern: issueCarriesPath, Path: map[string]string{"key": "issue"}}},
	},
	"dispatch_deploy": {
		class: Mark, undo: NotUndone, event: "deploy.recorded",
		routes: []Route{{Method: http.MethodPost, Pattern: deployPath}},
	},
	"dispatch_lens": {
		class: Mark, undo: NotUndone, event: "lens.invoked",
		routes: []Route{{Method: http.MethodPost, Pattern: issueLensPath, Path: map[string]string{"key": "issue"}}},
	},
	"dispatch_handoff_write": {
		class: Mark, undo: NotUndone, event: "handoff.written",
		routes: []Route{{Method: http.MethodPost, Pattern: issueHandoffPath, Path: map[string]string{"key": "issue"}}},
	},
	"dispatch_definition": {
		class: Mark, undo: NotUndone, event: "definition.created",
		routes: []Route{{Method: http.MethodPost, Pattern: definitionPath}},
	},
	"dispatch_interrupt": {
		class: Mark, undo: NotUndone, event: "agent.interrupted",
		routes: []Route{{Method: http.MethodPost, Pattern: interruptPath, Path: map[string]string{"session_id": "session"}}},
	},
	"dispatch_decision_agree": {
		class: Mark, undo: NotUndone, event: "decision.kept",
		routes: []Route{{
			Method: http.MethodPut, Pattern: decisionStatePath,
			Path: map[string]string{"key": "issue", "block_id": "decision"},
		}},
	},
	"dispatch_inbox_mark": {
		class: Mark, undo: NotUndone, event: "mark.written",
		routes: []Route{
			{Method: http.MethodPatch, Pattern: oneMarkPath, Path: map[string]string{"kind": "kind", "id": "item"}},
			{Method: http.MethodPatch, Pattern: marksPath},
		},
	},
	"dispatch_unsubscribe": {
		class: Mark, undo: NotUndone, event: "subscription.removed",
		routes: []Route{
			{
				Method: http.MethodDelete, Pattern: artifactSubscriber,
				Path: map[string]string{"id": "artifact", "session_id": "session"},
			},
			{
				Method: http.MethodDelete, Pattern: issueSubscriberPath,
				Path: map[string]string{"key": "issue", "session_id": "session"},
			},
		},
	},
	"dispatch_edit_message": {
		class: Mark, undo: NotUndone, event: "message.edited",
		routes: []Route{{Method: http.MethodPatch, Pattern: messagePath, Path: map[string]string{"id": "message"}}},
	},
	"dispatch_delete_message": {
		class: Mark, undo: NotUndone, event: "message.deleted",
		routes: []Route{{Method: http.MethodDelete, Pattern: messagePath, Path: map[string]string{"id": "message"}}},
	},
	"dispatch_message_reply": {
		class: Mark, undo: NotUndone, event: "message.answered",
		routes: []Route{{Method: http.MethodPost, Pattern: messageRepliesPath, Path: map[string]string{"id": "message"}}},
	},
	"dispatch_message_delivery": {
		class: Mark, undo: NotUndone, event: "message.delivered",
		routes: []Route{{Method: http.MethodPost, Pattern: messageDeliveryPath, Path: map[string]string{"id": "message"}}},
	},
	"dispatch_delivery_state": {
		class: Mark, undo: NotUndone, event: "message.delivered",
		routes: []Route{{
			Method: http.MethodPut, Pattern: deliveryStatePath,
			Path: map[string]string{"id": "message", "attempt": "attempt"},
		}},
	},
}

// markTool returns a mark operation, whether its specification is generated for the agent tools
// or belongs to the command bar alone.
func markTool(name string) (Tool, bool) {
	write, bound := markWrites[name]
	if !bound {
		return Tool{}, false
	}
	if index, generated := specIndex[name]; generated {
		return write.tool(toolspec.DispatchTools[index]), true
	}
	for _, spec := range markSpecs {
		if spec.Name == name {
			return write.tool(spec), true
		}
	}
	return Tool{}, false
}

// appendMarkWrites adds the mark operations the command bar has alone, after the generated
// ones. A mark operation that an agent tool also names is listed in generated order.
func appendMarkWrites(writes []Tool) []Tool {
	for _, spec := range markSpecs {
		if _, generated := specIndex[spec.Name]; generated {
			continue
		}
		if write, bound := markWrites[spec.Name]; bound {
			writes = append(writes, write.tool(spec))
		}
	}
	return writes
}
