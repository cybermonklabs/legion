package model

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

const (
	SessionAnswerCommandRan      SessionAnswerCommandOutcome = "ran"
	SessionAnswerCommandRefused  SessionAnswerCommandOutcome = "refused"
	SessionAnswerCommandNotSent  SessionAnswerCommandOutcome = "not_sent"
	SessionAnswerCommandNotKnown SessionAnswerCommandOutcome = "not_known"
)

// JavaScriptWhitespaceSQL is the content of a SQL U&'...' character class matching JavaScript's \s.
const JavaScriptWhitespaceSQL = `\0009-\000D\0020\00A0\1680\2000-\200A\2028\2029\202F\205F\3000\FEFF`

// CommandHeadSQL reads a first-character / or ! line in body, a SQL expression, retaining
// a named slash command's exact token. Whitespace follows JavaScript's \s.
// The cheap prefix check keeps the regex off ordinary messages.
func CommandHeadSQL(body string) string {
	return `case when left(` + body + `, 1) in ('/', '!')
		then substring(` + body + ` from U&'^(/[^` + JavaScriptWhitespaceSQL + `]*|!)') end`
}

// SessionAnswerRef names one item of a session's answers by its kind and id, as a SessionAnswer
// carries them.
type SessionAnswerRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}
