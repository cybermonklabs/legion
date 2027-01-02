package model

import (
	wiresearch "github.com/sjawhar/envoy/dispatchwire/search"
	"time"
)

// AskStateOpen is the state of an ask that waits for its answer.
const AskStateOpen = "open"

// AskRowOpenOf is the test that an ask, read from `asks` under the name ask, is open by its row
// alone. It stands here, below `asks`, because the graph and the reads at a past time ask it too.
func AskRowOpenOf(ask string) string { return ask + `.state = '` + AskStateOpen + `'` }

// AskRowNotOpenOf is the opposite test.
func AskRowNotOpenOf(ask string) string { return ask + `.state <> '` + AskStateOpen + `'` }

type RelatedAsk = wiresearch.RelatedAsk

// RelatedChecksReport is GET /api/v1/related-checks, and the report GET /api/v2/related-check-stats
// answers as asks.relatedCheckStatsV2: how the related-item checks recorded in related_checks within
// one window went, so a deploy's checks can be counted against its targets. On /api/v1, Project,
// SourceKind, From and To echo the filters, each null when not given (every project, every source
// kind, no lower or upper bound); /api/v2 echoes project as the list project= names, [] for none
// (asks.relatedCheckStatsV2). From is inclusive and To exclusive.
//
// BySourceKind, ByOutcome, BySearch and ByReason count the checks by each column; BySearch counts
// a check not made under "not_made", and ByReason leaves out the checks that had no reason (those
// searched by meaning and keywords). Each map holds only the values seen, and is {} for none.
// Completed is the checks that searched to the end (found or none, whatever the search mode),
// SkippedForTime those not made because the search ran out of time (reason timeout).
//
// OtherProjectOffers is how many writes of the same window offered an answered question of
// another project: one per write, whatever number of questions it offered. It is read from
// write_suggestions, the table that records each item a check offered, under the same window,
// project and source-kind filters; every other count here is read from related_checks, which
// holds no key of that table. Only an ask create records such a row (api.persistSuggestions), so
// the count is zero under any other source kind.
type RelatedChecksReport struct {
	Project            *string            `json:"project"`
	SourceKind         *string            `json:"source_kind"`
	From               *time.Time         `json:"from"`
	To                 *time.Time         `json:"to"`
	Total              int                `json:"total"`
	BySourceKind       map[string]int     `json:"by_source_kind"`
	ByOutcome          map[string]int     `json:"by_outcome"`
	BySearch           map[string]int     `json:"by_search"`
	ByReason           map[string]int     `json:"by_reason"`
	Completed          int                `json:"completed"`
	SkippedForTime     int                `json:"skipped_for_time"`
	OtherProjectOffers int                `json:"other_project_offers"`
	KeywordMS          RelatedCheckTiming `json:"keyword_ms"`
	TotalMS            RelatedCheckTiming `json:"total_ms"`
}

// RelatedCheckTiming summarizes one of related_checks' millisecond columns over the checks that
// hold a value in it (Count): its 50th and 95th percentiles, each a time some check took (a
// discrete percentile, never one between two checks), its largest value, and how many took more
// than 300 ms, the keyword search's target. P50, P95 and Max are null when Count is 0.
type RelatedCheckTiming struct {
	Count     int  `json:"count"`
	P50       *int `json:"p50"`
	P95       *int `json:"p95"`
	Max       *int `json:"max"`
	Over300MS int  `json:"over_300ms"`
}

// RewriteByPerson is the kind of a person's Rewrite (AskRewriteEdit.By, TextRewrite.By).
const RewriteByPerson = "person"

// AskRewriteEdit is the record of a rewrite an ask.edited carries: By is RewriteByPerson,
// AskedBy who asked for it, and Reason why: the instructions the person gave the Rewrite, which
// its first rewrite and its refine both followed, "" where they gave none. Kept names the rules of
// what a rewrite keeps (reviewer.Keep) that the instructions asked this rewrite to change and it
// kept, absent for none. AgentAnswer is whether the rewrite read the asking session's answer to
// Dispatch's side question, and QuestionMessage the direct post that keeps that question and its
// answer, on the asking session's own conversation, absent where no side question was sent.
// Original carries the words before the run's first write, including rich block wording. A
// refine's previous wording is the first rewrite, while its Original stays the same.
type AskRewriteEdit struct {
	By              string               `json:"by"`
	AskedBy         Actor                `json:"asked_by"`
	Reason          string               `json:"reason"`
	Kept            []string             `json:"kept,omitempty"`
	AgentAnswer     bool                 `json:"agent_answer"`
	QuestionMessage string               `json:"question_message,omitempty"`
	Original        *TextWording         `json:"original,omitempty"`
	BlockReceipt    *BlockRewriteReceipt `json:"block_receipt,omitempty"`
}

// BlockRewriteReceipt binds the saved decision question to its accepted start. Snapshot is a
// base64 Yjs V1 snapshot of item clocks and deletions at the write, with no item contents.
type BlockRewriteReceipt struct {
	BlockID   string    `json:"block_id"`
	RunAt     time.Time `json:"run_at"`
	Saved     string    `json:"saved"`
	Snapshot  string    `json:"snapshot"`
	Unchanged bool      `json:"unchanged,omitempty"`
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

// TextWording is a text's wording in its kind's fields: an issue's title and spec (Body), an
// ask's question (Body), options and choice, and any other kind's body.
type TextWording struct {
	Title    string      `json:"title,omitempty"`
	Body     string      `json:"body"`
	Options  []AskOption `json:"options,omitempty"`
	Multiple bool        `json:"multiple,omitempty"`
}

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
	State        string               `json:"state"`
	By           string               `json:"by"`
	At           time.Time            `json:"at"`
	Original     TextWording          `json:"original"`
	Reason       string               `json:"reason,omitempty"`
	Instructions string               `json:"instructions,omitempty"`
	BlockReceipt *BlockRewriteReceipt `json:"block_receipt,omitempty"`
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
