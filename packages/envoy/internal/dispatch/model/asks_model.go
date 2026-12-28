package model

import (
	"time"
)

// ArtifactReviewEventPayload is the payload of artifact.approved and
// artifact.changes_requested: the review pinned to its version, and the approval
// ask it answered (nil when given from the document header with no request open at
// that version). CarriesVersion is the review's own (ArtifactReview.CarriesVersion),
// beside its Kind; a payload a release before it wrote holds no such key.
type ArtifactReviewEventPayload struct {
	ArtifactID          string  `json:"artifact_id"`
	Name                string  `json:"name"`
	Version             int     `json:"version"`
	Kind                string  `json:"kind"`
	CarriesVersion      *int    `json:"carries_version"`
	Actor               Actor   `json:"actor"`
	ParentIssueKey      *string `json:"parent_issue_key,omitempty"`
	Reason              *string `json:"reason"`
	AskID               *string `json:"ask_id"`
	ContentSHA256       *string `json:"content_sha256,omitempty"`
	ContentSHA256Source *string `json:"content_sha256_source,omitempty"`
}

// RewriteByPerson is the kind of a person's Rewrite (AskRewriteEdit.By, TextRewrite.By).
const RewriteByPerson = "person"

// AskRewriteEdit is the record of a rewrite an ask.edited carries: By is RewriteByPerson,
// AskedBy who asked for it, and Reason why: the instructions the person gave the Rewrite, which
// its first rewrite and its refine both followed, "" where they gave none. Kept names the rules of
// what a rewrite keeps (reviewer.Keep) that the instructions asked this rewrite to change and it
// kept, absent for none. AgentAnswer is whether the rewrite read the asking session's answer to
// Dispatch's side question, and QuestionMessage the message that keeps that question and its
// answer, on the asking session's own conversation, absent where no side question was sent.
// Original is set on a refine alone, the edit that writes a rewrite that read the answer over the
// run's first rewrite: the wording before that first rewrite, the agent's own, since the refine's
// previous wording is the first rewrite.
type AskRewriteEdit struct {
	By              string       `json:"by"`
	AskedBy         Actor        `json:"asked_by"`
	Reason          string       `json:"reason"`
	Kept            []string     `json:"kept,omitempty"`
	AgentAnswer     bool         `json:"agent_answer"`
	QuestionMessage string       `json:"question_message,omitempty"`
	Original        *TextWording `json:"original,omitempty"`
}

// The states of a rewrite (TextRewrite.State).
const (
	// RewriteRewriting is a person's Rewrite that runs.
	RewriteRewriting = "rewriting"
	// RewriteRewritten is a text whose wording is a rewrite.
	RewriteRewritten = "rewritten"
	// RewriteFailed is a person's Rewrite that failed or was not applied; the text is as it was.
	RewriteFailed = "failed"
)

// RewriteStates are the states a rewrite may hold.
var RewriteStates = []string{RewriteRewriting, RewriteRewritten, RewriteFailed}

// TextRewrite is what the read of an ask carries as `rewrite` where a rewrite of it runs, was
// written or failed: its state (RewriteRewriting, RewriteRewritten,
// RewriteFailed), whose rewrite it is (By: RewriteByPerson), when it started, was written or
// failed, the wording before it (Original, in the kind's fields), and the instructions the person
// gave the run, "" for none. Reason is why a failed one failed, and, on a written one, the
// sentence of each rule of what a rewrite keeps that the instructions asked it to change and it
// kept (AskRewriteEdit.Kept), "" for none. A rewritten ask's comes from its ask.edited, whose
// reason holds the instructions, and a run that goes on or failed from its ask_rewrites row. Set
// on reads, and on the payloads of ask.rewriting and ask.rewrite_failed, never on an ask.edited;
// absent where no rewrite touched the text.
type TextRewrite struct {
	State        string      `json:"state"`
	By           string      `json:"by"`
	At           time.Time   `json:"at"`
	Original     TextWording `json:"original"`
	Reason       string      `json:"reason,omitempty"`
	Instructions string      `json:"instructions,omitempty"`
}

// AskRewriteEventPayload is the payload of ask.rewriting and ask.rewrite_failed: the ask (ID)
// and its owner, its rewrite as a read now carries it (Rewrite), and its scope, as every ask.*
// event names it (ScopeArtifactID). Both events are quiet (events.Quiet): they reach no session
// as a card, and an open page follows the rewrite on them.
type AskRewriteEventPayload struct {
	ID              string      `json:"id"`
	IssueKey        *string     `json:"issue_key"`
	ArtifactID      *string     `json:"artifact_id"`
	Rewrite         TextRewrite `json:"rewrite"`
	ScopeArtifactID string      `json:"scope_artifact_id,omitempty"`
}

