package model

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
)

// ArtifactRoleVerification and ArtifactRolePlan are the parts Artifact.Role names that this build
// writes. A document that plays none of them holds "".
const (
	ArtifactRoleVerification = "verification"
	ArtifactRolePlan         = "plan"
)

// RoleOfDocumentSlug is the role of RoleDocumentSlugs whose document slug names, or "" for a slug
// that names none of them.
func RoleOfDocumentSlug(slug string) string {
	for role, named := range RoleDocumentSlugs {
		if named == slug {
			return role
		}
	}
	return ""
}

// PictureMediaTypes are the media types of an artifact of the kind image. An upload is one by what its bytes are,
// and its version stores that type.
var PictureMediaTypes = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}

// ArtifactApproval is a document's approval state as of its latest version:
// draft (never reviewed or requested), awaiting (an approval ask is open),
// approved (approved at the latest version), stale (approved at an older
// version, or approved before the document was retired, whose retirement
// superseded the approval), or changes_requested (the latest review asks for changes). An
// awaiting approval carries its request's WaitingOn: agent once a version moved
// the request past the one its agent handed to the human, or a reply left it with
// the agent; human otherwise (the ask reads' waiting_on). Seq is the latest
// review's event sequence on the document's owner, absent for a review recorded
// before Dispatch kept it and on every read the release before that serves during
// a rollout or a rollback, so a missing Seq does not prove an older review: the
// owner's row lock orders its events as they commit, so Seq places the review
// among them where At, its transaction's start, cannot. Seq orders; Version, not
// Seq, says which version the review covers.
type ArtifactApproval struct {
	State               string                `json:"state"`
	LatestVersion       int                   `json:"latest_version"`
	Version             *int                  `json:"version,omitempty"`
	By                  *Actor                `json:"by,omitempty"`
	At                  *string               `json:"at,omitempty"`
	Seq                 *int64                `json:"seq,omitempty"`
	Reason              *string               `json:"reason,omitempty"`
	AskID               *string               `json:"ask_id,omitempty"`
	ContentSHA256       *string               `json:"content_sha256,omitempty"`
	ContentSHA256Source *string               `json:"content_sha256_source,omitempty"`
	RequestedBy         *Actor                `json:"requested_by,omitempty"`
	WaitingOn           string                `json:"waiting_on,omitempty"`
	Kind                string                `json:"kind,omitempty"`
	CarriesVersion      *int                  `json:"carries_version"`
	Documents           []AskApprovalDocument `json:"documents,omitempty"`
	DocumentsUnknown    bool                  `json:"-"`
}

// ArtifactReviewEventPayload is the payload of artifact.approved and
// artifact.changes_requested: the review pinned to its version, and the approval
// ask it answered (nil when given from the document header with no request open at
// that version). CarriesVersion is the review's own (ArtifactReview.CarriesVersion),
// beside its Kind; a payload a release before it wrote holds no such key.
type ArtifactReviewEventPayload struct {
	ArtifactID          string     `json:"artifact_id"`
	Name                string     `json:"name"`
	Version             int        `json:"version"`
	Kind                string     `json:"kind"`
	CarriesVersion      *int       `json:"carries_version"`
	Actor               Actor      `json:"actor"`
	ParentIssueKey      *string    `json:"parent_issue_key,omitempty"`
	Reason              *string    `json:"reason"`
	AskID               *string    `json:"ask_id"`
	ContentSHA256       ReviewHash `json:"content_sha256,omitzero"`
	ContentSHA256Source ReviewHash `json:"content_sha256_source,omitzero"`
}

// ReviewHash is a content hash member of a review's event. Where the reviewed version has no stored
// text, the event that the write publishes leaves the member out (IsZero, read by `omitzero`), and
// the event's stored row holds null. Value is nil in both, and Recorded tells them apart.
type ReviewHash struct {
	Recorded bool
	Value    *string
}

// ReviewHashOf is the member that holds value, or the absent member for nil.
func ReviewHashOf(value *string) ReviewHash {
	return ReviewHash{Recorded: value != nil, Value: value}
}

// IsZero reports that the event holds no such member.
func (h ReviewHash) IsZero() bool { return !h.Recorded }

// MarshalJSON writes the member's value, or null for a recorded member with none.
func (h ReviewHash) MarshalJSON() ([]byte, error) { return json.Marshal(h.Value) }

// UnmarshalJSON reads a member that the event holds, null included.
func (h *ReviewHash) UnmarshalJSON(raw []byte) error {
	var value *string
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}
	*h = ReviewHash{Recorded: true, Value: value}
	return nil
}

