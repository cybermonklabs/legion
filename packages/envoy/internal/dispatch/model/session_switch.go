package model

import (
	"strings"
	"unicode"
)

// isSessionSwitchCommand reports whether body is a model or thinking switch line, the line the
// live view's switch writes: the whole body, trimmed, is one `/model <value>` or `/effort <value>`
// line, its value not empty and holding no whitespace (switchMessageInput in
// packages/dispatch/web/src/features/agent-view/use-session-switch.ts, and switchCommand there
// in the release before it). A body that only mentions /model in its prose is not one. The body
// alone decides nothing: IsSessionSwitch judges whether a send of it would switch the session.
func isSessionSwitchCommand(body string) bool {
	command := strings.TrimSpace(body)
	value, found := strings.CutPrefix(command, "/model ")
	if !found {
		value, found = strings.CutPrefix(command, "/effort ")
	}
	return found && value != "" && !strings.ContainsFunc(value, unicode.IsSpace)
}

// IsSessionSwitch reports whether a send of message in mode delivery is a model or thinking switch
// the session runs as its own turn: a message a person wrote themselves (an author of kind "user"
// with no act, the agent an author records when it wrote for its person) on no issue, no
// broadcast's copy, sent as Send (steer) or Aside, whose body is one switch line
// (isSessionSwitchCommand). It mirrors isUserTurnCandidate in
// packages/pi-shared/src/accept-user-turn.ts and the accept route's own checks (api.acceptDeliveryAs,
// the accept of both versions, which refuses a message an agent wrote for its person as
// ACCEPT_WRITTEN_BY_AGENT), which admit only that shape to run as the session's own turn. Every
// other message reaches the session as a card and changes no model - an issue message, a mention, a
// broadcast copy, a BTW, a session's message and a message an agent wrote for its person among
// them, whatever its body - so a stopped session's listener stores it like any other message (spec
// R6).
//
// A send that is one asks the listener for a session that is running now whatever its request
// said, at every attempt and every send, each judged in the mode that attempt is sent in and never
// stored on a row (api.deliverMessageWith): a switch an earlier release stored with no flag on its
// rows included, and a Retry or a Use Aside instead of a switch included, while a Use BTW instead
// of it is queued. This rule decides a switch, not the client's connected_only, which a send to a
// session may still set to ask the same (api.createAgentMessageInput.ConnectedOnly). A tab loaded
// before connected_only existed sends the switch without the field, and a switch stored for a
// stopped session would change that session's model or thinking level at an unknown later time,
// long after the person chose it. The spec keeps the switch out of the queued path (its non-goal,
// dispatch://INFRA-626/spec), and plan D9 and its switch rule table refuse it for a stopped session
// with nothing stored (dispatch://INFRA-626/artifact/plan-md).
func IsSessionSwitch(message Message, delivery string) bool {
	return message.IssueKey == nil && message.BroadcastID == nil &&
		message.Author.Kind == "user" && message.Author.Act == nil &&
		(delivery == "aside" || delivery == "steer") && isSessionSwitchCommand(message.Body)
}
