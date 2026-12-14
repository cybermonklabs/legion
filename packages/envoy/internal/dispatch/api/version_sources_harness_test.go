package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// versionSourceRow is a version's row and its source row of artifact_version_sources as SQL reads
// them, before any source accessor of the store or the document service reads either.
type versionSourceRow struct {
	number         int
	markdown       *string
	documentToken  *string
	held           bool
	markdownSHA256 []byte
	codecRevision  int
	sourceBytes    []byte
	contentDigest  []byte
	revisionP      int
	revisionS      int
	basis          string
	recordingBuild string
	uploadBytes    []byte
	evidence       *string
}

// readVersionSourceRow reads version number of artifactID and its source row by SQL. held is false
// where the version has no source row.
func readVersionSourceRow(t *testing.T, database *store.Store, artifactID string, number int) versionSourceRow {
	t.Helper()
	row := versionSourceRow{number: number}
	if err := database.Pool.QueryRow(context.Background(), `
		select v.markdown, v.document_token, s.artifact_id is not null, s.markdown_sha256, coalesce(s.codec_revision, 0),
			s.source_bytes, s.content_digest, coalesce(s.content_revision_p, 0), coalesce(s.content_revision_s, 0),
			coalesce(s.basis, ''), coalesce(s.recording_build, ''), s.original_upload_bytes, s.qualification_evidence::text
		from artifact_versions v
		left join artifact_version_sources s on s.artifact_id = v.artifact_id and s.version_number = v.number
		where v.artifact_id = $1 and v.number = $2
	`, artifactID, number).Scan(&row.markdown, &row.documentToken, &row.held, &row.markdownSHA256, &row.codecRevision,
		&row.sourceBytes, &row.contentDigest, &row.revisionP, &row.revisionS, &row.basis, &row.recordingBuild,
		&row.uploadBytes, &row.evidence); err != nil {
		t.Fatalf("read version %d of %s and its source: %v", number, artifactID, err)
	}
	return row
}

// decodedSource is the tree row's source bytes decode to, failing the test where the row holds no
// source or bytes the codec does not read.
func (row versionSourceRow) decodedSource(t *testing.T) *pmdoc.Node {
	t.Helper()
	if !row.held {
		t.Fatalf("version %d has no source", row.number)
	}
	tree, err := pmdoc.DecodeSource(row.sourceBytes)
	if err != nil {
		t.Fatalf("decode the source of version %d: %v", row.number, err)
	}
	return tree
}

// requireSourceOf requires row's source to be the written source of the tree its version's writer
// held: it decodes to tree, value for value, its Markdown hash is the stored Markdown's, its
// digest is tree's own at the first content revision, and it holds nothing a recovered source
// holds.
func (row versionSourceRow) requireSourceOf(t *testing.T, tree *pmdoc.Node) {
	t.Helper()
	requireSameTree(t, fmt.Sprintf("the source of version %d", row.number), row.decodedSource(t), tree)
	digest, err := pmdoc.ContentDigest(tree)
	if err != nil {
		t.Fatalf("digest the tree version %d's writer held: %v", row.number, err)
	}
	if !bytes.Equal(row.contentDigest, digest[:]) || row.revisionP != pmdoc.FirstContentRevision.P || row.revisionS != pmdoc.FirstContentRevision.S {
		t.Fatalf("the source of version %d holds digest %x at (%d, %d), want %x at %+v", row.number, row.contentDigest, row.revisionP, row.revisionS, digest, pmdoc.FirstContentRevision)
	}
	if row.markdown == nil {
		t.Fatalf("version %d stores no Markdown, yet holds a source", row.number)
	}
	if sum := sha256.Sum256([]byte(*row.markdown)); !bytes.Equal(row.markdownSHA256, sum[:]) {
		t.Fatalf("the source of version %d is bound to other Markdown than the %q it stores", row.number, *row.markdown)
	}
	if row.basis != string(store.SourceWritten) || row.codecRevision != pmdoc.SourceCodecRevision || row.recordingBuild == "" ||
		row.uploadBytes != nil || row.evidence != nil {
		t.Fatalf("the source of version %d is basis %q, codec %d, build %q, upload bytes %d, evidence %v; want a written source of codec %d naming its build",
			row.number, row.basis, row.codecRevision, row.recordingBuild, len(row.uploadBytes), row.evidence, pmdoc.SourceCodecRevision)
	}
}

// requireSameTree requires got to be want value for value: the two encode to the same source
// bytes, which keep every id, attribute state, value kind and float bit.
func requireSameTree(t *testing.T, what string, got, want *pmdoc.Node) {
	t.Helper()
	gotBytes, err := pmdoc.EncodeSource(got)
	if err != nil {
		t.Fatalf("encode %s: %v", what, err)
	}
	wantBytes, err := pmdoc.EncodeSource(want)
	if err != nil {
		t.Fatalf("encode the tree %s is held to: %v", what, err)
	}
	if !bytes.Equal(gotBytes, wantBytes) {
		gotJSON, _ := got.JSON()
		wantJSON, _ := want.JSON()
		t.Fatalf("%s is\n%s\nwant\n%s", what, gotJSON, wantJSON)
	}
}

// versionCursorTree is the tree artifactID's stored history holds at the update version number of
// it records as its cursor (doc_update_version): the document that version was written from.
func versionCursorTree(t *testing.T, database *store.Store, artifactID string, number int) *pmdoc.Node {
	t.Helper()
	ctx := context.Background()
	var cursor int64
	if err := database.Pool.QueryRow(ctx, `select doc_update_version from artifact_versions where artifact_id = $1 and number = $2`,
		artifactID, number).Scan(&cursor); err != nil {
		t.Fatalf("read the cursor of version %d of %s: %v", number, artifactID, err)
	}
	state, err := docs.NewPgVersioned(database).MaterializeAt(ctx, artifactID, persistence.Version(cursor))
	if err != nil {
		t.Fatalf("materialize %s at update %d: %v", artifactID, cursor, err)
	}
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
		t.Fatalf("decode %s at update %d: %v", artifactID, cursor, err)
	}
	tree, err := pmdoc.Read(doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read %s at update %d: %v", artifactID, cursor, err)
	}
	return tree
}

// peerTree is the tree a browser peer holds now.
func peerTree(t *testing.T, peer *syncedPeer) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.Read(peer.doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read the browser peer's document: %v", err)
	}
	return tree
}

// writeBrowserBlocks has a browser peer connected to artifactID's room replace the document's
// blocks with blocks, which may be a shape no route writes from Markdown, and returns once the
// room holds them. The peer stays connected for the rest of the test.
func writeBrowserBlocks(t *testing.T, documentService *docs.Service, artifactID string, blocks ...*pmdoc.Node) *syncedPeer {
	t.Helper()
	peer := connectBrowserPeer(t, documentService, artifactID)
	testcleanup.Add(t, peer.close)
	peer.edit(t, func(tree *pmdoc.Node) error {
		tree.Children = blocks
		return nil
	})
	peer.barrier(t)
	return peer
}

// latestVersionOf is the number of artifactID's latest version, 0 for none.
func latestVersionOf(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var number int
	if err := database.Pool.QueryRow(context.Background(),
		`select coalesce(max(number), 0) from artifact_versions where artifact_id = $1`, artifactID).Scan(&number); err != nil {
		t.Fatalf("read the latest version of %s: %v", artifactID, err)
	}
	return number
}
