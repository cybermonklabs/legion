//go:build testhooks

package displaymodel

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type HistoricalIssueTreeRead struct {
	Issue          string                   `json:"issue"`
	View           string                   `json:"view"`
	Version        int                      `json:"version"`
	Converted      bool                     `json:"converted"`
	Tree           *string                  `json:"tree"`
	History        HistoricalTreeHistory    `json:"history"`
	ViewOf         *string                  `json:"view_of"`
	Documents      *HistoricalTreeDocuments `json:"documents"`
	Nodes          []HistoricalTreeNode     `json:"nodes"`
	Tuples         []HistoricalTreeTuple    `json:"tuples"`
	Cursor         *string                  `json:"cursor"`
	Remaining      *int                     `json:"remaining,omitempty"`
	CommentsBefore *string                  `json:"comments_before"`
}

type HistoricalTreeHistory struct {
	Content    string                     `json:"content"`
	Boundary   string                     `json:"boundary"`
	Membership string                     `json:"membership"`
	Incomplete []HistoricalTreeIncomplete `json:"incomplete"`
}

type HistoricalTreeIncomplete struct {
	Part   string `json:"part"`
	Reason string `json:"reason"`
}

type HistoricalTreeDocuments struct {
	Spec         *string `json:"spec"`
	Verification *string `json:"verification"`
	Plan         *string `json:"plan"`
}

type HistoricalTreeTuple struct {
	Kind string            `json:"kind"`
	From HistoricalTreeEnd `json:"from"`
	To   HistoricalTreeEnd `json:"to"`
}

type HistoricalTreeEnd struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type HistoricalTreeNode struct {
	Kind           string                     `json:"kind"`
	ID             string                     `json:"id"`
	BlockID        string                     `json:"block_id,omitempty"`
	Supertag       string                     `json:"supertag"`
	Issue          string                     `json:"issue,omitempty"`
	ReadOnly       bool                       `json:"read_only,omitempty"`
	Role           string                     `json:"role"`
	Parent         *HistoricalTreeParent      `json:"parent"`
	Rank           *string                    `json:"rank"`
	PlacementSeq   *int64                     `json:"placement_seq"`
	Author         []model.Actor              `json:"author"`
	State          string                     `json:"state"`
	Visibility     string                     `json:"visibility"`
	MadeAt         *time.Time                 `json:"made_at"`
	EditedAt       *time.Time                 `json:"edited_at,omitempty"`
	DeletedAt      *time.Time                 `json:"deleted_at,omitempty"`
	DeletedBy      *model.Actor               `json:"deleted_by,omitempty"`
	Attributes     map[string]string          `json:"attributes"`
	Text           string                     `json:"text"`
	TextTree       DisplayTree                `json:"text_tree,omitempty"`
	NoConversation bool                       `json:"no_conversation,omitempty"`
	Document       *HistoricalTreeDocument    `json:"document,omitempty"`
	Ask            *HistoricalTreeAsk         `json:"ask,omitempty"`
	Decision       *HistoricalTreeDecision    `json:"decision,omitempty"`
	Result         *HistoricalTreeResult      `json:"result,omitempty"`
	Check          *HistoricalTreeCheck       `json:"check,omitempty"`
	Plan           *HistoricalTreePlan        `json:"plan,omitempty"`
	Checks         *int                       `json:"checks,omitempty"`
	Title          *string                    `json:"title,omitempty"`
	Anchor         *HistoricalTreeAnchor      `json:"anchor,omitempty"`
	BlockAnchor    *HistoricalTreeBlockAnchor `json:"block_anchor,omitempty"`
	*HistoricalTreeIssue
}

type HistoricalTreeIssue struct {
	Converted bool                     `json:"converted"`
	Tree      *string                  `json:"tree"`
	ViewOf    *string                  `json:"view_of"`
	Documents *HistoricalTreeDocuments `json:"documents"`
}

type HistoricalTreeParent struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	Supertag  string `json:"supertag"`
	FirstLine string `json:"first_line"`
	Issue     string `json:"issue,omitempty"`
}

type HistoricalTreeDocument struct {
	ArtifactID string `json:"artifact_id"`
	Slug       string `json:"slug"`
	Position   int    `json:"position"`
}

type HistoricalTreeAsk struct {
	Options    []model.AskOption `json:"options"`
	Urgency    string            `json:"urgency"`
	Multiple   bool              `json:"multiple"`
	Answer     *string           `json:"answer"`
	AnswerTree DisplayTree       `json:"answer_tree,omitempty"`
	Selected   []string          `json:"selected"`
	AnsweredBy *string           `json:"answered_by"`
	AnsweredAt *time.Time        `json:"answered_at"`
}

type HistoricalTreeDecision struct {
	Decision
	Uncertainty       *string                      `json:"uncertainty"`
	UncertaintyReason *string                      `json:"uncertainty_reason"`
	WaitingChange     *HistoricalTreeWaitingChange `json:"waiting_change"`
}

type HistoricalTreeWaitingChange struct {
	CommentID string    `json:"comment_id"`
	CreatedAt time.Time `json:"created_at"`
}

type HistoricalTreeResult struct {
	Verdict      string                      `json:"verdict"`
	Retracted    *model.CheckResultRetracted `json:"retracted,omitempty"`
	CheckVersion int                         `json:"check_version"`
	CheckSHA256  string                      `json:"check_sha256"`
}

type HistoricalTreeCheck struct {
	TextSHA256     string `json:"text_sha256"`
	ChangedVersion int    `json:"changed_version"`
}

type HistoricalTreePlan struct {
	Position *int                 `json:"position"`
	Needs    []HistoricalTreeNeed `json:"needs"`
	Size     string               `json:"size,omitempty"`
	Skills   []string             `json:"skills"`
	Docs     []string             `json:"docs"`
	Cycle    bool                 `json:"cycle"`
	Start    *HistoricalTreePlan  `json:"start,omitempty"`
	Done     *HistoricalTreePlan  `json:"done,omitempty"`
}

type HistoricalTreeNeed struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Half string `json:"half,omitempty"`
}

type HistoricalTreeAnchor struct {
	Document *HistoricalTreeDocumentAnchor `json:"-"`
	Node     *HistoricalTreeNodeAnchor     `json:"-"`
}

var errHistoricalTreeAnchorForm = errors.New("a historical tree anchor holds exactly one form, a document's or a node's")

func (a HistoricalTreeAnchor) MarshalJSON() ([]byte, error) {
	switch {
	case a.Document != nil && a.Node == nil:
		return json.Marshal(a.Document)
	case a.Node != nil && a.Document == nil:
		return json.Marshal(a.Node)
	}
	return nil, errHistoricalTreeAnchorForm
}

type HistoricalTreeDocumentAnchor struct {
	model.Anchor
	Occurrence      *int   `json:"occurrence,omitempty"`
	ContainerNodeID string `json:"container_node_id,omitempty"`
}

type HistoricalTreeNodeAnchor struct {
	Node       HistoricalTreeAnchorNode `json:"node"`
	Quote      string                   `json:"quote"`
	Occurrence int                      `json:"occurrence"`
	Orphaned   bool                     `json:"orphaned"`
	Segments   []HistoricalTreeSegment  `json:"segments,omitzero"`
}

type HistoricalTreeAnchorNode struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	State string `json:"state"`
}

type HistoricalTreeSegment struct {
	Block string `json:"block"`
	From  int    `json:"from"`
	To    int    `json:"to"`
}

type HistoricalTreeBlockAnchor struct {
	ArtifactID string `json:"artifact_id"`
	BlockID    string `json:"block_id"`
}
