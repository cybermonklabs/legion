//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type LegacyVersion struct {
	ArtifactID uuid.UUID
	Number     int
	RefKey     string
	Markdown   string
	Recovered  map[string]string
}

type LegacySourceView struct {
	ArtifactID string
	Number     int
	Markdown   string
	Blocks     []LegacySourceBlock
}

type LegacySourceBlock struct {
	pmdoc.SourceBlock
	ID       string
	BlockID  string
	Repeated bool
}

func BuildLegacySourceView(ctx context.Context, codec doctext.Codec, version LegacyVersion) (LegacySourceView, error) {
	artifact := version.ArtifactID.String()
	if version.Number < 1 {
		return LegacySourceView{}, fmt.Errorf("version %d of document %s: a version is 1 or more", version.Number, artifact)
	}
	if version.RefKey == "" {
		return LegacySourceView{}, fmt.Errorf("version %d of document %s names no ref_key to address its saved ids under", version.Number, artifact)
	}
	listed, err := doctext.ReadSource(ctx, codec, version.Markdown)
	if err != nil {
		return LegacySourceView{}, documentSchemaError(err)
	}
	saved, err := savedBlockIDs(listed, version.Recovered)
	if err != nil {
		return LegacySourceView{}, fmt.Errorf("version %d of document %s: %w", version.Number, artifact, err)
	}
	held := make(map[string]int, len(saved))
	for _, id := range saved {
		if id != "" {
			held[id]++
		}
	}
	projection := contracts.HistoryIdentityRule + ":" + artifact + ":" + strconv.Itoa(version.Number) + ":p"
	view := LegacySourceView{ArtifactID: artifact, Number: version.Number, Markdown: version.Markdown, Blocks: make([]LegacySourceBlock, len(listed))}
	for index, block := range listed {
		identity := LegacySourceBlock{SourceBlock: block, ID: projection + block.Path, BlockID: saved[index]}
		switch {
		case identity.BlockID == "":
			identity.BlockID = freeBlockID(contracts.HistoryBlockIDPrefix+block.Path, held)
		case held[identity.BlockID] > 1:
			identity.Repeated = true
		default:
			identity.ID = refs.BlockAddress(version.RefKey, identity.BlockID)
		}
		view.Blocks[index] = identity
	}
	return view, nil
}

func savedBlockIDs(listed []pmdoc.SourceBlock, recovered map[string]string) ([]string, error) {
	saved := make([]string, len(listed))
	matched := 0
	for index, block := range listed {
		saved[index] = block.SavedID
		id, ok := recovered[block.Path]
		if !ok {
			continue
		}
		switch {
		case id == "":
			return nil, fmt.Errorf("the id recovered for block %s is empty", block.Path)
		case block.SavedID != "":
			return nil, fmt.Errorf("an id is recovered for block %s, whose markdown names its id, %q", block.Path, block.SavedID)
		}
		saved[index] = id
		matched++
	}
	if matched != len(recovered) {
		for path := range recovered {
			if !slices.ContainsFunc(listed, func(block pmdoc.SourceBlock) bool { return block.Path == path }) {
				return nil, fmt.Errorf("an id is recovered for block %s, which the version does not hold", path)
			}
		}
	}
	return saved, nil
}

func freeBlockID(candidate string, held map[string]int) string {
	id := candidate
	for counter := 1; held[id] > 0; counter++ {
		id = candidate + "-c" + strconv.Itoa(counter)
	}
	held[id] = 1
	return id
}

type VersionWithoutMarkdownError struct {
	ArtifactID string
	Number     int
	File       bool
}

func (e *VersionWithoutMarkdownError) Error() string {
	if e.File {
		return fmt.Sprintf("version %d of document %s stores a file's bytes, not markdown", e.Number, e.ArtifactID)
	}
	return fmt.Sprintf("version %d of document %s stores no markdown and no file's bytes", e.Number, e.ArtifactID)
}

var legacyVersionStatement = `
		select ` + versions.TextOf("v") + `, v.content is not null or v.sha256 is not null, coalesce(` + versions.SchemaVersionOf("v") + `, 0), a.ref_key
		from artifact_versions v join artifacts a on a.id = v.artifact_id
		where v.artifact_id = $1 and v.number = $2`

func ReadLegacySourceView(ctx context.Context, q store.Queryer, codec doctext.Codec, artifactID string, number int) (LegacySourceView, error) {
	artifact, err := uuid.Parse(artifactID)
	if err != nil {
		return LegacySourceView{}, fmt.Errorf("a version's source view names its document by UUID, not %q: %w", artifactID, err)
	}
	var markdown *string
	var file bool
	var declared int
	var refKey string
	if err := q.QueryRow(ctx, legacyVersionStatement, artifact.String(), number).Scan(&markdown, &file, &declared, &refKey); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return LegacySourceView{}, fmt.Errorf("document %s has no version %d: %w", artifact, number, err)
		}
		if store.ReadSQLState(err).Is(pgerrcode.DataCorrupted) {
			return LegacySourceView{}, fmt.Errorf("read version %d of document %s: %w: %w", number, artifact, versions.ErrCorruptVersion, err)
		}
		return LegacySourceView{}, fmt.Errorf("read version %d of document %s: %w", number, artifact, err)
	}
	if markdown == nil {
		return LegacySourceView{}, &VersionWithoutMarkdownError{ArtifactID: artifact.String(), Number: number, File: file}
	}
	if err := doctext.Admit(ctx, codec, declared, *markdown); err != nil {
		return LegacySourceView{}, documentSchemaError(err)
	}
	return BuildLegacySourceView(ctx, codec, LegacyVersion{ArtifactID: artifact, Number: number, RefKey: refKey, Markdown: *markdown})
}
