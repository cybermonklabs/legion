package docs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// storedText is how the text that a pass read stands to the text of the version it indexes.
type storedText int

const (
	textSame storedText = iota
	// textRespelled is the version's document in the spelling of another renderer.
	textRespelled
	// textAhead is a later text, which no version holds yet.
	textAhead
	// textUnreadable is a document this build cannot read, or one with no stored edits: its version
	// is indexed with no blocks.
	textUnreadable
)

// preparedPass is what a pass over a document's newest version reads and renders before it takes
// the owner's lock.
type preparedPass struct {
	artifactID string
	version    int
	versionAt  time.Time
	issueKey   *string
	eventID    int64
	text       storedText
	markdown   string
	blocks     []model.ArtifactBlock
	tree       *pmdoc.Node
	ages       *refs.TextAges
}

var indexedVersionRead = `
	select v.number, ` + versions.TextOf("v") + `, v.renderer_version, coalesce(` + versions.SchemaVersionOf("v") + `, 0),
	       v.created_at, a.issue_key
	from artifact_versions v join artifacts a on a.id = v.artifact_id
	where v.artifact_id = $1 and ` + versions.IsDocument("v") + `
	order by v.number desc limit 1
`

// preparePass reads the number of the newest version before the document, so that an edit between
// the two reads can only make the text newer than the version, which the check of the number under
// the lock finds. It answers false for a document with no version.
func (s *Service) preparePass(ctx context.Context, q refs.BatchQueryer, artifactID string, earlier refs.TextAges) (pass preparedPass, found bool, err error) {
	pass.artifactID = artifactID
	var stored string
	var stamp *int
	var declared int
	err = q.QueryRow(ctx, indexedVersionRead, artifactID).Scan(&pass.version, &stored, &stamp, &declared, &pass.versionAt, &pass.issueKey)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return preparedPass{}, false, nil
	case err != nil:
		return preparedPass{}, false, fmt.Errorf("read the newest version of %s for its block index: %w", artifactID, err)
	}
	markdown, blocks, hasState, err := s.textWithBlocksAndState(ctx, artifactID)
	switch {
	case ctx.Err() != nil:
		return preparedPass{}, false, ctx.Err()
	case errors.Is(err, ErrDocumentUnloadable), errors.Is(err, ErrDocOutsideSchema):
		s.log().Warn("dispatch: block index cannot read the document; its latest version is indexed with no blocks",
			"artifact", artifactID, "error", LoggedError(err))
		pass.text = textUnreadable
	case err != nil:
		return preparedPass{}, false, err
	case !hasState:
		pass.text = textUnreadable
	case markdown == stored:
		pass.text = textSame
	case holdsRendering(stored, stamp, declared, markdown):
		pass.text = textRespelled
	default:
		pass.text = textAhead
		return pass, true, nil
	}
	if pass.text == textUnreadable {
		markdown, blocks = stored, nil
	}
	pass.markdown, pass.blocks = markdown, blocks
	if pass.eventID, err = versionEventID(ctx, q, pass.issueKey, artifactID, pass.version); err != nil {
		return preparedPass{}, false, err
	}
	pass.tree = versionTree(s.logger, artifactID, markdown, blocks, nil)
	before, err := refs.LatestIndexedBelow(ctx, q, artifactID, pass.version)
	if err != nil {
		return preparedPass{}, false, err
	}
	ages, err := refs.ReadTextAges(ctx, q, versions.HeadForm, artifactID, before, pass.version, earlier)
	if err != nil {
		return preparedPass{}, false, err
	}
	pass.ages = &ages
	return pass, true, nil
}