// NewAskEditEventPayload builds the payload of an `ask.edited` event; scopeArtifactID is the ask's
// scope at the write (AskEventPayload.ScopeArtifactID).
func NewAskEditEventPayload(
	ask Ask,
	previous AskEditPrevious,
	editedBy Actor,
	changes ReferenceChanges,
	scopeArtifactID string,
) AskEditEventPayload {
	return AskEditEventPayload{
		Ask:                     ask,
		ReferenceChangesPayload: NewReferenceChangesPayload(changes),
		Previous:                previous,
		EditedBy:                editedBy,
		ScopeArtifactID:         scopeArtifactID,
	}
}

// BlockRepairedEventPayload records one server-owned typed-block repair in a version.
type BlockRepairedEventPayload struct {
	BlockID     string `json:"block_id"`
	Version     int    `json:"version"`
	DisturbedBy Actor  `json:"disturbed_by"`
}

// MyAnswerToken is the personal token an answer was made through, as the act of its event
// recorded it: the session that presented it, the token's name, and the scopes it held. Scopes
// are the act's own snapshot (ActorAct.Scopes); where the act recorded none, they are the token's
// scopes as its row holds them now, and empty where neither holds any. ScopeApprove is among them
// only where the token held it.
type MyAnswerToken struct {
	Session   string   `json:"session,omitempty"`
	TokenName string   `json:"token_name,omitempty"`
	Scopes    []string `json:"scopes"`
}

// MyAgreementRow is one of the caller's agree marks: the answer it endorses, named by the id of
// that answer's ask.answered event and its `at`, when its maker marked it, whether that answer is
// still its ask's current one, the first answer the ask took after it, absent while it took none,
// and the agent's act the mark was made through (a personal token or a signed-in session), absent
// on a mark the person made in the browser.
type MyAgreementRow struct {
	AskID         string             `json:"ask_id"`
	AnswerEventID int64              `json:"answer_event_id"`
	AnswerAt      time.Time          `json:"answer_at"`
	AgreedAt      time.Time          `json:"agreed_at"`
	Current       bool               `json:"current"`
	Change        *MyAgreementChange `json:"change,omitempty"`
	ThroughToken  *MyAgreementToken  `json:"through_token,omitempty"`
}

// MyAgreementToken is the agent's act an agree mark was made through: the session the act of the
// mark's write named, and the name of the personal token it presented as its row of agent_tokens
// holds it now, each absent where there is none (a signed-in session presents no personal token).
type MyAgreementToken struct {
	Session   string `json:"session,omitempty"`
	TokenName string `json:"token_name,omitempty"`
}

// MyAgreementChange is the first answer an ask took after a marked one: the id of its
// ask.answered event, its `at`, and the actor that event records, with the act of the agent that
// gave it for the person where one did.
type MyAgreementChange struct {
	AnswerEventID int64     `json:"answer_event_id"`
	At            time.Time `json:"at"`
	By            Actor     `json:"by"`
}

// MyAgreementsResponse is a page of the caller's agree marks, newest mark first.
type MyAgreementsResponse struct {
	Rows   []MyAgreementRow `json:"rows"`
	Total  int              `json:"total"`
	Limit  int              `json:"limit"`
	Offset int              `json:"offset"`
}

// MyReviewDocument identifies the document a direct review was given on.
type MyReviewDocument struct {
	ID      string `json:"id"`
	Project string `json:"project"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
}

// AskResolutionWithdrawn is the AskResolution kind an issue's close records on each open ask it
// withdraws. Only the server writes it (the resolve route admits retracted and resolved alone), so
// the kind alone tells a close's withdrawal: the issue's reopen restores every ask resolved so,
// and a settlement of the closed issue's document treats none as decided, since the reopen undoes
// it. It is a constant of this package because the close and the reopen (api) and that settlement
// (docs) read it, and api imports docs, so docs cannot import api.
const AskResolutionWithdrawn = "withdrawn"

// AskResolutionDocumentDeleted is the AskResolution kind an earlier build's delete of a document
// recorded on each ask it withdrew: the document's open block asks and its open approval requests,
// and on a closed issue the asks of the document its close withdrew (AskResolutionWithdrawn). No
// route of this build writes it. Only the server wrote it, so the kind alone tells which asks that
// delete withdrew, apart from the close's: the issue's reopen and the ask repair, which read
// AskResolutionWithdrawn alone, leave them closed, and a settlement takes none as the source of a
// copy. It is a constant of this package, beside AskResolutionWithdrawn, and the settlement (docs)
// reads it.
const AskResolutionDocumentDeleted = "document_deleted"

// DeclineDispatchWords is what Dispatch writes beside a person's note when they decline to
// answer: the four sentences the asking agent reads to decide what to do next.
const DeclineDispatchWords = "The person chose not to answer this question. " +
	"Decide the next step without an answer. " +
	"Do not ask this question again unless the facts change. " +
	"Write in your work what you assumed."
