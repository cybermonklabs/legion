package docs

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// editedSources reads, for the ask.edited of each edit a settlement reconciles, the native source
// of each text of the replaced wording that its block held with a formula
// (AskBlockRendering.EditSources), which the row keeps as flat text alone. before is the
// document's latest version as the settlement read it, parsed once, on the first edit that needs
// it.
type editedSources struct {
	tx         pgx.Tx
	artifactID string
	before     latestVersionRow
	tree       *pmdoc.Node
	parsed     bool
}

// of is the sources of previous, the wording the edit of the ask of blockID replaced, from the
// newest version that holds that whole wording: the latest, else one of the editedVersionsBack
// before it (editedFromVersion), and where none holds it, what of it the latest holds.
func (e *editedSources) of(ctx context.Context, blockID string, previous model.AskEditPrevious) (*model.AskEditSources, error) {
	if !e.parsed {
		e.parsed = true
		e.tree, _ = pmdoc.ParseStoredRendering(e.before.markdown, e.before.rendererVersion)
	}
	latest, held := askBlockRenderings(e.tree, []string{blockID})[blockID]
	if held && latest.holds(previous) {
		return latest.EditSources(previous), nil
	}
	older, found, err := editedFromVersion(ctx, e.tx, e.artifactID, e.before.Number, blockID, previous)
	switch {
	case err != nil:
		return nil, err
	case found:
		return older.EditSources(previous), nil
	case held:
		return latest.EditSources(previous), nil
	default:
		return nil, nil
	}
}

// editedVersionsBack bounds how many versions before the latest a settled edit reads for the
// wording it replaced (editedFromVersion).
const editedVersionsBack = 8

// editedFromVersion is the block blockID as the newest of the versions before the version latest
// renders it where that version holds previous, the wording a settled edit of its ask replaced:
// a route that edits a document (the edits route) writes its version before the settlement that
// reconciles the ask, so the latest version can hold the new wording already. It reads at most
// editedVersionsBack versions; none holding the wording, or one that does not parse, gives none.
func editedFromVersion(ctx context.Context, tx pgx.Tx, artifactID string, latest int, blockID string, previous model.AskEditPrevious) (AskBlockRendering, bool, error) {
	rows, err := tx.Query(ctx, `
		select markdown, renderer_version from artifact_versions
		where artifact_id = $1 and number < $2
		order by number desc limit $3`, artifactID, latest, editedVersionsBack)
	if err != nil {
		return AskBlockRendering{}, false, fmt.Errorf("read the versions an ask edit replaced: %w", err)
	}
	type version struct {
		markdown string
		stamp    *int
	}
	versions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (version, error) {
		var read version
		err := row.Scan(&read.markdown, &read.stamp)
		return read, err
	})
	if err != nil {
		return AskBlockRendering{}, false, fmt.Errorf("read the versions an ask edit replaced: %w", err)
	}
	for _, read := range versions {
		if rendering, held := AskBlockRenderings(read.markdown, []string{blockID}, read.stamp)[blockID]; held && rendering.holds(previous) {
			return rendering, true, nil
		}
	}
	return AskBlockRendering{}, false, nil
}
