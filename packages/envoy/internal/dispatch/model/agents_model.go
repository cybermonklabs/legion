package model

import (
	"time"
)

// HeldRecordUnsaved is the reason a session holds messages while its own message records do not
// answer.
const HeldRecordUnsaved = "record_unsaved"

// HeldMessageReasons is each reason that a session reports the messages it holds with (held_messages
// of PATCH /api/v2/agents/{session_id}), and that the lists of agents and their states show.
var HeldMessageReasons = []string{HeldRecordUnsaved}

// AgentInterruptNoAnswerResponse is the refusal of a stop that its session did not answer.
type AgentInterruptNoAnswerResponse struct {
	Code  string `json:"code" enum:"AGENT_NO_ANSWER"`
	Error string `json:"error"`
	Cause string `json:"cause,omitempty" enum:"no_responder,timeout,unreadable"`
}

// HeldMessages is what a session reported it holds because its own message records do not answer
// (PATCH /api/v2/agents/{session_id}): how many, and why. A count of 0 holds nothing and has no
// reason.
type HeldMessages struct {
	Count  int    `json:"count" required:"true" minimum:"0"`
	Reason string `json:"reason,omitempty" closedset:"held_reason,v1"`
}

// OpenAskOwner identifies the issue or standalone project document holding an ask.
type OpenAskOwner struct {
	Issue    *OpenAskIssue    `json:"issue,omitempty"`
	Document *OpenAskDocument `json:"document,omitempty"`
}

// SessionAnswer kinds: an ask's current answer (its ID is the ask's), a comment, a message, or a
// person's decline of an ask (its ID is the ask's too). A decline is a kind of its own because the
// person chose nothing: a reader that drew it as an answer would draw an empty list of chosen
// options under a question nobody answered.
const (
	SessionAnswerKindAnswer   = "answer"
	SessionAnswerKindComment  = "comment"
	SessionAnswerKindMessage  = "message"
	SessionAnswerKindDeclined = "declined"
)

// SessionAnswer relations tell what an item is to the session that received it.
// packages/contracts/src/dispatch-api-limits.ts defines SESSION_ANSWER_RELATIONS.
// answered_your_ask, declined_your_ask and replied_on_your_ask are for a session that owns the
// ask: it wrote the ask or follows it (ask_followers). Any other session the same answer or
// decline reached reads answered_an_ask or declined_an_ask.
const (
	SessionAnswerRelationAnsweredYourAsk        = "answered_your_ask"
	SessionAnswerRelationAnsweredAnAsk          = "answered_an_ask"
	SessionAnswerRelationDeclinedYourAsk        = "declined_your_ask"
	SessionAnswerRelationDeclinedAnAsk          = "declined_an_ask"
	SessionAnswerRelationRepliedOnYourAsk       = "replied_on_your_ask"
	SessionAnswerRelationRepliedInCommentThread = "replied_in_a_comment_thread"
	SessionAnswerRelationCommentedOnDocument    = "commented_on_a_document"
	SessionAnswerRelationCommentedOnIssue       = "commented_on_an_issue"
	SessionAnswerRelationMentionedYou           = "mentioned_you"
	SessionAnswerRelationSentYouMessage         = "sent_you_a_message"
	SessionAnswerRelationRepliedToYourMessage   = "replied_to_your_message"
)

// SessionAnswerAsk is the ask a session answer item answers, declines or replies in, with its
// whole question, whoever asked it. The item's relation says whether the ask is the session's own.
type SessionAnswerAsk struct {
	ID       string `json:"id"`
	Question string `json:"question"`
}

// SessionAnswerCommandOutcome is the recorded outcome of a person's direct command.
type SessionAnswerCommandOutcome string

const (
	SessionAnswerCommandRan      SessionAnswerCommandOutcome = "ran"
	SessionAnswerCommandRefused  SessionAnswerCommandOutcome = "refused"
	SessionAnswerCommandNotSent  SessionAnswerCommandOutcome = "not_sent"
	SessionAnswerCommandNotKnown SessionAnswerCommandOutcome = "not_known"
)

// Terminal reports which outcomes a session can record. Not known is an answer read,
// never a fact a session writes.
func (o SessionAnswerCommandOutcome) Terminal() bool {
	return o == SessionAnswerCommandRan || o == SessionAnswerCommandRefused || o == SessionAnswerCommandNotSent
}

// JavaScriptWhitespaceSQL is the content of a SQL U&'...' character class matching JavaScript's \s.
const JavaScriptWhitespaceSQL = `\0009-\000D\0020\00A0\1680\2000-\200A\2028\2029\202F\205F\3000\FEFF`

// CommandHeadSQL reads a first-character / or ! line in body, a SQL expression, retaining
// a named slash command's exact token. Whitespace follows JavaScript's \s.
// The cheap prefix check keeps the regex off ordinary messages.
func CommandHeadSQL(body string) string {
	return `case when left(` + body + `, 1) in ('/', '!')
		then substring(` + body + ` from U&'^(/[^` + JavaScriptWhitespaceSQL + `]*|!)') end`
}

// SessionAnswer is one thing a person wrote that Dispatch addressed to a session, on
// GET /api/v1/agents/{session_id}/answers and GET /api/v2/agents/{session_id}/answers alike: an
// ask's current answer, a comment at its current body, a message, or a person's decline of an ask,
// each (Kind, ID) once. Author is always a user. Text is the person's own words in full ("" for an
// answer that chose options only, and for a decline the person wrote no note with). DispatchWords
// is set only on a decline of an ask the session wrote or follows: the words Dispatch wrote for the
// asking agent (DeclineDispatchWords), kept apart from the person's note so no reader has to cut
// one out of the other. Selected and Replaced are an answer's, each omitted when empty or false;
// EditedAt is an edited comment's or message's, and DeletedAt with DeletedBy mark a post its author
// deleted, whose Text is then empty; Ask is set on an answer, on a decline and on a reply in an
// ask's thread. Owner and Ref are nil for a direct message, which is on no issue and has no
// dispatch:// address; Href is then /agents/<session>/live.
type SessionAnswer struct {
	Kind           string                      `json:"kind"`
	Relation       string                      `json:"relation"`
	ID             string                      `json:"id"`
	At             time.Time                   `json:"at"`
	EditedAt       *time.Time                  `json:"edited_at,omitempty"`
	DeletedAt      *time.Time                  `json:"deleted_at,omitempty"`
	DeletedBy      *Actor                      `json:"deleted_by,omitempty"`
	Author         Actor                       `json:"author"`
	Text           string                      `json:"text"`
	DispatchWords  string                      `json:"dispatch_words,omitempty"`
	Selected       []string                    `json:"selected,omitempty"`
	Replaced       bool                        `json:"replaced,omitempty"`
	Ask            *SessionAnswerAsk           `json:"ask,omitempty"`
	Owner          *OpenAskOwner               `json:"owner"`
	Ref            *string                     `json:"ref"`
	Href           string                      `json:"href"`
	CommandOutcome SessionAnswerCommandOutcome `json:"command_outcome,omitempty" enum:"ran,refused,not_sent,not_known"`
	Targeted       bool                        `json:"targeted,omitempty" description:"At /api/v2, and at /api/v1 with targeted_comments=true: true on each item the session's own delivery attempt reached, sent or queued to it or, with command_outcomes, a failed accepted command. At /api/v1 without it: true on an item of kind message, which a message frame brought to the session. Omitted on every other item."`
}

// SessionAnswerRef names one item of a session's answers by its kind and id, as a SessionAnswer
// carries them.
type SessionAnswerRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}
