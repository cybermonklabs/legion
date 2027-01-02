package model

import (
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
)

// Artifact is an issue-attached document or binary blob, an unlinked project document, or a
// file an agent's conversation owns (SessionID set; IssueKey nil and Project empty, its RefKey
// `agent/<session id>/<slug>`).
type Artifact struct {
	ID        string            `json:"id"`
	IssueKey  *string           `json:"issue_key"`
	Project   string            `json:"project"`
	SessionID *string           `json:"session_id"`
	RefKey    string            `json:"ref_key"`
	Slug      string            `json:"slug"`
	Name      string            `json:"name"`
	Kind      string            `json:"kind"`
	Primary   bool              `json:"primary"`
	Role      string            `json:"role,omitempty"`
	CreatedBy Actor             `json:"created_by"`
	CreatedAt time.Time         `json:"created_at"`
	DeletedAt *time.Time        `json:"deleted_at,omitempty"`
	DeletedBy *Actor            `json:"deleted_by,omitempty"`
	Retired   bool              `json:"-"`
	Versions  []Version         `json:"versions"`
	Approval  *ArtifactApproval `json:"approval,omitempty"`
}

// ArtifactSlug is the slug Dispatch gives an artifact named name, the word its reference key and
// every `dispatch://.../artifact/<slug>` reference to it name: the name lower-cased, each run of
// other characters one dash, no dash at either end, and "artifact" for a name that leaves nothing.
// An upload's slug (api's NextArtifactSlug) and a priority's id taken from its title
// (priorityIDFromTitle) are spelled by it.
func ArtifactSlug(name string) string {
	var slug strings.Builder
	previousDash := false
	for _, r := range strings.ToLower(name) {
		if ('a' <= r && r <= 'z') || ('0' <= r && r <= '9') {
			slug.WriteRune(r)
			previousDash = false
			continue
		}
		if slug.Len() > 0 && !previousDash {
			slug.WriteByte('-')
			previousDash = true
		}
	}
	result := strings.Trim(slug.String(), "-")
	if result == "" {
		return "artifact"
	}
	return result
}

// RoleDocumentSlugs pairs each role a document plays (Artifact.Role) with the slug that names it:
// the one place the two spellings are written. Everything that asks what part a document plays is
// built from it — api's DocumentRole, which writes the role on a new row, the SQL predicates that
// hold a row to a role (inboxsql.DocumentRolePredicate), DocumentPlays, which asks the same of a
// row already read, and DocumentRoleOf, which names the part one row plays. Read it, never write it.
var RoleDocumentSlugs = map[string]string{
	ArtifactRoleVerification: "verification-md",
	ArtifactRolePlan:         "plan-md",
}

// ArtifactReview approves or requests changes to one version of a document. EventSeq is the
// sequence of the artifact.* event the review appended on its document's owner, nil
// for a review recorded before Dispatch kept it; the approval read returns it as
// ArtifactApproval.Seq, and the review list does not carry it. SpecDigest is the spec digest of
// the issue that an approval of its spec document was given for, nil where the approval named
// none; the review list does not carry it either.
type ArtifactReview struct {
	ID                  string    `json:"id"`
	ArtifactID          string    `json:"artifact_id"`
	Version             int       `json:"version"`
	State               string    `json:"state"`
	Kind                string    `json:"kind"`
	CarriesVersion      *int      `json:"carries_version"`
	Actor               Actor     `json:"actor"`
	ParentIssueKey      *string   `json:"parent_issue_key,omitempty"`
	Reason              *string   `json:"reason"`
	AskID               *string   `json:"ask_id"`
	CreatedAt           time.Time `json:"created_at"`
	ContentSHA256       *string   `json:"content_sha256"`
	ContentSHA256Source *string   `json:"content_sha256_source"`
	EventSeq            *int64    `json:"-"`
	SpecDigest          *string   `json:"-"`
}

// ReferencesPublishedEventPayload records a late index's publication position separately from
// the event that recorded its document version. It has no event owner and never notifies.
// The pass that completes an index that a write left appends one even where it publishes no link.
type ReferencesPublishedEventPayload struct {
	ArtifactID     string `json:"artifact_id"`
	Version        int    `json:"version"`
	VersionEventID *int64 `json:"version_event_id"`
}

// DocumentRetiredEventType is the event docs.RetireDocument appends once per retirement, for the
// document it retires, on the document's owner.
const DocumentRetiredEventType = "document.retired"

// ArtifactBlock is an addressable document block and its byte range in canonical markdown. Table
// lists a table block's rows and cells; nil for every other block. Attributes is a typed block's
// attributes in the order its type declares them, which is the order its opening line writes
// them; a block of no declared type carries none. Embedding is where meaning search stands on
// the block (BlockEmbedded, BlockEmbeddingPending, BlockNotEmbedded), which the blocks route
// sets and nothing that only indexes blocks does.
type ArtifactBlock struct {
	ID            string                          `json:"id"`
	BlockID       string                          `json:"block_id,omitempty"`
	Type          string                          `json:"type"`
	From          int                             `json:"from"`
	To            int                             `json:"to"`
	Token         string                          `json:"token"`
	References    BlockReferences                 `json:"references"`
	Attributes    []blockwire.BlockAttributeValue `json:"attributes,omitempty"`
	Table         *BlockTable                     `json:"table,omitempty"`
	Embedding     string                          `json:"embedding,omitempty"`
	DescendantIDs []string                        `json:"-"`
}

// Version is an immutable artifact version.
type Version struct {
	Number    int       `json:"number"`
	Named     bool      `json:"named"`
	Summary   *string   `json:"summary"`
	Authors   []Actor   `json:"authors"`
	CreatedAt time.Time `json:"created_at"`
	Size      *int      `json:"size,omitempty"`
	MIME      *string   `json:"mime,omitempty"`
	SHA256    *string   `json:"sha256,omitempty"`
	Token     *string   `json:"token,omitempty"`
}

// StateFileTokens sets each version's Token from its SHA256 where kind, the artifact's, is a
// file or an image, for versions read from their rows. A document's versions get none whatever
// their rows hold: a document's token is its live tree's, and a hash its row held would be no
// token an upload of it takes. A file's version stored with no hash gets none either, so an
// upload naming a token for it is refused.
func StateFileTokens(kind string, versions []Version) {
	if kind != "file" && kind != "image" {
		return
	}
	for index := range versions {
		if sha := versions[index].SHA256; sha != nil {
			token := FileVersionToken(*sha)
			versions[index].Token = &token
		}
	}
}

// DocumentRead is one person's last read version of a document: null when they have read none.
type DocumentRead struct {
	ArtifactID string     `json:"artifact_id"`
	Version    *int       `json:"version"`
	ReadAt     *time.Time `json:"read_at"`
}
