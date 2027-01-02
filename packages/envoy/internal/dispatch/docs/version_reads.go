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

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func ReadStoredVersion(stored versions.Stored) (*pmdoc.Node, error) {
	tree, err := stored.Tree()
	if err != nil {
		return nil, StoredVersionError(err)
	}
	return tree, nil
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

func VersionRenderingBlocks(stored versions.Stored) (string, []model.ArtifactBlock, error) {
	if err := stored.Admit(); err != nil {
		return "", nil, documentSchemaError(err)
	}
	tree, err := pmdoc.ParseRenderingWithBlockIDs(pmdoc.LineFeeds(stored.Text),
		repeatableBlockIDs(versionBlockIDNamespace, sha256.Sum256([]byte(stored.Text))))
	if err != nil {
		return "", nil, documentSchemaError(err)
	}
	return documentBlocks(tree)
}

func VersionBlocks(artifactID string, stored versions.Stored) (string, []model.ArtifactBlock, error) {
	if err := stored.Admit(); err != nil {
		return "", nil, documentSchemaError(err)
	}
	tree, err := pmdoc.ParseVersionRendering(pmdoc.LineFeeds(stored.Text), artifactID)
	if err != nil {
		return "", nil, documentSchemaError(err)
	}
	markdown, blocks, err := documentBlocks(tree)
	if err != nil {
		return "", nil, err
	}
	typed := slices.DeleteFunc(blocks, func(block model.ArtifactBlock) bool {
		return !pmdoc.IsTypedBlock(block.Type)
	})
	return markdown, typed, nil
}

func readsAs(stored string, declared int, markdown string) bool {
	if pmdoc.AdmitDeclared(declared, stored) != nil {
		return false
	}
	again, rendered := renderAgain(stored)
	return rendered && pmdoc.SameRendering(again, markdown)
}

func renderAgain(stored string) (string, bool) {
	again, read, err := pmdoc.RenderingOf(stored)
	if read {
		countDocumentRender(again)
	}
	return again, err == nil
}

func holdsRendering(stored string, stamp *int, declared int, rendering string) bool {
	return stored == rendering || pmdoc.OtherRenderer(stamp) && pmdoc.MayHold(stamp, stored, rendering) && readsAs(stored, declared, rendering)
}

func holdsRenderingUnder(schema pmdoc.Schema, stored string, stamp *int, declared int, digest, rendering string) bool {
	return holdsRendering(stored, stamp, declared, rendering) ||
		!pmdoc.OtherRenderer(stamp) && digest != schema.Digest() && readsAs(stored, declared, rendering)
}

var versionTextRead = `
		select case when $3::integer is null then ''
		            when ` + versions.DocumentSizeOf("v") + ` = $3 or v.renderer_version is distinct from $4
		                 or ` + versions.SchemaDigestOf("v") + ` <> $5 or $6::boolean
		            then ` + versions.TextOf("v") + ` end,
		       v.renderer_version, coalesce(` + versions.SchemaVersionOf("v") + `, 0), ` + versions.SchemaDigestOf("v") + `, v.created_at
		from artifact_versions v
		where v.artifact_id = $1 and v.number = $2 and ` + versions.IsDocument("v")

// readVersionText answers no text for a version whose size alone shows that it is not rendering. The state of a
// question has a size of its own, so the size says nothing where rendering holds a question.
func readVersionText(ctx context.Context, tx pgx.Tx, artifactID string, number int, rendering *string) (stored savedText, read bool, err error) {
	var size any
	anySize := false
	if rendering != nil {
		size, anySize = len(*rendering), pmdoc.HoldsWaitingOpener(*rendering)
	}
	var markdown *string
	err = tx.QueryRow(ctx, versionTextRead, artifactID, number, size, pmdoc.RendererVersion, pmdoc.ServedSchema().Digest(), anySize).
		Scan(&markdown, &stored.stamp, &stored.declared, &stored.digest, &stored.at)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && markdown == nil {
		return savedText{}, false, nil
	}
	if err != nil {
		return savedText{}, false, fmt.Errorf("read document version %d: %w", number, err)
	}
	stored.markdown = *markdown
	return stored, true, nil
}

type latestVersionRow struct {
	model.Version
	markdown         string
	docUpdateVersion int64
	rendererVersion  *int
	schemaVersion    int
	taskRunStarts    map[string]int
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
	held, err := latest.holds(ctx, s.store.Pool, artifactID, markdown)
	return !held, err
}

// NewestVersionHolds reports whether the latest version of a document holds markdown, by the rule on which a
// settlement writes a version.
func (s *Service) NewestVersionHolds(ctx context.Context, artifactID, markdown string) (bool, error) {
	latest, err := newestVersionRow(ctx, s.store.Pool, artifactID)
	if err != nil {
		return false, err
	}
	return latest.holds(ctx, s.store.Pool, artifactID, markdown)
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
