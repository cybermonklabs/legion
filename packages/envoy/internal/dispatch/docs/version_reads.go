package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func ReadStoredVersion(ctx context.Context, codec doctext.Codec, artifactID string, stored versions.Stored) (*pmdoc.Node, error) {
	tree, _, err := readVersionAndPlaces(ctx, codec, artifactID, stored)
	return tree, err
}

func readVersionAndPlaces(ctx context.Context, codec doctext.Codec, artifactID string, stored versions.Stored) (*pmdoc.Node, []pmdoc.SourceBlock, error) {
	tree, reading, err := stored.ReadWith(ctx, codec)
	if err != nil {
		return nil, nil, StoredVersionError(NoAnswer(artifactID, err))
	}
	pmdoc.EnsureBlockIDs(tree)
	return tree, reading.Source, nil
}

// StoredVersionError is why a stored version does not read back. Where a newer build wrote the version, that is
// ErrDocNewerContent.
func StoredVersionError(err error) error {
	if errors.Is(err, pmdoc.ErrUnknownElement) {
		return newerContent(err)
	}
	return err
}

var versionBlockIDNamespace = uuid.MustParse("3bd9c1cc-463e-4926-b80f-547a64560898")

func repeatableBlockIDs(namespace uuid.UUID, sum [sha256.Size]byte) func() string {
	const prefix = 2*sha256.Size + 1
	name := make([]byte, prefix, prefix+20)
	hex.Encode(name, sum[:])
	name[prefix-1] = '\n'
	n := 0
	return func() string {
		name = strconv.AppendInt(name[:prefix], int64(n), 10)
		n++
		return uuid.NewSHA1(namespace, name).String()
	}
}

func VersionRenderingBlocks(ctx context.Context, codec doctext.Codec, artifactID string, stored versions.Stored) (string, []model.ArtifactBlock, error) {
	mint := repeatableBlockIDs(versionBlockIDNamespace, sha256.Sum256([]byte(stored.Text)))
	return storedBlocks(ctx, codec, artifactID, stored, func(tree *pmdoc.Node) error {
		pmdoc.EnsureBlockIDsWith(tree, mint)
		return nil
	})
}

func VersionBlocks(ctx context.Context, codec doctext.Codec, artifactID string, stored versions.Stored) (string, []model.ArtifactBlock, error) {
	markdown, blocks, err := storedBlocks(ctx, codec, artifactID, stored, func(tree *pmdoc.Node) error {
		return pmdoc.StampVersionBlockIDs(artifactID, tree)
	})
	typed := slices.DeleteFunc(blocks, func(block model.ArtifactBlock) bool {
		return !pmdoc.IsTypedBlock(block.Type)
	})
	return markdown, typed, err
}

func storedBlocks(ctx context.Context, codec doctext.Codec, artifactID string, stored versions.Stored, stamp func(tree *pmdoc.Node) error) (string, []model.ArtifactBlock, error) {
	stored.Text = pmdoc.LineFeeds(stored.Text)
	tree, reading, err := stored.ReadWith(ctx, codec)
	if err == nil {
		err = stamp(tree)
	}
	if err != nil {
		return "", nil, documentSchemaError(NoAnswer(artifactID, err))
	}
	blocks, err := blocksInPlace(tree, stored.Text, func() ([]pmdoc.BlockOffset, error) { return pmdoc.StoredOffsets(tree, reading.Source) })
	return stored.Text, blocks, err
}

func readsAs(stored string, declared int, markdown string) bool {
	return versionHoldsInGo(versions.Stored{Text: stored, SchemaVersion: declared}, markdown)
}

func holdsRenderingUnder(_ pmdoc.Schema, stored string, stamp *int, declared int, _, rendering string) bool {
	return versionHoldsInGo(versions.Stored{Text: stored, RendererVersion: stamp, SchemaVersion: declared}, rendering)
}

func versionHoldsInGo(stored versions.Stored, markdown string) bool {
	holds, err := versionHolds(context.Background(), doctext.Go(), stored, markdown)
	return holds && err == nil
}

func versionHolds(ctx context.Context, codec doctext.Codec, stored versions.Stored, markdown string) (bool, error) {
	switch {
	case stored.Text == markdown:
		return true, nil
	case codec.Writer() == doctext.Go().Writer() && !pmdoc.MayHold(stored.RendererVersion, stored.Text, markdown):
		return false, nil
	}
	if err := stored.AdmitWith(ctx, codec); err != nil {
		return false, doctext.Unanswered(ctx, err)
	}
	writer := codec.Writer()
	return doctext.SameDocument(ctx, codec, doctext.Text{Markdown: stored.Text, Writer: stored.RendererVersion}, doctext.Text{Markdown: markdown, Writer: &writer})
}

func versionReadsBack(ctx context.Context, codec doctext.Codec, stored versions.Stored) (bool, error) {
	if err := stored.AdmitWith(ctx, codec); err != nil {
		return false, doctext.Unanswered(ctx, err)
	}
	_, reading, err := doctext.ReadStored(ctx, codec, stored.Text, nil)
	if reading.Refused != nil {
		return false, nil
	}
	return err == nil, err
}

var versionTextRead = `
		select case when $3 then ` + versions.TextOf("v") + ` else '' end,
		       v.renderer_version, coalesce(` + versions.SchemaVersionOf("v") + `, 0), ` + versions.SchemaDigestOf("v") + `
		from artifact_versions v
		where v.artifact_id = $1 and v.number = $2 and ` + versions.IsDocument("v")