// DocumentRetiredEventPayload is the payload of document.retired: the document, the role it
// played until its retirement cleared it ("" for none), why it was retired, the approval the
// retirement superseded, nil where the document held none standing, and the retirement's version
// mark, the document's newest version number when it was retired (artifact_retirements'
// versions_through), which a read at a past cut takes from the latest retirement at the cut.
type DocumentRetiredEventPayload struct {
	ArtifactID         string              `json:"artifact_id"`
	RefKey             string              `json:"ref_key"`
	Name               string              `json:"name"`
	Role               string              `json:"role,omitempty"`
	Reason             string              `json:"reason"`
	SupersededApproval *SupersededApproval `json:"superseded_approval"`
	VersionsThrough    int64               `json:"versions_through"`
}

// SupersededApproval is an approval a write ended rather than carried: its review, the
// version holding it, the version it carries (null for any approval that is no carry,
// including a plan review), who gave it and its kind (docs' ReviewKindPerson or
// ReviewKindPlanReview).
type SupersededApproval struct {
	ReviewID        string `json:"review_id"`
	ApprovedVersion int    `json:"approved_version"`
	CarriesVersion  *int   `json:"carries_version"`
	ApprovedBy      Actor  `json:"approved_by"`
	Kind            string `json:"kind"`
}

// CheckBranch names an exact head ref, in any repository or in one lowercased owner/name.
type CheckBranch struct {
	Repo string
	Ref  string
}

// ArtifactHumanEditedEventPayload is the payload of artifact.human_edited, which Dispatch appends
// once a document has been quiet for a while after a person's settled browser edit: the versions
// the quiet window spans (FromVersion is the one before the window's first person's version,
// ToVersion the window's last person's version), the people who wrote them, and the unified diff
// of the two versions' stored markdown, cut at its last line end within 4,096 bytes, with
// DiffTruncated saying it was cut.
type ArtifactHumanEditedEventPayload struct {
	ArtifactID    string   `json:"artifact_id"`
	Name          string   `json:"name"`
	FromVersion   int      `json:"from_version"`
	ToVersion     int      `json:"to_version"`
	Editors       []string `json:"editors"`
	Diff          string   `json:"diff"`
	DiffTruncated bool     `json:"diff_truncated"`
}

// TextAsk is one entry of the asks member the text routes answer (GET
// /api/v1/artifacts/{id}/text and its issue and project slug variants): an ask block of the
// markdown they serve, in document order, with its answer as the ask's node holds it - its
// answer_state, answered_by, answered_at, selected and answer tuples, read as the Decisions read's
// entries read them - and the asks row saying only which ask indexes the block. A person's answer
// is held once, on the ask's node, so that markdown holds none of it; each field carries the name
// and the value the server-owned attribute of the block carried in the release before. State is
// the block's ask's state, open where its node holds none; for a copy of an ask of another
// document of the same owner, the source's, with CopiedFrom the source's id and
// CopiedFromDocument its document's dispatch:// address; for a block of a closed issue's document
// that no settlement has indexed, resolved; and absent for any other block no ask indexes yet, a
// question nobody has opened, which the text routes showed with no state before they took the
// attributes off. AnsweredBy (the answerer's login as the node's person holds it), AnsweredAt (RFC
// 3339), Selected (empty where no option was chosen) and Answer (absent where the answer has no
// words) are present on an answered ask alone.
type TextAsk struct {
	BlockID            string    `json:"block_id"`
	State              string    `json:"state,omitempty" closedset:"ask_state,v1"`
	AnsweredBy         string    `json:"answered_by,omitempty"`
	AnsweredAt         string    `json:"answered_at,omitempty"`
	Selected           *[]string `json:"selected,omitempty"`
	Answer             *string   `json:"answer,omitempty"`
	CopiedFrom         string    `json:"copied_from,omitempty"`
	CopiedFromDocument string    `json:"copied_from_document,omitempty"`
}

// BlockTable is a table block's rows in child order, the header row first, as GET
// /api/v1/artifacts/{id}/blocks, and /api/v2's document reads under include=blocks, list them
// under the table: each row and cell placed as GET /api/v1/artifacts/{id}/blocks/{block_id} and
// GET /api/v2/artifacts/{id}/blocks/{block_id} place it, from the same live tree.
type BlockTable struct {
	Rows []BlockTableRow `json:"rows"`
}

// BlockTableRow is one row of a table: its block id ("" for a row the live document has not
// stamped yet), its index among the table's rows (0 the header row, the index delete_row takes)
// and its cells in child order.
type BlockTableRow struct {
	ID    string           `json:"id"`
	Index int              `json:"index"`
	Cells []BlockTableCell `json:"cells"`
}

