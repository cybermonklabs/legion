package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ErrNoMarkdownVersion refuses a source read of a version the document does not hold, or one that
// holds no Markdown, such as a file's, which has no source to read.
var ErrNoMarkdownVersion = errors.New("the document holds no Markdown version of that number")

// VersionSourceState is which answer a VersionSourceView is.
type VersionSourceState string

const (
	// VersionSourceAvailable is a version whose source row stands: its raw record, as stored.
	VersionSourceAvailable VersionSourceState = "available"
	// VersionSourceClassified is a version a recovery classified: its classification, as stored.
	VersionSourceClassified VersionSourceState = "classified"
	// VersionSourceUnvisited is a version with neither, after the visit this read asked for:
	// retryable, and no input stands in for it.
	VersionSourceUnvisited VersionSourceState = "unvisited"
)

// VersionSourceView is what ReadVersionSource answers of one version: its state, with the source
// where it is available or the classification where it is classified.
type VersionSourceView struct {
	State          VersionSourceState
	Source         store.VersionSource
	Classification store.VersionClassification
}

// ReadVersionSource answers the source of version of artifactID as stored: its source row, else
// its classification, read on the pool outside any write transaction of the caller. A version
// with neither asks for the capture visit of its document (VisitCaptureInputs) and is read again,
// and one still with neither is unvisited: no tree is made up for it. A stored record that breaks
// what its kind means is the store's ErrMalformedCaptureRecord, never a source. A caller inside a
// write transaction reads the source row through that transaction (store.ReadVersionSource)
// instead, and never starts this visit from it.
func (s *Service) ReadVersionSource(ctx context.Context, artifactID string, version int) (VersionSourceView, error) {
	view, stored, err := s.storedVersionSource(ctx, artifactID, version)
	if err != nil || stored {
		return view, err
	}
	var markdown bool
	err = s.store.Pool.QueryRow(ctx, `select markdown is not null from artifact_versions where artifact_id = $1::uuid and number = $2`,
		artifactID, version).Scan(&markdown)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !markdown) {
		return VersionSourceView{}, fmt.Errorf("%w: version %d of %s", ErrNoMarkdownVersion, version, artifactID)
	}
	if err != nil {
		return VersionSourceView{}, fmt.Errorf("read version %d of %s: %w", version, artifactID, err)
	}
	if _, err := s.VisitCaptureInputs(ctx, artifactID); err != nil {
		return VersionSourceView{}, err
	}
	if view, stored, err = s.storedVersionSource(ctx, artifactID, version); err != nil || stored {
		return view, err
	}
	return VersionSourceView{State: VersionSourceUnvisited}, nil
}

// storedVersionSource is the stored source of the version, else its stored classification, and
// whether either stands.
func (s *Service) storedVersionSource(ctx context.Context, artifactID string, version int) (VersionSourceView, bool, error) {
	source, found, err := store.ReadVersionSource(ctx, s.store.Pool, artifactID, version)
	switch {
	case err != nil:
		return VersionSourceView{}, false, err
	case found:
		return VersionSourceView{State: VersionSourceAvailable, Source: source}, true, nil
	}
	classification, found, err := store.ReadVersionClassification(ctx, s.store.Pool, artifactID, version)
	switch {
	case err != nil:
		return VersionSourceView{}, false, err
	case found:
		return VersionSourceView{State: VersionSourceClassified, Classification: classification}, true, nil
	}
	return VersionSourceView{}, false, nil
}
