package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type IssueAskRow struct {
	ShapedAsk
	LastReply *model.AskLastReply `json:"last_reply"`
	Thread    *AskThread          `json:"thread,omitempty"`
}

type AskOptionRead struct {
	model.AskOption
	LabelTree       DisplayTree `json:"label_tree,omitempty"`
	DescriptionTree DisplayTree `json:"description_tree,omitempty"`
}

type AskEditPreviousRead struct {
	model.AskEditPrevious
	QuestionTree DisplayTree     `json:"question_tree,omitempty"`
	Options      []AskOptionRead `json:"options"`
}

type AskEditRead struct {
	model.AskEdit
	Previous AskEditPreviousRead `json:"previous"`
}

type RewriteWordingRead struct {
	Title    string          `json:"title,omitempty"`
	Body     string          `json:"body"`
	BodyTree DisplayTree     `json:"body_tree,omitempty"`
	Options  []AskOptionRead `json:"options,omitempty"`
	Multiple bool            `json:"multiple,omitempty"`
}

type AskRewriteRead struct {
	State        string                     `json:"state"`
	By           string                     `json:"by"`
	At           time.Time                  `json:"at"`
	Original     RewriteWordingRead         `json:"original"`
	Reason       string                     `json:"reason,omitempty"`
	Instructions string                     `json:"instructions,omitempty"`
	BlockReceipt *model.BlockRewriteReceipt `json:"block_receipt,omitempty"`
}

type ShapedAsk struct {
	model.Ask
	Rewrite      *AskRewriteRead        `json:"rewrite,omitempty"`
	QuestionTree DisplayTree            `json:"question_tree,omitempty"`
	Options      []AskOptionRead        `json:"options"`
	Answer       *AskAnswerWithTree     `json:"answer"`
	Resolution   *AskResolutionWithTree `json:"resolution,omitempty"`
	model.NamedDocument
}

type InboxIssue struct {
	Key      string  `json:"key"`
	Title    string  `json:"title"`
	Status   *string `json:"status,omitempty" closedset:"issue_status"`
	Assignee *string `json:"assignee"`
}

type InboxDocument struct {
	Project string `json:"project"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
}

type AskThread struct {
	Replies   []ShapedComment     `json:"replies"`
	Edits     []AskEditRead       `json:"edits"`
	Answers   []AskAnswerWithTree `json:"answers"`
	Followers []model.AskFollower `json:"followers"`
	AskReach
}

type AskReach struct {
	Claimant *string `json:"claimant"`
	Route    *string `json:"route"`
	model.IssueRouteReach
}

type AskMentionResponse struct {
	ShapedAsk
	People []string `json:"people,omitempty"`
	Under  string   `json:"under,omitempty" description:"The canonical dispatch:// address of the node of the issue's conversation tree the ask was written under; absent when the write named no under."`
}

// AskCreatedV2 is the answer to the create of an ask on /api/v2: the ask as its writer reads it, and
// the node it was written under.
type AskCreatedV2 struct {
	AskWriteV2
	Under string `json:"under,omitempty" description:"The canonical dispatch:// address of the node of the issue's conversation tree the ask was written under; absent when the write named no under."`
}

type AskWriteV2 struct {
	ShapedAsk
	People          []string            `json:"people,omitempty"`
	OpenedEventID   int64               `json:"opened_event_id"`
	Ref             string              `json:"ref"`
	Issue           *InboxIssue         `json:"issue"`
	Document        *InboxDocument      `json:"document"`
	Priority        *int                `json:"priority"`
	LastReply       *model.AskLastReply `json:"last_reply"`
	QuestionBlockID string              `json:"question_block_id,omitempty"`
	ScopeArtifactID string              `json:"scope_artifact_id,omitempty"`
}

// AskEditV2 is the answer to an edit of an ask on /api/v2.
type AskEditV2 struct {
	AskWriteV2
	WordsRevision string `json:"words_revision" description:"The revision of the ask's words, for the words_revision of the next reword."`
}

type AskV2 struct {
	AskWriteV2
	ResolvedPriority *int       `json:"resolved_priority"`
	PriorityFrom     *string    `json:"priority_from"`
	Thread           *AskThread `json:"thread,omitempty"`
	Mark             *AskMarkV2 `json:"mark,omitempty"`
}

// AskReadV2 is the answer to the read of one ask on /api/v2: the ask as the lists answer it, and the
// item it became where its kind changed.
type AskReadV2 struct {
	AskV2
	MovedTo string `json:"moved_to,omitempty" description:"The canonical dispatch:// address of the item this ask became by a change of its kind, the last of a chain of such changes; absent where its kind never changed or the caller may not see that item."`
}

type AskMarkV2 struct {
	Kind         string  `json:"kind"`
	ID           string  `json:"id"`
	SnoozedUntil *string `json:"snoozed_until"`
}
