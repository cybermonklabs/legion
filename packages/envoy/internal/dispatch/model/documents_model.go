package model

import (
	"encoding/json"
)

// browserCredential is a person's own cookie: it holds every scope and names no agent that acted
// for them. Every browser caller shares this one value, on the dashboard's hottest path, so nothing
// writes it or appends to its Scopes.
var browserCredential = &Credential{Scopes: Scopes}

// BrowserActor is the caller a person's signed-in browser is: the person, with the cookie's
// credential, so access.Resolve, which reads the credential, reads it as the browser it is. A later
// slice builds the caller of every reader of a cookie here: api's optionalActor, the GitHub proxy
// and the document socket.
func BrowserActor(login string) Actor {
	return Actor{Kind: "user", ID: login, Credential: browserCredential}
}

// ArtifactRoleVerification and ArtifactRolePlan are the parts Artifact.Role names that this build
// writes. A document that plays none of them holds "".
const (
	ArtifactRoleVerification = "verification"
	ArtifactRolePlan         = "plan"
)

// ArtifactRoles are the non-empty document roles this build writes.
var ArtifactRoles = []string{ArtifactRoleVerification, ArtifactRolePlan}

// RoleDocumentSlugs pairs each role a document plays (Artifact.Role) with the slug that names it:
// the one place the two spellings are written. Everything that asks what part a document plays is
// built from it — api's documentRole, which writes the role on a new row, the SQL predicates that
// hold a row to a role (documentRolePredicate), documentPlays, which asks the same of a row already
// read, and documentRoleOf, which names the part one row plays. Read it, never write it.
var RoleDocumentSlugs = map[string]string{
	ArtifactRoleVerification: "verification-md",
	ArtifactRolePlan:         "plan-md",
}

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
	State               string  `json:"state"`
	LatestVersion       int     `json:"latest_version"`
	Version             *int    `json:"version,omitempty"`
	By                  *Actor  `json:"by,omitempty"`
	At                  *string `json:"at,omitempty"`
	Seq                 *int64  `json:"seq,omitempty"`
	Reason              *string `json:"reason,omitempty"`
	AskID               *string `json:"ask_id,omitempty"`
	ContentSHA256       *string `json:"content_sha256,omitempty"`
	ContentSHA256Source *string `json:"content_sha256_source,omitempty"`
	RequestedBy         *Actor  `json:"requested_by,omitempty"`
	WaitingOn           string  `json:"waiting_on,omitempty"`
	// Kind is the latest review's Kind, so a reader can say an approval is a plan review's
	// rather than a person's; empty while no review stands.
	Kind string `json:"kind,omitempty"`
	// CarriesVersion is the latest review's CarriesVersion, nil where that review is no carry
	// or no review stands. The key is on every approval, null included, as on every review.
	CarriesVersion *int `json:"carries_version"`
	// Documents names every document the open request covers when it covers more than this
	// one, each at the version the request names, this document included; empty otherwise. It
	// is the request's own list (AskApprovalDocument), carried to the reader of a document
	// rather than copied into a shape of its own.
	Documents []AskApprovalDocument `json:"documents,omitempty"`
	// DocumentsUnknown is set by a read of the approval at a past time, where the open request
	// was written before requests held their documents: a migration filled them with no event,
	// so no record at that time gives them, and the read leaves Documents out and names it
	// absent. It is never sent.
	DocumentsUnknown bool `json:"-"`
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
// (api.completeWrittenAskV2), never by lists or events.
type AnchorPosition struct {
	// AnchorBlock is nil when there is no anchor, the anchor names no block, the block has left
	// the document, or the document could not be read, which AnchorBlockError then names.
	AnchorBlock *BlockPath `json:"anchor_block,omitempty"`
	// AnchorBlockError is why AnchorBlock is absent when the document could not be read: the code
	// the API answers that error with elsewhere (DOC_SERVICE_UNAVAILABLE, DOC_SCHEMA,
	// DOC_NEWER_CONTENT, DOCUMENT_UNLOADABLE, INTERNAL); empty otherwise.
	AnchorBlockError string `json:"anchor_block_error,omitempty"`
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

// Handoff is one phase handoff with its body: Body is the exact text the session sent, one JSON
// object, stored as text so a read answers the bytes written.
type Handoff struct {
	HandoffSummary
	Body string `json:"body"`
}

// EditPrecondition asks Dispatch to apply document operations only against the
// document or blocks the caller read.
type EditPrecondition struct {
	Document string                  `json:"document,omitempty"`
	Blocks   []EditBlockPrecondition `json:"blocks,omitempty"`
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
	// Op is required: an operation naming no op is refused (400 INVALID_OP, the default arm of
	// the switch docs.applyOperation ends on), as every request body's field the OpenAPI
	// emitter requires is (api/openapi.go).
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
	Attributes map[string]any  `json:"attributes,omitempty"`
	// Into is an insert's third anchor, `block:<id>`: the markdown goes inside that block, after
	// its last child, read as that block's content (docs.insertInto), where After and Before put
	// it beside one. An insert names exactly one of the three.
	Into string `json:"into,omitempty"`
}
