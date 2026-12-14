package docs

import (
	"context"
	"crypto/sha256"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Entry is how a document version's Markdown entered the store, as its producer row records it
// (artifact_version_producer_profiles.entry, whose check admits exactly Entries).
type Entry string

const (
	// EntryNative is a document operation's own rendering of the tree it holds: an edit's
	// snapshot, a named version.
	EntryNative Entry = "native"
	// EntryUpload is a person's whole text, written through Ledger.QueueVersion: an upload, a new
	// document's text and a new issue's spec. The upload's parse dropped a leading byte order mark.
	EntryUpload Entry = "upload"
	// EntryRebuild is a rebuild's rendering of the tree it seeded (RebuildDocument).
	EntryRebuild Entry = "rebuild"
	// EntrySettlement is a settlement's rendering of the tree it settled (settlement.commitVersion,
	// SettleVersion).
	EntrySettlement Entry = "settlement"
	// EntryDecisionRestore is the decisions step's restore's rendering of the tree it wrote
	// (issueRestore.writeVersion).
	EntryDecisionRestore Entry = "decision_restore"
)

// Entries are every Entry a producer row may record.
var Entries = []Entry{EntryNative, EntryUpload, EntryRebuild, EntrySettlement, EntryDecisionRestore}

// RenderingWitness is a version-bound comparison witness: Renderer, the revision that produced the
// stored version (its ProducerProfile's Renderer), rendered the tree it held, and ComparedRenderer,
// the revision of another output profile, renders the same tree as Length bytes whose SHA-256 is
// SHA256 - of the exact bytes, not of a rendering with its trailing line feeds normalized. It
// holds only while the version's bytes are the ones its producer row digested.
type RenderingWitness struct {
	Renderer         int
	ComparedRenderer int
	Length           int
	SHA256           [32]byte
}

// ProducerProfile is what produced a document version's Markdown, which the version's writer
// holds and stores beside the version, in the statement that inserts it (versionInsert): the
// renderer revision that rendered the tree, how the Markdown entered the store, the SHA-256 of
// the Markdown the version stores, and a comparison witness where the writer made one (nil
// otherwise; no writer of this release makes one). The zero ProducerProfile is no producer: a
// version written with it has no producer row and reads by its own columns.
type ProducerProfile struct {
	Renderer       int
	Entry          Entry
	MarkdownSHA256 [32]byte
	Witness        *RenderingWitness
}

// recorded reports whether p names a producer, which a version written with it stores a row of.
// No renderer revision is 0, which is why it marks none.
func (p ProducerProfile) recorded() bool {
	return p.Renderer != 0
}

// producerOf is the producer of a version whose Markdown entered the store by entry, rendered
// from the tree stamp was taken of (renderStampOf, Ledger.RenderStampOf): the renderer stamp
// names. A stamp that names none, a write holding no tree it rendered, has no producer.
func producerOf(stamp RenderStamp, entry Entry) ProducerProfile {
	if stamp.Renderer == nil {
		return ProducerProfile{}
	}
	return ProducerProfile{Renderer: *stamp.Renderer, Entry: entry}
}

// StoredVersion is one artifact_versions row as a reader of its Markdown weighs it, with its
// producer row: the columns that say what the row stores - Markdown (nil for none; the empty
// string is Markdown), the file bytes it holds inline (Content) and the digest of a file's bytes
// (SHA256), which a file version holds where the file store holds the bytes - the renderer_version
// its writer stamped (nil for none), and its producer row (nil for none).
type StoredVersion struct {
	ArtifactID string
	Version    int
	Markdown   *string
	Content    []byte
	SHA256     *string
	Renderer   *int
	Producer   *ProducerProfile
}

// ReadStoredVersion reads version of artifactID through q: the version row and its producer row,
// in one statement, so the two are of one snapshot. A version that does not exist is an error
// wrapping pgx.ErrNoRows. A producer row whose digest is not 32 bytes long digests no bytes, and
// reads as no producer row.
func ReadStoredVersion(ctx context.Context, q store.Queryer, artifactID string, version int) (StoredVersion, error) {
	stored := StoredVersion{ArtifactID: artifactID, Version: version}
	var columns producerColumns
	if err := q.QueryRow(ctx, `
		select v.markdown, v.content, v.sha256, v.renderer_version, `+producerColumnList+`
		from artifact_versions v `+producerJoin+`
		where v.artifact_id = $1 and v.number = $2
	`, artifactID, version).Scan(append([]any{&stored.Markdown, &stored.Content, &stored.SHA256, &stored.Renderer}, columns.targets()...)...); err != nil {
		return StoredVersion{}, fmt.Errorf("read version %d of document %s: %w", version, artifactID, err)
	}
	stored.Producer = columns.profile()
	return stored, nil
}

// producerJoin joins the version row v names to its producer row, p, which a version may lack.
const producerJoin = `left join artifact_version_producer_profiles p on p.artifact_id = v.artifact_id and p.version = v.number`

// producerColumnList are the producer row's columns, as producerJoin names them, in the order
// producerColumns.targets scans them.
const producerColumnList = `p.renderer, p.entry, p.markdown_sha256, p.witness_renderer, p.witness_length, p.witness_sha256`

// producerColumns is a producer row as producerColumnList reads it, every column null where the
// version has no row.
type producerColumns struct {
	renderer        *int
	entry           *string
	markdownSHA256  []byte
	witnessRenderer *int
	witnessLength   *int
	witnessSHA256   []byte
}

func (c *producerColumns) targets() []any {
	return []any{&c.renderer, &c.entry, &c.markdownSHA256, &c.witnessRenderer, &c.witnessLength, &c.witnessSHA256}
}

// profile is the producer c reads, nil where it reads none. Its witness is the row's where all
// three of its columns hold one, and holds the producer's renderer, which the row stores once.
func (c producerColumns) profile() *ProducerProfile {
	if c.renderer == nil || c.entry == nil || len(c.markdownSHA256) != sha256.Size {
		return nil
	}
	profile := &ProducerProfile{Renderer: *c.renderer, Entry: Entry(*c.entry), MarkdownSHA256: [sha256.Size]byte(c.markdownSHA256)}
	if c.witnessRenderer != nil && c.witnessLength != nil && len(c.witnessSHA256) == sha256.Size {
		profile.Witness = &RenderingWitness{Renderer: profile.Renderer, ComparedRenderer: *c.witnessRenderer, Length: *c.witnessLength, SHA256: [sha256.Size]byte(c.witnessSHA256)}
	}
	return profile
}

// StoredProducerProfile is how a reader of v reads a U+FEFF its Markdown starts with
// (pmdoc.StoredMarkMode), from v's own columns: Markdown where v.Markdown is not nil, its
// renderer_version, and its producer row, valid only where its digest is the SHA-256 of the
// bytes v stores. An upload's producer is an upload's to the rule; every other entry this build
// knows stores the writer's own rendering of a tree, which the rule reads as native, and an entry
// it does not know reads as an upload, which keeps no mark.
func StoredProducerProfile(v StoredVersion) pmdoc.LeadingMarkMode {
	stamp := pmdoc.StoredStamp{IsMarkdown: v.Markdown != nil, Renderer: v.Renderer}
	if v.Producer != nil && v.Markdown != nil {
		stamp.Producer = &pmdoc.ProducerStamp{
			Renderer:      v.Producer.Renderer,
			Entry:         entryMode(v.Producer.Entry),
			DigestMatches: sha256.Sum256([]byte(*v.Markdown)) == v.Producer.MarkdownSHA256,
		}
	}
	return pmdoc.StoredMarkMode(stamp)
}

// entryMode is the pmdoc.EntryMode of entry.
func entryMode(entry Entry) pmdoc.EntryMode {
	switch entry {
	case EntryNative, EntryRebuild, EntrySettlement, EntryDecisionRestore:
		return pmdoc.EntryNative
	}
	return pmdoc.EntryUpload
}
