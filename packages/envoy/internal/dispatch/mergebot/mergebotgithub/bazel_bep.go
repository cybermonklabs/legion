package mergebotgithub

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

const bepZipLimit = 128 << 20

func (r Reads) readBEPFailure(ctx context.Context, owner, repo string, run int64, attempt int, a delivery.FetchedArtifact) (*mergebot.FailedTargetsFile, error) {
	if a.ID <= 0 || a.RunID != 0 && a.RunID != run {
		return nil, fmt.Errorf("%w: no unique %s belonging to run %d", delivery.ErrArtifactNotFound, runner.BazelBEPArtifact, run)
	}
	var file *mergebot.FailedTargetsFile
	if err := delivery.VisitArtifactArchive(ctx, r.clock, r.client, owner, repo, a, bepZipLimit, func(archive *zip.Reader) error {
		var err error
		file, err = readBEPFailureEntry(archive, runner.BazelBEPFile)
		return err
	}); err != nil {
		return nil, err
	}
	// GitHub's artifact list is run-scoped, not attempt-scoped. Check after the download so
	// a rerun's replacement ZIP cannot explain the earlier attempt's jobs.
	latest, err := delivery.FetchWorkflowRun(ctx, r.clock, r.client, owner, repo, run)
	if err != nil {
		return nil, err
	}
	if latest.RunID != run || latest.RunAttempt == nil || *latest.RunAttempt != attempt {
		return nil, fmt.Errorf("%w: no %s bound to run %d attempt %d", delivery.ErrArtifactNotFound, runner.BazelBEPArtifact, run, attempt)
	}
	return file, nil
}

func readBEPFailureEntry(archive *zip.Reader, entry string) (*mergebot.FailedTargetsFile, error) {
	var file *mergebot.FailedTargetsFile
	if err := delivery.VisitArtifactEntry(archive, entry, runner.BazelBEPMaxBytes, func(input io.Reader) error {
		var err error
		file, err = mergebot.FailedTargetsFromBEP(input)
		return err
	}); err != nil || file == nil {
		return file, err
	}
	var counts mergebot.OOMReading
	err := delivery.VisitArtifactEntry(archive, runner.BazelOOMFile, 4<<10, func(input io.Reader) error {
		data, err := io.ReadAll(input)
		if err != nil {
			return err
		}
		return json.Unmarshal(data, &counts)
	})
	if err == nil {
		file.OOMKills = counts.Kills()
		file.OOMControl = counts.Control
	}
	return file, nil
}

func unusableArtifact(err error) bool {
	return errors.Is(err, runner.ErrIncompleteBazelBEP) || errors.Is(err, delivery.ErrArtifactNotFound) || errors.Is(err, delivery.ErrArtifactTooLarge) ||
		errors.Is(err, delivery.ErrArtifactDigestMismatch) || errors.Is(err, delivery.ErrArtifactShape) || errors.Is(err, delivery.ErrRunRefused)
}