// BlockTableCell is one cell of a table row: its block id ("" for a cell the live document has not
// stamped yet), its row index, its column (its index in its row, the index delete_column takes, so
// a cell spanning columns counts once), the opening words of the header cell drawn above it ("" where
// none is) and its own opening words.
type BlockTableCell struct {
	ID     string `json:"id"`
	Row    int    `json:"row"`
	Column int    `json:"column"`
	Header string `json:"header"`
	Text   string `json:"text"`
}

// BlockReferences counts rows whose inline anchor is pinned to a document block;
// table blocks include anchors pinned to descendant cells.
type BlockReferences struct {
	Comments int `json:"comments"`
	Asks     int `json:"asks"`
}

// BlockPath is where a block stands in its document: GET /api/v1/artifacts/{id}/blocks/{block_id}'s
// and GET /api/v2/artifacts/{id}/blocks/{block_id}'s answer, and the anchor_block a comment's or
// ask's single read carries for its anchor's block. Derived from the live document at read time;
// nothing stores it.
type BlockPath struct {
	ID    string           `json:"id"`
	Type  string           `json:"type"`
	Path  []BlockPathEntry `json:"path"`
	Table *TablePosition   `json:"table,omitempty"`
}

// BlockPathEntry is one node on a block's path from the document's top-level block down to the
// block: its type, block id ("" for a node the live document has not stamped yet) and index
// among its parent's children.
type BlockPathEntry struct {
	Type  string `json:"type"`
	ID    string `json:"id"`
	Index int    `json:"index"`
}

// TablePosition places a block in the table holding it. Row is the row's index (0 the header row)
// and Column the cell's index in its row, the indexes delete_row and delete_column take; Row is
// nil for the table block, Column and Header for the table and a row block. Header is the text of
// the header cell drawn above the cell's column once colspans and rowspans take their places, ""
// where no header cell covers it. Cells is each cell of the row as its opening words; nil for the
// table block.
type TablePosition struct {
	ID     string   `json:"id"`
	Row    *int     `json:"row"`
	Column *int     `json:"column"`
	Header *string  `json:"header"`
	Cells  []string `json:"cells"`
}

// AnchorPosition is where a comment's or an ask's anchor's block stands in the live document. Set
// by the single-record reads (GET /api/v1/comments/{id}, GET /api/v1/asks/{id}, GET
// /api/v2/comments/{id}, GET /api/v2/asks/{id}) and by the ask an /api/v2 write of one answers
// (docs.PositionOf), never by lists or events.
type AnchorPosition struct {
	AnchorBlock      *BlockPath `json:"anchor_block,omitempty"`
	AnchorBlockError string     `json:"anchor_block_error,omitempty"`
}

// FileVersionToken is the token of a file's or an image's version whose bytes have the SHA-256
// sha (hex), written as a document token is. It is the one place the token is made, for the
// reads that state it and the upload that checks it, so what `dispatch doc-read` prints is what
// the upload compares.
func FileVersionToken(sha string) string {
	return "sha256:" + sha
}

// KeptVersionCount is the count of the versions of the artifact a query reads from `artifacts`
// under that name, with no alias, as docs.ArtifactColumns names the table too, as the artifact
// keeps it (its row of artifact_version_counts, which triggers on artifact_versions keep), and
// counted only where the artifact has no row there: one whose versions were all written before
// the triggers and that the release's fill (store.FillVersionCounts) has not reached, or one with no
// version written since its creation. Postgres reads the count's subquery only for such an
// artifact, so a kept count reads no version. At a cut the table answers no row (asof's
// noRowAtAnyCut), so the count is of the versions made at or before the cut. It is never the
// newest version's number: an import that keeps the numbers its events name can skip one.
const KeptVersionCount = `coalesce((select kept.version_count from artifact_version_counts kept where kept.artifact_id = artifacts.id), (select count(*) from artifact_versions counted where counted.artifact_id = artifacts.id))`

// AskApprovalApproved is the approval a request follows: the version holding it, the
// version it carries (null for any approval that is no carry, including a plan review),
// when (RFC 3339 UTC, the review's created_at) and who.
type AskApprovalApproved struct {
	Version        int    `json:"version"`
	CarriesVersion *int   `json:"carries_version"`
	At             string `json:"at"`
	By             Actor  `json:"by"`
}

// BlockRepairedEventPayload records one server-owned typed-block repair in a version.
type BlockRepairedEventPayload struct {
	BlockID     string `json:"block_id"`
	Version     int    `json:"version"`
	DisturbedBy Actor  `json:"disturbed_by"`
}

