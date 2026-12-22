package mergebotgithub

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const bepZipLimit = 128 << 20

func (r Reads) visitBEP(ctx context.Context, owner, repo string, run int64, attempt int, a delivery.FetchedArtifact, visit func(io.Reader) error) error {
	if a.ID <= 0 || a.RunID != 0 && a.RunID != run {
		return fmt.Errorf("%w: no unique %s belonging to run %d", delivery.ErrArtifactNotFound, mergebot.BazelBEPArtifact, run)
	}
	if err := delivery.VisitArtifactFile(ctx, r.clock, r.client, owner, repo, a, mergebot.BazelBEPFile, bepZipLimit, mergebot.BazelBEPMaxBytes, visit); err != nil {
		return err
	}
	// GitHub's artifact list is run-scoped, not attempt-scoped. Check after the download so
	// a rerun's replacement ZIP cannot explain the earlier attempt's jobs.
	latest, err := delivery.FetchWorkflowRun(ctx, r.clock, r.client, owner, repo, run)
	if err != nil {
		return err
	}
	if latest.RunID != run || latest.RunAttempt == nil || *latest.RunAttempt != attempt {
		return fmt.Errorf("%w: no %s bound to run %d attempt %d", delivery.ErrArtifactNotFound, mergebot.BazelBEPArtifact, run, attempt)
	}
	return nil
}

func unusableArtifact(err error) bool {
	return errors.Is(err, mergebot.ErrIncompleteBazelBEP) || errors.Is(err, delivery.ErrArtifactNotFound) || errors.Is(err, delivery.ErrArtifactTooLarge) ||
		errors.Is(err, delivery.ErrArtifactDigestMismatch) || errors.Is(err, delivery.ErrArtifactShape) || errors.Is(err, delivery.ErrRunRefused)
}
