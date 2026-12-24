package displaymodel

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type IssueTreeRead struct {
	Issue          string                  `json:"issue"`
	Converted      bool                    `json:"converted"`
	Documents      *IssueTreeDocuments     `json:"documents"`
	Nodes          []IssueTreeNode         `json:"nodes" nullable:"false"`
	DocumentNodes  []IssueTreeDocumentNode `json:"document_nodes" nullable:"false"`
	Tuples         []IssueTreeTuple        `json:"tuples" nullable:"false"`
	Cursor         *string                 `json:"cursor"`
	Remaining      *int                    `json:"remaining"`
	CommentsBefore *string                 `json:"comments_before"`
}

type IssueTreeDocuments struct {
	Spec         *string `json:"spec"`
	Verification *string `json:"verification"`
	Plan         *string `json:"plan"`
}

type IssueTreeDocumentNode struct {
	ArtifactID string `json:"artifact_id"`
	Slug       string `json:"slug"`
	BlockCount int    `json:"block_count"`
}

// Document is where a typed block stands. The branch reads the node's own text;
// the ask and decisions reads supply the option and decision details.
// Converted and Documents are the issue's, on the issue's own node alone.
type IssueTreeNode struct {
	ChildCount     int                 `json:"child_count"`
	ChildrenCursor *string             `json:"children_cursor,omitempty"`
	Child          *model.IssueChild   `json:"child,omitempty"`
	Kind           string              `json:"kind"`
	ID             string              `json:"id"`
	BlockID        string              `json:"block_id,omitempty"`
	Supertag       string              `json:"supertag"`
	Role           string              `json:"role" enum:"tree,context"`
	Parent         *IssueTreeParent    `json:"parent"`
	RepliesToBlock *IssueTreeEnd       `json:"replies_to_block,omitempty"`
	Rank           *string             `json:"rank"`
	Author         []model.Actor       `json:"author" nullable:"false"`
	State          string              `json:"state" enum:"live,gone,proposed,settled,overtaken"`
	Visibility     string              `json:"visibility" enum:"project,author"`
	MadeAt         *time.Time          `json:"made_at"`
	PlacementSeq   *int64              `json:"placement_seq,omitempty"`
	EditedAt       *time.Time          `json:"edited_at,omitempty"`
	DeletedAt      *time.Time          `json:"deleted_at,omitempty"`
	DeletedBy      *model.Actor        `json:"deleted_by,omitempty"`
	Attributes     map[string]string   `json:"attributes" nullable:"false"`
	Text           string              `json:"text"`
	TextTree       DisplayTree         `json:"text_tree,omitempty"`
	Document       *IssueTreeDocument  `json:"document,omitempty"`
	Converted      *bool               `json:"converted,omitempty"`
	Documents      *IssueTreeDocuments `json:"documents,omitempty"`
}

type IssueTreeParent struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	Supertag  string `json:"supertag"`
	FirstLine string `json:"first_line"`
}

type IssueTreeEnd struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type IssueTreeTuple struct {
	Kind string       `json:"kind"`
	From IssueTreeEnd `json:"from"`
	To   IssueTreeEnd `json:"to"`
}

type IssueTreeDocument struct {
	ArtifactID string `json:"artifact_id"`
	Slug       string `json:"slug"`
	Position   int    `json:"position"`
}