// BlockInvalidEventPayload records a block that browser editing left breaking a rule: an ask block
// settlement cannot read, which it marks `invalid`, or, with BlockType "check", a check block whose
// ci_check breaks one of the four rules, which it deletes. Reason is the ask's reason or the rule.
// BlockType is absent for an ask.
type BlockInvalidEventPayload struct {
	BlockID     string `json:"block_id"`
	Version     int    `json:"version"`
	Reason      string `json:"reason"`
	DisturbedBy Actor  `json:"disturbed_by"`
	BlockType   string `json:"block_type,omitempty"`
}

// MyReviewDocument identifies the document a direct review was given on.
type MyReviewDocument struct {
	ID      string `json:"id"`
	Project string `json:"project"`
	Slug    string `json:"slug"`
	Name    string `json:"name"`
}

// EditPrecondition asks Dispatch to apply document operations only against the
// document or blocks the caller read, and only at the count of deletes it read them at.
type EditPrecondition struct {
	Document    string                  `json:"document,omitempty"`
	Blocks      []EditBlockPrecondition `json:"blocks,omitempty"`
	DeleteCount *int64                  `json:"-"`
	Removal     RemovalRule             `json:"-"`
}

// RemovalRule says whether an edit without a token may remove text that it does not quote.
type RemovalRule int

const (
	// RemovalNeedsNoToken applies such an edit.
	RemovalNeedsNoToken RemovalRule = iota
	// RemovalNeedsToken refuses it, since its caller may not have read that text.
	RemovalNeedsToken
)

// WithRemoval returns p with its edit held to rule: p itself, which may be nil, under
// RemovalNeedsNoToken, and else a copy.
func (p *EditPrecondition) WithRemoval(rule RemovalRule) *EditPrecondition {
	if rule == RemovalNeedsNoToken {
		return p
	}
	var held EditPrecondition
	if p != nil {
		held = *p
	}
	held.Removal = rule
	return &held
}

// ChecksContent reports whether p holds a write to the content its caller read: a document token
// or block tokens. A precondition that names only DeleteCount or RemovalNeedsToken does not, nor
// does nil. One that names nothing at all does, so the write refuses it for naming neither token.
func (p *EditPrecondition) ChecksContent() bool {
	return p != nil && (p.Document != "" || len(p.Blocks) > 0 || p.DeleteCount == nil && p.Removal == RemovalNeedsNoToken)
}

// RefusesUnquotedRemoval reports whether p refuses an operation that removes text it does not quote,
// since the edit names no content that its caller read.
func (p *EditPrecondition) RefusesUnquotedRemoval() bool {
	return p != nil && p.Removal == RemovalNeedsToken && !p.ChecksContent()
}

// EditBlockPrecondition identifies one stable block and its canonical-content token.
type EditBlockPrecondition struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

// EditPreconditionMismatch names a stale document or block and its current token.
// Current is nil when the expected block no longer exists.
type EditPreconditionMismatch struct {
	Scope    string  `json:"scope"`
	BlockID  string  `json:"block_id,omitempty"`
	Expected string  `json:"expected"`
	Current  *string `json:"current"`
}

// EditOp is one agent document editing operation.
type EditOp struct {
	Op         string          `json:"op" required:"true"`
	Find       string          `json:"find,omitempty"`
	With       string          `json:"with,omitempty"`
	Occurrence *int            `json:"occurrence,omitempty"`
	Markdown   string          `json:"markdown,omitempty"`
	After      string          `json:"after,omitempty"`
	Before     string          `json:"before,omitempty"`
	Block      string          `json:"block,omitempty"`
	Index      json.RawMessage `json:"index,omitempty"`
	Type       string          `json:"type,omitempty"`
	Attributes EditAttributes  `json:"attributes,omitempty"`
	Into       string          `json:"into,omitempty"`
}

// EditAttributes are the attributes that an operation gives a block, each as the caller's own JSON.
// Each decodes to a Go value: a body that holds one that does not, such as the number 1e999, is
// refused whichever operation carries it, since most operations never read their attributes.
type EditAttributes map[string]json.RawMessage

// UnmarshalJSONFrom takes the whole body's decoder, since the refusal names a value by its path in
// that body and UnmarshalJSON is given only the attributes.
func (attributes *EditAttributes) UnmarshalJSONFrom(decoder *jsontext.Decoder) error {
	at := decoder.StackPointer()
	raw, err := decoder.ReadValue()
	if err != nil {
		return err
	}
	options := jsonv2.JoinOptions(decoder.Options(), json.ReportErrorsWithLegacySemantics(false))
	for _, into := range []any{(*map[string]json.RawMessage)(attributes), new(any)} {
		if err := jsonv2.Unmarshal(raw, into, options); err != nil {
			if fault, ok := errors.AsType[*jsonv2.SemanticError](err); ok {
				fault.JSONPointer = at + fault.JSONPointer
			}
			return err
		}
	}
	return nil
}
