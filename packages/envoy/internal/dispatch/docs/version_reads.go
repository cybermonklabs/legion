package docs

import (
	"bytes"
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
		                 or ` + versions.SchemaDigestOf("v") + ` <> $5
		            then ` + versions.TextOf("v") + ` end,
		       v.renderer_version, coalesce(` + versions.SchemaVersionOf("v") + `, 0), ` + versions.SchemaDigestOf("v") + `
		from artifact_versions v
		where v.artifact_id = $1 and v.number = $2 and ` + versions.IsDocument("v")

func readVersionText(ctx context.Context, tx pgx.Tx, artifactID string, number int, rendering *string) (stored *string, stamp *int, declared int, digest string, err error) {
	var size any
	if rendering != nil {
		size = len(*rendering)
	}
	err = tx.QueryRow(ctx, versionTextRead, artifactID, number, size, pmdoc.RendererVersion, pmdoc.ServedSchema().Digest()).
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
	otherText        bool
	textSum          []byte
}

func (v latestVersionRow) holds(rendering string) bool {
	return !v.otherText && holdsRendering(v.markdown, v.rendererVersion, v.schemaVersion, rendering)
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
	if pending, queued := queuedLatestVersion(ctx, tx, artifactID); queued {
		return pending, nil
	}
	return newestVersionRow(ctx, tx, artifactID)
}

func queuedLatestVersion(ctx context.Context, tx pgx.Tx, artifactID string) (pending latestVersionRow, queued bool) {
	if ledger := queueFor(ctx, tx); ledger != nil {
		pending, queued = ledger.latest[artifactID]
	}
	return pending, queued
}

var newestVersionUnread = `
	select v.number, v.named, v.summary, v.authors, v.created_at, v.mime, v.sha256, ` + versions.SizeOf("v") + `,
		v.doc_update_version, v.renderer_version, coalesce(` + versions.SchemaVersionOf("v") + `, 0),
		octet_length(v.markdown), k.text_sha256
	from artifact_versions v
	left join document_version_totals k on k.artifact_id = v.artifact_id and k.doc_update_version = v.doc_update_version
		and k.renderer_version = v.renderer_version and k.schema_digest = ` + versions.SchemaDigestOf("v") + `
		and k.history_generation = ` + historyGenerationSQL + `
	where v.artifact_id = $1
	order by v.number desc
	limit 1`

func latestVersionBeside(ctx context.Context, tx pgx.Tx, artifactID, rendering string) (latestVersionRow, error) {
	if pending, queued := queuedLatestVersion(ctx, tx, artifactID); queued {
		return pending, nil
	}
	var latest latestVersionRow
	var metadata versions.Metadata
	var length *int
	var digest []byte
	err := tx.QueryRow(ctx, newestVersionUnread, artifactID).Scan(&metadata.Number, &metadata.Named, &metadata.Summary,
		(*[]byte)(&metadata.Authors), &metadata.CreatedAt, &metadata.MIME, &metadata.SHA256, &metadata.Size,
		&latest.docUpdateVersion, &latest.rendererVersion, &latest.schemaVersion, &length, &digest)
	if err != nil {
		return latestVersionRow{}, fmt.Errorf("read latest document version: %w", err)
	}
	sameLength := length != nil && *length == len(rendering)
	if length == nil || pmdoc.OtherRenderer(latest.rendererVersion) || sameLength && digest == nil {
		return newestVersionRow(ctx, tx, artifactID)
	}
	if latest.Version, err = VersionOf(metadata); err != nil {
		return latestVersionRow{}, fmt.Errorf("read latest document version: %w", err)
	}
	latest.otherText, latest.textSum = true, digest
	if sameLength {
		if sum := pmdoc.TextSum(rendering); bytes.Equal(digest, sum[:]) {
			latest.markdown, latest.otherText = rendering, false
		}
	}
	return latest, nil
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
	return !latest.holds(markdown), nil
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
