package docs

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type storedSeeds struct {
	markdown func() (string, error)
	read     bool
	seeds    *pmdoc.Seeds
}

func seedsOf(markdown string) storedSeeds {
	return storedSeeds{markdown: func() (string, error) { return markdown, nil }}
}

func (s *storedSeeds) seed(tree *pmdoc.Node) error {
	if s == nil || s.markdown == nil || tree == nil || !pmdoc.HoldsCandidate(tree) {
		return nil
	}
	if !s.read {
		markdown, err := s.markdown()
		if err != nil {
			return err
		}
		s.read = true
		if markdown != "" {
			s.seeds, _ = pmdoc.StoredSeeds(markdown)
		}
	}
	s.seeds.Seed(tree)
	return nil
}

func writeSeeds(ctx context.Context, artifactID string) *storedSeeds {
	write := joinedLiveWrite(ctx, artifactID)
	if write != nil && write.seeds != nil {
		return write.seeds
	}
	tx, ok := txFromContext(ctx)
	if !ok {
		return nil
	}
	seeds := &storedSeeds{markdown: func() (string, error) {
		latest, err := latestVersion(ctx, tx, artifactID)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return latest.markdown, err
	}}
	if write != nil {
		write.seeds = seeds
	}
	return seeds
}