func readVersionText(ctx context.Context, tx pgx.Tx, artifactID string, number int, rendering *string) (stored *string, stamp *int, declared int, digest string, err error) {
	err = tx.QueryRow(ctx, versionTextRead, artifactID, number, rendering != nil).
		Scan(&stored, &stamp, &declared, &digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, 0, "", nil
	}
	if err != nil {
		return nil, nil, 0, "", fmt.Errorf("read document version %d: %w", number, err)
	}
	return stored, stamp, declared, digest, nil
}

type latestVersionRow struct {
	model.Version
	markdown         string
	docUpdateVersion int64
	rendererVersion  *int
	schemaVersion    int
	taskRunStarts    map[string]int
}

func (v latestVersionRow) holds(rendering string) bool {
	return versionHoldsInGo(v.stored(), rendering)
}

func (v latestVersionRow) stored() versions.Stored {
	return versions.Stored{Number: v.Number, Text: v.markdown, RendererVersion: v.rendererVersion, SchemaVersion: v.schemaVersion}
}

func VersionOf(metadata versions.Metadata) (model.Version, error) {
	version := model.Version{
		Number:    metadata.Number,
		Named:     metadata.Named,
		Summary:   metadata.Summary,
		CreatedAt: metadata.CreatedAt,
		Size:      metadata.Size,
		MIME:      metadata.MIME,
		SHA256:    metadata.SHA256,
	}
	if err := json.Unmarshal(metadata.Authors, &version.Authors); err != nil {
		return model.Version{}, fmt.Errorf("decode version authors: %w", err)
	}
	return version, nil
}

func latestVersion(ctx context.Context, tx pgx.Tx, artifactID string) (latestVersionRow, error) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		if pending, queued := ledger.latest[artifactID]; queued {
			return pending, nil
		}
	}
	return newestVersionRow(ctx, tx, artifactID)
}

func newestVersionRow(ctx context.Context, q versions.Querier, artifactID string) (latestVersionRow, error) {
	metadata, stored, docUpdateVersion, err := versions.Newest(ctx, q, artifactID)
	if err != nil {
		return latestVersionRow{}, fmt.Errorf("read latest document version: %w", err)
	}
	version, err := VersionOf(metadata)
	if err != nil {
		return latestVersionRow{}, fmt.Errorf("read latest document version: %w", err)
	}
	if stored.File {
		return latestVersionRow{}, fmt.Errorf("read latest document version: version %d of %s stores a file, which holds no document text", stored.Number, artifactID)
	}
	return latestVersionRow{
		Version:          version,
		markdown:         stored.Text,
		docUpdateVersion: docUpdateVersion,
		rendererVersion:  stored.RendererVersion,
		schemaVersion:    stored.SchemaVersion,
	}, nil
}

func contentChangedSinceVersion(ctx context.Context, q store.Queryer, artifactID string, cursor int64) (bool, error) {
	var pending *pendingRoom
	if tx, inside := q.(pgx.Tx); inside {
		pending = pendingRoomOf(ctx, tx, artifactID)
	}
	var ceiling *int64
	if pending != nil {
		if pending.changed {
			return true, nil
		}
		ceiling = pending.recovered
	}
	var changed bool
	if err := q.QueryRow(ctx, `
		select exists(
			select 1 from doc_updates
			where artifact_id = $1 and version > $2 and content_changed
			  and ($3::bigint is null or version <= $3)
		)
	`, artifactID, cursor, ceiling).Scan(&changed); err != nil {
		return false, fmt.Errorf("check content updates since version: %w", err)
	}
	return changed, nil
}

// ChangedSinceVersion reports whether a document that reads as markdown has content that its latest
// version does not hold, by the rule on which a settlement writes a version. Read the text first: an
// edit that only the document's open room holds counts too.
func (s *Service) ChangedSinceVersion(ctx context.Context, artifactID, markdown string) (bool, error) {
	changed, err := s.editedSinceVersion(ctx, artifactID)
	if err != nil || !changed {
		return false, err
	}
	latest, err := newestVersionRow(ctx, s.store.Pool, artifactID)
	if err != nil {
		return false, err
	}
	holds, err := versionHolds(ctx, s.codec, latest.stored(), markdown)
	return !holds && err == nil, err
}

func (s *Service) editedSinceVersion(ctx context.Context, artifactID string) (bool, error) {
	if live := s.srv.GetDoc(artifactID); live != nil && len(s.unstoredSnapshot(artifactID, live)) > 0 {
		return true, nil
	}
	var changed bool
	if err := s.store.Pool.QueryRow(ctx, `
		select exists(
			select 1 from doc_updates
			where artifact_id = $1 and content_changed and version > (
				select doc_update_version from artifact_versions where artifact_id = $1 order by number desc limit 1
			)
		)
	`, artifactID).Scan(&changed); err != nil {
		return false, fmt.Errorf("check content updates since the latest version: %w", err)
	}
	return changed, nil
}

func latestStoredVersion(ctx context.Context, q store.Queryer, artifactID string) (int, time.Time, error) {
	var number int
	var at time.Time
	if err := q.QueryRow(ctx, `
		select coalesce(max(number), 0), now() from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&number, &at); err != nil {
		return 0, time.Time{}, fmt.Errorf("number the document's next version: %w", err)
	}
	return number, at, nil
}
