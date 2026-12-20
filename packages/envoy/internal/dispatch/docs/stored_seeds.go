package docs

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// storedSeeds starts the blocks of a room's tree at the spelling the document's latest stored
// version wrote them in (pmdoc.Seeds): a tree read from a room holds no markdown, so Spell would
// start each of its nodes at its first choice, and a write that changes one block would store
// another it left unchanged in another spelling than the version holds, near the byte bound a lossy
// one where the stored spelling lost nothing. It reads and parses the version once, on the first
// tree it seeds that holds a candidate, so a document with none pays nothing.
type storedSeeds struct {
	// markdown reads the latest version's markdown, "" for none.
	markdown func() (string, error)
	read     bool
	seeds    *pmdoc.Seeds
}

// seedsOf is the seeds of a version whose markdown the caller holds already.
func seedsOf(markdown string) storedSeeds {
	return storedSeeds{markdown: func() (string, error) { return markdown, nil }}
}

// seed gives tree the seeds of the latest stored version's blocks it holds unchanged.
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
			// A version this build cannot read seeds nothing, and its tree is spelled from first
			// choice.
			s.seeds, _ = pmdoc.StoredSeeds(markdown)
		}
	}
	s.seeds.Seed(tree)
	return nil
}

// writeSeeds is the seeds of artifactID's latest version for the write running in ctx, as its
// transaction reads that version (latestVersion: the version a write of it queued, else the stored
// one, and none for a document with no version yet): one for the whole write (liveWrite.seeds),
// and none for a write that runs in no transaction.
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
