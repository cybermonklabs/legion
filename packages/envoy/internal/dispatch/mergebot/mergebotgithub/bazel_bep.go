package mergebotgithub

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

const bepZipLimit = 128 << 20

// FailedTargetsFromArchive keeps each complete invocation's diagnostics.
// Neither stream supplies the input graph needed to name or clear a member.
func FailedTargetsFromArchive(archive *zip.Reader) (*mergebot.FailedTargetsFile, error) {
	has := func(name string) bool {
		return slices.ContainsFunc(archive.File, func(f *zip.File) bool { return f.Name == name })
	}
	read := func(name, command string) (*mergebot.FailedTargetsFile, time.Time, error) {
		var file *mergebot.FailedTargetsFile
		var started time.Time
		err := delivery.VisitArtifactEntry(archive, name, runner.BazelBEPMaxBytes, func(input io.Reader) error {
			var err error
			file, started, err = mergebot.FailedTargetsForCommand(input, command)
			return err
		})
		if err != nil {
			return nil, time.Time{}, fmt.Errorf("%s: %w", name, err)
		}
		return file, started, nil
	}
	// The tests-first workflow writes a separate build summary. A kill can
	// prevent that write, so use the invocation starts when it is absent.
	testsFirst := has("ci-failed-targets-build.json")
	if !testsFirst && !has(ownCIBuildFile) {
		// A lone historical bep.json can be either command.
		file, _, err := read(runner.BazelBEPFile, "")
		return file, err
	}
	build, buildStart, buildErr := read(ownCIBuildFile, "build")
	tests, testStart, testErr := read(runner.BazelBEPFile, "test")
	if buildErr != nil {
		if tests == nil {
			return nil, buildErr
		}
		tests.Infrastructure = "the build event stream is missing or unreadable"
		return tests, nil
	}
	if build == nil {
		return tests, testErr
	}
	if testErr != nil {
		build.Infrastructure = "the test event stream is missing or unreadable"
	}
	if tests == nil {
		return build, nil
	}
	first, second := build, tests
	if testsFirst || (!testStart.IsZero() && testStart.Before(buildStart)) {
		first, second = tests, build
	}
	// Both commands can report the same failed dependency. Preserve distinct
	// failures for that label, including a test failure or a later signal.
	seen := make(map[string]int, len(first.Targets))
	for i, target := range first.Targets {
		if target.Status == "FAILED_TO_BUILD" {
			seen[target.Label] = i
		}
	}
	for _, target := range second.Targets {
		if i, found := seen[target.Label]; !found || !reflect.DeepEqual(first.Targets[i], target) {
			first.Targets = append(first.Targets, target)
		}
	}
	return first, nil
}

func (r Reads) readBEPFailure(ctx context.Context, owner, repo string, run int64, attempt int, a delivery.FetchedArtifact) (*mergebot.FailedTargetsFile, error) {
	if a.ID <= 0 || a.RunID != 0 && a.RunID != run {
		return nil, fmt.Errorf("%w: no unique %s belonging to run %d", delivery.ErrArtifactNotFound, runner.BazelBEPArtifact, run)
	}
	var file *mergebot.FailedTargetsFile
	if err := delivery.VisitArtifactArchive(ctx, r.clock, r.client, owner, repo, a, bepZipLimit, func(archive *zip.Reader) error {
		var err error
		file, err = FailedTargetsFromArchive(archive)
		if err != nil || file == nil {
			return err
		}
		var counts mergebot.OOMReading
		err = delivery.VisitArtifactEntry(archive, runner.BazelOOMFile, 4<<10, func(input io.Reader) error {
			data, err := io.ReadAll(input)
			if err != nil {
				return err
			}
			return json.Unmarshal(data, &counts)
		})
		// Missing or unusable counts deny a known cause, but do not erase the target labels.
		if err == nil {
			file.OOMKills = counts.Kills()
			file.OOMControl = counts.Control
		}
		return nil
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

func unusableArtifact(err error) bool {
	return errors.Is(err, runner.ErrIncompleteBazelBEP) || errors.Is(err, delivery.ErrArtifactNotFound) || errors.Is(err, delivery.ErrArtifactTooLarge) ||
		errors.Is(err, delivery.ErrArtifactDigestMismatch) || errors.Is(err, delivery.ErrArtifactShape) || errors.Is(err, delivery.ErrRunRefused)
}
