package mergebotgithub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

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

func soleBEP(artifacts []delivery.FetchedArtifact) delivery.FetchedArtifact {
	var only delivery.FetchedArtifact
	found := false
	for _, artifact := range artifacts {
		if artifact.Name != mergebot.BazelBEPArtifact {
			continue
		}
		if found {
			return delivery.FetchedArtifact{}
		}
		only, found = artifact, true
	}
	return only
}

func unusableArtifact(err error) bool {
	return errors.Is(err, mergebot.ErrIncompleteBazelBEP) || errors.Is(err, delivery.ErrArtifactNotFound) || errors.Is(err, delivery.ErrArtifactTooLarge) ||
		errors.Is(err, delivery.ErrArtifactDigestMismatch) || errors.Is(err, delivery.ErrArtifactShape) || errors.Is(err, delivery.ErrRunRefused)
}

func (r Reads) bepTargets(ctx context.Context, owner, repo string, run int64, attempt int, a delivery.FetchedArtifact) ([]mergebot.ExecutedTarget, error) {
	var result mergebot.BazelRun
	err := r.visitBEP(ctx, owner, repo, run, attempt, a, func(input io.Reader) error {
		var err error
		result, err = mergebot.ReadBazelBEP(input)
		return err
	})
	if unusableArtifact(err) {
		return nil, nil
	}
	if err != nil || result.Command != "test" {
		return nil, err
	}
	targets := make([]mergebot.ExecutedTarget, 0, len(result.Summaries))
	for _, label := range slices.Sorted(maps.Keys(result.Summaries)) {
		// The outcome alone does not identify an input key or an uncached execution.
		targets = append(targets, mergebot.ExecutedTarget{Label: label, Status: result.Summaries[label]})
	}
	return targets, nil
}
