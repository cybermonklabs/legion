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
// (AskBlockRendering.EditSources), which the row keeps as flat text alone. Only a version whose
// renderer stamp reads math (pmdoc.StampReadsMath) can give one: a version of any other stamp
// parses with every dollar as text, so it holds no formula. A version that does not load, parse or
// render gives no source, and only the store's failure to read the versions is an error, so no
// state of a version fails the settlement. before is the document's latest version as the
// settlement read it; the versions before it are read once, on the first edit the latest does not
// answer (olderVersions); and each version is parsed at most once for the settlement, whatever
// number of edits it reconciles.
type editedSources struct {
	tx         pgx.Tx
	artifactID string
	before     latestVersionRow
	latest     *pmdoc.Node
	latestRead bool
	older      []olderVersion
	olderRead  bool
	// parses counts the versions parsed, the latest among them, so a test can assert that a
	// settlement parses only a version that can give a source. Nothing in the service reads it.
	parses int
}

// olderVersion is a version before the latest: its renderer stamp, its markdown where that stamp
// reads math, nil otherwise or where the version stores none, and its tree once parsed (tree).
type olderVersion struct {
	markdown *string
	stamp    *int
	parsed   *pmdoc.Node
	read     bool
}

// of is the sources of previous, the wording the edit of the ask of blockID replaced, from the
// newest version that holds that whole wording, among the latest and the run of math-stamped
// versions just before it, at most editedVersionsBack, and where none holds it, what of it a
// math-stamped latest holds. The wording is what the document showed just before the edit, so
// the run ends at the first version of another stamp, unparsed: that version and every one after
// it showed no formula, and a source from before it would draw a formula the reader never saw. A
// base-stamped latest is parsed only where an older version would give a source, and a latest that
// holds the wording gives none then, for the same reason.
func (e *editedSources) of(ctx context.Context, blockID string, previous model.AskEditPrevious) (*model.AskEditSources, error) {
	latestMath := pmdoc.StampReadsMath(e.before.rendererVersion)
	var latest AskBlockRendering
	held := false
	if latestMath {
		latest, held = askBlockRenderings(e.latestTree(), []string{blockID})[blockID]
		if held && latest.holds(previous) {
			return latest.EditSources(previous), nil
		}
	}
	older, err := e.olderVersions(ctx)
	if err != nil {
		return nil, err
	}
	for index := range older {
		version := &older[index]
		if !pmdoc.StampReadsMath(version.stamp) {
			break
		}
		if version.markdown == nil {
			continue
		}
		rendering, found := askBlockRenderings(e.tree(version), []string{blockID})[blockID]
		if !found || !rendering.holds(previous) {
			continue
		}
		if !latestMath {
			if shown, ok := askBlockRenderings(e.latestTree(), []string{blockID})[blockID]; ok && shown.holds(previous) {
				return nil, nil
			}
		}
		return rendering.EditSources(previous), nil
	}
	if held {
		return latest.EditSources(previous), nil
	}
	return nil, nil
}

// latestTree is the latest version's tree, parsed once, nil where it does not parse.
func (e *editedSources) latestTree() *pmdoc.Node {
	if !e.latestRead {
		e.latestRead = true
		e.latest = e.parse(e.before.markdown, e.before.rendererVersion)
	}
	return e.latest
}

// tree is version's tree, parsed once for the settlement, so the edits it reconciles share it;
// nil where it does not parse.
func (e *editedSources) tree(version *olderVersion) *pmdoc.Node {
	if !version.read {
		version.read = true
		version.parsed = e.parse(*version.markdown, version.stamp)
	}
	return version.parsed
}

// parse is the tree of a stored version's markdown, nil where it does not parse.
func (e *editedSources) parse(markdown string, stamp *int) *pmdoc.Node {
	e.parses++
	tree, err := pmdoc.ParseStoredRendering(markdown, stamp)
	if err != nil {
		return nil
	}
	return tree
}

// editedVersionsBack bounds how many versions before the latest a settled edit reads for the
// wording it replaced (olderVersions).
const editedVersionsBack = 8

// editedVersionsStatement reads, newest first, the $3 versions of document $1 before version $2:
// each one's renderer stamp, and its markdown only where that stamp is $4 or above, so a version
// that can hold no formula costs its stamp alone.
const editedVersionsStatement = `
	select case when renderer_version >= $4 then markdown end, renderer_version
	from artifact_versions
	where artifact_id = $1 and number < $2
	order by number desc limit $3`

// olderVersions is the editedVersionsBack versions before the latest (editedVersionsStatement),
// read once for the settlement: a route that edits a document (the edits route) writes its version
// before the settlement that reconciles the ask, so the latest version can hold the new wording
// already.
func (e *editedSources) olderVersions(ctx context.Context) ([]olderVersion, error) {
	if e.olderRead {
		return e.older, nil
	}
	rows, err := e.tx.Query(ctx, editedVersionsStatement, e.artifactID, e.before.Number, editedVersionsBack, pmdoc.MathRendererVersion)
	if err != nil {
		return nil, fmt.Errorf("read the versions an ask edit replaced: %w", err)
	}
	older, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (olderVersion, error) {
		var read olderVersion
		err := row.Scan(&read.markdown, &read.stamp)
		return read, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the versions an ask edit replaced: %w", err)
	}
	e.older, e.olderRead = older, true
	return older, nil
}
